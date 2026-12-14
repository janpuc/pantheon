package brain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func (s *Store) ensureV09Schema(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS model_policies (
			scope TEXT NOT NULL,
			role TEXT NOT NULL,
			primary_model TEXT NOT NULL DEFAULT '',
			fallbacks_json TEXT NOT NULL DEFAULT '[]',
			enabled BOOLEAN NOT NULL DEFAULT TRUE,
			updated_at TIMESTAMP NOT NULL,
			PRIMARY KEY (scope, role)
		)`,
		`CREATE TABLE IF NOT EXISTS scoreboard_stats (
			role TEXT NOT NULL,
			model TEXT NOT NULL,
			runs BIGINT NOT NULL DEFAULT 0,
			passes BIGINT NOT NULL DEFAULT 0,
			total_steps BIGINT NOT NULL DEFAULT 0,
			speed_samples BIGINT NOT NULL DEFAULT 0,
			sum_tok_per_sec DOUBLE PRECISION NOT NULL DEFAULT 0,
			sum_ttft_ms DOUBLE PRECISION NOT NULL DEFAULT 0,
			compare_wins BIGINT NOT NULL DEFAULT 0,
			actual_spend_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
			list_value_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
			updated_at TIMESTAMP NOT NULL,
			PRIMARY KEY (role, model)
		)`,
		`CREATE TABLE IF NOT EXISTS run_steps (
			id TEXT PRIMARY KEY,
			run_id TEXT NOT NULL,
			project_id TEXT NOT NULL DEFAULT '',
			seq INTEGER NOT NULL DEFAULT 0,
			step_name TEXT NOT NULL,
			phase TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'running',
			role TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			route_reason TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			files_json TEXT NOT NULL DEFAULT '[]',
			stdout_tail TEXT NOT NULL DEFAULT '',
			stderr_tail TEXT NOT NULL DEFAULT '',
			tokens_per_sec DOUBLE PRECISION NOT NULL DEFAULT 0,
			elapsed_ms BIGINT NOT NULL DEFAULT 0,
			started_at TIMESTAMP NOT NULL,
			finished_at TIMESTAMP NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_run_steps_run_seq ON run_steps(run_id, seq)`,
		`CREATE TABLE IF NOT EXISTS run_steers (
			id TEXT PRIMARY KEY,
			run_id TEXT NOT NULL,
			message TEXT NOT NULL,
			created_at TIMESTAMP NOT NULL,
			applied_at TIMESTAMP NULL,
			applied_step TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_run_steers_run_created ON run_steers(run_id, created_at)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec v09 migration: %w\nSQL: %s", err, stmt)
		}
	}
	// Idempotent column additions for existing databases.
	_, _ = s.db.ExecContext(ctx, `ALTER TABLE projects ADD COLUMN resume_json TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.ExecContext(ctx, `ALTER TABLE runs ADD COLUMN role TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.ExecContext(ctx, `ALTER TABLE runs ADD COLUMN route_reason TEXT NOT NULL DEFAULT ''`)
	return nil
}

// --- Project Resume Header ---

func (s *Store) UpdateProjectResume(ctx context.Context, projectID string, resume ProjectResume) error {
	if strings.TrimSpace(projectID) == "" {
		return nil
	}
	if resume.UpdatedAt.IsZero() {
		resume.UpdatedAt = time.Now().UTC()
	}
	b, err := json.Marshal(resume)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `UPDATE projects SET resume_json = ?, updated_at = ? WHERE id = ?`, string(b), resume.UpdatedAt, projectID)
	return err
}

// --- 5-Role Model Policies ---

func (s *Store) UpsertModelPolicy(ctx context.Context, p ModelPolicy) error {
	scope := strings.TrimSpace(p.Scope)
	if scope == "" {
		scope = "global"
	}
	role := strings.ToLower(strings.TrimSpace(p.Role))
	if role == "" {
		return fmt.Errorf("policy role is required")
	}
	now := time.Now().UTC()
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = now
	}
	fb := p.Fallbacks
	if fb == nil {
		fb = []string{}
	}
	fbJSON, _ := json.Marshal(fb)
	_, err := s.exec(ctx, `
		INSERT INTO model_policies (scope, role, primary_model, fallbacks_json, enabled, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope, role) DO UPDATE SET
			primary_model = excluded.primary_model,
			fallbacks_json = excluded.fallbacks_json,
			enabled = excluded.enabled,
			updated_at = excluded.updated_at
	`, scope, role, strings.TrimSpace(p.PrimaryModel), string(fbJSON), p.Enabled, p.UpdatedAt)
	return err
}

func (s *Store) ListModelPolicies(ctx context.Context, scope string) ([]ModelPolicy, error) {
	q := `SELECT scope, role, primary_model, fallbacks_json, enabled, updated_at FROM model_policies`
	var args []any
	if strings.TrimSpace(scope) != "" {
		q += ` WHERE scope = ?`
		args = append(args, strings.TrimSpace(scope))
	}
	q += ` ORDER BY scope ASC, role ASC`
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelPolicy
	for rows.Next() {
		var p ModelPolicy
		var fbJSON string
		if err := rows.Scan(&p.Scope, &p.Role, &p.PrimaryModel, &fbJSON, &p.Enabled, &p.UpdatedAt); err != nil {
			return nil, err
		}
		if fbJSON != "" {
			_ = json.Unmarshal([]byte(fbJSON), &p.Fallbacks)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DeleteModelPolicy(ctx context.Context, scope, role string) error {
	_, err := s.exec(ctx, `DELETE FROM model_policies WHERE scope = ? AND role = ?`, strings.TrimSpace(scope), strings.ToLower(strings.TrimSpace(role)))
	return err
}

// --- Personal Scoreboard ---

// ScoreboardSample records one observed turn or run outcome for (role, model).
type ScoreboardSample struct {
	Role           string
	Model          string
	Passed         bool
	Steps          int
	TokPerSec      float64
	TTFTMs         int64
	ActualSpendUSD float64
	ListValueUSD   float64
}

func (s *Store) RecordScoreboardSample(ctx context.Context, sample ScoreboardSample) error {
	role := strings.ToLower(strings.TrimSpace(sample.Role))
	model := strings.TrimSpace(sample.Model)
	if role == "" || model == "" {
		return nil
	}
	var passes int64
	if sample.Passed {
		passes = 1
	}
	var speedSamples int64
	var tokSec, ttft float64
	if sample.TokPerSec > 0 || sample.TTFTMs > 0 {
		speedSamples = 1
		tokSec = sample.TokPerSec
		ttft = float64(sample.TTFTMs)
	}
	steps := int64(sample.Steps)
	if steps < 0 {
		steps = 0
	}
	now := time.Now().UTC()
	_, err := s.exec(ctx, `
		INSERT INTO scoreboard_stats (role, model, runs, passes, total_steps, speed_samples, sum_tok_per_sec, sum_ttft_ms, compare_wins, actual_spend_usd, list_value_usd, updated_at)
		VALUES (?, ?, 1, ?, ?, ?, ?, ?, 0, ?, ?, ?)
		ON CONFLICT(role, model) DO UPDATE SET
			runs = scoreboard_stats.runs + 1,
			passes = scoreboard_stats.passes + excluded.passes,
			total_steps = scoreboard_stats.total_steps + excluded.total_steps,
			speed_samples = scoreboard_stats.speed_samples + excluded.speed_samples,
			sum_tok_per_sec = scoreboard_stats.sum_tok_per_sec + excluded.sum_tok_per_sec,
			sum_ttft_ms = scoreboard_stats.sum_ttft_ms + excluded.sum_ttft_ms,
			actual_spend_usd = scoreboard_stats.actual_spend_usd + excluded.actual_spend_usd,
			list_value_usd = scoreboard_stats.list_value_usd + excluded.list_value_usd,
			updated_at = excluded.updated_at
	`, role, model, passes, steps, speedSamples, tokSec, ttft, sample.ActualSpendUSD, sample.ListValueUSD, now)
	return err
}

func (s *Store) RecordCompareWin(ctx context.Context, role, model string) error {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		role = "chat"
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return fmt.Errorf("model is required")
	}
	now := time.Now().UTC()
	_, err := s.exec(ctx, `
		INSERT INTO scoreboard_stats (role, model, runs, passes, total_steps, speed_samples, sum_tok_per_sec, sum_ttft_ms, compare_wins, actual_spend_usd, list_value_usd, updated_at)
		VALUES (?, ?, 0, 0, 0, 0, 0, 0, 1, 0, 0, ?)
		ON CONFLICT(role, model) DO UPDATE SET
			compare_wins = scoreboard_stats.compare_wins + 1,
			updated_at = excluded.updated_at
	`, role, model, now)
	return err
}

func (s *Store) ListScoreboard(ctx context.Context) ([]ScoreboardRow, error) {
	rows, err := s.query(ctx, `
		SELECT role, model, runs, passes, total_steps, speed_samples, sum_tok_per_sec, sum_ttft_ms, compare_wins, actual_spend_usd, list_value_usd, updated_at
		FROM scoreboard_stats
		ORDER BY role ASC, runs DESC, compare_wins DESC, model ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ScoreboardRow
	for rows.Next() {
		var r ScoreboardRow
		var sumTok, sumTTFT float64
		if err := rows.Scan(&r.Role, &r.Model, &r.Runs, &r.Passes, &r.TotalSteps, &r.SpeedSamples, &sumTok, &sumTTFT, &r.CompareWins, &r.ActualSpendUSD, &r.ListValueUSD, &r.UpdatedAt); err != nil {
			return nil, err
		}
		if r.Runs > 0 {
			r.PassRate = (float64(r.Passes) / float64(r.Runs)) * 100.0
			r.AvgSteps = float64(r.TotalSteps) / float64(r.Runs)
		}
		if r.SpeedSamples > 0 {
			r.AvgTokPerSec = sumTok / float64(r.SpeedSamples)
			r.AvgTTFTMs = sumTTFT / float64(r.SpeedSamples)
		}
		r.SavingsUSD = r.ListValueUSD - r.ActualSpendUSD
		if r.SavingsUSD < 0 {
			r.SavingsUSD = 0
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- Live Run Steps (Step Rail) ---

func (s *Store) UpsertRunStep(ctx context.Context, st *RunStep) error {
	if st.ID == "" {
		st.ID = NewID()
	}
	if st.StartedAt.IsZero() {
		st.StartedAt = time.Now().UTC()
	}
	if st.Status == "" {
		st.Status = "running"
	}
	files := st.FilesTouched
	if files == nil {
		files = []string{}
	}
	filesJSON, _ := json.Marshal(files)
	_, err := s.exec(ctx, `
		INSERT INTO run_steps (id, run_id, project_id, seq, step_name, phase, status, role, model, route_reason, summary, files_json, stdout_tail, stderr_tail, tokens_per_sec, elapsed_ms, started_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			status = excluded.status,
			role = excluded.role,
			model = excluded.model,
			route_reason = excluded.route_reason,
			summary = excluded.summary,
			files_json = excluded.files_json,
			stdout_tail = excluded.stdout_tail,
			stderr_tail = excluded.stderr_tail,
			tokens_per_sec = excluded.tokens_per_sec,
			elapsed_ms = excluded.elapsed_ms,
			finished_at = excluded.finished_at
	`, st.ID, st.RunID, st.ProjectID, st.Seq, st.StepName, st.Phase, st.Status, st.Role, st.Model, st.RouteReason, st.Summary, string(filesJSON), truncateTail(st.StdoutTail, 4000), truncateTail(st.StderrTail, 4000), st.TokensPerSec, st.ElapsedMs, st.StartedAt, st.FinishedAt)
	return err
}

func (s *Store) ListRunSteps(ctx context.Context, runID string) ([]RunStep, error) {
	rows, err := s.query(ctx, `
		SELECT id, run_id, project_id, seq, step_name, phase, status, role, model, route_reason, summary, files_json, stdout_tail, stderr_tail, tokens_per_sec, elapsed_ms, started_at, finished_at
		FROM run_steps WHERE run_id = ? ORDER BY seq ASC, started_at ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunStep
	for rows.Next() {
		var st RunStep
		var filesJSON string
		if err := rows.Scan(&st.ID, &st.RunID, &st.ProjectID, &st.Seq, &st.StepName, &st.Phase, &st.Status, &st.Role, &st.Model, &st.RouteReason, &st.Summary, &filesJSON, &st.StdoutTail, &st.StderrTail, &st.TokensPerSec, &st.ElapsedMs, &st.StartedAt, &st.FinishedAt); err != nil {
			return nil, err
		}
		if filesJSON != "" {
			_ = json.Unmarshal([]byte(filesJSON), &st.FilesTouched)
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// --- Live Mid-Run Steering ---

func (s *Store) AddRunSteer(ctx context.Context, runID, message string) (*RunSteer, error) {
	runID = strings.TrimSpace(runID)
	message = strings.TrimSpace(message)
	if runID == "" || message == "" {
		return nil, fmt.Errorf("run_id and message are required")
	}
	st := &RunSteer{
		ID:        NewID(),
		RunID:     runID,
		Message:   message,
		CreatedAt: time.Now().UTC(),
	}
	_, err := s.exec(ctx, `INSERT INTO run_steers (id, run_id, message, created_at) VALUES (?, ?, ?, ?)`, st.ID, st.RunID, st.Message, st.CreatedAt)
	if err != nil {
		return nil, err
	}
	return st, nil
}

func (s *Store) ListRunSteers(ctx context.Context, runID string) ([]RunSteer, error) {
	rows, err := s.query(ctx, `SELECT id, run_id, message, created_at, applied_at, applied_step FROM run_steers WHERE run_id = ? ORDER BY created_at ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunSteer
	for rows.Next() {
		var st RunSteer
		if err := rows.Scan(&st.ID, &st.RunID, &st.Message, &st.CreatedAt, &st.AppliedAt, &st.AppliedStep); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ConsumePendingRunSteers atomically fetches unapplied operator steering messages for runID and marks them applied.
func (s *Store) ConsumePendingRunSteers(ctx context.Context, runID, stepName string) ([]RunSteer, error) {
	rows, err := s.query(ctx, `SELECT id, run_id, message, created_at FROM run_steers WHERE run_id = ? AND applied_at IS NULL ORDER BY created_at ASC`, runID)
	if err != nil {
		return nil, err
	}
	var pending []RunSteer
	for rows.Next() {
		var st RunSteer
		if err := rows.Scan(&st.ID, &st.RunID, &st.Message, &st.CreatedAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		pending = append(pending, st)
	}
	_ = rows.Close()
	if len(pending) == 0 {
		return nil, nil
	}
	now := time.Now().UTC()
	for i := range pending {
		pending[i].AppliedAt = &now
		pending[i].AppliedStep = stepName
		_, _ = s.exec(ctx, `UPDATE run_steers SET applied_at = ?, applied_step = ? WHERE id = ?`, now, stepName, pending[i].ID)
	}
	return pending, nil
}

func truncateTail(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[len(s)-maxBytes:]
}
