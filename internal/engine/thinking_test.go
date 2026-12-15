package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

func TestACPTurnClientThoughtChunksEmitThoughtDeltaAndPopulateThinking(t *testing.T) {
	ctx := context.Background()
	var events []StreamEvent
	client := &acpTurnClient{
		onEvent: func(ev StreamEvent) {
			events = append(events, ev)
		},
	}

	if err := client.SessionUpdate(ctx, acp.SessionNotification{
		Update: acp.UpdateAgentThoughtText("Checking cluster context. "),
	}); err != nil {
		t.Fatalf("SessionUpdate thought 1: %v", err)
	}
	if err := client.SessionUpdate(ctx, acp.SessionNotification{
		Update: acp.UpdateAgentThoughtText("No tools needed."),
	}); err != nil {
		t.Fatalf("SessionUpdate thought 2: %v", err)
	}
	if err := client.SessionUpdate(ctx, acp.SessionNotification{
		Update: acp.UpdateAgentMessageText("All healthy."),
	}); err != nil {
		t.Fatalf("SessionUpdate message: %v", err)
	}

	wantThinking := "Checking cluster context. No tools needed."
	if got := client.thinking.String(); got != wantThinking {
		t.Fatalf("client.thinking = %q, want %q", got, wantThinking)
	}
	if got := client.text.String(); got != "All healthy." {
		t.Fatalf("client.text = %q, want %q", got, "All healthy.")
	}

	var thoughtDeltas []string
	var textDeltas []string
	for _, ev := range events {
		switch ev.Type {
		case "thought_delta":
			thoughtDeltas = append(thoughtDeltas, ev.Text)
		case "text_delta":
			textDeltas = append(textDeltas, ev.Text)
		}
	}
	if len(thoughtDeltas) != 2 || strings.Join(thoughtDeltas, "") != wantThinking {
		t.Fatalf("unexpected thought_delta events: %+v", thoughtDeltas)
	}
	if len(textDeltas) != 1 || textDeltas[0] != "All healthy." {
		t.Fatalf("unexpected text_delta events: %+v", textDeltas)
	}
}

func TestAPIAdapterReasoningContentSSEAndJSONFallback(t *testing.T) {
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`{"choices":[{"delta":{"reasoning_content":"Step 1: verify state. "}}]}`,
			`{"choices":[{"delta":{"reasoning":"Step 2: answer concisely."}}]}`,
			`{"choices":[{"delta":{"content":"Done."}}]}`,
			`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":8}}`,
		}
		for _, c := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer sseSrv.Close()

	adapter := NewAPIAdapter(sseSrv.URL, "", nil)
	var thoughtEvents []string
	var textEvents []string
	res, err := adapter.RunTurn(context.Background(), TurnRequest{
		Model:      "test/reasoning-model",
		UserPrompt: "Check",
	}, func(ev StreamEvent) {
		switch ev.Type {
		case "thought_delta":
			thoughtEvents = append(thoughtEvents, ev.Text)
		case "text_delta":
			textEvents = append(textEvents, ev.Text)
		}
	})
	if err != nil {
		t.Fatalf("RunTurn SSE: %v", err)
	}
	wantThought := "Step 1: verify state. Step 2: answer concisely."
	if res.Thinking != wantThought {
		t.Fatalf("res.Thinking = %q, want %q", res.Thinking, wantThought)
	}
	if res.Text != "Done." {
		t.Fatalf("res.Text = %q, want %q", res.Text, "Done.")
	}
	if strings.Join(thoughtEvents, "") != wantThought {
		t.Fatalf("streamed thoughtEvents = %+v, want %q", thoughtEvents, wantThought)
	}
	if strings.Join(textEvents, "") != "Done." {
		t.Fatalf("streamed textEvents = %+v, want Done.", textEvents)
	}

	jsonSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","reasoning_content":"Non-stream thought.","content":"OK"}}],"usage":{"prompt_tokens":5,"completion_tokens":3}}`))
	}))
	defer jsonSrv.Close()

	jsonAdapter := NewAPIAdapter(jsonSrv.URL, "", nil)
	var fallbackThoughts []string
	res2, err := jsonAdapter.RunTurn(context.Background(), TurnRequest{
		Model:      "test/reasoning-model",
		UserPrompt: "Check",
	}, func(ev StreamEvent) {
		if ev.Type == "thought_delta" {
			fallbackThoughts = append(fallbackThoughts, ev.Text)
		}
	})
	if err != nil {
		t.Fatalf("RunTurn JSON fallback: %v", err)
	}
	if res2.Thinking != "Non-stream thought." {
		t.Fatalf("res2.Thinking = %q, want %q", res2.Thinking, "Non-stream thought.")
	}
	if len(fallbackThoughts) != 1 || fallbackThoughts[0] != "Non-stream thought." {
		t.Fatalf("fallbackThoughts = %+v", fallbackThoughts)
	}
}
