package workflow

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

// A question never stops the agent: it gets its default at once, and the answer reaches it
// later as a steering note. Asking twice opens one question.
func TestAskUserContinuesWithTheDefaultAndRelaysTheAnswer(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "q.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	m := NewManager(Manager{Brain: brain.NewEngine(store, "", "")})
	if err := store.UpsertProject(ctx, &brain.Project{ID: "clock", Name: "clock", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRun(ctx, &brain.Run{ID: "run-1", ProjectID: "clock", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	in := RunInput{RunID: "run-1", ProjectID: "clock"}
	opts := []string{"In this browser", "In the account"}
	reply, err := m.askUser(ctx, in, "Where should the choice be saved?", opts, "In this browser")
	if err != nil || !strings.Contains(reply, "Continue with \"In this browser\"") {
		t.Fatalf("reply = %q, %v", reply, err)
	}
	if _, err := m.askUser(ctx, in, "Where should the choice be saved?", opts, "In this browser"); err != nil {
		t.Fatal(err)
	}
	open, _ := store.ListOpenBlockedItems(ctx, "clock")
	if len(open) != 1 || !open[0].IsQuestion() || open[0].AgentID != "run-1" {
		t.Fatalf("expected one open question of the agent, got %+v", open)
	}
	m.RelayAnswer(ctx, open[0], "In the account")
	steers, _ := store.ListRunSteers(ctx, "run-1")
	if len(steers) != 1 || !strings.Contains(steers[0].Message, "In the account") {
		t.Fatalf("expected the answer as a steering note, got %+v", steers)
	}
}
