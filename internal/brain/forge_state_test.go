package brain

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func forgeStateTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := OpenStore(t.Context(), DriverSQLite, filepath.Join(dir, "state.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.UpsertProject(t.Context(), &Project{ID: "test-space"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestForgeShortIDCollisionBackfillAndLookup(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	a := &ForgeChange{ID: "first-change", SpaceID: "test-space"}
	b := &ForgeChange{ID: "second-change", SpaceID: "other-space"}
	for _, c := range []*ForgeChange{a, b} {
		if err := s.UpsertForgeChange(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	original := b.ShortID
	if len(original) != 3 || strings.ContainsAny(original, "aeiou0123456789") {
		t.Fatalf("bad short ID %q", original)
	}
	if err := s.execErr(ctx, `UPDATE forge_changes SET short_id='' WHERE id=?`, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.execErr(ctx, `UPDATE forge_changes SET short_id=? WHERE id=?`, original, a.ID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.BackfillForgeShortIDs(ctx); err != nil {
			t.Fatal(err)
		}
		full, err := s.GetForgeChange(ctx, b.ID)
		if err != nil || len(full.ShortID) != 4 || !strings.HasPrefix(full.ShortID, original) {
			t.Fatalf("expected extension of %q, got %+v: %v", original, full, err)
		}
		for _, id := range []string{full.ShortID, b.SpaceID + ":" + full.ShortID} {
			if got, err := s.GetForgeChange(ctx, id); err != nil || got.ID != b.ID {
				t.Fatalf("lookup %q: %+v %v", id, got, err)
			}
		}
		if _, err := s.GetForgeChange(ctx, a.SpaceID+":"+full.ShortID); err == nil {
			t.Fatal("mismatched Space must not resolve")
		}
	}
}

func TestForgeShortIDCanExtendBeyondOneDigest(t *testing.T) {
	s := forgeStateTestStore(t)
	var last string
	err := s.withForgeShortID(t.Context(), "colliding-change", func(candidate string) error {
		if candidate == last || !strings.HasPrefix(candidate, last) || strings.ContainsAny(candidate, "aeiou0123456789") {
			t.Fatalf("bad short ID extension from %q to %q", last, candidate)
		}
		last = candidate
		if len(candidate) < 33 {
			return errors.New("duplicate idx_forge_short_id")
		}
		return nil
	})
	if err != nil || len(last) != 33 {
		t.Fatalf("could not extend short ID: %q %v", last, err)
	}
}

func TestSaveForgeChangeAllowsExplicitUndoButRejectsStaleWrite(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	ch := &ForgeChange{ID: "undo-change", SpaceID: "test-space", Status: ForgeStatusReady}
	if err := s.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	ch.Status = ForgeStatusLanded
	if err := s.SaveForgeChange(ctx, ch, ForgeStatusReady); err != nil {
		t.Fatal(err)
	}
	ch.Status = ForgeStatusReady
	if err := s.UpsertForgeChange(ctx, ch); !errors.Is(err, ErrStateChanged) {
		t.Fatalf("unguarded write to landed change: %v", err)
	}
	if err := s.SaveForgeChange(ctx, ch, ForgeStatusLanded); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetForgeChange(ctx, ch.ID); err != nil || got.Status != ForgeStatusReady {
		t.Fatalf("undo did not persist: %+v %v", got, err)
	}
}

func TestCancelRunRejectsLateStoreWritesAndResolvesLinkedTasks(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	run := &Run{ID: "cancel-run", ProjectID: "test-space", Status: "succeeded"}
	ch := &ForgeChange{ID: "cancel-change", RunID: run.ID, SpaceID: run.ProjectID, Status: ForgeStatusForging, Gate: &ForgeGate{TaskID: "direct"}}
	if err := s.UpsertRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	for _, status := range []TaskStatus{TaskStatusWaitingHuman, TaskStatusBlocked} {
		if err := s.CreateTask(ctx, &Task{ID: string(status), ProjectID: run.ProjectID, Status: status, Kind: TaskKindHumanGate, Card: &InboxCard{RunID: run.ID}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateTask(ctx, &Task{ID: "direct", ProjectID: run.ProjectID, Status: TaskStatusWaitingHuman, Kind: TaskKindHumanGate, Card: &InboxCard{}}); err != nil {
		t.Fatal(err)
	}
	for _, st := range []*RunStep{
		{RunID: run.ID, Seq: 1, Status: "done", FinishedAt: new(time.Time)},
		{RunID: run.ID, Seq: 2, Status: "running", Detail: "Tool arguments"},
		{RunID: run.ID, Seq: 3, Status: "running"},
	} {
		if err := s.UpsertRunStep(ctx, st); err != nil {
			t.Fatal(err)
		}
	}
	cancelled, err := s.CancelRun(ctx, run.ID, "The request was superseded\nby you. Additional context.")
	if err != nil || cancelled.Status != "cancelled" || cancelled.StatusReason != "The request was superseded by you." || cancelled.StatusActor != "user" || cancelled.StatusChangedAt == nil {
		t.Fatalf("cancel: %+v %v", cancelled, err)
	}
	run.Status = "succeeded"
	ch.Status = ForgeStatusGate
	for _, err := range []error{
		s.UpsertRun(ctx, run), s.UpsertForgeChange(ctx, ch), s.UpsertRunStep(ctx, &RunStep{RunID: run.ID, Seq: 2}),
		s.CreateForgeDecisionTask(ctx, ch.ID, &Task{ID: "late", ProjectID: ch.SpaceID, Status: TaskStatusWaitingHuman, Kind: TaskKindHumanGate}),
	} {
		if !errors.Is(err, ErrStateChanged) {
			t.Fatalf("accepted late state write: %v", err)
		}
	}
	steps, err := s.ListRunSteps(ctx, run.ID)
	if err != nil || len(steps) != 3 || steps[0].Status != "done" || steps[1].Detail != "Tool arguments" {
		t.Fatalf("unexpected steps after cancellation: %+v %v", steps, err)
	}
	for _, st := range steps[1:] {
		if st.Status != "cancelled" || st.FinishedAt == nil || !st.FinishedAt.Equal(*cancelled.FinishedAt) {
			t.Fatalf("open step was not closed: %+v", st)
		}
	}
	if _, err := s.RestoreForgeChange(ctx, ch.ID); !errors.Is(err, ErrStateChanged) {
		t.Fatalf("restored cancelled change: %v", err)
	}
	ch, _ = s.GetForgeChange(ctx, ch.ID)
	if ch.Status != ForgeStatusAbandoned || ch.PrevStatus != ForgeStatusForging || ch.StatusReason != cancelled.StatusReason {
		t.Fatalf("unexpected abandoned change %+v", ch)
	}
	for _, id := range []string{"waiting_human", "blocked", "direct"} {
		task, err := s.GetTask(ctx, id)
		if err != nil || task.Status != TaskStatusDone || task.Card.ChosenOption != "cancelled" {
			t.Fatalf("unresolved task %+v: %v", task, err)
		}
	}
}

func TestUpsertRunStepReusesExistingSequenceDuringReplay(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	run := &Run{ID: "replay", ProjectID: "test-space", Status: "running"}
	if err := s.UpsertRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for _, st := range []*RunStep{
		{ID: "legacy-step", RunID: run.ID, Seq: 1, Phase: "generate", Attempt: 1, Status: "running"},
		{ID: run.ID + ":1", RunID: run.ID, Seq: 1, Phase: "generate", Attempt: 1, Status: "done"},
	} {
		if err := s.UpsertRunStep(ctx, st); err != nil {
			t.Fatal(err)
		}
	}
	steps, err := s.ListRunSteps(ctx, run.ID)
	if err != nil || len(steps) != 1 || steps[0].ID != "legacy-step" || steps[0].Status != "done" {
		t.Fatalf("duplicate replay step: %+v %v", steps, err)
	}
	got, err := s.GetRun(ctx, run.ID)
	if err != nil || got.Steps != len(steps) {
		t.Fatalf("inconsistent run count: %+v %v", got, err)
	}
}

func TestTerminalStatusMetadataIsSavedWithRunAndChange(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	run := &Run{ID: "failed-run", ProjectID: "test-space", Status: "failed", StatusReason: "The model returned no files. Verification was skipped."}
	if err := s.UpsertRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun(ctx, run.ID)
	if err != nil || got.StatusReason != "The model returned no files." || got.StatusActor != "system" || got.StatusChangedAt == nil {
		t.Fatalf("failed run without status metadata: %+v %v", got, err)
	}
	for _, status := range []ForgeChangeStatus{ForgeStatusFailed, ForgeStatusAbandoned, ForgeStatusDeclined} {
		ch := &ForgeChange{ID: string(status), SpaceID: run.ProjectID, Status: status}
		if err := s.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetForgeChange(ctx, ch.ID)
		if err != nil || got.StatusReason != "The change was "+string(status)+"." || got.StatusActor != "system" || got.StatusChangedAt == nil {
			t.Fatalf("change without status metadata: %+v %v", got, err)
		}
	}
}

func TestReconcileForgeTasksClosesOnlyGhosts(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	table := []struct {
		id, run  string
		change   ForgeChangeStatus
		wantOpen bool
	}{
		{"gate", "failed", ForgeStatusGate, true},
		{"conflict", "failed", ForgeStatusConflict, true},
		{"ready", "succeeded", ForgeStatusReady, true},
		{"landed", "succeeded", ForgeStatusLanded, false},
		{"declined", "failed", ForgeStatusDeclined, false},
		{"abandoned", "failed", ForgeStatusAbandoned, false},
		{"superseded", "failed", ForgeStatusFailed, false},
		{"cancelled", "cancelled", "", false},
		{"timeout", "timed_out", "", false},
		{"succeeded", "succeeded", "", true},
		{"failed", "failed", "", true},
		{"orphan", "", "", true},
		{"cancelled-ready", "cancelled", ForgeStatusReady, false},
	}
	wantClosed := 0
	for _, tc := range table {
		runID := "run-" + tc.id
		if tc.run != "" {
			status := tc.run
			if tc.id == "cancelled-ready" {
				status = "running"
			}
			if err := s.UpsertRun(ctx, &Run{ID: runID, ProjectID: "test-space", Status: status}); err != nil {
				t.Fatal(err)
			}
		}
		var gate *ForgeGate
		taskRunID := runID
		if tc.id == "gate" || tc.id == "declined" {
			gate, taskRunID = &ForgeGate{TaskID: tc.id}, ""
		}
		if tc.change != "" {
			if err := s.UpsertForgeChange(ctx, &ForgeChange{ID: "change-" + tc.id, RunID: runID, SpaceID: "test-space", Status: tc.change, Gate: gate}); err != nil {
				t.Fatal(err)
			}
		}
		if tc.id == "cancelled-ready" {
			if err := s.execErr(ctx, `UPDATE runs SET status='cancelled' WHERE id=?`, runID); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.CreateTask(ctx, &Task{ID: tc.id, ProjectID: "test-space", Status: TaskStatusWaitingHuman, Kind: TaskKindHumanGate, ClaimedByRunID: taskRunID, Card: &InboxCard{RunID: taskRunID}}); err != nil {
			t.Fatal(err)
		}
		if !tc.wantOpen {
			wantClosed++
		}
	}
	for _, kind := range []TaskKind{TaskKindSpark, TaskKindMaintenance, TaskKindHumanGate} {
		id := "standalone-" + string(kind)
		if err := s.CreateTask(ctx, &Task{ID: id, ProjectID: "test-space", Status: TaskStatusWaitingHuman, Kind: kind, Card: &InboxCard{RunID: "run-landed"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateTask(ctx, &Task{ID: "legacy-review", ProjectID: "test-space", Status: TaskStatusBlocked, Kind: TaskKindHumanGate, Card: &InboxCard{
		RunID: "run-landed", Options: []CardOption{{Label: "Approve & Ship"}, {Label: "Request Changes"}, {Label: "Park Project"}},
	}}); err != nil {
		t.Fatal(err)
	}
	wantClosed++
	if err := s.CreateTask(ctx, &Task{ID: "unlinked", ProjectID: "test-space", Status: TaskStatusWaitingHuman, Kind: TaskKindHumanGate}); err != nil {
		t.Fatal(err)
	}
	if closed, err := s.ReconcileForgeTasks(ctx, nil); err != nil || closed != wantClosed {
		t.Fatalf("closed %d want %d: %v", closed, wantClosed, err)
	}
	if closed, err := s.ReconcileForgeTasks(ctx, nil); err != nil || closed != 0 {
		t.Fatalf("reconcile not idempotent: %d %v", closed, err)
	}
	for _, id := range []string{"standalone-human_gate", "standalone-spark", "standalone-maintenance", "unlinked"} {
		task, err := s.GetTask(ctx, id)
		if err != nil || task.Status != TaskStatusWaitingHuman {
			t.Errorf("unrelated task %s changed: %+v %v", id, task, err)
		}
	}
	legacy, err := s.GetTask(ctx, "legacy-review")
	if err != nil || legacy.Status != TaskStatusDone || legacy.Card.DecisionNotes != "The linked change is landed." {
		t.Errorf("legacy review was not closed: %+v %v", legacy, err)
	}
	for _, tc := range table {
		task, err := s.GetTask(ctx, tc.id)
		if err != nil || (task.Status == TaskStatusWaitingHuman) != tc.wantOpen {
			t.Errorf("unexpected state for %s: %+v %v", tc.id, task, err)
		}
	}
}

func TestForgeShortIDIsFilledOnTheNextWriteAndByTheBackfill(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	ch := &ForgeChange{ID: "rolled-change", SpaceID: "test-space", Status: ForgeStatusForging}
	if err := s.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	if ch.ShortID == "" {
		t.Fatal("the change got no short id")
	}
	// An older replica writes the row without a short id.
	if err := s.execErr(ctx, `UPDATE forge_changes SET short_id='' WHERE id=?`, ch.ID); err != nil {
		t.Fatal(err)
	}
	ch.Title = "Updated by the new replica"
	if err := s.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetForgeChange(ctx, ch.ID)
	if err != nil || got.ShortID == "" {
		t.Fatalf("the next write did not fill the short id: %+v %v", got, err)
	}
	if got.Title != ch.Title {
		t.Fatalf("the write did not land: %+v", got)
	}
	// A row nobody writes again is filled by the periodic backfill.
	if err := s.execErr(ctx, `UPDATE forge_changes SET short_id='' WHERE id=?`, ch.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.BackfillForgeShortIDs(ctx); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetForgeChange(ctx, ch.ID)
	if err != nil || got.ShortID == "" {
		t.Fatalf("the backfill did not fill the short id: %+v %v", got, err)
	}
	if _, err := s.GetForgeChange(ctx, ch.SpaceID+":"+got.ShortID); err != nil {
		t.Fatalf("the filled short id does not resolve: %v", err)
	}
}
