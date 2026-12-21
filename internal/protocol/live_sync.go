package protocol

import (
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

// liveTurnBroadcaster fans out coalesced ephemeral chat turn updates over RealtimeHub
// so Web, iOS, and Mac TUI stay live-synced while a turn streams on another device.
type liveTurnBroadcaster struct {
	srv          *Server
	disabled     bool
	turnID       string
	clientTurnID string
	projectID    string

	mu            sync.Mutex
	deltaBuf      strings.Builder
	thoughtBuf    strings.Builder
	lastDeltaAt   time.Time
	lastThoughtAt time.Time
}

func newLiveTurnBroadcaster(srv *Server, fork bool, turnID, clientTurnID, projectID string) *liveTurnBroadcaster {
	return &liveTurnBroadcaster{
		srv:          srv,
		disabled:     fork || srv == nil,
		turnID:       turnID,
		clientTurnID: strings.TrimSpace(clientTurnID),
		projectID:    projectID,
	}
}

func (b *liveTurnBroadcaster) broadcast(event string, extra map[string]any) {
	if b == nil || b.disabled {
		return
	}
	payload := map[string]any{
		"turn_id":    b.turnID,
		"project_id": b.projectID,
		"event":      event,
	}
	if b.clientTurnID != "" {
		payload["client_turn_id"] = b.clientTurnID
	}
	for k, v := range extra {
		payload[k] = v
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	b.srv.Realtime().Broadcast(brain.PulseEvent{
		Kind:      brain.PulseStreamLive,
		ProjectID: b.projectID,
		ID:        b.turnID,
		Data:      raw,
	})
}

func (b *liveTurnBroadcaster) flushLocked() {
	if b.thoughtBuf.Len() > 0 {
		txt := b.thoughtBuf.String()
		b.thoughtBuf.Reset()
		b.lastThoughtAt = time.Now()
		b.broadcast("thought", map[string]any{"text": txt})
	}
	if b.deltaBuf.Len() > 0 {
		txt := b.deltaBuf.String()
		b.deltaBuf.Reset()
		b.lastDeltaAt = time.Now()
		b.broadcast("delta", map[string]any{"text": txt})
	}
}

func (b *liveTurnBroadcaster) appendDelta(text string) {
	if b == nil || b.disabled || text == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.thoughtBuf.Len() > 0 {
		txt := b.thoughtBuf.String()
		b.thoughtBuf.Reset()
		b.lastThoughtAt = time.Now()
		b.broadcast("thought", map[string]any{"text": txt})
	}
	b.deltaBuf.WriteString(text)
	if b.lastDeltaAt.IsZero() || time.Since(b.lastDeltaAt) >= 80*time.Millisecond || b.deltaBuf.Len() >= 256 {
		txt := b.deltaBuf.String()
		b.deltaBuf.Reset()
		b.lastDeltaAt = time.Now()
		b.broadcast("delta", map[string]any{"text": txt})
	}
}

func (b *liveTurnBroadcaster) appendThought(text string) {
	if b == nil || b.disabled || text == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.thoughtBuf.WriteString(text)
	if b.lastThoughtAt.IsZero() || time.Since(b.lastThoughtAt) >= 120*time.Millisecond || b.thoughtBuf.Len() >= 256 {
		txt := b.thoughtBuf.String()
		b.thoughtBuf.Reset()
		b.lastThoughtAt = time.Now()
		b.broadcast("thought", map[string]any{"text": txt})
	}
}

func (b *liveTurnBroadcaster) emit(event string, extra map[string]any) {
	if b == nil || b.disabled {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.flushLocked()
	b.broadcast(event, extra)
}

func (b *liveTurnBroadcaster) close() {
	if b == nil || b.disabled {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.flushLocked()
}
