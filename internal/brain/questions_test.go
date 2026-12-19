package brain

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// A Question carries options and the default the work goes on with. Blocked items stay
// separate, so a header can count each kind on its own.
func TestQuestionsKeepOptionsAndStaySeparateFromBlocked(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "q.db"), filepath.Join(tmp, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.UpsertProject(ctx, &Project{ID: "clock", Name: "clock", Stage: StageBuilding}); err != nil {
		t.Fatal(err)
	}
	q := &BlockedItem{SpaceID: "clock", AgentID: "run-1", Kind: KindQuestion, Title: "Where should the choice be saved?", Options: []string{"In this browser", "In the account"}, Default: "In this browser"}
	if err := store.OpenBlockedItem(ctx, q); err != nil {
		t.Fatal(err)
	}
	if err := store.OpenBlockedItem(ctx, &BlockedItem{SpaceID: "clock", Kind: "irreversible", Title: "Delete the data?"}); err != nil {
		t.Fatal(err)
	}
	open, err := store.ListOpenBlockedItems(ctx, "clock")
	if err != nil || len(open) != 2 {
		t.Fatalf("open = %+v, %v", open, err)
	}
	if !open[0].IsQuestion() || open[0].Default != "In this browser" || len(open[0].Options) != 2 || open[1].IsQuestion() {
		t.Fatalf("question fields lost: %+v", open)
	}
	eng := &Engine{Store: store}
	card, err := eng.SynthesizeWhereWeAre(ctx, "clock")
	if err != nil || card.OpenQuestions != 1 || card.OpenBlocked != 1 {
		t.Fatalf("card = %+v, %v", card, err)
	}
	if err := store.CloseBlockedItem(ctx, q.ID, json.RawMessage(`"In the account"`)); err != nil {
		t.Fatal(err)
	}
	if open, _ := store.ListOpenBlockedItems(ctx, "clock"); len(open) != 1 {
		t.Fatalf("an answered question must close: %+v", open)
	}
}
