package brain

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// eventSeqLockID is the fixed PostgreSQL advisory transaction lock key for event seq assignment.
const eventSeqLockID int64 = 704173801

// Closed v2 event vocabulary. agent.delta is live streaming only and is not persisted.
const (
	EventSpaceCreated    = "space.created"
	EventSpaceUpdated    = "space.updated"
	EventSpaceStage      = "space.stage"
	EventSpaceHealth     = "space.health"
	EventMsgUser         = "msg.user"
	EventMsgMirror       = "msg.mirror"
	EventMsgAgent        = "msg.agent"
	EventMsgReveal       = "msg.reveal"
	EventAgentDelta      = "agent.delta"
	EventAgentStarted    = "agent.started"
	EventAgentStep       = "agent.step"
	EventAgentWaiting    = "agent.waiting"
	EventAgentStalled    = "agent.stalled"
	EventAgentSteered    = "agent.steered"
	EventAgentFinished   = "agent.finished"
	EventPreviewReady    = "preview.ready"
	EventPreviewUpdated  = "preview.updated"
	EventPreviewExpired  = "preview.expired"
	EventResultReady     = "result.ready"
	EventResultLanded    = "result.landed"
	EventResultPublished = "result.published"
	EventResultDeployed  = "result.deployed"
	EventResultUndone    = "result.undone"
	EventWatchFired      = "watch.fired"
	EventBlockedOpened   = "blocked.opened"
	EventBlockedClosed   = "blocked.closed"
	EventRuleUpdated     = "rule.updated"
	EventUsageUpdated    = "usage.updated"
	EventGuardRefused    = "guard.refused"
	EventGuardOverridden = "guard.overridden"
)

var validEventV2Kinds = map[string]struct{}{
	EventSpaceCreated:    {},
	EventSpaceUpdated:    {},
	EventSpaceStage:      {},
	EventSpaceHealth:     {},
	EventMsgUser:         {},
	EventMsgMirror:       {},
	EventMsgAgent:        {},
	EventMsgReveal:       {},
	EventAgentDelta:      {},
	EventAgentStarted:    {},
	EventAgentStep:       {},
	EventAgentWaiting:    {},
	EventAgentStalled:    {},
	EventAgentSteered:    {},
	EventAgentFinished:   {},
	EventPreviewReady:    {},
	EventPreviewUpdated:  {},
	EventPreviewExpired:  {},
	EventResultReady:     {},
	EventResultLanded:    {},
	EventResultPublished: {},
	EventResultDeployed:  {},
	EventResultUndone:    {},
	EventWatchFired:      {},
	EventBlockedOpened:   {},
	EventBlockedClosed:   {},
	EventRuleUpdated:     {},
	EventUsageUpdated:    {},
	EventGuardRefused:    {},
	EventGuardOverridden: {},
}

// IsValidEventV2Kind reports whether kind belongs to the closed v2 event vocabulary.
func IsValidEventV2Kind(kind string) bool {
	_, ok := validEventV2Kinds[kind]
	return ok
}

// OrderedEventInput describes one commit-ordered event to append.
type OrderedEventInput struct {
	SpaceID   string
	AgentID   string
	Kind      string
	Data      json.RawMessage
	SessionID string
	RunID     string
}

// OrderedEvent is one persisted event with a monotonic commit-ordered seq.
type OrderedEvent struct {
	Seq       int64           `json:"seq"`
	ID        string          `json:"id"`
	SpaceID   string          `json:"space_id,omitempty"`
	AgentID   string          `json:"agent_id,omitempty"`
	Kind      string          `json:"kind"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
}

const orderedEventCols = `seq, id, project_id, agent_id, kind, data, created_at`

func scanOrderedEvent(r rowScanner) (OrderedEvent, error) {
	var ev OrderedEvent
	var data string
	if err := r.Scan(&ev.Seq, &ev.ID, &ev.SpaceID, &ev.AgentID, &ev.Kind, &data, &ev.CreatedAt); err != nil {
		return ev, err
	}
	if strings.TrimSpace(data) == "" {
		data = "{}"
	}
	ev.Data = json.RawMessage(data)
	return ev, nil
}

func normalizeOrderedEventData(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.RawMessage(`{}`), nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return nil, fmt.Errorf("event data is not valid JSON: %w", err)
	}
	return json.RawMessage(compact.Bytes()), nil
}

// orderedEventWakeup is the compact fixed-shape pg_notify payload. Listeners read
// the full event from the events table, so the wakeup carries only seq and kind.
type orderedEventWakeup struct {
	Seq  int64  `json:"seq"`
	Kind string `json:"kind"`
}

func orderedEventWakeupPayload(ev OrderedEvent) ([]byte, error) {
	return json.Marshal(orderedEventWakeup{Seq: ev.Seq, Kind: ev.Kind})
}

func orderedEventPulse(ev OrderedEvent) PulseEvent {
	data, _ := json.Marshal(ev)
	return PulseEvent{
		Kind:      PulseOrderedEvent,
		ProjectID: ev.SpaceID,
		ID:        ev.ID,
		Timestamp: ev.CreatedAt.UnixMilli(),
		Data:      data,
	}
}

func (s *Store) emitOrderedPulse(ev OrderedEvent) {
	s.emitLocalPulse(orderedEventPulse(ev))
}

// writeTx serializes writes on SQLite via s.writeMu and runs fn in one transaction.
func (s *Store) writeTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if s.driver == DriverSQLite {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
	}
	return s.inTx(ctx, fn)
}

// AppendOrderedEvent appends one event with the next monotonic seq and commits it atomically.
func (s *Store) AppendOrderedEvent(ctx context.Context, in OrderedEventInput) (OrderedEvent, error) {
	var out OrderedEvent
	if err := s.writeTx(ctx, func(tx *sql.Tx) error {
		ev, err := s.appendOrderedEventTx(ctx, tx, in)
		if err != nil {
			return err
		}
		out = ev
		return nil
	}); err != nil {
		return OrderedEvent{}, err
	}
	s.emitOrderedPulse(out)
	return out, nil
}

// MutateMetaAndAppendOrderedEvent reads the requested pantheon_meta keys, applies updates,
// and appends one ordered event inside a single atomic transaction serialized by the event lock.
func (s *Store) MutateMetaAndAppendOrderedEvent(
	ctx context.Context,
	keys []string,
	fn func(meta map[string]string) (updates map[string]string, ev OrderedEventInput, err error),
) (OrderedEvent, error) {
	var out OrderedEvent
	if err := s.writeTx(ctx, func(tx *sql.Tx) error {
		if s.driver == DriverPostgres {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, eventSeqLockID); err != nil {
				return fmt.Errorf("acquire event seq lock: %w", err)
			}
		}
		meta := make(map[string]string, len(keys))
		for _, key := range keys {
			var val string
			err := tx.QueryRowContext(ctx, s.rebind(`SELECT value FROM pantheon_meta WHERE key = ?`), key).Scan(&val)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("read meta %q: %w", key, err)
			}
			if err == nil {
				meta[key] = val
			}
		}
		updates, evIn, err := fn(meta)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		for k, v := range updates {
			if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO pantheon_meta (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`), k, v, now); err != nil {
				return fmt.Errorf("write meta %q: %w", k, err)
			}
		}
		ev, err := s.appendOrderedEventTx(ctx, tx, evIn)
		if err != nil {
			return err
		}
		out = ev
		return nil
	}); err != nil {
		return OrderedEvent{}, err
	}
	s.emitOrderedPulse(out)
	return out, nil
}

// AppendOrderedEventTx appends one event inside tx, taking the event seq lock in the same transaction.
// On SQLite callers may use writeTx to hold s.writeMu across the transaction commit.
func (s *Store) AppendOrderedEventTx(ctx context.Context, tx *sql.Tx, in OrderedEventInput) (OrderedEvent, error) {
	if s.driver == DriverSQLite {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
	}
	return s.appendOrderedEventTx(ctx, tx, in)
}

func (s *Store) appendOrderedEventTx(ctx context.Context, tx *sql.Tx, in OrderedEventInput) (OrderedEvent, error) {
	kind := strings.TrimSpace(in.Kind)
	if kind == EventAgentDelta {
		return OrderedEvent{}, fmt.Errorf("event kind %q is live streaming only and cannot be persisted", EventAgentDelta)
	}
	if !IsValidEventV2Kind(kind) {
		return OrderedEvent{}, fmt.Errorf("invalid v2 event kind: %q", in.Kind)
	}
	data, err := normalizeOrderedEventData(in.Data)
	if err != nil {
		return OrderedEvent{}, err
	}
	if s.driver == DriverPostgres {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, eventSeqLockID); err != nil {
			return OrderedEvent{}, fmt.Errorf("acquire event seq lock: %w", err)
		}
	}
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT value FROM event_seq_counter WHERE id = 1`).Scan(&seq); err != nil {
		return OrderedEvent{}, fmt.Errorf("read event seq counter: %w", err)
	}
	seq++
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE event_seq_counter SET value = ? WHERE id = 1`), seq); err != nil {
		return OrderedEvent{}, fmt.Errorf("advance event seq counter: %w", err)
	}
	now := time.Now().UTC()
	id := NewID()
	sessionID := defaultStr(in.SessionID, defaultStr(in.SpaceID, "default"))
	if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO events (id, session_id, parent_event_id, project_id, run_id, kind, payload_json, compiled, created_at, seq, agent_id, data) VALUES (?, ?, '', ?, ?, ?, ?, FALSE, ?, ?, ?, ?)`),
		id, sessionID, in.SpaceID, in.RunID, kind, string(data), now, seq, in.AgentID, string(data)); err != nil {
		return OrderedEvent{}, fmt.Errorf("insert ordered event: %w", err)
	}
	ev := OrderedEvent{Seq: seq, ID: id, SpaceID: in.SpaceID, AgentID: in.AgentID, Kind: kind, Data: data, CreatedAt: now}
	if s.driver == DriverPostgres {
		payload, err := orderedEventWakeupPayload(ev)
		if err != nil {
			return OrderedEvent{}, err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_notify($1, $2)`, PulseChannel, string(payload)); err != nil {
			return OrderedEvent{}, fmt.Errorf("notify ordered event: %w", err)
		}
	}
	return ev, nil
}

// ListEventsAfterSeq returns persisted ordered events with seq greater than afterSeq.
func (s *Store) ListEventsAfterSeq(ctx context.Context, afterSeq int64, spaceID, agentID string, limit int) ([]OrderedEvent, error) {
	if limit <= 0 {
		limit = 1000
	}
	q := `SELECT ` + orderedEventCols + ` FROM events WHERE seq IS NOT NULL AND seq > ?`
	args := []any{afterSeq}
	if space := strings.TrimSpace(spaceID); space != "" {
		q += ` AND project_id = ?`
		args = append(args, space)
	}
	if agent := strings.TrimSpace(agentID); agent != "" {
		q += ` AND agent_id = ?`
		args = append(args, agent)
	}
	q += ` ORDER BY seq ASC LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, q, args...)
	out, err := scanAll(rows, err, scanOrderedEvent)
	if out == nil {
		out = []OrderedEvent{}
	}
	return out, err
}

// CurrentEventWatermark returns the durable high-water event seq counter, or 0 when no events were assigned.
func (s *Store) CurrentEventWatermark(ctx context.Context) (int64, error) {
	var seq int64
	err := s.queryRow(ctx, `SELECT COALESCE((SELECT value FROM event_seq_counter WHERE id = 1), 0)`).Scan(&seq)
	return seq, err
}
