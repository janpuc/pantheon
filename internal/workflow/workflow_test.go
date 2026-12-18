package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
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

type failingSensorRuntime struct {
	fakeRuntime
	failures []string
	calls    int
}

func (rt *failingSensorRuntime) Exec(ctx context.Context, h runtime.SandboxHandle, cmd []string, opts runtime.ExecOpts) (runtime.ExecResult, error) {
	if reflect.DeepEqual(cmd, []string{"test", "-f", "main.go"}) {
		i := rt.calls
		rt.calls++
		if i < len(rt.failures) {
			return runtime.ExecResult{ExitCode: 1, Stderr: sensorFailureOutput(rt.failures[i], i+1)}, nil
		}
	}
	return rt.fakeRuntime.Exec(ctx, h, cmd, opts)
}

func sensorFailureOutput(failure string, attempt int) string {
	if strings.Contains(failure, "\n") {
		return failure
	}
	return fmt.Sprintf("--- FAIL: %s (0.%02ds)", failure, attempt)
}

func TestSequentialStepsAndFrontierEscalation(t *testing.T) {
	const code, deep = "openai/primary-test", "openai/frontier-test"
	const pkgA = "1 of 1 tests failed.\nFailed: TestConfig\nFAIL pkg/a TestConfig\n  config_test.go:42: missing config"
	const pkgB = "1 of 1 tests failed.\nFailed: TestConfig\nFAIL pkg/b TestConfig\n  config_test.go:42: missing config"
	for _, tc := range []struct {
		name, mode                         string
		productFiles, attempts, maxStrikes int
		failures, wantModels               []string
		wantSuccess, wantBroken            bool
	}{
		{"small gate", "gate", 0, 2, 2, []string{"TestTodo/add", "TestTodo/add"}, []string{code, code}, false, true},
		{"small auto", "auto", 39, 3, 2, []string{"TestTodo/add", "TestTodo/add"}, []string{code, code}, false, true},
		{"large gate", "gate", 40, 3, 2, []string{"TestTodo/add", "TestTodo/add"}, []string{code, code}, false, true},
		{"large auto repeated", "auto", 40, 3, 3, []string{"TestTodo/add", "TestTodo/add"}, []string{code, code, deep}, true, false},
		{"large auto different", "auto", 40, 4, 3, []string{"TestTodo/add", "TestTodo/delete", "TestTodo/add"}, []string{code, code, code, code}, true, false},
		{"large auto same test different packages", "auto", 40, 3, 3, []string{pkgA, pkgB}, []string{code, code, code}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			models := make(chan string, 5)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Model    string
					Messages []engine.Message
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				if i := len(models); i > 0 && i <= len(tc.failures) {
					want := sensorFailureOutput(tc.failures[i-1], i)
					if !strings.Contains(req.Messages[len(req.Messages)-1].Content, want) {
						t.Errorf("repair feedback lost full diagnostic %q", want)
					}
				}
				models <- req.Model
				respondBundle(w, "Built demo.", map[string]string{"main.go": "package main\n"})
			}))
			defer srv.Close()
			m := buildTestManager(t, srv)
			rt := &failingSensorRuntime{failures: tc.failures}
			m.Runtime = rt
			roles := m.Router.RolesConfig()
			roles.EscalateToFrontier = tc.mode
			m.Router.SetRolesConfig(roles)
			in := testBuildInput(t, m, "Build a demo CLI")
			in.JournalVersion, in.Mode = deliveryJournalVersion, "bundle"
			in.Budget.MaxSteps, in.Budget.MaxStrikes = tc.attempts, tc.maxStrikes
			if tc.productFiles > 0 {
				base := &brain.ForgeChange{ID: "test-base", SpaceID: in.ProjectID, Status: brain.ForgeStatusReady, Files: make(map[string]string)}
				for i := range tc.productFiles {
					base.Files[fmt.Sprintf("src/file%02d.txt", i)] = "content\n"
				}
				if err := m.Brain.Store.UpsertForgeChange(t.Context(), base); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Forge.LandChange(t.Context(), base.ID); err != nil {
					t.Fatal(err)
				}
			}
			v, err := m.executeRunSteps(t.Context(), in, nil)
			if err != nil || v.Success != tc.wantSuccess || v.LoopBroken != tc.wantBroken {
				t.Fatalf("unexpected verdict: %+v %v", v, err)
			}
			var called []string
			for len(models) > 0 {
				called = append(called, <-models)
			}
			if !reflect.DeepEqual(called, tc.wantModels) {
				t.Fatalf("models = %v, want %v", called, tc.wantModels)
			}
			steps, err := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
			if err != nil {
				t.Fatal(err)
			}
			var generated []string
			for i, st := range steps {
				if st.Seq != i+1 {
					t.Fatalf("step %s at index %d has seq %d", st.StepName, i, st.Seq)
				}
				if st.Phase == "generate" {
					generated = append(generated, st.Model)
				}
			}
			if !reflect.DeepEqual(generated, tc.wantModels) {
				t.Fatalf("generate steps = %v, want %v", generated, tc.wantModels)
			}
			if !tc.wantSuccess {
				ch, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
				want := "The build is stuck on " + tc.failures[len(tc.failures)-1] + "."
				if err != nil || ch.Status != brain.ForgeStatusFailed || ch.Gate != nil || ch.Summary != want || v.Summary != want {
					t.Fatalf("expected a failed draft with %q and no gate: %+v %v", want, ch, err)
				}
			}
		})
	}
}

func TestSensorFailureSignatureNormalizesRejection(t *testing.T) {
	first := brain.SensorVerdict{Name: "sensor", ExitCode: 1, Output: "2026-01-02T03:04:05Z failed to read /tmp/test123/out after 200ms at 0x1234"}
	second := brain.SensorVerdict{Name: "sensor", ExitCode: 1, Output: "2026-01-02T03:04:06Z failed to read /tmp/test456/out after 3000 ms at 0xabcd"}
	want := sensorFailureSignature(first)
	if got := sensorFailureSignature(second); got != want {
		t.Fatalf("same rejection produced signatures %q and %q", want, got)
	}
	for _, different := range []brain.SensorVerdict{
		{Name: "another sensor", ExitCode: 1, Output: first.Output},
		{Name: first.Name, ExitCode: 2, Output: first.Output},
		{Name: first.Name, ExitCode: 1, Output: "failed to write /tmp/test123/out"},
	} {
		if got := sensorFailureSignature(different); got == want {
			t.Fatalf("different failure shared signature %q", got)
		}
	}
}

func TestSensorFailureSignatureKeepsPackageAndAssertionIdentity(t *testing.T) {
	const digest = "1 of 1 tests failed.\nFailed: TestConfig, pkg/b (package)\nFAIL pkg/b\n  compile error\nFAIL pkg/a TestConfig\n  /tmp/build123/config_test.go:42: timed out after 1s\n  --- FAIL: TestConfig (1.01s)"
	signature := func(out string) string {
		return sensorFailureSignature(brain.SensorVerdict{Name: "go test", ExitCode: 1, Output: out})
	}
	baseline := signature(digest)
	same := strings.NewReplacer("build123", "build456", "1s", "2s", "1.01s", "2.03s").Replace(digest)
	if got := signature(same); got != baseline {
		t.Fatalf("timings or sandbox path changed failure identity: %q != %q", got, baseline)
	}
	for _, tc := range [][2]string{{"pkg/a", "pkg/c"}, {"pkg/b", "pkg/d"}, {"config_test.go", "env_test.go"}, {":42:", ":86:"}} {
		if signature(strings.ReplaceAll(digest, tc[0], tc[1])) == baseline {
			t.Errorf("different failure shared a signature when replacing %q with %q", tc[0], tc[1])
		}
	}
}

func TestLegacyBundleSteerPreservesCumulativeUsage(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"reasoning":"Planning"}}],"usage":{"prompt_tokens":80,"prompt_tokens_details":{"cached_tokens":30},"completion_tokens":50}}`+"\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"files\":{\"main.go\":\"package main\\n\"}}"}}],"usage":{"prompt_tokens":20,"prompt_tokens_details":{"cached_tokens":5},"completion_tokens":10}}`)
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	in := testBuildInput(t, m, "Create main.go")
	in.JournalVersion = 0
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var steerErr error
	m.Publish = func(event string, step map[string]any) {
		if event == "RUN_STEP_PROGRESS" && step["thinking"] == "Planning" {
			_, steerErr = m.SteerRunImmediate(ctx, in.RunID, "Use a minimal entry point", true)
		}
	}
	checkedNext := false
	verdict, err := m.executeRunSteps(ctx, in, func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		out, err := fn(ctx)
		if strings.HasPrefix(name, "generate_code_") {
			run, readErr := m.Brain.Store.GetRun(ctx, in.RunID)
			if readErr != nil {
				t.Fatal(readErr)
			}
			var bundle generatedBundle
			if err != nil || json.Unmarshal(out, &bundle) != nil {
				t.Fatalf("generation did not return a bundle: %s %v", out, err)
			}
			if bundle.Interrupted {
				if run.InputTokens != 80 || run.CachedTokens != 30 || run.OutputTokens != 50 {
					t.Fatalf("first attempt lost live usage: %+v", run)
				}
			} else {
				checkedNext = true
				if run.InputTokens != 100 || run.CachedTokens != 35 || run.OutputTokens != 60 {
					t.Fatalf("next attempt did not carry live usage: %+v", run)
				}
			}
		}
		return out, err
	})
	if err != nil || steerErr != nil || verdict == nil || !verdict.Success || !checkedNext {
		t.Fatalf("steered build did not complete: %+v %v %v", verdict, err, steerErr)
	}
	run, err := m.Brain.Store.GetRun(ctx, in.RunID)
	if err != nil || run.InputTokens != 100 || run.CachedTokens != 35 || run.OutputTokens != 60 {
		t.Fatalf("finalization lost usage: %+v %v", run, err)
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
