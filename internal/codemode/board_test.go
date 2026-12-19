package codemode

import (
	"context"
	"encoding/json"
	"path/filepath"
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
