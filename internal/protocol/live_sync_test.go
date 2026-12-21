package protocol

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
)

func TestLiveTurnBroadcastsStreamLivePulses(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	t.Cleanup(srv.CodeMode.Close)

	srv.Engines = engine.NewRegistry(&stubFallbackEngine{
		name: "api",
		fn: func(_ context.Context, req engine.TurnRequest, emit func(engine.StreamEvent)) (*engine.TurnResult, error) {
			emit(engine.StreamEvent{Type: "thought_delta", Text: "checking files"})
			emit(engine.StreamEvent{Type: "tool_start", ToolCallID: "tc1", ToolName: "execute_code", ToolArgs: `{"script":"pantheon.listSpaces()"}`})
			emit(engine.StreamEvent{Type: "tool_result", ToolCallID: "tc1", ToolName: "execute_code", ToolResult: `["pantheon"]`})
			emit(engine.StreamEvent{Type: "text_delta", Text: "Hello across devices"})
			return &engine.TurnResult{Engine: "api", Model: req.Model, Text: "Hello across devices"}, nil
		},
	})

	ch := srv.Realtime().Subscribe()
	defer srv.Realtime().Unsubscribe(ch)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/stream/chat", strings.NewReader(`{"project_id":"pantheon","message":"hi from web","client_turn_id":"web-turn-1","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/stream/chat => %d: %s", w.Code, w.Body.String())
	}

	seen := map[string]bool{}
	deadline := time.After(2 * time.Second)
	for len(seen) < 6 {
		select {
		case ev := <-ch:
			if ev.Kind != brain.PulseStreamLive {
				continue
			}
			var p map[string]any
			if err := json.Unmarshal(ev.Data, &p); err != nil {
				t.Fatalf("unmarshal live pulse: %v", err)
			}
			if p["client_turn_id"] != "web-turn-1" {
				t.Fatalf("expected client_turn_id=web-turn-1, got %#v", p["client_turn_id"])
			}
			seen[p["event"].(string)] = true
		case <-deadline:
			t.Fatalf("timed out waiting for stream_live pulses, saw=%v", seen)
		}
	}
	for _, want := range []string{"start", "thought", "tool_start", "tool_result", "delta", "done"} {
		if !seen[want] {
			t.Fatalf("missing stream_live event %q (saw=%v)", want, seen)
		}
	}
}
