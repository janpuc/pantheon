package workflow

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/serverconfig"
)

type agentSessionAdapter func(context.Context, engine.TurnRequest) (*engine.TurnResult, error)

func (agentSessionAdapter) Name() string { return "pi-rpc" }

func (a agentSessionAdapter) RunTurn(ctx context.Context, req engine.TurnRequest, _ func(engine.StreamEvent)) (*engine.TurnResult, error) {
	return a(ctx, req)
}

func TestAgentSubscriptionUsesActiveRunMCP(t *testing.T) {
	for _, tc := range []struct {
		name, hit, finish string
		cached, output    int
	}{
		{name: "cached input is free", cached: 995, output: 5},
		{name: "output budget", hit: "output_tokens", cached: 995, output: 11},
		{name: "uncached input budget", hit: "input_tokens", cached: 980, output: 5},
		{name: "turn limit", hit: "turns", finish: "max_turns", cached: 995, output: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testAgentSubscriptionMCP(t, tc.hit, tc.finish, tc.cached, tc.output)
		})
	}
}

func testAgentSubscriptionMCP(t *testing.T, wantHit, finish string, cached, output int) {
	t.Helper()
	api := httptest.NewServer(http.NotFoundHandler())
	defer api.Close()
	m := buildTestManager(t, api)
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	mcp := httptest.NewServer(m.RunMCPHandler())
	defer mcp.Close()
	m.AgentMCPURL = mcp.URL + "/mcp"
	in := testBuildInput(t, m, "Create main.go")
	in.JournalVersion, in.Mode, in.Model = agentRecoveryJournalVersion, serverconfig.WorkerModeAgent, "sub/pi-rpc/test-model"
	in.Budget.MaxTokens, in.Budget.MaxInputTokens = 10, 10
	var endpoint, token string
	call := func(ctx context.Context, body string) (int, string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
		if err != nil {
			return 0, "", err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		resp, err := mcp.Client().Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(data), err
	}
	m.Engines = engine.NewRegistry(agentSessionAdapter(func(ctx context.Context, req engine.TurnRequest) (*engine.TurnResult, error) {
		endpoint, token = req.MCPServerURL, req.MCPToken
		if endpoint != mcp.URL+"/mcp/run/"+in.RunID || token == "" || req.WorkDir != "" {
			return nil, fmt.Errorf("subscription request did not bind the sandbox through MCP")
		}
		if !strings.HasPrefix(req.UserPrompt, subscriptionAgentToolNote) {
			return nil, fmt.Errorf("subscription prompt does not point the model at the Forge tools: %q", req.UserPrompt)
		}
		for _, tool := range []struct{ body, want string }{
			{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_file","arguments":{"path":"main.go","content":"package main\n"}}}`, "Wrote main.go"},
			{`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"finish","arguments":{"summary":"Created the package"}}}`, "Created the package"},
		} {
			code, out, err := call(ctx, tool.body)
			if err != nil || code != http.StatusOK || !strings.Contains(out, tool.want) {
				return nil, fmt.Errorf("MCP call: HTTP %d %q %v", code, out, err)
			}
		}
		return &engine.TurnResult{InputTokens: 1000, CachedTokens: cached, OutputTokens: output, FinishReason: finish}, nil
	}))
	verdict, err := m.executeRunSteps(t.Context(), in, nil)
	if err != nil || verdict == nil || verdict.Success != (wantHit == "") || verdict.BudgetHit != wantHit ||
		len(verdict.Sensors) != 1 || !verdict.Sensors[0].Passed {
		t.Fatalf("subscription agent did not verify: %+v %v", verdict, err)
	}
	ch, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
	if err != nil || ch.Files["main.go"] != "package main\n" || (wantHit != "" && ch.Status != brain.ForgeStatusFailed) {
		t.Fatalf("MCP edit was not captured: %+v %v", ch, err)
	}
	code, _, err := call(t.Context(), `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if err != nil || code != http.StatusNotFound {
		t.Fatalf("MCP served a finished run: HTTP %d %v", code, err)
	}
}
