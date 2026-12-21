package protocol

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/telemetry"
	"github.com/janpuc/pantheon/internal/workflow"
)

func (s *Server) forge() *forge.Manager {
	s.forgeOnce.Do(func() {
		if s.Forge == nil && s.Brain != nil && s.Brain.Store != nil {
			reposDir := strings.TrimSpace(os.Getenv("PANTHEON_REPOS_DIR"))
			if reposDir == "" {
				reposDir = filepath.Join(os.TempDir(), "pantheon-repos")
			}
			s.Forge = forge.NewManager(s.Brain.Store, reposDir, os.Getenv("PANTHEON_GITHUB_TOKEN"), s.Logger)
		}
	})
	return s.Forge
}

// publishForgeChange announces a Forge transition and marks the status snapshot dirty
// so a later read never observes the previous change counters.
func (s *Server) publishForgeChange(payload map[string]any) {
	s.markStatusDirty()
	s.Broker.Publish("FORGE_UPDATED", payload)
}

func (s *Server) handleListForgeChanges() http.HandlerFunc {
	return listEP("changes", func(r *http.Request) ([]forgeListRow, error) {
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		if spaceID == "" {
			spaceID = strings.TrimSpace(r.URL.Query().Get("project_id"))
		}
		status := brain.ForgeChangeStatus(strings.TrimSpace(r.URL.Query().Get("status")))
		return s.listForgeRows(r.Context(), spaceID, status, parseLimitQuery(r, 80))
	})
}

func forgeRequestReference(r *http.Request, param string) string {
	return brain.QualifyForgeReference(r.PathValue(param), r.URL.Query().Get("space_id"))
}

func (s *Server) handleGetForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.GetForgeChange(r.Context(), id)
		return ch, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
	})
}

func (s *Server) handleForgeDeliveryEvents() http.HandlerFunc {
	return listEP("events", func(r *http.Request) ([]brain.DeliveryEvent, error) {
		id := forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.GetForgeChange(r.Context(), id)
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		return s.Brain.Store.ListDeliveryEvents(r.Context(), ch.ID)
	})
}

func (s *Server) handleSyncForgeChange() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, ch brain.ForgeChange) (any, error) {
		if strings.TrimSpace(ch.SpaceID) == "" {
			return nil, errStatus(http.StatusBadRequest, "space_id is required")
		}
		if strings.TrimSpace(ch.Title) == "" {
			return nil, errStatus(http.StatusBadRequest, "title is required")
		}
		synced, err := s.forge().SyncChange(r.Context(), &ch)
		if err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		s.publishForgeChange(map[string]any{"change_id": synced.ID, "space_id": synced.SpaceID, "status": synced.Status})
		return synced, nil
	})
}

func (s *Server) handleLandForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		start := time.Now()
		id := forgeRequestReference(r, "id")
		ctx, sp := telemetry.StartSpan(r.Context(), "forge.land", map[string]any{"change_id": id})
		res, err := s.forge().LandChangeAs(ctx, id, "human")
		dur := time.Since(start)
		if err != nil {
			sp.End(err)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, forgeActionError(err)
		}
		sp.SetAttr("space_id", res.Change.SpaceID)
		sp.SetAttr("symbols_indexed", res.SymbolsIndexed)
		sp.End(nil)
		if s.Metrics != nil && s.Metrics.Telemetry != nil {
			s.Metrics.Telemetry.ObserveForgeLand(dur)
		}
		s.Logger.Info("forge_action",
			"trace_id", telemetry.TraceIDFromContext(ctx),
			"action", "land",
			"change_id", res.Change.ID,
			"space_id", res.Change.SpaceID,
			"status", res.Change.Status,
			"symbols_indexed", res.SymbolsIndexed,
			"duration_ms", dur.Milliseconds(),
		)
		s.publishForgeChange(map[string]any{"change_id": res.Change.ID, "space_id": res.Change.SpaceID, "status": res.Change.Status, "action": "land"})
		s.Broker.Publish("INBOX_UPDATED", map[string]any{"space_id": res.Change.SpaceID, "resolved": true})
		s.refreshForgeMetrics(ctx)
		return res, nil
	})
}

func (s *Server) handleUndoForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		start := time.Now()
		id := forgeRequestReference(r, "id")
		ctx, sp := telemetry.StartSpan(r.Context(), "forge.undo", map[string]any{"change_id": id})
		ch, err := s.forge().UndoChange(ctx, id)
		if err != nil {
			sp.End(err)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		sp.SetAttr("space_id", ch.SpaceID)
		sp.End(nil)
		if proj, perr := s.Brain.Store.GetProject(ctx, ch.SpaceID); perr == nil && proj != nil && strings.TrimSpace(proj.MirrorURL()) != "" {
			head, _ := s.forge().HeadCommit(ctx, ch.SpaceID)
			data, _ := json.Marshal(map[string]any{
				"space_id": ch.SpaceID, "change_id": ch.ID, "run_id": ch.RunID, "agent_id": ch.RunID,
				"commit": head, "reverted_commit": head, "summary": "Undid the published change with a forward revert commit.",
			})
			if _, eerr := s.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: ch.SpaceID, AgentID: ch.RunID, RunID: ch.RunID, Kind: brain.EventResultUndone, Data: data}); eerr != nil && s.Logger != nil {
				s.Logger.Warn("append undo event failed", "change_id", ch.ID, "err", eerr)
			}
		}
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(ctx), "action", "undo", "change_id", ch.ID, "space_id", ch.SpaceID, "status", ch.Status, "duration_ms", time.Since(start).Milliseconds())
		s.publishForgeChange(map[string]any{"change_id": ch.ID, "space_id": ch.SpaceID, "status": ch.Status, "action": "undo"})
		s.refreshForgeMetrics(ctx)
		return map[string]any{"change": ch}, nil
	})
}

func (s *Server) handleAbandonForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		start := time.Now()
		id := forgeRequestReference(r, "id")
		ctx, sp := telemetry.StartSpan(r.Context(), "forge.abandon", map[string]any{"change_id": id})
		ch, err := s.Brain.Store.GetForgeChange(ctx, id)
		if err == nil && ch.RunID != "" {
			if run, lookupErr := s.Brain.Store.GetRun(ctx, ch.RunID); lookupErr == nil && (run.Status == "queued" || run.Status == "running") {
				cancel := s.Brain.Store.CancelRun
				if s.Workflows != nil {
					cancel = s.Workflows.CancelRun
				}
				_, err = cancel(ctx, run.ID, "Abandoned by you while the build was running.")
			}
		}
		if err == nil {
			ch, err = s.forge().AbandonChange(ctx, ch.ID)
		}
		if err != nil {
			sp.End(err)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, forgeActionError(err)
		}
		sp.SetAttr("space_id", ch.SpaceID)
		sp.End(nil)
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(ctx), "action", "abandon", "change_id", ch.ID, "space_id", ch.SpaceID, "status", ch.Status, "duration_ms", time.Since(start).Milliseconds())
		s.publishForgeChange(map[string]any{"change_id": ch.ID, "space_id": ch.SpaceID, "status": ch.Status, "action": "abandon"})
		s.Broker.Publish("INBOX_UPDATED", map[string]any{"space_id": ch.SpaceID, "resolved": true})
		s.refreshForgeMetrics(ctx)
		return map[string]any{"change": ch}, nil
	})
}

func (s *Server) handleResolveForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		start := time.Now()
		id := forgeRequestReference(r, "id")
		req := decodeOptionalJSON[struct {
			Notes string `json:"notes"`
		}](r)
		ctx, sp := telemetry.StartSpan(r.Context(), "forge.resolve", map[string]any{"change_id": id})
		ch, err := s.forge().ResolveChange(ctx, id, req.Notes)
		if err != nil {
			sp.End(err)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, forgeActionError(err)
		}
		sp.SetAttr("space_id", ch.SpaceID)
		sp.End(nil)
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(ctx), "action", "resolve", "change_id", ch.ID, "space_id", ch.SpaceID, "status", ch.Status, "duration_ms", time.Since(start).Milliseconds())
		s.publishForgeChange(map[string]any{"change_id": ch.ID, "space_id": ch.SpaceID, "status": ch.Status, "action": "resolve"})
		s.Broker.Publish("INBOX_UPDATED", map[string]any{"space_id": ch.SpaceID, "resolved": true})
		s.refreshForgeMetrics(ctx)
		return map[string]any{"change": ch}, nil
	})
}

func (s *Server) handleSearchSpaceSymbols() http.HandlerFunc {
	return listEP("symbols", func(r *http.Request) ([]brain.SpaceSymbol, error) {
		spaceID := strings.TrimSpace(r.PathValue("id"))
		if spaceID == "" {
			return nil, errStatus(http.StatusBadRequest, "space id is required")
		}
		return s.Brain.Store.SearchSpaceSymbols(r.Context(), spaceID, r.URL.Query().Get("q"), parseLimitQuery(r, 30))
	})
}

func (s *Server) handleGetForgeXRay() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		ctx, id := r.Context(), forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.GetForgeChange(ctx, id)
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		events, err := s.Brain.Store.ListXRayEvents(ctx, ch.ID, ch.RunID, parseLimitQuery(r, 200))
		if err != nil {
			return nil, err
		}
		summary, err := s.Brain.Store.SummarizeForgeXRay(ctx, ch.ID, ch.RunID)
		return map[string]any{"events": nonNil(events), "summary": summary}, err
	})
}

func (s *Server) handleFreezeForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := forgeRequestReference(r, "id")
		req := decodeOptionalJSON[struct {
			StepNum int `json:"step_num"`
		}](r)
		res, err := s.forge().FreezeChange(r.Context(), id, s.blobs(), forge.FreezeInput{StepNum: req.StepNum})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(r.Context()), "action", "freeze", "change_id", res.Change.ID, "space_id", res.Change.SpaceID, "status", res.Change.Status)
		s.publishForgeChange(map[string]any{"change_id": res.Change.ID, "space_id": res.Change.SpaceID, "status": res.Change.Status, "action": "freeze"})
		s.refreshForgeMetrics(r.Context())
		return res, nil
	})
}

func (s *Server) handleResumeForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := forgeRequestReference(r, "id")
		res, err := s.forge().ResumeChange(r.Context(), id)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(r.Context()), "action", "resume", "change_id", res.Change.ID, "space_id", res.Change.SpaceID, "status", res.Change.Status)
		s.publishForgeChange(map[string]any{"change_id": res.Change.ID, "space_id": res.Change.SpaceID, "status": res.Change.Status, "action": "resume"})
		s.refreshForgeMetrics(r.Context())
		return res, nil
	})
}

func (s *Server) handleListForgeCheckpoints() http.HandlerFunc {
	return listEP("checkpoints", func(r *http.Request) ([]brain.ForgeCheckpoint, error) {
		id := forgeRequestReference(r, "id")
		if id == "" {
			return nil, errStatus(http.StatusBadRequest, "change id is required")
		}
		ch, err := s.Brain.Store.GetForgeChange(r.Context(), id)
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		return s.Brain.Store.ListForgeCheckpoints(r.Context(), ch.ID, parseLimitQuery(r, 50))
	})
}

func (s *Server) handleForkForgeChange() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, in forge.ForkInput) (any, error) {
		id := forgeRequestReference(r, "id")
		forked, err := s.forge().ForkChange(r.Context(), id, in)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, wrapNotFound(err, "forge change", id, http.StatusNotFound)
			}
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		s.Logger.Info("forge_action", "trace_id", telemetry.TraceIDFromContext(r.Context()), "action", "fork", "change_id", forked.ID, "space_id", forked.SpaceID, "status", forked.Status, "parent_id", id)
		s.publishForgeChange(map[string]any{"change_id": forked.ID, "space_id": forked.SpaceID, "status": forked.Status, "action": "fork", "parent_id": id})
		s.refreshForgeMetrics(r.Context())
		return map[string]any{"change": forked}, nil
	})
}

func forgeActionError(err error) error {
	if errors.Is(err, brain.ErrStateChanged) {
		return wrapErr(http.StatusConflict, err)
	}
	return wrapErr(http.StatusBadRequest, err)
}

func (s *Server) retryForgeInput(ctx context.Context, ch *brain.ForgeChange, suppliedBrief, model string, role router.Role) (workflow.RunInput, error) {
	if s.Workflows == nil || s.Workflows.Router == nil {
		return workflow.RunInput{}, errStatus(http.StatusServiceUnavailable, "The worker is not available.")
	}
	brief := ch.Brief
	// The prior run's budget is deliberately not copied. A failed auto run records the
	// bundle-attempt MaxSteps of 3, and reusing it makes the retried agent reject work after
	// three turns. Leaving Budget zero lets StartRun resolve fresh mode and agent defaults.
	if run, err := s.Brain.Store.GetRun(ctx, ch.RunID); err == nil {
		brief = firstNonEmptyStr(brief, run.Brief)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return workflow.RunInput{}, err
	}
	if strings.TrimSpace(brief) == "" {
		brief = strings.TrimSpace(suppliedBrief)
		if brief == "" {
			return workflow.RunInput{}, errStatus(http.StatusConflict, "The original brief was not saved. Supply the brief with this request.")
		}
	}
	if model != "" {
		cfg, found := s.Workflows.Router.ModelConfigFor(model)
		if !found || !cfg.IsEnabled() {
			return workflow.RunInput{}, errStatus(http.StatusConflict, "This model is no longer available for a build.")
		}
		if s.Workflows.Router.IsFrontier(model) {
			role = router.RoleDeep
		}
	}
	return workflow.RunInput{ProjectID: ch.SpaceID, Brief: brief, Title: ch.Title, Model: model, Role: string(role), RetryOf: ch.ID}, nil
}

func (s *Server) handleRetryForgeChange() http.HandlerFunc {
	return ep(http.StatusAccepted, func(r *http.Request) (any, error) {
		ctx, id := r.Context(), forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.GetForgeChange(ctx, id)
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		if ch.Status != brain.ForgeStatusFailed && ch.Status != brain.ForgeStatusAbandoned && ch.Status != brain.ForgeStatusDeclined {
			return nil, errStatus(http.StatusConflict, "Only failed, abandoned or declined changes can be retried here.")
		}
		var request struct {
			Model string `json:"model"`
			Brief string `json:"brief"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil && !errors.Is(err, io.EOF) {
			return nil, errStatus(http.StatusBadRequest, "The retry request is not valid JSON.")
		}
		in, err := s.retryForgeInput(ctx, ch, request.Brief, strings.TrimSpace(request.Model), router.RoleCode)
		if err != nil {
			return nil, err
		}
		run, err := s.Workflows.StartRun(ctx, in)
		if err != nil {
			return nil, err
		}
		retry, err := s.Brain.Store.GetForgeChangeByRun(ctx, run.ID)
		return map[string]any{"change": retry, "run": run}, err
	})
}

// forgeRescueBrief puts the failed attempt ahead of the original brief so a rescued run
// starts from what the last attempt left instead of from nothing.
func forgeRescueBrief(ch *brain.ForgeChange, original, note string) string {
	var b strings.Builder
	b.WriteString("Rescue summary for change " + firstNonEmptyStr(strings.TrimSpace(ch.DisplayID), ch.ID))
	if title := strings.TrimSpace(ch.Title); title != "" {
		b.WriteString(" \"" + title + "\"")
	}
	b.WriteString(".\n")
	b.WriteString("Failure reason: " + firstNonEmptyStr(strings.TrimSpace(ch.StatusReason), "the previous run did not record a reason") + "\n")
	writeRescueFileList(&b, "Seeded modified files", sortedMapKeys(ch.Files))
	writeRescueFileList(&b, "Seeded deleted files", sortedCopy(ch.DeletedFiles))
	if n := strings.TrimSpace(note); n != "" {
		b.WriteString("Note from the user: " + n + "\n")
	}
	b.WriteString("\nOriginal brief:\n" + strings.TrimSpace(original))
	return b.String()
}

func writeRescueFileList(b *strings.Builder, label string, names []string) {
	if len(names) == 0 {
		b.WriteString(label + ": none\n")
		return
	}
	b.WriteString(label + ":\n")
	for _, name := range names {
		b.WriteString("- " + name + "\n")
	}
}

// sortedCopy returns the names in a stable order so the rescue brief reads the same twice.
func sortedCopy(names []string) []string {
	out := append([]string(nil), names...)
	slices.Sort(out)
	return out
}

// sortedMapKeys returns the keys of a file map in a stable order.
func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// handleRescueForgeChange starts a new run for a failed change, seeded with the files the
// failed run left so its work survives in the fresh workspace.
func (s *Server) handleRescueForgeChange() http.HandlerFunc {
	return ep(http.StatusAccepted, func(r *http.Request) (any, error) {
		ctx, id := r.Context(), forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.GetForgeChange(ctx, id)
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		if ch.Status != brain.ForgeStatusFailed && ch.Status != brain.ForgeStatusAbandoned && ch.Status != brain.ForgeStatusDeclined {
			return nil, errStatus(http.StatusConflict, "Only failed, abandoned or declined changes can be rescued here.")
		}
		var request struct {
			Note  string `json:"note"`
			Model string `json:"model"`
			Brief string `json:"brief"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil && !errors.Is(err, io.EOF) {
			return nil, errStatus(http.StatusBadRequest, "The rescue request is not valid JSON.")
		}
		in, err := s.retryForgeInput(ctx, ch, request.Brief, strings.TrimSpace(request.Model), router.RoleCode)
		if err != nil {
			return nil, err
		}
		in.SeedFiles = make(map[string]string, len(ch.Files))
		for name, content := range ch.Files {
			in.SeedFiles[name] = content
		}
		in.SeedDeleted = append([]string(nil), ch.DeletedFiles...)
		in.Brief = forgeRescueBrief(ch, in.Brief, request.Note)
		run, err := s.Workflows.StartRun(ctx, in)
		if err != nil {
			return nil, err
		}
		rescued, err := s.Brain.Store.GetForgeChangeByRun(ctx, run.ID)
		return map[string]any{"change": rescued, "run": run}, err
	})
}

func (s *Server) handlePushSpace() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if s.Forge == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "forge is not configured")
		}
		id := strings.TrimSpace(r.PathValue("id"))
		req := decodeOptionalJSON[struct {
			Repo string `json:"repo"`
		}](r)
		repo := firstNonEmptyStr(strings.TrimSpace(req.Repo), strings.TrimSpace(r.URL.Query().Get("repo")))
		res, err := s.Forge.PushSpaceRepo(r.Context(), id, repo)
		if err != nil {
			return nil, wrapNotFound(err, "space", id, http.StatusBadGateway)
		}
		return res, nil
	})
}

// handleSyncSpace fast-forwards the Space's local main (or one/all attached repos) from its upstream Git remote.
func (s *Server) handleSyncSpace() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if s.Forge == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "forge is not configured")
		}
		id := strings.TrimSpace(r.PathValue("id"))
		req := decodeOptionalJSON[struct {
			Repo string `json:"repo"`
		}](r)
		repo := firstNonEmptyStr(strings.TrimSpace(req.Repo), strings.TrimSpace(r.URL.Query().Get("repo")))
		res, err := s.Forge.SyncSpaceRepo(r.Context(), id, repo)
		if err != nil {
			return nil, wrapNotFound(err, "space", id, http.StatusBadGateway)
		}
		return res, nil
	})
}

// handleTagSpace pushes the Space's main branch (or a specified attached repo) and an annotated version tag upstream.
func (s *Server) handleTagSpace() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if s.Forge == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "forge is not configured")
		}
		id := strings.TrimSpace(r.PathValue("id"))
		var req struct {
			Repo    string `json:"repo"`
			Tag     string `json:"tag"`
			Message string `json:"message"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, errStatus(http.StatusBadRequest, "The tag request is not valid JSON.")
		}
		tag := strings.TrimSpace(req.Tag)
		if !forge.ValidVersionTag(tag) {
			return nil, errStatus(http.StatusBadRequest, "The tag must be a version such as v1.2.3.")
		}
		res, err := s.Forge.TagSpaceRepo(r.Context(), id, strings.TrimSpace(req.Repo), tag, req.Message)
		if err != nil {
			return nil, wrapNotFound(err, "space", id, http.StatusBadGateway)
		}
		return res, nil
	})
}

func (s *Server) handleRestoreForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		ctx, id := r.Context(), forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.RestoreForgeChange(ctx, id)
		if errors.Is(err, brain.ErrStateChanged) {
			return nil, errStatus(http.StatusConflict, "This change cannot be restored. Retry the build instead.")
		}
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		s.Broker.Publish("FORGE_UPDATED", map[string]any{"change_id": ch.ID, "space_id": ch.SpaceID, "status": ch.Status, "action": "restore"})
		if ch.Gate != nil {
			s.Broker.Publish("INBOX_UPDATED", map[string]any{"space_id": ch.SpaceID, "task_id": ch.Gate.TaskID})
		}
		return map[string]any{"change": ch}, nil
	})
}

type forgeListRow struct {
	brain.ForgeChange
	FileCount   int               `json:"file_count"`
	Model       string            `json:"model,omitempty"`
	Tier        string            `json:"tier,omitempty"`
	RouteReason string            `json:"route_reason,omitempty"`
	StepDone    int               `json:"step_done"`
	StepTotal   int               `json:"step_total"`
	CurrentStep string            `json:"current_step,omitempty"`
	ElapsedMs   *int64            `json:"elapsed_ms,omitempty"`
	Tokens      int               `json:"tokens,omitempty"`
	Checks      []brain.CheckFact `json:"checks,omitempty"`
}

func (s *Server) listForgeRows(ctx context.Context, spaceID string, status brain.ForgeChangeStatus, limit int) ([]forgeListRow, error) {
	changes, err := s.Brain.Store.ListForgeChangeSummaries(ctx, spaceID, status, limit)
	if err != nil {
		return nil, err
	}
	out := make([]forgeListRow, 0, len(changes))
	now := time.Now()
	for _, ch := range changes {
		row := forgeListRow{
			ForgeChange: ch.ForgeChange, FileCount: ch.FileCount, StepTotal: len(workerStepPlan),
			Model: ch.Model, RouteReason: ch.RouteReason, StepDone: ch.StepDone, CurrentStep: ch.CurrentStep,
			Tokens: ch.Tokens, Checks: ch.Checks,
		}
		if ch.RunStarted != nil {
			end := now
			if ch.RunFinished != nil {
				end = *ch.RunFinished
			}
			elapsed := max(0, end.Sub(*ch.RunStarted).Milliseconds())
			row.ElapsedMs = &elapsed
		}
		if s.Router != nil && row.Model != "" {
			row.Tier = string(s.Router.ModelTier(row.Model))
		}
		out = append(out, row)
	}
	return out, nil
}

func (s *Server) mouthForgeContext(ctx context.Context, spaceID string) string {
	if s.Forge == nil || spaceID == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	var state strings.Builder
	if log, err := s.Forge.GitLog(ctx, spaceID, 1); err == nil {
		if commit, subject, ok := strings.Cut(strings.TrimSpace(log), "\t"); ok {
			fmt.Fprintf(&state, "main HEAD %s %q\n", commit, truncateUTF8Bytes(subject, 160))
		}
	}
	if changes, err := s.Brain.Store.RecentForgeChanges(ctx, spaceID, 8); err == nil {
		for _, ch := range changes {
			title := truncateUTF8Bytes(router.RedactSecrets(ch.Title), 96)
			age := max(0, time.Since(ch.UpdatedAt)).Round(time.Second)
			fmt.Fprintf(&state, "%s %q %s %s ago\n", brain.ForgeDisplayID(ch.Number), title, ch.Status, age)
		}
	}
	if state.Len() == 0 {
		return ""
	}
	return "<space_forge_state>\n" + state.String() + "</space_forge_state>"
}

// spacesOverview gives the global chat one line per Space: its stage, the work in it and what
// waits on you. A Space's own conversation stays in that Space.
func (s *Server) spacesOverview(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	projects, err := s.listProjectsWithNextAction(ctx)
	if err != nil || len(projects) == 0 {
		return ""
	}
	slices.SortFunc(projects, func(a, b brain.Project) int { return b.LastTouchedAt.Compare(a.LastTouchedAt) })
	var out strings.Builder
	for _, p := range projects[:min(len(projects), 20)] {
		parts := []string{p.StageLabel}
		if changes, err := s.Brain.Store.RecentForgeChanges(ctx, p.ID, 4); err == nil {
			for _, ch := range changes {
				title := truncateUTF8Bytes(router.RedactSecrets(ch.Title), 80)
				parts = append(parts, fmt.Sprintf("%s %q %s", brain.ForgeDisplayID(ch.Number), title, ch.Status))
			}
		}
		if blocked, err := s.Brain.Store.ListOpenBlockedItems(ctx, p.ID); err == nil && len(blocked) > 0 {
			parts = append(parts, fmt.Sprintf("%d waiting on the user", len(blocked)))
		}
		fmt.Fprintf(&out, "- %s: %s\n", p.ID, strings.Join(parts, ", "))
	}
	return "<spaces>\n" + out.String() + "</spaces>"
}

func (s *Server) deployGitHandler(git http.Handler) http.Handler {
	operatorGit := s.Auth.Middleware(git)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		credential, hasCredential := auth.DeployGitCredential(r)
		if !hasCredential {
			operatorGit.ServeHTTP(w, r)
			return
		}
		repo, endpoint, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/git/"), "/")
		spaceID, hasGitSuffix := strings.CutSuffix(repo, ".git")
		read := (r.Method == http.MethodGet && endpoint == "info/refs" && r.URL.Query().Get("service") == "git-upload-pack") ||
			(r.Method == http.MethodPost && endpoint == "git-upload-pack")
		if !read || !hasGitSuffix || !forge.ValidSpaceID(spaceID) || s.Workflows == nil || !s.Workflows.LiveApps.Enabled ||
			!s.Workflows.LiveApps.Credentials.Valid(spaceID, credential) {
			http.Error(w, "deploy credential does not authorize this request", http.StatusForbidden)
			return
		}
		if _, err := s.Brain.Store.GetProject(r.Context(), spaceID); err != nil {
			http.Error(w, "Space is unavailable", http.StatusNotFound)
			return
		}
		git.ServeHTTP(w, r)
	})
}
