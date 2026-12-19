package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
)

func TestStreamNavigateFromChatAndBoundMCP(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	t.Cleanup(srv.CodeMode.Close)
	srv.InternalMCP = "http://runner.example.test/mcp"
	ctx := t.Context()
	if err := srv.Brain.Store.UpsertProject(ctx, &brain.Project{ID: "timer"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.Brain.Store.UpsertRun(ctx, &brain.Run{ID: "chime-agent", ProjectID: "timer", Status: "running"}); err != nil {
		t.Fatal(err)
	}

	srv.Engines = engine.NewRegistry(&stubFallbackEngine{name: "api", fn: func(ctx context.Context, req engine.TurnRequest, _ func(engine.StreamEvent)) (*engine.TurnResult, error) {
		if _, err := srv.CodeMode.ExecuteCode(ctx, codemode.ExecRequest{Code: `return pantheon.navigate({space_id:"timer"})`}); err != nil {
			return nil, err
		}
		u, err := url.Parse(req.MCPServerURL)
		if err != nil {
			return nil, err
		}
		body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"execute_code","arguments":{"code":"return pantheon.navigate({run_id:'chime-agent'})"}}}`)
		r := httptest.NewRequest(http.MethodPost, u.RequestURI(), bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"isError":true`) {
			return nil, fmt.Errorf("MCP navigation returned %d: %s", w.Code, w.Body)
		}
		return &engine.TurnResult{Engine: "api", Model: req.Model, Text: "Opened"}, nil
	}})
	w := forgeRequest(h, http.MethodPost, "/api/v1/stream/chat", `{"message":"Go to timer","stream":true}`)
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	stream := w.Body.String()
	for _, want := range []string{
		"event: navigate\ndata: {\"space_id\":\"timer\"}\n\n",
		"event: navigate\ndata: {\"run_id\":\"chime-agent\"}\n\n",
		"event: done\n",
	} {
		if !strings.Contains(stream, want) {
			t.Fatalf("missing %q in %s", want, stream)
		}
	}
	if strings.Count(stream, "event: navigate") != 2 {
		t.Fatalf("duplicate navigation events: %s", stream)
	}
	if _, err := srv.CodeMode.ExecuteCode(ctx, codemode.ExecRequest{Code: `return pantheon.navigate({space_id:"timer"})`}); err == nil {
		t.Fatal("navigation acted outside a bound turn")
	}
}

func TestStreamLiveCardAndProjectURL(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	t.Cleanup(srv.CodeMode.Close)
	store := srv.Brain.Store
	project := &brain.Project{ID: "timer", Name: "Timer", Stage: brain.StageBuilding}
	if err := store.UpsertProject(t.Context(), project); err != nil {
		t.Fatal(err)
	}
	get := func(path string, out any) {
		t.Helper()
		w := forgeRequest(h, http.MethodGet, path, "")
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	var listing struct{ Projects []brain.Project }
	get("/api/v1/projects", &listing)
	if len(listing.Projects) != 1 || listing.Projects[0].LiveURL != "" {
		t.Fatalf("projects before deployment = %+v", listing)
	}
	const liveURL = "https://timer.apps.example.org"
	project.Stage, project.LiveURL = brain.StageLive, liveURL
	raw, err := json.Marshal(map[string]any{"project": project, "url": liveURL})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err := store.SaveLiveApp(t.Context(), project, brain.OrderedEventInput{
			SpaceID: project.ID, Kind: brain.EventSpaceStage, Data: raw,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	get("/api/v1/projects", &listing)
	if len(listing.Projects) != 1 || listing.Projects[0].LiveURL != liveURL {
		t.Fatalf("projects after deployment = %+v", listing)
	}
	var history struct{ Events []brain.Event }
	get("/api/v1/stream/events?project_id=timer", &history)
	if len(history.Events) != 1 || history.Events[0].Kind != brain.EventRunCard || history.Events[0].RunID != "" {
		t.Fatalf("expected one live card in Stream history, got %+v", history.Events)
	}
	var card map[string]string
	if err := json.Unmarshal(history.Events[0].Payload, &card); err != nil || len(card) != 4 ||
		card["state"] != "live" || card["space_id"] != "timer" || card["url"] != liveURL || card["text"] != "Timer is live" {
		t.Fatalf("live card payload = %+v, %v", card, err)
	}
}

func TestStreamNormalizesACPToolTitlesInLiveAndStoredRows(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	t.Cleanup(srv.CodeMode.Close)
	path := ".gemini" + "/antigravity-cli/mcp/pantheon-codemode fixture/execute code.json"
	args, _ := json.Marshal(map[string]string{"path": path})
	srv.Engines = engine.NewRegistry(&stubFallbackEngine{name: "api", fn: func(_ context.Context, req engine.TurnRequest, emit func(engine.StreamEvent)) (*engine.TurnResult, error) {
		emit(engine.StreamEvent{Type: "tool_start", ToolName: path, ToolCallID: "one", ToolArgs: string(args)})
		emit(engine.StreamEvent{Type: "tool_result", ToolName: path, ToolCallID: "one", ToolResult: path})
		return &engine.TurnResult{Engine: "acp", Model: req.Model, Text: "Done", ToolTraces: []engine.ToolTrace{{Name: path, Arguments: args, Output: path}}}, nil
	}})
	w := forgeRequest(h, http.MethodPost, "/api/v1/stream/chat", `{"message":"Check the app","stream":true}`)
	stream := w.Body.String()
	if strings.Contains(stream, path) || strings.Count(stream, `"tool_name":"execute_code"`) != 2 || !strings.Contains(stream, `"name":"execute_code"`) {
		t.Fatalf("tool row was not normalized: %s", stream)
	}
	history := forgeRequest(h, http.MethodGet, "/api/v1/stream/events", "").Body.String()
	if strings.Contains(history, path) || !strings.Contains(history, `"name":"execute_code"`) {
		t.Fatalf("persisted tool row was not normalized: %s", history)
	}
}
