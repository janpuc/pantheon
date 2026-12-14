package brain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCancelAndReconcileStaleRuns(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "runs.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	oldTime := time.Now().UTC().Add(-2 * time.Hour)
	if err := store.UpsertRun(ctx, &Run{
		ID:        "run-stale-1",
		ProjectID: "demo",
		Status:    "running",
		StartedAt: oldTime,
	}); err != nil {
		t.Fatalf("UpsertRun stale: %v", err)
	}
	if err := store.UpsertRun(ctx, &Run{
		ID:        "run-active-2",
		ProjectID: "demo",
		Status:    "running",
		StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertRun active: %v", err)
	}

	n, err := store.ReconcileStaleRuns(ctx, 20*time.Minute)
	if err != nil {
		t.Fatalf("ReconcileStaleRuns: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected 1 stale run reconciled, got %d", n)
	}
	stale, err := store.GetRun(ctx, "run-stale-1")
	if err != nil || stale.Status != "timed_out" || stale.FinishedAt == nil {
		t.Fatalf("expected timed_out with finished_at, got err=%v run=%+v", err, stale)
	}

	cancelled, err := store.CancelRun(ctx, "run-active-2", "operator cancel test")
	if err != nil || cancelled.Status != "cancelled" || cancelled.FinishedAt == nil {
		t.Fatalf("CancelRun failed: err=%v run=%+v", err, cancelled)
	}
	runs, err := store.ListRuns(ctx, "", 20)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	for _, r := range runs {
		if r.Status == "running" || r.Status == "queued" {
			t.Fatalf("expected 0 active runs, found %+v", r)
		}
	}
}

func TestDeleteProjectTransactional(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "del.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	if err := store.UpsertProject(ctx, &Project{ID: "ephemeral", Name: "Ephemeral", Stage: StageShipping}); err != nil {
		t.Fatalf("UpsertProject ephemeral: %v", err)
	}
	if err := store.UpsertProject(ctx, &Project{ID: "keeper", Name: "Keeper", Stage: StageShipping}); err != nil {
		t.Fatalf("UpsertProject keeper: %v", err)
	}
	if err := store.CreateTask(ctx, &Task{ID: "t1", ProjectID: "ephemeral", Title: "task 1", Status: "waiting_human"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := store.UpsertRun(ctx, &Run{ID: "r1", ProjectID: "ephemeral", Status: "succeeded"}); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	art, err := store.SaveArtifact(ctx, "r1", "application/json", []byte(`{"ok":true}`))
	if err != nil {
		t.Fatalf("SaveArtifact: %v", err)
	}
	if err := store.AppendEvent(ctx, &Event{SessionID: "s1", ProjectID: "ephemeral", Kind: "chat", Payload: json.RawMessage(`{"m":"hi"}`)}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if err := store.CreateClaim(ctx, &Claim{Scope: "project:ephemeral", Layer: LayerDecision, Statement: "temp claim", Confidence: 0.9}); err != nil {
		t.Fatalf("InsertClaim: %v", err)
	}
	if err := store.CreateEvaluation(ctx, &Evaluation{ProjectID: "ephemeral", HumanWinner: "a"}); err != nil {
		t.Fatalf("CreateEvaluation: %v", err)
	}

	if err := store.DeleteProject(ctx, "ephemeral"); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if _, err := store.GetProject(ctx, "ephemeral"); err == nil {
		t.Fatalf("expected ephemeral project to be deleted")
	}
	if _, err := store.GetProject(ctx, "keeper"); err != nil {
		t.Fatalf("expected keeper project to remain: %v", err)
	}
	if tasks, _ := store.ListTasks(ctx, "ephemeral", ""); len(tasks) != 0 {
		t.Fatalf("expected 0 tasks left, got %d", len(tasks))
	}
	if runs, _ := store.ListRuns(ctx, "ephemeral", 10); len(runs) != 0 {
		t.Fatalf("expected 0 runs left, got %d", len(runs))
	}
	if claims, _ := store.ListClaims(ctx, "project:ephemeral", false); len(claims) != 0 {
		t.Fatalf("expected 0 claims left, got %d", len(claims))
	}
	if _, err := os.Stat(art.StoragePath); !os.IsNotExist(err) {
		t.Fatalf("expected artifact blob %s to be deleted", art.StoragePath)
	}
	if err := store.DeleteProject(ctx, "does-not-exist"); err == nil {
		t.Fatalf("expected error deleting missing project")
	}
}
