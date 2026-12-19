package tui

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
)

// A question is a structured item with options and a default. The work goes on with the
// default, so a question never stalls anything. Tab visits open questions first, one key
// answers, and an answer folds to one line. Esc defers without answering anything.

type answeredQuestion struct {
	ID, AgentID, Label, Answer string
}

type questionState struct {
	focus    string
	cursor   int
	textMode bool
	text     string
	sending  map[string]string
	failed   map[string]string
	done     []answeredQuestion
}

type questionAnsweredMsg struct {
	item   brain.BlockedItem
	answer string
	err    error
}

// openQuestions lists the open questions in arrival order. One that is being sent or has
// failed to send stays in the list, so it keeps its line.
func (m Model) openQuestions() []brain.BlockedItem {
	var out []brain.BlockedItem
	for _, b := range m.blocked {
		if b.IsQuestion() && b.ClosedAt == nil {
			out = append(out, b)
		}
	}
	slices.SortStableFunc(out, func(a, b brain.BlockedItem) int { return a.OpenedAt.Compare(b.OpenedAt) })
	return out
}

func (m Model) questionByID(id string) *brain.BlockedItem {
	for _, q := range m.openQuestions() {
		if q.ID == id {
			return &q
		}
	}
	return nil
}

// questionLabel names where a question comes from: the change when it has one, else its Space.
func (m Model) questionLabel(q brain.BlockedItem) string {
	if ch := m.forgeChangeForRun(q.AgentID); ch != nil {
		return ch.QualifiedDisplayID()
	}
	if q.SpaceID != "" && q.SpaceID != m.project {
		return q.SpaceID
	}
	return ""
}

func yesNo(opts []string) bool {
	return len(opts) == 2 && strings.EqualFold(opts[0], "yes") && strings.EqualFold(opts[1], "no")
}

func (m Model) defaultCursor(q brain.BlockedItem) int {
	if i := slices.Index(q.Options, q.Default); i >= 0 {
		return i
	}
	return 0
}

// renderQuestion draws one question. first marks the one that shows the Tab hint, so the
// hint appears once per screen.
func (m Model) renderQuestion(q brain.BlockedItem, width int, first bool) []string {
	theme := m.theme
	label := m.questionLabel(q)
	head := q.Title
	if label != "" {
		head = label + " · " + head
	}
	row := func(gutter, left, right string) string {
		return rowWithRight(gutter+left, pick(right != "", right+" ", ""), width)
	}
	titleW := max(12, width-8)
	if ans, sending := m.q.sending[q.ID]; sending {
		return []string{row(" ", theme.AmberPill.Render("◆ ")+theme.TextStyle.Render(clipText(head, titleW-16)), theme.MetaText.Render("Sending answer")), "   " + theme.MetaText.Render(clipText(ans, titleW))}
	}
	if ans, failed := m.q.failed[q.ID]; failed {
		return []string{
			row(" ", theme.AmberPill.Render("◆ ")+theme.TextStyle.Render(clipText(head, titleW-12)), ""),
			row("   ", theme.BadgeErr.Render("× could not send ")+theme.MetaText.Render(clipText(ans, max(8, titleW-30))), theme.KeyCap.Render("r")+theme.MetaText.Render(" retry   Esc later")),
		}
	}
	focused := m.q.focus == q.ID
	gutter := pick(focused, theme.CyanPill.Render(">"), " ")
	lines := []string{}
	for i, tl := range wrapPlainLines(head, titleW) {
		pre := pick(i == 0, theme.AmberPill.Render("◆ "), "  ")
		hint := ""
		if i == 0 && !focused && first {
			hint = theme.MetaText.Render("Tab answer")
		}
		lines = append(lines, row(pick(i == 0, gutter, " "), pre+pick(focused, theme.AsstLabel, theme.TextStyle).Render(tl), hint))
	}
	if !focused {
		return lines
	}
	indent := "     "
	keyed := func(k, text string) string { return theme.KeyCap.Render("["+k+"]") + " " + text }
	switch {
	case m.q.textMode:
		lines = append(lines, row(indent, theme.CyanPill.Render("› ")+theme.TextStyle.Render(m.q.text)+theme.CyanPill.Render("▌"), theme.MetaText.Render("Enter send   Esc options")))
	case yesNo(q.Options):
		yn := keyed("y", "Yes") + "   " + keyed("n", "No") + "   " + keyed("t", "Write an answer")
		lines = append(lines, row(indent, yn, theme.MetaText.Render("Esc later")))
	default:
		for i, o := range q.Options {
			text := o + pick(o == q.Default, "  default", "")
			opt := "[" + fmt.Sprint(i+1) + "] " + text
			if i == m.q.cursor {
				opt = lipgloss.NewStyle().Reverse(true).Render(opt)
			} else {
				opt = theme.KeyCap.Render("["+fmt.Sprint(i+1)+"]") + " " + theme.TextStyle.Render(o) + pick(o == q.Default, theme.MetaText.Render("  default"), "")
			}
			lines = append(lines, row(indent, opt, ""))
		}
		lines = append(lines, row(indent, keyed("t", "Write an answer"), theme.MetaText.Render("Esc later")))
	}
	return lines
}

// renderAnsweredQuestions folds answered questions of one agent to one line each.
func (m Model) renderAnsweredQuestions(agentID string, width int) []string {
	var out []string
	for _, d := range m.q.done {
		if d.AgentID == agentID {
			head := strings.Join(appendNonEmpty(nil, d.Label, d.Answer), " · ")
			out = append(out, " "+m.theme.TextStyle.Render("✓ ")+m.theme.MetaText.Render(clipText(head, max(12, width-4))))
		}
	}
	return out
}

// questionsOf returns the open questions of one agent, which show under its card.
func (m Model) questionsOf(agentID string) []brain.BlockedItem {
	var out []brain.BlockedItem
	for _, q := range m.openQuestions() {
		if q.AgentID == agentID && agentID != "" {
			out = append(out, q)
		}
	}
	return out
}

// orphanQuestionLines draws the questions that sit under no card of this conversation. Those
// of this place always show. A question of another Space shows only once Tab focused it.
func (m Model) orphanQuestionLines(width int) []string {
	var lines []string
	for i, q := range m.openQuestions() {
		if q.AgentID != "" && m.runCardItemIdx(q.AgentID) >= 0 {
			continue
		}
		if q.SpaceID != m.project && m.q.focus != q.ID {
			continue
		}
		lines = append(lines, m.renderQuestion(q, width, i == 0)...)
	}
	return lines
}

// focusQuestion gives the keys to the question at index i of the open questions.
func (m *Model) focusQuestion(i int) {
	qs := m.openQuestions()
	if i < 0 || i >= len(qs) {
		return
	}
	m.q.focus, m.q.textMode, m.q.text = qs[i].ID, false, ""
	m.q.cursor = m.defaultCursor(qs[i])
	m.composer.Blur()
	m.refreshViewportContent()
}

func (m *Model) leaveQuestion() {
	m.q.focus, m.q.textMode, m.q.text = "", false, ""
	if !m.transcriptFocus {
		m.composer.Focus()
	}
	m.refreshViewportContent()
}

// handleQuestionKey gives a focused question the keys it uses. Other chords pass through.
func (m Model) handleQuestionKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	q := m.questionByID(m.q.focus)
	if q == nil {
		m.leaveQuestion()
		return m, nil, false
	}
	key := msg.String()
	if ans, failed := m.q.failed[q.ID]; failed {
		switch key {
		case "r":
			delete(m.q.failed, q.ID)
			return m, m.sendAnswer(*q, ans), true
		case "esc":
			m.leaveQuestion()
			return m, nil, true
		}
	}
	if _, sending := m.q.sending[q.ID]; sending {
		if key == "esc" {
			m.leaveQuestion()
		}
		return m, nil, true
	}
	if m.q.textMode {
		switch {
		case key == "esc":
			m.q.textMode = false
		case key == "enter":
			if ans := strings.TrimSpace(m.q.text); ans != "" {
				m.q.textMode = false
				return m, m.sendAnswer(*q, ans), true
			}
		case key == "backspace":
			if r := []rune(m.q.text); len(r) > 0 {
				m.q.text = string(r[:len(r)-1])
			}
		case key == " ":
			m.q.text += " "
		case len(msg.Runes) > 0 && !msg.Alt:
			m.q.text += string(msg.Runes)
		default:
			return m, nil, false
		}
		m.refreshViewportContent()
		return m, nil, true
	}
	switch key {
	case "esc":
		m.leaveQuestion()
		return m, nil, true
	case "tab", "shift+tab":
		qs := m.openQuestions()
		idx := slices.IndexFunc(qs, func(b brain.BlockedItem) bool { return b.ID == q.ID })
		next := idx + pick(key == "tab", 1, -1)
		if next >= 0 && next < len(qs) {
			m.focusQuestion(next)
			return m, nil, true
		}
		m.q.focus = ""
		if key == "tab" && len(m.focusableItems()) > 0 {
			m.setTranscriptFocus(true)
		} else {
			m.composer.Focus()
		}
		m.refreshViewportContent()
		return m, nil, true
	case "up", "k":
		m.q.cursor = max(0, m.q.cursor-1)
	case "down", "j":
		m.q.cursor = min(len(q.Options)-1, m.q.cursor+1)
	case "enter":
		if m.q.cursor >= 0 && m.q.cursor < len(q.Options) {
			return m, m.sendAnswer(*q, q.Options[m.q.cursor]), true
		}
	case "t":
		m.q.textMode = true
	case "y", "n":
		if yesNo(q.Options) {
			return m, m.sendAnswer(*q, pick(key == "y", q.Options[0], q.Options[1])), true
		}
		return m, nil, true
	default:
		if len(key) == 1 && key[0] >= '1' && key[0] <= '9' {
			if i := int(key[0] - '1'); i < len(q.Options) {
				return m, m.sendAnswer(*q, q.Options[i]), true
			}
			return m, nil, true
		}
		return m, nil, false
	}
	m.refreshViewportContent()
	return m, nil, true
}

// sendAnswer posts the answer. The question shows Sending answer until the server acknowledges.
func (m *Model) sendAnswer(q brain.BlockedItem, answer string) tea.Cmd {
	if m.q.sending == nil {
		m.q.sending = map[string]string{}
	}
	m.q.sending[q.ID] = answer
	m.refreshViewportContent()
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		err := client.post(ctx, "/api/v1/blocked/"+url.PathEscape(q.ID)+"/answer", map[string]any{"answer": answer})
		return questionAnsweredMsg{item: q, answer: answer, err: err}
	})
}

// handleQuestionAnswered folds an acknowledged answer to one line. A failed send keeps the
// answer and offers a retry. Answering never moves to another question and never touches
// the draft in the composer.
func (m Model) handleQuestionAnswered(msg questionAnsweredMsg) (tea.Model, tea.Cmd) {
	delete(m.q.sending, msg.item.ID)
	if msg.err != nil {
		if m.q.failed == nil {
			m.q.failed = map[string]string{}
		}
		m.q.failed[msg.item.ID] = msg.answer
		m.refreshViewportContent()
		return m, nil
	}
	m.removeV2Blocked(msg.item.ID)
	m.q.done = append(m.q.done, answeredQuestion{ID: msg.item.ID, AgentID: msg.item.AgentID, Label: strings.TrimSpace(m.questionLabel(msg.item) + " " + clipText(msg.item.Title, 40)), Answer: msg.answer})
	if m.q.focus == msg.item.ID {
		m.leaveQuestion()
	}
	m.refreshViewportContent()
	if msg.item.Resume != "chat" {
		return m, nil
	}
	reply := fmt.Sprintf("Answer to %q: %s", msg.item.Title, msg.answer)
	if msg.item.SpaceID != m.project {
		// Send the follow-up to the question's originating Space rather than the current pane.
		client, spaceID := m.client, msg.item.SpaceID
		return m, withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
			_ = client.post(ctx, "/api/v1/stream/chat", map[string]any{"project_id": spaceID, "message": reply, "stream": false})
			return nil
		})
	}
	if m.streaming {
		m.queued = append(m.queued, reply)
		return m, nil
	}
	return m.submitComposerText(reply)
}

// cardQuestionLines are the lines under the card of an agent: its answered questions folded
// to one line each, then its open ones. Only the first open question of the screen shows Tab.
func (m Model) cardQuestionLines(agentID string, width int) []string {
	lines := m.renderAnsweredQuestions(agentID, width)
	open := m.openQuestions()
	for _, q := range m.questionsOf(agentID) {
		lines = append(lines, m.renderQuestion(q, width, len(open) > 0 && open[0].ID == q.ID)...)
	}
	return lines
}
