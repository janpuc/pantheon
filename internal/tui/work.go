package tui

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
)

// ForgeRow is one change as the server lists it: the change plus what its card shows.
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
	m.haptics.PreviewPattern("light")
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

// forgeSanctuaryState names the first running change and counts what waits, for the idle screen.
func (m Model) forgeSanctuaryState() (workingTitle string, waiting int) {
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
		m.setTranscriptFocus(true)
		m.blockIdx = idx
		m.autoScroll = false
		m.refreshViewportContent()
		m.scrollBlockIntoView()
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

// forgeCloneCommand is the git command that clones a Space over HTTPS.
func forgeCloneCommand(baseURL, spaceID string) string {
	base := defaultIfEmpty(strings.TrimRight(strings.TrimSpace(baseURL), "/"), "http://localhost:8080")
	return "git clone " + base + "/git/" + defaultIfEmpty(sanitizeSpaceSlug(spaceID), "space") + ".git"
}
