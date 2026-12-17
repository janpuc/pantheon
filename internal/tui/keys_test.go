package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/config"
)

// TestFunctionKeysReachTheirAction checks the second key of every chord that can not
// use the Option key of a Mac keyboard.
func TestFunctionKeysReachTheirAction(t *testing.T) {
	cases := map[string]string{
		"f2": "peek_promote", "f3": "peek_save", "f4": "queue_edit",
		"f5": "copy_reply", "f6": "undo", "f7": "retry",
	}
	m := testModel(t, 120, 36)
	for key, action := range cases {
		if got := keyMsg(key).String(); got != key {
			t.Fatalf("%s builds the key message %q", key, got)
		}
		if got := m.keys.ActionFor(key, config.SurfaceStream, config.SurfacePeek); got != action {
			t.Fatalf("%s resolves to %q, want %q", key, got, action)
		}
	}
}

// TestFunctionKeyRestoresTheQueuedMessage checks that the queued message comes back
// with the function key as well as with Alt+Up.
func TestFunctionKeyRestoresTheQueuedMessage(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	m.setComposerValue("a second question")
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	next, _ = m.handleKeyMsgCore(keyMsg("f4"))
	m = next.(Model)
	if len(m.queued) != 0 {
		t.Fatalf("expected the queue to be empty, got %v", m.queued)
	}
	if got := m.composer.Value(); got != "a second question" {
		t.Fatalf("expected the queued message back in the composer, got %q", got)
	}
}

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
		if m.activeTab != TabStream {
			t.Fatalf("%s: expected the chord to stay on Stream", chord)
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

// TestGlobalActionsOpenTheirOverlayWithEveryKey checks every key of every global overlay
// action opens the overlay it names.
func TestGlobalActionsOpenTheirOverlayWithEveryKey(t *testing.T) {
	cases := []struct {
		action string
		keys   []string
		open   func(Model) bool
	}{
		{"palette", []string{"ctrl+p"}, func(m Model) bool { return m.palette.Open }},
		{"models", []string{"ctrl+l"}, func(m Model) bool { return m.palette.Open }},
		{"usage", []string{"alt+u", "ctrl+g"}, func(m Model) bool { return m.usageOpen }},
		{"help", []string{"f1", "ctrl+/"}, func(m Model) bool { return m.shortcutsOpen }},
		{"side_peek", []string{"alt+/"}, func(m Model) bool { return m.peek.Open }},
	}
	for _, tc := range cases {
		bound := m0(t).keys.Key(tc.action)
		for _, k := range tc.keys {
			if !strings.Contains(bound, k) {
				t.Fatalf("action %s is not bound to %s, it is bound to %q", tc.action, k, bound)
			}
			m := testModel(t, 120, 36)
			next, _ := m.handleKeyMsgCore(keyMsg(k))
			m = next.(Model)
			if !tc.open(m) {
				t.Fatalf("%s: expected %s to open its overlay", tc.action, k)
			}
		}
	}
}

// m0 returns a bare model used only to read the key table.
func m0(t *testing.T) Model {
	t.Helper()
	return testModel(t, 80, 24)
}

// TestChangeHistoryOpensOnDemandAndEscCloses checks that the Stream is the only surface:
// the old surface keys do nothing, /changes opens the history and Esc closes it.
func TestChangeHistoryOpensOnDemandAndEscCloses(t *testing.T) {
	for _, k := range []string{"alt+2", "shift+tab"} {
		m := testModel(t, 120, 36)
		next, _ := m.handleKeyMsgCore(keyMsg(k))
		if next.(Model).activeTab != TabStream {
			t.Fatalf("%s: expected to stay in the Stream", k)
		}
	}
	m := testModel(t, 120, 36)
	m.composer.SetValue("/changes")
	next, _ := m.handleComposerEnter()
	m = next.(Model)
	if m.activeTab != TabChanges {
		t.Fatalf("/changes: expected the change history, got tab %d", m.activeTab)
	}
	if header := stripOSCAndCSI(viewLines(m)[0]); !strings.Contains(header, "Changes") || !strings.Contains(header, "Esc close") {
		t.Fatalf("expected the header to name the change history and how to close it, got %q", header)
	}
	next, _ = m.handleKeyMsgCore(keyMsg("esc"))
	m = next.(Model)
	if m.activeTab != TabStream {
		t.Fatalf("esc: expected the Stream, got tab %d", m.activeTab)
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

// TestAltUpRestoresTheQueuedMessage checks that the queued message comes back.
func TestAltUpRestoresTheQueuedMessage(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	m.setComposerValue("a second question")
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	next, _ = m.handleKeyMsgCore(keyMsg("alt+up"))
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

// TestEscapeIgnoresInterruptRightAfterItClosedALayer checks the 400 ms guard.
func TestEscapeIgnoresInterruptRightAfterItClosedALayer(t *testing.T) {
	m, advance := testClockModel(t, 120, 36)
	m.streaming = true
	m.streamCancel = func() {}
	m.items = []ChatItem{{Role: "assistant", Text: "partial"}}
	m.setComposerValue("/")

	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)

	next, _ = m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if !m.streaming || m.items[0].Cancelled {
		t.Fatal("expected Esc to be ignored right after it closed the slash menu")
	}

	advance(escInterruptGuard + time.Millisecond)
	next, _ = m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.streaming {
		t.Fatal("expected Esc to interrupt the turn after the guard")
	}
	if !m.items[0].Cancelled {
		t.Fatal("expected the reply to be marked as interrupted")
	}
}

// TestEscapeInterruptsTheTurnWhenNoLayerIsOpen checks the last step of the ladder.
func TestEscapeInterruptsTheTurnWhenNoLayerIsOpen(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	m.streamCancel = func() {}
	m.items = []ChatItem{{Role: "assistant", Text: "partial"}}
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.streaming {
		t.Fatal("expected Esc to interrupt the turn")
	}
	if !m.items[0].Cancelled {
		t.Fatal("expected the reply to be marked as interrupted")
	}
}

// TestBangWithoutLocalDoesNotEnterCommandMode is Law 1: the shell needs /local first.
func TestBangWithoutLocalDoesNotEnterCommandMode(t *testing.T) {
	m := testModel(t, 120, 36)
	next, _ := m.handleKeyMsgCore(runeKey('!'))
	m = next.(Model)
	if m.composerMode == modeCommand {
		t.Fatal("expected the ! shell to stay closed without /local")
	}
	if !strings.Contains(m.notice, "/local") {
		t.Fatalf("expected a notice that names /local, got %q", m.notice)
	}
}

// TestBangAfterLocalEntersCommandMode is the other side of Law 1.
func TestBangAfterLocalEntersCommandMode(t *testing.T) {
	m := testModel(t, 120, 36)
	m.pinnedDir = t.TempDir()
	next, _ := m.handleKeyMsgCore(runeKey('!'))
	m = next.(Model)
	if m.composerMode != modeCommand {
		t.Fatalf("expected the ! shell to open after /local, got mode %d", m.composerMode)
	}
	if m.notice != "" {
		t.Fatalf("expected no notice, got %q", m.notice)
	}
}

// TestEscapeWalksTheLadderFromTheInsideOut checks the order of the Esc ladder.
func TestEscapeWalksTheLadderFromTheInsideOut(t *testing.T) {
	m, advance := testClockModel(t, 120, 36)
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

	// With every layer closed, Esc interrupts the turn once the guard has passed.
	advance(escInterruptGuard + time.Millisecond)
	next, _ = m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.streaming {
		t.Fatal("expected Esc to interrupt the turn")
	}
}
