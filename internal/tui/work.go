package tui

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
)

func formatHumanDuration(ms int64) string {
	return pick(ms < 1000, fmt.Sprintf("%dms", ms), fmt.Sprintf("%.1fs", float64(ms)/1000.0))
}

func listWindowBounds(total, cursor, maxRows int) (start, end int) {
	if total <= 0 {
		return 0, 0
	}
	if maxRows <= 0 || total <= maxRows {
		return 0, total
	}
	if cur := clampSlashIdx(cursor, total); cur >= maxRows {
		start = cur - maxRows + 1
	}
	return start, min(total, start+maxRows)
}

func isRunActiveStatus(status string) bool {
	return slices.Contains([]string{"running", "queued", "pending", "in_progress"}, strings.ToLower(strings.TrimSpace(status)))
}

func defaultIfEmpty(s, fallback string) string {
	if t := strings.TrimSpace(s); t != "" {
		return t
	}
	return fallback
}

// sentenceCase starts a notice with a capital letter, so every notice reads as one
// sentence.
func sentenceCase(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return strings.ToUpper(string(r[0])) + string(r[1:])
}

func (m Model) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *Model) startBootSplash() { m.bootSplashActive, m.bootSplashStart = true, m.now() }

const bootSplashDuration = 1150 * time.Millisecond

func (m Model) clearStreamCanvas() (tea.Model, tea.Cmd) {
	m.closeAllOverlays()
	m.items, m.selection = nil, TextSelection{}
	m.resetExpandedStates()
	if m.inlineImagesEnabled {
		m.statusReporter.ClearKittyImages()
	}
	m.composer.Focus()
	m.refreshViewportContent()
	return m, batchNonNil(m.ensureAnimTick(), m.setNotice("Canvas cleared, history preserved", 3*time.Second))
}

func (m Model) activeWorkerRuns() []brain.Run {
	seen := make(map[string]bool)
	var active []brain.Run
	for _, list := range [][]brain.Run{m.runs, m.recentRuns()} {
		for _, r := range list {
			if r.ID != "" && !seen[r.ID] && isRunActiveStatus(r.Status) {
				seen[r.ID], active = true, append(active, r)
			}
		}
	}
	return active
}

func (m *Model) scheduleWorkerPoll() tea.Cmd {
	if m.realtimeConnected {
		return nil
	}
	m.workerPollGen++
	return tickSeqAfter("worker_poll", m.workerPollGen, 60*time.Second)
}

func (m Model) cmdFetchWorkerRuns() tea.Cmd {
	if m.client == nil {
		return nil
	}
	return apiKeyCmd[[]brain.Run](m.client, 15*time.Second, http.MethodGet, "/api/v1/runs", nil, "runs")
}

func (m Model) focusableItems() []int {
	var out []int
	for i := len(m.items) - 1; i >= 0; i-- {
		if card := m.items[i].RunCard; card != nil && card.RunID != "" && card.State != "live" {
			out = append(out, i)
		}
	}
	return out
}

func (m *Model) selectCard(index int) {
	m.cardSelected, m.cardIdx = index >= 0, index
	m.refreshViewportContent()
	m.scrollCardIntoView()
}

func (m *Model) scrollCardIntoView() {
	if !m.cardSelected || m.cardIdx < 0 || m.cardIdx >= len(m.streamTurnStarts) {
		return
	}
	line := m.streamTurnStarts[m.cardIdx]
	if line < m.viewport.YOffset || line >= m.viewport.YOffset+m.viewport.Height {
		m.viewport.SetYOffset(max(0, line-1))
		m.autoScroll = m.viewport.AtBottom()
	}
}

func (m *Model) moveCard(delta int, wrap bool) {
	items := m.focusableItems()
	pos := slices.Index(items, m.cardIdx)
	if !m.cardSelected {
		pos = -1
	}
	if pos < 0 && delta < 0 {
		pos = len(items)
	}
	pos += delta
	if pos >= 0 && pos < len(items) {
		m.selectCard(items[pos])
		return
	}
	if wrap {
		m.selectCard(-1)
	}
}

func (m Model) focusedRunCard() *RunCardView {
	if !m.cardSelected || m.cardIdx < 0 || m.cardIdx >= len(m.items) {
		return nil
	}
	return m.items[m.cardIdx].RunCard
}

func (m *Model) stepQuestionOrCard(delta int) {
	if m.composerMode != modeNormal || m.q.textMode {
		return
	}
	if m.cardSelected {
		m.moveCard(delta, true)
		return
	}
	questions := m.openQuestions()
	if m.q.focus != "" {
		pos := slices.IndexFunc(questions, func(q dockQuestion) bool { return q.ID == m.q.focus })
		if pos += delta; pos >= 0 && pos < len(questions) {
			m.focusQuestion(pos)
			return
		}
		m.leaveQuestion()
		if delta > 0 {
			m.moveCard(1, true)
		}
		return
	}
	if delta > 0 && len(questions) > 0 {
		m.focusQuestion(0)
		return
	}
	m.moveCard(delta, true)
}

type ForgeRow struct {
	brain.ForgeChange
	FileCount   int               `json:"file_count"`
	Model       string            `json:"model,omitempty"`
	Tier        string            `json:"tier,omitempty"`
	RouteReason string            `json:"route_reason,omitempty"`
	StepDone    int               `json:"step_done"`
	StepTotal   int               `json:"step_total"`
	CurrentStep string            `json:"current_step,omitempty"`
	ElapsedMs   *int64            `json:"elapsed_ms,omitempty"`
	Tokens      int               `json:"tokens,omitempty"`
	Checks      []brain.CheckFact `json:"checks,omitempty"`
}

type (
	forgeChangesMsg struct {
		rows []ForgeRow
		err  error
	}
	forgeActionDoneMsg struct {
		action, changeID, note string
		err                    error
	}
	spaceCreatedMsg struct {
		project brain.Project
		err     error
	}
)

func (m Model) forgeChangeByID(id string) *brain.ForgeChange {
	return m.findChange(func(ch brain.ForgeChange) bool { return ch.ID == id }, id)
}

func (m Model) forgeChangeForRun(runID string) *brain.ForgeChange {
	return m.findChange(func(ch brain.ForgeChange) bool { return ch.RunID == runID }, runID)
}

func (m Model) findChange(match func(brain.ForgeChange) bool, key string) *brain.ForgeChange {
	if key == "" {
		return nil
	}
	if i := slices.IndexFunc(m.forgeChanges, match); i >= 0 {
		return &m.forgeChanges[i]
	}
	return nil
}

func (m Model) forgeChangeModel(ch brain.ForgeChange) string {
	if row, ok := m.forgeMeta[ch.ID]; ok && row.Model != "" {
		return row.Model
	}
	for _, list := range [][]brain.Run{m.runs, m.recentRuns()} {
		for _, r := range list {
			if r.ID == ch.RunID && r.Model != "" {
				return r.Model
			}
		}
	}
	return ""
}

func canonicalPhase(phase string) string {
	switch p := strings.ToLower(strings.TrimSpace(phase)); p {
	case "generate", "code", "plan", "steering":
		return "generate"
	case "verify", "audit":
		return "verify"
	case "finish", "finalize":
		return "finish"
	default:
		return p
	}
}

// applyForgeRows stores the latest changes, newest first.
func (m *Model) applyForgeRows(rows []ForgeRow) {
	changes := make([]brain.ForgeChange, 0, len(rows))
	meta := make(map[string]ForgeRow, len(rows))
	for _, r := range rows {
		changes = append(changes, r.ForgeChange)
		meta[r.ID] = r
	}
	slices.SortStableFunc(changes, func(a, b brain.ForgeChange) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	m.forgeChanges, m.forgeMeta = changes, meta
}

func (m Model) cmdFetchForgeChanges() tea.Cmd {
	if m.client == nil {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		rows, err := apiKey[[]ForgeRow](client, ctx, http.MethodGet, "/api/v1/forge/changes", nil, "changes")
		return forgeChangesMsg{rows: rows, err: err}
	})
}

// handleForgeActionDone turns a finished land or undo into a notice. Landing offers undo.
func (m Model) handleForgeActionDone(msg forgeActionDoneMsg) (tea.Model, tea.Cmd) {
	m.forgeActionPending = ""
	if msg.err != nil {
		return m, m.setNotice("Error: "+FormatUserErrorSummary(msg.err), 2*noticeTTL)
	}
	m.haptics.triggerLocked(hapticLight)
	id, label := msg.changeID, msg.changeID
	if ch := m.forgeChangeByID(id); ch != nil {
		label = ch.QualifiedDisplayID()
	}
	notice := m.setNotice(msg.note, noticeTTL)
	if msg.action == "land" {
		notice = m.offerUndo("Landed "+label, func(mm Model) (tea.Model, tea.Cmd) {
			mm.forgeActionPending = "Undoing " + label
			return mm, batchNonNil(mm.cmdUndoForgeChange(id), mm.ensureAnimTick())
		})
	}
	return m, batchNonNil(notice, m.cmdFetchForgeChanges(), m.cmdFetchStatus())
}

func (m Model) cmdLandForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		_, err := client.LandForgeChange(ctx, id)
		return forgeActionDoneMsg{action: "land", changeID: id, note: "Landed on main", err: err}
	})
}

func (m Model) cmdUndoForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		_, err := client.UndoForgeChange(ctx, id)
		return forgeActionDoneMsg{action: "undo", changeID: id, note: "Undid the landed change", err: err}
	})
}

// waitsOnYou reports whether a change needs a decision or a landing from the user.
func waitsOnYou(st brain.ForgeChangeStatus) bool {
	return st == brain.ForgeStatusGate || st == brain.ForgeStatusReady || st == brain.ForgeStatusConflict
}

// forgeWaitingChanges returns the changes that wait for the user.
func (m Model) forgeWaitingChanges() []brain.ForgeChange {
	var waiting []brain.ForgeChange
	for _, ch := range m.forgeChanges {
		if waitsOnYou(ch.Status) {
			waiting = append(waiting, ch)
		}
	}
	return waiting
}

func (m Model) forgeCounts() (working, waiting int) {
	for _, ch := range m.forgeChanges {
		switch {
		case ch.Status == brain.ForgeStatusForging:
			working++
		case waitsOnYou(ch.Status):
			waiting++
		}
	}
	return working, waiting
}

func (m Model) hasForgingChanges() bool {
	working, _ := m.forgeCounts()
	return working > 0
}

// emptyStreamWork names the first running change and counts what waits.
func (m Model) emptyStreamWork() (workingTitle string, waiting int) {
	for _, ch := range m.forgeChanges {
		switch {
		case ch.Status == brain.ForgeStatusForging && workingTitle == "":
			workingTitle = forgeDisplayTitle(ch)
		case waitsOnYou(ch.Status):
			waiting++
		}
	}
	return workingTitle, waiting
}

func sanitizeForgeDisplayText(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func forgeDisplayTitle(ch brain.ForgeChange) string {
	return sanitizeForgeDisplayText(forge.SanitizeChangeTitle(ch.Title, defaultIfEmpty(strings.TrimSpace(ch.SpaceID), "Change")))
}

// clampPaneLine clamps one rendered line, styles and wide runes included, to width cells.
func clampPaneLine(line string, width int) string {
	if width <= 0 {
		return ""
	}
	if strings.Contains(line, "\x1b_G") {
		return line
	}
	s := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\t", "  ").Replace(line)
	if ansi.StringWidth(s) <= width {
		return s
	}
	return ansi.Truncate(s, width, "")
}

func (m Model) cmdCreateSpace(spaceID string) tea.Cmd {
	id := strings.TrimSpace(spaceID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		want := brain.Project{ID: id, Name: id, Stage: brain.StageBuilding, DefaultBranch: "main"}
		p, err := client.CreateProject(ctx, want)
		if err != nil {
			return spaceCreatedMsg{err: err}
		}
		if p == nil {
			p = &want
		}
		return spaceCreatedMsg{project: *p}
	})
}

func sanitizeSpaceSlug(raw string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.':
			b.WriteRune(r)
			lastDash = false
		case (r == '-' || r == ' ') && b.Len() > 0 && !lastDash:
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-.")
}

// watchAgent opens the read only view of the agent doing a piece of work. The agent ID is
// the run ID, so a card, a notification or a change can all open it.
func (m Model) watchAgent(runID, spaceID string) (tea.Model, tea.Cmd) {
	if runID == "" {
		return m, nil
	}
	if idx := m.runCardItemIdx(runID); spaceID == "" && idx >= 0 {
		spaceID = m.items[idx].RunCard.SpaceID
	}
	if ag := m.agentByRef(runID); ag != nil {
		return m.diveAgent(*ag)
	}
	return m.diveAgent(V2Agent{Agent: brain.Agent{ID: runID, SpaceID: spaceID}})
}

// openWork shows a piece of work: its card focused when it is in this conversation, else
// the view of its agent. ref is a run ID or a change ID.
func (m Model) openWork(ref string) (tea.Model, tea.Cmd) {
	runID, spaceID := ref, m.project
	if ch := m.forgeChangeByID(ref); ch != nil {
		runID, spaceID = ch.RunID, ch.SpaceID
	}
	if runID == "" {
		return m, m.setNotice("Nothing to open", noticeTTL)
	}
	if idx := m.runCardItemIdx(runID); idx >= 0 {
		m.selectCard(idx)
		return m, nil
	}
	return m.watchAgent(runID, spaceID)
}

// changeCardState maps a change status to the state word of its card.
func changeCardState(st brain.ForgeChangeStatus) string {
	switch st {
	case brain.ForgeStatusLanded:
		return "delivered"
	case brain.ForgeStatusReady:
		return "ready"
	case brain.ForgeStatusGate, brain.ForgeStatusConflict:
		return "waiting"
	case brain.ForgeStatusFailed:
		return "failed"
	case brain.ForgeStatusAbandoned, brain.ForgeStatusDeclined:
		return "undone"
	}
	return "started"
}
