package brain

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRecordForgeChangeLessonRulesAndWithdrawal(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	files := map[string]string{
		"internal/usage/store.go": "package usage",
		"internal/usage/more.go":  "package usage",
		"web/src/App.tsx":         "export {}",
	}
	discarded := &ForgeChange{
		ID: "chg-discarded", SpaceID: "test-space", Title: "Add usage\nlimit\tguard",
		Status: ForgeStatusAbandoned, StatusActor: "user", Files: files, Brief: "add guard",
	}
	if err := s.UpsertForgeChange(ctx, discarded); err != nil {
		t.Fatal(err)
	}
	lessons, err := s.ListLessons(ctx, "test-space")
	if err != nil || len(lessons) != 1 {
		t.Fatalf("discard did not create one lesson: %+v %v", lessons, err)
	}
	negative := lessons[0]
	if negative.Kind != LessonKindNegative || negative.Status != LessonStatusCandidate || negative.Support != 1 || negative.EvidenceCount != 1 {
		t.Fatalf("unexpected negative lesson: %+v", negative)
	}
	if negative.Cue != "space:test-space internal/usage web/src" {
		t.Fatalf("cue = %q", negative.Cue)
	}
	if !strings.Contains(negative.Action, "Add usage limit guard") || !strings.HasSuffix(negative.Action, "(prior discarded)") {
		t.Fatalf("negative action = %q", negative.Action)
	}

	repeated := &ForgeChange{
		ID: "chg-discarded-2", SpaceID: "test-space", Title: "Add usage limit guard",
		Status: ForgeStatusDeclined, StatusActor: "user", Files: files, Brief: "add guard",
	}
	if err := s.UpsertForgeChange(ctx, repeated); err != nil {
		t.Fatal(err)
	}
	lessons, _ = s.ListLessons(ctx, "test-space")
	if len(lessons) != 1 || lessons[0].Support != 2 || lessons[0].EvidenceCount != 2 {
		t.Fatalf("repeated discard did not dedupe and raise support: %+v", lessons)
	}

	landed := &ForgeChange{
		ID: "chg-landed", SpaceID: "test-space", Title: "Add usage limit guard",
		Status: ForgeStatusLanded, Files: files, Brief: "add guard",
	}
	if err := s.UpsertForgeChange(ctx, landed); err != nil {
		t.Fatal(err)
	}
	lessons, _ = s.ListLessons(ctx, "test-space")
	var positive, retiredNegative *Lesson
	for i := range lessons {
		switch lessons[i].Kind {
		case LessonKindPositive:
			positive = &lessons[i]
		case LessonKindNegative:
			retiredNegative = &lessons[i]
		}
	}
	if positive == nil || positive.Action != "Landed: Add usage limit guard" || positive.Support != 1 {
		t.Fatalf("landing did not admit positive lesson: %+v", positive)
	}
	if retiredNegative == nil || retiredNegative.Status != LessonStatusRetired || retiredNegative.Support != 0 || retiredNegative.EvidenceCount != 0 {
		t.Fatalf("equal-dedupe landing did not retire negative lesson: %+v", retiredNegative)
	}
	evidence, err := s.ListLessonEvidence(ctx, retiredNegative.ID)
	if err != nil || len(evidence) != 2 {
		t.Fatalf("negative evidence rows = %+v %v", evidence, err)
	}
	for _, ev := range evidence {
		if ev.WithdrawnAt == nil {
			t.Fatalf("negative evidence was not withdrawn: %+v", ev)
		}
	}
}

func TestRecordRunLessonTurnLimitCaution(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	run := &Run{ID: "run-turns", ProjectID: "test-space", Status: "running", Brief: strings.Repeat("long brief ", 20), StartedAt: time.Now().UTC()}
	if err := s.UpsertRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for seq := 1; seq <= 3; seq++ {
		if err := s.UpsertRunStep(ctx, &RunStep{RunID: run.ID, ProjectID: run.ProjectID, Seq: seq, StepName: "agent_turn_1", Phase: "generate", Status: "done"}); err != nil {
			t.Fatal(err)
		}
	}
	verdict := &RunVerdict{Success: false, Summary: "Stopped at the 3-turn limit.", BudgetHit: "turns"}
	now := time.Now().UTC()
	if err := s.FinalizeRun(ctx, &Run{ID: run.ID, ProjectID: run.ProjectID, Role: "code", Model: "test/model", Status: "failed", Verdict: verdict, FinishedAt: &now, StatusChangedAt: &now}); err != nil {
		t.Fatal(err)
	}
	lessons, err := s.ListLessons(ctx, "test-space")
	if err != nil || len(lessons) != 1 {
		t.Fatalf("turn limit did not create caution: %+v %v", lessons, err)
	}
	caution := lessons[0]
	if caution.Kind != LessonKindCaution || caution.Cue != "space:test-space "+LessonLine(run.Brief, 80) || caution.Action != "A run on this kind of work hit the turn limit after 3 turns, plan smaller steps" {
		t.Fatalf("unexpected caution lesson: %+v", caution)
	}
	if utf8.RuneCountInString(caution.Action) > 320 {
		t.Fatalf("action exceeds cap: %d", utf8.RuneCountInString(caution.Action))
	}

	emptyBrief := &Run{ID: "run-empty-brief", ProjectID: "test-space", Status: "running", Brief: "  \n\t", StartedAt: time.Now().UTC()}
	if err := s.UpsertRun(ctx, emptyBrief); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRunStep(ctx, &RunStep{RunID: emptyBrief.ID, ProjectID: emptyBrief.ProjectID, Seq: 1, StepName: "agent_turn_1", Phase: "generate", Status: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinalizeRun(ctx, &Run{ID: emptyBrief.ID, ProjectID: emptyBrief.ProjectID, Status: "failed", Verdict: &RunVerdict{BudgetHit: "turns"}, FinishedAt: &now, StatusChangedAt: &now}); err != nil {
		t.Fatal(err)
	}
	lessons, _ = s.ListLessons(ctx, "test-space")
	if len(lessons) != 1 {
		t.Fatalf("caution with no cue should not be admitted: %+v", lessons)
	}
}

func TestLessonActionCapPreservesNegativeSuffix(t *testing.T) {
	long := strings.Repeat("word ", 120)
	action := negativeLessonAction(long)
	if utf8.RuneCountInString(action) > 320 || !strings.HasSuffix(action, "(prior discarded)") {
		t.Fatalf("negative action cap/suffix = %d %q", utf8.RuneCountInString(action), action)
	}
	if action != LessonLine(action, 0) || strings.ContainsAny(action, "\n\r\t") {
		t.Fatalf("action was not flattened: %q", action)
	}
}

func TestAgentOrSystemDiscardRecordsNoNegativeLesson(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	for i, actor := range []string{"agent", "system", ""} {
		ch := &ForgeChange{
			ID: "chg-auto-" + string(rune('a'+i)), SpaceID: "auto-space", Title: "Agent stopped change",
			Status: ForgeStatusAbandoned, StatusActor: actor, Files: map[string]string{"internal/x/x.go": "package x"},
		}
		if err := s.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
	}
	lessons, err := s.ListLessons(ctx, "auto-space")
	if err != nil || len(lessons) != 0 {
		t.Fatalf("non-human discards created lessons: %+v %v", lessons, err)
	}
}
