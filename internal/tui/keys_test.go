package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// TestReadlineChordsEditTheComposerAndOpenNothing checks that every readline chord stays
// inside the composer and never opens an overlay.
func TestReadlineChordsEditTheComposerAndOpenNothing(t *testing.T) {
	chords := []string{"ctrl+k", "ctrl+u", "ctrl+w", "ctrl+y", "home", "end"}
	for _, chord := range chords {
		m := testModel(t, 120, 36)
		m.setComposerValue("hello world")
		next, _ := m.handleKeyMsgCore(keyMsg(chord))
		m = next.(Model)
		if m.palette.Open || m.usageOpen || m.shortcutsOpen {
			t.Fatalf("%s: expected the chord to open no overlay", chord)
		}
		if m.peek.Open {
			t.Fatalf("%s: expected the chord to open no Side-Peek", chord)
		}
	}
}

// TestReadlineChordsChangeTheDraft proves the chords reach the composer.
func TestReadlineChordsChangeTheDraft(t *testing.T) {
	cases := []struct {
		chord string
		want  string
	}{
		{"ctrl+k", "hello world"},
		{"ctrl+u", ""},
		{"ctrl+w", "hello "},
		{"ctrl+y", "hello world"},
		{"home", "hello world"},
		{"end", "hello world"},
	}
	for _, tc := range cases {
		m := testModel(t, 120, 36)
		m.setComposerValue("hello world")
		next, _ := m.handleKeyMsgCore(keyMsg(tc.chord))
		m = next.(Model)
		if got := m.composer.Value(); got != tc.want {
			t.Fatalf("%s: expected the draft %q, got %q", tc.chord, tc.want, got)
		}
	}
}

// TestHomeAndEndMoveTheCaretInTheComposer proves the two line keys edit the draft.
func TestHomeAndEndMoveTheCaretInTheComposer(t *testing.T) {
	m := testModel(t, 120, 36)
	m.setComposerValue("hello world")
	next, _ := m.handleKeyMsgCore(keyMsg("home"))
	m = next.(Model)
	next, _ = m.handleKeyMsgCore(runeKey('X'))
	m = next.(Model)
	if got := m.composer.Value(); got != "Xhello world" {
		t.Fatalf("expected the caret at the start of the draft, got %q", got)
	}

	m = testModel(t, 120, 36)
	m.setComposerValue("hello world")
	next, _ = m.handleKeyMsgCore(keyMsg("end"))
	m = next.(Model)
	next, _ = m.handleKeyMsgCore(runeKey('Y'))
	m = next.(Model)
	if got := m.composer.Value(); got != "hello worldY" {
		t.Fatalf("expected the caret at the end of the draft, got %q", got)
	}
}

// TestEnterDuringATurnQueuesTheMessageAndTheQueuedRowRenders checks the queue path.
func TestEnterDuringATurnQueuesTheMessageAndTheQueuedRowRenders(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	m.setComposerValue("a second question")
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if len(m.queued) != 1 || m.queued[0] != "a second question" {
		t.Fatalf("expected the message to be queued, got %v", m.queued)
	}
	if m.composer.Value() != "" {
		t.Fatalf("expected the composer to be empty after queueing, got %q", m.composer.Value())
	}
	rows := m.queuedRows(120)
	if len(rows) == 0 {
		t.Fatal("expected a queued row")
	}
	joined := strings.Join(rows, "\n")
	if !strings.Contains(joined, "queued") || !strings.Contains(joined, "a second question") {
		t.Fatalf("expected the queued row to name the message, got %q", joined)
	}
}

// TestUpRestoresTheQueuedMessage checks that the queued message comes back.
func TestUpRestoresTheQueuedMessage(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	m.setComposerValue("a second question")
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	next, _ = m.handleKeyMsgCore(keyMsg("up"))
	m = next.(Model)
	if len(m.queued) != 0 {
		t.Fatalf("expected the queue to be empty, got %v", m.queued)
	}
	if got := m.composer.Value(); got != "a second question" {
		t.Fatalf("expected the queued message back in the composer, got %q", got)
	}
}

// TestEscapeClosesTheInnermostLayerFirst checks the Esc ladder from the inside out.
func TestEscapeClosesTheInnermostLayerFirst(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	m.streamCancel = func() {}
	m.items = []ChatItem{{Role: "assistant", Text: "partial"}}
	m.setComposerValue("/")

	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.slashMenuOpen() {
		t.Fatal("expected the slash menu to close first")
	}
	if !m.streaming || m.items[0].Cancelled {
		t.Fatal("expected the running turn to survive the first Esc")
	}
}

// TestEscapeNeverStopsTheTurn checks that Esc only goes back and leaves the turn running.
func TestEscapeNeverStopsTheTurn(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	m.streamCancel = func() {}
	m.items = []ChatItem{{Role: "assistant", Text: "partial"}}
	for range 3 {
		next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
		m = next.(Model)
	}
	if !m.streaming || m.items[0].Cancelled {
		t.Fatal("expected Esc to leave the running turn alone, Ctrl+C interrupts")
	}
}

// TestBangWithoutLocalDoesNotEnterCommandMode: the shell needs a folder to run in.
func TestBangWithoutLocalDoesNotEnterCommandMode(t *testing.T) {
	m := testModel(t, 120, 36)
	next, _ := m.handleKeyMsgCore(runeKey('!'))
	m = next.(Model)
	if m.composerMode == modeCommand {
		t.Fatal("expected the ! shell to stay closed without /local")
	}
	if !strings.Contains(m.notice, "folder") {
		t.Fatalf("expected a notice that names the folder, got %q", m.notice)
	}
}

// TestBangInAFolderEntersCommandMode is the other side: with a folder, ! opens the shell.
func TestBangInAFolderEntersCommandMode(t *testing.T) {
	m := testModel(t, 120, 36)
	m.herePath = t.TempDir()
	next, _ := m.handleKeyMsgCore(runeKey('!'))
	m = next.(Model)
	if m.composerMode != modeCommand {
		t.Fatalf("expected the ! shell to open in a folder, got mode %d", m.composerMode)
	}
	if m.notice != "" {
		t.Fatalf("expected no notice, got %q", m.notice)
	}
}

// TestEscapeWalksTheLadderFromTheInsideOut checks the order of the Esc ladder.
func TestEscapeWalksTheLadderFromTheInsideOut(t *testing.T) {
	m, _ := testClockModel(t, 120, 36)
	m.streaming = true
	m.streamCancel = func() {}
	m.items = []ChatItem{{Role: "assistant", Text: "partial"}}

	// The slash menu is the innermost layer.
	m.setComposerValue("/")
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.slashMenuOpen() {
		t.Fatal("expected the slash menu to close first")
	}
	if !m.streaming {
		t.Fatal("expected the turn to survive the slash menu")
	}

	// The composer mode is the next layer.
	m.setComposerValue("")
	m.setComposerMode(modeQuestion)
	next, _ = m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.composerMode != modeNormal {
		t.Fatalf("expected the composer mode to close, got %d", m.composerMode)
	}
	if !m.streaming {
		t.Fatal("expected the turn to survive the composer mode")
	}

	// With every layer closed, Esc still leaves the turn running.
	next, _ = m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if !m.streaming {
		t.Fatal("expected Esc to leave the turn running")
	}
}
