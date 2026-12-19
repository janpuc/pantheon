package workflow

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/sandboxsec"
	"github.com/janpuc/pantheon/internal/telemetry"
)

func buildTestManager(t *testing.T, srv *httptest.Server) *Manager {
	t.Helper()
	return buildTestManagerAt(t, srv, t.TempDir())
}

func buildTestManagerAt(t *testing.T, srv *httptest.Server, dir string) *Manager {
	t.Helper()
	store, err := brain.OpenStore(t.Context(), brain.DriverSQLite, filepath.Join(dir, "store.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.UpsertProject(t.Context(), &brain.Project{ID: "test-space", Delivery: brain.DeliveryReview}); err != nil {
		t.Fatal(err)
	}
	r := router.New(store, "openai/primary-test")
	r.SetRolesConfig(router.RolesConfig{
		Code:               router.RoleConfig{Primary: "openai/primary-test", Fallbacks: []string{"openai/fallback-test"}},
		Fast:               router.RoleConfig{Primary: "opencode-go/title-test"},
		Deep:               router.RoleConfig{Primary: "openai/frontier-test"},
		EscalateToFrontier: "never",
	})
	if err := r.SeedConfiguredModels(t.Context(), srv.URL, "", []router.ModelConfig{
		{ID: "openai/primary-test", Tier: router.TierWorkhorse},
		{ID: "openai/fallback-test", Tier: router.TierWorkhorse},
		{ID: "opencode-go/title-test", Tier: router.TierFast},
		{ID: "openai/frontier-test", Tier: router.TierFrontier},
	}); err != nil {
		t.Fatal(err)
	}
	llm := engine.NewAPIAdapter(srv.URL, "", nil)
	llm.RetryBackoffs = []time.Duration{time.Millisecond}
	return NewManager(Manager{Brain: brain.NewEngine(store, "", ""), Router: r, LLM: llm, Runtime: &fakeRuntime{}, Forge: forge.NewManager(store, filepath.Join(dir, "repos"), "", nil), XRay: sandboxsec.NewXRayRecorder(store)})
}

func testBuildInput(t *testing.T, m *Manager, brief string) RunInput {
	t.Helper()
	in := RunInput{
		JournalVersion: 1,
		RunID:          brain.NewID(), ProjectID: "test-space", Brief: brief, Model: "openai/primary-test", Role: string(router.RoleCode), TraceID: telemetry.NewTraceID(),
		Sensors: []brain.SensorSpec{{Name: "main exists", Command: []string{"test", "-f", "main.go"}}},
		Budget:  brain.RunBudget{MaxSteps: 2, MaxStrikes: 2, MaxWallSec: 60},
	}
	if err := m.Brain.Store.UpsertRun(t.Context(), &brain.Run{ID: in.RunID, ProjectID: in.ProjectID, Brief: brief, Status: "running", TraceID: in.TraceID}); err != nil {
		t.Fatal(err)
	}
	return in
}

func respondBundle(w http.ResponseWriter, summary string, files map[string]string) {
	data, _ := json.Marshal(generatedBundle{Summary: summary, Files: files})
	_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{"content": string(data), "reasoning_content": "Checking existing code"}}}})
}

type freshLocalRuntime struct {
	runtime.LocalRuntime
	root         string
	sensorStarts map[string]time.Time
}

func (r freshLocalRuntime) Exec(ctx context.Context, h runtime.SandboxHandle, cmd []string, opts runtime.ExecOpts) (runtime.ExecResult, error) {
	if slices.Equal(cmd, []string{"code-intel", "outline"}) {
		if data, err := os.ReadFile(filepath.Join(opts.WorkDir, "main.go")); err == nil && len(data) > 0 {
			return runtime.ExecResult{Stdout: "symbol Label in main.go"}, nil
		}
	}
	if slices.Equal(cmd, []string{"test", "-f", "main.go"}) && r.sensorStarts != nil {
		r.sensorStarts[h.ID] = time.Now().UTC()
	}
	return r.LocalRuntime.Exec(ctx, h, cmd, opts)
}

func (r freshLocalRuntime) Create(_ context.Context, spec runtime.SandboxSpec) (runtime.SandboxHandle, error) {
	dir := filepath.Join(r.root, spec.RunID)
	return runtime.SandboxHandle{ID: spec.RunID, WorkDir: dir, Driver: "local", LandlockActive: true}, os.MkdirAll(dir, 0o750)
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

func setDeliveryTestProject(t *testing.T, m *Manager, mode brain.DeliveryMode, excludes []string, live *brain.LiveCheck) *brain.Project {
	t.Helper()
	ctx := t.Context()
	proj, err := m.Brain.Store.GetProject(ctx, "test-space")
	if err != nil {
		t.Fatal(err)
	}
	proj.Delivery = mode
	proj.DeliveryExcludePaths = excludes
	proj.LiveCheck = live
	if err := m.Brain.Store.UpsertProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	updated, err := m.Brain.Store.GetProject(ctx, "test-space")
	if err != nil {
		t.Fatal(err)
	}
	return updated
}

func deliveryTestChange(t *testing.T, m *Manager, files map[string]string) *brain.ForgeChange {
	t.Helper()
	ch, err := m.Forge.SyncChange(t.Context(), &brain.ForgeChange{
		SpaceID: "test-space", Title: "Delivery test change", Summary: "Test change",
		Status: brain.ForgeStatusReady, Files: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ch
}
