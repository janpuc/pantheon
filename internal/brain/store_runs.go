package brain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// --- Runs ---

const runCols = `id, task_id, project_id, engine, tank_id, role, model, route_reason, worker_driver, status, steps, input_tokens, cached_tokens, output_tokens, cost_usd, budget_json, verdict_json, started_at, finished_at, brief, status_reason, status_actor, status_changed_at, trace_id, mode, origin_json`

func scanRun(r rowScanner) (Run, error) {
	var run Run
	var budgetJSON, verdictJSON, originJSON string
	if err := r.Scan(&run.ID, &run.TaskID, &run.ProjectID, &run.Engine, &run.TankID, &run.Role, &run.Model, &run.RouteReason, &run.WorkerDriver, &run.Status, &run.Steps, &run.InputTokens, &run.CachedTokens, &run.OutputTokens, &run.CostUSD, &budgetJSON, &verdictJSON, &run.StartedAt, &run.FinishedAt, &run.Brief, &run.StatusReason, &run.StatusActor, &run.StatusChangedAt, &run.TraceID, &run.Mode, &originJSON); err != nil {
		return run, err
	}
	unmarshalInto(budgetJSON, &run.Budget)
	run.Verdict = unmarshalPtr[RunVerdict](verdictJSON)
	run.Origin = unmarshalPtr[RunOrigin](originJSON)
	if run.Status == "failed" || run.Status == "timed_out" {
		run.Error = run.StatusReason
		if run.Verdict != nil {
			run.Error = defaultStr(run.Verdict.Error, defaultStr(run.Verdict.Summary, run.Error))
		}
		run.Error = defaultStr(run.Error, "Pantheon could not finish this build.")
	}
	return run, nil
}

func (s *Store) UpsertRun(ctx context.Context, r *Run) error {
	setDefault(&r.ID, NewID())
	now := time.Now().UTC()
	setDefault(&r.StartedAt, now)
	setTerminalStatusMetadata(r.Status, "run", &r.StatusReason, &r.StatusActor, &r.StatusChangedAt, now)
	res, err := s.exec(ctx, `INSERT INTO runs (`+runCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
		role=CASE WHEN excluded.role != '' THEN excluded.role ELSE runs.role END,
		model=CASE WHEN excluded.model != '' THEN excluded.model ELSE runs.model END,
		route_reason=CASE WHEN excluded.route_reason != '' THEN excluded.route_reason ELSE runs.route_reason END,
		status=excluded.status, steps=(SELECT COUNT(*) FROM run_steps WHERE run_id=runs.id), input_tokens=excluded.input_tokens, cached_tokens=excluded.cached_tokens,
		output_tokens=excluded.output_tokens, cost_usd=excluded.cost_usd, verdict_json=excluded.verdict_json, finished_at=excluded.finished_at,
		status_reason=excluded.status_reason, status_actor=excluded.status_actor, status_changed_at=excluded.status_changed_at
		WHERE runs.status NOT IN ('cancelled', 'timed_out', 'failed', 'succeeded')`,
		r.ID, r.TaskID, r.ProjectID, r.Engine, r.TankID, r.Role, r.Model, r.RouteReason, r.WorkerDriver, r.Status, r.Steps, r.InputTokens, r.CachedTokens, r.OutputTokens, r.CostUSD, marshalJSON(r.Budget), marshalJSON(r.Verdict), r.StartedAt, r.FinishedAt, r.Brief, r.StatusReason, r.StatusActor, r.StatusChangedAt, r.TraceID, defaultRunMode(r.Mode), marshalJSON(r.Origin))
	if err := affectedStatus(res, err); err != nil {
		return err
	}
	s.notify(ctx, PulseRunUpdated, r.ProjectID, r.ID)
	return nil
}

// SetRunTokenTotals records cumulative usage without changing run status.
func (s *Store) SetRunTokenTotals(ctx context.Context, runID, projectID string, input, cached, output int) error {
	res, err := s.exec(ctx, `UPDATE runs SET input_tokens=?, cached_tokens=?, output_tokens=?
		WHERE id=? AND status IN ('queued', 'running', 'cancelled')
		AND (input_tokens != ? OR cached_tokens != ? OR output_tokens != ?)`,
		input, cached, output, runID, input, cached, output)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		s.notify(ctx, PulseRunUpdated, projectID, runID)
	}
	return nil
}

// FinalizeRun updates an active run without recreating a deleted row.
func (s *Store) FinalizeRun(ctx context.Context, r *Run) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE runs SET role=?, model=?, route_reason=?, status=?,
			steps=(SELECT COUNT(*) FROM run_steps WHERE run_id=runs.id), input_tokens=?, cached_tokens=?, output_tokens=?,
			cost_usd=?, verdict_json=?, finished_at=?, status_reason=?, status_actor=?, status_changed_at=?
			WHERE id=? AND status IN ('queued', 'running')`),
			r.Role, r.Model, r.RouteReason, r.Status, r.InputTokens, r.CachedTokens, r.OutputTokens,
			r.CostUSD, marshalJSON(r.Verdict), r.FinishedAt, r.StatusReason, r.StatusActor, r.StatusChangedAt, r.ID)
		if err := affectedStatus(res, err); err != nil || r.Status != "timed_out" {
			return err
		}
		_, err = tx.ExecContext(ctx, s.rebind(`UPDATE forge_changes SET status='failed', summary=?, status_reason=?,
			status_actor='system', status_changed_at=?, updated_at=? WHERE run_id=? AND status='forging'`),
			r.StatusReason, r.StatusReason, r.FinishedAt, r.FinishedAt, r.ID)
		return err
	})
	if err != nil {
		return err
	}
	s.notify(ctx, PulseRunUpdated, r.ProjectID, r.ID)
	if r.Status == "timed_out" {
		s.notify(ctx, PulseForgeUpdated, r.ProjectID, "chg-"+r.ID)
	}
	if r.Status == "timed_out" {
	}
	return nil
}

func (s *Store) ReserveQueuedRun(ctx context.Context, r *Run) error {
	return s.execErr(ctx, `INSERT INTO runs (id, task_id, project_id, engine, tank_id, role, model, route_reason, worker_driver, status, budget_json, started_at, brief, trace_id, mode, origin_json) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
		r.ID, r.TaskID, r.ProjectID, r.Engine, r.TankID, r.Role, r.Model, r.RouteReason, r.WorkerDriver, marshalJSON(r.Budget), r.StartedAt, r.Brief, r.TraceID, defaultRunMode(r.Mode), marshalJSON(r.Origin))
}

func defaultRunMode(mode string) string {
	if mode == "" {
		return "bundle"
	}
	return mode
}

func (s *Store) SetRunMode(ctx context.Context, id, mode string) error {
	return affectedStatus(s.exec(ctx, `UPDATE runs SET mode=? WHERE id=? AND status IN ('queued', 'running')`, mode, id))
}

func (s *Store) SetRunModeAndBudget(ctx context.Context, id, mode string, budget RunBudget) error {
	return affectedStatus(s.exec(ctx, `UPDATE runs SET mode=?, budget_json=? WHERE id=? AND status IN ('queued', 'running')`, mode, marshalJSON(budget), id))
}

func (s *Store) ActivateQueuedRun(ctx context.Context, id string) error {
	return affectedStatus(s.exec(ctx, `UPDATE runs SET status='running' WHERE id=? AND status='queued'`, id))
}

func (s *Store) GetRun(ctx context.Context, id string) (*Run, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+runCols+` FROM runs WHERE id = ?`, id), scanRun)
}

func (s *Store) ListRuns(ctx context.Context, projectID string, limit int) ([]Run, error) {
	if limit <= 0 {
		limit = 30
	}
	return queryFiltered(ctx, s, `SELECT `+runCols+` FROM runs`, `ORDER BY started_at DESC`, limit, scanRun, filterCond{"project_id = ?", projectID, projectID != ""})
}

func (s *Store) CancelRun(ctx context.Context, id, reason string) (*Run, error) {
	run, err := s.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	reason, now := statusReasonSentence(reason, "Cancelled by you."), time.Now().UTC()
	verdict := marshalJSON(&RunVerdict{Summary: reason, Error: reason})
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// Finalization records the run verdict before publishing its Forge change.
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE runs SET status='cancelled', finished_at=?, verdict_json=?, status_reason=?, status_actor='user', status_changed_at=? WHERE id=? AND (status IN ('queued', 'running') OR (status IN ('failed', 'succeeded') AND EXISTS (SELECT 1 FROM forge_changes WHERE run_id=runs.id AND status='forging')))`), now, verdict, reason, now, id)
		if err := affectedStatus(res, err); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.rebind(`UPDATE forge_changes SET prev_status=status, status='abandoned', status_reason=?, status_actor='user', status_changed_at=?, updated_at=? WHERE run_id=? AND status NOT IN ('abandoned', 'landed')`), reason, now, now, id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE run_steps SET status='cancelled', finished_at=?, summary=? WHERE run_id=? AND finished_at IS NULL AND status='running'`), now, reason, id); err != nil {
			return err
		}
		if _, err := s.resolveTasksForForgeChange(ctx, tx, run.ProjectID, id, "", "cancelled", now); err != nil {
			return err
		}
		return s.queueRunCancellation(ctx, tx, id)
	})
	if errors.Is(err, ErrStateChanged) {
		return s.GetRun(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	s.notify(ctx, PulseRunUpdated, run.ProjectID, id)
	s.notify(ctx, PulseForgeUpdated, run.ProjectID, "chg-"+id)
	s.notify(ctx, PulseRunStep, run.ProjectID, id)
	s.notify(ctx, PulseInboxUpdated, run.ProjectID, "")
	readCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer stop()
	out, err := s.GetRun(readCtx, id)
	if err == nil {
		// A cancellation is not a judgment on the change, and Code Mode can cancel runs,
		// so it never records a negative Forge lesson. Only a human discard does.
	}
	return out, err
}

func (s *Store) ReconcileStaleRuns(ctx context.Context, maxAge time.Duration) (int64, error) {
	if maxAge <= 0 {
		maxAge = 20 * time.Minute
	}
	now := time.Now().UTC()
	verdictJSON := marshalJSON(&RunVerdict{Success: false, Summary: "run timed out during stale run reconciliation", Error: "stale run exceeded maximum wall time"})
	cutoff := now.Add(-maxAge)
	res, err := s.exec(ctx, `UPDATE runs SET status='timed_out', finished_at=?, status_changed_at=?, status_actor='system', status_reason='Pantheon stopped this build after the time limit.', verdict_json=CASE WHEN verdict_json='' THEN ? ELSE verdict_json END WHERE status IN ('running', 'queued') AND started_at < ? AND NOT EXISTS (SELECT 1 FROM agents a WHERE a.id = runs.id AND a.status = 'running' AND a.lease_until > ?) AND NOT EXISTS (SELECT 1 FROM run_steps rs WHERE rs.run_id = runs.id AND COALESCE(rs.finished_at, rs.started_at) > ?)`, now, now, verdictJSON, cutoff, now, cutoff)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err == nil && n > 0 {
		s.notify(ctx, PulseRunUpdated, "", "")
	}
	return n, err
}

// --- Artifacts ---

const artifactCols = `id, project_id, run_id, filename, mime_type, size_bytes, sha256, storage_path, created_at`

func defaultFilenameForMime(rawID, mimeType string) string {
	for _, m := range [][2]string{{"json", ".json"}, {"markdown", ".md"}, {"csv", ".csv"}, {"html", ".html"}, {"png", ".png"}, {"jpeg", ".jpg"}, {"jpg", ".jpg"}, {"webp", ".webp"}, {"pdf", ".pdf"}} {
		if strings.Contains(mimeType, m[0]) {
			return "artifact-" + rawID + m[1]
		}
	}
	if strings.HasPrefix(mimeType, "text/") {
		return "artifact-" + rawID + ".txt"
	}
	return "artifact-" + rawID + ".bin"
}

func scanArtifact(r rowScanner) (Artifact, error) {
	var a Artifact
	if err := r.Scan(&a.ID, &a.ProjectID, &a.RunID, &a.Filename, &a.MimeType, &a.SizeBytes, &a.SHA256, &a.StoragePath, &a.CreatedAt); err != nil {
		return a, err
	}
	setDefault(&a.ContentType, a.MimeType)
	if rawID := strings.TrimPrefix(a.ID, "artifact://"); rawID != "" {
		a.DownloadURL = "/api/v1/artifacts/" + rawID + "/download"
		setDefault(&a.Filename, defaultFilenameForMime(rawID, a.MimeType))
	}
	return a, nil
}

func (s *Store) SaveArtifact(ctx context.Context, runID, mimeType string, data []byte) (*Artifact, error) {
	return s.SaveFileArtifact(ctx, "", runID, "", mimeType, data)
}

func (s *Store) SaveFileArtifact(ctx context.Context, projectID, runID, filename, mimeType string, data []byte) (*Artifact, error) {
	return s.saveFileArtifact(ctx, NewID(), projectID, runID, filename, mimeType, data, false)
}

// SaveRunOutputArtifact preserves the first artifact for an output slot across finalization retries.
func (s *Store) SaveRunOutputArtifact(ctx context.Context, projectID, runID, slot, filename, mimeType string, data []byte) (*Artifact, error) {
	rawID := "run-output-" + sha256Hex([]byte(runID+"\x00"+slot))
	if artifact, err := s.GetArtifactMeta(ctx, rawID); !errors.Is(err, sql.ErrNoRows) {
		return artifact, err
	}
	return s.saveFileArtifact(ctx, rawID, projectID, runID, filename, mimeType, data, true)
}

func (s *Store) saveFileArtifact(ctx context.Context, rawID, projectID, runID, filename, mimeType string, data []byte, stable bool) (*Artifact, error) {
	mimeType = defaultStr(mimeType, "application/octet-stream")
	cleanName := filepath.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/"))
	if cleanName == "." || cleanName == "/" || cleanName == ".." || cleanName == "" {
		cleanName = defaultFilenameForMime(rawID, mimeType)
	} else {
		cleanName = strings.Map(func(r rune) rune {
			if r < 32 || r == '"' || r == '\r' || r == '\n' {
				return '_'
			}
			return r
		}, cleanName)
	}
	path := filepath.Join(s.artifactDir, rawID)
	if stable {
		if err := writeRunOutputFile(path, data); err != nil {
			return nil, fmt.Errorf("write run output file: %w", err)
		}
		var err error
		data, err = os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read run output file: %w", err)
		}
	} else if err := os.WriteFile(path, data, 0o640); err != nil {
		return nil, fmt.Errorf("write artifact file: %w", err)
	}
	a := &Artifact{
		ID: "artifact://" + rawID, ProjectID: strings.TrimSpace(projectID), RunID: strings.TrimSpace(runID),
		Filename: cleanName, MimeType: mimeType, ContentType: mimeType, SizeBytes: int64(len(data)),
		SHA256: sha256Hex(data), DownloadURL: "/api/v1/artifacts/" + rawID + "/download", StoragePath: path, CreatedAt: time.Now().UTC(),
	}
	q := `INSERT INTO artifacts (` + artifactCols + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	if stable {
		q += ` ON CONFLICT(id) DO NOTHING`
	}
	if err := s.execErr(ctx, q, a.ID, a.ProjectID, a.RunID, a.Filename, a.MimeType, a.SizeBytes, a.SHA256, a.StoragePath, a.CreatedAt); err != nil {
		return nil, err
	}
	if stable {
		return s.GetArtifactMeta(ctx, a.ID)
	}
	return a, nil
}

func writeRunOutputFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".run-output-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	if err := os.Link(f.Name(), path); !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

func (s *Store) GetArtifactMeta(ctx context.Context, id string) (*Artifact, error) {
	if !strings.HasPrefix(id, "artifact://") {
		id = "artifact://" + id
	}
	return scanOne(s.queryRow(ctx, `SELECT `+artifactCols+` FROM artifacts WHERE id = ?`, id), scanArtifact)
}

func (s *Store) ListArtifacts(ctx context.Context, projectID string, limit int) ([]Artifact, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	pid := strings.TrimSpace(projectID)
	return queryFiltered(ctx, s, `SELECT `+artifactCols+` FROM artifacts`, `ORDER BY created_at DESC, id DESC`, limit, scanArtifact, filterCond{"project_id = ?", pid, pid != ""})
}

func (s *Store) ReadArtifact(ctx context.Context, id string, offset, limit int) (*Artifact, []byte, error) {
	a, err := s.GetArtifactMeta(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(a.StoragePath)
	if err != nil {
		return nil, nil, err
	}
	if offset = max(offset, 0); offset > len(data) {
		return a, []byte{}, nil
	}
	end := len(data)
	if limit > 0 {
		end = min(offset+limit, end)
	}
	return a, data[offset:end], nil
}
