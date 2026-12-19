package tui

import (
	"context"
	"fmt"
	"github.com/janpuc/pantheon/internal/config"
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

type dockQuestion struct {
	brain.BlockedItem
	secret bool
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
func (m Model) openQuestions() []dockQuestion {
	var out []dockQuestion
	for _, b := range m.blocked {
		if b.IsQuestion() && b.ClosedAt == nil {
			out = append(out, dockQuestion{BlockedItem: b})
		}
	}
	slices.SortStableFunc(out, func(a, b dockQuestion) int { return a.OpenedAt.Compare(b.OpenedAt) })
	if p := m.pendingSecret; p != nil {
		out = append(out, dockQuestion{BlockedItem: brain.BlockedItem{
			ID: "local:attachment", Title: "Possible secret in " + p.Filename + ". Attach anyway?", Options: []string{"Yes", "No"}, Default: "No",
		}, secret: true})
	}
	return out
}

func (m Model) questionByID(id string) *dockQuestion {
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

// questionDock is one line until the user opens a question.
func (m Model) questionDock(width int) []string {
	qs := m.openQuestions()
	if len(qs) == 0 {
		return nil
	}
	q := qs[0]
	focused := false
	if current := m.questionByID(m.q.focus); current != nil {
		q, focused = *current, true
	}
	head := strings.Join(appendNonEmpty(nil, m.questionLabel(q.BlockedItem), q.Title), " · ")
	if _, sending := m.q.sending[q.ID]; sending {
		head = "Sending answer · " + head
	}
	if answer, failed := m.q.failed[q.ID]; failed {
		head = "Could not send · " + answer
	}
	lines := []string{" " + m.theme.AmberPill.Render("◆ ") + m.theme.TextStyle.Render(clipText(head, max(8, width-4)))}
	if !focused {
		return lines
	}
	if m.q.textMode {
		return append(lines, " "+m.theme.TextStyle.Render("› "+clipText(m.q.text, max(6, width-5)))+m.theme.MetaText.Render("▏"))
	}
	_, height := m.dims()
	start, end := listWindowBounds(len(q.Options), m.q.cursor, max(1, min(9, height/3)))
	for i := start; i < end; i++ {
		o := q.Options[i]
		label := fmt.Sprint(i + 1)
		if yesNo(q.Options) {
			label = []string{"y", "n"}[i]
		}
		opt := label + "  " + o
		if o == q.Default {
			opt += "   default"
		}
		st := m.theme.TextStyle
		if i == m.q.cursor {
			st = lipgloss.NewStyle().Reverse(true)
		}
		lines = append(lines, "   "+st.Render(clipText(opt, max(8, width-4))))
	}
	// The last row is labeled like the options: retry after a failed send, else a free answer.
	action, label := "write", "Write an answer"
	if _, failed := m.q.failed[q.ID]; failed {
		action, label = "retry", "Send again"
	}
	if !q.secret || action == "retry" {
		if chord := m.keys.First(config.Question, action); chord != "" {
			label = displayKey(chord) + "  " + label
		}
		lines = append(lines, "   "+m.theme.MetaText.Render(label))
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

func (m Model) questionsOf(agentID string) []brain.BlockedItem {
	var out []brain.BlockedItem
	for _, q := range m.openQuestions() {
		if q.AgentID == agentID && agentID != "" {
			out = append(out, q.BlockedItem)
		}
	}
	return out
}

func (m *Model) focusQuestion(i int) {
	qs := m.openQuestions()
	if i < 0 || i >= len(qs) {
		return
	}
	m.q.focus, m.q.textMode, m.q.text = qs[i].ID, false, ""
	m.q.cursor = m.defaultCursor(qs[i].BlockedItem)
	m.composer.Blur()
	m.resizeLayout()
	m.refreshViewportContent()
}

func (m *Model) leaveQuestion() {
	m.q.focus, m.q.textMode, m.q.text = "", false, ""
	m.composer.Focus()
	m.resizeLayout()
	m.refreshViewportContent()
}

func (m Model) questionAction(action string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	q := m.questionByID(m.q.focus)
	if q == nil {
		m.leaveQuestion()
		return m, nil
	}
	if ans, failed := m.q.failed[q.ID]; failed {
		if action == "retry" {
			delete(m.q.failed, q.ID)
			return m, m.sendAnswer(q.BlockedItem, ans)
		}
		return m, nil
	}
	if _, sending := m.q.sending[q.ID]; sending {
		return m, nil
	}
	if m.q.textMode {
		if action == "choose" {
			if ans := strings.TrimSpace(m.q.text); ans != "" {
				m.q.textMode = false
				return m, m.sendAnswer(q.BlockedItem, ans)
			}
		} else {
			editLineInput(&m.q.text, msg)
		}
		return m, nil
	}
	switch action {
	case "up":
		m.q.cursor = max(0, m.q.cursor-1)
	case "down":
		m.q.cursor = min(len(q.Options)-1, m.q.cursor+1)
	case "choose":
		return m.chooseAnswer(*q, m.q.cursor)
	case "write":
		if !q.secret {
			m.q.textMode = true
			m.resizeLayout()
		}
	}
	return m, nil
}

func (m Model) chooseAnswer(q dockQuestion, i int) (tea.Model, tea.Cmd) {
	if i < 0 || i >= len(q.Options) {
		return m, nil
	}
	if _, sending := m.q.sending[q.ID]; sending {
		return m, nil
	}
	if !q.secret {
		return m, m.sendAnswer(q.BlockedItem, q.Options[i])
	}
	p := m.pendingSecret
	m.pendingSecret = nil
	m.leaveQuestion()
	if i != 0 {
		return m, batchNonNil(m.startFileUpload(p.Remaining), m.setNotice("Dropped "+p.Filename, noticeTTL))
	}
	m.appendOCRContext(p.OCRText)
	m.beginUploadBatch(append([]string{p.Filename}, p.Remaining...), "Attaching "+p.Filename)
	proj, client := m.project, m.client
	upload := withTimeoutCmd(90*time.Second, func(ctx context.Context) tea.Msg {
		art, err := client.UploadArtifact(ctx, p.Path, proj)
		if err != nil {
			return filesUploadedMsg{err: err}
		}
		return filesUploadedMsg{artifacts: []brain.Artifact{*art}}
	})
	return m, batchNonNil(upload, m.ensureAnimTick(), m.launchUploadScan(p.Remaining))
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
