package tui

import (
	"strings"
	"testing"
)

// TestForgeKeepsItsHintRowOnASmallTerminal checks that the Forge always shows the row
// with the keys that act, however small the terminal is.
func TestForgeKeepsItsHintRowOnASmallTerminal(t *testing.T) {
	for _, size := range [][2]int{{40, 10}, {50, 15}, {60, 18}} {
		m := testModel(t, size[0], size[1])
		m.activeTab = TabChanges
		m.forgeChanges = testForgeChanges()
		m.forgeLoadedOnce = true
		m.forgeSel = m.forgeChanges[0].ID
		m.refreshViewportContent()
		if m.layout().statusH == 0 {
			t.Fatalf("expected the Forge at %dx%d to keep its status row", size[0], size[1])
		}
		row := stripOSCAndCSI(m.renderStatusRow(size[0]))
		if !strings.Contains(row, "F1") {
			t.Fatalf("expected the Forge at %dx%d to show the F1 hint, got:\n%s", size[0], size[1], row)
		}
	}
}

// TestStreamShowsTheModelAtTheRightEndOfTheRail checks the rail of a small Stream.
func TestStreamShowsTheModelAtTheRightEndOfTheRail(t *testing.T) {
	m := testModel(t, 80, 12)
	m.status = &StatusPayload{ForegroundModel: "sub/agy/gemini-4-neon"}
	if m.layout().statusH != 0 {
		t.Fatal("expected the Stream to fold its status row under 14 rows")
	}
	rail := stripOSCAndCSI(m.renderRail(80))
	idx := strings.LastIndex(rail, "gemini-4-neon")
	if idx < 0 {
		t.Fatalf("expected the model at the right end of the rail, got:\n%s", rail)
	}
	if tail := rail[idx+len("gemini-4-neon"):]; strings.ContainsAny(tail, "abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("expected the model at the right end of the rail, got:\n%s", rail)
	}
}
