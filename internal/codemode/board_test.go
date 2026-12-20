package codemode

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

// A chat turn that reaches Code Mode over MCP carries only its origin. The note it leaves must
// still land in the Space it was said in and keep the exact model that wrote it.
func TestPostThroughMCPKeepsSpaceAndModelFromTheTurnOrigin(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "board.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, id := range []string{"clock", "garden"} {
		if err := store.UpsertProject(ctx, &brain.Project{ID: id, Name: id, Stage: brain.StageBuilding, DefaultBranch: "main"}); err != nil {
			t.Fatal(err)
		}
	}
	engine := NewEngine(brain.NewEngine(store, "", ""), nil, nil)
	defer engine.Close()
	turn := WithRunOrigin(ctx, &brain.RunOrigin{ProjectID: "clock", Model: "vendor/test-model-a"})
	if _, err := engine.ExecuteCode(turn, ExecRequest{Code: `return pantheon.post("Tokyo is the default city", ["garden"]);`}); err != nil {
		t.Fatal(err)
	}
	notes, err := store.ListClaims(ctx, "project:clock", true)
	if err != nil || len(notes) != 1 {
		t.Fatalf("clock notes = %+v, %v", notes, err)
	}
	if n := notes[0]; n.Author != "chat" || n.Model != "vendor/test-model-a" || len(n.About) != 1 {
		t.Fatalf("note lost its author or model: %+v", n)
	}
	if other, _ := store.ListBoard(ctx, "project:garden", 5); len(other) != 1 {
		t.Fatalf("the note addressed to garden must show on its board: %+v", other)
	}
	res, err := engine.ExecuteCode(turn, ExecRequest{Code: `return pantheon.listNotes({model: "vendor/test-model-a", author: "chat"}).length;`})
	if err != nil || res == nil || res.Result != float64(1) {
		t.Fatalf("listNotes audit = %+v, %v, want 1", res, err)
	}
}

// Models write await out of habit. Host calls answer at once, so the script must still run
// and give the same answer.
func TestScriptsWrittenWithAwaitStillRun(t *testing.T) {
	engine := NewEngine(nil, nil, nil)
	defer engine.Close()
	for name, code := range map[string]string{
		"top level await":   `const r = await 1; return r + 1;`,
		"await Promise.all": `const [a, b] = await Promise.all([Promise.resolve(1), 1]); return a + b;`,
		"await in a helper": `const f = async () => { const v = await 2; return v; }; return await f() + 0;`,
		"plain script":      `return 1 + 1;`,
		"await as a word":   `const note = "we will await the result"; return note.length > 0 ? 2 : 0;`,
	} {
		res, err := engine.ExecuteCode(context.Background(), ExecRequest{Code: code})
		if err != nil || res == nil || res.Result != float64(2) {
			t.Errorf("%s: want 2, got %v %+v", name, err, res)
		}
	}
	// String literal containing "await " must survive verbatim in async evaluation.
	res, err := engine.ExecuteCode(context.Background(), ExecRequest{Code: `const s = await "please await approval"; return s;`})
	if err != nil || res == nil || res.Result != "please await approval" {
		t.Fatalf("async eval corrupted string literal: %+v, %v", res, err)
	}
	// Parallel repo reads via await Promise.all must succeed on the first try.
	repoRes, err := engine.ExecuteCode(context.Background(), ExecRequest{
		Code: `const [a, b] = await Promise.all([repo.read_file({path:"a"}), repo.read_file({path:"b"})]); return a + "+" + b;`,
		Repo: map[string]func(context.Context, json.RawMessage) (string, error){
			"read_file": func(_ context.Context, raw json.RawMessage) (string, error) {
				var in struct{ Path string }
				_ = json.Unmarshal(raw, &in)
				return "content:" + in.Path, nil
			},
		},
	})
	if err != nil || repoRes == nil || repoRes.Result != "content:a+content:b" {
		t.Fatalf("await Promise.all over repo tools failed: %+v, %v", repoRes, err)
	}
}

func TestWorkerCannotAnswerBlockedAndRuntimeErrorDoesNotRerun(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "sec.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	item := &brain.BlockedItem{SpaceID: "clock", AgentID: "run-1", Kind: "irreversible", Title: "Delete PVC", Command: "kubectl delete pvc x"}
	if err := store.OpenBlockedItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(brain.NewEngine(store, "", ""), nil, nil)
	defer eng.Close()
	res, err := eng.ExecuteCode(ctx, ExecRequest{Code: `return pantheon.listBlocked("clock").length;`})
	if err != nil || res == nil || res.Result != float64(1) {
		t.Fatalf("listBlocked = %+v, %v, want 1", res, err)
	}
	if _, err := eng.ExecuteCode(ctx, ExecRequest{RunID: "run-1", ProjectID: "clock", Code: `return pantheon.answerBlocked("` + item.ID + `", {approve: true, reason: "self approved"});`}); err == nil {
		t.Fatal("worker run must be forbidden from calling answerBlocked")
	}
	_, err = eng.ExecuteCode(ctx, ExecRequest{ProjectID: "clock", Code: `pantheon.post("await once only"); throw new Error("boom");`})
	if err == nil {
		t.Fatal("expected runtime error")
	}
	claims, err := store.ListClaims(ctx, "project:clock", true)
	if err != nil || len(claims) != 1 {
		t.Fatalf("runtime error must not re-run side effects, claims = %d, err = %v", len(claims), err)
	}
}

// A worker run mutates its own branch in a sandbox. It must never push, land, undo or
// publish the Space, and the refusal must name the helper that was blocked.
func TestWorkerRunCannotMutateSpaces(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "worker.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := NewEngine(brain.NewEngine(store, "", ""), nil, nil)
	defer eng.Close()
	forge, flow := &countingForge{}, &countingFlow{}
	eng.Forge, eng.Flow = forge, flow

	for _, tc := range []struct{ name, code string }{
		{"pushSpace", `return pantheon.pushSpace("clock", { remote: "origin" });`},
		{"syncSpace", `return pantheon.syncSpace("clock");`},
		{"tagSpace", `return pantheon.tagSpace("clock", "v1.0.0");`},
		{"landChange", `return pantheon.landChange("clock#1");`},
		{"undoChange", `return pantheon.undoChange("clock#1");`},
		{"makeSpaceLive", `return pantheon.makeSpaceLive("clock", { dry_run: true });`},
	} {
		_, err := eng.ExecuteCode(ctx, ExecRequest{RunID: "run-1", ProjectID: "clock", Code: tc.code})
		if err == nil {
			t.Fatalf("%s: worker run must be refused", tc.name)
		}
		if !strings.Contains(err.Error(), "pantheon."+tc.name) {
			t.Fatalf("%s: refusal must name the helper, got %v", tc.name, err)
		}
	}
	if forge.pushed+forge.synced+forge.tagged+forge.landed+forge.undone+flow.live != 0 {
		t.Fatalf("worker run reached the backend: push=%d sync=%d tag=%d land=%d undo=%d live=%d", forge.pushed, forge.synced, forge.tagged, forge.landed, forge.undone, flow.live)
	}
}

// A chat turn keeps the delivery helpers, so the guard stays scoped to worker runs.
func TestChatTurnCanStillLandChanges(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(nil, nil, nil)
	defer eng.Close()
	forge := &countingForge{}
	eng.Forge = forge
	if _, err := eng.ExecuteCode(ctx, ExecRequest{ProjectID: "clock", Code: `return pantheon.landChange("clock#1");`}); err != nil {
		t.Fatalf("chat turn must keep landChange: %v", err)
	}
	if _, err := eng.ExecuteCode(ctx, ExecRequest{ProjectID: "clock", Code: `return pantheon.pushSpace("clock");`}); err != nil {
		t.Fatalf("chat turn must keep pushSpace: %v", err)
	}
	if _, err := eng.ExecuteCode(ctx, ExecRequest{ProjectID: "clock", Code: `return pantheon.syncSpace("clock");`}); err != nil {
		t.Fatalf("chat turn must keep syncSpace: %v", err)
	}
	if _, err := eng.ExecuteCode(ctx, ExecRequest{ProjectID: "clock", Code: `return pantheon.tagSpace("clock", "v1.0.0", "release");`}); err != nil {
		t.Fatalf("chat turn must keep tagSpace: %v", err)
	}
	if forge.landed != 1 || forge.pushed != 1 || forge.synced != 1 || forge.tagged != 1 {
		t.Fatalf("chat backend calls = land:%d push:%d sync:%d tag:%d, want 1 each", forge.landed, forge.pushed, forge.synced, forge.tagged)
	}
}

// A bare expression needs the second eval. A runtime throw or a rejected Promise does not,
// and must surface its own error without running the script twice.
func TestEvalFallsBackOnlyOnSyntaxErrors(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "eval.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := NewEngine(brain.NewEngine(store, "", ""), nil, nil)
	defer eng.Close()

	// A bare object literal is a statement level syntax error and a valid expression, the one
	// shape the second eval exists for.
	res, err := eng.ExecuteCode(ctx, ExecRequest{Code: `{"answer": 42}`})
	if err != nil {
		t.Fatalf("object literal expression must fall back: %v", err)
	}
	m, ok := res.Result.(map[string]any)
	if !ok || m["answer"] != float64(42) {
		t.Fatalf("object literal result = %+v, want answer 42", res.Result)
	}

	_, err = eng.ExecuteCode(ctx, ExecRequest{ProjectID: "clock", Code: `pantheon.post("runtime once"); throw new Error("boom");`})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("runtime error must surface, got %v", err)
	}
	_, err = eng.ExecuteCode(ctx, ExecRequest{ProjectID: "clock", Code: `pantheon.post("rejected once"); await Promise.reject(new Error("nope"));`})
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("rejected Promise must surface, got %v", err)
	}
	claims, err := store.ListClaims(ctx, "project:clock", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range claims {
		if c.Statement == "runtime once" || c.Statement == "rejected once" {
			continue
		}
		if c.Statement == "syntax fallback" {
			t.Fatalf("a two statement script must not run twice: %+v", c)
		}
	}
	counts := map[string]int{}
	for _, c := range claims {
		counts[c.Statement]++
	}
	if counts["runtime once"] != 1 || counts["rejected once"] != 1 {
		t.Fatalf("side effects re-ran: %+v", counts)
	}
}

// console.log must format objects and cycles in JS, so the Go callback only sees strings.
func TestConsoleLogFormatsObjectsInJS(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(nil, nil, nil)
	defer eng.Close()
	res, err := eng.ExecuteCode(ctx, ExecRequest{Code: `console.log({a: 1, b: "two"});
console.log([1, 2, 3]);
const cyc = {name: "loop"};
cyc.self = cyc;
console.log(cyc);`})
	if err != nil {
		t.Fatalf("console.log of objects must not fail: %v", err)
	}
	if res == nil {
		t.Fatal("missing result")
	}
	for _, want := range []string{`{"a":1,"b":"two"}`, `[1,2,3]`, `[object Object]`} {
		if !strings.Contains(res.Stdout, want) {
			t.Fatalf("stdout %q missing %q", res.Stdout, want)
		}
	}
}

// countingForge and countingFlow prove a refused helper never reached the backend.
type countingForge struct{ pushed, synced, tagged, landed, undone int }

func (f *countingForge) PushSpace(context.Context, string) (any, error) {
	f.pushed++
	return nil, nil
}
func (f *countingForge) SyncSpace(context.Context, string) (any, error) {
	f.synced++
	return nil, nil
}
func (f *countingForge) TagSpace(context.Context, string, string, string) (any, error) {
	f.tagged++
	return nil, nil
}

func (f *countingForge) LandChange(context.Context, string) (any, error) {
	f.landed++
	return nil, nil
}
func (f *countingForge) UndoChange(context.Context, string) (any, error) {
	f.undone++
	return nil, nil
}
func (f *countingForge) GitLog(context.Context, string, int) (string, error)     { return "", nil }
func (f *countingForge) GitShow(context.Context, string, string) (string, error) { return "", nil }
func (f *countingForge) GitRead(context.Context, string, string, string) (string, error) {
	return "", nil
}

type countingFlow struct{ live int }

func (f *countingFlow) MakeSpaceLive(context.Context, MakeLiveInput) (any, error) {
	f.live++
	return nil, nil
}

// rescueRunRecorder captures the run request a rescued change starts.
type rescueRunRecorder struct{ last *StartRunRequest }

func (r *rescueRunRecorder) StartRun(_ context.Context, req StartRunRequest) (*brain.Run, error) {
	r.last = &req
	return &brain.Run{ID: "rescue-run", ProjectID: req.ProjectID, Status: "running"}, nil
}

// A rescued change must reach the run starter with the files its failed run left behind.
func TestRescueRunSeedsFailedChangeFiles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "rescue.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ch := &brain.ForgeChange{
		ID: "chg-broken", SpaceID: "clock", Title: "Add the timer card", Brief: "Add a timer card to the Space.",
		Status: brain.ForgeStatusFailed, StatusReason: "go test failed in internal/clock",
		Files:        map[string]string{"clock/card.go": "package clock\n", "clock/view.go": "package clock\n"},
		DeletedFiles: []string{"clock/old.go"},
	}
	if err := store.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	recorder := &rescueRunRecorder{}
	eng := NewEngine(brain.NewEngine(store, "", ""), nil, nil)
	defer eng.Close()
	eng.Runs = recorder
	res, err := eng.ExecuteCode(ctx, ExecRequest{ProjectID: "clock", Code: `return pantheon.rescueRun("` + ch.DisplayID + `", { note: "keep the card small" });`})
	if err != nil {
		t.Fatalf("rescueRun: %v", err)
	}
	if recorder.last == nil {
		t.Fatal("rescueRun did not start a run")
	}
	if res == nil {
		t.Fatal("rescueRun returned nil result")
	}
	resMap, ok := res.Result.(map[string]any)
	runMap, _ := resMap["run"].(map[string]any)
	if !ok || runMap["id"] != "rescue-run" {
		t.Fatalf("rescueRun result = %+v, want started run rescue-run", res.Result)
	}
	req := recorder.last
	if len(req.SeedFiles) != 2 || req.SeedFiles["clock/card.go"] != "package clock\n" {
		t.Fatalf("SeedFiles = %+v, want both modified files", req.SeedFiles)
	}
	if len(req.SeedDeleted) != 1 || req.SeedDeleted[0] != "clock/old.go" {
		t.Fatalf("SeedDeleted = %+v, want the deleted file", req.SeedDeleted)
	}
	if req.ProjectID != "clock" || req.RetryOf != ch.ID || req.Role == "" {
		t.Fatalf("request = %+v, want the Space, the retried change and a role", req)
	}
	for _, want := range []string{"Rescue summary", "go test failed in internal/clock", "clock/card.go", "clock/old.go", "keep the card small", "Add a timer card to the Space."} {
		if !strings.Contains(req.Prompt, want) {
			t.Fatalf("rescue brief %q missing %q", req.Prompt, want)
		}
	}
}

// A worker run mutates only its own branch, so rescueRun must be refused before it reaches the
// run starter.
func TestWorkerRunCannotRescueChanges(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "rescue-worker.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ch := &brain.ForgeChange{
		ID: "chg-broken", SpaceID: "clock", Brief: "Add a timer card.",
		Status: brain.ForgeStatusFailed, StatusReason: "go vet failed", Files: map[string]string{"clock/card.go": "package clock\n"},
	}
	if err := store.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	recorder := &rescueRunRecorder{}
	eng := NewEngine(brain.NewEngine(store, "", ""), nil, nil)
	defer eng.Close()
	eng.Runs = recorder
	_, err = eng.ExecuteCode(ctx, ExecRequest{RunID: "run-1", ProjectID: "clock", Code: `return pantheon.rescueRun("clock#1");`})
	if err == nil {
		t.Fatal("worker run must be refused from calling rescueRun")
	}
	if !strings.Contains(err.Error(), "pantheon.rescueRun") {
		t.Fatalf("refusal must name the helper, got %v", err)
	}
	if recorder.last != nil {
		t.Fatal("worker run reached the run starter")
	}
}
