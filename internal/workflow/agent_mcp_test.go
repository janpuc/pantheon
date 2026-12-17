package workflow

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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
