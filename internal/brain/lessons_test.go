package brain

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestAdmitLessonGateDedupeAndSupport(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	base := &Lesson{SpaceID: "test-space", Kind: LessonKindPositive, Cue: "space:test-space internal/brain", Action: "Landed: Add lessons"}
	for _, tc := range []struct {
		name string
		mut  func(*Lesson, *LessonEvidence)
	}{
		{"empty cue", func(l *Lesson, _ *LessonEvidence) { l.Cue = " \n\t" }},
		{"empty action", func(l *Lesson, _ *LessonEvidence) { l.Action = "" }},
		{"empty evidence kind", func(_ *Lesson, e *LessonEvidence) { e.SourceKind = "" }},
		{"empty evidence id", func(_ *Lesson, e *LessonEvidence) { e.SourceID = " " }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := *base
			ev := &LessonEvidence{SourceKind: LessonSourceForgeChange, SourceID: "chg-1", Detail: "landed"}
			tc.mut(&l, ev)
			if _, err := s.AdmitLesson(ctx, &l, ev); !errors.Is(err, ErrLessonInvalid) {
				t.Fatalf("AdmitLesson error = %v, want ErrLessonInvalid", err)
			}
		})
	}

	first := *base
	ev1 := &LessonEvidence{SourceKind: LessonSourceForgeChange, SourceID: "chg-1", Detail: " land\ned "}
	saved, err := s.AdmitLesson(ctx, &first, ev1)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != LessonStatusCandidate || saved.Support != 1 || saved.EvidenceCount != 1 || saved.ID == "" {
		t.Fatalf("unexpected first admission: %+v", saved)
	}
	repeat := *base
	repeat.ID = "ignored-new-id"
	if again, err := s.AdmitLesson(ctx, &repeat, &LessonEvidence{SourceKind: LessonSourceForgeChange, SourceID: "chg-1", Detail: "repeat"}); err != nil || again.ID != saved.ID || again.Support != 1 || again.EvidenceCount != 1 {
		t.Fatalf("repeat evidence changed support or identity: %+v %v", again, err)
	}
	second := *base
	if raised, err := s.AdmitLesson(ctx, &second, &LessonEvidence{SourceKind: LessonSourceForgeChange, SourceID: "chg-2", Detail: "second"}); err != nil || raised.ID != saved.ID || raised.Support != 2 || raised.EvidenceCount != 2 {
		t.Fatalf("new evidence did not raise support: %+v %v", raised, err)
	}
	otherSpace := *base
	otherSpace.SpaceID = "other-space"
	if other, err := s.AdmitLesson(ctx, &otherSpace, &LessonEvidence{SourceKind: LessonSourceForgeChange, SourceID: "chg-2"}); err != nil || other.ID == saved.ID {
		t.Fatalf("dedupe crossed Space boundary: %+v %v", other, err)
	}
	list, err := s.ListLessons(ctx, "test-space")
	if err != nil || len(list) != 1 || list[0].EvidenceCount != 2 || list[0].Support != 2 {
		t.Fatalf("ListLessons = %+v %v", list, err)
	}
}

func TestWithdrawLessonEvidenceRetiresAtZeroLive(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	l := &Lesson{SpaceID: "test-space", Kind: LessonKindNegative, Cue: "space:test-space docs", Action: "Do not re-propose without new evidence: Drop API (prior discarded)"}
	saved, err := s.AdmitLesson(ctx, l, &LessonEvidence{SourceKind: LessonSourceForgeChange, SourceID: "chg-1"})
	if err != nil {
		t.Fatal(err)
	}
	second := *l
	if _, err := s.AdmitLesson(ctx, &second, &LessonEvidence{SourceKind: LessonSourceForgeChange, SourceID: "chg-2"}); err != nil {
		t.Fatal(err)
	}
	if err := s.WithdrawLessonEvidence(ctx, saved.ID, LessonSourceForgeChange, "chg-1"); err != nil {
		t.Fatal(err)
	}
	mid, err := s.GetLesson(ctx, saved.ID)
	if err != nil || mid.Status != LessonStatusCandidate || mid.Support != 1 || mid.EvidenceCount != 1 {
		t.Fatalf("partial withdraw = %+v %v", mid, err)
	}
	if err := s.WithdrawLessonEvidence(ctx, saved.ID, LessonSourceForgeChange, "chg-2"); err != nil {
		t.Fatal(err)
	}
	done, err := s.GetLesson(ctx, saved.ID)
	if err != nil || done.Status != LessonStatusRetired || done.Support != 0 || done.EvidenceCount != 0 {
		t.Fatalf("full withdraw did not retire: %+v %v", done, err)
	}
	evidence, err := s.ListLessonEvidence(ctx, saved.ID)
	if err != nil || len(evidence) != 2 || evidence[0].WithdrawnAt == nil || evidence[1].WithdrawnAt == nil {
		t.Fatalf("withdrawal was not recorded: %+v %v", evidence, err)
	}
}

func TestSetLessonStatusActorAndUsage(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	l := &Lesson{SpaceID: "test-space", Kind: LessonKindCaution, Cue: "space:test-space internal/brain", Action: "Plan smaller steps"}
	saved, err := s.AdmitLesson(ctx, l, &LessonEvidence{SourceKind: LessonSourceRun, SourceID: "run-1"})
	if err != nil {
		t.Fatal(err)
	}
	adopted, err := s.SetLessonStatus(ctx, saved.ID, LessonStatusAdopted, "local")
	if err != nil || adopted.Status != LessonStatusAdopted || adopted.StatusActor != "local" || adopted.StatusChangedAt == nil {
		t.Fatalf("adopt = %+v %v", adopted, err)
	}
	if _, err := s.SetLessonStatus(ctx, saved.ID, LessonStatusCandidate, "local"); !errors.Is(err, ErrLessonInvalid) {
		t.Fatalf("invalid status error = %v", err)
	}
	if _, err := s.SetLessonStatus(ctx, "missing", LessonStatusRetired, "local"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing lesson error = %v", err)
	}
	if err := s.RecordLessonUsage(ctx, []string{saved.ID}, "run-2", "shadow"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLessonUsage(ctx, []string{saved.ID}, "run-2", "shadow"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.queryRow(ctx, `SELECT COUNT(*) FROM lesson_usage WHERE lesson_id = ? AND run_id = ? AND mode = ?`, saved.ID, "run-2", "shadow").Scan(&count); err != nil || count != 1 {
		t.Fatalf("usage count = %d err=%v", count, err)
	}
}

func TestLessonWithoutLiveEvidenceCannotBeAdoptedOrSelected(t *testing.T) {
	store, ctx := forgeStateTestStore(t), t.Context()
	l, err := store.AdmitLesson(ctx, &Lesson{SpaceID: "s1", Kind: LessonKindNegative, Cue: "space:s1 internal/usage", Action: "Do not re-propose without new evidence: x (prior discarded)"},
		&LessonEvidence{SourceKind: "forge_change", SourceID: "chg-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetLessonStatus(ctx, l.ID, LessonStatusAdopted, "jan"); err != nil {
		t.Fatalf("a lesson with live evidence must be adoptable: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, store.rebind(`UPDATE lesson_evidence SET withdrawn_at = ? WHERE lesson_id = ?`), time.Now().UTC(), l.ID); err != nil {
		t.Fatal(err)
	}
	selected, err := store.SelectLessons(ctx, "s1", []LessonStatus{LessonStatusAdopted}, 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected) != 0 {
		t.Fatalf("adopted lesson with no live evidence was selected: %+v", selected)
	}
	if _, err := store.SetLessonStatus(ctx, l.ID, LessonStatusAdopted, "jan"); !errors.Is(err, ErrLessonInvalid) {
		t.Fatalf("adopting a lesson with no live evidence = %v, want ErrLessonInvalid", err)
	}
}
