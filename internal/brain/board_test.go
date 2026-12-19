package brain

import (
	"path/filepath"
	"strings"
	"testing"
)

// A note left in one Space and addressed to another is read by the next run there, with
// who left it. The notes of a Space are not repeated as board notes.
func TestBoardNotesReachTheSpacesTheyAreAddressedTo(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "b.db"), filepath.Join(tmp, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := &Engine{Store: store, MaxPacketTok: 4000}
	post := func(scope, text, author string, about ...string) {
		t.Helper()
		if err := eng.Retain(ctx, &Claim{Scope: scope, Statement: text, Author: author, Model: "test-model-a", About: about, Layer: LayerExperience}); err != nil {
			t.Fatal(err)
		}
	}
	post("clock", "The tz database needs the zoneinfo package in the image", "fix-preview", "garden", "clock", "nope")
	post("clock", "Port 8080 is taken by the preview proxy", "chat")

	board, err := store.ListBoard(ctx, "garden", 10)
	if err != nil || len(board) != 1 {
		t.Fatalf("garden board = %+v, %v", board, err)
	}
	if got := board[0].Line("garden"); got != "[from clock, fix-preview] The tz database needs the zoneinfo package in the image" {
		t.Fatalf("line = %q", got)
	}
	if board[0].Model != "test-model-a" {
		t.Fatalf("the exact model must be kept with the note, got %q", board[0].Model)
	}
	if own, _ := store.ListBoard(ctx, "clock", 10); len(own) != 0 {
		t.Fatalf("a Space must not see its own notes as board notes: %+v", own)
	}
	if other, _ := store.ListBoard(ctx, "nope", 10); len(other) != 1 {
		t.Fatalf("an addressed Space with no claims still gets the note: %+v", other)
	}
	if none, _ := store.ListBoard(ctx, "elsewhere", 10); len(none) != 0 {
		t.Fatalf("an unaddressed Space must see nothing: %+v", none)
	}

	hits, err := eng.Recall(ctx, "garden", "zoneinfo image", 5)
	if err != nil || len(hits) == 0 || hits[0].Author != "fix-preview" {
		t.Fatalf("recall in garden = %+v, %v", hits, err)
	}
	cc, err := eng.Reflect(ctx, "garden")
	if err != nil || !strings.Contains(cc.PacketMarkdown, "[from clock, fix-preview] The tz database") {
		t.Fatalf("garden packet lacks the note: %v\n%s", err, cc.PacketMarkdown)
	}
	if cc, _ := eng.Reflect(ctx, "elsewhere"); strings.Contains(cc.PacketMarkdown, "zoneinfo") {
		t.Fatal("the note leaked into an unaddressed Space")
	}

	if byModel, err := store.ListClaimsFiltered(ctx, ClaimFilter{Model: "test-model-a", ActiveOnly: true}); err != nil || len(byModel) != 2 {
		t.Fatalf("audit by model = %d, %v, want 2", len(byModel), err)
	}
	if byAuthor, err := store.ListClaimsFiltered(ctx, ClaimFilter{Author: "fix-preview", ActiveOnly: true}); err != nil || len(byAuthor) != 1 || byAuthor[0].Author != "fix-preview" {
		t.Fatalf("audit by author = %+v, %v", byAuthor, err)
	}
	if none, err := store.ListClaimsFiltered(ctx, ClaimFilter{Model: "other-model", ActiveOnly: true}); err != nil || len(none) != 0 {
		t.Fatalf("unexpected notes for other-model: %+v, %v", none, err)
	}
}
