package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
)

// ForgeRow is one summary row of the Forge list. The full diff and files arrive with the
// detail call when a change is selected.
type ForgeRow struct {
	brain.ForgeChange
	FileCount   int    `json:"file_count"`
	Model       string `json:"model,omitempty"`
	Tier        string `json:"tier,omitempty"`
	RouteReason string `json:"route_reason,omitempty"`
	StepDone    int    `json:"step_done"`
	StepTotal   int    `json:"step_total"`
	CurrentStep string `json:"current_step,omitempty"`
	ElapsedMs   *int64 `json:"elapsed_ms,omitempty"`
}

type forgeRowMeta struct {
	FileCount, StepDone, StepTotal        int
	Model, Tier, RouteReason, CurrentStep string
}

// PlannedStep is one step of the worker plan, so pending steps can be drawn.
type PlannedStep struct {
	Seq    int    `json:"seq"`
	Phase  string `json:"phase"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

// XRaySummary is the honest headline of an X-Ray: counts and who observed them.
type XRaySummary struct {
	Counts     map[string]int `json:"counts"`
	Blocked    int            `json:"blocked"`
	Landlock   string         `json:"landlock"`
	ObservedBy string         `json:"observed_by"`
}

type (
	forgeChangesMsg struct {
		rows []ForgeRow
		err  error
	}
	forgeDetailMsg struct {
		id     string
		change *brain.ForgeChange
		err    error
	}
	forgeRunStepsMsg struct {
		runID  string
		steps  []brain.RunStep
		steers []brain.RunSteer
		plan   []PlannedStep
		run    *brain.Run
		err    error
	}
	forgeXRayMsg struct {
		changeID string
		events   []brain.ForgeXRayEvent
		summary  *XRaySummary
		err      error
	}
)

// forgePrompt is the single inline input of the Forge: ask, steer, fork, export, filter.
type forgePrompt struct {
	kind, input string
	stepNum     int
}

var defaultStepPlan = []PlannedStep{
	{1, "sandbox", "Sandbox", "claim a sandbox with the Space code"},
	{2, "generate", "Generate code", "write the change"},
	{3, "verify", "Verify", "run the sensors"},
	{4, "finish", "Finish", "title, summary and diff"},
}

func (m Model) forgeChangeLabel(ch brain.ForgeChange) string {
	if m.project == ch.SpaceID {
		return defaultIfEmpty(brain.ForgeDisplayID(ch.Number), ch.ID)
	}
	return ch.QualifiedDisplayID()
}

func (m Model) forgeChangeByID(id string) *brain.ForgeChange {
	if id == "" {
		return nil
	}
	if i := slices.IndexFunc(m.forgeChanges, func(ch brain.ForgeChange) bool { return ch.ID == id }); i >= 0 {
		return &m.forgeChanges[i]
	}
	return nil
}

func (m Model) forgeChangeForRun(runID string) *brain.ForgeChange {
	if runID == "" {
		return nil
	}
	if i := slices.IndexFunc(m.forgeChanges, func(ch brain.ForgeChange) bool { return ch.RunID == runID }); i >= 0 {
		return &m.forgeChanges[i]
	}
	return nil
}

func (m Model) selectedForgeChange() *brain.ForgeChange {
	ch := m.forgeChangeByID(m.forgeSel)
	if ch != nil && forgeMatchesFilter(*ch, strings.ToLower(m.forgeFilterText)) {
		return ch
	}
	return nil
}

func forgeMatchesFilter(ch brain.ForgeChange, filter string) bool {
	return filter == "" || strings.Contains(strings.ToLower(forgeDisplayTitle(ch)+" "+ch.QualifiedDisplayID()+" "+string(ch.Status)), filter)
}

// forgeFull returns the selected change with its diff and files when the detail has arrived.
func (m Model) forgeFull(ch brain.ForgeChange) brain.ForgeChange {
	if d := m.forgeDetail[ch.ID]; d != nil && !d.UpdatedAt.Before(ch.UpdatedAt) {
		full := *d
		full.Status, full.Gate, full.StatusReason = ch.Status, ch.Gate, ch.StatusReason
		return full
	}
	return ch
}

func (m Model) forgeChangeModel(ch brain.ForgeChange) string {
	if meta, ok := m.forgeMeta[ch.ID]; ok && meta.Model != "" {
		return meta.Model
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

func (m Model) forgeStepProgress(ch brain.ForgeChange) (done, total int) {
	if meta, ok := m.forgeMeta[ch.ID]; ok && meta.StepTotal > 0 {
		return meta.StepDone, meta.StepTotal
	}
	return 0, 0
}

func phaseLabel(phase, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(phase)) {
	case "sandbox":
		return "Sandbox"
	case "generate", "code", "plan":
		return "Generate code"
	case "verify", "audit":
		return "Verify"
	case "finish", "finalize":
		return "Finish"
	}
	return defaultIfEmpty(strings.ReplaceAll(strings.TrimSpace(fallback), "_", " "), "Step")
}

func canonicalPhase(phase string) string {
	switch strings.ToLower(strings.TrimSpace(phase)) {
	case "generate", "code", "plan", "steering":
		return "generate"
	case "verify", "audit":
		return "verify"
	case "finish", "finalize":
		return "finish"
	case "sandbox":
		return "sandbox"
	}
	return strings.ToLower(strings.TrimSpace(phase))
}

func (m Model) forgeCurrentStepLabel(ch brain.ForgeChange) string {
	if meta, ok := m.forgeMeta[ch.ID]; ok && meta.CurrentStep != "" {
		return phaseLabel(meta.CurrentStep, meta.CurrentStep)
	}
	if m.status != nil {
		if st, ok := m.status.ActiveRunSteps[ch.RunID]; ok {
			return phaseLabel(st.Phase, st.StepName)
		}
	}
	return ""
}

// forgeGateAsk is the short form of what a change that needs the user is asking.
func (m Model) forgeGateAsk(ch brain.ForgeChange) string {
	if ch.Status == brain.ForgeStatusConflict {
		return "resolve the conflict"
	}
	if ch.Gate != nil {
		for _, opt := range ch.Gate.Options {
			if opt.Key == "approve" && opt.Model != "" {
				return "approve " + pick(strings.EqualFold(opt.Tier, "frontier"), "Frontier ", "") + "(" + m.displayModelName(opt.Model) + ")?"
			}
		}
		return clipText(sanitizeForgeDisplayText(ch.Gate.Question), 48)
	}
	return "a decision is waiting"
}

// forgeGlyph is the one glyph vocabulary of both surfaces.
func (m Model) forgeGlyph(status brain.ForgeChangeStatus) string {
	switch status {
	case brain.ForgeStatusForging:
		return m.theme.CyanPill.Render(m.pulse())
	case brain.ForgeStatusFrozen:
		return m.theme.HoverBold.Render("❄")
	case brain.ForgeStatusGate, brain.ForgeStatusConflict:
		return m.theme.AmberPill.Render("◆")
	case brain.ForgeStatusReady:
		return m.theme.BadgeOK.Render("◇")
	case brain.ForgeStatusLanded:
		return m.theme.MetaText.Render("○")
	case brain.ForgeStatusFailed:
		return m.theme.BadgeErr.Render("✕")
	default:
		return m.theme.BadgeErr.Render("⊘")
	}
}

func (m Model) forgeBadge(status brain.ForgeChangeStatus) string {
	switch status {
	case brain.ForgeStatusForging:
		return m.theme.CyanPill.Render(m.pulse() + " RUNNING")
	case brain.ForgeStatusFrozen:
		return m.theme.HoverBold.Render("❄ FROZEN")
	case brain.ForgeStatusGate:
		return m.theme.AmberPill.Render("◆ NEEDS YOU")
	case brain.ForgeStatusConflict:
		return m.theme.AmberPill.Render("◆ CONFLICT")
	case brain.ForgeStatusReady:
		return m.theme.BadgeOK.Render("◇ READY")
	case brain.ForgeStatusLanded:
		return m.theme.MetaText.Render("○ LANDED")
	case brain.ForgeStatusFailed:
		return m.theme.BadgeErr.Render("✕ FAILED")
	case brain.ForgeStatusDeclined:
		return m.theme.BadgeErr.Render("⊘ DECLINED")
	default:
		return m.theme.BadgeErr.Render("⊘ ABANDONED")
	}
}

func forgeStatusStyle(theme Theme, status brain.ForgeChangeStatus, frame int) (glyph, badge string) {
	m := Model{theme: theme, animFrame: frame, focused: true}
	return m.forgeGlyph(status), m.forgeBadge(status)
}

// forgeGroup orders changes by what they need: you first, then running work, then landed
// history, and abandoned or failed changes folded at the end.
func forgeGroup(status brain.ForgeChangeStatus) int {
	switch status {
	case brain.ForgeStatusGate, brain.ForgeStatusConflict, brain.ForgeStatusReady:
		return 0
	case brain.ForgeStatusForging, brain.ForgeStatusFrozen:
		return 1
	case brain.ForgeStatusLanded:
		return 2
	default:
		return 3
	}
}

const (
	fgChange = iota
	fgHeader
	fgFold
)

type forgeGraphRow struct {
	kind  int
	id    string
	label string
}

// forgeRows builds the graph: one row per change, grouped by need, filtered by the mounted
// Space and the filter text, with dead changes folded behind one row.
func (m Model) forgeRows() []forgeGraphRow {
	filter := strings.ToLower(strings.TrimSpace(m.forgeFilterText))
	now := m.now()
	groupNames := []string{"Needs you", "Running", "Landed", "Abandoned and failed"}
	var rows []forgeGraphRow
	lastGroup, dead := -1, 0
	for _, ch := range m.forgeChanges {
		if !forgeMatchesFilter(ch, filter) {
			continue
		}
		g := forgeGroup(ch.Status)
		if g == 3 && !m.forgeShowAbandoned && filter == "" {
			dead++
			continue
		}
		if g != lastGroup {
			label := groupNames[g]
			if g == 2 {
				label = pick(now.Sub(ch.UpdatedAt) < 24*time.Hour, "Landed today", "Landed earlier")
			}
			rows, lastGroup = append(rows, forgeGraphRow{kind: fgHeader, label: label}), g
		}
		rows = append(rows, forgeGraphRow{kind: fgChange, id: ch.ID})
	}
	if dead > 0 {
		rows = append(rows, forgeGraphRow{kind: fgFold, id: "fold", label: fmt.Sprintf("⊘ %d abandoned and failed", dead)})
	} else if m.forgeShowAbandoned && lastGroup == 3 {
		rows = append(rows, forgeGraphRow{kind: fgFold, id: "fold", label: "fold abandoned and failed"})
	}
	return rows
}

func (m Model) forgeSelectable() []string {
	var ids []string
	for _, r := range m.forgeRows() {
		if r.kind != fgHeader {
			ids = append(ids, r.id)
		}
	}
	return ids
}

// applyForgeRows stores a fresh list in display order and keeps the selection on the same
// change. With no recent cursor move it selects what needs the user, else the newest run.
func (m *Model) applyForgeRows(rows []ForgeRow) {
	changes := make([]brain.ForgeChange, 0, len(rows))
	meta := make(map[string]forgeRowMeta, len(rows))
	for _, r := range rows {
		changes = append(changes, r.ForgeChange)
		meta[r.ID] = forgeRowMeta{r.FileCount, r.StepDone, r.StepTotal, r.Model, r.Tier, r.RouteReason, r.CurrentStep}
	}
	slices.SortStableFunc(changes, func(a, b brain.ForgeChange) int {
		if ga, gb := forgeGroup(a.Status), forgeGroup(b.Status); ga != gb {
			return ga - gb
		}
		if forgeGroup(a.Status) == 0 && (a.Status == brain.ForgeStatusReady) != (b.Status == brain.ForgeStatusReady) {
			return pick(a.Status == brain.ForgeStatusReady, 1, -1)
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	prevRunning := map[string]bool{}
	for _, ch := range m.forgeChanges {
		prevRunning[ch.ID] = true
	}
	m.forgeChanges, m.forgeMeta = changes, meta
	if m.forgePendingSelectID != "" {
		if m.forgeChangeByID(m.forgePendingSelectID) != nil {
			m.forgeSel, m.forgeScroll, m.forgeTab = m.forgePendingSelectID, 0, forgeTabAuto
		}
		m.forgePendingSelectID = ""
	}
	idle := m.forgeLastMoveAt.IsZero() || m.now().Sub(m.forgeLastMoveAt) > 60*time.Second
	if idle && m.forgeLoadedOnce {
		for _, ch := range changes {
			if ch.Status == brain.ForgeStatusForging && !prevRunning[ch.ID] {
				m.forgeSel, m.forgeScroll, m.forgeTab = ch.ID, 0, forgeTabAuto
				break
			}
		}
	}
	if m.forgeSel != "fold" && m.forgeChangeByID(m.forgeSel) == nil {
		m.forgeSel = ""
		if ids := m.forgeSelectable(); len(ids) > 0 {
			m.forgeSel = ids[0]
		}
	}
}

func (m Model) effectiveForgeTab(ch brain.ForgeChange) forgeInspectorTab {
	if m.forgeTab != forgeTabAuto {
		return m.forgeTab
	}
	switch ch.Status {
	case brain.ForgeStatusReady, brain.ForgeStatusLanded, brain.ForgeStatusConflict:
		return forgeTabDiff
	default:
		return forgeTabSteps
	}
}

func (m Model) forgeInlinePromptActive() bool { return m.forgePrompt.kind != "" }
func (m Model) forgeComposerFocused() bool {
	return m.activeTab == TabChanges && (m.forgePrompt.kind == "ask" || m.forgePrompt.kind == "steer" || m.forgePrompt.kind == "steer_now")
}
func (m *Model) blurForgeComposer()     { m.forgePrompt = forgePrompt{} }
func (m *Model) clearForgeInlineModes() { m.forgePrompt = forgePrompt{} }

func (m Model) forgeComposerLabel() string {
	sel := m.selectedForgeChange()
	switch m.forgePrompt.kind {
	case "steer":
		return "steer at the next step"
	case "steer_now":
		return "steer now, the current model call restarts"
	case "ask":
		if sel != nil {
			return "ask about " + m.forgeChangeLabel(*sel)
		}
	}
	return ""
}

func (m Model) forgeComposerChip() string {
	sel := m.selectedForgeChange()
	id := ""
	if sel != nil {
		id = " " + m.forgeChangeLabel(*sel)
	}
	return pick(m.forgePrompt.kind == "ask", "ask", "steer") + id
}

// forgeLayoutMode decides how graph and inspector share the body.
// 0 split, 1 stacked, 2 drill down.
func (m Model) forgeLayoutMode() int {
	w, h := m.dims()
	switch {
	case w < 80 || h < 18:
		return 2
	case w < 96:
		return 1
	}
	return 0
}

func (m Model) forgeGraphWidth() int {
	w, _ := m.dims()
	return pick(w >= 140, 46, pick(w >= 120, 44, 36))
}

// forgeStateActions lists the actions of a change in hint order, the primary one first.
func forgeStateActions(ch brain.ForgeChange) []string {
	switch ch.Status {
	case brain.ForgeStatusForging:
		return []string{"forge_steer", "forge_steer_now", "forge_freeze", "forge_fork", "forge_cancel"}
	case brain.ForgeStatusGate:
		return []string{"forge_approve", "forge_retry", "forge_decline", "forge_fork", "forge_abandon"}
	case brain.ForgeStatusConflict:
		return []string{"forge_retry", "forge_fork", "forge_abandon"}
	case brain.ForgeStatusReady:
		return []string{"forge_land", "forge_fork", "forge_freeze", "forge_export", "forge_abandon"}
	case brain.ForgeStatusFrozen:
		return []string{"forge_freeze", "forge_fork", "forge_export", "forge_abandon"}
	case brain.ForgeStatusLanded:
		return []string{"forge_undo", "forge_fork", "forge_export", "forge_clone"}
	default:
		return []string{"forge_retry", "forge_retry_other", "forge_fork"}
	}
}

// forgeHints returns the action hints of the selection, primary first, and the
// navigation hints with the guarded action set apart on the right.
func (m Model) forgeHints() (actions, nav []keyHint) {
	if m.forgePrompt.kind != "" {
		return nil, []keyHint{{id: "hint:send", key: "⏎", label: pick(m.forgePrompt.kind == "filter", "keep", "send")}, {id: "hint:close", key: "Esc", label: "cancel"}}
	}
	sel := m.selectedForgeChange()
	if sel != nil {
		for i, action := range forgeStateActions(*sel) {
			spec, _ := m.keys.Spec(action)
			h := keyHint{id: "hint:" + action, key: displayKey(m.keys.First(action)), label: spec.Hint, primary: i == 0, warn: spec.Guarded}
			switch {
			case action == "forge_freeze" && sel.Status == brain.ForgeStatusFrozen:
				h.label = "resume"
			case action == "forge_retry" && sel.Status == brain.ForgeStatusConflict:
				h.label = "Resolve"
			case action == "forge_approve" && sel.Gate != nil:
				for _, opt := range sel.Gate.Options {
					if opt.Key == "approve" && opt.Model != "" {
						h.label = "Approve " + m.displayModelName(opt.Model)
					}
				}
			}
			if spec.Guarded && i > 0 {
				nav = append(nav, h)
				continue
			}
			actions = append(actions, h)
		}
	}
	if m.forgeZoomed {
		nav = append(nav, keyHint{id: "hint:forge_back", key: "Esc", label: "back"})
	} else if w, _ := m.dims(); w >= 100 || sel == nil {
		open := "open"
		nav = append(nav, keyHint{id: "hint:forge_move", key: "j/k", label: "move"}, keyHint{id: "hint:forge_open", key: "⏎", label: open})
	}
	if !m.forgeZoomed {
		nav = append(nav, keyHint{id: "hint:close", key: "Esc", label: "close"})
	}
	nav = append(nav, m.hintFor("help", ""))
	return actions, nav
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

func (m Model) cmdFetchForgeDetail(id string) tea.Cmd {
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		ch, err := client.GetForgeChange(ctx, id)
		return forgeDetailMsg{id: id, change: ch, err: err}
	})
}

func (m Model) cmdFetchForgeRunSteps(runID string) tea.Cmd {
	id := strings.TrimSpace(runID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		out, err := apiDo[struct {
			Steps  []brain.RunStep  `json:"steps"`
			Steers []brain.RunSteer `json:"steers"`
			Plan   []PlannedStep    `json:"step_plan"`
		}](client, ctx, http.MethodGet, "/api/v1/runs/"+url.PathEscape(id)+"/steps", nil)
		if err != nil {
			return forgeRunStepsMsg{runID: id, err: err}
		}
		run, _ := apiDo[*brain.Run](client, ctx, http.MethodGet, "/api/v1/runs/"+url.PathEscape(id), nil)
		return forgeRunStepsMsg{runID: id, steps: out.Steps, steers: out.Steers, plan: out.Plan, run: run}
	})
}

func (m Model) cmdFetchForgeXRay(changeID string) tea.Cmd {
	id := strings.TrimSpace(changeID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		out, err := apiDo[struct {
			Events  []brain.ForgeXRayEvent `json:"events"`
			Summary *XRaySummary           `json:"summary"`
		}](client, ctx, http.MethodGet, "/api/v1/forge/changes/"+url.PathEscape(id)+"/xray", nil)
		return forgeXRayMsg{changeID: id, events: out.Events, summary: out.Summary, err: err}
	})
}

func (m Model) cmdForgePost(id, action string, body any, note string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		err := client.post(ctx, "/api/v1/forge/changes/"+url.PathEscape(id)+"/"+action, body)
		return forgeActionDoneMsg{action: action, changeID: id, note: note, err: err}
	})
}

// maybePrefetchForgeDetails loads what the inspector of the selected change needs.
func (m *Model) maybePrefetchForgeDetails() tea.Cmd {
	sel := m.selectedForgeChange()
	if sel == nil || m.client == nil {
		return nil
	}
	var cmds []tea.Cmd
	if d := m.forgeDetail[sel.ID]; d == nil || d.UpdatedAt.Before(sel.UpdatedAt) {
		cmds = append(cmds, m.cmdFetchForgeDetail(sel.ID))
	}
	tab := m.effectiveForgeTab(*sel)
	if strings.TrimSpace(sel.RunID) != "" && (tab == forgeTabSteps || sel.Status == brain.ForgeStatusForging || sel.Status == brain.ForgeStatusGate) {
		cmds = append(cmds, m.cmdFetchForgeRunSteps(sel.RunID))
	}
	if sel.Status == brain.ForgeStatusFrozen {
		cmds = append(cmds, m.cmdFetchForgeCheckpoints(sel.ID))
	}
	if tab == forgeTabXRay {
		if m.forgeXRayChangeID != sel.ID {
			m.forgeXRayEvents, m.forgeXRaySummary, m.forgeXRayChangeID = nil, nil, sel.ID
			m.forgeXRayLoading, m.forgeXRayFailed = false, false
		}
		if !m.forgeXRayLoading {
			m.forgeXRayLoading = true
			cmds = append(cmds, m.cmdFetchForgeXRay(sel.ID))
		}
		if runID := strings.TrimSpace(sel.RunID); runID != "" {
			if m.forgeTraceRunID != runID {
				m.forgeTraceSpans, m.forgeTraceRunID, m.forgeTraceLoading = nil, runID, true
			}
			cmds = append(cmds, m.cmdFetchForgeTrace(runID))
		}
	}
	return batchNonNil(cmds...)
}

// openForgeOnChange opens the change history with one change selected.
func (m Model) openForgeOnChange(id string) (tea.Model, tea.Cmd) {
	m.closeAllOverlays()
	if ch := m.forgeChangeByID(id); ch != nil {
		m.forgeSel, m.forgeScroll, m.forgeTab = ch.ID, 0, forgeTabAuto
		if forgeGroup(ch.Status) == 3 {
			m.forgeShowAbandoned = true
		}
	} else if ch := m.forgeChangeForRun(id); ch != nil {
		m.forgeSel, m.forgeScroll, m.forgeTab = ch.ID, 0, forgeTabAuto
	} else if id != "" {
		m.forgePendingSelectID = id
	}
	return m.switchTab(TabChanges, false)
}

// resolveDispatch fills a dispatch row of the transcript from the live Forge state.
func (m Model) resolveDispatch(d DispatchRef) DispatchRef {
	ch := m.forgeChangeByID(d.ChangeID)
	if ch == nil {
		ch = m.forgeChangeForRun(d.RunID)
	}
	if ch == nil {
		return d
	}
	d.ChangeID, d.Title, d.SpaceID, d.Status = ch.ID, forgeDisplayTitle(*ch), ch.SpaceID, string(ch.Status)
	d.Number, d.DisplayID = ch.Number, brain.ForgeDisplayID(ch.Number)
	d.Model = defaultIfEmpty(m.forgeChangeModel(*ch), d.Model)
	switch ch.Status {
	case brain.ForgeStatusReady, brain.ForgeStatusLanded:
		plain, _ := forgeDiffStats(m.theme, *ch)
		if n := m.forgeMeta[ch.ID].FileCount; n > 0 && plain != "" {
			plain += " in " + pluralize(n, "file", "files")
		}
		d.Detail = plain
	case brain.ForgeStatusGate, brain.ForgeStatusConflict:
		d.Detail = m.forgeGateAsk(*ch)
	case brain.ForgeStatusForging:
		d.Detail = m.runCardNow(RunCardView{RunID: ch.RunID}, ch)
	}
	return d
}

// RenderForgeView renders the Forge body: graph and inspector, the inline prompt when one
// is open, at the layout the terminal size allows.
func RenderForgeView(theme Theme, m *Model, width, height int) (string, forgeViewMeta) {
	var meta forgeViewMeta
	bodyH := height
	var promptRows []string
	if m.forgePrompt.kind != "" {
		promptRows = m.renderForgePrompt(width)
		bodyH = max(1, height-len(promptRows))
	}
	rows := m.forgeRows()
	if len(m.forgeChanges) == 0 && m.forgeFilterText == "" {
		msg := pick(m.forgeLoadedOnce, "No changes yet. Ask for something to be built, or use /build in a Space.", "Loading changes")
		lines := padLinesTo([]string{"", " " + theme.MetaText.Render(clipText(msg, width-2))}, bodyH, "")
		return strings.Join(append(lines, promptRows...), "\n"), meta
	}
	sel := m.selectedForgeChange()
	mode := m.forgeLayoutMode()
	var lines []string
	switch {
	case m.forgeFilterText != "" && len(rows) == 0:
		lines = m.renderForgeGraph(rows, width, bodyH, bodyH, &meta, 0)
	case mode == 0:
		gw := m.forgeGraphWidth()
		graph := m.renderForgeGraph(rows, gw, bodyH, bodyH, &meta, 0)
		insp := m.renderForgeInspector(sel, width-gw-1, bodyH, &meta, gw+1, 0)
		for i := 0; i < bodyH; i++ {
			l, r := "", ""
			if i < len(graph) {
				l = graph[i]
			}
			if i < len(insp) {
				r = insp[i]
			}
			l = clampPaneLine(l, gw)
			lines = append(lines, l+strings.Repeat(" ", max(0, gw-ansi.StringWidth(l)))+theme.Divider.Render("│")+clampPaneLine(r, width-gw-1))
		}
	case mode == 1 && !m.forgeZoomed:
		_, h := m.dims()
		graphH := pick(m.forgeGraphOpen, min(len(rows), max(3, bodyH/2)), pick(h < 24, 1, 3))
		graph := m.renderForgeGraph(rows, width, graphH, graphH, &meta, 0)
		lines = append(lines, graph...)
		lines = append(lines, theme.Rule(width))
		lines = append(lines, m.renderForgeInspector(sel, width, max(1, bodyH-len(graph)-1), &meta, 0, len(graph)+1)...)
	case m.forgeZoomed && sel != nil:
		lines = m.renderForgeInspector(sel, width, bodyH, &meta, 0, 0)
	default:
		lines = m.renderForgeGraph(rows, width, bodyH, bodyH, &meta, 0)
	}
	lines = padLinesTo(lines, bodyH, "")[:bodyH]
	return strings.Join(append(lines, promptRows...), "\n"), meta
}

type forgeZone struct {
	id     string
	y      int
	x1, x2 int
}

// forgeViewMeta carries the click targets and the scroll range of the last render.
type forgeViewMeta struct {
	zones                      []forgeZone
	maxScroll                  int
	graphW, graphH             int
	graphStart, graphMaxScroll int
}

func (m Model) renderForgePrompt(width int) []string {
	labels := map[string]string{
		"ask": m.forgeComposerLabel(), "steer": m.forgeComposerLabel(), "steer_now": m.forgeComposerLabel(),
		"fork":        fmt.Sprintf("fork from step %d, ↑↓ change the step, optional model | note", m.forgePrompt.stepNum),
		"export":      "export to a folder on this machine",
		"filter":      "filter the graph by title, id, Space or state",
		"retry_model": "retry on which model",
	}
	label := clipText(labels[m.forgePrompt.kind], max(8, width-8))
	rail := m.theme.Divider.Render("─") + " " + m.theme.BadgeInfo.Render(label) + " " + m.theme.Divider.Render(strings.Repeat("─", max(1, width-lipgloss.Width(label)-3)))
	chip := map[string]string{"ask": m.forgeComposerChip(), "steer": m.forgeComposerChip(), "steer_now": m.forgeComposerChip(), "fork": "fork", "export": "export", "filter": "/", "retry_model": "model"}[m.forgePrompt.kind]
	input := " " + m.theme.BadgeInfo.Render(chip) + " " + m.theme.BadgeInfo.Render("› ") + m.theme.TextStyle.Render(m.forgePrompt.input) + renderGhostCaret(m.theme)
	return []string{clampPaneLine(rail, width), clampPaneLine(input, width)}
}

// renderForgeGraph draws one row per change with a full row band on the selection.
// With fewer rows than changes it windows around the selection and says how many more there are.
func (m Model) renderForgeGraph(rows []forgeGraphRow, width, height, _ int, meta *forgeViewMeta, yOff int) []string {
	meta.graphW, meta.graphH = width, height
	var out []string
	if m.forgeFilterText != "" {
		query := sanitizeHumanText(m.forgeFilterText)
		out = append(out, " "+m.theme.MetaText.Render(clipText("Filter: "+query, width-2)))
		if len(rows) == 0 {
			return append(out, " "+m.theme.MetaText.Render(clipText("Nothing matches "+query, width-2)))
		}
		height = max(1, height-1)
	}
	selRow := 0
	for i, r := range rows {
		if r.kind != fgHeader && r.id == m.forgeSel {
			selRow = i
		}
	}
	start := 0
	if len(rows) > height {
		start = max(0, min(len(rows)-height, selRow-height/2))
		if height <= 3 {
			start = max(0, min(len(rows)-height, selRow))
		}
	}
	meta.graphMaxScroll = max(0, len(rows)-height)
	if m.forgeGraphScroll != nil {
		start = min(*m.forgeGraphScroll, meta.graphMaxScroll)
	}
	meta.graphStart = start
	end := min(len(rows), start+height)
	// A group title never ends the visible list on its own: its rows go to the counter.
	if end < len(rows) && end-1 > start && rows[end-1].kind == fgHeader {
		end--
	}
	now := m.now()
	more := 0
	for _, r := range rows[end:] {
		if r.kind != fgHeader {
			more++
		}
	}
	tail := ""
	if more > 0 {
		tail = m.theme.MetaText.Render(fmt.Sprintf("+%d more, %s shows all ", more, displayKey(m.keys.First("forge_toggle_graph"))))
	}
	for i := start; i < end; i++ {
		r := rows[i]
		y := yOff + len(out)
		rowW := width
		if i == end-1 && tail != "" {
			rowW = max(8, width-lipgloss.Width(tail)-2)
		}
		switch r.kind {
		case fgHeader:
			out = append(out, " "+m.theme.MetaText.Render(clipText(r.label, rowW-2)))
		case fgFold:
			selected := m.forgeSel == "fold"
			action := m.theme.KeyCap.Render(displayKey(m.keys.First("forge_show_abandoned"))) + m.theme.MetaText.Render(pick(m.forgeShowAbandoned, " fold ", " show "))
			line := pick(selected, m.theme.UserEdgeAccent, " ") + " " + m.theme.MetaText.Render(clipText(r.label, rowW-lipgloss.Width(action)-3))
			out = append(out, rowWithRight(line, action, rowW))
			meta.zones = append(meta.zones, forgeZone{"forge:row:fold", y, 0, width})
		default:
			ch := m.forgeChangeByID(r.id)
			if ch == nil {
				continue
			}
			selected, hov := ch.ID == m.forgeSel, m.forgeHoverTarget == "forge:row:"+ch.ID
			fact := ""
			switch ch.Status {
			case brain.ForgeStatusForging:
				if done, total := m.forgeStepProgress(*ch); total > 0 {
					fact = fmt.Sprintf("%d/%d", min(total, done+1), total)
				}
			case brain.ForgeStatusGate, brain.ForgeStatusConflict:
				held := ch.UpdatedAt
				if ch.StatusChangedAt != nil {
					held = *ch.StatusChangedAt
				}
				fact = strings.TrimSuffix(formatAgo(held, now), " ago")
			case brain.ForgeStatusReady:
				fact, _ = forgeDiffStats(m.theme, *ch)
			default:
				fact = strings.TrimSuffix(formatAgo(ch.UpdatedAt, now), " ago")
			}
			label := m.forgeChangeLabel(*ch)
			if m.project != ch.SpaceID && ch.Number > 0 {
				number := brain.ForgeDisplayID(ch.Number)
				label = clipText(ch.SpaceID, max(4, rowW/2-4-lipgloss.Width(number))) + " " + number
			}
			label = fmt.Sprintf("%-4s", label)
			titleW := max(6, rowW-2-2-lipgloss.Width(label)-1-lipgloss.Width(fact)-2)
			title := clipText(forgeDisplayTitle(*ch), titleW)
			if selected || hov {
				left := pick(selected, m.theme.UserEdgeAccent, m.theme.RowBand.Render(" ")) + m.theme.RowBand.Render(" ") + rebandGlyph(m, ch.Status) + m.theme.RowBand.Render(" ") + m.theme.RowBandAccent.Render(label) + m.theme.RowBand.Render(" ") + m.theme.RowBandBold.Render(title)
				fill := max(1, rowW-ansi.StringWidth(left)-lipgloss.Width(fact)-1)
				out = append(out, left+m.theme.RowBand.Render(strings.Repeat(" ", fill))+m.theme.RowBandMeta.Render(fact+" "))
			} else {
				left := "  " + m.forgeGlyph(ch.Status) + " " + m.theme.KeyCap.Render(label) + " " + m.theme.TextStyle.Render(title)
				out = append(out, rowWithRight(left, m.theme.MetaText.Render(fact+" "), rowW))
			}
			meta.zones = append(meta.zones, forgeZone{"forge:row:" + ch.ID, y, 0, width})
		}
	}
	if tail != "" && len(out) > 0 {
		out[len(out)-1] = rowWithRight(out[len(out)-1], tail, width)
	}
	return out
}

func rebandGlyph(m Model, status brain.ForgeChangeStatus) string {
	plain := ansi.Strip(m.forgeGlyph(status))
	switch status {
	case brain.ForgeStatusGate, brain.ForgeStatusConflict:
		return m.theme.RowBandWarn.Bold(true).Render(plain)
	default:
		return m.theme.RowBandAccent.Render(plain)
	}
}

// renderForgeInspector draws the inspector: badge and full title, facts, a summary or the
// Decision card, the tab row directly above the body it switches, and the body.
func (m Model) renderForgeInspector(sel *brain.ForgeChange, width, height int, meta *forgeViewMeta, xOff, yOff int) []string {
	if sel == nil {
		msg := "Select a change to inspect it."
		if m.forgeSel == "fold" {
			key := displayKey(m.keys.First("forge_show_abandoned"))
			msg = "Abandoned and failed changes are " + pick(m.forgeShowAbandoned, "visible. Press "+key+" to fold them.", "folded. Press "+key+" to show them.")
		}
		return []string{"", " " + m.theme.MetaText.Render(clipText(msg, width-2))}
	}
	_, termH := m.dims()
	ch := m.forgeFull(*sel)
	innerW := max(16, width-2)
	var head []string
	title := forgeDisplayTitle(ch)
	badge := m.forgeBadge(ch.Status)
	label := m.theme.KeyCap.Render(m.forgeChangeLabel(ch)) + " "
	if m.forgeZoomed && m.forgeLayoutMode() != 0 {
		pos, total := 0, 0
		for _, id := range m.forgeSelectable() {
			if id != "fold" {
				total++
				if id == sel.ID {
					pos = total
				}
			}
		}
		left := " " + m.theme.MetaText.Render("‹") + " " + m.forgeGlyph(sel.Status) + " " + label + " "
		right := m.theme.MetaText.Render(fmt.Sprintf("%d of %d ", pos, total))
		head = append(head, rowWithRight(left+m.theme.AsstLabel.Render(clipText(title, width-lipgloss.Width(left)-lipgloss.Width(right)-1)), right, width))
	} else {
		titleW := max(10, innerW-lipgloss.Width(badge)-lipgloss.Width(label)-3)
		titleLines := wrapPlainLines(title, titleW)
		head = append(head, rowWithRight(" "+badge+"  "+m.theme.AsstLabel.Render(titleLines[0]), label, width))
		if len(titleLines) > 1 {
			head = append(head, " "+strings.Repeat(" ", lipgloss.Width(badge)+2)+m.theme.AsstLabel.Render(clipText(strings.Join(titleLines[1:], " "), titleW)))
		}
	}
	head = append(head, " "+m.forgeFactsRow(ch, innerW))
	switch {
	case ch.Status == brain.ForgeStatusGate && ch.Gate != nil:
		head = append(head, "")
		head = append(head, m.renderDecisionCard(ch, width, meta, xOff, yOff+len(head))...)
		head = append(head, "")
	case ch.Status == brain.ForgeStatusAbandoned || ch.Status == brain.ForgeStatusFailed:
		reason := wrapPlainLines(m.forgeReasonLine(ch), innerW)
		for _, wl := range reason[:min(2, len(reason))] {
			head = append(head, " "+m.theme.WarnStyle.Render(wl))
		}
	case termH >= 24 && strings.TrimSpace(ch.Summary) != "":
		sum := wrapPlainLines(sanitizeHumanText(sanitizeForgeDisplayText(ch.Summary)), innerW)
		for i, wl := range sum[:min(2, len(sum))] {
			if i == 1 && len(sum) > 2 {
				wl = strings.TrimRight(ansi.Truncate(wl, innerW-2, ""), " ") + " " + clipMarker
			}
			head = append(head, " "+m.theme.MetaText.Render(wl))
		}
	}
	tab := m.effectiveForgeTab(ch)
	var body []string
	var tabNote string
	var fileOffsets []int
	if tab == forgeTabDiff {
		body, tabNote, fileOffsets = m.renderForgeDiffLines(ch, width)
	} else {
		body, tabNote = m.forgeTabBody(ch, tab, width)
	}
	bodyH := max(1, height-len(head)-1)
	maxScroll := max(0, len(body)-bodyH)
	if len(fileOffsets) > 1 {
		maxScroll = max(maxScroll, fileOffsets[len(fileOffsets)-1])
	}
	scroll := max(0, min(maxScroll, m.forgeScroll))
	if tab == forgeTabSteps && ch.Status == brain.ForgeStatusForging && m.forgeFollow {
		scroll = maxScroll
		tabNote = "following ↓"
	}
	meta.maxScroll = maxScroll
	if maxScroll > 0 && tabNote != "following ↓" {
		tabNote = strings.TrimSpace(tabNote + fmt.Sprintf("   %d%%", (scroll*100)/maxScroll))
	}
	head = append(head, m.renderForgeTabRow(ch, tab, tabNote, width, meta, xOff, yOff+len(head)))
	out := append(head, body[scroll:min(len(body), scroll+bodyH)]...)
	for i := range out {
		out[i] = clampPaneLine(out[i], width)
	}
	return out
}

// forgeReasonLine says who ended a change and why.
func (m Model) forgeReasonLine(ch brain.ForgeChange) string {
	reason := strings.TrimSpace(sanitizeForgeDisplayText(ch.StatusReason))
	if reason == "" {
		return "No status reason was recorded."
	}
	if ch.StatusChangedAt != nil && !strings.Contains(reason, ":") {
		reason = strings.TrimSuffix(reason, ".") + " at " + formatLocalClock(*ch.StatusChangedAt, m.now())
	}
	return reason
}

// forgeFactsRow is the fixed order facts row: model, tier, route reason, progress or diff
// counts, sensor result, age.
func (m Model) forgeFactsRow(ch brain.ForgeChange, width int) string {
	meta := m.forgeMeta[ch.ID]
	var fields []string
	left := width
	add := func(field string) bool {
		w := lipgloss.Width(field) + pick(len(fields) > 0, 2, 0)
		if field == "" || w > left {
			return false
		}
		fields, left = append(fields, field), left-w
		return true
	}
	add(m.theme.MetaText.Render(clipText(m.displayModelName(m.forgeChangeModel(ch)), width)))
	add(m.theme.MetaText.Render(tierLabel(meta.Tier)))
	if width >= 70 {
		add(m.theme.MetaText.Render(sanitizeForgeDisplayText(meta.RouteReason)))
	}
	switch ch.Status {
	case brain.ForgeStatusForging:
		if done, total := m.forgeStepProgress(ch); total > 0 {
			add(m.theme.MetaText.Render(fmt.Sprintf("step %d of %d", min(total, done+1), total)))
		}
		add(m.theme.MetaText.Render(formatLiveTimer(m.now().Sub(ch.CreatedAt)) + " elapsed"))
	default:
		if _, diff := forgeDiffStats(m.theme, ch); diff != "" {
			n := max(meta.FileCount, forgeFileCount(ch))
			if !add(diff + m.theme.MetaText.Render(pick(n > 0, " in "+pluralize(n, "file", "files"), ""))) {
				add(diff)
			}
		}
		add(m.forgeSensorSummary(ch))
		add(m.theme.MetaText.Render(formatAgo(ch.UpdatedAt, m.now())))
	}
	return strings.Join(fields, "  ")
}

func (m Model) forgeSensorSummary(ch brain.ForgeChange) string {
	if m.forgeRun == nil || m.forgeRun.ID != ch.RunID || m.forgeRun.Verdict == nil || len(m.forgeRun.Verdict.Sensors) == 0 {
		return ""
	}
	failed, ran := 0, 0
	for _, sv := range m.forgeRun.Verdict.Sensors {
		if sv.Status == "skipped" {
			continue
		}
		ran++
		if !sv.Passed {
			failed++
		}
	}
	switch {
	case ran == 0:
		return m.theme.MetaText.Render("no sensor ran")
	case failed > 0:
		return m.theme.BadgeErr.Render(fmt.Sprintf("%d of %d sensors failed", failed, ran))
	}
	return m.theme.BadgeOK.Render(pluralize(ran, "sensor passed", "sensors passed"))
}

// renderDecisionCard shows the full question, the cause per model, what is at stake and the
// answers with their price. Land is never offered on a change that needs a decision.
func (m Model) renderDecisionCard(ch brain.ForgeChange, width int, meta *forgeViewMeta, xOff, yOff int) []string {
	g := ch.Gate
	innerW := max(16, width-5)
	rail := " " + m.theme.AmberPill.Render("▌") + " "
	var out []string
	for i, wl := range wrapPlainLines(sanitizeForgeDisplayText(g.Question), innerW) {
		out = append(out, rail+pick(i == 0, m.theme.AsstLabel, m.theme.TextStyle).Render(wl))
	}
	for _, c := range g.Causes {
		name := m.displayModelName(c.Model)
		line := fmt.Sprintf("%-16s %s", clipText(name, 16), strings.TrimSpace(sanitizeForgeDisplayText(c.Reason)+pick(c.Attempts > 1, fmt.Sprintf(", %d attempts", c.Attempts), "")))
		for i, wl := range wrapPlainLines(line, innerW-2) {
			out = append(out, rail+"  "+pick(i == 0, m.theme.TextStyle, m.theme.MetaText).Render(wl))
		}
	}
	for _, wl := range wrapPlainLines(sanitizeForgeDisplayText(g.AtStake), innerW) {
		if wl != "" {
			out = append(out, rail+m.theme.MetaText.Render(wl))
		}
	}
	out = append(out, rail)
	var chips []string
	x := xOff + 3
	rowY := yOff + len(out)
	for _, opt := range g.Options {
		action := map[string]string{"approve": "forge_approve", "retry": "forge_retry", "decline": "forge_decline"}[opt.Key]
		if action == "" {
			continue
		}
		label := map[string]string{"approve": "Approve", "retry": "Retry", "decline": "Decline, keep parked"}[opt.Key]
		if opt.Model != "" {
			label += " " + m.displayModelName(opt.Model)
			if opt.PoolLeftPct != nil {
				pool := strings.TrimSpace(shortPoolName(opt.Pool) + " " + opt.PoolWindow)
				label += fmt.Sprintf(" (%s %d%% left)", pool, int(*opt.PoolLeftPct+0.5))
			}
		}
		key := displayKey(m.keys.First(action))
		plain := key + " " + label
		hov := m.forgeHoverTarget == "hint:"+action
		var chip string
		switch {
		case hov:
			chip = m.theme.HoverBold.Render(plain)
		case opt.Key == "approve":
			chip = m.theme.PrimaryChip.Render(" " + plain + " ")
			plain = " " + plain + " "
		default:
			chip = m.theme.KeyCap.Render(key) + " " + m.theme.TextStyle.Render(label)
		}
		meta.zones = append(meta.zones, forgeZone{"hint:" + action, rowY, x, x + lipgloss.Width(plain)})
		x += lipgloss.Width(plain) + 3
		chips = append(chips, chip)
	}
	out = append(out, clampPaneLine(rail+strings.Join(chips, "   "), width))
	return out
}

func (m Model) renderForgeTabRow(ch brain.ForgeChange, active forgeInspectorTab, note string, width int, meta *forgeViewMeta, xOff, y int) string {
	fileN := max(m.forgeMeta[ch.ID].FileCount, forgeFileCount(ch))
	stepNote := ""
	if m.forgeRunStepsID == ch.RunID && ch.RunID != "" {
		failed := 0
		for _, st := range m.forgeRunSteps {
			if st.Status == "failed" {
				failed++
			}
		}
		if done, total := m.forgeStepProgress(ch); total > 0 && ch.Status == brain.ForgeStatusForging {
			stepNote = fmt.Sprintf(" %d of %d", min(total, done+1), total)
		} else if failed > 0 {
			stepNote = fmt.Sprintf(" ✕%d", failed)
		}
	}
	xrayN := ""
	if m.forgeXRayChangeID == ch.ID && len(m.forgeXRayEvents) > 0 {
		xrayN = fmt.Sprintf(" %d", len(m.forgeXRayEvents))
	}
	tabs := []struct {
		tab    forgeInspectorTab
		action string
		label  string
	}{
		{forgeTabDiff, "forge_tab_diff", "Diff" + pick(fileN > 0, fmt.Sprintf(" %d", fileN), "")},
		{forgeTabSteps, "forge_tab_steps", "Steps" + stepNote},
		{forgeTabXRay, "forge_tab_xray", "X-Ray" + xrayN},
	}
	line, x := " ", xOff+1
	for i, t := range tabs {
		key := displayKey(m.keys.First(t.action))
		plain := key + " " + t.label
		st := pick(t.tab == active, m.theme.ActiveTabStyle, m.theme.MetaText)
		if m.forgeHoverTarget == "hint:"+t.action {
			st = m.theme.HoverBold
		}
		line += pick(t.tab == active, m.theme.KeyCap, m.theme.MetaText).Render(key) + " " + st.Render(t.label) + pick(i < len(tabs)-1, "    ", "")
		meta.zones = append(meta.zones, forgeZone{"hint:" + t.action, y, x, x + lipgloss.Width(plain)})
		x += lipgloss.Width(plain) + 4
	}
	return rowWithRight(line, m.theme.MetaText.Render(note)+" ", width)
}

func (m Model) forgeTabBody(ch brain.ForgeChange, tab forgeInspectorTab, width int) ([]string, string) {
	switch tab {
	case forgeTabSteps:
		return m.renderForgeSteps(ch, width), ""
	case forgeTabXRay:
		return m.renderForgeXRay(ch, width), ""
	default:
		return m.renderForgeDiff(ch, width)
	}
}

// forgeDiffFile is one file of a unified diff.
type forgeDiffFile struct {
	name       string
	adds, dels int
	isNew      bool
	lines      []string
}

// parseUnifiedDiff splits a git diff into files and counts their changes. Files without a
// changed line are dropped.
func parseUnifiedDiff(diff string) []forgeDiffFile {
	var files []forgeDiffFile
	var cur *forgeDiffFile
	flush := func() {
		if cur != nil && (cur.adds > 0 || cur.dels > 0) {
			files = append(files, *cur)
		}
		cur = nil
	}
	lines := strings.Split(strings.ReplaceAll(diff, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		ln := lines[i]
		switch {
		case strings.HasPrefix(ln, "diff --git "):
			flush()
			name := ""
			if fields := strings.Fields(ln); len(fields) >= 4 {
				name = strings.TrimPrefix(fields[3], "b/")
			}
			cur = &forgeDiffFile{name: name}
		// Forge emits bare unified headers. Require the paired paths and a hunk so
		// removed lines beginning with dashes still count as changes.
		case strings.HasPrefix(ln, "--- ") && i+2 < len(lines) && strings.HasPrefix(lines[i+1], "+++ ") && hunkHeaderRe.MatchString(lines[i+2]):
			flush()
			oldPath := strings.TrimPrefix(ln, "--- ")
			newPath := strings.TrimPrefix(lines[i+1], "+++ ")
			name := strings.TrimPrefix(newPath, "b/")
			if newPath == "/dev/null" {
				name = strings.TrimPrefix(oldPath, "a/")
			}
			cur = &forgeDiffFile{name: name, isNew: oldPath == "/dev/null"}
			i++
		case cur == nil || strings.HasPrefix(ln, `\ No newline`):
		case strings.HasPrefix(ln, "new file mode"):
			cur.isNew = true
		case len(cur.lines) == 0 && !strings.HasPrefix(ln, "@@") && !strings.HasPrefix(ln, "+") && !strings.HasPrefix(ln, "-"):
		case strings.HasPrefix(ln, "@@"):
			cur.lines = append(cur.lines, ln)
		case strings.HasPrefix(ln, "+"):
			cur.adds++
			cur.lines = append(cur.lines, ln)
		case strings.HasPrefix(ln, "-"):
			cur.dels++
			cur.lines = append(cur.lines, ln)
		default:
			cur.lines = append(cur.lines, ln)
		}
	}
	flush()
	return files
}

// forgeDiffFiles returns the files of a change from its diff, or from its file set when
// every file is new and no diff was recorded.
func forgeDiffFiles(ch brain.ForgeChange) []forgeDiffFile {
	if files := parseUnifiedDiff(ch.DiffText); len(files) > 0 {
		return files
	}
	var files []forgeDiffFile
	for _, name := range slices.Sorted(maps.Keys(ch.Files)) {
		f := forgeDiffFile{name: name, isNew: true}
		body := strings.Split(strings.TrimRight(ch.Files[name], "\n"), "\n")
		f.lines = append(f.lines, fmt.Sprintf("@@ -0,0 +1,%d @@", len(body)))
		for _, bl := range body {
			f.lines, f.adds = append(f.lines, "+"+bl), f.adds+1
		}
		files = append(files, f)
	}
	return files
}

// renderForgeDiff is the unified, coloured, signed diff: a file strip, one band row per
// file, hunk headers with the function name, one line number column, and a clip marker
// on long lines unless wrap is on. Side by side stays one key away.
func (m Model) renderForgeDiff(ch brain.ForgeChange, width int) ([]string, string) {
	lines, note, _ := m.renderForgeDiffLines(ch, width)
	return lines, note
}

// renderForgeDiffLines also returns the first body line of every file, for file jumps.
func (m Model) renderForgeDiffLines(ch brain.ForgeChange, width int) ([]string, string, []int) {
	if m.forgeSideBySide && strings.TrimSpace(ch.DiffAST) != "" && width >= 100 {
		return renderRichForgeDiff(m.theme, ch.DiffAST, width), "side by side   " + displayKey(m.keys.First("forge_diff_mode")) + " unified", nil
	}
	files := forgeDiffFiles(ch)
	note := "unified   " + displayKey(m.keys.First("forge_diff_mode")) + " side by side"
	if m.forgeDetail[ch.ID] == nil && len(files) == 0 && ch.Status != brain.ForgeStatusForging {
		return []string{" " + m.theme.MetaText.Render("Loading the diff")}, note, nil
	}
	if len(files) == 0 {
		msg := pick(ch.Status == brain.ForgeStatusForging, "No file has changed yet.", "This change has no diff.")
		return []string{" " + m.theme.MetaText.Render(msg)}, note, nil
	}
	innerW := max(20, width-2)
	var out []string
	var offsets []int
	cur := clampSlashIdx(m.forgeFileIdx, len(files))
	var strip []string
	for i, f := range files {
		counts := m.theme.DiffAdd.Render(fmt.Sprintf("+%d", f.adds)) + pick(f.dels > 0, " "+m.theme.DiffDel.Render(fmt.Sprintf("-%d", f.dels)), "")
		strip = append(strip, pick(i == cur, m.theme.AsstLabel, m.theme.MetaText).Render(f.name)+" "+counts)
	}
	stripLine := " " + strings.Join(strip, "   ")
	if ansi.StringWidth(stripLine) > innerW {
		stripLine = " " + strip[cur] + m.theme.MetaText.Render(fmt.Sprintf("   file %d of %d   %s %s", cur+1, len(files), displayKey(m.keys.First("forge_prev_section")), displayKey(m.keys.First("forge_next_section"))))
	}
	if len(files) > 1 {
		out = append(out, stripLine)
	}
	for _, f := range files {
		offsets = append(offsets, len(out))
		band := " " + f.name + "   " + fmt.Sprintf("+%d -%d", f.adds, f.dels) + pick(f.isNew, "   new file", "")
		out = append(out, m.theme.DiffFileBand.Render(band+strings.Repeat(" ", max(0, width-ansi.StringWidth(band)))))
		oldN, newN := 0, 0
		for _, ln := range f.lines {
			switch {
			case strings.HasPrefix(ln, "@@"):
				if mm := hunkHeaderRe.FindStringSubmatch(ln); mm != nil {
					fmt.Sscanf(mm[1], "%d", &oldN)
					fmt.Sscanf(mm[2], "%d", &newN)
				}
				ctx := ""
				if i := strings.LastIndex(ln, "@@"); i > 2 {
					ctx = strings.TrimSpace(ln[i+2:])
				}
				out = append(out, " "+m.theme.DiffHunk.Render("@@ "+clipText(strings.TrimSpace(ctx+pick(ctx != "", "  ", "")+fmt.Sprintf("line %d", newN)), innerW-4)))
			default:
				sign, text, num := " ", ln, newN
				st := m.theme.TextStyle
				switch {
				case strings.HasPrefix(ln, "+"):
					sign, text, st = "+", ln[1:], m.theme.DiffAdd
					newN++
				case strings.HasPrefix(ln, "-"):
					sign, text, st, num = "-", ln[1:], m.theme.DiffDel, oldN
					oldN++
				default:
					text = strings.TrimPrefix(ln, " ")
					oldN++
					newN++
				}
				text = strings.ReplaceAll(text, "\t", "    ")
				textW := max(8, innerW-9)
				gutter := m.theme.DiffGutter.Render(fmt.Sprintf(" %4d ", num)) + st.Render(sign) + "  "
				if m.forgeWrapDiff {
					for wi, chunk := range hardWrap(text, textW) {
						out = append(out, pick(wi == 0, gutter, strings.Repeat(" ", 9))+st.Render(chunk))
					}
					continue
				}
				if ansi.StringWidth(text) > textW {
					text = ansi.Truncate(text, textW-1, "") + clipMarker
				}
				out = append(out, gutter+st.Render(text))
			}
		}
	}
	return out, note, offsets
}

// hardWrap cuts a code line into chunks of at most width cells.
func hardWrap(s string, width int) []string {
	if ansi.StringWidth(s) <= width {
		return []string{s}
	}
	var out []string
	r := []rune(s)
	for len(r) > 0 {
		n, w := 0, 0
		for n < len(r) && w+lipgloss.Width(string(r[n])) <= width {
			w += lipgloss.Width(string(r[n]))
			n++
		}
		n = max(1, n)
		out, r = append(out, string(r[:n])), r[n:]
	}
	return out
}

// stepAttemptGroup folds repeated attempts of one model on one step into one row.
type stepAttemptGroup struct {
	model, summary, status string
	attempts               int
	totalMs                int64
	last                   brain.RunStep
}

// renderForgeSteps is the live window into a run: the plan with pending steps, attempts
// nested under their step and folded by model, the thinking tail and files of the running
// step, wait reasons, steer marks and one row per sensor.
func (m Model) renderForgeSteps(ch brain.ForgeChange, width int) []string {
	innerW := max(20, width-2)
	if ch.RunID == "" {
		return []string{" " + m.theme.MetaText.Render("This change was not built by a run.")}
	}
	if m.forgeRunStepsID != ch.RunID {
		return []string{" " + m.theme.MetaText.Render("Loading the steps")}
	}
	plan := m.forgeStepPlan
	if len(plan) == 0 {
		plan = defaultStepPlan
	}
	byPhase := map[string][]brain.RunStep{}
	var extra []string
	for _, st := range m.forgeRunSteps {
		p := canonicalPhase(st.Phase)
		if !slices.ContainsFunc(plan, func(ps PlannedStep) bool { return ps.Phase == p }) && !slices.Contains(extra, p) {
			extra = append(extra, p)
		}
		byPhase[p] = append(byPhase[p], st)
	}
	for _, p := range extra {
		plan = append(plan, PlannedStep{Seq: len(plan) + 1, Phase: p, Name: phaseLabel(p, p)})
	}
	now := m.now()
	running := ch.Status == brain.ForgeStatusForging
	var out []string
	reached := true
	for i, ps := range plan {
		seq := ps.Seq
		if seq <= 0 {
			seq = i + 1
		}
		steps := byPhase[ps.Phase]
		name := defaultIfEmpty(ps.Name, phaseLabel(ps.Phase, ps.Phase))
		if len(steps) == 0 {
			note := pick(reached && running, ps.Detail, pick(running, ps.Detail, "not reached"))
			out = append(out, rowWithRight(fmt.Sprintf(" %s %d  %s  %s", m.theme.MetaText.Render("◌"), seq, m.theme.MetaText.Render(fmt.Sprintf("%-14s", name)), m.theme.MetaText.Render(clipText(note, max(8, innerW-24)))), "", width))
			reached = false
			continue
		}
		if steps[0].Seq > 0 {
			seq = steps[0].Seq
		}
		var groups []stepAttemptGroup
		for _, st := range steps {
			sum := firstCleanLine(defaultIfEmpty(st.Summary, st.Detail))
			if st.Status == "failed" {
				sum = strings.Join(forgeFailureLines(defaultIfEmpty(st.Summary, st.Detail), 1), "")
			}
			if n := len(groups); n > 0 && groups[n-1].model == st.Model && groups[n-1].status == st.Status && (st.Status != "failed" || groups[n-1].summary == sum) {
				groups[n-1].attempts++
				groups[n-1].totalMs += st.ElapsedMs
				groups[n-1].last = st
				continue
			}
			groups = append(groups, stepAttemptGroup{model: st.Model, summary: sum, status: st.Status, attempts: 1, totalMs: st.ElapsedMs, last: st})
		}
		last := steps[len(steps)-1]
		glyph := m.theme.BadgeOK.Render("✓")
		var totalMs int64
		for _, st := range steps {
			totalMs += st.ElapsedMs
		}
		dur := formatDurationMs(totalMs)
		switch last.Status {
		case "running":
			glyph, dur = m.theme.CyanPill.Render(m.pulse()), formatLiveTimer(now.Sub(steps[0].StartedAt))
		case "failed":
			glyph = m.theme.BadgeErr.Render("✕")
		case "cancelled":
			glyph = m.theme.MetaText.Render("⊘")
		}
		headNote := ""
		models := map[string]bool{}
		for _, g := range groups {
			if g.model != "" {
				models[g.model] = true
			}
		}
		switch {
		case len(groups) > 1 || (len(groups) == 1 && groups[0].attempts > 1):
			headNote = strings.TrimSpace(pick(len(models) > 1, pluralize(len(models), "model", "models")+", ", pick(len(models) == 1, m.displayModelName(last.Model)+", ", "")) + pluralize(len(steps), "attempt", "attempts"))
		case last.Model != "" && ps.Phase == "generate":
			headNote = m.displayModelName(last.Model)
		case ps.Phase == "verify":
			headNote = ps.Detail
		default:
			headNote = groups[0].summary
		}
		out = append(out, rowWithRight(fmt.Sprintf(" %s %d  %s  %s", glyph, seq, m.theme.AsstLabel.Render(fmt.Sprintf("%-14s", name)), m.theme.MetaText.Render(clipText(headNote, max(8, innerW-30)))), m.theme.MetaText.Render(dur)+" ", width))
		if len(groups) > 1 || groups[0].attempts > 1 || groups[0].status == "failed" {
			for _, g := range groups {
				gGlyph := pick(g.status == "failed", m.theme.BadgeErr.Render("✕"), pick(g.status == "running", m.theme.CyanPill.Render(m.pulse()), m.theme.BadgeOK.Render("✓")))
				each := formatDurationMs(g.totalMs / int64(max(1, g.attempts)))
				right := pick(g.attempts > 1 && each != "", each+" each", each)
				reason := pick(g.status == "failed", g.summary, "")
				if g.status == "cancelled" {
					gGlyph, reason = m.theme.MetaText.Render("⊘"), "Cancelled"
				}
				row := fmt.Sprintf("      %s %s  %s  %s", gGlyph, m.theme.TextStyle.Render(fmt.Sprintf("%-16s", clipText(defaultIfEmpty(m.displayModelName(g.model), name), 16))), m.theme.MetaText.Render(fmt.Sprintf("%-11s", pluralize(g.attempts, "attempt", "attempts"))),
					pick(g.status == "failed", m.theme.BadgeErr, m.theme.MetaText).Render(clipText(reason, max(8, innerW-52))))
				out = append(out, rowWithRight(row, m.theme.MetaText.Render(right)+" ", width))
			}
		} else if ps.Phase == "generate" && groups[0].summary != "" && last.Status != "running" {
			out = append(out, "        "+m.theme.MetaText.Render(clipText(groups[0].summary, max(8, innerW-10))))
		}
		if last.WaitReason != "" && last.WaitMs >= 2000 {
			out = append(out, rowWithRight("        "+m.theme.MetaText.Render("◷ waited for "+waitReasonText(last.WaitReason)), m.theme.MetaText.Render(formatDurationMs(last.WaitMs))+" ", width))
		}
		if thinking := strings.TrimSpace(last.Thinking); thinking != "" && (last.Status == "running" || m.forgeThinkingOpen) {
			wrapped := wrapPlainLines(sanitizeForgeDisplayText(thinking), max(12, innerW-20))
			tail := pick(m.forgeThinkingOpen, len(wrapped), 2)
			for i, wl := range wrapped[max(0, len(wrapped)-tail):] {
				out = append(out, "        "+m.theme.MetaText.Render(pick(i == 0, "thinking  ", "          "))+m.theme.ThinkingText.Render(wl))
			}
		} else if strings.TrimSpace(last.Thinking) != "" {
			out = append(out, "        "+m.theme.MetaText.Render("▸ thinking  "+displayKey(m.keys.First("forge_expand"))+" unfolds"))
		}
		if last.OutputTokens > 0 && ps.Phase == "generate" {
			rate := ""
			if r := SanitizeTokPerSec(last.TokensPerSec); r > 0 {
				rate = fmt.Sprintf("  %.0f tok/s", r)
			}
			out = append(out, "        "+m.theme.MetaText.Render(fmt.Sprintf("%d tok written%s", last.OutputTokens, rate)))
		}
		if ps.Phase == "generate" {
			for _, f := range last.FilesTouched[:min(len(last.FilesTouched), 8)] {
				out = append(out, "        "+m.theme.BadgeOK.Render("✓")+" "+m.theme.MetaText.Render("wrote   ")+m.theme.CodeText.Render(clipText(f, max(8, innerW-22))))
			}
			if n := len(last.FilesTouched); n > 8 {
				out = append(out, "        "+m.theme.MetaText.Render(fmt.Sprintf("and %d more files", n-8)))
			}
		}
		if ps.Phase == "tool" && slices.ContainsFunc(steps, func(st brain.RunStep) bool { return st.Detail != "" }) {
			if !m.forgeThinkingOpen {
				out = append(out, "        "+m.theme.MetaText.Render("▸ tool details  "+displayKey(m.keys.First("forge_expand"))+" unfolds"))
			} else {
				for _, st := range steps {
					if st.Detail == "" {
						continue
					}
					out = append(out, "        "+m.theme.AsstLabel.Render(clipText(firstCleanLine(st.Summary), innerW-9)))
					for _, wl := range wrapPlainLines(sanitizeForgeDisplayText(st.Detail), innerW-12) {
						out = append(out, "          "+m.theme.MetaText.Render(wl))
					}
				}
			}
		}
		if ps.Phase == "verify" {
			out = append(out, m.renderSensorRows(ch, last, width)...)
		}
		if last.Status == "failed" {
			for _, el := range forgeFailureLines(last.StderrTail, 2) {
				out = append(out, "        "+m.theme.MetaText.Render(clipText(el, max(8, innerW-10))))
			}
		}
		for _, sr := range m.forgeRunSteers {
			if sr.AppliedAt != nil && canonicalPhase(sr.AppliedStep) == ps.Phase {
				out = append(out, rowWithRight("        "+m.theme.BadgeInfo.Render("› you     ")+m.theme.TextStyle.Render(clipText(firstCleanLine(sr.Message), max(8, innerW-36))), m.theme.MetaText.Render("delivered "), width))
			}
		}
	}
	for _, sr := range m.forgeRunSteers {
		if sr.AppliedAt == nil {
			out = append(out, rowWithRight("        "+m.theme.BadgeInfo.Render("› you     ")+m.theme.TextStyle.Render(clipText(firstCleanLine(sr.Message), max(8, innerW-32))), m.theme.BadgeWarn.Render("queued "), width))
		}
	}
	if brief := strings.TrimSpace(ch.Brief); brief != "" {
		out = append(out, "", " "+m.theme.MetaText.Render("Brief"))
		for _, wl := range wrapPlainLines(sanitizeForgeDisplayText(brief), innerW-2) {
			out = append(out, "   "+m.theme.MetaText.Render(wl))
		}
	}
	return out
}

// forgeFailureLines extracts test names or human output from Go test events.
func forgeFailureLines(raw string, limit int) []string {
	var failed, human, digest []string
	for _, line := range strings.Split(raw, "\n") {
		// Sensor digests name each failure on an unindented heading line. Indented
		// lines are test output and may start with FAIL too.
		if name, ok := strings.CutPrefix(line, "FAIL "); ok {
			digest = append(digest, strings.TrimSpace(name)+" failed")
		} else if name, ok := strings.CutPrefix(line, "DID NOT FINISH "); ok {
			digest = append(digest, strings.TrimSpace(name)+" did not finish")
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			human = append(human, line)
			continue
		}
		var event struct{ Action, Test, Output string }
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		if event.Action == "fail" && event.Test != "" {
			failed = append(failed, event.Test+" failed")
		}
		human = append(human, event.Output)
	}
	if len(failed) != 0 {
		return cleanTailLines(strings.Join(failed, "\n"), limit)
	}
	if len(digest) != 0 {
		return cleanTailLines(strings.Join(digest, "\n"), limit)
	}
	return cleanTailLines(strings.Join(human, "\n"), limit)
}

func waitReasonText(reason string) string {
	switch reason {
	case "sandbox":
		return "a sandbox"
	case "model_queue":
		return "a model slot"
	case "quota":
		return "a quota window"
	case "decision":
		return "your decision"
	case "steer":
		return "your steer"
	}
	return strings.ReplaceAll(reason, "_", " ")
}

// renderSensorRows prints one row per sensor with real counts, and lists skipped sensors.
func (m Model) renderSensorRows(ch brain.ForgeChange, step brain.RunStep, width int) []string {
	innerW := max(20, width-2)
	var out []string
	if m.forgeRun != nil && m.forgeRun.ID == ch.RunID && m.forgeRun.Verdict != nil && len(m.forgeRun.Verdict.Sensors) > 0 {
		for _, sv := range m.forgeRun.Verdict.Sensors {
			glyph, st := m.theme.BadgeOK.Render("✓"), m.theme.TextStyle
			result := "passed"
			switch {
			case sv.Status == "skipped":
				glyph, st, result = m.theme.MetaText.Render("◌"), m.theme.MetaText, "skipped"+pick(sv.Reason != "", ", "+sanitizeForgeDisplayText(sv.Reason), "")
			case !sv.Passed:
				glyph, result = m.theme.BadgeErr.Render("✕"), fmt.Sprintf("failed, exit %d", sv.ExitCode)
			}
			if sv.PassCount != nil && sv.TotalCount != nil && sv.Status != "skipped" {
				result = fmt.Sprintf("%d of %d passed", *sv.PassCount, *sv.TotalCount)
			}
			out = append(out, rowWithRight("        "+glyph+" "+st.Render(fmt.Sprintf("%-18s", clipText(sv.Name, 18)))+" "+m.theme.MetaText.Render(clipText(result, max(8, innerW-44))), m.theme.MetaText.Render(formatDurationMs(sv.DurationMs))+" ", width))
			if !sv.Passed && sv.Status != "skipped" {
				for _, ol := range forgeFailureLines(sv.Output, 3) {
					out = append(out, "          "+m.theme.MetaText.Render(clipText(ol, max(8, innerW-12))))
				}
			}
		}
		return out
	}
	if sum := firstCleanLine(step.Summary); sum != "" {
		out = append(out, "        "+m.theme.MetaText.Render(clipText(sum, max(8, innerW-10))))
	}
	return out
}

// forgeExitRe finds the exit code of a call in the detail of an X-Ray event.
var forgeExitRe = regexp.MustCompile(`exit=(\d+)`)

// forgeDurationRe finds the length of a call in the detail of an X-Ray event, either
// as a duration in milliseconds or as the field of a sensor record.
var forgeDurationRe = regexp.MustCompile(`(?:duration_ms=(\d+))|(?:(\d+)\s*ms)`)

// forgeXRayResult renders the right hand column of an X-Ray row: the exit code of the
// call and how long it took. A call that failed is marked.
func forgeXRayResult(detail string) (string, bool) {
	clean := sanitizeForgeDisplayText(detail)
	code, failed := "", false
	if m := forgeExitRe.FindStringSubmatch(clean); m != nil {
		code, failed = m[1], m[1] != "0"
	}
	duration := ""
	if m := forgeDurationRe.FindStringSubmatch(clean); m != nil {
		ms := defaultIfEmpty(m[1], m[2])
		if n, err := strconv.Atoi(ms); err == nil {
			duration = formatDurationMs(int64(n))
		}
	}
	switch {
	case code != "" && duration != "":
		return "exit " + code + "  " + duration, failed
	case code != "":
		return "exit " + code, failed
	case duration != "":
		return duration, failed
	}
	return clean, failed
}

// renderForgeXRay is honest about its source: a summary row first, blocked calls pinned,
// one row per event in local time, bursts folded, then the trace on one shared time axis.
func (m Model) renderForgeXRay(ch brain.ForgeChange, width int) []string {
	innerW := max(20, width-2)
	if m.forgeXRayChangeID != ch.ID || (m.forgeXRayLoading && len(m.forgeXRayEvents) == 0) {
		return []string{" " + m.theme.MetaText.Render("Loading the X-Ray")}
	}
	if m.forgeXRayFailed {
		key := displayKey(m.keys.First("forge_tab_xray"))
		return []string{" " + m.theme.WarnStyle.Render(clipText("X-Ray did not load. Press "+key+" to retry.", innerW))}
	}
	events := slices.Clone(m.forgeXRayEvents)
	slices.SortStableFunc(events, func(a, b brain.ForgeXRayEvent) int { return a.CreatedAt.Compare(b.CreatedAt) })
	counts := map[string]int{}
	blocked, kernel := 0, false
	for _, ev := range events {
		counts[strings.ToLower(ev.Kind)]++
		if strings.EqualFold(ev.Kind, "blocked") {
			blocked++
		}
		if ev.Source == "kernel" || ev.Source == "tetragon" {
			kernel = true
		}
	}
	observed, landlock := pick(kernel, "observed by the kernel", "reported by the worker"), ""
	if s := m.forgeXRaySummary; s != nil {
		blocked = s.Blocked
		observed = pick(s.ObservedBy == "kernel", "observed by the kernel", "reported by the worker")
		if s.Landlock != "" {
			landlock = "Landlock " + s.Landlock
		}
	}
	summary := strings.Join(appendNonEmpty(nil, pluralize(len(events), "event", "events"), fmt.Sprintf("%d blocked", blocked), landlock,
		fmt.Sprintf("%d exec", counts["exec"]), pluralize(counts["file"], "write", "writes"), fmt.Sprintf("%d network", counts["net"]), observed), "   ")
	out := []string{" " + pick(blocked > 0, m.theme.BadgeErr, m.theme.MetaText).Render(clipText(summary, innerW))}
	if len(events) == 0 {
		out = append(out, " "+m.theme.MetaText.Render("No event was recorded for this change."))
	}
	row := func(ev brain.ForgeXRayEvent, object, result string, failed bool) string {
		verb := map[string]string{"file": "write", "exec": "exec", "net": "connect", "blocked": "blocked"}[strings.ToLower(ev.Kind)]
		st := m.theme.MetaText
		if strings.EqualFold(ev.Kind, "blocked") || failed {
			st = m.theme.BadgeErr
		}
		left := " " + m.theme.MetaText.Render(ev.CreatedAt.Local().Format("15:04:05")) + "  " + st.Render(fmt.Sprintf("%-8s", defaultIfEmpty(verb, ev.Kind))) + " " + m.theme.TextStyle.Render(clipText(object, max(8, innerW-22-lipgloss.Width(result))))
		return rowWithRight(left, st.Render(result)+" ", width)
	}
	for _, ev := range events {
		if strings.EqualFold(ev.Kind, "blocked") {
			out = append(out, row(ev, strings.TrimSpace(ev.Binary+" "+ev.Target), sanitizeForgeDisplayText(ev.Detail), true))
		}
	}
	for i := 0; i < len(events); i++ {
		ev := events[i]
		if strings.EqualFold(ev.Kind, "blocked") {
			continue
		}
		j := i
		for j+1 < len(events) && events[j+1].Kind == ev.Kind && strings.EqualFold(ev.Kind, "file") && events[j+1].CreatedAt.Sub(ev.CreatedAt) < time.Second {
			j++
		}
		if n := j - i + 1; n >= 4 && !m.forgeXRayOpen {
			out = append(out, row(ev, pluralize(n, "file", "files"), formatDurationMs(max(1, events[j].CreatedAt.Sub(ev.CreatedAt).Milliseconds()))+"  ⏎ unfold", false))
			i = j
			continue
		}
		result, failed := forgeXRayResult(ev.Detail)
		out = append(out, row(ev, strings.TrimSpace(defaultIfEmpty(ev.Target, ev.Binary)+pick(ev.Kind == "exec" && ev.Target != "" && ev.Binary != "", " ("+ev.Binary+")", "")), result, failed))
	}
	if len(m.forgeTraceSpans) > 0 && m.forgeTraceRunID == ch.RunID {
		spans := slices.Clone(m.forgeTraceSpans)
		slices.SortStableFunc(spans, func(a, b brain.TraceSpan) int { return a.StartedAt.Compare(b.StartedAt) })
		t0, tEnd := spans[0].StartedAt, spans[0].StartedAt
		for _, sp := range spans {
			if end := sp.StartedAt.Add(time.Duration(sp.DurationMs) * time.Millisecond); end.After(tEnd) {
				tEnd = end
			}
		}
		total := max(1, tEnd.Sub(t0).Milliseconds())
		nameW := 22
		axisW := max(10, innerW-nameW-22)
		out = append(out, "", " "+m.theme.MetaText.Render("Trace"))
		for _, sp := range spans {
			off := sp.StartedAt.Sub(t0).Milliseconds()
			startCell := int(off * int64(axisW) / total)
			cells := max(1, int(sp.DurationMs*int64(axisW)/total))
			if startCell+cells > axisW {
				cells = max(1, axisW-startCell)
			}
			bar := strings.Repeat(" ", min(axisW-1, startCell)) + pick(strings.EqualFold(sp.Status, "error"), m.theme.BadgeErr, m.theme.BadgeInfo).Render(strings.Repeat("▬", cells))
			left := " " + m.theme.TextStyle.Render(fmt.Sprintf("%-*s", nameW, clipText(sp.Op, nameW))) + " " + bar
			out = append(out, rowWithRight(left, m.theme.MetaText.Render(fmt.Sprintf("+%s  %s", defaultIfEmpty(formatDurationMs(off), "0.0s"), defaultIfEmpty(formatDurationMs(sp.DurationMs), "0.0s")))+" ", width))
		}
	}
	return out
}

func (m *Model) setForgeTab(tab forgeInspectorTab) tea.Cmd {
	m.forgeTab, m.forgeScroll = tab, 0
	return batchNonNil(m.maybePrefetchForgeDetails(), m.ensureAnimTick())
}

// moveForgeSelection moves the graph cursor and remembers that the user moved it.
func (m *Model) moveForgeSelection(delta int, absolute bool) tea.Cmd {
	m.forgeGraphScroll = nil
	ids := m.forgeSelectable()
	if len(ids) == 0 {
		return nil
	}
	pos := max(0, slices.Index(ids, m.forgeSel))
	next := max(0, min(len(ids)-1, pos+delta))
	if absolute {
		next = pick(delta < 0, 0, len(ids)-1)
	}
	if ids[next] == m.forgeSel {
		return nil
	}
	m.forgeSel, m.forgeScroll, m.forgeTab, m.forgeFileIdx, m.forgeFollow = ids[next], 0, forgeTabAuto, 0, true
	m.forgeLastMoveAt = m.now()
	m.haptics.TriggerOverlayScroll(delta, next == 0 || next == len(ids)-1)
	return m.maybePrefetchForgeDetails()
}

func (m Model) forgeInspectorMaxScroll() int {
	w, _ := m.dims()
	_, meta := RenderForgeView(m.theme, &m, w, m.layout().bodyH)
	return meta.maxScroll
}

func (m *Model) scrollForgeInspector(delta int) {
	maxS := m.forgeInspectorMaxScroll()
	if m.forgeFollow && delta < 0 {
		m.forgeScroll = maxS
	}
	m.forgeFollow = false
	m.scrollOverlay(&m.forgeScroll, delta, maxS, pick(delta < 0, -1, 1))
	if m.forgeScroll >= maxS {
		m.forgeFollow = true
	}
}

func (m Model) submitForgePrompt() (tea.Model, tea.Cmd) {
	p := m.forgePrompt
	text := strings.TrimSpace(p.input)
	sel := m.selectedForgeChange()
	if p.kind == "filter" {
		m.forgeFilterText, m.forgePrompt, m.forgeGraphScroll = text, forgePrompt{}, nil
		if ids := m.forgeSelectable(); len(ids) > 0 && !slices.Contains(ids, m.forgeSel) {
			m.forgeSel = ids[0]
		}
		return m, m.maybePrefetchForgeDetails()
	}
	m.forgePrompt = forgePrompt{}
	if sel == nil {
		return m, nil
	}
	if m.client == nil {
		return m, m.setNotice("Offline, nothing was sent", noticeTTL)
	}
	switch p.kind {
	case "ask":
		if text == "" {
			return m, nil
		}
		m.peek.Open, m.peek.Input, m.peek.ChangeID = true, "", sel.ID
		return m.askInPeek(text)
	case "steer", "steer_now":
		if text == "" {
			return m, nil
		}
		m.forgeActionPending = pick(p.kind == "steer_now", "Steering now", "Sending the steer")
		return m, batchNonNil(m.cmdForgeSteerRun(sel.RunID, text, p.kind == "steer_now"), m.ensureAnimTick())
	case "fork":
		modelName, promptNote := parseForgeForkInput(text)
		m.forgeActionPending = "Forking the change"
		return m, batchNonNil(m.cmdForkForgeChange(sel.ID, ForgeForkRequest{StepNum: p.stepNum, Model: modelName, PromptNote: promptNote}), m.ensureAnimTick())
	case "export":
		if text == "" {
			return m, nil
		}
		chCopy := m.forgeFull(*sel)
		if len(chCopy.Files) > 0 {
			chCopy.Files = maps.Clone(chCopy.Files)
		}
		m.forgeActionPending = "Exporting"
		return m, batchNonNil(func() tea.Msg {
			n, resolved, patchName, err := exportForgeChangeToDir(text, chCopy)
			return forgeExportDoneMsg{dir: resolved, count: n, patchName: patchName, err: err}
		}, m.ensureAnimTick())
	case "retry_model":
		if text == "" {
			return m, nil
		}
		return m.retryForgeChange(*sel, text)
	}
	return m, nil
}

func (m Model) retryForgeChange(ch brain.ForgeChange, model string) (tea.Model, tea.Cmd) {
	m.forgeActionPending = "Starting a retry"
	body := map[string]any{}
	if model != "" {
		body["model"] = model
	}
	return m, batchNonNil(m.cmdForgePost(ch.ID, "retry", body, "Retry started for "+m.forgeChangeLabel(ch)), m.ensureAnimTick())
}

func (m Model) handleForgeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.forgePrompt.kind != "" {
		switch msg.Type {
		case tea.KeyEnter:
			return m.submitForgePrompt()
		case tea.KeyUp:
			if m.forgePrompt.kind == "fork" {
				m.forgePrompt.stepNum++
			}
		case tea.KeyDown:
			if m.forgePrompt.kind == "fork" && m.forgePrompt.stepNum > 0 {
				m.forgePrompt.stepNum--
			}
		default:
			editLineInput(&m.forgePrompt.input, msg)
		}
		return m, nil
	}
	action := m.keys.ActionFor(key, config.SurfaceForge)
	if action == "" {
		if spec, ok := m.keys.GuardedHint(key, config.SurfaceForge); ok {
			return m, m.setNotice(sentenceCase(spec.Hint)+" is Shift+"+spec.Key, noticeTTL)
		}
		return m, nil
	}
	return m.runForgeAction(action, key)
}

// runForgeAction performs a Forge action from the key table. An action that can not act on
// the selection says why in the notice slot instead of staying silent.
func (m Model) runForgeAction(action, key string) (tea.Model, tea.Cmd) {
	sel := m.selectedForgeChange()
	focusInspector := m.forgeZoomed
	switch action {
	case "forge_move":
		delta := pick(key == "j" || key == "down", 1, -1)
		if focusInspector && m.forgeLayoutMode() == 0 {
			m.scrollForgeInspector(delta)
			return m, nil
		}
		return m, m.moveForgeSelection(delta, false)
	case "forge_top":
		if focusInspector {
			m.forgeScroll, m.forgeFollow = 0, false
			return m, nil
		}
		return m, m.moveForgeSelection(-1, true)
	case "forge_bottom":
		if focusInspector {
			m.forgeScroll, m.forgeFollow = m.forgeInspectorMaxScroll(), true
			return m, nil
		}
		return m, m.moveForgeSelection(1, true)
	case "forge_page":
		m.scrollForgeInspector(pick(key == "pgup", -1, 1) * max(3, m.layout().bodyH/2))
		return m, nil
	case "forge_open":
		if m.forgeSel == "fold" {
			return m.runForgeAction("forge_show_abandoned", key)
		}
		if sel == nil {
			return m, nil
		}
		if m.effectiveForgeTab(*sel) == forgeTabXRay && m.forgeZoomed {
			m.forgeXRayOpen = !m.forgeXRayOpen
			return m, nil
		}
		m.forgeZoomed = true
		return m, m.maybePrefetchForgeDetails()
	case "forge_back":
		m.forgeZoomed = false
		return m, nil
	case "forge_toggle_graph":
		m.forgeGraphOpen = !m.forgeGraphOpen
		return m, nil
	case "forge_filter":
		m.forgePrompt = forgePrompt{kind: "filter", input: m.forgeFilterText}
		return m, nil
	case "forge_show_abandoned":
		m.forgeShowAbandoned = !m.forgeShowAbandoned
		if ids := m.forgeSelectable(); len(ids) > 0 && !slices.Contains(ids, m.forgeSel) {
			m.forgeSel = ids[len(ids)-1]
		}
		return m, m.maybePrefetchForgeDetails()
	case "forge_help":
		m.openOverlay("keys")
		return m, nil
	case "forge_undo":
		if next, cmd, ok := m.takeUndo(); ok {
			return next, cmd
		}
		if sel != nil && sel.Status == brain.ForgeStatusLanded && strings.TrimSpace(sel.PreLandOpID) != "" && m.client != nil {
			m.forgeActionPending = "Undoing the landed change"
			return m, batchNonNil(m.cmdUndoForgeChange(sel.ID), m.ensureAnimTick())
		}
		return m, m.setNotice("Undo is offered for a few seconds after an action, and on a landed change", noticeTTL)
	}
	if sel == nil {
		return m, m.setNotice("Select a change first", noticeTTL)
	}
	ch := *sel
	id := m.forgeChangeLabel(ch)
	offline := func() (tea.Model, tea.Cmd) { return m, m.setNotice("Offline, nothing was sent", noticeTTL) }
	refuse := func(what, need string) (tea.Model, tea.Cmd) {
		return m, m.setNotice(what+" needs "+need+", this change is "+forgeStateWord(ch.Status), noticeTTL)
	}
	switch action {
	case "forge_tab_diff":
		return m, m.setForgeTab(forgeTabDiff)
	case "forge_tab_steps":
		m.forgeFollow = true
		return m, m.setForgeTab(forgeTabSteps)
	case "forge_tab_xray":
		return m, m.setForgeTab(forgeTabXRay)
	case "forge_next_section", "forge_prev_section":
		dir := pick(action == "forge_next_section", 1, -1)
		if m.effectiveForgeTab(ch) != forgeTabDiff {
			m.scrollForgeInspector(dir * 6)
			return m, nil
		}
		files := forgeDiffFiles(m.forgeFull(ch))
		if len(files) == 0 {
			return m, nil
		}
		m.forgeFileIdx = max(0, min(len(files)-1, m.forgeFileIdx+dir))
		w, _ := m.dims()
		insW := pick(m.forgeLayoutMode() == 0, w-m.forgeGraphWidth()-1, w)
		if _, _, offsets := m.renderForgeDiffLines(m.forgeFull(ch), insW); m.forgeFileIdx < len(offsets) {
			m.forgeScroll, m.forgeFollow = min(offsets[m.forgeFileIdx], m.forgeInspectorMaxScroll()), false
		}
		return m, nil
	case "forge_diff_mode":
		w, _ := m.dims()
		insW := pick(m.forgeLayoutMode() == 0, w-m.forgeGraphWidth()-1, w)
		if !m.forgeSideBySide && insW < 100 {
			return m, m.setNotice("Side by side needs a wider pane, the unified diff stays", noticeTTL)
		}
		m.forgeSideBySide, m.forgeTab, m.forgeScroll = !m.forgeSideBySide, forgeTabDiff, 0
		return m, nil
	case "forge_wrap":
		m.forgeWrapDiff = !m.forgeWrapDiff
		return m, nil
	case "forge_expand":
		m.forgeThinkingOpen = !m.forgeThinkingOpen
		return m, nil
	case "forge_compose":
		m.forgePrompt = forgePrompt{kind: "ask"}
		return m, nil
	case "forge_steer", "forge_steer_now":
		if ch.Status != brain.ForgeStatusForging || strings.TrimSpace(ch.RunID) == "" {
			return refuse("Steer", "a running change")
		}
		m.forgePrompt = forgePrompt{kind: pick(action == "forge_steer_now", "steer_now", "steer")}
		return m, nil
	case "forge_cancel":
		if ch.Status != brain.ForgeStatusForging || strings.TrimSpace(ch.RunID) == "" {
			return refuse("Cancel", "a running change")
		}
		if m.client == nil {
			return offline()
		}
		m.forgeActionPending = "Cancelling " + id
		return m, batchNonNil(m.cmdForgeCancelRun(ch.RunID), m.ensureAnimTick())
	case "forge_land":
		if ch.Status != brain.ForgeStatusReady {
			if ch.Status == brain.ForgeStatusGate {
				return m, m.setNotice("This change needs a decision first, land is offered once it is ready", noticeTTL)
			}
			return refuse("Land", "a ready change")
		}
		if m.client == nil {
			return offline()
		}
		m.forgeActionPending = "Landing " + id + " on main"
		return m, batchNonNil(m.cmdLandForgeChange(ch.ID), m.ensureAnimTick())
	case "forge_abandon":
		if forgeGroup(ch.Status) == 3 || ch.Status == brain.ForgeStatusLanded {
			return m, m.setNotice("This change is already "+forgeStateWord(ch.Status), noticeTTL)
		}
		if m.client == nil {
			return offline()
		}
		m.forgeActionPending = "Abandoning " + id
		return m, batchNonNil(m.cmdAbandonForgeChange(ch.ID), m.ensureAnimTick())
	case "forge_approve", "forge_decline":
		if ch.Status != brain.ForgeStatusGate {
			return refuse(pick(action == "forge_approve", "Approve", "Decline"), "a change that waits for your decision")
		}
		if m.client == nil {
			return offline()
		}
		choice := pick(action == "forge_approve", "approve", "decline")
		m.forgeActionPending = pick(choice == "approve", "Approving ", "Declining ") + id
		return m, batchNonNil(m.cmdForgePost(ch.ID, "decide", map[string]any{"choice": choice}, pick(choice == "approve", "Approved "+id+". The Frontier run starts", "Declined "+id+". It stays parked")), m.ensureAnimTick())
	case "forge_retry":
		if m.client == nil {
			return offline()
		}
		switch ch.Status {
		case brain.ForgeStatusGate:
			m.forgeActionPending = "Retrying " + id
			return m, batchNonNil(m.cmdForgePost(ch.ID, "decide", map[string]any{"choice": "retry"}, "Retry started for "+id), m.ensureAnimTick())
		case brain.ForgeStatusConflict:
			m.forgeActionPending = "Resolving " + id
			return m, batchNonNil(m.cmdResolveForgeChange(ch.ID, ""), m.ensureAnimTick())
		case brain.ForgeStatusFailed, brain.ForgeStatusAbandoned, brain.ForgeStatusDeclined:
			return m.retryForgeChange(ch, "")
		}
		return refuse("Retry", "a failed, abandoned or declined change")
	case "forge_retry_other":
		if ch.Status != brain.ForgeStatusFailed && ch.Status != brain.ForgeStatusAbandoned && ch.Status != brain.ForgeStatusDeclined {
			return refuse("Retry on another model", "a failed, abandoned or declined change")
		}
		m.forgePrompt = forgePrompt{kind: "retry_model"}
		return m, nil
	case "forge_freeze":
		if m.client == nil {
			return offline()
		}
		if ch.Status == brain.ForgeStatusFrozen {
			m.forgeActionPending = "Resuming " + id
			return m, batchNonNil(m.cmdResumeForgeChange(ch.ID), m.ensureAnimTick())
		}
		if ch.Status != brain.ForgeStatusForging && ch.Status != brain.ForgeStatusReady {
			return refuse("Freeze", "a running or ready change")
		}
		m.forgeActionPending = "Freezing " + id
		return m, batchNonNil(m.cmdFreezeForgeChange(ch.ID), m.ensureAnimTick())
	case "forge_fork":
		m.forgePrompt = forgePrompt{kind: "fork", stepNum: m.currentForgeStepNum(ch)}
		return m, nil
	case "forge_export":
		full := m.forgeFull(ch)
		if len(full.Files) == 0 && strings.TrimSpace(defaultIfEmpty(full.DiffText, full.DiffAST)) == "" {
			return m, m.setNotice("This change has no files or patch to export", noticeTTL)
		}
		m.forgePrompt = forgePrompt{kind: "export", input: defaultForgeExportDir(ch.SpaceID)}
		return m, nil
	case "forge_clone":
		m.haptics.PreviewPattern("light")
		return m, batchNonNil(CopyTextDual(m.statusReporter, forgeCloneCommand(m.baseURL(), ch.SpaceID)), m.setNotice("Copied the clone command for "+ch.SpaceID, noticeTTL))
	}
	return m, nil
}

func forgeStateWord(status brain.ForgeChangeStatus) string {
	switch status {
	case brain.ForgeStatusForging:
		return "running"
	case brain.ForgeStatusGate, brain.ForgeStatusConflict:
		return "waiting for you"
	default:
		return string(status)
	}
}

// handleForgeActionDone turns a finished Forge action into a notice. Actions that can be
// taken back offer undo for eight seconds instead of asking first.
func (m Model) handleForgeActionDone(msg forgeActionDoneMsg) (tea.Model, tea.Cmd) {
	m.forgeActionPending = ""
	if msg.err != nil {
		return m, m.setNotice("Error: "+FormatUserErrorSummary(msg.err), 2*noticeTTL)
	}
	m.haptics.PreviewPattern("light")
	if msg.symbolsIndexed > 0 && msg.changeID != "" {
		if m.forgeSymbolsCount == nil {
			m.forgeSymbolsCount = make(map[string]int)
		}
		m.forgeSymbolsCount[msg.changeID] = msg.symbolsIndexed
	}
	if msg.selectID != "" {
		m.forgePendingSelectID = msg.selectID
	}
	if msg.checkpoint != nil && msg.changeID != "" {
		m.recordForgeCheckpoint(msg.changeID, *msg.checkpoint)
	}
	id := msg.changeID
	label := id
	if ch := m.forgeChangeByID(id); ch != nil {
		label = m.forgeChangeLabel(*ch)
	}
	var noticeCmd tea.Cmd
	switch msg.action {
	case "land":
		noticeCmd = m.offerUndo("Landed "+label+" on main", func(mm Model) (tea.Model, tea.Cmd) {
			mm.forgeActionPending = "Undoing the landed change"
			return mm, batchNonNil(mm.cmdUndoForgeChange(id), mm.ensureAnimTick())
		})
	case "abandon":
		noticeCmd = m.offerUndo("Abandoned "+label, func(mm Model) (tea.Model, tea.Cmd) {
			mm.forgeActionPending = "Restoring " + label
			mm.forgePendingSelectID = id
			return mm, batchNonNil(mm.cmdForgePost(id, "restore", map[string]any{}, "Restored "+label), mm.ensureAnimTick())
		})
	case "cancel":
		noticeCmd = m.setNotice("Cancelled "+label+"   "+displayKey(m.keys.First("forge_retry"))+" retry", undoNoticeTTL)
	default:
		noticeCmd = m.setNotice(strings.TrimPrefix(msg.note, "✓ "), noticeTTL)
	}
	cmds := []tea.Cmd{noticeCmd, m.cmdFetchForgeChanges(), m.cmdFetchStatus()}
	if msg.action == "steer" && msg.changeID != "" {
		if ch := m.forgeChangeByID(msg.changeID); ch != nil {
			cmds = append(cmds, m.cmdFetchForgeRunSteps(ch.RunID))
		}
	}
	if msg.action == "freeze" && msg.changeID != "" {
		cmds = append(cmds, m.cmdFetchForgeCheckpoints(msg.changeID))
	}
	return m, batchNonNil(cmds...)
}

func (m Model) forgeHoverAt(x, y, topY, w, h int) string {
	_, meta := RenderForgeView(m.theme, &m, w, m.layout().bodyH)
	for _, z := range meta.zones {
		if y-topY == z.y && x >= z.x1 && x < z.x2 {
			return z.id
		}
	}
	return ""
}

func (m Model) handleForgeClick(x, y, topY, w, h int) (tea.Model, tea.Cmd) {
	target := m.forgeHoverAt(x, y, topY, w, h)
	switch {
	case target == "forge:row:fold":
		m.haptics.TriggerClick()
		return m.runForgeAction("forge_show_abandoned", "")
	case strings.HasPrefix(target, "forge:row:"):
		id := strings.TrimPrefix(target, "forge:row:")
		m.haptics.TriggerClick()
		if id == m.forgeSel {
			m.forgeZoomed = m.forgeLayoutMode() != 0
			return m, nil
		}
		m.forgeSel, m.forgeScroll, m.forgeTab, m.forgeFileIdx, m.forgeFollow = id, 0, forgeTabAuto, 0, true
		m.forgeLastMoveAt = m.now()
		return m, m.maybePrefetchForgeDetails()
	case strings.HasPrefix(target, "hint:"):
		m.haptics.TriggerClick()
		return m.runHintAction(strings.TrimPrefix(target, "hint:"))
	}
	if m.forgeLayoutMode() == 0 && x > m.forgeGraphWidth() {
		m.startDragSelection("forge", max(0, y-topY), x)
	}
	return m, nil
}

// forgeWaitingChanges returns the changes that wait for the user: a decision or a landing.
func (m Model) forgeWaitingChanges() []brain.ForgeChange {
	var waiting []brain.ForgeChange
	for _, ch := range m.forgeChanges {
		if forgeGroup(ch.Status) == 0 {
			waiting = append(waiting, ch)
		}
	}
	return waiting
}
