package protocol

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
	"github.com/janpuc/pantheon/internal/workflow"
)

func (s *Server) handleStartRun() http.HandlerFunc {
	return jsonEP(http.StatusAccepted, func(r *http.Request, in workflow.RunInput) (any, error) {
		if strings.TrimSpace(in.ProjectID) == "" || strings.TrimSpace(in.Brief) == "" {
			return nil, errStatus(http.StatusBadRequest, "project_id and brief are required")
		}
		run, err := s.Workflows.StartRun(r.Context(), in)
		if err == nil && s.Metrics != nil {
			s.Metrics.RunsTotal.WithLabelValues(run.WorkerDriver, run.Status).Inc()
		}
		return run, err
	})
}

func (s *Server) handleStartRace() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req workflow.RaceInput) (any, error) {
		out, err := s.Workflows.RunBestOf2Race(r.Context(), req)
		if err != nil && errors.Is(err, sql.ErrNoRows) {
			return nil, wrapErr(http.StatusNotFound, err)
		}
		return out, wrapErr(http.StatusBadRequest, err)
	})
}

func (s *Server) loadRunWithRail(ctx context.Context, id string) (*brain.Run, []brain.RunStep, []brain.RunSteer, error) {
	run, err := s.Brain.Store.GetRun(ctx, id)
	if err != nil {
		return nil, nil, nil, wrapNotFound(err, "run", id, http.StatusInternalServerError)
	}
	steps, serr := s.Brain.Store.ListRunSteps(ctx, run.ID)
	steers, _ := s.Brain.Store.ListRunSteers(ctx, run.ID)
	return run, nonNil(steps), nonNil(steers), serr
}

func (s *Server) handleGetRun() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		run, steps, steers, err := s.loadRunWithRail(r.Context(), r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		return struct {
			*brain.Run
			RunSteps  []brain.RunStep  `json:"run_steps"`
			RunSteers []brain.RunSteer `json:"run_steers"`
		}{Run: run, RunSteps: steps, RunSteers: steers}, nil
	})
}

func (s *Server) handleGetRunSteps() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		_, steps, steers, err := s.loadRunWithRail(r.Context(), id)
		return map[string]any{"run_id": id, "steps": steps, "steers": steers}, err
	})
}

func (s *Server) handleSteerRun() http.HandlerFunc {
	return jsonEP(http.StatusAccepted, func(r *http.Request, req struct{ Message string }) (any, error) {
		if strings.TrimSpace(req.Message) == "" {
			return nil, errStatus(http.StatusBadRequest, "message is required")
		}
		runID := r.PathValue("id")
		st, err := s.Workflows.SteerRun(r.Context(), runID, req.Message)
		return map[string]any{"steer": st}, wrapNotFound(err, "run", runID, http.StatusInternalServerError)
	})
}

func (s *Server) handleCancelRun() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		run, err := s.Brain.Store.CancelRun(r.Context(), id, decodeOptionalJSON[struct{ Reason string }](r).Reason)
		if err != nil {
			return nil, wrapNotFound(err, "run", id, http.StatusInternalServerError)
		}
		if s.Workflows != nil && run.RestateInvocationID != "" {
			_ = s.Workflows.CancelInvocation(r.Context(), run.RestateInvocationID)
		}
		s.Broker.Publish("RUN_FINISHED", map[string]any{"run_id": run.ID, "project_id": run.ProjectID, "status": run.Status})
		return run, nil
	})
}

func (s *Server) activeRunStepMap(ctx context.Context, runs []brain.Run) map[string]brain.RunStep {
	out := make(map[string]brain.RunStep)
	for _, run := range runs {
		if run.Status != "running" && run.Status != "queued" {
			continue
		}
		if steps, err := s.Brain.Store.ListRunSteps(ctx, run.ID); err == nil && len(steps) > 0 {
			latest := steps[len(steps)-1]
			if latest.Status == "running" && latest.ElapsedMs == 0 {
				latest.ElapsedMs = time.Since(latest.StartedAt).Milliseconds()
			}
			out[run.ID] = latest
		}
	}
	return out
}

func (s *Server) handleExecuteCode() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req codemode.ExecRequest) (any, error) {
		res, err := s.CodeMode.ExecuteCode(r.Context(), req)
		if s.Metrics != nil {
			outcome := "ok"
			if err != nil {
				outcome = "error"
			}
			s.Metrics.CodeModeExecs.WithLabelValues(outcome).Inc()
		}
		return res, wrapErr(http.StatusBadRequest, err)
	})
}

const maxArtifactUploadBytes = 50 << 20

func (s *Server) handleUploadArtifact() http.HandlerFunc {
	inner := ep(http.StatusCreated, func(r *http.Request) (any, error) {
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			return nil, errStatus(http.StatusBadRequest, "parse multipart form (max 50 MiB): %w", err)
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			return nil, errStatus(http.StatusBadRequest, "form field 'file' is required: %w", err)
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, maxArtifactUploadBytes+1))
		if err != nil {
			return nil, errStatus(http.StatusBadRequest, "read uploaded file: %w", err)
		}
		if int64(len(data)) > maxArtifactUploadBytes {
			return nil, errStatus(http.StatusRequestEntityTooLarge, "file exceeds 50 MiB upload limit")
		}
		filename := firstNonEmptyStr(r.FormValue("filename"), header.Filename)
		ctype := firstNonEmptyStr(r.FormValue("content_type"), header.Header.Get("Content-Type"))
		if ctype == "" || ctype == "application/octet-stream" {
			ctype = firstNonEmptyStr(mime.TypeByExtension(filepath.Ext(filename)), ctype, http.DetectContentType(data))
		}
		return s.Brain.Store.SaveFileArtifact(r.Context(), strings.TrimSpace(r.FormValue("project_id")), strings.TrimSpace(r.FormValue("run_id")), filename, ctype, data)
	})
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxArtifactUploadBytes+1024*1024)
		inner(w, r)
	}
}

var artifactNameReplacer = strings.NewReplacer("\r", "", "\n", "", `"`, "_", `\`, "_", "/", "_")

func sanitizeArtifactFilename(name string) string {
	s := strings.TrimSpace(artifactNameReplacer.Replace(filepath.Base(strings.ReplaceAll(strings.NewReplacer("\r", "", "\n", "").Replace(name), `\`, "/"))))
	if s == "" || s == "." || s == ".." {
		return "artifact.bin"
	}
	return s
}

func isActiveWebMIME(mimeType string) bool {
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	if parsed, _, err := mime.ParseMediaType(mt); err == nil && parsed != "" {
		mt = strings.ToLower(parsed)
	} else {
		mt, _, _ = strings.Cut(mt, ";")
		mt = strings.TrimSpace(mt)
	}
	return mt == "text/html" || mt == "image/svg+xml" || mt == "application/xhtml+xml"
}

func (s *Server) serveArtifact(w http.ResponseWriter, r *http.Request, download bool) {
	id := r.PathValue("id")
	art, err := s.Brain.Store.GetArtifactMeta(r.Context(), id)
	var f *os.File
	if err == nil {
		f, err = os.Open(art.StoragePath)
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, os.ErrNotExist) {
			writeDomainError(w, http.StatusNotFound, fmt.Errorf("artifact %q not found", id))
			return
		}
		writeDomainError(w, http.StatusInternalServerError, err)
		return
	}
	defer f.Close()
	ctype, safeName := firstNonEmptyStr(art.MimeType, "application/octet-stream"), sanitizeArtifactFilename(art.Filename)
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("X-Pantheon-Artifact-SHA256", art.SHA256)
	if art.SHA256 != "" {
		h.Set("ETag", fmt.Sprintf("%q", art.SHA256))
	}
	if download {
		disp := "attachment"
		if r.URL.Query().Get("inline") == "1" && !isActiveWebMIME(ctype) {
			disp = "inline"
		}
		h.Set("Content-Disposition", fmt.Sprintf(`%s; filename="%s"`, disp, safeName))
	} else {
		h.Set("X-Pantheon-Artifact-Filename", safeName)
	}
	http.ServeContent(w, r, safeName, art.CreatedAt, f)
}

var previewFallbackMIME = map[string]string{".html": "text/html; charset=utf-8", ".js": "application/javascript; charset=utf-8", ".css": "text/css; charset=utf-8", ".svg": "image/svg+xml"}

func (s *Server) handlePreviewRun(w http.ResponseWriter, r *http.Request) {
	runID, cleanFile := strings.TrimSpace(r.PathValue("runID")), path.Clean(firstNonEmptyStr(strings.TrimPrefix(r.PathValue("path"), "/"), "index.html"))
	if runID == "" || cleanFile == "." || strings.HasPrefix(cleanFile, "..") || strings.HasPrefix(cleanFile, "/") {
		writeDomainError(w, http.StatusBadRequest, fmt.Errorf("invalid preview path"))
		return
	}
	run, err := s.Brain.Store.GetRun(r.Context(), runID)
	if err != nil || run == nil || run.Verdict == nil || run.Verdict.ArtifactID == "" {
		writeDomainError(w, http.StatusNotFound, fmt.Errorf("preview artifact not found for run %s", runID))
		return
	}
	_, raw, err := s.Brain.Store.ReadArtifact(r.Context(), run.Verdict.ArtifactID, 0, 0)
	var bundle struct {
		Files map[string]string `json:"files"`
	}
	if err != nil || json.Unmarshal(raw, &bundle) != nil || len(bundle.Files) == 0 {
		writeDomainError(w, http.StatusNotFound, fmt.Errorf("run %s has no previewable bundle files", runID))
		return
	}
	content, ok := bundle.Files[cleanFile]
	if !ok {
		for k, v := range bundle.Files {
			clean := path.Clean(strings.TrimPrefix(strings.TrimSpace(k), "/"))
			if clean == cleanFile || clean == "public/"+cleanFile || clean == "dist/"+cleanFile || clean == "web/"+cleanFile {
				content, ok = v, true
				break
			}
		}
	}
	if !ok {
		writeDomainError(w, http.StatusNotFound, fmt.Errorf("file %s not found in run %s preview", cleanFile, runID))
		return
	}
	ext := strings.ToLower(filepath.Ext(cleanFile))
	h := w.Header()
	h.Set("Content-Type", firstNonEmptyStr(mime.TypeByExtension(ext), previewFallbackMIME[ext], "text/plain; charset=utf-8"))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox allow-scripts allow-forms; default-src 'self' 'unsafe-inline' data: blob:;")
	h.Set("Cache-Control", "private, max-age=60")
	_, _ = w.Write([]byte(content))
}

// EnrichedTank augments a persisted brain.Tank with live quota windows, probe status, and rolling speed.
type EnrichedTank struct {
	brain.Tank
	Pool         string              `json:"pool,omitempty"`
	ProbeStatus  usage.QuotaStatus   `json:"probe_status,omitempty"`
	Stale        bool                `json:"stale,omitempty"`
	Windows      []usage.QuotaWindow `json:"windows,omitempty"`
	QuotaNote    string              `json:"quota_note,omitempty"`
	AvgTokPerSec float64             `json:"avg_tok_per_sec,omitempty"`
	LastTTFTMs   int64               `json:"last_ttft_ms,omitempty"`
}

// EnrichedTankUsage adds estimated API list-price value and subscription savings to TankUsage.
type EnrichedTankUsage struct {
	brain.TankUsage
	ListCostUSD float64 `json:"list_cost_usd"`
	SavedUSD    float64 `json:"saved_usd"`
}

func (s *Server) enrichTanksWithQuotas(tanks []brain.Tank) ([]EnrichedTank, []usage.PlanQuota) {
	now := time.Now().UTC()
	var snap map[string]usage.PlanQuota
	var ordered []usage.PlanQuota
	if s.Usage != nil {
		snap, ordered = s.Usage.Snapshot(), s.Usage.OrderedSnapshot()
	}
	out := make([]EnrichedTank, len(tanks))
	for i, t := range tanks {
		avgTokSec, lastTTFT := s.getModelSpeed(t.LogicalModel)
		et := EnrichedTank{Tank: t, Pool: usage.PoolForModel(t.LogicalModel), QuotaNote: usage.QuotaNoteForModel(t.LogicalModel), AvgTokPerSec: avgTokSec, LastTTFTMs: lastTTFT}
		if pq, ok := snap[et.Pool]; et.Pool != "" && ok && pq.Status != usage.StatusUnconfigured {
			et.RemainingPct, et.ResetAt, et.Windows = usage.EffectiveForModel(pq, t.LogicalModel, now)
			et.ProbeStatus, et.Stale = pq.Status, pq.Stale
		}
		out[i] = et
	}
	return out, nonNil(ordered)
}

func (s *Server) enrichedTankUsage(ctx context.Context) []EnrichedTankUsage {
	raw, _ := s.Brain.Store.ListTankUsage(ctx)
	out := make([]EnrichedTankUsage, len(raw))
	for i, u := range raw {
		listUSD := router.EstimateListCostUSD(u.LogicalModel, int(u.InputTokens), int(u.CachedTokens), int(u.OutputTokens))
		out[i] = EnrichedTankUsage{TankUsage: u, ListCostUSD: listUSD, SavedUSD: max(listUSD-u.CostUSD, 0)}
	}
	return out
}

func (s *Server) tanksSnapshotHandler(refresh bool) http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if refresh && s.Usage != nil {
			s.Usage.Refresh(r.Context())
		}
		tanks, err := s.Brain.Store.ListTanks(r.Context())
		if err != nil {
			return nil, err
		}
		enriched, quotas := s.enrichTanksWithQuotas(tanks)
		if refresh {
			s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "quotas"})
		}
		return map[string]any{
			"foreground_model": s.Router.ForegroundModel(), "status_line": s.Router.StatusLine(r.Context()),
			"tanks": enriched, "quotas": quotas, "usage": s.enrichedTankUsage(r.Context()),
		}, nil
	})
}

func (s *Server) handleSelectModel() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct{ Model string }) (any, error) {
		if strings.TrimSpace(req.Model) == "" {
			return nil, errStatus(http.StatusBadRequest, "model is required")
		}
		s.Router.SetForegroundModel(req.Model)
		_, _ = s.Router.SavePolicy(r.Context(), "global", router.RoleChat, req.Model, nil, true)
		payload := map[string]any{"foreground_model": s.Router.ForegroundModel(), "status_line": s.Router.StatusLine(r.Context())}
		s.Broker.Publish("STATE_DELTA", payload)
		return payload, nil
	})
}

func resolvePolicyScope(scope, projectID string) string {
	if s := strings.TrimSpace(scope); s != "" {
		return s
	}
	if pid := strings.TrimSpace(projectID); pid != "" {
		return "project:" + pid
	}
	return ""
}

func (s *Server) handleSavePolicy() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Scope        string   `json:"scope"`
		ProjectID    string   `json:"project_id"`
		Role         string   `json:"role"`
		PrimaryModel string   `json:"primary_model"`
		Fallbacks    []string `json:"fallbacks"`
		Enabled      bool     `json:"enabled"`
	}) (any, error) {
		scope := firstNonEmptyStr(resolvePolicyScope(req.Scope, req.ProjectID), "global")
		saved, err := s.Router.SavePolicy(r.Context(), scope, router.Role(req.Role), req.PrimaryModel, req.Fallbacks, req.Enabled)
		if err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "policy", "scope": scope, "role": saved.Role, "primary_model": saved.PrimaryModel})
		return map[string]any{"policy": saved}, nil
	})
}

func (s *Server) handleDeletePolicy() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		scope, role := resolvePolicyScope(r.URL.Query().Get("scope"), r.URL.Query().Get("project_id")), strings.TrimSpace(r.URL.Query().Get("role"))
		if scope == "" || role == "" {
			return nil, errStatus(http.StatusBadRequest, "scope and role query parameters are required")
		}
		if err := s.Brain.Store.DeleteModelPolicy(r.Context(), scope, role); err != nil {
			return nil, err
		}
		s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "policy", "scope": scope, "role": role, "deleted": true})
		return map[string]any{"deleted": true, "scope": scope, "role": role}, nil
	})
}

func (s *Server) handleGetScoreboard() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		rows, err := s.Brain.Store.ListScoreboard(r.Context())
		var actual, list, saved float64
		for _, row := range rows {
			actual, list, saved = actual+row.ActualSpendUSD, list+row.ListValueUSD, saved+row.SavingsUSD
		}
		return map[string]any{"rows": nonNil(rows), "totals": map[string]any{"actual_spend_usd": actual, "list_value_usd": list, "savings_usd": saved}}, err
	})
}

func (s *Server) handleCompareVote() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct{ Role, Model string }) (any, error) {
		if strings.TrimSpace(req.Model) == "" {
			return nil, errStatus(http.StatusBadRequest, "model is required")
		}
		if err := s.Brain.Store.RecordCompareWin(r.Context(), req.Role, req.Model); err != nil {
			return nil, err
		}
		s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "scoreboard", "compare_win_model": req.Model})
		return map[string]any{"recorded": true, "role": req.Role, "model": req.Model}, nil
	})
}

func (s *Server) handleCreateEvaluation() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, e brain.Evaluation) (any, error) {
		e.ProjectID = firstNonEmptyStr(e.ProjectID, "global")
		return e, s.Brain.Store.CreateEvaluation(r.Context(), &e)
	})
}

func parseLimitQuery(r *http.Request, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit"))); err == nil && n > 0 {
		return n
	}
	return def
}
