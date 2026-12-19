//go:build e2e

package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/serverconfig"
)

func newCrashTestManager(t *testing.T) *Manager {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	return buildTestManager(t, srv)
}

// Scenario 1: stale owner is fenced out when writing tool_calls or checkpoint after reclaim.
func TestCrashRecoveryStaleOwnerFencedAfterReclaim(t *testing.T) {
	m := newCrashTestManager(t)
	ctx := context.Background()
	store := m.Brain.Store
	ag := &brain.Agent{ID: brain.NewID(), SpaceID: "test-space", Name: "fix-ci", Purpose: "build", Intent: "Fix CI", Status: "running"}
	if err := store.CreateAgent(ctx, ag); err != nil {
		t.Fatal(err)
	}
	stale, err := store.AcquireAgentLease(ctx, ag.ID, "worker-stale", 2*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Millisecond)
	reclaimed, _, err := store.ReclaimExpiredLeases(ctx, "lease-reclaimer", time.Minute)
	if err != nil || len(reclaimed) != 1 || reclaimed[0].ID != ag.ID {
		t.Fatalf("reclaim = %+v, %v", reclaimed, err)
	}
	if reclaimed[0].LeaseEpoch != stale.LeaseEpoch+1 {
		t.Fatalf("reclaimed epoch = %d, want %d", reclaimed[0].LeaseEpoch, stale.LeaseEpoch+1)
	}
	staleCall := &brain.ToolCall{AgentID: ag.ID, LeaseEpoch: stale.LeaseEpoch, Tool: "write_file", Effect: brain.ToolEffectWorkspace, ArgsJSON: []byte(`{"path":"main.go"}`)}
	if err := store.RecordToolCallIntent(ctx, staleCall); !errors.Is(err, brain.ErrLeaseLost) {
		t.Fatalf("stale tool_calls write = %v, want ErrLeaseLost", err)
	}
	if err := store.UpdateAgentCheckpoint(ctx, ag.ID, stale.LeaseEpoch, "refs/pantheon/agents/stale"); !errors.Is(err, brain.ErrLeaseLost) {
		t.Fatalf("stale checkpoint write = %v, want ErrLeaseLost", err)
	}
	fresh := &brain.ToolCall{AgentID: ag.ID, LeaseEpoch: reclaimed[0].LeaseEpoch, Tool: "write_file", Effect: brain.ToolEffectWorkspace, ArgsJSON: []byte(`{"path":"main.go"}`)}
	if err := store.RecordToolCallIntent(ctx, fresh); err != nil {
		t.Fatalf("fresh owner tool call = %v", err)
	}
	if err := store.UpdateAgentCheckpoint(ctx, ag.ID, reclaimed[0].LeaseEpoch, "refs/pantheon/agents/"+ag.ID); err != nil {
		t.Fatalf("fresh owner checkpoint = %v", err)
	}
}

// Scenario 2: incomplete external call becomes ambiguous and is surfaced verification-first,
// while read and workspace calls stay cleanly rerunnable.
func TestCrashRecoveryAmbiguousExternalCallAndVerificationNotice(t *testing.T) {
	m := newCrashTestManager(t)
	ctx := context.Background()
	store := m.Brain.Store
	ag := &brain.Agent{ID: brain.NewID(), SpaceID: "test-space", Name: "debug-api", Purpose: "build", Intent: "Debug API", Status: "running"}
	if err := store.CreateAgent(ctx, ag); err != nil {
		t.Fatal(err)
	}
	lease, err := store.AcquireAgentLease(ctx, ag.ID, "worker-a", 2*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []*brain.ToolCall{
		{AgentID: ag.ID, LeaseEpoch: lease.LeaseEpoch, Tool: "read_file", Effect: brain.ToolEffectRead, ArgsJSON: []byte(`{"path":"main.go"}`)},
		{AgentID: ag.ID, LeaseEpoch: lease.LeaseEpoch, Tool: "edit_file", Effect: brain.ToolEffectWorkspace, ArgsJSON: []byte(`{"path":"main.go"}`)},
		{AgentID: ag.ID, LeaseEpoch: lease.LeaseEpoch, Tool: "code", Effect: brain.ToolEffectExternal, ArgsJSON: []byte(`{"script":"await mcp.k8s.get({})"}`)},
	} {
		if err := store.RecordToolCallIntent(ctx, tc); err != nil {
			t.Fatalf("record %s: %v", tc.Tool, err)
		}
	}
	time.Sleep(15 * time.Millisecond)
	reclaimed, ambiguous, err := store.ReclaimExpiredLeases(ctx, "lease-reclaimer", time.Minute)
	if err != nil || len(reclaimed) != 1 || len(ambiguous) != 1 {
		t.Fatalf("reclaim = %+v ambiguous = %+v err = %v", reclaimed, ambiguous, err)
	}
	if ambiguous[0].Tool != "code" || ambiguous[0].Status != brain.ToolCallStatusAmbiguous {
		t.Fatalf("unexpected ambiguous call: %+v", ambiguous[0])
	}
	calls, err := store.ListToolCalls(ctx, ag.ID)
	if err != nil || len(calls) != 3 {
		t.Fatalf("ListToolCalls = %+v, %v", calls, err)
	}
	byTool := make(map[string]brain.ToolCall, len(calls))
	for _, tc := range calls {
		byTool[tc.Tool] = tc
	}
	if byTool["read_file"].Status != brain.ToolCallStatusIntent || byTool["edit_file"].Status != brain.ToolCallStatusIntent {
		t.Fatalf("read and workspace calls should stay rerunnable: %+v", calls)
	}
	notice := buildResumptionNotice("refs/pantheon/agents/"+ag.ID, ambiguous, calls)
	for _, want := range []string{"Verify its effect first", "Never replay it blindly", "code may have occurred", "Summary of prior steps", "read_file (read)"} {
		if !strings.Contains(notice, want) {
			t.Fatalf("resumption notice omitted %q:\n%s", want, notice)
		}
	}
	epoch := reclaimed[0].LeaseEpoch
	for _, tool := range []string{"read_file", "edit_file"} {
		effect := agentToolEffect(tool)
		rerun := &brain.ToolCall{AgentID: ag.ID, LeaseEpoch: epoch, Tool: tool, Effect: effect, ArgsJSON: []byte(`{"path":"main.go"}`)}
		if err := store.RecordToolCallIntent(ctx, rerun); err != nil {
			t.Fatalf("rerun %s intent: %v", tool, err)
		}
		if err := store.CompleteToolCall(ctx, ag.ID, rerun.Seq, epoch, brain.ToolCallStatusDone, []byte(`{"ok":true}`)); err != nil {
			t.Fatalf("rerun %s complete: %v", tool, err)
		}
	}
}

// Scenario 3: an opaque CLI session interrupted by lease expiry resumes from the last
// checkpoint with a summary of prior steps and completes cleanly with a fresh session.
func TestCrashRecoveryOpaqueCLISessionResumesFromCheckpoint(t *testing.T) {
	api := httptest.NewServer(http.NotFoundHandler())
	defer api.Close()
	m := buildTestManager(t, api)
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	mcpSrv := httptest.NewServer(m.RunMCPHandler())
	defer mcpSrv.Close()
	m.AgentMCPURL = mcpSrv.URL + "/mcp"
	ctx := context.Background()
	in := testBuildInput(t, m, "Create main.go")
	in.JournalVersion, in.Mode, in.Model = agentRecoveryJournalVersion, serverconfig.WorkerModeAgent, "sub/pi-rpc/test-model"
	store := m.Brain.Store
	ag := &brain.Agent{ID: in.RunID, SpaceID: in.ProjectID, Name: "fix-ci", Purpose: "build", Intent: in.Brief, Status: "running", Model: in.Model}
	if err := store.CreateAgent(ctx, ag); err != nil {
		t.Fatal(err)
	}
	oldLease, err := store.AcquireAgentLease(ctx, in.RunID, "old-cli-worker", 2*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	prior := &brain.ToolCall{AgentID: in.RunID, LeaseEpoch: oldLease.LeaseEpoch, Tool: "write_file", Effect: brain.ToolEffectWorkspace, ArgsJSON: []byte(`{"path":"main.go"}`)}
	if err := store.RecordToolCallIntent(ctx, prior); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteToolCall(ctx, in.RunID, prior.Seq, oldLease.LeaseEpoch, brain.ToolCallStatusDone, []byte(`{"output":"Wrote main.go"}`)); err != nil {
		t.Fatal(err)
	}
	checkpoint := "refs/pantheon/agents/" + in.RunID
	if err := store.UpdateAgentCheckpoint(ctx, in.RunID, oldLease.LeaseEpoch, checkpoint); err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Millisecond)
	if reclaimed, _, err := store.ReclaimExpiredLeases(ctx, "lease-reclaimer", time.Minute); err != nil || len(reclaimed) != 1 {
		t.Fatalf("reclaim = %+v, %v", reclaimed, err)
	}

	var gotPrompt, endpoint, cred string
	m.Engines = engine.NewRegistry(agentSessionAdapter(func(callCtx context.Context, req engine.TurnRequest) (*engine.TurnResult, error) {
		gotPrompt, endpoint, cred = req.UserPrompt, req.MCPServerURL, req.MCPToken
		if !strings.HasPrefix(req.UserPrompt, subscriptionAgentToolNote) {
			return nil, errors.New("subscription prompt missing tool note")
		}
		for _, want := range []string{"You are resuming this Agent", "Last checkpoint: " + checkpoint, "Summary of prior steps", "write_file (workspace): done"} {
			if !strings.Contains(req.UserPrompt, want) {
				return nil, errors.New("resumption prompt missing " + want)
			}
		}
		toolCall := func(body string) error {
			httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, strings.NewReader(body))
			if err != nil {
				return err
			}
			httpReq.Header.Set("Authorization", "Bearer "+cred)
			httpReq.Header.Set("Accept", "application/json, text/event-stream")
			httpReq.Header.Set("Content-Type", "application/json")
			resp, err := mcpSrv.Client().Do(httpReq)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			data, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				return errors.New("MCP call failed: " + resp.Status)
			}
			if strings.Contains(body, "finish") && !strings.Contains(string(data), "Created the package") {
				return errors.New("finish response missing summary")
			}
			return nil
		}
		if err := toolCall(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_file","arguments":{"path":"main.go","content":"package main\n"}}}`); err != nil {
			return nil, err
		}
		if err := toolCall(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"finish","arguments":{"summary":"Created the package"}}}`); err != nil {
			return nil, err
		}
		return &engine.TurnResult{InputTokens: 100, CachedTokens: 90, OutputTokens: 10, FinishReason: "stop"}, nil
	}))
	verdict, err := m.executeRunSteps(ctx, in, nil)
	if err != nil || verdict == nil || !verdict.Success {
		t.Fatalf("resumed opaque session did not finish cleanly: %+v %v", verdict, err)
	}
	if endpoint != mcpSrv.URL+"/mcp/run/"+in.RunID || cred == "" || gotPrompt == "" {
		t.Fatalf("fresh session did not use the epoch-bound MCP endpoint")
	}
	agent, err := store.GetAgent(ctx, in.RunID)
	if err != nil || agent.Status != "succeeded" || agent.Checkpoint != checkpoint {
		t.Fatalf("resumed agent state = %+v, %v", agent, err)
	}
	events, err := store.ListEventsAfterSeq(ctx, 0, in.ProjectID, in.RunID, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for _, ev := range events {
		seen[ev.Kind] = true
	}
	for _, kind := range []string{brain.EventAgentStarted, brain.EventAgentStep, brain.EventAgentFinished} {
		if !seen[kind] {
			t.Fatalf("missing ordered event %s in %+v", kind, events)
		}
	}
}

type crashCleanupRuntime struct {
	fakeRuntime
	mu       sync.Mutex
	attempts int
}

func (r *crashCleanupRuntime) DestroyRun(_ context.Context, _, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts++
	if r.attempts == 1 {
		return errors.New("sandbox cleanup unavailable")
	}
	return nil
}

// Scenario 4: cancellation cleanup queue retries until the sandbox cleanup completes.
func TestCrashRecoveryCancellationCleanupRetries(t *testing.T) {
	base := newCrashTestManager(t)
	ctx := context.Background()
	rt := &crashCleanupRuntime{}
	m := NewManager(Manager{Brain: base.Brain, Router: base.Router, Runtime: rt})
	in := RunInput{RunID: brain.NewID(), ProjectID: "test-space", Title: "Build a package", Brief: "Build a package"}
	if err := base.Brain.Store.UpsertRun(ctx, &brain.Run{ID: in.RunID, ProjectID: in.ProjectID, Brief: in.Brief, Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CancelRun(ctx, in.RunID, "Cancelled by you."); err == nil {
		t.Fatal("expected first cleanup attempt to fail")
	}
	if pending, err := base.Brain.Store.PendingRunCancellations(ctx); err != nil || len(pending) == 0 {
		t.Fatalf("cancellation cleanup queue lost the run: %v, %v", pending, err)
	}
	if err := m.ReconcileRunCancellations(ctx); err != nil {
		t.Fatalf("retry cleanup: %v", err)
	}
	if pending, err := base.Brain.Store.PendingRunCancellations(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("cleanup queue still pending after retry: %v, %v", pending, err)
	}
	run, err := base.Brain.Store.GetRun(ctx, in.RunID)
	if err != nil || run.Status != "cancelled" {
		t.Fatalf("run = %+v, %v", run, err)
	}
	rt.mu.Lock()
	attempts := rt.attempts
	rt.mu.Unlock()
	if attempts != 2 {
		t.Fatalf("sandbox cleanup attempts = %d, want 2", attempts)
	}
}

// Scenario 5: watcher incident fingerprint dedupe prevents duplicate concurrent agents.
func TestCrashRecoveryWatcherIncidentDedupePreventsDuplicateAgents(t *testing.T) {
	m := newCrashTestManager(t)
	ctx := context.Background()
	store := m.Brain.Store
	const fingerprint = "ci:test-space:main:red"
	var wg sync.WaitGroup
	results := make(chan string, 2)
	errs := make(chan error, 2)
	for _, agentID := range []string{"agent-one", "agent-two"} {
		wg.Add(1)
		go func(agentID string) {
			defer wg.Done()
			claimed, err := store.ClaimIncidentAgent(ctx, fingerprint, "test-space", "watcher-ci", agentID)
			if err != nil {
				errs <- err
				return
			}
			if !claimed {
				return
			}
			if err := store.CreateAgent(ctx, &brain.Agent{ID: agentID, SpaceID: "test-space", Name: agentID, Purpose: "tend", Intent: "Repair failed CI", Status: "running"}); err != nil {
				errs <- err
				return
			}
			results <- agentID
		}(agentID)
	}
	wg.Wait()
	close(errs)
	close(results)
	for err := range errs {
		t.Fatalf("claim incident: %v", err)
	}
	var winners []string
	for id := range results {
		winners = append(winners, id)
	}
	if len(winners) != 1 {
		t.Fatalf("duplicate concurrent agents for one fingerprint: winners=%v", winners)
	}
	agents, err := store.ListAgents(ctx, "test-space")
	if err != nil || len(agents) != 1 {
		t.Fatalf("agents for duplicate fingerprint = %+v, %v", agents, err)
	}
	if err := store.ReleaseIncidentAgent(ctx, fingerprint, winners[0], "resolved"); err != nil {
		t.Fatalf("release incident: %v", err)
	}
	claimed, err := store.ClaimIncidentAgent(ctx, "ci:test-space:main:other", "test-space", "watcher-ci", "agent-three")
	if err != nil || !claimed {
		t.Fatalf("different fingerprint claim = %v, %v", claimed, err)
	}
}

func TestLeaseLossCancelsRunAndSkipsFinishedEvent(t *testing.T) {
	m := newCrashTestManager(t)
	oldInterval := agentLeaseRenewInterval
	agentLeaseRenewInterval = 5 * time.Millisecond
	defer func() { agentLeaseRenewInterval = oldInterval }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in := RunInput{RunID: brain.NewID(), ProjectID: "test-space", Brief: "Watch lease", Purpose: "build"}
	spine, err := m.beginRunAgent(ctx, cancel, in)
	if err != nil {
		t.Fatalf("beginRunAgent: %v", err)
	}
	if _, err := m.Brain.Store.AcquireAgentLease(ctx, in.RunID, "other-worker", time.Minute); err != nil {
		t.Fatalf("steal lease: %v", err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("lease loss did not cancel the active worker context")
	}
	spine.finish(context.Background(), "succeeded", "")
	events, err := m.Brain.Store.ListEventsAfterSeq(context.Background(), 0, in.ProjectID, in.RunID, 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	for _, ev := range events {
		if ev.Kind == brain.EventAgentFinished {
			t.Fatalf("fenced stale worker emitted agent.finished: %+v", ev)
		}
	}
}

// Scenario 6 (P1-1): ClaimAgentLease rejects a second executor while the active lease is unexpired.
func TestCrashRecoveryClaimAgentLeaseRejectsSecondActiveExecutor(t *testing.T) {
	m := newCrashTestManager(t)
	ctx := context.Background()
	store := m.Brain.Store
	ag := &brain.Agent{ID: brain.NewID(), SpaceID: "test-space", Name: "single-exec", Purpose: "build", Intent: "x", Status: "running"}
	if err := store.CreateAgent(ctx, ag); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimAgentLease(ctx, ag.ID, "worker-1", time.Minute); err != nil {
		t.Fatalf("first claim failed: %v", err)
	}
	if _, err := store.ClaimAgentLease(ctx, ag.ID, "worker-2", time.Minute); !errors.Is(err, brain.ErrLeaseLost) {
		t.Fatalf("second active executor must be rejected with ErrLeaseLost, got %v", err)
	}
}

// Scenario 7 (P0-2): Crash between an external tool call taking effect and the batch journal
// commit must reuse completed results and return a verification notice for unresolved external
// intents rather than dispatching either external tool a second time.
func TestCrashRecoveryExternalToolBatchDoesNotReplayOnResume(t *testing.T) {
	m := newCrashTestManager(t)
	ctx := context.Background()
	store := m.Brain.Store
	in := testBuildInput(t, m, "Run external tools safely")
	ag := &brain.Agent{ID: in.RunID, SpaceID: in.ProjectID, Name: "ext-batch", Purpose: "build", Intent: in.Brief, Status: "running"}
	if err := store.CreateAgent(ctx, ag); err != nil {
		t.Fatal(err)
	}
	oldLease, err := store.ClaimAgentLease(ctx, in.RunID, "worker-crashed", 2*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate call 1 finished and call 2 crashed mid-flight before the batch step was journaled.
	c1 := &brain.ToolCall{AgentID: in.RunID, LeaseEpoch: oldLease.LeaseEpoch, CallKey: "agent_tools_1_1_1:code", Tool: "code", Effect: brain.ToolEffectExternal, ArgsJSON: []byte(`{"script":"first"}`)}
	if err := store.RecordToolCallIntent(ctx, c1); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteToolCall(ctx, in.RunID, c1.Seq, oldLease.LeaseEpoch, brain.ToolCallStatusDone, []byte(`{"output":"cached-first-result","is_error":false}`)); err != nil {
		t.Fatal(err)
	}
	c2 := &brain.ToolCall{AgentID: in.RunID, LeaseEpoch: oldLease.LeaseEpoch, CallKey: "agent_tools_1_1_2:code", Tool: "code", Effect: brain.ToolEffectExternal, ArgsJSON: []byte(`{"script":"second"}`)}
	if err := store.RecordToolCallIntent(ctx, c2); err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Millisecond)
	spine, err := m.beginRunAgent(ctx, func() {}, in)
	if err != nil {
		t.Fatalf("resume beginRunAgent: %v", err)
	}
	defer spine.stopRenew()

	dispatched := 0
	opts := agenttools.Options{
		ExecCode: func(_ context.Context, _ string, _ map[string]func(context.Context, json.RawMessage) (string, error)) (string, error) {
			dispatched++
			return "should-never-run", nil
		},
	}
	tools, err := agenttools.NewToolset(m.Runtime, runtime.SandboxHandle{ID: "sb-ext", WorkDir: t.TempDir()}, opts)
	if err != nil {
		t.Fatal(err)
	}
	calls := []engine.ToolCall{
		{ID: "tc1", Function: engine.ToolFunction{Name: "code", Arguments: `{"script":"first"}`}},
		{ID: "tc2", Function: engine.ToolFunction{Name: "code", Arguments: `{"script":"second"}`}},
	}
	results, err := m.runAgentToolBatch(ctx, in, tools, calls, 1, 1, "agent_tools_1_1", &agentConversation{spine: spine})
	if err != nil {
		t.Fatalf("runAgentToolBatch: %v", err)
	}
	if dispatched != 0 {
		t.Fatalf("external tools were replayed %d times on resume, want 0", dispatched)
	}
	if len(results) != 2 || results[0].Message.Content != "cached-first-result" || !strings.Contains(results[1].Message.Content, "Verify its effect") {
		t.Fatalf("unexpected resumed batch results: %+v", results)
	}
}
