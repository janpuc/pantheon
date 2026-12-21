package protocol

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/janpuc/pantheon/internal/brain"
)

// RealtimeHub fans out lightweight PulseEvent notifications to connected SSE clients
// and optionally bridges cross-replica updates via PostgreSQL LISTEN/NOTIFY.
type RealtimeHub struct {
	mu          sync.RWMutex
	subscribers map[chan brain.PulseEvent]struct{}
	pgConnected atomic.Bool
	pgStartOnce sync.Once
}

func NewRealtimeHub() *RealtimeHub {
	return &RealtimeHub{subscribers: make(map[chan brain.PulseEvent]struct{})}
}

func (h *RealtimeHub) Subscribe() chan brain.PulseEvent {
	ch := make(chan brain.PulseEvent, 64)
	h.mu.Lock()
	h.subscribers[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *RealtimeHub) Unsubscribe(ch chan brain.PulseEvent) {
	if h == nil || ch == nil {
		return
	}
	h.mu.Lock()
	_, ok := h.subscribers[ch]
	if ok {
		delete(h.subscribers, ch)
	}
	h.mu.Unlock()
	if ok {
		close(ch)
	}
}

func (h *RealtimeHub) Broadcast(ev brain.PulseEvent) {
	if h == nil {
		return
	}
	if ev.Timestamp == 0 {
		ev.Timestamp = time.Now().UTC().UnixMilli()
	}
	h.mu.RLock()
	for ch := range h.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
	h.mu.RUnlock()
}

func (h *RealtimeHub) PostgresConnected() bool {
	return h != nil && h.pgConnected.Load()
}

// StartPostgresListener starts an auto-reconnecting PostgreSQL LISTEN loop on pantheon_events.
func (h *RealtimeHub) StartPostgresListener(ctx context.Context, dsn string, logger *slog.Logger) {
	dsn = strings.TrimSpace(dsn)
	if h == nil || dsn == "" {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	h.pgStartOnce.Do(func() {
		go h.listenPostgresLoop(ctx, dsn, logger)
	})
}

func (h *RealtimeHub) listenPostgresLoop(ctx context.Context, dsn string, logger *slog.Logger) {
	const maxBackoff = 30 * time.Second
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			h.pgConnected.Store(false)
			return
		}
		err := h.listenPostgresOnce(ctx, dsn, logger, func() { backoff = time.Second })
		h.pgConnected.Store(false)
		if ctx.Err() != nil {
			return
		}
		logger.Warn("postgres realtime listener disconnected, retrying", "err", err, "backoff", backoff.String())
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (h *RealtimeHub) listenPostgresOnce(ctx context.Context, dsn string, logger *slog.Logger, onConnected func()) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = conn.Close(closeCtx)
		cancel()
	}()
	if _, err := conn.Exec(ctx, "LISTEN "+brain.PulseChannel); err != nil {
		return err
	}
	h.pgConnected.Store(true)
	if onConnected != nil {
		onConnected()
	}
	logger.Info("postgres realtime listener connected", "channel", brain.PulseChannel)
	for {
		notif, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var ev brain.PulseEvent
		if err := json.Unmarshal([]byte(notif.Payload), &ev); err != nil {
			logger.Warn("ignore malformed realtime pulse payload", "err", err)
			continue
		}
		h.Broadcast(ev)
	}
}

// Realtime returns the lazily initialized RealtimeHub and ensures Store writes emit local pulses
// whenever PostgreSQL LISTEN is not active.
func (s *Server) Realtime() *RealtimeHub {
	s.realtimeOnce.Do(func() {
		if s.realtimeHub == nil {
			s.realtimeHub = NewRealtimeHub()
		}
		if s.Brain != nil && s.Brain.Store != nil {
			hub := s.realtimeHub
			store := s.Brain.Store
			store.SetNotifier(func(ev brain.PulseEvent) {
				switch ev.Kind {
				case brain.PulseForgeUpdated, brain.PulseRunUpdated, brain.PulseInboxUpdated, brain.PulseProjectUpdated:
					s.markStatusDirty()
				}
				if store.Driver() == brain.DriverPostgres && hub.PostgresConnected() {
					return
				}
				hub.Broadcast(ev)
			})
		}
	})
	return s.realtimeHub
}

// StartRealtime initializes the RealtimeHub and starts the PostgreSQL LISTEN listener when applicable.
func (s *Server) StartRealtime(ctx context.Context, pgDSN string) {
	hub := s.Realtime()
	s.realtimeStartOnce.Do(func() {
		if s.Brain != nil && s.Brain.Store != nil && s.Brain.Store.Driver() == brain.DriverPostgres && strings.TrimSpace(pgDSN) != "" {
			hub.StartPostgresListener(ctx, pgDSN, s.Logger)
		}
	})
}

func (s *Server) broadcastStatusChange(p map[string]any) {
	data, err := json.Marshal(map[string]any{
		"quotas": p["quotas"], "counters": p["counters"], "inbox_open_count": p["inbox_open_count"],
		"project_count": p["project_count"], "active_runs": p["active_runs"], "low_pool_warning": p["low_pool_warning"],
		"foreground_model": p["foreground_model"], "display_name": p["display_name"],
		"global_foreground_model": p["global_foreground_model"], "space_models": p["space_models"],
	})
	if err != nil {
		return
	}
	s.status.pulseMu.Lock()
	defer s.status.pulseMu.Unlock()
	if string(data) == s.status.lastPulse {
		return
	}
	s.status.lastPulse = string(data)
	s.Realtime().Broadcast(brain.PulseEvent{Kind: brain.PulseStatus, Data: data})
}

func (s *Server) handleRealtime(w http.ResponseWriter, r *http.Request) {
	sendSSE, sendRaw, ok := startSSE(w)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	hub := s.Realtime()
	ch := hub.Subscribe()
	if s.Metrics != nil && s.Metrics.Telemetry != nil {
		s.Metrics.Telemetry.RealtimeSubscribers.Inc()
		defer s.Metrics.Telemetry.RealtimeSubscribers.Dec()
	}
	defer hub.Unsubscribe(ch)

	sendRaw(": connected\n\n")
	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			sendRaw(": keepalive\n\n")
		case ev, ok := <-ch:
			if !ok {
				return
			}
			sendSSE("pulse", ev)
		}
	}
}
