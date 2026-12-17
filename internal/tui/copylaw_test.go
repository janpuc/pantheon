package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
)

// copyLawBreaks are the punctuation marks that no user visible string may carry.
var copyLawBreaks = []string{"—", "–", "…", "...", ";"}

// assertCopyLaw checks that a rendered frame carries no forbidden punctuation.
func assertCopyLaw(t *testing.T, name, frame string) {
	t.Helper()
	plain := ansi.Strip(frame)
	for _, bad := range copyLawBreaks {
		if strings.Contains(plain, bad) {
			t.Fatalf("%s: expected no %q in the frame, got:\n%s", name, bad, plain)
		}
	}
}

// TestStreamCopyLaw checks the copy law of the Stream surface.
func TestStreamCopyLaw(t *testing.T) {
	m := testModel(t, 120, 36)
	m.project = "demo"
	m.items = []ChatItem{
		{Role: "user", Text: "please build the router guard"},
		{Role: "assistant", Text: "here it is\n\n```go\npackage main\n```\n", Model: "test/model", DurationMs: 1200, OutputTokens: 42},
		{Role: "assistant", Text: "half an answer", Model: "test/model", Cancelled: true, CancelledAfter: 3 * 1e9},
		{Role: "error", Text: "The reply was lost", Survived: "The draft is safe", Advice: "Try again", ErrRetryable: true},
	}
	m.refreshViewportContent()
	assertCopyLaw(t, "Stream", m.View())
}

// TestForgeCopyLaw checks the copy law of the Forge surface in every state.
func TestForgeCopyLaw(t *testing.T) {
	for _, status := range []brain.ForgeChangeStatus{
		brain.ForgeStatusForging, brain.ForgeStatusFrozen, brain.ForgeStatusGate,
		brain.ForgeStatusConflict, brain.ForgeStatusReady, brain.ForgeStatusLanded,
		brain.ForgeStatusFailed, brain.ForgeStatusAbandoned, brain.ForgeStatusDeclined,
	} {
		ch := testForgeChanges()[0]
		ch.Status = status
		ch.Gate = nil
		if status == brain.ForgeStatusGate || status == brain.ForgeStatusConflict {
			ch.Gate = testGateChange().Gate
		}
		m := testModel(t, 120, 36)
		m.activeTab = TabChanges
		m.forgeChanges = []brain.ForgeChange{ch}
		m.forgeLoadedOnce = true
		m.forgeSel = ch.ID
		m.refreshViewportContent()
		assertCopyLaw(t, "Forge "+string(status), m.View())
	}
}

// TestOverlayCopyLaw checks the copy law of every overlay.
func TestOverlayCopyLaw(t *testing.T) {
	for _, overlay := range []string{"picker", "usage", "keys"} {
		m := testModel(t, 120, 36)
		m.items = []ChatItem{{Role: "user", Text: "hello"}}
		m.refreshViewportContent()
		m.openOverlay(overlay)
		assertCopyLaw(t, "overlay "+overlay, m.View())
	}
}

// TestSidePeekCopyLaw checks the copy law of the Side-Peek.
func TestSidePeekCopyLaw(t *testing.T) {
	m := testModel(t, 120, 36)
	m.peek.Open = true
	m.peek.Turns = []PeekTurn{{Question: "what changed?", Answer: "the router guard", Model: "test/model"}}
	assertCopyLaw(t, "Side-Peek", m.View())
}
