package tui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestTUILiveSyncRunStepsAndRemoteChatTurn(t *testing.T) {
	var agentDetailHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/agents/run-42":
			agentDetailHits.Add(1)
			_ = json.NewEncoder(w).Encode(V2AgentDetail{Agent: V2Agent{ID: "run-42", Status: "running"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()

	m := NewModel(NewClient(srv.URL, ""), "pantheon")
	m.width, m.height, m.ready = 100, 30, true
	m.focusedAgentID = "run-42"

	// 1. run_step pulse refreshes focusedAgentDetail immediately.
	_, cmd := m.handleRealtimePulse(realtimePulseMsg{
		pulse: RealtimePulse{Kind: brain.PulseRunStep, ProjectID: "pantheon", ID: "run-42"},
	})
	if cmd == nil {
		t.Fatal("expected run_step pulse to schedule agent detail fetch")
	}

	// 2. stream_live pulses from Web stream user prompt, thinking, tool call, and text live into TUI.
	sendLive := func(ev map[string]any) {
		raw, _ := json.Marshal(ev)
		m.applyRemoteLiveTurn(raw)
	}
	sendLive(map[string]any{"turn_id": "t1", "client_turn_id": "web-1", "project_id": "pantheon", "event": "start", "user_text": "check cluster", "model": "gemini/gemini-4-neon"})
	sendLive(map[string]any{"turn_id": "t1", "client_turn_id": "web-1", "project_id": "pantheon", "event": "thought", "text": "reading pods"})
	sendLive(map[string]any{"turn_id": "t1", "client_turn_id": "web-1", "project_id": "pantheon", "event": "tool_start", "tool_name": "execute_code", "args": map[string]any{"script": "mcp.kubectl.get_pods()"}})
	sendLive(map[string]any{"turn_id": "t1", "client_turn_id": "web-1", "project_id": "pantheon", "event": "tool_result", "tool_name": "execute_code", "result": "all healthy"})
	sendLive(map[string]any{"turn_id": "t1", "client_turn_id": "web-1", "project_id": "pantheon", "event": "delta", "text": "Cluster is healthy."})

	if len(m.items) != 2 {
		t.Fatalf("expected 2 live items (user+assistant), got %d", len(m.items))
	}
	asst := m.items[1]
	if asst.Text != "Cluster is healthy." || asst.Thinking != "reading pods" || len(asst.ToolTraces) != 1 || asst.ToolTraces[0].Output != "all healthy" {
		t.Fatalf("unexpected live assistant item: %+v", asst)
	}

	// 3. Echoes matching this TUI's own activeClientTurnID are ignored.
	m.activeClientTurnID = "tui-own-99"
	sendLive(map[string]any{"turn_id": "t2", "client_turn_id": "tui-own-99", "project_id": "pantheon", "event": "start", "user_text": "echo"})
	if len(m.items) != 2 {
		t.Fatalf("expected own turn echo to be ignored, got %d items", len(m.items))
	}
}
