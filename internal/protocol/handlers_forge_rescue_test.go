package protocol

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/workflow"
)

func TestRescueForgeChangeEndpointSeedsFilesAndRejectsLanded(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx, store := t.Context(), srv.Brain.Store
	if err := store.UpsertProject(ctx, &brain.Project{ID: "demo", Name: "Demo"}); err != nil {
		t.Fatal(err)
	}
	var captured workflow.RunInput
	srv.Workflows = workflow.NewManager(workflow.Manager{
		Brain:       srv.Brain,
		Forge:       srv.Forge,
		Router:      router.New(store, "test/code-model"),
		RunExecutor: func(in workflow.RunInput) { captured = in },
	})

	landed := &brain.ForgeChange{ID: "chg-landed", SpaceID: "demo", Status: brain.ForgeStatusLanded, Title: "Done", Brief: "done"}
	failed := &brain.ForgeChange{
		ID: "chg-failed", SpaceID: "demo", Status: brain.ForgeStatusFailed,
		Title: "Fix rescue", Brief: "Wire the rescue handler.", StatusReason: "go test failed",
		Files:        map[string]string{"internal/demo/a.go": "package demo\n"},
		DeletedFiles: []string{"internal/demo/old.go"},
	}
	for _, ch := range []*brain.ForgeChange{landed, failed} {
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
	}

	if w := forgeRequest(h, http.MethodPost, "/api/v1/forge/changes/"+landed.ID+"/rescue", `{}`); w.Code != http.StatusConflict {
		t.Fatalf("expected 409 for landed change, got %d body=%s", w.Code, w.Body)
	}

	w := forgeRequest(h, http.MethodPost, "/api/v1/forge/changes/"+failed.ID+"/rescue", `{"note":"fix the failing assertion"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("rescue failed: status=%d body=%s", w.Code, w.Body)
	}
	var resp struct {
		Run    brain.Run         `json:"run"`
		Change brain.ForgeChange `json:"change"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode rescue response: %v", err)
	}
	if resp.Run.ID == "" || resp.Change.RetryOf != failed.ID {
		t.Fatalf("unexpected rescue response: %+v", resp)
	}
	for _, want := range []string{"Rescue summary", "go test failed", "internal/demo/a.go", "internal/demo/old.go", "fix the failing assertion", "Wire the rescue handler."} {
		if !strings.Contains(captured.Brief, want) {
			t.Fatalf("rescued run brief %q missing %q", captured.Brief, want)
		}
	}
	if captured.SeedFiles["internal/demo/a.go"] != "package demo\n" || len(captured.SeedDeleted) != 1 || captured.SeedDeleted[0] != "internal/demo/old.go" {
		t.Fatalf("unexpected seeded input: files=%+v deleted=%+v", captured.SeedFiles, captured.SeedDeleted)
	}
}

// TestRescueForgeChangeResolvesFreshBudget guards the budget the retried run starts with.
// A failed auto run records the bundle-attempt budget of three steps, so copying it into the
// rescue input made every rescued agent stop at "the agent's 3-turn limit".
func TestRescueForgeChangeResolvesFreshBudget(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx, store := t.Context(), srv.Brain.Store
	if err := store.UpsertProject(ctx, &brain.Project{ID: "demo", Name: "Demo"}); err != nil {
		t.Fatal(err)
	}
	var captured workflow.RunInput
	srv.Workflows = workflow.NewManager(workflow.Manager{
		Brain:       srv.Brain,
		Forge:       srv.Forge,
		Router:      router.New(store, "test/code-model"),
		RunExecutor: func(in workflow.RunInput) { captured = in },
	})

	prior := &brain.Run{
		ID: "run-auto-3", ProjectID: "demo", Status: "failed", Mode: "auto", Brief: "Fix the failing check.",
		Budget:    brain.RunBudget{MaxSteps: 3, MaxWallSec: 600},
		StartedAt: time.Now().UTC(),
	}
	if err := store.ReserveQueuedRun(ctx, prior); err != nil {
		t.Fatal(err)
	}
	failed := &brain.ForgeChange{
		ID: "chg-auto", SpaceID: "demo", Status: brain.ForgeStatusFailed, RunID: prior.ID,
		Title: "Auto rescue", Brief: "Fix the failing check.", StatusReason: "agent step limit reached",
	}
	if err := store.UpsertForgeChange(ctx, failed); err != nil {
		t.Fatal(err)
	}

	w := forgeRequest(h, http.MethodPost, "/api/v1/forge/changes/"+failed.ID+"/rescue", `{}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("rescue failed: status=%d body=%s", w.Code, w.Body)
	}
	if captured.AutoAgentBudget == nil {
		t.Fatalf("rescued auto run has no agent budget: %+v", captured)
	}
	if got := captured.AutoAgentBudget.MaxSteps; got < 60 {
		t.Fatalf("rescued agent budget kept the bundle step limit: MaxSteps=%d", got)
	}
	if got := captured.AutoAgentBudget.MaxSteps; got != 200 {
		t.Fatalf("rescued agent budget should resolve the agent turn default, got MaxSteps=%d", got)
	}
	if got := captured.Budget.MaxSteps; got != 3 {
		t.Fatalf("auto run budget should still resolve the bundle attempt default, got MaxSteps=%d", got)
	}
}
