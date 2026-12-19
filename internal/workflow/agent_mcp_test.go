package workflow

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/runtime"
)

func TestAgentMCPTokenRejectedAfterEpochAdvance(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "mcp.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	m := NewManager(Manager{Brain: brain.NewEngine(store, "", "")})
	ag := &brain.Agent{SpaceID: "space-a", Name: "fix-ci", Purpose: "build"}
	if err := store.CreateAgent(ctx, ag); err != nil {
		t.Fatal(err)
	}
	lease, err := store.AcquireAgentLease(ctx, ag.ID, "worker-a", time.Minute)
	if err != nil || lease.LeaseEpoch != 1 {
		t.Fatalf("first lease: %+v %v", lease, err)
	}
	workDir := t.TempDir()
	tools, err := agenttools.NewToolset(&runtime.LocalRuntime{}, runtime.SandboxHandle{WorkDir: workDir}, agenttools.Options{WorkDir: workDir})
	if err != nil {
		t.Fatal(err)
	}
	m.agentMCP.active.Store(ag.ID, agentMCPSession{ctx: ctx, tools: tools, epoch: lease.LeaseEpoch})
	t.Cleanup(func() { m.agentMCP.active.Delete(ag.ID) })
	handler := httptest.NewServer(m.RunMCPHandler())
	defer handler.Close()

	call := func(token string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, handler.URL+agenttools.RunMCPPathPrefix+ag.ID, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		resp, err := handler.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	tokenEpoch1 := agenttools.RunEpochToken(m.agentMCP.secret, ag.ID, 1)
	if code := call(tokenEpoch1); code != http.StatusOK {
		t.Fatalf("epoch 1 token at epoch 1 = HTTP %d, want 200", code)
	}
	next, err := store.AcquireAgentLease(ctx, ag.ID, "worker-b", time.Minute)
	if err != nil || next.LeaseEpoch != 2 {
		t.Fatalf("second lease: %+v %v", next, err)
	}
	if code := call(tokenEpoch1); code != http.StatusUnauthorized {
		t.Fatalf("stale epoch 1 token after epoch 2 = HTTP %d, want 401", code)
	}
	m.agentMCP.active.Store(ag.ID, agentMCPSession{ctx: ctx, tools: tools, epoch: next.LeaseEpoch})
	if code := call(tokenEpoch1); code != http.StatusUnauthorized {
		t.Fatalf("stale epoch 1 token with epoch 2 session = HTTP %d, want 401", code)
	}
	if code := call(agenttools.RunEpochToken(m.agentMCP.secret, ag.ID, next.LeaseEpoch)); code != http.StatusOK {
		t.Fatalf("epoch 2 token at epoch 2 = HTTP %d, want 200", code)
	}
}

func TestAgentMCPQueuedCallRejectedAfterEpochAdvance(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "mcp.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	m := NewManager(Manager{Brain: brain.NewEngine(store, "", "")})
	ag := &brain.Agent{SpaceID: "space-a", Name: "fix-ci", Purpose: "build"}
	if err := store.CreateAgent(ctx, ag); err != nil {
		t.Fatal(err)
	}
	lease, err := store.AcquireAgentLease(ctx, ag.ID, "worker-a", time.Minute)
	if err != nil || lease.LeaseEpoch != 1 {
		t.Fatalf("first lease: %+v %v", lease, err)
	}
	workDir := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	tools, err := agenttools.NewToolset(&runtime.LocalRuntime{}, runtime.SandboxHandle{WorkDir: workDir}, agenttools.Options{
		WorkDir: workDir,
		ExecCode: func(callCtx context.Context, script string, _ map[string]func(context.Context, json.RawMessage) (string, error)) (string, error) {
			calls.Add(1)
			if script == "first" {
				close(entered)
				select {
				case <-release:
				case <-callCtx.Done():
					return "", callCtx.Err()
				}
				return "first done", nil
			}
			return "second ran", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sessionCtx, sessionCancel := context.WithCancel(ctx)
	defer sessionCancel()
	m.agentMCP.active.Store(ag.ID, agentMCPSession{ctx: sessionCtx, tools: tools, epoch: lease.LeaseEpoch})
	t.Cleanup(func() { m.agentMCP.active.Delete(ag.ID) })
	handler := httptest.NewServer(m.RunMCPHandler())
	defer handler.Close()
	token := agenttools.RunEpochToken(m.agentMCP.secret, ag.ID, lease.LeaseEpoch)
	call := func(script string) (int, string) {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"code","arguments":{"script":"` + script + `"}}}`
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, handler.URL+agenttools.RunMCPPathPrefix+ag.ID, strings.NewReader(body))
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Content-Type", "application/json")
		resp, err := handler.Client().Do(req)
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(data)
	}
	type result struct {
		status int
		body   string
	}
	firstDone := make(chan result, 1)
	go func() {
		status, body := call("first")
		firstDone <- result{status: status, body: body}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("first queued MCP tool never started")
	}
	secondDone := make(chan result, 1)
	go func() {
		status, body := call("second")
		secondDone <- result{status: status, body: body}
	}()
	time.Sleep(50 * time.Millisecond)
	if _, err := store.AcquireAgentLease(ctx, ag.ID, "worker-b", time.Minute); err != nil {
		t.Fatalf("advance lease epoch: %v", err)
	}
	close(release)
	first := <-firstDone
	if first.status != http.StatusOK {
		t.Fatalf("first MCP call HTTP %d: %s", first.status, first.body)
	}
	second := <-secondDone
	if second.status != http.StatusUnauthorized {
		t.Fatalf("queued stale MCP call HTTP %d, want 401: %s", second.status, second.body)
	}
	if calls.Load() != 1 || strings.Contains(second.body, "second ran") {
		t.Fatalf("queued stale MCP call executed the tool: calls=%d body=%s", calls.Load(), second.body)
	}
}
