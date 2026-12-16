package brain

import (
	"testing"
	"time"
)

func TestInboxOpenCountCountsEveryOpenCard(t *testing.T) {
	s := spaceTestStore(t)
	ctx := t.Context()
	if err := s.UpsertProject(ctx, &Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	live := &Run{ID: "run-live", ProjectID: "demo", Status: "running"}
	if err := s.UpsertRun(ctx, live); err != nil {
		t.Fatal(err)
	}
	finishedAt := time.Now().UTC()
	finished := &Run{ID: "run-done", ProjectID: "demo", Status: "succeeded", FinishedAt: &finishedAt}
	if err := s.UpsertRun(ctx, finished); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertForgeChange(ctx, &ForgeChange{ID: "change-live", RunID: "run-live", SpaceID: "demo", Status: ForgeStatusGate}); err != nil {
		t.Fatal(err)
	}
	cards := []struct {
		id, runID string
		status    TaskStatus
	}{
		{"card-live", "run-live", TaskStatusWaitingHuman},
		{"card-done", "run-done", TaskStatusWaitingHuman},
		{"card-orphan", "", TaskStatusWaitingHuman},
		{"card-resolved", "run-live", TaskStatusDone},
	}
	for _, c := range cards {
		task := &Task{ID: c.id, ProjectID: "demo", Status: c.status, Card: &InboxCard{Summary: c.id, RunID: c.runID}}
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	count, err := s.InboxOpenCount(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("inbox count = %d, want 3", count)
	}
}

func TestAttentionCountersAndSpaceCountsAreIndependent(t *testing.T) {
	s := spaceTestStore(t)
	ctx := t.Context()
	if err := s.UpsertProject(ctx, &Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRun(ctx, &Run{ID: "run-live", ProjectID: "demo", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertForgeChange(ctx, &ForgeChange{ID: "change-1", RunID: "run-live", SpaceID: "demo", Status: ForgeStatusReady, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	counters, err := s.AttentionCounters(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if counters.Ready.Count != 1 || counters.Ready.ID != "change-1" || counters.Ready.SpaceID != "demo" {
		t.Fatalf("attention counters: %+v", counters)
	}
	projects, activeRuns, err := s.SpaceCounts(ctx)
	if err != nil || projects != 1 || activeRuns != 1 {
		t.Fatalf("space counts = %d, %d (%v)", projects, activeRuns, err)
	}
}
