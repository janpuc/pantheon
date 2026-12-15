package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBuildCLIPromptPreservesGuidancePacketHistoryAndPrompt(t *testing.T) {
	longContent := strings.Repeat("x", 3500)
	var history []Message
	for i := 0; i < 18; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		history = append(history, Message{Role: role, Content: "turn-" + string(rune('a'+i))})
	}
	history = append(history, Message{Role: "user", Content: "test 2"})
	history = append(history, Message{Role: "assistant", Content: longContent})

	prompt := BuildCLIPrompt(TurnRequest{
		CompiledPacket:    "# Project Context\nPantheon control plane",
		LocalSystemPrompt: "Pinned workspace: ~/Development/janpuc/pantheon",
		History:           history,
		UserPrompt:        "Now test 3, please.",
	})

	for _, want := range []string{
		"Answer conversational replies and follow-ups directly from <recent_conversation>",
		"Never inspect the runner container's own filesystem",
		"# Project Context\nPantheon control plane",
		"Pinned workspace: ~/Development/janpuc/pantheon",
		"<recent_conversation>",
		"User: test 2",
		"</recent_conversation>",
		"Now test 3, please.",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected BuildCLIPrompt to contain %q, got:\n%s", want, prompt)
		}
	}
	// History capped to last 16 messages: oldest turns (turn-a, turn-b, turn-c, turn-d) dropped.
	if strings.Contains(prompt, "User: turn-a") || strings.Contains(prompt, "Assistant: turn-b") {
		t.Fatalf("expected oldest history beyond last 16 turns to be pruned")
	}
	// Single long message capped at 3000 runes.
	if strings.Contains(prompt, strings.Repeat("x", 3001)) {
		t.Fatalf("expected single long history message to be capped at 3000 runes")
	}

	// Custom SystemPrompt overrides DefaultMouthCLIGuidance cleanly.
	custom := BuildCLIPrompt(TurnRequest{
		SystemPrompt: "Custom harness rule",
		UserPrompt:   "hi",
	})
	if !strings.Contains(custom, "Custom harness rule") || strings.Contains(custom, "Never inspect the runner container") {
		t.Fatalf("expected custom SystemPrompt to override default guidance, got:\n%s", custom)
	}
}

func TestRemoteSubRequestForwardsHistoryAndSystemPrompt(t *testing.T) {
	var received RemoteSubRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(TurnResult{
			Engine: "acp",
			Model:  received.Model,
			Text:   "Test 3 acknowledged.",
		})
	}))
	defer srv.Close()

	adapter := NewRemoteSubAdapter("acp", srv.URL, "tok", "agy", "acp")
	res, err := adapter.RunTurn(context.Background(), TurnRequest{
		Model:             "sub/agy/gemini-4-neon",
		SystemPrompt:      "Custom sys",
		LocalSystemPrompt: "Local pin note",
		CompiledPacket:    "Packet",
		History: []Message{
			{Role: "user", Content: "test 1"},
			{Role: "assistant", Content: "Test 1 acknowledged."},
			{Role: "user", Content: "test 2"},
			{Role: "assistant", Content: "Test 2 acknowledged."},
		},
		UserPrompt: "Now test 3, please.",
	}, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Text != "Test 3 acknowledged." {
		t.Fatalf("unexpected response text: %q", res.Text)
	}
	if len(received.History) != 4 || received.History[0].Content != "test 1" || received.History[3].Content != "Test 2 acknowledged." {
		t.Fatalf("expected full History forwarded in RemoteSubRequest, got %+v", received.History)
	}
	if received.SystemPrompt != "Custom sys" || received.LocalSystemPrompt != "Local pin note" {
		t.Fatalf("expected SystemPrompt and LocalSystemPrompt forwarded, got %+v", received)
	}
}
