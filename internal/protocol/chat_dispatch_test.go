package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
)

type chatTestRunStarter func(context.Context, string, string, string) (*brain.Run, error)

func (f chatTestRunStarter) StartRun(ctx context.Context, space, prompt, repo string, _ brain.RunBudget) (*brain.Run, error) {
	return f(ctx, space, prompt, repo)
}

func mcpStartRun(h http.Handler, rawURL, name string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
		"name": "execute_code", "arguments": map[string]any{"code": fmt.Sprintf(`return pantheon.startRun("demo", %q)`, name)},
	}})
	if err != nil {
		return err
	}
	r := httptest.NewRequest(http.MethodPost, u.RequestURI(), bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"isError":true`) || !strings.Contains(w.Body.String(), `"id":"`+name+`"`) {
		return fmt.Errorf("MCP startRun HTTP %d: %s", w.Code, w.Body)
	}
	return nil
}

func TestChatDispatchStableBindingWarmReuseAndSurvival(t *testing.T) {
	t.Setenv("PANTHEON_CLAUDE_WARM_STANDBY", "1")
	t.Cleanup(engine.StopClaudeStandby)
	srv, h := newTestForgeServer(t, "")
	t.Cleanup(srv.CodeMode.Close)
	srv.InternalMCP = "http://runner.example.test/mcp?other=keep"
	store := srv.Brain.Store
	if err := store.UpsertProject(t.Context(), &brain.Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	changes := make(map[string]*brain.ForgeChange)
	turns := make(map[string]string)
	srv.CodeMode.Runs = chatTestRunStarter(func(ctx context.Context, space, name, _ string) (*brain.Run, error) {
		origin := codemode.RunOriginFromContext(ctx)
		if origin == nil || origin.SessionID != "stream-1" || origin.ProjectID != "demo" || origin.TurnID == "" {
			t.Errorf("Mouth origin was lost across MCP: %+v", origin)
		} else {
			turns[name] = origin.TurnID
		}
		run := &brain.Run{ID: name, ProjectID: space, Model: "test/worker", Status: "running", Origin: origin}
		if err := store.UpsertRun(ctx, run); err != nil {
			return nil, err
		}
		ch := &brain.ForgeChange{ID: "chg-" + name, Title: "Build a working solution with tests", SpaceID: space, RunID: run.ID}
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			return nil, err
		}
		changes[name] = ch
		return run, nil
	})
	bin := filepath.Join(t.TempDir(), "mock-claude.sh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nread -r line\nprintf '%s\\n' '{\"type\":\"result\",\"result\":\"Done\"}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	claude := engine.NewClaudeCLIAdapter(bin)
	urls := make(map[string]string)
	srv.Engines = engine.NewRegistry(&stubFallbackEngine{name: "api", fn: func(ctx context.Context, req engine.TurnRequest, emit func(engine.StreamEvent)) (*engine.TurnResult, error) {
		urls[req.UserPrompt] = req.MCPServerURL
		if err := mcpStartRun(h, req.MCPServerURL, req.UserPrompt); err != nil {
			t.Error(err)
			return nil, err
		}
		if req.UserPrompt == "build-fail" {
			return nil, errors.New("subscription runner connection reset")
		}
		return claude.RunTurn(ctx, req, emit)
	}})
	for _, tc := range []struct {
		name string
		peek bool
		warm bool
	}{{"build-one", false, false}, {"build-two", false, true}, {"build-peek", true, false}, {"build-fail", false, false}} {
		body := fmt.Sprintf(`{"session_id":"stream-1","project_id":"demo","message":%q,"stream":true,"peek":%v}`, tc.name, tc.peek)
		w := forgeRequest(h, http.MethodPost, "/api/v1/stream/chat", body)
		sse := w.Body.String()
		ch := changes[tc.name]
		if ch == nil || !strings.Contains(sse, "event: dispatch\ndata: {\"run_id\":\""+tc.name+"\"") || !strings.Contains(sse, `"change_id":"`+ch.ID+`","short_id":"`+ch.ShortID+`"`) || !strings.Contains(sse, fmt.Sprintf(`"number":%d,"display_id":"%s","space_id":"demo","title":%q,"model":"test/worker"`, ch.Number, ch.DisplayID, ch.Title)) || strings.Count(sse, `"run_id":"`+tc.name+`"`) != 2 {
			t.Fatalf("bad dispatch in %s: %s", tc.name, sse)
		}
		if tc.name == "build-fail" {
			if !strings.Contains(sse, "event: error") || !strings.Contains(sse, "Your build was sent before that and is running in the Forge as "+ch.QualifiedDisplayID()+".") || strings.Contains(sse, "event: done") {
				t.Fatalf("bad survival report: %s", sse)
			}
		} else if !strings.Contains(sse, "event: done") || strings.Contains(sse, `"warm_reused":true`) != tc.warm {
			t.Fatalf("unexpected warmth for %s: %s", tc.name, sse)
		}
	}
	if urls["build-one"] != urls["build-two"] || urls["build-two"] != urls["build-fail"] || urls["build-one"] == urls["build-peek"] || !strings.Contains(urls["build-one"], "other=keep") {
		t.Fatalf("bad turn binding URLs: %+v", urls)
	}
	events, err := store.ListEvents(t.Context(), "stream-1", "demo", 12)
	if err != nil || len(events) != 6 || events[5].Kind != brain.EventTurnError || !strings.Contains(string(events[5].Payload), `"dispatches":[{"run_id":"build-fail"`) || !strings.Contains(string(events[5].Payload), `"survived":"Your build was sent before that`) {
		t.Fatalf("failure not recorded: %+v %v", events, err)
	}
	// A run card names the turn that started its run. The stored reply of that turn carries
	// the same turn ID, which is how the Stream places the card below its reply.
	for at, name := range map[int]string{1: "build-one", 3: "build-two", 5: "build-fail"} {
		var reply struct {
			TurnID string `json:"turn_id"`
		}
		if err := json.Unmarshal(events[at].Payload, &reply); err != nil || reply.TurnID == "" || reply.TurnID != turns[name] {
			t.Fatalf("reply %d does not carry the turn of %s (%q): %s %v", at, name, turns[name], events[at].Payload, err)
		}
	}
}

func TestChatDispatchIgnoresToolCompletionCapturedByPreviousTurn(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	t.Cleanup(srv.CodeMode.Close)
	toolStarted, allowTool := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-allowTool:
		default:
			close(allowTool)
		}
	}()
	srv.CodeMode.Runs = chatTestRunStarter(func(ctx context.Context, space, name, _ string) (*brain.Run, error) {
		close(toolStarted)
		select {
		case <-allowTool:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &brain.Run{ID: name, ProjectID: space, Status: "running"}, nil
	})
	key := mouthBindingKey(chatRequest{SessionID: "demo"})
	first := &mouthDispatches{id: "first"}
	srv.bindMouthTurn(key, first)
	toolDone := make(chan error, 1)
	go func() { toolDone <- mcpStartRun(h, withMouthBindingURL("/mcp", key), "late-build") }()
	select {
	case <-toolStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("tool did not start")
	}
	first.finish()
	srv.mouthTurns.CompareAndDelete(key, first)
	second := &mouthDispatches{id: "second"}
	srv.bindMouthTurn(key, second)
	close(allowTool)
	select {
	case err := <-toolDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("late tool did not finish")
	}
	if first.hasStarted() || second.hasStarted() {
		t.Fatal("late tool was attributed to a finished or different turn")
	}
}

func TestChatDispatchOverlappingTurnsKeepTheirOwnBinding(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	t.Cleanup(srv.CodeMode.Close)
	srv.InternalMCP = "http://runner.example.test/mcp"
	store := srv.Brain.Store
	if err := store.UpsertProject(t.Context(), &brain.Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	srv.CodeMode.Runs = chatTestRunStarter(func(ctx context.Context, space, name, _ string) (*brain.Run, error) {
		run := &brain.Run{ID: name, ProjectID: space, Model: "test/worker", Status: "running"}
		if err := store.UpsertRun(ctx, run); err != nil {
			return nil, err
		}
		ch := &brain.ForgeChange{ID: "chg-" + name, Title: "Build a working solution", SpaceID: space, RunID: run.ID}
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			return nil, err
		}
		return run, nil
	})
	var mu sync.Mutex
	urls := map[string]string{}
	release := map[string]chan struct{}{"first": make(chan struct{}), "second": make(chan struct{})}
	started := make(chan string, 2)
	srv.Engines = engine.NewRegistry(&stubFallbackEngine{name: "api", fn: func(ctx context.Context, req engine.TurnRequest, emit func(engine.StreamEvent)) (*engine.TurnResult, error) {
		mu.Lock()
		urls[req.UserPrompt] = req.MCPServerURL
		mu.Unlock()
		started <- req.UserPrompt
		select {
		case <-release[req.UserPrompt]:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if err := mcpStartRun(h, req.MCPServerURL, req.UserPrompt); err != nil {
			return nil, err
		}
		return &engine.TurnResult{Engine: "api", Model: req.Model, Text: "Done"}, nil
	}})
	type turnResult struct{ prompt, sse string }
	results := make(chan turnResult, 2)
	run := func(prompt string) {
		go func() {
			body := fmt.Sprintf(`{"session_id":"stream-1","project_id":"demo","message":%q,"stream":true}`, prompt)
			w := forgeRequest(h, http.MethodPost, "/api/v1/stream/chat", body)
			results <- turnResult{prompt, w.Body.String()}
		}()
	}
	run("first")
	if got := <-started; got != "first" {
		t.Fatalf("unexpected first turn: %s", got)
	}
	run("second")
	if got := <-started; got != "second" {
		t.Fatalf("unexpected second turn: %s", got)
	}
	close(release["first"])
	first := <-results
	close(release["second"])
	second := <-results
	mu.Lock()
	firstURL, secondURL := urls["first"], urls["second"]
	mu.Unlock()
	if firstURL == "" || secondURL == "" || firstURL == secondURL {
		t.Fatalf("the overlapping turns share one binding: %q %q", firstURL, secondURL)
	}
	if !strings.Contains(first.sse, "event: dispatch\ndata: {\"run_id\":\"first\"") || strings.Count(first.sse, "event: dispatch") != 1 {
		t.Fatalf("the first turn lost its dispatch: %s", first.sse)
	}
	if !strings.Contains(second.sse, "event: dispatch\ndata: {\"run_id\":\"second\"") || strings.Count(second.sse, "event: dispatch") != 1 {
		t.Fatalf("the second turn claimed the dispatch of the first turn: %s", second.sse)
	}
}

func TestChatDispatchConsecutiveTurnsReuseTheBindingAndTheStandby(t *testing.T) {
	t.Setenv("PANTHEON_CLAUDE_WARM_STANDBY", "1")
	t.Cleanup(engine.StopClaudeStandby)
	srv, h := newTestForgeServer(t, "")
	t.Cleanup(srv.CodeMode.Close)
	srv.InternalMCP = "http://runner.example.test/mcp"
	bin := filepath.Join(t.TempDir(), "mock-claude.sh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nread -r line\nprintf '%s\\n' '{\"type\":\"result\",\"result\":\"Done\"}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	claude := engine.NewClaudeCLIAdapter(bin)
	var mu sync.Mutex
	urls := map[string]string{}
	srv.Engines = engine.NewRegistry(&stubFallbackEngine{name: "api", fn: func(ctx context.Context, req engine.TurnRequest, emit func(engine.StreamEvent)) (*engine.TurnResult, error) {
		mu.Lock()
		urls[req.UserPrompt] = req.MCPServerURL
		mu.Unlock()
		return claude.RunTurn(ctx, req, emit)
	}})
	for _, prompt := range []string{"one", "two"} {
		body := fmt.Sprintf(`{"session_id":"stream-2","project_id":"demo","message":%q,"stream":true}`, prompt)
		w := forgeRequest(h, http.MethodPost, "/api/v1/stream/chat", body)
		if !strings.Contains(w.Body.String(), "event: done") {
			t.Fatalf("turn %s did not finish: %s", prompt, w.Body.String())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if urls["one"] == "" || urls["one"] != urls["two"] {
		t.Fatalf("the consecutive turns did not share one binding: %+v", urls)
	}
}
