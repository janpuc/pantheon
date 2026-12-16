package brain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSpaceStageNormalizesLegacyReadsAndWrites(t *testing.T) {
	s := spaceTestStore(t)
	ctx := t.Context()
	p := &Project{ID: "demo", Stage: "spark"}
	if err := s.UpsertProject(ctx, p); err != nil || p.Stage != StageIdea || p.StageLabel != "Idea" {
		t.Fatalf("bad write: %+v (%v)", p, err)
	}
	if err := s.execErr(ctx, `UPDATE projects SET stage = 'shipping' WHERE id = 'demo'`); err != nil {
		t.Fatal(err)
	}
	if p, err := s.GetProject(ctx, "demo"); err != nil || p.Stage != StageLive || p.StageLabel != "Live" {
		t.Fatalf("bad read: %+v (%v)", p, err)
	}
	if err := s.UpdateProjectStage(ctx, "demo", "archived", ""); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := s.queryRow(ctx, `SELECT stage FROM projects WHERE id = 'demo'`).Scan(&raw); err != nil || raw != "parked" {
		t.Fatalf("bad persisted stage: %q (%v)", raw, err)
	}
	if ValidStage("unknown") {
		t.Fatal("undefined stages must not be accepted")
	}
}

func TestBrainClaimSpaceScopeMigrationIsIdempotent(t *testing.T) {
	s := spaceTestStore(t)
	ctx := t.Context()
	engine := NewEngine(s, "", "")
	legacy := &Claim{Scope: "demo", Statement: "Use a rectangular frame", Layer: LayerDecision}
	if err := engine.Retain(ctx, legacy); err != nil || legacy.Scope != "project:demo" {
		t.Fatalf("bad retained claim: %+v (%v)", legacy, err)
	}
	if err := s.execErr(ctx, `UPDATE claims SET scope = 'demo' WHERE id = ?`, legacy.ID); err != nil {
		t.Fatal(err)
	}
	if err := engine.Retain(ctx, &Claim{Scope: "project:demo", Statement: "Use a square base", Layer: LayerDecision}); err != nil {
		t.Fatal(err)
	}
	assertRecall := func(scope string) {
		t.Helper()
		rows, err := engine.Recall(ctx, scope, "rectangular frame", 5)
		if err != nil || len(rows) != 2 || rows[0].ID != legacy.ID || rows[0].Scope != "project:demo" {
			t.Fatalf("recall %q: %+v (%v)", scope, rows, err)
		}
	}
	assertRecall("demo")
	assertRecall("project:demo")
	for range 2 {
		if err := s.migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// The startup migration rewrites a bare Space scope to the canonical form. Reads, moves
	// and deletes match both forms, so a late bare write of an older replica stays reachable.
	var raw string
	if err := s.queryRow(ctx, `SELECT scope FROM claims WHERE id = ?`, legacy.ID).Scan(&raw); err != nil || raw != "project:demo" {
		t.Fatalf("bare scope was not normalized: %q (%v)", raw, err)
	}
	assertRecall("demo")
	assertRecall("project:demo")
}

func TestNextActionForSpaceUsesForgeNotInbox(t *testing.T) {
	s := spaceTestStore(t)
	ctx := t.Context()
	if err := s.UpsertProject(ctx, &Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTask(ctx, &Task{ProjectID: "demo", Status: TaskStatusWaitingHuman, Card: &InboxCard{Summary: "Ghost"}}); err != nil {
		t.Fatal(err)
	}
	c := &ForgeChange{ID: "one", SpaceID: "demo", Status: ForgeStatusLanded, UpdatedAt: time.Now().Add(-125 * time.Minute)}
	if err := s.UpsertForgeChange(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := s.execErr(ctx, `UPDATE forge_changes SET updated_at = ? WHERE id = ?`, time.Now().Add(-125*time.Minute).UTC(), c.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.NextActionForSpace(ctx, "demo"); err != nil || got != "Nothing is waiting. The last change landed 2 h ago." {
		t.Fatalf("bad landed next action %q (%v)", got, err)
	}
	c = &ForgeChange{ID: "two", SpaceID: "demo", Status: ForgeStatusReady}
	if err := s.UpsertForgeChange(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got, err := s.NextActionForSpace(ctx, "demo"); err != nil || !strings.Contains(got, "ready to land in Forge") {
		t.Fatalf("bad ready next action %q (%v)", got, err)
	}
}

func spaceTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := OpenStore(context.Background(), DriverSQLite, filepath.Join(dir, "space.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
