package brain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// --- Tanks, Usage, Policies, Scoreboard, Steps, Steers, Meta & Push ---

func (s *Store) UpsertTank(ctx context.Context, t *Tank) error {
	setDefault(&t.ID, NewID())
	return s.execErr(ctx, `INSERT INTO tanks (id, logical_model, engine_adapter, endpoint, provider_secret_ref, cost_tier, window_type, remaining_pct, reset_at, priority, enabled) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET logical_model=excluded.logical_model, engine_adapter=excluded.engine_adapter, endpoint=excluded.endpoint, provider_secret_ref=excluded.provider_secret_ref, cost_tier=excluded.cost_tier, window_type=excluded.window_type, remaining_pct=excluded.remaining_pct, reset_at=excluded.reset_at, priority=excluded.priority, enabled=excluded.enabled`,
		t.ID, t.LogicalModel, t.EngineAdapter, t.Endpoint, t.ProviderSecretRef, t.CostTier, t.WindowType, t.RemainingPct, t.ResetAt, t.Priority, t.Enabled)
}

func (s *Store) ListTanks(ctx context.Context) ([]Tank, error) {
	return queryAll(ctx, s, `SELECT id, logical_model, engine_adapter, endpoint, provider_secret_ref, cost_tier, window_type, remaining_pct, reset_at, priority, enabled FROM tanks ORDER BY priority ASC, id ASC`,
		func(r rowScanner) (Tank, error) {
			var t Tank
			return t, r.Scan(&t.ID, &t.LogicalModel, &t.EngineAdapter, &t.Endpoint, &t.ProviderSecretRef, &t.CostTier, &t.WindowType, &t.RemainingPct, &t.ResetAt, &t.Priority, &t.Enabled)
		})
}

func (s *Store) RecordTankUsage(ctx context.Context, model string, inputTok, cachedTok, outputTok int, costUSD float64) error {
	if strings.TrimSpace(model) == "" {
		return nil
	}
	inputTok = max(inputTok, 0)
	cachedTok = min(max(cachedTok, 0), inputTok)
	return s.execErr(ctx, `INSERT INTO tank_usage (logical_model, requests, input_tokens, cached_tokens, output_tokens, cost_usd, updated_at) VALUES (?, 1, ?, ?, ?, ?, ?) ON CONFLICT(logical_model) DO UPDATE SET requests=tank_usage.requests+1, input_tokens=tank_usage.input_tokens+excluded.input_tokens, cached_tokens=tank_usage.cached_tokens+excluded.cached_tokens, output_tokens=tank_usage.output_tokens+excluded.output_tokens, cost_usd=tank_usage.cost_usd+excluded.cost_usd, updated_at=excluded.updated_at`,
		model, inputTok, cachedTok, outputTok, costUSD, time.Now().UTC())
}

func (s *Store) ListTankUsage(ctx context.Context) ([]TankUsage, error) {
	return queryAll(ctx, s, `SELECT logical_model, requests, input_tokens, cached_tokens, output_tokens, cost_usd, updated_at FROM tank_usage ORDER BY requests DESC, logical_model ASC`,
		func(r rowScanner) (TankUsage, error) {
			var u TankUsage
			return u, r.Scan(&u.LogicalModel, &u.Requests, &u.InputTokens, &u.CachedTokens, &u.OutputTokens, &u.CostUSD, &u.UpdatedAt)
		})
}

func (s *Store) UpsertModelPolicy(ctx context.Context, p ModelPolicy) error {
	role := strings.ToLower(strings.TrimSpace(p.Role))
	if role == "" {
		return fmt.Errorf("policy role is required")
	}
	setDefault(&p.UpdatedAt, time.Now().UTC())
	return s.execErr(ctx, `INSERT INTO model_policies (scope, role, primary_model, fallbacks_json, enabled, updated_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(scope, role) DO UPDATE SET primary_model=excluded.primary_model, fallbacks_json=excluded.fallbacks_json, enabled=excluded.enabled, updated_at=excluded.updated_at`,
		defaultStr(strings.TrimSpace(p.Scope), "global"), role, strings.TrimSpace(p.PrimaryModel), marshalStringSlice(p.Fallbacks), p.Enabled, p.UpdatedAt)
}

func (s *Store) ListModelPolicies(ctx context.Context, scope string) ([]ModelPolicy, error) {
	sc := strings.TrimSpace(scope)
	return queryFiltered(ctx, s, `SELECT scope, role, primary_model, fallbacks_json, enabled, updated_at FROM model_policies`,
		`ORDER BY scope ASC, role ASC`, 0, func(r rowScanner) (ModelPolicy, error) {
			var p ModelPolicy
			var fbJSON string
			if err := r.Scan(&p.Scope, &p.Role, &p.PrimaryModel, &fbJSON, &p.Enabled, &p.UpdatedAt); err != nil {
				return p, err
			}
			unmarshalInto(fbJSON, &p.Fallbacks)
			return p, nil
		}, filterCond{"scope = ?", sc, sc != ""})
}

func (s *Store) ListSpaceChatModels(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, s.rebind(`SELECT scope, primary_model FROM model_policies WHERE scope LIKE 'project:%' AND role = 'chat' AND primary_model != ''`))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var scope, model string
		if err := rows.Scan(&scope, &model); err != nil {
			return nil, err
		}
		if spaceID := strings.TrimPrefix(strings.TrimSpace(scope), "project:"); spaceID != "" && strings.TrimSpace(model) != "" {
			out[spaceID] = strings.TrimSpace(model)
		}
	}
	return out, rows.Err()
}

func (s *Store) DeleteModelPolicy(ctx context.Context, scope, role string) error {
	return s.execErr(ctx, `DELETE FROM model_policies WHERE scope = ? AND role = ?`, strings.TrimSpace(scope), strings.ToLower(strings.TrimSpace(role)))
}

func (s *Store) RecordScoreboardSample(ctx context.Context, sample ScoreboardSample) error {
	role, model := strings.ToLower(strings.TrimSpace(sample.Role)), strings.TrimSpace(sample.Model)
	if role == "" || model == "" {
		return nil
	}
	var passes, speedSamples int64
	if sample.Passed {
		passes = 1
	}
	var tokSec, ttft float64
	if sample.TokPerSec > 0 || sample.TTFTMs > 0 {
		speedSamples, tokSec, ttft = 1, sample.TokPerSec, float64(sample.TTFTMs)
	}
	return s.execErr(ctx, `INSERT INTO scoreboard_stats (role, model, runs, passes, total_steps, speed_samples, sum_tok_per_sec, sum_ttft_ms, compare_wins, actual_spend_usd, list_value_usd, updated_at) VALUES (?, ?, 1, ?, ?, ?, ?, ?, 0, ?, ?, ?) ON CONFLICT(role, model) DO UPDATE SET runs=scoreboard_stats.runs+1, passes=scoreboard_stats.passes+excluded.passes, total_steps=scoreboard_stats.total_steps+excluded.total_steps, speed_samples=scoreboard_stats.speed_samples+excluded.speed_samples, sum_tok_per_sec=scoreboard_stats.sum_tok_per_sec+excluded.sum_tok_per_sec, sum_ttft_ms=scoreboard_stats.sum_ttft_ms+excluded.sum_ttft_ms, actual_spend_usd=scoreboard_stats.actual_spend_usd+excluded.actual_spend_usd, list_value_usd=scoreboard_stats.list_value_usd+excluded.list_value_usd, updated_at=excluded.updated_at`,
		role, model, passes, max(int64(sample.Steps), 0), speedSamples, tokSec, ttft, sample.ActualSpendUSD, sample.ListValueUSD, time.Now().UTC())
}

func (s *Store) RecordCompareWin(ctx context.Context, role, model string) error {
	role, model = defaultStr(strings.ToLower(strings.TrimSpace(role)), "chat"), strings.TrimSpace(model)
	if model == "" {
		return fmt.Errorf("model is required")
	}
	return s.execErr(ctx, `INSERT INTO scoreboard_stats (role, model, runs, passes, total_steps, speed_samples, sum_tok_per_sec, sum_ttft_ms, compare_wins, actual_spend_usd, list_value_usd, updated_at) VALUES (?, ?, 0, 0, 0, 0, 0, 0, 1, 0, 0, ?) ON CONFLICT(role, model) DO UPDATE SET compare_wins=scoreboard_stats.compare_wins+1, updated_at=excluded.updated_at`, role, model, time.Now().UTC())
}

func (s *Store) ListScoreboard(ctx context.Context) ([]ScoreboardRow, error) {
	return queryAll(ctx, s, `SELECT role, model, runs, passes, total_steps, speed_samples, sum_tok_per_sec, sum_ttft_ms, compare_wins, actual_spend_usd, list_value_usd, updated_at FROM scoreboard_stats ORDER BY role ASC, runs DESC, compare_wins DESC, model ASC`,
		func(rs rowScanner) (ScoreboardRow, error) {
			var r ScoreboardRow
			var sumTok, sumTTFT float64
			if err := rs.Scan(&r.Role, &r.Model, &r.Runs, &r.Passes, &r.TotalSteps, &r.SpeedSamples, &sumTok, &sumTTFT, &r.CompareWins, &r.ActualSpendUSD, &r.ListValueUSD, &r.UpdatedAt); err != nil {
				return r, err
			}
			if r.Runs > 0 {
				r.PassRate, r.AvgSteps = (float64(r.Passes)/float64(r.Runs))*100.0, float64(r.TotalSteps)/float64(r.Runs)
			}
			if r.SpeedSamples > 0 {
				r.AvgTokPerSec, r.AvgTTFTMs = sumTok/float64(r.SpeedSamples), sumTTFT/float64(r.SpeedSamples)
			}
			r.SavingsUSD = max(r.ListValueUSD-r.ActualSpendUSD, 0)
			return r, nil
		})
}

func (s *Store) UpsertRunStep(ctx context.Context, st *RunStep) error {
	setDefault(&st.ID, NewID())
	setDefault(&st.StartedAt, time.Now().UTC())
	setDefault(&st.Status, "running")
	tail := func(v string) string { return v[max(len(v)-4000, 0):] }
	thinkTail := func(v string) string { return v[max(len(v)-1500, 0):] }
	detail := st.Detail
	if st.Phase != "tool" {
		detail = tail(detail)
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE runs SET steps=steps WHERE id=? AND status NOT IN ('cancelled', 'timed_out')`), st.RunID); err != nil {
			return err
		}
		if st.Seq > 0 {
			// Durable replay can encounter a step written before IDs were derived from the sequence.
			var id string
			err := tx.QueryRowContext(ctx, s.rebind(`SELECT id FROM run_steps WHERE run_id=? AND seq=? ORDER BY started_at DESC, id LIMIT 1`), st.RunID, st.Seq).Scan(&id)
			if err == nil {
				st.ID = id
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		const q = `INSERT INTO run_steps (id, run_id, project_id, seq, step_name, phase, status, role, model, route_reason, summary, files_json, stdout_tail, stderr_tail, thinking, output_tokens, tokens_per_sec, elapsed_ms, started_at, finished_at, attempt, detail, wait_reason, wait_ms)
			SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
			WHERE NOT EXISTS (SELECT 1 FROM runs WHERE id=? AND status IN ('cancelled', 'timed_out'))
			ON CONFLICT(id) DO UPDATE SET step_name=excluded.step_name, phase=excluded.phase, attempt=excluded.attempt, status=excluded.status, role=excluded.role, model=excluded.model, route_reason=excluded.route_reason, summary=excluded.summary, files_json=excluded.files_json, stdout_tail=excluded.stdout_tail, stderr_tail=excluded.stderr_tail, thinking=excluded.thinking, output_tokens=excluded.output_tokens, tokens_per_sec=excluded.tokens_per_sec, elapsed_ms=excluded.elapsed_ms, finished_at=excluded.finished_at, detail=excluded.detail, wait_reason=excluded.wait_reason, wait_ms=excluded.wait_ms`
		res, err := tx.ExecContext(ctx, s.rebind(q), st.ID, st.RunID, st.ProjectID, st.Seq, st.StepName, st.Phase, st.Status, st.Role, st.Model, st.RouteReason, st.Summary, marshalStringSlice(st.FilesTouched), tail(st.StdoutTail), tail(st.StderrTail), thinkTail(st.Thinking), st.OutputTokens, st.TokensPerSec, st.ElapsedMs, st.StartedAt, st.FinishedAt, st.Attempt, detail, st.WaitReason, st.WaitMs, st.RunID)
		if err := affectedStatus(res, err); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.rebind(`UPDATE runs SET steps=(SELECT COUNT(*) FROM run_steps WHERE run_id=?) WHERE id=?`), st.RunID, st.RunID)
		return err
	})
	if err != nil {
		return err
	}
	s.notify(ctx, PulseRunStep, st.ProjectID, defaultStr(st.RunID, st.ID))
	return nil
}

func (s *Store) ListRunSteps(ctx context.Context, runID string) ([]RunStep, error) {
	return queryAll(ctx, s, `SELECT id, run_id, project_id, seq, step_name, phase, status, role, model, route_reason, summary, files_json, stdout_tail, stderr_tail, thinking, output_tokens, tokens_per_sec, elapsed_ms, started_at, finished_at, attempt, detail, wait_reason, wait_ms FROM run_steps WHERE run_id = ? ORDER BY seq ASC, started_at ASC`,
		func(r rowScanner) (RunStep, error) {
			var st RunStep
			var filesJSON string
			if err := r.Scan(&st.ID, &st.RunID, &st.ProjectID, &st.Seq, &st.StepName, &st.Phase, &st.Status, &st.Role, &st.Model, &st.RouteReason, &st.Summary, &filesJSON, &st.StdoutTail, &st.StderrTail, &st.Thinking, &st.OutputTokens, &st.TokensPerSec, &st.ElapsedMs, &st.StartedAt, &st.FinishedAt, &st.Attempt, &st.Detail, &st.WaitReason, &st.WaitMs); err != nil {
				return st, err
			}
			unmarshalInto(filesJSON, &st.FilesTouched)
			return st, nil
		}, runID)
}

func (s *Store) AddRunSteer(ctx context.Context, runID, message string) (*RunSteer, error) {
	runID, message = strings.TrimSpace(runID), strings.TrimSpace(message)
	if runID == "" || message == "" {
		return nil, fmt.Errorf("run_id and message are required")
	}
	st := &RunSteer{ID: NewID(), RunID: runID, Message: message, CreatedAt: time.Now().UTC()}
	if err := s.execErr(ctx, `INSERT INTO run_steers (id, run_id, message, created_at) VALUES (?, ?, ?, ?)`, st.ID, st.RunID, st.Message, st.CreatedAt); err != nil {
		return st, err
	}
	s.notify(ctx, PulseRunStep, "", st.RunID)
	return st, nil
}

func (s *Store) ListRunSteers(ctx context.Context, runID string) ([]RunSteer, error) {
	return queryAll(ctx, s, `SELECT id, run_id, message, created_at, applied_at, applied_step FROM run_steers WHERE run_id = ? ORDER BY created_at ASC`,
		func(r rowScanner) (RunSteer, error) {
			var st RunSteer
			return st, r.Scan(&st.ID, &st.RunID, &st.Message, &st.CreatedAt, &st.AppliedAt, &st.AppliedStep)
		}, runID)
}

func (s *Store) ConsumePendingRunSteers(ctx context.Context, runID, stepName string) ([]RunSteer, error) {
	pending, err := queryAll(ctx, s, `SELECT id, run_id, message, created_at FROM run_steers WHERE run_id = ? AND applied_at IS NULL ORDER BY created_at ASC`,
		func(r rowScanner) (RunSteer, error) {
			var st RunSteer
			return st, r.Scan(&st.ID, &st.RunID, &st.Message, &st.CreatedAt)
		}, runID)
	if err != nil || len(pending) == 0 {
		return nil, err
	}
	now := time.Now().UTC()
	for i := range pending {
		pending[i].AppliedAt, pending[i].AppliedStep = &now, stepName
		_ = s.execErr(ctx, `UPDATE run_steers SET applied_at = ?, applied_step = ? WHERE id = ?`, now, stepName, pending[i].ID)
	}
	s.notify(ctx, PulseRunStep, "", runID)
	return pending, nil
}

func (s *Store) GetMeta(ctx context.Context, key string) (string, error) {
	var val string
	if err := s.queryRow(ctx, `SELECT value FROM pantheon_meta WHERE key = ?`, key).Scan(&val); err != nil && err != sql.ErrNoRows {
		return "", err
	}
	return val, nil
}

func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	return s.execErr(ctx, `INSERT INTO pantheon_meta (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, key, value, time.Now().UTC())
}

// InitMeta stores the value only if the key does not exist.
func (s *Store) InitMeta(ctx context.Context, key, value string) error {
	return s.execErr(ctx, `INSERT INTO pantheon_meta (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO NOTHING`, key, value, time.Now().UTC())
}

// ListMetaPrefix returns every metadata entry whose key starts with prefix in key order.
func (s *Store) ListMetaPrefix(ctx context.Context, prefix string) (map[string]string, error) {
	rows, err := s.query(ctx, `SELECT key, value FROM pantheon_meta WHERE key LIKE ? ORDER BY key ASC`, prefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key] = value
	}
	return out, rows.Err()
}

func (s *Store) UpsertPushSubscription(ctx context.Context, sub *PushSubscriptionRecord) error {
	if sub == nil || strings.TrimSpace(sub.Endpoint) == "" || strings.TrimSpace(sub.P256DH) == "" || strings.TrimSpace(sub.Auth) == "" {
		return fmt.Errorf("endpoint, p256dh, and auth are required")
	}
	setDefault(&sub.ID, NewID())
	setDefault(&sub.CreatedAt, time.Now().UTC())
	return s.execErr(ctx, `INSERT INTO push_subscriptions (id, endpoint, p256dh, auth, user_agent, created_at) VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(endpoint) DO UPDATE SET p256dh=excluded.p256dh, auth=excluded.auth, user_agent=excluded.user_agent`,
		sub.ID, strings.TrimSpace(sub.Endpoint), strings.TrimSpace(sub.P256DH), strings.TrimSpace(sub.Auth), strings.TrimSpace(sub.UserAgent), sub.CreatedAt)
}

func (s *Store) ListPushSubscriptionRecords(ctx context.Context) ([]PushSubscriptionRecord, error) {
	return queryAll(ctx, s, `SELECT id, endpoint, p256dh, auth, user_agent, created_at FROM push_subscriptions ORDER BY created_at DESC`,
		func(r rowScanner) (PushSubscriptionRecord, error) {
			var rec PushSubscriptionRecord
			return rec, r.Scan(&rec.ID, &rec.Endpoint, &rec.P256DH, &rec.Auth, &rec.UserAgent, &rec.CreatedAt)
		})
}

func (s *Store) DeletePushSubscription(ctx context.Context, endpoint string) error {
	return s.execErr(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ?`, strings.TrimSpace(endpoint))
}

// --- WebAuthn Passkey Credentials ---

const passkeyCols = `id, user_id, credential_id, public_key_cose, sign_count, name, prf_supported, created_at, last_used_at`

func scanPasskey(r rowScanner) (PasskeyCredential, error) {
	var p PasskeyCredential
	var lastUsed sql.NullTime
	var signCount int64
	if err := r.Scan(&p.ID, &p.UserID, &p.CredentialID, &p.PublicKeyCOSE, &signCount, &p.Name, &p.PRFSupported, &p.CreatedAt, &lastUsed); err != nil {
		return p, err
	}
	if signCount > 0 {
		p.SignCount = uint32(signCount)
	}
	if lastUsed.Valid {
		t := lastUsed.Time
		p.LastUsedAt = &t
	}
	return p, nil
}

func (s *Store) CreatePasskeyCredential(ctx context.Context, p *PasskeyCredential) error {
	if p == nil || strings.TrimSpace(p.CredentialID) == "" || len(p.PublicKeyCOSE) == 0 {
		return fmt.Errorf("credential_id and public_key_cose are required")
	}
	setDefault(&p.ID, NewID())
	setDefault(&p.UserID, "operator")
	setDefault(&p.Name, "Passkey")
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	return s.execErr(ctx, `INSERT INTO passkey_credentials (`+passkeyCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.UserID, p.CredentialID, p.PublicKeyCOSE, int64(p.SignCount), p.Name, p.PRFSupported, p.CreatedAt, p.LastUsedAt)
}

func (s *Store) GetPasskeyCredentialByCredID(ctx context.Context, credID string) (*PasskeyCredential, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+passkeyCols+` FROM passkey_credentials WHERE credential_id = ? LIMIT 1`, strings.TrimSpace(credID)), scanPasskey)
}

func (s *Store) ListPasskeyCredentials(ctx context.Context, userID string) ([]PasskeyCredential, error) {
	return queryFiltered(ctx, s, `SELECT `+passkeyCols+` FROM passkey_credentials`, `ORDER BY created_at DESC`, 50, scanPasskey,
		filterCond{"user_id = ?", strings.TrimSpace(userID), strings.TrimSpace(userID) != ""})
}

// ResolveTasksForForgeChange closes linked decision tasks as a group.
func (s *Store) ResolveTasksForForgeChange(ctx context.Context, spaceID, runID, resolution string) (int, error) {
	var resolved int
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		resolved, err = s.resolveTasksForForgeChange(ctx, tx, spaceID, runID, "", resolution, time.Now().UTC())
		return err
	})
	if err != nil {
		return 0, err
	}
	if resolved > 0 {
		s.notify(ctx, PulseInboxUpdated, spaceID, "")
	}
	return resolved, nil
}

func (s *Store) resolveTasksForForgeChange(ctx context.Context, tx *sql.Tx, spaceID, runID, directTaskID, resolution string, now time.Time) (int, error) {
	if runID == "" && directTaskID == "" {
		return 0, nil
	}
	gateTaskIDs := make(map[string]bool)
	if directTaskID != "" {
		gateTaskIDs[directTaskID] = true
	}
	if runID != "" {
		rows, err := tx.QueryContext(ctx, s.rebind(`SELECT gate_json FROM forge_changes WHERE run_id=?`), runID)
		if err != nil {
			return 0, err
		}
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				return 0, err
			}
			if gate := unmarshalPtr[ForgeGate](raw); gate != nil && gate.TaskID != "" {
				gateTaskIDs[gate.TaskID] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, err
		}
		rows.Close()
	}
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT `+taskCols+` FROM tasks WHERE status IN ('waiting_human','blocked') AND (project_id=? OR ?='')`), spaceID, spaceID)
	if err != nil {
		return 0, err
	}
	var tasks []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		if gateTaskIDs[t.ID] || runID != "" && (t.ClaimedByRunID == runID || t.Card != nil && t.Card.RunID == runID) {
			tasks = append(tasks, t)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	for _, t := range tasks {
		if t.Card != nil && t.Card.ChosenOption == "" {
			t.Card.ChosenOption = resolution
		}
		if err := execTaskState(ctx, tx, s, t.ID, TaskStatusDone, t.Card, now); err != nil {
			return 0, err
		}
	}
	return len(tasks), nil
}

// --- Distributed Trace Spans ---

const traceSpanCols = `id, trace_id, span_id, parent_span_id, run_id, space_id, op, service, status, started_at, duration_ms, attrs_json`

func scanTraceSpan(r rowScanner) (TraceSpan, error) {
	var sp TraceSpan
	var attrsJSON string
	if err := r.Scan(&sp.ID, &sp.TraceID, &sp.SpanID, &sp.ParentSpanID, &sp.RunID, &sp.SpaceID, &sp.Op, &sp.Service, &sp.Status, &sp.StartedAt, &sp.DurationMs, &attrsJSON); err != nil {
		return sp, err
	}
	if strings.TrimSpace(attrsJSON) != "" && attrsJSON != "{}" {
		_ = json.Unmarshal([]byte(attrsJSON), &sp.Attrs)
	}
	return sp, nil
}

func (s *Store) InsertTraceSpan(ctx context.Context, sp *TraceSpan) error {
	if sp == nil || strings.TrimSpace(sp.TraceID) == "" || strings.TrimSpace(sp.Op) == "" {
		return nil
	}
	setDefault(&sp.ID, NewID())
	setDefault(&sp.Service, "pantheond")
	setDefault(&sp.Status, "ok")
	if sp.StartedAt.IsZero() {
		sp.StartedAt = time.Now().UTC()
	}
	attrsJSON := "{}"
	if len(sp.Attrs) > 0 {
		if b, err := json.Marshal(sp.Attrs); err == nil {
			attrsJSON = string(b)
		}
	}
	return s.execErr(ctx, `INSERT INTO trace_spans (`+traceSpanCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sp.ID, sp.TraceID, sp.SpanID, sp.ParentSpanID, sp.RunID, sp.SpaceID, sp.Op, sp.Service, sp.Status, sp.StartedAt, sp.DurationMs, attrsJSON)
}

func (s *Store) ListTraceSpansByTraceID(ctx context.Context, traceID string, limit int) ([]TraceSpan, error) {
	if limit <= 0 {
		limit = 200
	}
	return queryFiltered(ctx, s, `SELECT `+traceSpanCols+` FROM trace_spans`, `ORDER BY started_at ASC`, limit, scanTraceSpan,
		filterCond{"trace_id = ?", strings.TrimSpace(traceID), true})
}

func (s *Store) ListTraceSpansByRunID(ctx context.Context, runID string, limit int) ([]TraceSpan, error) {
	if limit <= 0 {
		limit = 200
	}
	return queryFiltered(ctx, s, `SELECT `+traceSpanCols+` FROM trace_spans`, `ORDER BY started_at ASC`, limit, scanTraceSpan,
		filterCond{"run_id = ?", strings.TrimSpace(runID), true})
}

func (s *Store) PruneTraceSpans(ctx context.Context, maxAge time.Duration, maxRows int) error {
	if maxAge <= 0 {
		maxAge = 7 * 24 * time.Hour
	}
	if maxRows <= 0 {
		maxRows = 10000
	}
	cutoff := time.Now().UTC().Add(-maxAge)
	if err := s.execErr(ctx, `DELETE FROM trace_spans WHERE started_at < ?`, cutoff); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, s.rebind(`DELETE FROM trace_spans WHERE id NOT IN (SELECT id FROM trace_spans ORDER BY started_at DESC LIMIT ?)`), maxRows)
	return err
}

func (s *Store) UpdatePasskeyUsage(ctx context.Context, id string, signCount uint32) error {
	return s.execErr(ctx, `UPDATE passkey_credentials SET sign_count = ?, last_used_at = ? WHERE id = ?`, int64(signCount), time.Now().UTC(), strings.TrimSpace(id))
}

func (s *Store) DeletePasskeyCredential(ctx context.Context, id string) error {
	res, err := s.exec(ctx, `DELETE FROM passkey_credentials WHERE id = ?`, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
