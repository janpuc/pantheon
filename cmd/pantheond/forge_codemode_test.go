package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/workflow"
)

func TestCodeModeCancelRunAndReadSpaceGit(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "state.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	b := brain.NewEngine(store, "", "")
	fm := forge.NewManager(store, filepath.Join(dir, "repos"), "", nil)
	cm := codemode.NewEngine(b, nil, nil)
	defer cm.Close()
	cm.Forge = &forgeCodeModeAdapter{Manager: fm}
	cm.Runs = &workflowRunStarter{wf: workflow.NewManager(workflow.Manager{Brain: b, Forge: fm})}
	if err := store.UpsertProject(ctx, &brain.Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	run := &brain.Run{ID: "run-1", ProjectID: "demo", Status: "running"}
	if err := store.UpsertRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	live := &brain.ForgeChange{ID: "live", SpaceID: "demo", RunID: run.ID}
	ready := &brain.ForgeChange{ID: "ready", SpaceID: "demo", Status: brain.ForgeStatusReady, Title: "Add the sample text file", Files: map[string]string{"sample.txt": "A small example\n"}}
	for _, ch := range []*brain.ForgeChange{live, ready} {
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
	}
	result, err := cm.ExecuteCode(ctx, codemode.ExecRequest{ProjectID: "demo", Code: `
const landed = pantheon.landChange("#2");
const cancelled = pantheon.cancelRun("run-1", "Stopped in chat");
const log = pantheon.gitLog("demo", 1);
const show = pantheon.gitShow("demo", "main");
const file = pantheon.gitRead("demo", "sample.txt");
const undone = pantheon.undoChange("demo#2");
return { status: cancelled.status, reason: cancelled.status_reason, log, show, file, commit: landed.change.commit_id, undone: undone.status };
`})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := result.Result.(map[string]any)
	if !ok || got["status"] != "cancelled" || got["reason"] != "Stopped in chat." || got["file"] != "A small example\n" || got["log"] != got["commit"].(string)+"\t"+ready.Title+"\n" || got["undone"] != "ready" || !strings.Contains(got["show"].(string), "+A small example") {
		t.Fatalf("bad code mode results: %+v", result)
	}
	if change, err := store.GetForgeChange(ctx, live.ID); err != nil || change.Status != brain.ForgeStatusAbandoned {
		t.Fatalf("cancel did not abandon change: %+v %v", change, err)
	}
}

func TestCodeModeLandChangeCannotLandRSIProtectedPath(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "state.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	b := brain.NewEngine(store, "", "")
	fm := forge.NewManager(store, filepath.Join(dir, "repos"), "", nil)
	cm := codemode.NewEngine(b, nil, nil)
	defer cm.Close()
	cm.Forge = &forgeCodeModeAdapter{Manager: fm}
	if err := store.UpsertProject(ctx, &brain.Project{ID: "pantheon", Name: "Pantheon"}); err != nil {
		t.Fatal(err)
	}
	protected := &brain.ForgeChange{
		ID: "protected-ready", SpaceID: "pantheon", Status: brain.ForgeStatusReady,
		Title: "Protected edit", Files: map[string]string{"internal/router/guard.go": "package router\n"},
	}
	if err := store.UpsertForgeChange(ctx, protected); err != nil {
		t.Fatal(err)
	}
	_, err = cm.ExecuteCode(ctx, codemode.ExecRequest{ProjectID: "pantheon", Code: `return pantheon.landChange("protected-ready")`})
	if err == nil || !strings.Contains(err.Error(), "RSI protected path lock") {
		t.Fatalf("agent Code Mode landed protected path: %v", err)
	}
	stored, err := store.GetForgeChange(ctx, protected.ID)
	if err != nil || stored.Status != brain.ForgeStatusFailed {
		t.Fatalf("denied Code Mode change status = %+v, %v", stored, err)
	}
}
