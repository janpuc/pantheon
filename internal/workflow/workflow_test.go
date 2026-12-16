package workflow

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
)

func TestMapKeysDeterministicOrder(t *testing.T) {
	in := map[string]string{
		"z.go":      "",
		"main.go":   "",
		"go.mod":    "",
		"a_test.go": "",
	}
	want := []string{"a_test.go", "go.mod", "main.go", "z.go"}
	for i := 0; i < 20; i++ {
		got := mapKeys(in)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("iteration %d: got %v, want %v", i, got, want)
		}
	}
}

type fakeRuntime struct {
	failSensors bool
}

func (f *fakeRuntime) Driver() string { return "fake" }
func (f *fakeRuntime) Create(_ context.Context, spec runtime.SandboxSpec) (runtime.SandboxHandle, error) {
	return runtime.SandboxHandle{ID: "sb-" + spec.RunID, Driver: "fake", WorkDir: "/workspace", ClaimMs: 12}, nil
}
func (f *fakeRuntime) Exec(_ context.Context, _ runtime.SandboxHandle, cmd []string, opts runtime.ExecOpts) (runtime.ExecResult, error) {
	if opts.Stdin != nil {
		_, _ = io.Copy(io.Discard, opts.Stdin)
	}
	if f.failSensors && len(cmd) > 0 && (cmd[0] == "go" || (len(cmd) > 2 && strings.Contains(cmd[2], "go test"))) {
		return runtime.ExecResult{ExitCode: 1, Stderr: "compile error"}, nil
	}
	return runtime.ExecResult{ExitCode: 0, Stdout: "ok"}, nil
}
func (f *fakeRuntime) StreamExec(_ context.Context, _ runtime.SandboxHandle, _ []string, out io.Writer) error {
	_, _ = io.WriteString(out, "go mod tidy ok\n")
	return nil
}
func (f *fakeRuntime) Destroy(_ context.Context, _ runtime.SandboxHandle) error { return nil }

func TestSequentialStepNumberingAndNoSilentFrontierEscalation(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "pantheon.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	var mu sync.Mutex
	var calledModels []string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		calledModels = append(calledModels, req.Model)
		mu.Unlock()
		resp := map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": `{"summary":"built demo","files":{"main.go":"package main\nfunc main() {}\n"}}`,
				},
			}},
			"usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 40},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer llmSrv.Close()

	rt := router.New(store, "openai/custom-worker-y")
	_ = rt.SeedConfiguredModels(ctx, llmSrv.URL, "", []router.ModelConfig{
		{ID: "openai/custom-worker-y", Tier: router.TierWorkhorse},
		{ID: "anthropic/custom-worker-z", Tier: router.TierWorkhorse},
		{ID: "anthropic/custom-frontier-x", Tier: router.TierFrontier},
	})
	rt.SetRolesConfig(router.RolesConfig{
		Code: router.RoleConfig{
			Primary:   "openai/custom-worker-y",
			Fallbacks: []string{"anthropic/custom-worker-z"},
		},
		Deep: router.RoleConfig{
			Primary: "anthropic/custom-frontier-x",
		},
		EscalateToFrontier: "gate",
	})

	br := brain.NewEngine(store, "", "")
	mgr := NewManager(Manager{
		Brain:   br,
		Router:  rt,
		LLM:     engine.NewAPIAdapter(llmSrv.URL, "", nil),
		Runtime: &fakeRuntime{failSensors: true},
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	runID := brain.NewID()
	_ = store.UpsertProject(ctx, &brain.Project{ID: "demo-space", Name: "demo-space"})
	_ = store.UpsertRun(ctx, &brain.Run{
		ID: runID, ProjectID: "demo-space", Role: "code", Model: "openai/custom-worker-y", Status: "running",
		Budget: brain.RunBudget{MaxSteps: 2, MaxStrikes: 3, MaxWallSec: 60}, StartedAt: time.Now().UTC(),
	})

	verdict, err := mgr.executeRunSteps(ctx, RunInput{
		RunID:     runID,
		ProjectID: "demo-space",
		Title:     "## `demo-space` Build CLI\nSecond line ignored",
		Brief:     "Build a demo CLI",
		Role:      string(router.RoleCode),
		Model:     "openai/custom-worker-y",
		Sensors:   []brain.SensorSpec{{Name: "go test", Command: []string{"go", "test", "./..."}}},
		Budget:    brain.RunBudget{MaxSteps: 2, MaxStrikes: 3, MaxWallSec: 60},
	}, nil)
	if err != nil {
		t.Fatalf("executeRunSteps: %v", err)
	}
	if verdict.Success {
		t.Fatalf("expected failure when sensors fail")
	}

	// 1. Verify strictly sequential step numbering (1, 2, 3, 4, 5, 6 — zero skipped numbers!).
	steps, err := store.ListRunSteps(ctx, runID)
	if err != nil {
		t.Fatalf("ListRunSteps: %v", err)
	}
	if len(steps) < 4 {
		t.Fatalf("expected >=4 steps, got %d", len(steps))
	}
	for i, st := range steps {
		if st.Seq != i+1 {
			t.Fatalf("expected sequential seq %d at index %d, got seq=%d (%s)", i+1, i, st.Seq, st.StepName)
		}
	}

	// 2. Verify cross-family workhorse rotation and ZERO automatic config tier:frontier calls!
	mu.Lock()
	models := append([]string(nil), calledModels...)
	mu.Unlock()
	if len(models) < 2 {
		t.Fatalf("expected 2 model attempts, got %v", models)
	}
	if models[0] != "openai/custom-worker-y" || models[1] != "anthropic/custom-worker-z" {
		t.Fatalf("expected cross-family workhorse rotation [custom-worker-y -> custom-worker-z], got %v", models)
	}
	for _, m := range models {
		if rt.IsFrontier(m) {
			t.Fatalf("silent auto-escalation to configured frontier model %q is forbidden", m)
		}
	}

	// 3. Verify Forge change paused at gate asking for explicit Frontier escalation.
	ch, err := store.GetForgeChangeByRun(ctx, runID)
	if err != nil || ch == nil {
		t.Fatalf("expected forge change for run, err=%v", err)
	}
	if ch.Status != brain.ForgeStatusGate {
		t.Fatalf("expected ForgeStatusGate, got %q", ch.Status)
	}
	if !strings.Contains(ch.Summary, "Frontier tier") || !strings.Contains(ch.Summary, "anthropic/custom-frontier-x") {
		t.Fatalf("expected gate summary referencing configured frontier model, got %q", ch.Summary)
	}
}

func TestLiveGenTrackerAndImmediateSteerCancel(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "pantheon.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	mgr := NewManager(Manager{
		Brain:  brain.NewEngine(store, "", ""),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	runID := brain.NewID()
	_ = store.UpsertRun(ctx, &brain.Run{ID: runID, ProjectID: "todo-go", Status: "running", StartedAt: time.Now().UTC()})

	st := &brain.RunStep{
		ID: brain.NewID(), RunID: runID, ProjectID: "todo-go", Seq: 1,
		StepName: "generate_code_1", Phase: "code", Status: "running", StartedAt: time.Now().UTC(),
	}
	tracker := newLiveGenTracker(mgr, st)
	tracker.onEvent(ctx, engine.StreamEvent{Type: "thought_delta", Text: "Designing SQLite schema for todo-go."})
	// Force next flush window so file progress persists immediately in test.
	tracker.lastFlush = time.Now().Add(-time.Second)
	tracker.onEvent(ctx, engine.StreamEvent{Type: "text_delta", Text: `{"summary":"todo","files":{"internal/store/store.go":"package store`})

	steps, err := store.ListRunSteps(ctx, runID)
	if err != nil || len(steps) != 1 {
		t.Fatalf("expected 1 persisted live step, got %d (err=%v)", len(steps), err)
	}
	if !strings.Contains(steps[0].Thinking, "SQLite schema") {
		t.Fatalf("expected live thinking persisted, got %q", steps[0].Thinking)
	}
	if len(steps[0].FilesTouched) != 1 || steps[0].FilesTouched[0] != "internal/store/store.go" {
		t.Fatalf("expected live parsed file internal/store/store.go, got %v", steps[0].FilesTouched)
	}

	// Verify immediate steer cancels active inflight context immediately.
	genCtx, cancel := context.WithCancel(ctx)
	mgr.registerInflightRun(runID, cancel)
	defer mgr.clearInflightRun(runID)

	if _, err := mgr.SteerRunImmediate(ctx, runID, "Use bubbletea table instead", true); err != nil {
		t.Fatalf("SteerRunImmediate: %v", err)
	}
	select {
	case <-genCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("expected immediate steer to cancel inflight generation context")
	}
	if !mgr.consumeSteerInterrupt(runID) {
		t.Fatal("expected steer interrupt flag to be set")
	}
}
