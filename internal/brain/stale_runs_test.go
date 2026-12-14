package brain

import (
	"context"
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
