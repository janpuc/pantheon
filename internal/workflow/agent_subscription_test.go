//go:build e2e

package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/serverconfig"
)

type agentSessionAdapter func(context.Context, engine.TurnRequest) (*engine.TurnResult, error)

func (agentSessionAdapter) Name() string { return "pi-rpc" }

func (a agentSessionAdapter) RunTurn(ctx context.Context, req engine.TurnRequest, _ func(engine.StreamEvent)) (*engine.TurnResult, error) {
	return a(ctx, req)
}

func TestAgentSubscriptionClassifiesRemoteResults(t *testing.T) {
	for _, tc := range []struct {
		finish, code string
		provider     bool
	}{
		{"stop", engine.ErrCodeWorkError, false},
		{"content_filter", engine.ErrCodeProviderError, true},
		{"data_inspection_failed", engine.ErrCodeProviderError, true},
	} {
		t.Run(tc.finish, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_ = json.NewEncoder(w).Encode(engine.RemoteSubStreamEvent{
					Type: "result", Result: &engine.TurnResult{FinishReason: tc.finish},
				})
			}))
			defer srv.Close()
			m := buildTestManager(t, srv)
			m.Engines = engine.NewRegistry(engine.NewRemoteSubAdapter("pi-rpc", srv.URL, "", ""))
			m.AgentMCPURL = srv.URL
			in := testBuildInput(t, m, "Create main.go")
			in.Model = "sub/pi-rpc/test-model"
			h := runtime.SandboxHandle{WorkDir: t.TempDir()}
			a := &agentConversation{}
			step := func(_ string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
				return fn(t.Context())
			}
			result, err := m.runAgentSubscription(step, func() int { return 1 }, in, h, m.agentToolOptions(in, h, "", a), a, 1, engine.CompletionUsage{})
			if err != nil || result.Failure == nil || result.Failure.Code != tc.code || result.Failure.ProviderFailure() != tc.provider {
				t.Fatalf("wrong subscription failure: %+v %v", result.Failure, err)
			}
			_, err = m.completeForWorkflow(t.Context(), in.Model, in.Role, "", "Create main.go")
			failure, ok := err.(*engine.EngineError)
			if !ok || failure.Code != tc.code || failure.ProviderFailure() != tc.provider {
				t.Fatalf("wrong subscription bundle failure: %v", err)
			}
		})
	}
}

type agentDrainRuntime struct {
	freshLocalRuntime
	started, release chan struct{}
}

func (rt *agentDrainRuntime) Exec(ctx context.Context, h runtime.SandboxHandle, cmd []string, opts runtime.ExecOpts) (runtime.ExecResult, error) {
	if len(cmd) >= 3 && slices.Equal(cmd[len(cmd)-3:], []string{"sh", "-c", "test -f block-for-drain"}) {
		close(rt.started)
		<-rt.release
		return runtime.ExecResult{}, ctx.Err()
	}
	return rt.freshLocalRuntime.Exec(ctx, h, cmd, opts)
}

func TestAgentSubscriptionDrainFailureStopsRunWithUsage(t *testing.T) {
	const primary = "sub/pi-rpc/test-model"
	const fallback = "openai/fallback-test"
	rt := &agentDrainRuntime{
		freshLocalRuntime: freshLocalRuntime{root: t.TempDir()},
		started:           make(chan struct{}), release: make(chan struct{}),
	}
	toolDone := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	attempted := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case attempted <- struct{}{}:
		default:
			t.Error("workflow started another model attempt before the tool drained")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path != "/v1/turn" {
			t.Error("expected a subscription turn")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var req engine.RemoteSubRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run","arguments":{"command":"test -f block-for-drain"}}}`
		call, err := http.NewRequestWithContext(ctx, http.MethodPost, req.MCPServerURL, strings.NewReader(body))
		if err != nil {
			t.Error(err)
			return
		}
		call.Header.Set("Authorization", "Bearer "+req.MCPToken)
		call.Header.Set("Accept", "application/json, text/event-stream")
		call.Header.Set("Content-Type", "application/json")
		go func() {
			defer close(toolDone)
			resp, err := http.DefaultClient.Do(call)
			if err == nil {
				resp.Body.Close()
			}
		}()
		select {
		case <-rt.started:
		case <-toolDone:
			t.Error("MCP tool did not reach the runtime")
			return
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_ = json.NewEncoder(w).Encode(engine.RemoteSubStreamEvent{
			Type: "result", Result: &engine.TurnResult{Text: "Checked file", InputTokens: 80, CachedTokens: 30, OutputTokens: 50},
		})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	m.Runtime = rt
	m.Engines = engine.NewRegistry(engine.NewRemoteSubAdapter("pi-rpc", srv.URL, "", ""))
	mcp := httptest.NewServer(m.RunMCPHandler())
	defer mcp.Close()
	released := false
	release := func() {
		if !released {
			close(rt.release)
			released = true
		}
	}
	defer release()
	m.AgentMCPURL = mcp.URL
	if err := m.Router.SeedConfiguredModels(t.Context(), srv.URL, "", []router.ModelConfig{
		{ID: primary, Tier: router.TierWorkhorse},
		{ID: fallback, Tier: router.TierWorkhorse},
	}); err != nil {
		t.Fatal(err)
	}
	roles := m.Router.RolesConfig()
	roles.Code.Primary, roles.Code.Fallbacks = primary, []string{fallback}
	m.Router.SetRolesConfig(roles)
	in := testBuildInput(t, m, "Create main.go")
	in.JournalVersion, in.Mode, in.Model = agentBudgetJournalVersion, serverconfig.WorkerModeAgent, primary
	in.Budget.MaxSteps = 1
	checkUsage := func(input, cached, output int) {
		t.Helper()
		run, err := m.Brain.Store.GetRun(t.Context(), in.RunID)
		if err != nil || run.InputTokens != input || run.CachedTokens != cached || run.OutputTokens != output {
			t.Fatalf("want usage %d/%d/%d, got %+v %v", input, cached, output, run, err)
		}
	}
	checkedFailure := false
	v, err := m.executeRunSteps(ctx, in, func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		if strings.HasPrefix(name, "failover_model_") {
			t.Error("cleanup failure entered failover")
		}
		out, err := fn(ctx)
		if name == "agent_session_1" {
			var step budgetedStepResult
			var result journalAgentSession
			if err != nil || json.Unmarshal(out, &step) != nil || json.Unmarshal(step.Output, &result) != nil || result.Failure == nil ||
				result.Failure.Code != engine.ErrCodeCleanupFailed || result.Failure.ProviderFailure() ||
				!strings.Contains(result.Failure.Detail, "did not stop after the session ended") {
				t.Fatalf("expected drain failure: %s %v", out, err)
			}
			checkedFailure = true
			checkUsage(80, 30, 50)
		}
		return out, err
	})
	if err != nil || v == nil || v.Success || !checkedFailure || v.Summary != "Subscription agent cleanup failed." {
		t.Fatalf("workflow did not stop on cleanup failure: %+v %v", v, err)
	}
	checkUsage(80, 30, 50)
	release()
	select {
	case <-toolDone:
	case <-ctx.Done():
		t.Fatal("MCP request did not complete")
	}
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
	var endpoint, cred string
	call := func(ctx context.Context, body string) (int, string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
		if err != nil {
			return 0, "", err
		}
		req.Header.Set("Authorization", "Bearer "+cred)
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
		endpoint = req.MCPServerURL
		cred = req.MCPToken
		if endpoint != mcp.URL+"/mcp/run/"+in.RunID || cred == "" || req.WorkDir != "" {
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
	if err != nil || verdict == nil || !verdict.Success || verdict.BudgetHit != wantHit ||
		len(verdict.Sensors) != 1 || !verdict.Sensors[0].Passed {
		t.Fatalf("subscription agent did not verify: %+v %v", verdict, err)
	}
	ch, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
	if err != nil || ch.Files["main.go"] != "package main\n" || ch.Status != brain.ForgeStatusReady {
		t.Fatalf("MCP edit was not captured: %+v %v", ch, err)
	}
	code, _, err := call(t.Context(), `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	if err != nil || code != http.StatusNotFound {
		t.Fatalf("MCP served a finished run: HTTP %d %v", code, err)
	}
}
