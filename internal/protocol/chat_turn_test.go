package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/prometheus/client_golang/prometheus"
)

func TestChatHistoryCapsOnlyReplayedAssistantText(t *testing.T) {
	longText := strings.Repeat("界", 4000)
	data, err := json.Marshal(map[string]string{"text": longText})
	if err != nil {
		t.Fatal(err)
	}
	history := buildMouthHistory([]brain.Event{{Kind: brain.EventUserMsg, Payload: data}, {Kind: brain.EventAssistantMsg, Payload: data}})
	if len(history) != 2 || history[0].Content != longText || len(history[1].Content) > 8<<10 || !utf8.ValidString(history[1].Content) || !strings.HasSuffix(history[1].Content, "[Earlier assistant message truncated.]") {
		t.Fatalf("unexpected replay lengths or truncation: messages=%d", len(history))
	}
	var saved map[string]string
	if err := json.Unmarshal(data, &saved); err != nil || saved["text"] != longText {
		t.Fatalf("original event was changed: %v", err)
	}
}

func TestChatSSEThoughtProgressAndLastContext(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	srv.Engines = engine.NewRegistry(&stubFallbackEngine{name: "api", fn: func(_ context.Context, req engine.TurnRequest, emit func(engine.StreamEvent)) (*engine.TurnResult, error) {
		emit(engine.StreamEvent{Type: "thought_progress", Tokens: 17})
		return &engine.TurnResult{Engine: "api", Model: req.Model, Text: "Done", InputTokens: 200000, ContextTokens: 32000}, nil
	}})
	r := forgeRequest(h, http.MethodPost, "/api/v1/stream/chat", `{"session_id":"context-test","message":"hello","stream":true}`)
	body := r.Body.String()
	if r.Code != http.StatusOK || !strings.Contains(body, "event: thought\ndata: {\"text\":\"\",\"tokens\":17}") || !strings.Contains(body, `"context":{"input_tokens":32000,"window":128000,"pct":25}`) || !strings.Contains(body, `"input_tokens":200000`) {
		t.Fatalf("unexpected chat response: %s", body)
	}
	usage, err := srv.Brain.Store.MouthContextInputs(t.Context())
	if err != nil || len(usage) != 1 || usage[0].InputTokens != 200000 || usage[0].ContextTokens != 32000 {
		t.Fatalf("stored context and accounting disagree: %+v %v", usage, err)
	}
}

func TestChatPeekUsesFastRoleAndSlimContext(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx, store := t.Context(), srv.Brain.Store
	const space, session, fast = "demo", "peek-session", "test/fast"
	srv.Router.SetRolesConfig(router.RolesConfig{Fast: router.RoleConfig{Primary: fast}})
	if err := store.UpsertProject(ctx, &brain.Project{ID: space}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertCompiledContext(ctx, &brain.CompiledContext{Scope: "project:" + space, PacketMarkdown: "compiled packet sentinel"}); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.appendEventJSON(ctx, session, space, brain.EventUserMsg, map[string]any{"text": "history sentinel"}); err != nil {
		t.Fatal(err)
	}
	var symbols []brain.SpaceSymbol
	for i := range 7 {
		symbols = append(symbols, brain.SpaceSymbol{FilePath: "main.go", SymbolName: fmt.Sprintf("Widgets%d", i), Line: i + 1})
		if err := srv.Brain.Retain(ctx, &brain.Claim{Scope: "project:" + space, Statement: fmt.Sprintf("Widgets support case %d", i), Confidence: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.ReplaceSpaceSymbols(ctx, space, symbols); err != nil {
		t.Fatal(err)
	}
	srv.Engines = engine.NewRegistry(&stubFallbackEngine{name: "api", fn: func(_ context.Context, req engine.TurnRequest, _ func(engine.StreamEvent)) (*engine.TurnResult, error) {
		if req.Model != fast || req.MaxSteps != 3 || len(req.History) != 0 || strings.Contains(req.CompiledPacket, "compiled packet sentinel") || strings.Count(req.CompiledPacket, "| `Widgets") != 5 || strings.Count(req.CompiledPacket, "- Widgets support case") != 3 {
			t.Errorf("unexpected peek request: %+v", req)
		}
		return &engine.TurnResult{Engine: "api", Model: req.Model, Text: "Done"}, nil
	}})
	w := forgeRequest(h, http.MethodPost, "/api/v1/stream/chat", `{"session_id":"peek-session","project_id":"demo","message":"Widgets","role":"deep","model":"test/other","peek":true,"stream":true}`)
	body := w.Body.String()
	start, _, _ := strings.Cut(body, "\n\n")
	if w.Code != http.StatusOK || !strings.Contains(start, "event: start") || !strings.Contains(start, `"role":"fast"`) || !strings.Contains(start, `"model":"test/fast"`) ||
		!strings.Contains(start, `"effort":"low"`) || strings.Count(body, `"effort":"low"`) < 2 {
		t.Fatalf("bad peek SSE: %s", body)
	}
	if events, err := store.ListEvents(ctx, session, space, 10); err != nil || len(events) != 1 {
		t.Fatalf("peek was stored: %+v %v", events, err)
	}
}

func TestChatDisconnectPersistsCancellationWithoutRunnerError(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	reg := prometheus.NewRegistry()
	srv.Metrics = NewMetrics(reg)
	var logs bytes.Buffer
	srv.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	started := make(chan struct{})
	srv.Engines = engine.NewRegistry(&stubFallbackEngine{name: "api", fn: func(ctx context.Context, _ engine.TurnRequest, _ func(engine.StreamEvent)) (*engine.TurnResult, error) {
		close(started)
		<-ctx.Done()
		return nil, errors.New("subscription runner connection reset")
	}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/stream/chat", strings.NewReader(`{"session_id":"cancel-test","message":"hello","stream":true}`)).WithContext(ctx)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		h.ServeHTTP(w, r)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not stop")
	}
	if !strings.Contains(logs.String(), "stream_turn_cancelled") || strings.Contains(logs.String(), "turn_error") || strings.Contains(w.Body.String(), "event: error") {
		t.Fatalf("cancellation became an error: logs %s SSE %s", &logs, w.Body)
	}
	events, err := srv.Brain.Store.ListEvents(t.Context(), "cancel-test", "", 10)
	if err != nil || len(events) != 2 || events[1].Kind != brain.EventAssistantMsg {
		t.Fatalf("missing cancellation event: %+v %v", events, err)
	}
	var payload map[string]any
	if err := json.Unmarshal(events[1].Payload, &payload); err != nil || payload["status"] != "cancelled" || payload["turn_id"] == "" {
		t.Fatalf("bad cancellation marker: %s %v", events[1].Payload, err)
	}
	if history := buildMouthHistory(events); len(history) != 1 || history[0].Role != "user" {
		t.Fatalf("cancellation marker was replayed as a model response: %+v", history)
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != "pantheon_turns_total" {
			continue
		}
		for _, metric := range f.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "status" && label.GetValue() == "cancelled" && metric.GetCounter().GetValue() == 1 {
					return
				}
			}
		}
	}
	t.Fatal("missing cancelled turn metric")
}
