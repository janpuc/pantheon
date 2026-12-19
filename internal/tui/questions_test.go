package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/janpuc/pantheon/internal/brain"
)

func questionModel(t *testing.T) Model {
	t.Helper()
	m := testModel(t, 90, 30)
	m.project = "clock"
	m.items = []ChatItem{{Role: "user", Text: "add a theme switch"}, {Role: "run_card", RunCard: &RunCardView{RunID: "run-2", SpaceID: "clock", ChangeID: "ch-2", DisplayID: "#2", State: "started", StartedAt: testClock}}}
	m.forgeChanges = []brain.ForgeChange{{ID: "ch-2", RunID: "run-2", SpaceID: "clock", Number: 2, Title: "Theme switch", Status: brain.ForgeStatusForging}}
	m.blocked = []brain.BlockedItem{
		{ID: "q1", SpaceID: "clock", AgentID: "run-2", Kind: brain.KindQuestion, Title: "Where should the choice be saved?", Options: []string{"In this browser", "In the account", "Just for this visit"}, Default: "In this browser", OpenedAt: testClock},
		{ID: "q2", SpaceID: "clock", AgentID: "run-2", Kind: brain.KindQuestion, Title: "Follow the system theme?", Options: []string{"Yes", "No"}, Default: "Yes", OpenedAt: testClock.Add(time.Second)},
	}
	m.draftForTest("keep this draft")
	m.refreshViewportContent()
	return m
}

func (m *Model) draftForTest(text string) { m.setComposerValue(text) }

// The oldest question stays docked and never steals the composer.
func TestOldestQuestionStaysDocked(t *testing.T) {
	m := questionModel(t)
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{"◆ clock #2 · Where should the choice be saved?", "keep this draft"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q, got:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "Tab answer") || strings.Contains(plain, "Follow the system theme?") {
		t.Fatalf("unexpected hint or second docked question:\n%s", plain)
	}
	if banner := m.renderBlockedBanner(90); banner != "" {
		t.Fatalf("a question must not look like a Blocked item, got %q", banner)
	}
}

// Tab focuses the oldest question, a number answers, the draft survives, and the next
// question does not take the focus.
func TestTabAnswersAQuestionWithOneKeyAndKeepsTheDraft(t *testing.T) {
	m := questionModel(t)
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyTab})
	m = next.(Model)
	if m.q.focus != "q1" {
		t.Fatalf("expected Tab to focus the oldest question, got %q", m.q.focus)
	}
	if plain := stripOSCAndCSI(m.View()); !strings.Contains(plain, "1  In this browser") || !strings.Contains(plain, "t  Write an answer") || strings.Contains(plain, "keep this draft") {
		t.Fatalf("expected the options with their keys, got:\n%s", plain)
	}
	next, cmd := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	m = next.(Model)
	if cmd == nil || m.q.sending["q1"] != "In the account" {
		t.Fatalf("expected 2 to send the second option, sending=%v", m.q.sending)
	}
	if plain := stripOSCAndCSI(m.View()); !strings.Contains(plain, "Sending answer") {
		t.Fatalf("expected Sending answer until acknowledged, got:\n%s", plain)
	}
	next, _ = m.Update(questionAnsweredMsg{item: m.blocked[0], answer: "In the account"})
	m = next.(Model)
	plain := renderedStream(m)
	if !strings.Contains(plain, "✓ clock #2 Where should the choice be saved? · In the account") {
		t.Fatalf("expected the answer folded to one line, got:\n%s", plain)
	}
	if m.q.focus != "" {
		t.Fatalf("answering must not jump to the next question, focus=%q", m.q.focus)
	}
	if m.composer.Value() != "keep this draft" {
		t.Fatalf("the draft must survive answering, got %q", m.composer.Value())
	}
}

// Yes or no answers with y and n, t writes an answer, Esc steps back then defers.
func TestYesNoTextAnswerAndEscape(t *testing.T) {
	m := questionModel(t)
	m.focusQuestion(1)
	if plain := stripOSCAndCSI(m.View()); !strings.Contains(plain, "y  Yes") || !strings.Contains(plain, "n  No") {
		t.Fatalf("expected yes and no keys, got:\n%s", plain)
	}
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	m = next.(Model)
	for _, r := range "only on mobile" {
		next, _ = m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = next.(Model)
	}
	next, _ = m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.q.textMode || m.q.focus != "q2" {
		t.Fatalf("expected the first Esc to return to the options, got textMode=%v focus=%q", m.q.textMode, m.q.focus)
	}
	next, _ = m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.q.focus != "" || len(m.q.sending) != 0 || len(m.openQuestions()) != 2 {
		t.Fatalf("expected the second Esc to defer without answering, focus=%q", m.q.focus)
	}
	m.focusQuestion(1)
	next, cmd := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	m = next.(Model)
	if cmd == nil || m.q.sending["q2"] != "No" {
		t.Fatalf("expected n to send No, got %v", m.q.sending)
	}
}

// A failed send keeps the answer and offers a retry.
func TestAFailedAnswerKeepsTheAnswerAndOffersRetry(t *testing.T) {
	m := questionModel(t)
	m.focusQuestion(0)
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("3")})
	m = next.(Model)
	next, _ = m.Update(questionAnsweredMsg{item: m.blocked[0], answer: "Just for this visit", err: errors.New("offline")})
	m = next.(Model)
	if plain := stripOSCAndCSI(m.View()); !strings.Contains(plain, "Could not send") || !strings.Contains(plain, "Just for this visit") || !strings.Contains(plain, "r  Send again") {
		t.Fatalf("expected a retry offer that keeps the answer, got:\n%s", plain)
	}
	if len(m.openQuestions()) != 2 {
		t.Fatal("a failed send must leave the question open")
	}
}

// The header counts a question that is off screen, and names the Space when it is elsewhere.
func TestHeaderCountsQuestionsOffScreenAndNamesTheOtherSpace(t *testing.T) {
	m := testModel(t, 120, 30)
	m.project = "clock"
	m.blocked = []brain.BlockedItem{{ID: "q9", SpaceID: "garden", AgentID: "run-9", Kind: brain.KindQuestion, Title: "Which bed?", Options: []string{"A", "B"}, Default: "A"}}
	h, _ := m.headerLayout(120)
	header := stripOSCAndCSI(h)
	if !strings.Contains(header, "◆ 1 in garden") {
		t.Fatalf("expected the other Space to be named, got %q", header)
	}
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyTab})
	m = next.(Model)
	if m.q.focus != "q9" {
		t.Fatalf("expected Tab to open the question of another Space, got %q", m.q.focus)
	}
	if plain := stripOSCAndCSI(m.View()); !strings.Contains(plain, "garden · Which bed?") || m.project != "clock" {
		t.Fatalf("answering must not change Space, project=%q view:\n%s", m.project, plain)
	}
}
