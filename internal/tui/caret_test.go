package tui

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// trackedCaret returns the cell the hardware cursor is parked on.
func trackedCaret(m Model) (row, col int, visible bool) {
	m.caret = &caretTracker{}
	_ = m.View()
	return int(m.caret.row.Load()), int(m.caret.col.Load()), m.caret.visible.Load()
}

// cellIndex returns the column of the first occurrence of sub in the line.
func cellIndex(line, sub string) int {
	idx := strings.Index(line, sub)
	if idx < 0 {
		return -1
	}
	return utf8.RuneCountInString(line[:idx])
}

// composerRow returns the row of the composer in the frame of the model.
func composerRow(m Model) string {
	lines := strings.Split(stripOSCAndCSI(m.View()), "\n")
	idx := len(lines) - 1 - m.layout().statusH
	if idx < 0 || idx >= len(lines) {
		return ""
	}
	return lines[idx]
}

// TestTrackedCaretSitsAtTheEndOfTheText checks that the hardware cursor follows the
// text of the composer.
func TestTrackedCaretSitsAtTheEndOfTheText(t *testing.T) {
	cases := []struct {
		name  string
		setup func(m *Model)
		text  string
	}{
		{name: "one line draft", setup: func(m *Model) { m.setComposerValue("hello") }, text: "hello"},
		{name: "wrapped draft", setup: func(m *Model) { m.setComposerValue(strings.Repeat("a", 200)) }, text: strings.Repeat("a", 200)},
		{name: "space chip", setup: func(m *Model) { m.project = "demo"; m.setComposerValue("hello") }, text: "hello"},
		{name: "question mode", setup: func(m *Model) { m.setComposerMode(modeQuestion); m.setComposerValue("what changed") }, text: "what changed"},
		{name: "side peek input", setup: func(m *Model) { m.peek.Open, m.peek.Input = true, "what changed" }, text: "what changed"},
	}
	for _, tc := range cases {
		m := testModel(t, 120, 36)
		tc.setup(&m)
		m.refreshViewportContent()
		row, col, visible := trackedCaret(m)
		if !visible {
			t.Fatalf("%s: expected the caret to be visible", tc.name)
		}
		line := composerRow(m)
		if line == "" {
			t.Fatalf("%s: expected a composer row", tc.name)
		}
		idx := cellIndex(line, ghostCaretGlyph)
		if idx < 0 {
			t.Fatalf("%s: expected the caret glyph in the composer row %q", tc.name, line)
		}
		if col != idx {
			t.Fatalf("%s: expected the caret at column %d, got %d in %q", tc.name, idx, col, line)
		}
		if row != m.height-1-m.layout().statusH {
			t.Fatalf("%s: expected the caret on the composer row %d, got %d", tc.name, m.height-1-m.layout().statusH, row)
		}
	}
}

// TestTrackedCaretSitsAtTheStartOfAnEmptyDraft checks the empty composer.
func TestTrackedCaretSitsAtTheStartOfAnEmptyDraft(t *testing.T) {
	m := testModel(t, 120, 36)
	m.refreshViewportContent()
	row, col, visible := trackedCaret(m)
	if !visible {
		t.Fatal("expected the caret to be visible")
	}
	line := composerRow(m)
	idx := cellIndex(line, defaultComposerPlaceholder)
	if idx < 0 {
		t.Fatalf("expected the placeholder in the composer row %q", line)
	}
	if col != idx {
		t.Fatalf("expected the caret at column %d, got %d in %q", idx, col, line)
	}
	if row != m.height-1-m.layout().statusH {
		t.Fatalf("expected the caret on the composer row %d, got %d", m.height-1-m.layout().statusH, row)
	}
}

// TestTrackedCaretFollowsTheForgePrompt checks the inline prompt of the Forge.
func TestTrackedCaretFollowsTheForgePrompt(t *testing.T) {
	m := testModel(t, 120, 36)
	m.activeTab = TabChanges
	m.forgeChanges = testForgeChanges()
	m.forgeLoadedOnce = true
	m.forgeSel = m.forgeChanges[0].ID
	m.forgePrompt = forgePrompt{kind: "ask", input: "why did it fail"}
	m.refreshViewportContent()
	row, col, visible := trackedCaret(m)
	if !visible {
		t.Fatal("expected the caret to be visible")
	}
	line := composerRow(m)
	idx := cellIndex(line, ghostCaretGlyph)
	if idx < 0 {
		t.Fatalf("expected the caret glyph in the prompt row %q", line)
	}
	if col != idx {
		t.Fatalf("expected the caret at column %d, got %d in %q", idx, col, line)
	}
	if row != m.height-1-m.layout().statusH {
		t.Fatalf("expected the caret on the prompt row %d, got %d", m.height-1-m.layout().statusH, row)
	}
}

// TestTrackedCaretIsHiddenWhileAnOverlayIsOpen checks that an overlay owns the keyboard.
func TestTrackedCaretIsHiddenWhileAnOverlayIsOpen(t *testing.T) {
	for _, overlay := range []string{"usage", "settings"} {
		m := testModel(t, 120, 36)
		m.openOverlay(pick(overlay == "settings", "keys", overlay))
		if overlay == "settings" {
			m.keysTab = 1
		}
		m.refreshViewportContent()
		if _, _, visible := trackedCaret(m); visible {
			t.Fatalf("%s: expected the caret to be hidden", overlay)
		}
	}
}

func TestTrackedCaretFollowsOverlayFilters(t *testing.T) {
	for _, size := range [][2]int{{120, 36}, {160, 48}, {80, 24}, {40, 10}} {
		for _, overlay := range []string{"picker", "keys"} {
			m := testModel(t, size[0], size[1])
			m.openOverlay(overlay)
			m.palette.Query, m.keysFilter = "界 x", "界 x"
			row, col, visible := trackedCaret(m)
			lines := strings.Split(stripOSCAndCSI(m.View()), "\n")
			if !visible || !strings.HasSuffix(ansi.Cut(lines[row], 0, col+1), "界 x"+ghostCaretGlyph) {
				t.Errorf("%v %s: caret (%d,%d) visible=%v in %q", size, overlay, row, col, visible, lines[row])
			}
		}
	}
}

// TestTrackedCaretIsHiddenWhileTheBlocksHaveFocus checks that the hardware cursor does
// not sit in a composer that is not live.
func TestTrackedCaretIsHiddenWhileTheBlocksHaveFocus(t *testing.T) {
	m := testModel(t, 120, 36)
	m.items = []ChatItem{{Role: "assistant", Text: "the answer"}}
	m.refreshViewportContent()
	m.setTranscriptFocus(true)
	if !m.transcriptFocus {
		t.Fatal("expected the blocks to take the focus")
	}
	if _, _, visible := trackedCaret(m); visible {
		t.Fatal("expected the caret to be hidden while the blocks have the focus")
	}
}
