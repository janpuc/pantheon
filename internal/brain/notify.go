package brain

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

const (
	// PulseChannel is the PostgreSQL LISTEN/NOTIFY channel used for cross-replica realtime pulses.
	PulseChannel = "pantheon_events"

	PulseStreamEvent    = "stream_event"
	PulseStreamLive     = "stream_live"
	PulseRunUpdated     = "run_updated"
	PulseRunStep        = "run_step"
	PulseInboxUpdated   = "inbox_updated"
	PulseProjectUpdated = "project_updated"
	PulseForgeUpdated   = "forge_updated"
	PulseOrderedEvent   = "ordered_event"
	PulseStatus         = "status"
)

// PulseEvent is a compact state-change notification emitted after Store writes.
type PulseEvent struct {
	Kind      string          `json:"kind"` // stream_event | run_updated | run_step | inbox_updated | project_updated | forge_updated
	ProjectID string          `json:"project_id,omitempty"`
	ID        string          `json:"id,omitempty"`
	Timestamp int64           `json:"ts"`
	Data      json.RawMessage `json:"data,omitempty"`
}

// SetNotifier registers an in-process callback invoked whenever Store mutates watched state.
func (s *Store) SetNotifier(fn func(PulseEvent)) {
	if s == nil {
		return
	}
	s.notifyMu.Lock()
	s.notifier = fn
	s.notifyMu.Unlock()
}

func (s *Store) emitLocalPulse(ev PulseEvent) {
	if s == nil || ev.Kind == "" {
		return
	}
	if ev.Timestamp == 0 {
		ev.Timestamp = time.Now().UTC().UnixMilli()
	}
	s.notifyMu.RLock()
	fn := s.notifier
	s.notifyMu.RUnlock()
	if fn != nil {
		fn(ev)
	}
}

func (s *Store) notify(ctx context.Context, kind, projectID, id string) {
	if s == nil || kind == "" {
		return
	}
	ev := PulseEvent{
		Kind:      kind,
		ProjectID: strings.TrimSpace(projectID),
		ID:        strings.TrimSpace(id),
		Timestamp: time.Now().UTC().UnixMilli(),
	}
	if s.driver == DriverPostgres && s.db != nil {
		if payload, err := json.Marshal(ev); err == nil {
			base := context.Background()
			if ctx != nil {
				base = context.WithoutCancel(ctx)
			}
			nctx, cancel := context.WithTimeout(base, 2*time.Second)
			_, _ = s.db.ExecContext(nctx, `SELECT pg_notify($1, $2)`, PulseChannel, string(payload))
			cancel()
		}
	}
	s.notifyMu.RLock()
	fn := s.notifier
	s.notifyMu.RUnlock()
	if fn != nil {
		fn(ev)
	}
}

func isInboxTask(t *Task) bool {
	return t != nil && (t.Card != nil || t.Status == TaskStatusWaitingHuman || t.Kind == TaskKindHumanGate || t.Kind == TaskKind("decision"))
}
