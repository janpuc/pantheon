package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/sandboxsec"
	"github.com/janpuc/pantheon/internal/telemetry"
	restate "github.com/restatedev/sdk-go"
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

func TestRepoBackedBuildUsesPinnedForgeBaseAndRejectsModuleChange(t *testing.T) {
	const module = "module example.org/space\n\ngo 1.24\n"
	const path = "src/feature.go"
	const brief = "Add a feature to `src/feature.go`."
	source := "package product\n// " + strings.Repeat("x", 17<<10) + "\n// end of named source\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string
			Messages []engine.Message
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Messages) < 2 {
			t.Error("missing system prompt or brief")
			return
		}
		system, prompt := req.Messages[0].Content, req.Messages[len(req.Messages)-1].Content
		if strings.Contains(system, "example.com/app") || !strings.Contains(system, "example.org/space") {
			t.Errorf("unexpected system prompt: %s", system)
		}
		for _, want := range []string{"Tracked files (paths only):\n", "\ngo.mod\n" + path + "\n", module, source} {
			if !strings.Contains(prompt, want) {
				t.Errorf("repository context omitted %q", want[:min(len(want), 80)])
			}
		}
		if req.Model != "openai/primary-test" {
			t.Errorf("the protected path rejection changed the model to %q", req.Model)
		}
		if !strings.Contains(prompt, "go.mod changes the existing module line") {
			respondBundle(w, "Replaced the module.", map[string]string{"go.mod": "module example.org/wrong\n"})
			return
		}
		respondBundle(w, "Added the feature.", map[string]string{path: source + "\nfunc Feature() {}\n"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	in := testBuildInput(t, m, brief)
	in.JournalVersion = reliabilityJournalVersion
	in.RepoURL = "file:///unused-external-checkout"
	seed := &brain.ForgeChange{ID: "seed-repo", SpaceID: in.ProjectID, Status: brain.ForgeStatusReady, Files: map[string]string{"go.mod": module, path: source}}
	if err := m.Brain.Store.UpsertForgeChange(t.Context(), seed); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Forge.LandChange(t.Context(), seed.ID); err != nil {
		t.Fatal(err)
	}
	base, err := m.Forge.HeadCommit(t.Context(), in.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	v, err := m.executeRunSteps(t.Context(), in, func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		if name == "clone_git_workspace" {
			t.Fatal("an existing Forge mirror should be used instead of cloning")
		}
		return fn(t.Context())
	})
	if err != nil || v == nil || !v.Success || !slices.Equal(v.FilesCreated, []string{path}) {
		t.Fatalf("protected bundle did not repair to a valid change: %+v %v", v, err)
	}
	ch, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
	if err != nil || !slices.Equal(ch.ParentIDs, []string{base}) {
		t.Fatalf("change is not pinned to Forge main: %+v %v", ch, err)
	}
}

func TestNativeForgeFollowupReadsLandedMainAndDiffsAgainstIt(t *testing.T) {
	root := t.TempDir()
	const before = "package main\nfunc Label() string { return \"before\" }\n"
	const after = "package main\nfunc Label() string { return \"after\" }\n"
	followupID := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "Update the label") {
			id := <-followupID
			b, err := os.ReadFile(filepath.Join(root, id, "main.go"))
			if err != nil || string(b) != before || !strings.Contains(string(body), "Forge main at") || !strings.Contains(string(body), "symbol Label in main.go") || !strings.Contains(string(body), "before") {
				t.Errorf("follow-up did not receive landed code: file=%q err=%v prompt=%s", b, err, body)
			}
			respondBundle(w, "The change remains unverified.", map[string]string{"./main.go": after, "FORGE_CHANGE.md": "draft", ".pantheon/private": "draft"})
			return
		}
		respondBundle(w, "Added the initial label.", map[string]string{"main.go": before})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	sensorStarts := make(map[string]time.Time)
	m.Runtime = &freshLocalRuntime{root: root, sensorStarts: sensorStarts}
	first := testBuildInput(t, m, "Create the label function.")
	first.Title = "Create the initial label function"
	if v, err := m.executeRunSteps(t.Context(), first, nil); err != nil || !v.Success {
		t.Fatalf("initial build: %+v %v", v, err)
	}
	card, err := m.Brain.Store.GetTask(t.Context(), "review-"+first.RunID)
	if err != nil || card.Card == nil || !slices.Equal(card.Card.Options, []brain.CardOption{
		{Key: "approve", Label: "Land", Style: "primary"},
		{Key: "iterate", Label: "Retry", Style: "secondary"},
		{Key: "park", Label: "Decline", Style: "secondary"},
	}) {
		t.Fatalf("Forge labels or compatibility keys changed: %+v %v", card, err)
	}
	landed, err := m.Forge.LandChange(t.Context(), "chg-"+first.RunID)
	if err != nil {
		t.Fatal(err)
	}
	second := testBuildInput(t, m, "Update the label returned by Label.")
	second.Title = "Update the text returned by Label"
	followupID <- second.RunID
	if v, err := m.executeRunSteps(t.Context(), second, nil); err != nil || !v.Success {
		t.Fatalf("follow-up build: %+v %v", v, err)
	}
	ch, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), second.RunID)
	if err != nil || !slices.Equal(ch.ParentIDs, []string{landed.Change.CommitID}) || ch.Additions != 1 || ch.Deletions != 1 || len(ch.Files) != 1 || !strings.Contains(ch.DiffText, "before") || strings.Contains(ch.DiffText, "FORGE_CHANGE") || strings.Contains(ch.Summary, "unverified") {
		t.Fatalf("untruthful follow-up change: %+v %v", ch, err)
	}
	for _, name := range []string{"FORGE_CHANGE.md", ".pantheon/private"} {
		if _, err := os.Stat(filepath.Join(root, second.RunID, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("process file %q reached the sandbox: %v", name, err)
		}
	}
	if _, err := m.Forge.LandChange(t.Context(), ch.SpaceID+ch.DisplayID); err != nil {
		t.Fatal(err)
	}
	files, err := m.Forge.ReadHeadFiles(t.Context(), second.ProjectID)
	if err != nil || files["main.go"] != after || files["FORGE_CHANGE.md"] != "" {
		t.Fatalf("incorrect main: %+v %v", files, err)
	}
	repo, _ := m.Forge.RepoPath(second.ProjectID)
	commitMsg, err := exec.CommandContext(t.Context(), "git", "--git-dir", repo, "log", "-1", "--format=%s%n%b", "main").Output()
	if err != nil || strings.TrimSpace(string(commitMsg)) != ch.Title+"\n"+ch.Summary+"\n\nForge-Change: "+ch.QualifiedDisplayID() {
		t.Fatalf("untruthful commit message: %q %v", commitMsg, err)
	}
	events, err := m.Brain.Store.ListXRayEvents(t.Context(), ch.ID, second.RunID, 99)
	if err != nil || len(events) < 3 || events[0].Kind != "sandbox" || events[1].Kind != "file" || events[1].Target != "main.go" || events[2].Kind != "exec" || events[2].Source != "worker" || events[2].CreatedAt.After(sensorStarts[second.RunID]) || events[1].CreatedAt.After(events[2].CreatedAt) {
		t.Fatalf("incorrect event order: %+v %v", events, err)
	}
}

func TestNativeVerificationDoesNotReuseFilesFromAFailedAttempt(t *testing.T) {
	root := t.TempDir()
	var mu sync.Mutex
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		attempts++
		n := attempts
		mu.Unlock()
		switch n {
		case 1:
			respondBundle(w, "Added the first file.", map[string]string{"a.go": "package a\n"})
		default:
			respondBundle(w, "Added the second file.", map[string]string{"b.go": "package b\n"})
		}
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	m.Runtime = &freshLocalRuntime{root: root}
	in := testBuildInput(t, m, "Add the second file")
	in.Sensors = []brain.SensorSpec{{Name: "only the current attempt", Command: []string{"sh", "-c", "test -f b.go && test ! -e a.go"}}}
	v, err := m.executeRunSteps(t.Context(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Success {
		t.Fatalf("the second attempt was verified against the files of the first attempt: %+v", v)
	}
	if len(v.FilesCreated) != 1 || v.FilesCreated[0] != "b.go" {
		t.Fatalf("unexpected published files: %+v", v.FilesCreated)
	}
	ch, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
	if err != nil || len(ch.Files) != 1 || ch.Files["b.go"] == "" {
		t.Fatalf("unexpected change files: %+v %v", ch, err)
	}
	steps, err := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	for _, st := range steps {
		if st.Phase == "verify" && st.Status == "failed" {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("expected one failed verification attempt: %+v", steps)
	}
}

func TestNativeBuildPromptOmitsSecretFilesAndRedactsBodies(t *testing.T) {
	root := t.TempDir()
	const envBody = "DATABASE_" + "PASSWORD=" + "super-secret-database-value\n"
	const pat = "gh" + "p_" + "abcdefghijklmnopqrstuvwxyz0123"
	var prompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "Read the Space code") {
			prompt = string(body)
		}
		respondBundle(w, "Changed the label.", map[string]string{"main.go": "package main\n\nfunc Label() string { return \"next\" }\n"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	m.Runtime = &freshLocalRuntime{root: root}
	seed, err := m.Forge.SyncChange(t.Context(), &brain.ForgeChange{SpaceID: "test-space", Status: brain.ForgeStatusReady, Title: "Seed existing files", Files: map[string]string{
		".env": envBody, "main.go": "package main\n\nconst token = \"" + pat + "\"\n",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Forge.LandChange(t.Context(), seed.ID); err != nil {
		t.Fatal(err)
	}
	second := testBuildInput(t, m, "Read the Space code")
	if v, err := m.executeRunSteps(t.Context(), second, nil); err != nil || !v.Success {
		t.Fatalf("follow-up build: %+v %v", v, err)
	}
	if prompt == "" {
		t.Fatal("the follow-up did not reach the model")
	}
	if strings.Contains(prompt, "super-secret-database-value") {
		t.Error("the prompt carried the body of a secret file")
	}
	if !strings.Contains(prompt, ".env: omitted, may hold secrets") {
		t.Errorf("the prompt did not list the omitted file by name: %s", prompt)
	}
	if strings.Contains(prompt, pat) {
		t.Error("the prompt carried an unredacted credential")
	}
	if !strings.Contains(prompt, "[REDACTED") {
		t.Errorf("the prompt did not carry the redacted credential: %s", prompt)
	}
	sandbox, err := os.ReadFile(filepath.Join(root, second.RunID, ".env"))
	if err != nil || string(sandbox) != envBody {
		t.Fatalf("the secret file did not stay in the sandbox: %q %v", sandbox, err)
	}
}

func TestRunWorkflowReplaysV135Journal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "Keep the legacy feature") {
			t.Error("Recorded steer did not reach generation")
		}
		respondBundle(w, "Added main.", map[string]string{"main.go": "package main"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	in := testBuildInput(t, m, "Create a package")
	in.JournalVersion = 0
	journal := []struct{ name, result string }{
		{"create_sandbox", `{"id":"legacy","work_dir":"/workspace"}`},
		{"consume_steers_1", `["Keep the legacy feature"]`},
		{"generate_code_1", ""},
		{"write_and_verify_1", `{"ok":true}`},
		{"finalize_and_emit_card", `{"success":true,"summary":"Verified"}`},
		{"destroy_sandbox", ""},
	}
	v, err := m.executeRunSteps(t.Context(), in, func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		if len(journal) == 0 || name != journal[0].name {
			t.Fatalf("Unexpected journal operation %q, remaining entries: %+v", name, journal)
		}
		entry := journal[0]
		journal = journal[1:]
		if name == "generate_code_1" {
			return fn(t.Context())
		}
		return []byte(entry.result), nil
	})
	if err != nil || v == nil || !v.Success || len(journal) != 0 {
		t.Fatalf("Legacy replay: verdict=%+v err=%v remaining=%+v", v, err, journal)
	}
}

func TestRunStoppedCancelsGenerationWhenRunDisappears(t *testing.T) {
	skipOnPostgres(t)
	dir := t.TempDir()
	started, cancelled := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		close(cancelled)
	}))
	defer srv.Close()
	m := buildTestManagerAt(t, srv, dir)
	in := testBuildInput(t, m, "Create a package")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, err := sql.Open("sqlite", filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	done := make(chan error, 1)
	go func() {
		_, err := m.executeRunSteps(ctx, in, nil)
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("generation did not start")
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM runs WHERE id = ?", in.RunID); err != nil {
		t.Fatal(err)
	}
	if !m.runStopped(ctx, in.RunID) {
		t.Fatal("a missing run must be stopped")
	}
	select {
	case err := <-done:
		if !errors.Is(err, errRunGone) || !restate.IsTerminalError(durableRunError(err)) || !restate.IsTerminalError(durableRunError(sql.ErrNoRows)) {
			t.Fatalf("missing run did not stop terminally: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("workflow did not stop")
	}
	select {
	case <-cancelled:
	case <-ctx.Done():
		t.Fatal("provider request did not cancel")
	}
}

func TestRunFinalizationResumesAfterEachWrite(t *testing.T) {
	skipOnPostgres(t)
	for _, tc := range []struct{ name, trigger string }{
		{"after_artifact", "BEFORE UPDATE OF status ON runs WHEN NEW.status='succeeded'"},
		{"after_run", "BEFORE UPDATE OF status ON forge_changes WHEN NEW.status='ready'"},
		{"after_change", "BEFORE INSERT ON tasks WHEN NEW.id LIKE 'review-%'"},
		{"after_task", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				respondBundle(w, "Added main.", map[string]string{"main.go": "package main"})
			}))
			defer srv.Close()
			dir := t.TempDir()
			m := buildTestManagerAt(t, srv, dir)
			in := testBuildInput(t, m, "Create a package")
			if err := m.Brain.Store.UpsertForgeChange(ctx, &brain.ForgeChange{ID: "chg-" + in.RunID, RunID: in.RunID, SpaceID: in.ProjectID, Status: brain.ForgeStatusForging}); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", filepath.Join(dir, "store.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if tc.trigger != "" {
				if _, err := db.ExecContext(ctx, `CREATE TRIGGER finalization_crash `+tc.trigger+` BEGIN SELECT RAISE(FAIL, 'injected crash'); END`); err != nil {
					t.Fatal(err)
				}
			}
			journal := make(map[string][]byte)
			fail := true
			step := func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
				if out, ok := journal[name]; ok {
					return out, nil
				}
				if name == "destroy_sandbox" && fail {
					t.Error("Sandbox destroyed before finalization was journaled")
				}
				out, err := fn(ctx)
				if name == "finalize_and_emit_card" && fail && tc.trigger == "" {
					return nil, errors.New("injected crash before journal write")
				}
				if err == nil {
					journal[name] = out
				}
				return out, err
			}
			if v, err := m.executeRunSteps(ctx, in, step); err == nil || !strings.Contains(err.Error(), "injected crash") {
				t.Errorf("Failure was swallowed: %+v %v", v, err)
			}
			before, err := m.Brain.Store.ListArtifacts(ctx, in.ProjectID, 10)
			if err != nil || len(before) != 1 {
				t.Fatalf("Expected one artifact before replay: %+v %v", before, err)
			}
			if tc.trigger != "" {
				if _, err := db.ExecContext(ctx, `DROP TRIGGER finalization_crash`); err != nil {
					t.Fatal(err)
				}
			}
			fail = false
			v, err := m.executeRunSteps(ctx, in, step)
			if err != nil || v == nil || !v.Success || v.ArtifactID != before[0].ID {
				t.Fatalf("Replay failed: %+v %v", v, err)
			}
			run, err := m.Brain.Store.GetRun(ctx, in.RunID)
			if err != nil || run.Status != "succeeded" || run.Verdict.ArtifactID != v.ArtifactID {
				t.Fatalf("Run not finalized: %+v %v", run, err)
			}
			ch, err := m.Brain.Store.GetForgeChangeByRun(ctx, in.RunID)
			if err != nil || ch.Status != brain.ForgeStatusReady || ch.Files["main.go"] != "package main" {
				t.Fatalf("Change not finalized: %+v %v", ch, err)
			}
			cards, err := m.Brain.Store.ListInboxTasks(ctx, true)
			if err != nil || len(cards) != 1 || cards[0].Card.ArtifactID != v.ArtifactID {
				t.Fatalf("Expected one review card: %+v %v", cards, err)
			}
			arts, err := m.Brain.Store.ListArtifacts(ctx, in.ProjectID, 10)
			if err != nil || len(arts) != 1 {
				t.Fatalf("Expected one artifact: %+v %v", arts, err)
			}
		})
	}
}

type repairTestRuntime struct {
	fakeRuntime
	verifications int
}

func (rt *repairTestRuntime) Exec(ctx context.Context, h runtime.SandboxHandle, cmd []string, opts runtime.ExecOpts) (runtime.ExecResult, error) {
	if slices.Equal(cmd, []string{"test", "-f", "main.go"}) {
		rt.verifications++
		if rt.verifications == 1 {
			return runtime.ExecResult{ExitCode: 1, Stderr: "missing main.go marker"}, nil
		}
	}
	return rt.fakeRuntime.Exec(ctx, h, cmd, opts)
}

func TestDurableProviderFailoverPreservesRepairIteration(t *testing.T) {
	const (
		first  = "openai/primary-test"
		second = "openai/second-test"
		third  = "sub/claude/worker-test"
		fourth = "openai/fallback-test"
	)
	models := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/turn" {
			models <- third
			http.Error(w, "subscription runner unavailable", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Model    string
			Messages []engine.Message
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		models <- req.Model
		switch req.Model {
		case first:
			http.Error(w, "quota exceeded", http.StatusTooManyRequests)
		case second:
			http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
		case fourth:
			if len(models) == 5 && !strings.Contains(req.Messages[len(req.Messages)-1].Content, "missing main.go marker") {
				t.Error("repair did not receive sensor feedback")
			}
			respondBundle(w, "Added main.", map[string]string{"main.go": "package main"})
		default:
			t.Errorf("unexpected model %q", req.Model)
		}
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	m.LLM.RetryBackoffs = []time.Duration{}
	sub := engine.NewRemoteSubAdapter("claude-cli", srv.URL, "", "")
	sub.RetryBackoffs = []time.Duration{}
	m.Engines = engine.NewRegistry(sub)
	if err := m.Router.SeedConfiguredModels(t.Context(), srv.URL, "", []router.ModelConfig{
		{ID: first, Tier: router.TierWorkhorse},
		{ID: second, Tier: router.TierWorkhorse},
		{ID: third, Tier: router.TierWorkhorse},
		{ID: fourth, Tier: router.TierWorkhorse},
		{ID: "openai/frontier-test", Tier: router.TierFrontier},
	}); err != nil {
		t.Fatal(err)
	}
	rt := &repairTestRuntime{}
	m.Runtime = rt
	roles := m.Router.RolesConfig()
	roles.Code.Fallbacks = []string{"openai/frontier-test", second, third, fourth}
	roles.EscalateToFrontier = "auto"
	m.Router.SetRolesConfig(roles)
	in := testBuildInput(t, m, "Create a package")
	in.JournalVersion = reliabilityJournalVersion
	type entry struct {
		name   string
		output []byte
	}
	var journal []entry
	v, err := m.executeRunSteps(t.Context(), in, func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		out, err := fn(t.Context())
		if err == nil {
			journal = append(journal, entry{name, out})
		}
		return out, err
	})
	if err != nil || v == nil || !v.Success || rt.verifications != 2 {
		t.Fatalf("provider failures consumed repair attempts: %+v %v, verifications=%d", v, err, rt.verifications)
	}
	var got []string
	for len(models) > 0 {
		got = append(got, <-models)
	}
	if !slices.Equal(got, []string{first, second, third, fourth, fourth}) {
		t.Fatalf("provider failover did not stay on the code tier: %v", got)
	}
	steps, err := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
	if err != nil {
		t.Fatal(err)
	}
	var failures []string
	for _, step := range steps {
		if step.Phase == "generate" && step.Status == "failed" {
			failures = append(failures, step.Summary)
		}
	}
	for i, reason := range []string{"provider rate limit", "provider unavailable", "model runner unavailable"} {
		if len(failures) != 3 || !strings.Contains(failures[i], reason) {
			t.Fatalf("wrong provider failure summaries: %v", failures)
		}
	}
	v, err = m.executeRunSteps(t.Context(), in, func(name string, _ func(context.Context) ([]byte, error)) ([]byte, error) {
		if len(journal) == 0 || journal[0].name != name {
			t.Fatalf("replay diverged at %q", name)
		}
		out := journal[0].output
		journal = journal[1:]
		return out, nil
	})
	if err != nil || v == nil || !v.Success || len(journal) != 0 {
		t.Fatalf("failover journal did not replay: %+v %v", v, err)
	}
}

func TestForgeAdapterFailureRoutesNextAttempt(t *testing.T) {
	const primary, fallback = "openai/primary-test", "openai/fallback-test"
	for _, tc := range []struct {
		name, body, nextModel string
		status                int
		stream                bool
	}{
		{"malformed tool output", `{"choices":[{"message":{"tool_calls":{}}}]}`, primary, http.StatusOK, false},
		{"malformed tool request mentions filter", "Malformed tool arguments for content_filter", primary, http.StatusBadRequest, false},
		{"completed empty stream", "data: [DONE]\n\n", primary, http.StatusOK, true},
		{"unterminated stream", ": keepalive\n\n", fallback, http.StatusOK, true},
		{"model not found", "Model not found", fallback, http.StatusBadRequest, false},
		{"model unavailable", `{"error":{"message":"Model 'test-model' is unavailable"}}`, fallback, http.StatusBadRequest, false},
		{"other bad request", `{"error":{"message":"Invalid field: messages"}}`, primary, http.StatusBadRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			models := make(chan string, 3)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Model string }
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				first := len(models) == 0
				select {
				case models <- req.Model:
				default:
					t.Error("unexpected extra model attempt")
				}
				if first {
					if tc.stream {
						w.Header().Set("Content-Type", "text/event-stream")
					}
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				respondBundle(w, "Added main.", map[string]string{"main.go": "package main"})
			}))
			defer srv.Close()
			m := buildTestManager(t, srv)
			in := testBuildInput(t, m, "Create main.go")
			in.JournalVersion = reliabilityJournalVersion
			v, err := m.executeRunSteps(t.Context(), in, nil)
			if err != nil || v == nil || !v.Success {
				t.Fatalf("next attempt did not finish: %+v %v", v, err)
			}
			close(models)
			var got []string
			for model := range models {
				got = append(got, model)
			}
			if !slices.Equal(got, []string{primary, tc.nextModel}) {
				t.Fatalf("attempted models %v, want %v", got, []string{primary, tc.nextModel})
			}
		})
	}
}

func TestProviderFailoverReportsDecision(t *testing.T) {
	for _, tc := range []struct {
		models, calls int
		want          string
	}{
		{6, 5, "reached the model failover limit"},
		{2, 2, "had no eligible model left"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			called := make(chan string, tc.models)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Model string }
				_ = json.NewDecoder(r.Body).Decode(&req)
				select {
				case called <- req.Model:
				default:
					t.Error("unexpected extra model call")
				}
				http.Error(w, "provider unavailable", http.StatusServiceUnavailable)
			}))
			defer srv.Close()
			m := buildTestManager(t, srv)
			m.LLM.RetryBackoffs = []time.Duration{}
			var configs []router.ModelConfig
			var models []string
			for i := range tc.models {
				model := fmt.Sprintf("openai/failover-%d", i)
				configs = append(configs, router.ModelConfig{ID: model, Tier: router.TierWorkhorse})
				models = append(models, model)
			}
			if err := m.Router.SeedConfiguredModels(t.Context(), srv.URL, "", configs); err != nil {
				t.Fatal(err)
			}
			roles := m.Router.RolesConfig()
			roles.Code.Primary, roles.Code.Fallbacks = models[0], models[1:]
			m.Router.SetRolesConfig(roles)
			in := testBuildInput(t, m, "Create main.go")
			in.JournalVersion, in.Model = 0, models[0]
			v, err := m.executeRunSteps(t.Context(), in, nil)
			if err != nil || v == nil || v.Success || !strings.Contains(v.Summary, tc.want) {
				t.Fatalf("wrong failover verdict: %+v %v", v, err)
			}
			close(called)
			var attempts []string
			for model := range called {
				attempts = append(attempts, model)
			}
			if !slices.Equal(attempts, models[:tc.calls]) {
				t.Fatalf("called %v, want %v", attempts, models[:tc.calls])
			}
			steps, err := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
			if err != nil {
				t.Fatal(err)
			}
			var summaries []string
			for _, step := range steps {
				if step.Phase == "generate" {
					summaries = append(summaries, step.Summary)
				}
			}
			if len(summaries) != tc.calls || !strings.Contains(summaries[tc.calls-1], tc.want) {
				t.Fatalf("wrong failover step outcomes: %v", summaries)
			}
			for _, summary := range summaries[:tc.calls-1] {
				if !strings.Contains(summary, "switched to the next model") {
					t.Fatalf("switch not reported: %s", summary)
				}
			}
		})
	}
}

func TestInvalidBundleRetriesSameModelWithExactRejection(t *testing.T) {
	for _, version := range []int{1, reliabilityJournalVersion} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			requests := make(chan string, 3)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Model    string
					Messages []engine.Message
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				requests <- req.Model
				if len(requests) == 1 {
					_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{bad json}"}}]}`)
					return
				}
				const rejection = "Invalid generated file bundle: invalid character 'b' looking for beginning of object key string"
				if body := req.Messages[len(req.Messages)-1].Content; !strings.Contains(body, rejection) {
					t.Errorf("missing exact bundle rejection in repair prompt: %s", body)
				}
				respondBundle(w, "Added main.", map[string]string{"main.go": "package main"})
			}))
			defer srv.Close()
			m := buildTestManager(t, srv)
			in := testBuildInput(t, m, "Create a package")
			in.JournalVersion = version
			v, err := m.executeRunSteps(t.Context(), in, nil)
			if err != nil || !v.Success || len(requests) != 2 {
				t.Fatalf("expected same-model repair: %+v %v, requests=%d", v, err, len(requests))
			}
			if first, second := <-requests, <-requests; first != in.Model || second != in.Model {
				t.Fatalf("bundle rejection rotated the model: %s, %s", first, second)
			}
		})
	}
}

func TestClassifyGenerationFailureKeepsBundleRejectionsOnSameModel(t *testing.T) {
	for _, cause := range []error{errInvalidBundle, errNoChangedFiles} {
		err := fmt.Errorf("generation rejected: %w", cause)
		if classified := engine.ClassifyError(err, 0); classified.Code != engine.ErrCodeProviderError {
			t.Fatalf("expected generic engine classification, got %+v", classified)
		}
		failure := classifyGenerationFailure(err)
		if failure.ProviderFailure() || failure.Detail != err.Error() || !errors.Is(failure, cause) {
			t.Fatalf("expected work failure preserving rejection: %+v", failure)
		}
	}
}

func TestValidateProtectedPathsKeepsShortFilesEditable(t *testing.T) {
	const seed = "# test-space\n"
	if err := validateProtectedPaths("Describe the app", map[string]string{"README.md": seed, "short.txt": "1\n2\n3\n4\n"},
		map[string]string{"README.md": "# Todo\n\nTrack your tasks.\n", "short.txt": "rewritten\n"}); err != nil {
		t.Fatalf("short file rewrite rejected: %v", err)
	}
	for _, tc := range []struct{ path, before, after, want string }{
		{"existing.txt", strings.Repeat("preserve this line\n", 100), "gutted\n", "remove more than half"},
		{"existing.txt", "1\n2\n3\n4\n5\n", "rewritten\n", "remove more than half"},
		{"go.mod", "module example.com/old\n", "module example.com/new\n", "changes the existing module line"},
		{"README.md", seed, " \n", "replace an existing file with empty content"},
	} {
		if err := validateProtectedPaths("Describe the app", map[string]string{tc.path: tc.before}, map[string]string{tc.path: tc.after}); !errors.Is(err, errInvalidBundle) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("expected %q for %s, got %v", tc.want, tc.path, err)
		}
	}
}

func TestDurableRunWallBudgetStopsGenerationAndKeepsUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":20}}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	in := testBuildInput(t, m, "Create a package")
	in.JournalVersion, in.Budget.MaxWallSec = reliabilityJournalVersion, 1
	if err := m.Brain.Store.UpsertForgeChange(t.Context(), &brain.ForgeChange{ID: "chg-" + in.RunID, RunID: in.RunID, SpaceID: in.ProjectID, Status: brain.ForgeStatusForging}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	v, err := m.executeRunSteps(ctx, in, nil)
	if err != nil || v == nil || v.Success || !strings.Contains(v.Summary, "1-second wall clock budget") {
		t.Fatalf("expected a timed out verdict: %+v %v", v, err)
	}
	run, err := m.Brain.Store.GetRun(ctx, in.RunID)
	if err != nil || run.Status != "timed_out" || run.InputTokens != 4 || run.OutputTokens != 20 {
		t.Fatalf("expected timed_out and recorded usage: %+v %v", run, err)
	}
	ch, err := m.Brain.Store.GetForgeChangeByRun(ctx, in.RunID)
	if err != nil || ch.Status != brain.ForgeStatusFailed {
		t.Fatalf("timed out change remained active: %+v %v", ch, err)
	}
}

func TestDurableGenerateRefusalRotatesImmediatelyAndPersistsCleanFailure(t *testing.T) {
	var mu sync.Mutex
	var models []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		models = append(models, req.Model)
		mu.Unlock()
		if req.Model == "openai/primary-test" {
			http.Error(w, "MissingSessionID https://example.com/help", http.StatusBadRequest)
			return
		}
		respondBundle(w, "Added main.", map[string]string{"main.go": "package main"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	in := testBuildInput(t, m, "Create a package")
	in.Budget.MaxSteps, in.Budget.MaxStrikes = 1, 1
	v, err := m.executeRunSteps(t.Context(), in, func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		out, err := fn(t.Context())
		if strings.HasPrefix(name, "generate") && err != nil {
			t.Fatalf("generation escaped as a retryable durable step: %v", err)
		}
		return out, err
	})
	if err != nil || !v.Success {
		t.Fatalf("fallback build: %+v %v", v, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(models, []string{"openai/primary-test", "openai/fallback-test"}) {
		t.Fatalf("wrong model call order: %v", models)
	}
	run, _ := m.Brain.Store.GetRun(t.Context(), in.RunID)
	steps, _ := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
	if len(steps) != 5 || run.Steps != len(steps) || steps[1].Attempt != 1 || steps[2].Attempt != 2 || steps[1].Phase != "generate" || steps[2].Thinking == "" || steps[2].OutputTokens == 0 {
		t.Fatalf("rail and run disagree: run=%+v steps=%+v", run, steps)
	}
	for i, st := range steps {
		if st.Seq != i+1 || st.Model == "" {
			t.Fatalf("bad step %+v", st)
		}
	}
	if !strings.Contains(steps[1].Summary, "switched to the next model") || strings.Contains(steps[1].Summary, "https://") || !strings.Contains(steps[1].Detail, "https://example.com/help") {
		t.Fatalf("bad human failure: %+v", steps[1])
	}
}

func TestNoProductChangesLeadVerdictAndDoNotCreateVerifyStep(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondBundle(w, "No work", map[string]string{"FORGE_CHANGE.md": "process draft"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	in := testBuildInput(t, m, "Make a change")
	v, err := m.executeRunSteps(t.Context(), in, nil)
	if err != nil || v.Success || !strings.Contains(v.Summary, "returned no changed product files") || len(v.FilesCreated) != 0 || len(v.Sensors) != 1 || v.Sensors[0].Status != "skipped" {
		t.Fatalf("misleading verdict: %+v %v", v, err)
	}
	steps, _ := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
	for i, st := range steps {
		if st.Seq != i+1 || st.Phase == "verify" || strings.Contains(st.Summary, "Verification sensor(s) failed") {
			t.Fatalf("unexpected step: %+v", st)
		}
	}
	ch, _ := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
	if ch.Status != brain.ForgeStatusFailed || ch.StatusReason == "" || ch.Gate != nil {
		t.Fatalf("expected an ungated failed draft: %+v", ch)
	}
	if tasks, err := m.Brain.Store.ListInboxTasks(t.Context(), false); err != nil || len(tasks) != 0 {
		t.Fatalf("failure opened a decision card: %+v %v", tasks, err)
	}
}

func TestCancelRunKeepsLiveUsageAndRejectsLateReplay(t *testing.T) {
	started, killed := make(chan struct{}), make(chan struct{})
	var sentFailure sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			if r.URL.Path != "/invocations/inv-test" || r.URL.Query().Get("mode") != "kill" {
				t.Errorf("unexpected Restate request: %s %s", r.Method, r.URL)
			}
			close(killed)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		wroteFailure := false
		sentFailure.Do(func() {
			wroteFailure = true
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{bad json}"}}],"usage":{"prompt_tokens":12,"completion_tokens":50,"prompt_tokens_details":{"cached_tokens":3}}}`)
		})
		if wroteFailure {
			return
		}
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	m.RestateAdmin = srv.URL
	in := testBuildInput(t, m, "Build then cancel")
	run, _ := m.Brain.Store.GetRun(t.Context(), in.RunID)
	run.RestateInvocationID = "inv-test"
	if err := m.Brain.Store.UpsertRun(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	ch := &brain.ForgeChange{ID: "chg-" + in.RunID, SpaceID: in.ProjectID, RunID: in.RunID, Status: brain.ForgeStatusForging}
	if err := m.Brain.Store.UpsertForgeChange(t.Context(), ch); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := m.executeRunSteps(t.Context(), in, nil); done <- err }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("generation did not start")
	}
	checkUsage := func(status string) {
		t.Helper()
		run, err := m.Brain.Store.GetRun(t.Context(), in.RunID)
		if err != nil || run.Status != status || run.InputTokens != 12 || run.CachedTokens != 3 || run.OutputTokens != 50 {
			t.Fatalf("run usage was not saved before finalization: %+v %v", run, err)
		}
	}
	checkUsage("running")
	cancelCtx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	m.Brain.Store.SetNotifier(func(ev brain.PulseEvent) {
		if ev.Kind == brain.PulseRunUpdated {
			disconnect()
		}
	})
	if _, err := m.CancelRun(cancelCtx, in.RunID, "Cancelled by you."); err != nil {
		t.Fatal(err)
	}
	select {
	case <-killed:
	default:
		t.Fatal("disconnect prevented the Restate kill request after cancellation was saved")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected live interruption, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled run did not stop")
	}
	if _, err := m.executeRunSteps(t.Context(), in, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("late replay was not stopped: %v", err)
	}
	checkUsage("cancelled")
	ch, _ = m.Brain.Store.GetForgeChange(t.Context(), ch.ID)
	steps, _ := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
	if ch.Status != brain.ForgeStatusAbandoned || ch.Gate != nil || len(ch.Files) > 0 || len(steps) != 3 {
		t.Fatalf("late work resurrected the change: %+v steps=%+v", ch, steps)
	}
}

type runCleanupRuntime struct {
	fakeRuntime
	attempts []string
}

func (r *runCleanupRuntime) DestroyRun(_ context.Context, _, id string) error {
	r.attempts = append(r.attempts, id)
	if len(r.attempts) == 1 {
		return errors.New("cleanup temporarily unavailable")
	}
	return nil
}

func TestCancelRunRecoversLostDispatchAndRetriesSandboxCleanup(t *testing.T) {
	ctx := t.Context()
	var mu sync.Mutex
	var sends, kills int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodDelete {
			kills++
			if r.URL.Path != "/invocations/inv-lost" {
				t.Errorf("unexpected kill endpoint: %s", r.URL.Path)
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		sends++
		if sends == 1 {
			http.Error(w, "Response lost after acceptance", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"invocationId":"inv-lost","status":"PreviouslyAccepted"}`)
	}))
	defer srv.Close()
	base := buildTestManager(t, srv)
	rt := &runCleanupRuntime{}
	m := NewManager(Manager{Brain: base.Brain, Router: base.Router, Runtime: rt, RestateIngress: srv.URL, RestateAdmin: srv.URL})
	in := RunInput{RunID: brain.NewID(), ProjectID: "test-space", Title: "Build a package", Brief: "Build a package", RetryOf: "earlier-change"}
	if _, err := m.StartRun(ctx, in); err == nil {
		t.Fatal("expected dispatch error")
	}
	if _, err := m.CancelRun(ctx, in.RunID, "Cancelled by you."); err == nil {
		t.Fatal("expected the temporary cleanup failure")
	}
	fresh := NewManager(Manager{Brain: base.Brain, Router: base.Router, Runtime: rt, RestateIngress: srv.URL, RestateAdmin: srv.URL})
	if err := fresh.ReconcileRunCancellations(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fresh.ReconcileRunCancellations(ctx); err != nil {
		t.Fatal(err)
	}
	stored, err := base.Brain.Store.GetRun(ctx, in.RunID)
	if err != nil || stored.Status != "cancelled" || stored.RestateInvocationID != "inv-lost" || !slices.Equal(rt.attempts, []string{in.RunID, in.RunID}) {
		t.Fatalf("cleanup did not persist across restart: run=%+v err=%v attempts=%v", stored, err, rt.attempts)
	}
	mu.Lock()
	defer mu.Unlock()
	if sends != 2 || kills < 1 {
		t.Fatalf("unexpected dispatch or kill counts: sends=%d kills=%d", sends, kills)
	}
}

type buildSpanSink struct{ store *brain.Store }

func (s buildSpanSink) RecordSpan(ctx context.Context, span telemetry.SpanRecord) error {
	return s.store.InsertTraceSpan(ctx, &brain.TraceSpan{
		TraceID: span.TraceID, SpanID: span.SpanID, ParentSpanID: span.ParentSpanID, RunID: span.RunID,
		Op: span.Op, Status: span.Status, StartedAt: span.StartedAt, DurationMs: span.DurationMs, Attrs: span.Attrs,
	})
}

func TestWorkerTraceContainsStepsModelAndSensorInSameWaterfall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondBundle(w, "Added main.", map[string]string{"main.go": "package main"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	prior := telemetry.DefaultTracer()
	tracer := telemetry.NewTracer(telemetry.TracerConfig{Stdout: io.Discard, Sink: buildSpanSink{m.Brain.Store}})
	telemetry.SetDefaultTracer(tracer)
	t.Cleanup(func() {
		telemetry.SetDefaultTracer(prior)
		tracer.Close()
	})
	in := testBuildInput(t, m, "Trace this build")
	if _, err := m.executeRunSteps(t.Context(), in, func(_ string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		return fn(context.Background())
	}); err != nil {
		t.Fatal(err)
	}
	spans, err := m.Brain.Store.ListTraceSpansByRunID(t.Context(), in.RunID, 99)
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]brain.TraceSpan)
	counts := make(map[string]int)
	for _, sp := range spans {
		counts[sp.Op]++
		ids[sp.SpanID] = sp
		if sp.TraceID != in.TraceID {
			t.Fatalf("span escaped the worker trace: %+v", sp)
		}
	}
	if counts["worker.run"] != 1 || counts["worker.step"] < 4 || counts["model.turn"] != 1 || counts["worker.sensor"] != 1 {
		t.Fatalf("missing spans: %+v", counts)
	}
	for _, sp := range spans {
		if sp.Op == "worker.run" && sp.ParentSpanID != "" {
			t.Fatalf("worker root refers to a nonexistent parent: %+v", sp)
		}
		if sp.Op == "model.turn" || sp.Op == "worker.sensor" || sp.Op == "worker.step" {
			parent, ok := ids[sp.ParentSpanID]
			if !ok || sp.StartedAt.Before(parent.StartedAt) {
				t.Fatalf("invalid parent or timing: %+v", sp)
			}
		}
		if sp.Op == "model.turn" && (sp.Attrs["attempt"] != float64(1) || sp.Attrs["out_tok"] == nil || sp.Attrs["model"] != in.Model) {
			t.Fatalf("missing call facts: %+v", sp)
		}
	}
}

func TestWorkerPersistsLiveAPISSEAndSubscriptionNDJSON(t *testing.T) {
	for _, model := range []string{"opencode-go/worker-test", "sub/claude/worker-test"} {
		t.Run(model, func(t *testing.T) {
			remote := strings.HasPrefix(model, "sub/")
			finish := make(chan struct{})
			progress := make(chan struct{})
			var runID string
			bundle := `{"summary":"Added the entry point.","files":{"main.go":"package main"}}`
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				flush := w.(http.Flusher)
				wait := func(ch <-chan struct{}) bool {
					select {
					case <-ch:
						return true
					case <-r.Context().Done():
						return false
					}
				}
				if remote {
					w.Header().Set("Content-Type", "application/x-ndjson")
					enc := json.NewEncoder(w)
					emit := func(ev engine.StreamEvent) {
						_ = enc.Encode(engine.RemoteSubStreamEvent{Type: "event", Event: &ev})
						flush.Flush()
					}
					emit(engine.StreamEvent{Type: "status", Phase: "queued", Message: "Waiting for a model slot"})
					if !wait(progress) {
						return
					}
					emit(engine.StreamEvent{Type: "status", Phase: "model_slot"})
					emit(engine.StreamEvent{Type: "thought_progress", Tokens: 64})
					emit(engine.StreamEvent{Type: "thought_delta", Text: "Reviewing modules"})
					if wait(finish) {
						emit(engine.StreamEvent{Type: "text_delta", Text: bundle})
						_ = enc.Encode(engine.RemoteSubStreamEvent{Type: "result", Result: &engine.TurnResult{Text: bundle, OutputTokens: 90}})
					}
					return
				}
				if got := r.Header.Get("x-opencode-session"); got != runID {
					t.Errorf("worker lost its provider session: %q", got)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"Reviewing modules\"}}]}\n\n")
				flush.Flush()
				if wait(finish) {
					_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", bundle)
				}
			}))
			defer srv.Close()
			m := buildTestManager(t, srv)
			m.Engines = engine.NewRegistry(engine.NewRemoteSubAdapter("claude-cli", srv.URL, "", ""))
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			in := testBuildInput(t, m, "Create main")
			in.Model, runID = model, in.RunID
			done := make(chan error, 1)
			go func() {
				v, err := m.executeRunSteps(ctx, in, nil)
				if err == nil && !v.Success {
					err = fmt.Errorf("generation failed: %+v", v)
				}
				done <- err
			}()
			defer func() {
				cancel()
				if done != nil {
					<-done
				}
			}()
			await := func(accept func(brain.RunStep) bool) {
				t.Helper()
				ticker := time.NewTicker(20 * time.Millisecond)
				defer ticker.Stop()
				for {
					steps, _ := m.Brain.Store.ListRunSteps(ctx, in.RunID)
					for _, step := range steps {
						if step.Phase == "generate" && step.Status == "running" && accept(step) {
							return
						}
					}
					select {
					case <-ticker.C:
					case <-ctx.Done():
						t.Fatalf("progress not persisted before stream ended: %+v", steps)
					}
				}
			}
			if remote {
				await(func(s brain.RunStep) bool { return s.WaitMs > 2000 && s.WaitReason == "model_queue" })
				close(progress)
			}
			await(func(s brain.RunStep) bool {
				return s.Thinking == "Reviewing modules" && s.OutputTokens > 0 && (!remote || s.OutputTokens >= 64)
			})
			close(finish)
			err := <-done
			done = nil
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDispatchTitleRejectsRefusalReply(t *testing.T) {
	const refusal = "I can't complete this task as specified because I don't have access to"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, refusal)
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	in := RunInput{RunID: "title-refusal", ProjectID: "test-space", Brief: "Build a working app. Here are all the detailed requirements."}
	if got := m.dispatchTitle(t.Context(), in); got != fallbackTitle(in) {
		t.Fatalf("refusal title %q was accepted, want fallback %q", got, fallbackTitle(in))
	}
}

func TestDispatchTitleUsesFastRoleAndKeepsWordBoundaries(t *testing.T) {
	const good = "Add edit support to existing todo app"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model != "opencode-go/title-test" || r.Header.Get("x-opencode-session") != "title-run" {
			t.Errorf("wrong title model or session: %s %q", req.Model, r.Header.Get("x-opencode-session"))
		}
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, good+".")
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	in := RunInput{RunID: "title-run", ProjectID: "test-space", Brief: "Build a working app. Here are all the detailed requirements."}
	if got := m.dispatchTitle(t.Context(), in); got != good {
		t.Fatalf("title %q wanted %q", got, good)
	}
	// Dispatch stores the clipped brief first. The generated title replaces it
	// afterwards and never touches a title that changed in the meantime.
	ctx := t.Context()
	fallback := fallbackTitle(in)
	if fallback != "Build a working app" {
		t.Fatalf("fallback %q", fallback)
	}
	for _, id := range []string{"chg-title-run", "chg-renamed"} {
		if err := m.Brain.Store.UpsertForgeChange(ctx, &brain.ForgeChange{ID: id, SpaceID: "test-space", RunID: id, Title: fallback, Brief: in.Brief}); err != nil {
			t.Fatal(err)
		}
	}
	if changed, err := m.Brain.Store.RetitleForgeChange(ctx, "chg-renamed", fallback, "Renamed by hand"); err != nil || !changed {
		t.Fatalf("manual retitle changed=%v err=%v", changed, err)
	}
	var events []string
	m.Publish = func(eventType string, payload map[string]any) {
		events = append(events, eventType+" "+fmt.Sprint(payload["title"]))
	}
	m.retitleChange(ctx, "chg-title-run", in)
	m.retitleChange(ctx, "chg-renamed", in)
	if ch, err := m.Brain.Store.GetForgeChange(ctx, "chg-title-run"); err != nil || ch.Title != good {
		t.Fatalf("generated title not stored: %+v %v", ch, err)
	}
	if ch, err := m.Brain.Store.GetForgeChange(ctx, "chg-renamed"); err != nil || ch.Title != "Renamed by hand" {
		t.Fatalf("a changed title must survive: %+v %v", ch, err)
	}
	if len(events) != 1 || events[0] != "FORGE_UPDATED "+good {
		t.Fatalf("events %v", events)
	}
	m.Router = nil
	if got := m.dispatchTitle(t.Context(), in); got != "Build a working app" {
		t.Fatalf("unbounded fallback %q", got)
	}
}

// skipOnPostgres skips tests that open the SQLite file of the store directly to inject faults.
func skipOnPostgres(t *testing.T) {
	t.Helper()
	if os.Getenv("PANTHEON_TEST_PG_DSN") != "" {
		t.Skip("injects faults into the SQLite file of the store")
	}
}
