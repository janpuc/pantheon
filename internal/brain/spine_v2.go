package brain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CommandHash returns the SHA-256 hex digest of a trimmed, whitespace-normalized command.
func CommandHash(cmd string) string {
	normalized := strings.Join(strings.Fields(strings.TrimSpace(cmd)), " ")
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// ErrLeaseLost means a lease epoch or owner no longer owns the Agent.
var ErrLeaseLost = errors.New("agent lease lost")

// ErrBlockedAlreadyClosed means another caller closed the Blocked item first.
var ErrBlockedAlreadyClosed = errors.New("blocked item is already closed")

type ToolCallEffect string

const (
	ToolEffectRead      ToolCallEffect = "read"
	ToolEffectWorkspace ToolCallEffect = "workspace"
	ToolEffectExternal  ToolCallEffect = "external"
)

func (e ToolCallEffect) valid() bool {
	return e == ToolEffectRead || e == ToolEffectWorkspace || e == ToolEffectExternal
}

const (
	ToolCallStatusIntent    = "intent"
	ToolCallStatusDone      = "done"
	ToolCallStatusFailed    = "failed"
	ToolCallStatusAmbiguous = "ambiguous"
)

// Agent is one unified-loop worker inside a Space.
type Agent struct {
	ID           string          `json:"id"`
	SpaceID      string          `json:"space_id"`
	ParentID     string          `json:"parent_id,omitempty"`
	Name         string          `json:"name"`
	Purpose      string          `json:"purpose"`
	Intent       string          `json:"intent"`
	Status       string          `json:"status"`
	WaitReason   string          `json:"wait_reason,omitempty"`
	Model        string          `json:"model"`
	BudgetJSON   json.RawMessage `json:"budget_json"`
	ReservedJSON json.RawMessage `json:"reserved_json"`
	SpentJSON    json.RawMessage `json:"spent_json"`
	LeaseOwner   string          `json:"lease_owner,omitempty"`
	LeaseEpoch   int64           `json:"lease_epoch"`
	LeaseUntil   *time.Time      `json:"lease_until,omitempty"`
	Checkpoint   string          `json:"checkpoint,omitempty"`
	ResultID     string          `json:"result_id,omitempty"`
	StartedAt    time.Time       `json:"started_at"`
	FinishedAt   *time.Time      `json:"finished_at,omitempty"`
}

// ToolCall is one durable tool invocation row fenced by lease_epoch.
type ToolCall struct {
	AgentID    string          `json:"agent_id"`
	Seq        int64           `json:"seq"`
	LeaseEpoch int64           `json:"lease_epoch"`
	CallKey    string          `json:"call_key,omitempty"`
	Tool       string          `json:"tool"`
	ArgsJSON   json.RawMessage `json:"args_json"`
	Effect     ToolCallEffect  `json:"effect"`
	Status     string          `json:"status"`
	ResultJSON json.RawMessage `json:"result_json,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// DefaultPreviewTTL is the default idle TTL and upper bound for a living Preview.
const DefaultPreviewTTL = 2 * time.Hour

// Preview is one static or dynamic living preview attached to an Agent or Space.
type Preview struct {
	ID          string          `json:"id"`
	AgentID     string          `json:"agent_id"`
	SpaceID     string          `json:"space_id,omitempty"`
	Kind        string          `json:"kind"`
	URL         string          `json:"url,omitempty"`
	ArtifactID  string          `json:"artifact_id,omitempty"`
	Status      string          `json:"status"`
	BlobHash    string          `json:"blob_hash,omitempty"`
	TargetURL   string          `json:"target_url,omitempty"`
	SandboxJSON json.RawMessage `json:"-"`
	ExpiresAt   *time.Time      `json:"expires_at,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// IsActive reports whether the Preview is still viewable at now.
func (p Preview) IsActive(now time.Time) bool {
	switch strings.ToLower(strings.TrimSpace(p.Status)) {
	case "expired", "deleted", "abandoned":
		return false
	}
	return p.ExpiresAt == nil || p.ExpiresAt.After(now)
}

// BlockedItem is one item that genuinely waits for Jan.
type BlockedItem struct {
	ID         string          `json:"id"`
	SpaceID    string          `json:"space_id"`
	AgentID    string          `json:"agent_id,omitempty"`
	Kind       string          `json:"kind"`
	Title      string          `json:"title"`
	Body       string          `json:"body,omitempty"`
	Resume     string          `json:"resume,omitempty"`
	Command    string          `json:"command,omitempty"`
	Rule       string          `json:"rule,omitempty"`
	OpenedAt   time.Time       `json:"opened_at"`
	ClosedAt   *time.Time      `json:"closed_at,omitempty"`
	AnswerJSON json.RawMessage `json:"answer_json,omitempty"`
	// Options and Default make a Question. The work goes on with the Default and an answer
	// redirects it. Any other Kind is Blocked and the work waits.
	Options []string `json:"options,omitempty"`
	Default string   `json:"default,omitempty"`
}

// KindQuestion is a non-blocking question about a preference or an ambiguity.
const KindQuestion = "question"

// IsQuestion tells a Question, which never stops the work, from a Blocked item, which does.
func (b BlockedItem) IsQuestion() bool { return b.Kind == KindQuestion && b.Default != "" }

// GuardOverride is a durable single-use override scoped to one Agent and exact command hash.
type GuardOverride struct {
	AgentID     string     `json:"agent_id"`
	CommandHash string     `json:"command_hash"`
	SpaceID     string     `json:"space_id,omitempty"`
	BlockedID   string     `json:"blocked_id,omitempty"`
	Command     string     `json:"command,omitempty"`
	Rule        string     `json:"rule,omitempty"`
	Reason      string     `json:"reason"`
	Consumed    bool       `json:"consumed"`
	CreatedAt   time.Time  `json:"created_at"`
	ConsumedAt  *time.Time `json:"consumed_at,omitempty"`
}

func jsonText(raw json.RawMessage, fallback string) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fallback
	}
	return string(trimmed)
}

func rawJSON(raw string) json.RawMessage {
	if strings.TrimSpace(raw) == "" {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(raw)
}

const agentCols = `id, space_id, parent_id, name, purpose, intent, status, wait_reason, model, budget_json, reserved_json, spent_json, lease_owner, lease_epoch, lease_until, checkpoint, result_id, started_at, finished_at`

func scanAgent(r rowScanner) (Agent, error) {
	var a Agent
	var budget, reserved, spent string
	if err := r.Scan(&a.ID, &a.SpaceID, &a.ParentID, &a.Name, &a.Purpose, &a.Intent, &a.Status, &a.WaitReason, &a.Model,
		&budget, &reserved, &spent, &a.LeaseOwner, &a.LeaseEpoch, &a.LeaseUntil, &a.Checkpoint, &a.ResultID, &a.StartedAt, &a.FinishedAt); err != nil {
		return a, err
	}
	a.BudgetJSON, a.ReservedJSON, a.SpentJSON = rawJSON(budget), rawJSON(reserved), rawJSON(spent)
	return a, nil
}

// CreateAgent inserts a new Agent row.
func (s *Store) CreateAgent(ctx context.Context, a *Agent) error {
	if a == nil {
		return fmt.Errorf("agent is required")
	}
	if strings.TrimSpace(a.ID) == "" {
		a.ID = NewID()
	}
	if strings.TrimSpace(a.Status) == "" {
		a.Status = "running"
	}
	if a.StartedAt.IsZero() {
		a.StartedAt = time.Now().UTC()
	}
	return s.execErr(ctx, `INSERT INTO agents (`+agentCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.SpaceID, a.ParentID, a.Name, a.Purpose, a.Intent, a.Status, a.WaitReason, a.Model,
		jsonText(a.BudgetJSON, "{}"), jsonText(a.ReservedJSON, "{}"), jsonText(a.SpentJSON, "{}"),
		a.LeaseOwner, a.LeaseEpoch, a.LeaseUntil, a.Checkpoint, a.ResultID, a.StartedAt, a.FinishedAt)
}

// GetAgent fetches one Agent by ID.
func (s *Store) GetAgent(ctx context.Context, id string) (*Agent, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+agentCols+` FROM agents WHERE id = ?`, id), scanAgent)
}

// ListAgents returns Agents ordered by start time, optionally filtered to one Space.
func (s *Store) ListAgents(ctx context.Context, spaceID string) ([]Agent, error) {
	q := `SELECT ` + agentCols + ` FROM agents`
	var args []any
	if sp := strings.TrimSpace(spaceID); sp != "" {
		q += ` WHERE space_id = ?`
		args = append(args, sp)
	}
	q += ` ORDER BY started_at ASC, id ASC`
	out, err := queryAll(ctx, s, q, scanAgent, args...)
	if out == nil {
		out = []Agent{}
	}
	return out, err
}

// ListAgentsFiltered returns Agents in reverse start order with optional Space and status filters.
func (s *Store) ListAgentsFiltered(ctx context.Context, spaceID, status string, limit int) ([]Agent, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	q := `SELECT ` + agentCols + ` FROM agents`
	var conds []string
	var args []any
	if sp := strings.TrimSpace(spaceID); sp != "" {
		conds = append(conds, `space_id = ?`)
		args = append(args, sp)
	}
	if st := strings.TrimSpace(status); st != "" {
		conds = append(conds, `status = ?`)
		args = append(args, st)
	}
	if len(conds) > 0 {
		q += ` WHERE ` + strings.Join(conds, ` AND `)
	}
	q += ` ORDER BY started_at DESC, id ASC LIMIT ?`
	args = append(args, limit)
	out, err := queryAll(ctx, s, q, scanAgent, args...)
	if out == nil {
		out = []Agent{}
	}
	return out, err
}

// ClaimAgentLease atomically claims an Agent only when no other owner holds an unexpired lease.
// Returns ErrLeaseLost when another executor is still active.
func (s *Store) ClaimAgentLease(ctx context.Context, agentID, owner string, ttl time.Duration) (*Agent, error) {
	if strings.TrimSpace(agentID) == "" {
		return nil, fmt.Errorf("agent id is required")
	}
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	now := time.Now().UTC()
	var out Agent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE agents SET lease_owner = ?, lease_epoch = lease_epoch + 1, lease_until = ? WHERE id = ? AND (lease_until IS NULL OR lease_until <= ? OR lease_owner = ? OR lease_owner LIKE '%reclaimer%')`),
			owner, now.Add(ttl), agentID, now, owner)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			var exists int
			if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COUNT(*) FROM agents WHERE id = ?`), agentID).Scan(&exists); err != nil {
				return err
			}
			if exists == 0 {
				return sql.ErrNoRows
			}
			return ErrLeaseLost
		}
		ag, err := scanAgent(tx.QueryRowContext(ctx, s.rebind(`SELECT `+agentCols+` FROM agents WHERE id = ?`), agentID))
		if err != nil {
			return err
		}
		out = ag
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// AcquireAgentLease takes ownership of an Agent, incrementing lease_epoch and fencing older owners.
func (s *Store) AcquireAgentLease(ctx context.Context, agentID, owner string, ttl time.Duration) (*Agent, error) {
	if strings.TrimSpace(agentID) == "" {
		return nil, fmt.Errorf("agent id is required")
	}
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	now := time.Now().UTC()
	var out Agent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE agents SET lease_owner = ?, lease_epoch = lease_epoch + 1, lease_until = ? WHERE id = ?`), owner, now.Add(ttl), agentID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return sql.ErrNoRows
		}
		ag, err := scanAgent(tx.QueryRowContext(ctx, s.rebind(`SELECT `+agentCols+` FROM agents WHERE id = ?`), agentID))
		if err != nil {
			return err
		}
		out = ag
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// RenewAgentLease extends a lease only when owner and epoch still match.
func (s *Store) RenewAgentLease(ctx context.Context, agentID, owner string, epoch int64, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	res, err := s.exec(ctx, `UPDATE agents SET lease_until = ? WHERE id = ? AND lease_owner = ? AND lease_epoch = ?`,
		time.Now().UTC().Add(ttl), agentID, owner, epoch)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrLeaseLost
	}
	return nil
}

// UpdateAgentCheckpoint stores a checkpoint ref only when the lease epoch still matches.
func (s *Store) UpdateAgentCheckpoint(ctx context.Context, agentID string, epoch int64, checkpoint string) error {
	res, err := s.exec(ctx, `UPDATE agents SET checkpoint = ? WHERE id = ? AND lease_epoch = ?`, checkpoint, agentID, epoch)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrLeaseLost
	}
	return nil
}

// UpdateAgentParent sets the parent Agent ID on an Agent when it is not set yet.
func (s *Store) UpdateAgentParent(ctx context.Context, agentID, parentID string) error {
	_, err := s.exec(ctx, `UPDATE agents SET parent_id = ? WHERE id = ? AND parent_id = ''`, strings.TrimSpace(parentID), strings.TrimSpace(agentID))
	return err
}

// UpdateAgentRunInfo refreshes descriptive fields and status for a running Agent row.
func (s *Store) UpdateAgentRunInfo(ctx context.Context, agentID, name, purpose, intent, model, status string) error {
	res, err := s.exec(ctx, `UPDATE agents SET name = ?, purpose = ?, intent = ?, model = ?, status = ? WHERE id = ?`,
		name, purpose, intent, model, status, agentID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// FinishAgent marks an Agent terminal only when the lease epoch still matches.
// Any supplied events, normally agent.finished, commit in the same transaction
// so a fenced stale worker cannot emit a terminal event.
func (s *Store) FinishAgent(ctx context.Context, agentID string, epoch int64, status, resultID string, events ...OrderedEventInput) error {
	if status == "" {
		status = "failed"
	}
	now := time.Now().UTC()
	var appended []OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE agents SET status = ?, result_id = ?, finished_at = ?, lease_until = NULL WHERE id = ? AND lease_epoch = ?`),
			status, resultID, now, agentID, epoch)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrLeaseLost
		}
		for _, in := range events {
			if strings.TrimSpace(in.Kind) == "" {
				in.Kind = EventAgentFinished
			}
			if strings.TrimSpace(in.AgentID) == "" {
				in.AgentID = agentID
			}
			ev, err := s.appendOrderedEventTx(ctx, tx, in)
			if err != nil {
				return err
			}
			appended = append(appended, ev)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, ev := range appended {
		s.emitOrderedPulse(ev)
	}
	return nil
}

// ListToolCalls returns every durable tool call for an Agent ordered by seq.
func (s *Store) ListToolCalls(ctx context.Context, agentID string) ([]ToolCall, error) {
	rows, err := s.query(ctx, `SELECT `+toolCallCols+` FROM tool_calls WHERE agent_id = ? ORDER BY seq ASC`, agentID)
	out, err := scanAll(rows, err, scanToolCall)
	if out == nil {
		out = []ToolCall{}
	}
	return out, err
}

// ClaimIncidentAgent atomically reserves a watcher slot for fingerprint so duplicate
// concurrent Agents cannot start for the same slot and incident fingerprint.
func (s *Store) ClaimIncidentAgent(ctx context.Context, fingerprint, spaceID, watcherID, agentID string) (bool, error) {
	fingerprint, agentID = strings.TrimSpace(fingerprint), strings.TrimSpace(agentID)
	if fingerprint == "" || agentID == "" {
		return false, fmt.Errorf("incident fingerprint and agent id are required")
	}
	now := time.Now().UTC()
	claimed := false
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO incidents (fingerprint, space_id, watcher_id, first_at, last_at, attempts, agent_id, state, last_attempt_at) VALUES (?, ?, ?, ?, ?, 1, ?, 'running', ?) ON CONFLICT(fingerprint) DO NOTHING`),
			fingerprint, spaceID, watcherID, now, now, agentID, now)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 1 {
			claimed = true
			return nil
		}
		res, err = tx.ExecContext(ctx, s.rebind(`UPDATE incidents SET agent_id = ?, state = 'running', attempts = attempts + 1, last_at = ?, last_attempt_at = ? WHERE fingerprint = ? AND state <> 'running'`),
			agentID, now, now, fingerprint)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		claimed = n == 1
		return nil
	})
	return claimed, err
}

// ReleaseIncidentAgent finishes a running incident reservation held by agentID.
func (s *Store) ReleaseIncidentAgent(ctx context.Context, fingerprint, agentID, state string) error {
	if strings.TrimSpace(state) == "" {
		state = "open"
	}
	now := time.Now().UTC()
	return s.execErr(ctx, `UPDATE incidents SET state = ?, last_at = ?, last_attempt_at = ? WHERE fingerprint = ? AND agent_id = ? AND state = 'running'`,
		state, now, now, strings.TrimSpace(fingerprint), strings.TrimSpace(agentID))
}

// ReclaimExpiredLeases transfers expired running leases to newOwner and marks incomplete external tool calls ambiguous.
// Read and workspace tool calls stay intent so a resumed Agent may rerun them safely.
func (s *Store) ReclaimExpiredLeases(ctx context.Context, newOwner string, ttl time.Duration) ([]Agent, []ToolCall, error) {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	now := time.Now().UTC()
	reclaimed := []Agent{}
	ambiguous := []ToolCall{}
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, s.rebind(`SELECT `+agentCols+` FROM agents WHERE status = 'running' AND lease_until IS NOT NULL AND lease_until < ? ORDER BY id ASC`), now)
		expired, err := scanAll(rows, err, scanAgent)
		if err != nil {
			return err
		}
		for _, ag := range expired {
			newEpoch := ag.LeaseEpoch + 1
			res, err := tx.ExecContext(ctx, s.rebind(`UPDATE agents SET lease_owner = ?, lease_epoch = ?, lease_until = ? WHERE id = ? AND lease_epoch = ? AND status = 'running' AND lease_until < ?`),
				newOwner, newEpoch, now.Add(ttl), ag.ID, ag.LeaseEpoch, now)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				continue
			}
			callsRows, err := tx.QueryContext(ctx, s.rebind(`SELECT `+toolCallCols+` FROM tool_calls WHERE agent_id = ? AND status = ? AND effect = ? AND lease_epoch < ? ORDER BY seq ASC`),
				ag.ID, ToolCallStatusIntent, string(ToolEffectExternal), newEpoch)
			calls, err := scanAll(callsRows, err, scanToolCall)
			if err != nil {
				return err
			}
			if len(calls) > 0 {
				if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE tool_calls SET status = ?, updated_at = ? WHERE agent_id = ? AND status = ? AND effect = ? AND lease_epoch < ?`),
					ToolCallStatusAmbiguous, now, ag.ID, ToolCallStatusIntent, string(ToolEffectExternal), newEpoch); err != nil {
					return err
				}
				for i := range calls {
					calls[i].Status = ToolCallStatusAmbiguous
					calls[i].UpdatedAt = now
				}
				ambiguous = append(ambiguous, calls...)
			}
			ag.LeaseOwner, ag.LeaseEpoch, ag.LeaseUntil = newOwner, newEpoch, ptrTime(now.Add(ttl))
			reclaimed = append(reclaimed, ag)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return reclaimed, ambiguous, nil
}

func ptrTime(t time.Time) *time.Time { return &t }

const toolCallCols = `agent_id, seq, lease_epoch, call_key, tool, args_json, effect, status, result_json, created_at, updated_at`

func scanToolCall(r rowScanner) (ToolCall, error) {
	var tc ToolCall
	var args, effect, result string
	if err := r.Scan(&tc.AgentID, &tc.Seq, &tc.LeaseEpoch, &tc.CallKey, &tc.Tool, &args, &effect, &tc.Status, &result, &tc.CreatedAt, &tc.UpdatedAt); err != nil {
		return tc, err
	}
	tc.ArgsJSON = rawJSON(args)
	if strings.TrimSpace(result) != "" {
		tc.ResultJSON = json.RawMessage(result)
	}
	tc.Effect = ToolCallEffect(effect)
	return tc, nil
}

// RecordToolCallIntent writes a durable tool_calls row only when epoch matches the Agent's current lease_epoch.
func (s *Store) RecordToolCallIntent(ctx context.Context, tc *ToolCall) error {
	if tc == nil {
		return fmt.Errorf("tool call is required")
	}
	if strings.TrimSpace(tc.AgentID) == "" {
		return fmt.Errorf("agent id is required")
	}
	if strings.TrimSpace(tc.Tool) == "" {
		return fmt.Errorf("tool name is required")
	}
	if tc.Effect == "" {
		tc.Effect = ToolEffectRead
	}
	if !tc.Effect.valid() {
		return fmt.Errorf("invalid tool call effect: %q", tc.Effect)
	}
	if tc.Status == "" {
		tc.Status = ToolCallStatusIntent
	}
	now := time.Now().UTC()
	return s.writeTx(ctx, func(tx *sql.Tx) error {
		var currentEpoch int64
		if err := tx.QueryRowContext(ctx, s.rebind(s.agentEpochLockQuery()), tc.AgentID).Scan(&currentEpoch); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrLeaseLost
			}
			return err
		}
		if currentEpoch != tc.LeaseEpoch {
			return ErrLeaseLost
		}
		if tc.Seq <= 0 {
			if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COALESCE(MAX(seq), 0) + 1 FROM tool_calls WHERE agent_id = ?`), tc.AgentID).Scan(&tc.Seq); err != nil {
				return err
			}
		}
		tc.CreatedAt, tc.UpdatedAt = now, now
		_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO tool_calls (`+toolCallCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			tc.AgentID, tc.Seq, tc.LeaseEpoch, tc.CallKey, tc.Tool, jsonText(tc.ArgsJSON, "{}"), string(tc.Effect), tc.Status, jsonText(tc.ResultJSON, ""), tc.CreatedAt, tc.UpdatedAt)
		return err
	})
}

// MarkToolCallAmbiguous marks an unresolved external intent ambiguous under the current lease.
func (s *Store) MarkToolCallAmbiguous(ctx context.Context, agentID string, seq, epoch int64) error {
	now := time.Now().UTC()
	return s.writeTx(ctx, func(tx *sql.Tx) error {
		var currentEpoch int64
		if err := tx.QueryRowContext(ctx, s.rebind(s.agentEpochLockQuery()), agentID).Scan(&currentEpoch); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrLeaseLost
			}
			return err
		}
		if currentEpoch != epoch {
			return ErrLeaseLost
		}
		_, err := tx.ExecContext(ctx, s.rebind(`UPDATE tool_calls SET status = ?, updated_at = ? WHERE agent_id = ? AND seq = ? AND status = ?`),
			ToolCallStatusAmbiguous, now, agentID, seq, ToolCallStatusIntent)
		return err
	})
}

func (s *Store) agentEpochLockQuery() string {
	if s.driver == DriverPostgres {
		return `SELECT lease_epoch FROM agents WHERE id = ? FOR UPDATE`
	}
	return `SELECT lease_epoch FROM agents WHERE id = ?`
}

// CompleteToolCall records a tool call result only when epoch matches both the Agent and the tool_calls row.
func (s *Store) CompleteToolCall(ctx context.Context, agentID string, seq, epoch int64, status string, resultJSON json.RawMessage) error {
	if strings.TrimSpace(status) == "" {
		status = ToolCallStatusDone
	}
	now := time.Now().UTC()
	return s.writeTx(ctx, func(tx *sql.Tx) error {
		var currentEpoch int64
		if err := tx.QueryRowContext(ctx, s.rebind(s.agentEpochLockQuery()), agentID).Scan(&currentEpoch); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrLeaseLost
			}
			return err
		}
		if currentEpoch != epoch {
			return ErrLeaseLost
		}
		var rowEpoch int64
		err := tx.QueryRowContext(ctx, s.rebind(`SELECT lease_epoch FROM tool_calls WHERE agent_id = ? AND seq = ?`), agentID, seq).Scan(&rowEpoch)
		if err != nil {
			return err
		}
		if rowEpoch != epoch {
			return ErrLeaseLost
		}
		_, err = tx.ExecContext(ctx, s.rebind(`UPDATE tool_calls SET status = ?, result_json = ?, updated_at = ? WHERE agent_id = ? AND seq = ?`),
			status, jsonText(resultJSON, ""), now, agentID, seq)
		return err
	})
}

const blockedCols = `id, space_id, agent_id, kind, title, body, resume, opened_at, closed_at, answer_json, command, rule, options_json, default_answer`

func scanBlockedItem(r rowScanner) (BlockedItem, error) {
	var b BlockedItem
	var answer, options string
	if err := r.Scan(&b.ID, &b.SpaceID, &b.AgentID, &b.Kind, &b.Title, &b.Body, &b.Resume, &b.OpenedAt, &b.ClosedAt, &answer, &b.Command, &b.Rule, &options, &b.Default); err != nil {
		return b, err
	}
	unmarshalInto(options, &b.Options)
	if strings.TrimSpace(answer) != "" {
		b.AnswerJSON = json.RawMessage(answer)
	}
	return b, nil
}

// insertBlockedTx is the one insert of a blocked_items row.
func (s *Store) insertBlockedTx(ctx context.Context, tx *sql.Tx, item *BlockedItem) error {
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO blocked_items (`+blockedCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?, ?, ?)`),
		item.ID, item.SpaceID, item.AgentID, item.Kind, item.Title, item.Body, item.Resume, item.OpenedAt, jsonText(item.AnswerJSON, ""), item.Command, item.Rule, marshalStringSlice(item.Options), item.Default)
	return err
}

// OpenBlockedItem inserts an open Blocked item and emits blocked.opened in the same transaction.
func (s *Store) OpenBlockedItem(ctx context.Context, item *BlockedItem) error {
	if item == nil {
		return fmt.Errorf("blocked item is required")
	}
	if strings.TrimSpace(item.ID) == "" {
		item.ID = NewID()
	}
	if strings.TrimSpace(item.Kind) == "" {
		item.Kind = "question"
	}
	if strings.TrimSpace(item.Title) == "" {
		return fmt.Errorf("blocked item title is required")
	}
	if item.OpenedAt.IsZero() {
		item.OpenedAt = time.Now().UTC()
	}
	item.ClosedAt = nil
	var ev OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		err := s.insertBlockedTx(ctx, tx, item)
		if err != nil {
			return err
		}
		data, err := json.Marshal(item)
		if err != nil {
			return err
		}
		ev, err = s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: item.SpaceID, AgentID: item.AgentID, Kind: EventBlockedOpened, Data: data})
		return err
	})
	if err != nil {
		return err
	}
	s.emitOrderedPulse(ev)
	return nil
}

// CloseBlockedItem closes a Blocked item with an answer and emits blocked.closed in the same transaction.
func (s *Store) CloseBlockedItem(ctx context.Context, id string, answer json.RawMessage) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("blocked item id is required")
	}
	now := time.Now().UTC()
	var ev OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		item, err := scanBlockedItem(tx.QueryRowContext(ctx, s.rebind(`SELECT `+blockedCols+` FROM blocked_items WHERE id = ?`), id))
		if err != nil {
			return err
		}
		if item.ClosedAt != nil {
			return ErrBlockedAlreadyClosed
		}
		answerText := jsonText(answer, "")
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE blocked_items SET closed_at = ?, answer_json = ? WHERE id = ? AND closed_at IS NULL`), now, answerText, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrBlockedAlreadyClosed
		}
		item.ClosedAt = ptrTime(now)
		if answerText != "" {
			item.AnswerJSON = json.RawMessage(answerText)
		}
		data, err := json.Marshal(item)
		if err != nil {
			return err
		}
		ev, err = s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: item.SpaceID, AgentID: item.AgentID, Kind: EventBlockedClosed, Data: data})
		return err
	})
	if err != nil {
		return err
	}
	s.emitOrderedPulse(ev)
	return nil
}

// GetBlockedItem fetches one Blocked item by ID.
func (s *Store) GetBlockedItem(ctx context.Context, id string) (*BlockedItem, error) {
	return scanOne(s.queryRow(ctx, s.rebind(`SELECT `+blockedCols+` FROM blocked_items WHERE id = ?`), strings.TrimSpace(id)), scanBlockedItem)
}

// ListOpenBlockedItems returns open Blocked items ordered by opening time.
func (s *Store) ListOpenBlockedItems(ctx context.Context, spaceID string) ([]BlockedItem, error) {
	q := `SELECT ` + blockedCols + ` FROM blocked_items WHERE closed_at IS NULL`
	var args []any
	if sp := strings.TrimSpace(spaceID); sp != "" {
		q += ` AND space_id = ?`
		args = append(args, sp)
	}
	q += ` ORDER BY opened_at ASC, id ASC`
	out, err := queryAll(ctx, s, q, scanBlockedItem, args...)
	if out == nil {
		out = []BlockedItem{}
	}
	return out, err
}

const previewCols = `id, agent_id, space_id, kind, url, artifact_id, status, expires_at, created_at, updated_at, blob_hash, target_url, sandbox_json`

func scanPreview(r rowScanner) (Preview, error) {
	var p Preview
	var blobHash, targetURL, sandboxJSON string
	if err := r.Scan(&p.ID, &p.AgentID, &p.SpaceID, &p.Kind, &p.URL, &p.ArtifactID, &p.Status, &p.ExpiresAt, &p.CreatedAt, &p.UpdatedAt, &blobHash, &targetURL, &sandboxJSON); err != nil {
		return p, err
	}
	p.BlobHash, p.TargetURL = blobHash, targetURL
	if strings.TrimSpace(sandboxJSON) != "" {
		p.SandboxJSON = json.RawMessage(sandboxJSON)
	}
	return p, nil
}

// UpsertPreview inserts or updates a Preview and emits preview.ready or preview.updated in the same transaction.
func (s *Store) UpsertPreview(ctx context.Context, p *Preview) error {
	if p == nil {
		return fmt.Errorf("preview is required")
	}
	if strings.TrimSpace(p.ID) == "" {
		p.ID = NewID()
	}
	if strings.TrimSpace(p.Kind) == "" {
		p.Kind = "static"
	}
	if strings.TrimSpace(p.Status) == "" {
		p.Status = "ready"
	}
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	var ev OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		var existing string
		err := tx.QueryRowContext(ctx, s.rebind(`SELECT id FROM previews WHERE id = ?`), p.ID).Scan(&existing)
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO previews (`+previewCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET agent_id=excluded.agent_id, space_id=excluded.space_id, kind=excluded.kind,
			url=excluded.url, artifact_id=excluded.artifact_id, status=excluded.status, expires_at=excluded.expires_at,
			blob_hash=excluded.blob_hash, target_url=excluded.target_url, sandbox_json=excluded.sandbox_json, updated_at=excluded.updated_at`),
			p.ID, p.AgentID, p.SpaceID, p.Kind, p.URL, p.ArtifactID, p.Status, p.ExpiresAt, p.CreatedAt, p.UpdatedAt,
			p.BlobHash, p.TargetURL, jsonText(p.SandboxJSON, ""))
		if err != nil {
			return err
		}
		eventKind := EventPreviewReady
		if exists {
			eventKind = EventPreviewUpdated
		}
		data, err := json.Marshal(p)
		if err != nil {
			return err
		}
		ev, err = s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: p.SpaceID, AgentID: p.AgentID, Kind: eventKind, Data: data})
		return err
	})
	if err != nil {
		return err
	}
	s.emitOrderedPulse(ev)
	return nil
}

// GetPreviewByID fetches one Preview by exact ID.
func (s *Store) GetPreviewByID(ctx context.Context, id string) (*Preview, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+previewCols+` FROM previews WHERE id = ?`, strings.TrimSpace(id)), scanPreview)
}

// GetPreview resolves a Preview by ID, then the latest active Preview for an Agent,
// then the latest expired Preview for an Agent so callers can return HTTP 410.
func (s *Store) GetPreview(ctx context.Context, ref string) (*Preview, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, sql.ErrNoRows
	}
	p, err := s.GetPreviewByID(ctx, ref)
	if err == nil {
		return p, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	now := time.Now().UTC()
	return scanOne(s.queryRow(ctx, s.rebind(`SELECT `+previewCols+` FROM previews WHERE agent_id = ?
		ORDER BY CASE WHEN status NOT IN ('expired', 'deleted', 'abandoned') AND (expires_at IS NULL OR expires_at > ?) THEN 0 ELSE 1 END,
		updated_at DESC, created_at DESC, id DESC LIMIT 1`), ref, now), scanPreview)
}

// GetActivePreviewForAgent returns the most recent active Preview for an Agent,
// optionally filtered to one kind.
func (s *Store) GetActivePreviewForAgent(ctx context.Context, agentID, kind string) (*Preview, error) {
	now := time.Now().UTC()
	q := `SELECT ` + previewCols + ` FROM previews WHERE agent_id = ? AND status NOT IN ('expired', 'deleted', 'abandoned') AND (expires_at IS NULL OR expires_at > ?)`
	args := []any{strings.TrimSpace(agentID), now}
	if k := strings.TrimSpace(kind); k != "" {
		q += ` AND kind = ?`
		args = append(args, k)
	}
	q += ` ORDER BY updated_at DESC, created_at DESC, id DESC LIMIT 1`
	return scanOne(s.queryRow(ctx, s.rebind(q), args...), scanPreview)
}

// ListPreviewsForAgent returns every Preview for an Agent ordered by latest update.
func (s *Store) ListPreviewsForAgent(ctx context.Context, agentID string) ([]Preview, error) {
	out, err := queryAll(ctx, s, `SELECT `+previewCols+` FROM previews WHERE agent_id = ? ORDER BY updated_at DESC, created_at DESC, id DESC`, scanPreview, strings.TrimSpace(agentID))
	if out == nil {
		out = []Preview{}
	}
	return out, err
}

// TouchPreview refreshes a dynamic Preview idle TTL, capped at DefaultPreviewTTL.
func (s *Store) TouchPreview(ctx context.Context, id string, ttl time.Duration) error {
	if ttl <= 0 || ttl > DefaultPreviewTTL {
		ttl = DefaultPreviewTTL
	}
	now := time.Now().UTC()
	return s.execErr(ctx, `UPDATE previews SET expires_at = ?, updated_at = ? WHERE id = ? AND status NOT IN ('expired', 'deleted', 'abandoned')`,
		now.Add(ttl), now, strings.TrimSpace(id))
}

// PreviewHandleDestroyer destroys a held preview sandbox handle from stored sandbox JSON.
type PreviewHandleDestroyer func(ctx context.Context, sandboxJSON json.RawMessage) error

// ExpireStalePreviews marks active Previews whose expires_at passed as expired,
// emits preview.expired in the same transaction, and destroys their held sandbox handles.
func (s *Store) ExpireStalePreviews(ctx context.Context, destroyers ...PreviewHandleDestroyer) ([]Preview, error) {
	now := time.Now().UTC()
	var expired []Preview
	var events []OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, s.rebind(`SELECT `+previewCols+` FROM previews WHERE status NOT IN ('expired', 'deleted', 'abandoned') AND expires_at IS NOT NULL AND expires_at <= ? ORDER BY updated_at ASC, id ASC`), now)
		candidates, err := scanAll(rows, err, scanPreview)
		if err != nil {
			return err
		}
		for _, p := range candidates {
			res, err := tx.ExecContext(ctx, s.rebind(`UPDATE previews SET status = 'expired', updated_at = ? WHERE id = ? AND status NOT IN ('expired', 'deleted', 'abandoned')`), now, p.ID)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				continue
			}
			p.Status, p.UpdatedAt = "expired", now
			data, err := json.Marshal(p)
			if err != nil {
				return err
			}
			ev, err := s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: p.SpaceID, AgentID: p.AgentID, Kind: EventPreviewExpired, Data: data})
			if err != nil {
				return err
			}
			expired = append(expired, p)
			events = append(events, ev)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, ev := range events {
		s.emitOrderedPulse(ev)
	}
	var destroy PreviewHandleDestroyer
	if len(destroyers) > 0 {
		destroy = destroyers[0]
	}
	if destroy == nil {
		return expired, nil
	}
	var destroyErr error
	for _, p := range expired {
		if len(bytes.TrimSpace(p.SandboxJSON)) == 0 {
			continue
		}
		if derr := destroy(ctx, p.SandboxJSON); derr != nil {
			destroyErr = errors.Join(destroyErr, fmt.Errorf("destroy preview %s sandbox: %w", p.ID, derr))
		}
	}
	return expired, destroyErr
}

// ListPreviews returns active Previews, optionally filtered to one Space.
func (s *Store) ListPreviews(ctx context.Context, spaceID string) ([]Preview, error) {
	q := `SELECT ` + previewCols + ` FROM previews WHERE status NOT IN ('expired', 'deleted') AND (expires_at IS NULL OR expires_at > ?)`
	args := []any{time.Now().UTC()}
	if sp := strings.TrimSpace(spaceID); sp != "" {
		q += ` AND space_id = ?`
		args = append(args, sp)
	}
	q += ` ORDER BY created_at DESC, id ASC`
	out, err := queryAll(ctx, s, q, scanPreview, args...)
	if out == nil {
		out = []Preview{}
	}
	return out, err
}

// RecordGuardRefusal emits guard.refused and opens an irreversible Blocked item in one transaction.
func (s *Store) RecordGuardRefusal(ctx context.Context, spaceID, agentID, cmd, rule, reason string) error {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return fmt.Errorf("command is required")
	}
	rule, reason = strings.TrimSpace(rule), strings.TrimSpace(reason)
	if rule == "" {
		rule = "hard-deny"
	}
	now := time.Now().UTC()
	item := &BlockedItem{
		ID: NewID(), SpaceID: strings.TrimSpace(spaceID), AgentID: strings.TrimSpace(agentID),
		Kind: "irreversible", Title: "Hard-deny: " + rule,
		Body:    fmt.Sprintf("Command: %s\nRule: %s\nReason: %s", cmd, rule, reason),
		Resume:  "Approve a single-use override with a reason to run this exact command once.",
		Command: cmd, Rule: rule, OpenedAt: now,
	}
	refusalData, err := json.Marshal(map[string]any{
		"space_id": item.SpaceID, "agent_id": item.AgentID, "blocked_id": item.ID,
		"command": cmd, "command_hash": CommandHash(cmd), "rule": rule, "reason": reason, "timestamp": now,
	})
	if err != nil {
		return err
	}
	blockedData, err := json.Marshal(item)
	if err != nil {
		return err
	}
	var events []OrderedEvent
	err = s.writeTx(ctx, func(tx *sql.Tx) error {
		if err := s.insertBlockedTx(ctx, tx, item); err != nil {
			return err
		}
		ev, err := s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: item.SpaceID, AgentID: item.AgentID, Kind: EventGuardRefused, Data: refusalData})
		if err != nil {
			return err
		}
		events = append(events, ev)
		ev, err = s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: item.SpaceID, AgentID: item.AgentID, Kind: EventBlockedOpened, Data: blockedData})
		if err != nil {
			return err
		}
		events = append(events, ev)
		return nil
	})
	if err != nil {
		return err
	}
	for _, ev := range events {
		s.emitOrderedPulse(ev)
	}
	return nil
}

// GrantGuardOverride creates a single-use override, emits guard.overridden, and closes the Blocked item atomically.
func (s *Store) GrantGuardOverride(ctx context.Context, spaceID, agentID, blockedID, cmd, rule, janReason string) error {
	spaceID, agentID, blockedID = strings.TrimSpace(spaceID), strings.TrimSpace(agentID), strings.TrimSpace(blockedID)
	cmd, rule, janReason = strings.TrimSpace(cmd), strings.TrimSpace(rule), strings.TrimSpace(janReason)
	if agentID == "" {
		return fmt.Errorf("agent id is required")
	}
	if cmd == "" {
		return fmt.Errorf("command is required")
	}
	if janReason == "" {
		return fmt.Errorf("a reason is required for a guard override")
	}
	if rule == "" {
		rule = "hard-deny"
	}
	now := time.Now().UTC()
	override := GuardOverride{
		AgentID: agentID, CommandHash: CommandHash(cmd), SpaceID: spaceID, BlockedID: blockedID,
		Command: cmd, Rule: rule, Reason: janReason, CreatedAt: now,
	}
	overrideData, _ := json.Marshal(override)
	var events []OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO guard_overrides (agent_id, command_hash, space_id, blocked_id, command, rule, reason, consumed, created_at, consumed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, FALSE, ?, NULL)
			ON CONFLICT(agent_id, command_hash) DO UPDATE SET space_id=excluded.space_id, blocked_id=excluded.blocked_id,
			command=excluded.command, rule=excluded.rule, reason=excluded.reason, consumed=FALSE, created_at=excluded.created_at, consumed_at=NULL`),
			override.AgentID, override.CommandHash, override.SpaceID, override.BlockedID, override.Command, override.Rule, override.Reason, override.CreatedAt); err != nil {
			return err
		}
		ev, err := s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: spaceID, AgentID: agentID, Kind: EventGuardOverridden, Data: overrideData})
		if err != nil {
			return err
		}
		events = append(events, ev)
		if blockedID != "" {
			item, err := scanBlockedItem(tx.QueryRowContext(ctx, s.rebind(`SELECT `+blockedCols+` FROM blocked_items WHERE id = ?`), blockedID))
			if err != nil {
				return err
			}
			if item.ClosedAt != nil {
				return ErrBlockedAlreadyClosed
			}
			answer, _ := json.Marshal(map[string]any{"approve": true, "reason": janReason, "override": override})
			res, err := tx.ExecContext(ctx, s.rebind(`UPDATE blocked_items SET closed_at = ?, answer_json = ? WHERE id = ? AND closed_at IS NULL`), now, string(answer), blockedID)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				return ErrBlockedAlreadyClosed
			}
			item.ClosedAt = ptrTime(now)
			item.AnswerJSON = answer
			data, err := json.Marshal(item)
			if err != nil {
				return err
			}
			ev, err := s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: item.SpaceID, AgentID: item.AgentID, Kind: EventBlockedClosed, Data: data})
			if err != nil {
				return err
			}
			events = append(events, ev)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, ev := range events {
		s.emitOrderedPulse(ev)
	}
	return nil
}

// ConsumeGuardOverride atomically marks the exact single-use override consumed.
func (s *Store) ConsumeGuardOverride(ctx context.Context, agentID, cmd string) (bool, error) {
	agentID, cmd = strings.TrimSpace(agentID), strings.TrimSpace(cmd)
	if agentID == "" || cmd == "" {
		return false, nil
	}
	res, err := s.exec(ctx, `UPDATE guard_overrides SET consumed = TRUE, consumed_at = ? WHERE agent_id = ? AND command_hash = ? AND consumed = FALSE`,
		time.Now().UTC(), agentID, CommandHash(cmd))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// GetGuardOverride reads the current override row for an Agent and exact command.
func (s *Store) GetGuardOverride(ctx context.Context, agentID, cmd string) (*GuardOverride, error) {
	var o GuardOverride
	var consumedAt sql.NullTime
	err := s.queryRow(ctx, `SELECT agent_id, command_hash, space_id, blocked_id, command, rule, reason, consumed, created_at, consumed_at FROM guard_overrides WHERE agent_id = ? AND command_hash = ?`,
		strings.TrimSpace(agentID), CommandHash(cmd)).Scan(&o.AgentID, &o.CommandHash, &o.SpaceID, &o.BlockedID, &o.Command, &o.Rule, &o.Reason, &o.Consumed, &o.CreatedAt, &consumedAt)
	if err != nil {
		return nil, err
	}
	if consumedAt.Valid {
		t := consumedAt.Time
		o.ConsumedAt = &t
	}
	return &o, nil
}

// ExpirePreview marks one Preview expired and emits preview.expired in one transaction.
func (s *Store) ExpirePreview(ctx context.Context, id string) (*Preview, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, sql.ErrNoRows
	}
	now := time.Now().UTC()
	var expired Preview
	var ev OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		p, err := scanPreview(tx.QueryRowContext(ctx, s.rebind(`SELECT `+previewCols+` FROM previews WHERE id = ?`), id))
		if err != nil {
			return err
		}
		switch strings.ToLower(strings.TrimSpace(p.Status)) {
		case "expired", "deleted", "abandoned":
			expired = p
			return nil
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE previews SET status = 'expired', updated_at = ? WHERE id = ?`), now, p.ID); err != nil {
			return err
		}
		p.Status, p.UpdatedAt = "expired", now
		data, err := json.Marshal(p)
		if err != nil {
			return err
		}
		ev, err = s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: p.SpaceID, AgentID: p.AgentID, Kind: EventPreviewExpired, Data: data})
		expired = p
		return err
	})
	if err != nil {
		return nil, err
	}
	if ev.ID != "" {
		s.emitOrderedPulse(ev)
	}
	return &expired, nil
}

// V2State is one consistent read of v2 spine rows with the event watermark they reflect.
type V2State struct {
	WatermarkSeq int64
	Spaces       []Project
	Agents       []Agent
	Blocked      []BlockedItem
	Previews     []Preview
}

// ReadV2State reads the v2 snapshot state and watermark from one database snapshot.
func (s *Store) ReadV2State(ctx context.Context) (V2State, error) {
	var out V2State
	opts := &sql.TxOptions{ReadOnly: true}
	if s.driver == DriverPostgres {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT value FROM event_seq_counter WHERE id = 1), 0)`).Scan(&out.WatermarkSeq); err != nil {
		return out, fmt.Errorf("read event watermark: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+projectCols+` FROM projects ORDER BY last_touched_at DESC`)
	spaces, err := scanAll(rows, err, scanProject)
	if err != nil {
		return out, fmt.Errorf("read spaces: %w", err)
	}
	rows, err = tx.QueryContext(ctx, `SELECT `+agentCols+` FROM agents ORDER BY started_at ASC, id ASC`)
	agents, err := scanAll(rows, err, scanAgent)
	if err != nil {
		return out, fmt.Errorf("read agents: %w", err)
	}
	rows, err = tx.QueryContext(ctx, `SELECT `+blockedCols+` FROM blocked_items WHERE closed_at IS NULL ORDER BY opened_at ASC, id ASC`)
	blocked, err := scanAll(rows, err, scanBlockedItem)
	if err != nil {
		return out, fmt.Errorf("read blocked items: %w", err)
	}
	rows, err = tx.QueryContext(ctx, s.rebind(`SELECT `+previewCols+` FROM previews WHERE status NOT IN ('expired', 'deleted') AND (expires_at IS NULL OR expires_at > ?) ORDER BY created_at DESC, id ASC`), time.Now().UTC())
	previews, err := scanAll(rows, err, scanPreview)
	if err != nil {
		return out, fmt.Errorf("read previews: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return out, err
	}
	out.Spaces, out.Agents, out.Blocked, out.Previews = nonNilSlice(spaces), nonNilSlice(agents), nonNilSlice(blocked), nonNilSlice(previews)
	return out, nil
}

func nonNilSlice[T any](in []T) []T {
	if in == nil {
		return []T{}
	}
	return in
}

// ErrNeedsReason says that approving an irreversible item needs a reason.
var ErrNeedsReason = errors.New("approving an irreversible item requires a reason")

// AnswerBlockedItem closes an open Blocked item or Question with the user's answer.
// Approving an irreversible item needs a reason and grants a single use override instead.
func (s *Store) AnswerBlockedItem(ctx context.Context, id string, answer json.RawMessage) (*BlockedItem, error) {
	existing, err := s.GetBlockedItem(ctx, id)
	if err != nil {
		return nil, err
	}
	if existing.ClosedAt != nil {
		return nil, ErrBlockedAlreadyClosed
	}
	granted := false
	if existing.Kind == "irreversible" && len(answer) > 0 {
		var decision struct {
			Approve bool   `json:"approve"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal(answer, &decision) == nil && decision.Approve {
			if strings.TrimSpace(decision.Reason) == "" {
				return nil, ErrNeedsReason
			}
			err, granted = s.GrantGuardOverride(ctx, existing.SpaceID, existing.AgentID, existing.ID, existing.Command, existing.Rule, decision.Reason), true
		}
	}
	if !granted {
		err = s.CloseBlockedItem(ctx, id, answer)
	}
	if err != nil {
		return nil, err
	}
	return s.GetBlockedItem(ctx, id)
}
