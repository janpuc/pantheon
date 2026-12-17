package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
)

// RunCardView is one run started from the conversation, folded from its run_card events.
// The Stream renders it in place: a title, what happens now or how it ended, and the
// agents that joined it. Details stay folded until asked for.
type RunCardView struct {
	RunID, SpaceID, ChangeID, DisplayID, Model string
	State, Text, Reason, DiffStat              string
	StartedAt                                  time.Time
	Forks                                      []RunCardFork

	// Resolved from the live state before every render.
	Title, Now          string
	CanUndo, CanDeliver bool
	Detail              []string
}

// RunCardFork is an agent that joined a run: a subscription session, a failover, a
// parallel attempt or a CI repair.
type RunCardFork struct {
	ID, Kind, Model, Name, Text, State string
}

// runCardAdvice tells a failed turn that the work it started goes on in its card.
const runCardAdvice = "The work goes on in its card below"

// runCardEnded reports whether a run card state is final for its run.
func runCardEnded(state string) bool {
	switch state {
	case "ready", "delivered", "failed", "reverted", "undone":
		return true
	}
	return false
}

func (v *RunCardView) fork(id string) *RunCardFork {
	for i := range v.Forks {
		if v.Forks[i].ID == id {
			return &v.Forks[i]
		}
	}
	v.Forks = append(v.Forks, RunCardFork{ID: id})
	return &v.Forks[len(v.Forks)-1]
}

// apply folds one milestone into the card. A run that was forked off this one reports
// on its own fork row.
func (v *RunCardView) apply(c brain.RunCard) {
	if c.RunID != v.RunID {
		f := v.fork(c.RunID)
		f.Model = defaultIfEmpty(f.Model, c.Model)
		f.Text = defaultIfEmpty(f.Text, "Another agent is trying the change.")
		if runCardEnded(c.State) {
			f.State = c.State
		}
		return
	}
	switch c.State {
	case "forked":
		f := v.fork(defaultIfEmpty(c.RelatedRunID, fmt.Sprintf("%s-%d", c.ForkKind, c.Attempt)))
		f.Kind, f.Text = c.ForkKind, defaultIfEmpty(c.Text, f.Text)
		f.Model = defaultIfEmpty(c.Model, f.Model)
	case "started":
		v.Model = defaultIfEmpty(v.Model, c.Model)
	default:
		v.State, v.Text, v.Reason = c.State, c.Text, c.Reason
		v.DiffStat = defaultIfEmpty(c.DiffStat, v.DiffStat)
	}
	v.SpaceID = defaultIfEmpty(c.SpaceID, v.SpaceID)
	if c.ChangeID != "" {
		v.ChangeID, v.DisplayID = c.ChangeID, defaultIfEmpty(c.DisplayID, v.DisplayID)
	}
	v.State = defaultIfEmpty(v.State, "started")
}

// foldRunCards groups run_card events by run. A run named as the related run of a fork
// joins the card of the run that forked it.
type runCardFolder struct {
	parents map[string]string
	at      map[string]int
}

func newRunCardFolder(events []StreamEventPayload) *runCardFolder {
	f := &runCardFolder{parents: map[string]string{}, at: map[string]int{}}
	for _, ev := range events {
		if c := ev.RunCard; c != nil && c.State == "forked" && c.RelatedRunID != "" && c.RelatedRunID != c.RunID {
			f.parents[c.RelatedRunID] = c.RunID
		}
	}
	return f
}

// add folds the event into out and returns the new list.
func (f *runCardFolder) add(out []ChatItem, ev StreamEventPayload) []ChatItem {
	c := ev.RunCard
	if c == nil || c.RunID == "" {
		return out
	}
	owner := c.RunID
	if p, ok := f.parents[owner]; ok {
		owner = p
	}
	idx, ok := f.at[owner]
	if !ok {
		out = append(out, ChatItem{ID: ev.ID, Role: "run_card", ProjectID: ev.ProjectID, CreatedAt: ev.CreatedAt,
			RunCard: &RunCardView{RunID: owner, SpaceID: c.SpaceID, StartedAt: ev.CreatedAt}})
		idx = len(out) - 1
		f.at[owner] = idx
	}
	out[idx].RunCard.apply(*c)
	return out
}

// orderRunCards moves the run_card events of a turn behind the reply of that turn. A card
// is written while the turn still runs, so it is stored before the reply it belongs to.
// Replies stored without a turn ID answer the cards since the last prompt.
func orderRunCards(events []StreamEventPayload) []StreamEventPayload {
	isReply := func(kind string) bool {
		return kind == string(brain.EventAssistantMsg) || kind == string(brain.EventTurnError)
	}
	replyAt := map[string]int{}
	for i, ev := range events {
		if isReply(ev.Kind) && ev.Payload.TurnID != "" {
			replyAt[ev.Payload.TurnID] = i
		}
	}
	after := map[int][]StreamEventPayload{}
	moved := map[int]bool{}
	for i, ev := range events {
		turn := ev.Payload.TurnID
		if ev.Kind != string(brain.EventRunCard) || turn == "" {
			continue
		}
		at, ok := replyAt[turn]
		for j := i + 1; !ok && j < len(events) && events[j].Kind != string(brain.EventUserMsg); j++ {
			if isReply(events[j].Kind) && events[j].Payload.TurnID == "" {
				at, ok = j, true
			}
		}
		if ok && at > i {
			after[at] = append(after[at], ev)
			moved[i] = true
		}
	}
	out := make([]StreamEventPayload, 0, len(events))
	for i, ev := range events {
		if !moved[i] {
			out = append(out, ev)
		}
		out = append(out, after[i]...)
	}
	return out
}

var runCardDiffRe = regexp.MustCompile(`\+(\d+)\s*/\s*-(\d+)`)

// runCardDiff turns the stored diff stat into "+117 -18".
func runCardDiff(stat string) string {
	if m := runCardDiffRe.FindStringSubmatch(stat); m != nil {
		return "+" + m[1] + " -" + m[2]
	}
	return ""
}

// runCardEndLine is the one sentence a finished card ends with.
func runCardEndLine(v RunCardView) string {
	id := defaultIfEmpty(v.DisplayID, "the change")
	diff := runCardDiff(v.DiffStat)
	switch v.State {
	case "delivered":
		return strings.Join(appendNonEmpty(nil, "Delivered "+id, diff, "verified"), ", ")
	case "ready":
		return strings.Join(appendNonEmpty(nil, "Ready "+id, diff, "verified"), ", ")
	case "failed":
		return "Could not finish: " + strings.TrimRight(defaultIfEmpty(v.Reason, "the build stopped"), ".") + "."
	}
	return defaultIfEmpty(v.Text, "Finished.")
}

// runPhaseWords says in plain words what a run does in a phase.
func runPhaseWords(phase string) string {
	switch canonicalPhase(phase) {
	case "sandbox":
		return "Preparing a workspace"
	case "generate":
		return "Writing the change"
	case "verify":
		return "Checking the change"
	case "finish":
		return "Wrapping up"
	}
	return "Working on it"
}

// runCardNow is what a live card shows while its run works.
func (m Model) runCardNow(v RunCardView, ch *brain.ForgeChange) string {
	if ch != nil {
		switch ch.Status {
		case brain.ForgeStatusGate:
			return "Waiting for a decision in /changes"
		case brain.ForgeStatusConflict:
			return "Hit a conflict, open /changes to resolve it"
		case brain.ForgeStatusFrozen:
			return "Paused"
		case brain.ForgeStatusForging:
		default:
			return "Finishing up"
		}
	}
	phase := ""
	if ch != nil {
		phase = m.forgeMeta[ch.ID].CurrentStep
	}
	if phase == "" && m.status != nil {
		phase = m.status.ActiveRunSteps[v.RunID].Phase
	}
	return runPhaseWords(phase)
}

// resolveRunCard fills a card from the live change state before it is drawn.
func (m Model) resolveRunCard(v RunCardView, expanded bool, width int) RunCardView {
	ch := m.forgeChangeByID(v.ChangeID)
	if ch == nil {
		ch = m.forgeChangeForRun(v.RunID)
	}
	if ch != nil {
		v.ChangeID = ch.ID
		v.DisplayID = defaultIfEmpty(v.DisplayID, brain.ForgeDisplayID(ch.Number))
		v.Title = forgeDisplayTitle(*ch)
		v.Model = defaultIfEmpty(v.Model, m.forgeChangeModel(*ch))
	}
	v.Title = defaultIfEmpty(v.Title, "Work in "+defaultIfEmpty(v.SpaceID, "this Space"))
	for i := range v.Forks {
		if v.Forks[i].Name != "" {
			continue
		}
		for _, ag := range m.agents {
			if ag.ID == v.Forks[i].ID {
				v.Forks[i].Name = agentDisplayName(ag)
				break
			}
		}
		if v.Forks[i].Name == "" && m.focusedAgent != nil && m.focusedAgent.ID == v.Forks[i].ID {
			v.Forks[i].Name = agentDisplayName(*m.focusedAgent)
		}
	}
	switch v.State {
	case "delivered":
		v.CanUndo = v.ChangeID != "" && (ch == nil || ch.Status == brain.ForgeStatusLanded)
	case "ready":
		v.CanDeliver = v.ChangeID != "" && (ch == nil || ch.Status == brain.ForgeStatusReady)
	case "started":
		v.Now = m.runCardNow(v, ch)
	}
	if expanded {
		v.Detail = m.runCardDetail(v, ch, width)
	}
	return v
}

// runCardDetailLimit caps each section of an expanded card. The full view is /changes.
const runCardDetailLimit = 60

// runCardDetail is the expanded body: checks, the diff and the steps of the run, reusing
// the views of the change history.
func (m Model) runCardDetail(v RunCardView, ch *brain.ForgeChange, width int) []string {
	innerW := max(24, width-6)
	if ch == nil {
		return []string{m.theme.MetaText.Render("Details appear once the change is recorded.")}
	}
	full := m.forgeFull(*ch)
	section := func(title string, body []string) []string {
		out := []string{m.theme.AsstLabel.Render(title)}
		if len(body) > runCardDetailLimit {
			more := len(body) - runCardDetailLimit
			body = append(body[:runCardDetailLimit:runCardDetailLimit], m.theme.MetaText.Render(pluralize(more, "more line", "more lines")+" in /changes"))
		}
		return append(out, body...)
	}
	var checks []string
	if s := m.forgeSensorSummary(*ch); s != "" {
		checks = append(checks, s)
	}
	for _, ev := range m.runCardCI[ch.ID] {
		checks = append(checks, m.theme.TextStyle.Render(clipText(deliveryEventWords(ev), innerW)))
	}
	if len(checks) == 0 {
		checks = []string{m.theme.MetaText.Render(pick(m.forgeRunStepsID == v.RunID, "No checks reported", "Loading the checks"))}
	}
	diff, _, _ := m.renderForgeDiffLines(full, innerW)
	out := section("Checks", checks)
	out = append(out, section("Diff", diff)...)
	return append(out, section("Steps", m.renderForgeSteps(*ch, innerW))...)
}

// deliveryEventWords says what a delivery event of a change means.
func deliveryEventWords(ev brain.DeliveryEvent) string {
	words := map[string]string{
		"landed": "Landed on main", "mirror_failed": "Could not push to the remote", "delivery_failed": "Could not deliver",
		"ci_watching": "Watching CI", "ci_passed": "CI passed", "ci_failed": "CI failed", "ci_unknown": "CI did not finish in time",
		"ci_repair_started": "Started a repair", "ci_repair_passed": "The repair passed CI", "ci_repair_failed": "The repair failed CI",
		"ci_repair_unknown": "The repair CI did not finish in time", "ci_reverted": "Reverted because CI still failed",
		"ci_revert_failed": "Could not revert",
	}[ev.Kind]
	words = defaultIfEmpty(words, strings.ReplaceAll(ev.Kind, "_", " "))
	if d := strings.Join(strings.Fields(ev.Detail), " "); d != "" {
		words += ": " + d
	}
	return words
}

// renderRunCard draws a card. The first row is the title, the second what happens now or
// how it ended, then one indented row per agent that joined. The expanded body follows.
func renderRunCard(theme Theme, v RunCardView, docW int, expanded, focused, hovered bool, opts StreamRenderOptions) (string, []LineRange) {
	contentW := max(20, docW-6)
	ended := runCardEnded(v.State)
	var glyph string
	switch v.State {
	case "delivered":
		glyph = theme.BadgeOK.Render("✓")
	case "ready":
		glyph = theme.BadgeOK.Render("◇")
	case "failed":
		glyph = theme.BadgeErr.Render("✕")
	case "reverted", "undone":
		glyph = theme.MetaText.Render("↶")
	default:
		glyph = theme.CyanPill.Render(defaultIfEmpty(opts.Pulse, "»"))
	}
	label := v.DisplayID
	if v.SpaceID != "" && v.SpaceID != opts.Project {
		label = strings.TrimSpace(v.SpaceID + " " + v.DisplayID)
	}
	fold := pick(expanded, "▾", "▸")
	right := theme.MetaText.Render(strings.TrimSpace(label + " " + fold))
	titleW := max(10, contentW-ansi.StringWidth(label)-3)
	lines := []string{rowWithRight(" "+glyph+" "+pick(hovered, theme.HoverBold, theme.AsstLabel).Render(clipText(v.Title, titleW)), right+" ", docW)}
	zones := []LineRange{{0, 1, 0, -1, "run_card", v.RunID}}

	status := v.Now
	statusStyle := theme.TextStyle
	if ended {
		status = runCardEndLine(v)
		statusStyle = pick(v.State == "failed", theme.BadgeErr, pick(v.State == "delivered" || v.State == "ready", theme.BadgeOK, theme.MetaText))
	} else if !v.StartedAt.IsZero() && !opts.Now.IsZero() {
		status += "   " + formatLiveTimer(opts.Now.Sub(v.StartedAt))
	}
	var action, actionKind string
	switch {
	case v.CanUndo:
		action, actionKind = displayKey(opts.Keys.First("block_undo"))+" undo", "run_card_undo"
	case v.CanDeliver:
		action, actionKind = displayKey(opts.Keys.First("block_deliver"))+" deliver", "run_card_deliver"
	}
	statusLine := "   " + statusStyle.Render(clipText(status, max(8, contentW-ansi.StringWidth(action)-2)))
	if action != "" {
		statusLine = rowWithRight(statusLine, theme.KeyCap.Render(action)+" ", docW)
		zones = append(zones, LineRange{1, 2, 0, -1, actionKind, v.RunID})
	} else {
		zones = append(zones, LineRange{1, 2, 0, -1, "run_card", v.RunID})
	}
	lines = append(lines, statusLine)

	for _, f := range v.Forks {
		state := f.State
		if state == "" && ended {
			state = pick(v.State == "delivered" || v.State == "ready", "done", "stopped")
		}
		var mark string
		switch state {
		case "":
			mark = theme.CyanPill.Render(defaultIfEmpty(opts.Pulse, "»") + " working")
		case "delivered", "ready", "done":
			mark = theme.BadgeOK.Render("✓ done")
		case "failed":
			mark = theme.BadgeErr.Render("✕ failed")
		default:
			mark = theme.MetaText.Render("stopped")
		}
		model := ""
		if f.Model != "" && opts.ModelName != nil {
			model = opts.ModelName(f.Model)
		}
		what := strings.TrimRight(defaultIfEmpty(f.Text, "Another agent joined."), ".")
		name := ""
		if f.Name != "" {
			name = theme.AsstLabel.Render(clipText(f.Name, 20))
		}
		left := "     " + theme.MetaText.Render("↳") + " " + strings.Join(appendNonEmpty(nil, name, pick(model != "", theme.AsstLabel.Render(model), ""), theme.TextStyle.Render(clipText(what, max(8, contentW-ansi.StringWidth(model)-ansi.StringWidth(name)-18)))), "  ")
		lines = append(lines, rowWithRight(left, mark+" ", docW))
	}
	if expanded {
		for _, dl := range v.Detail {
			lines = append(lines, "     "+dl)
		}
	}
	return markFocus(theme, strings.Join(lines, "\n"), focused), zones
}

// runCardItemIdx finds the item of a run card by run ID.
func (m Model) runCardItemIdx(runID string) int {
	for i, it := range m.items {
		if it.RunCard != nil && it.RunCard.RunID == runID {
			return i
		}
	}
	return -1
}

// hasRunCard reports whether a run already has a card in the conversation.
func (m Model) hasRunCard(runID string) bool { return runID != "" && m.runCardItemIdx(runID) >= 0 }

// toggleRunCard folds or unfolds a card and loads what its body shows.
func (m *Model) toggleRunCard(runID string) tea.Cmd {
	if m.expandedRunCards == nil {
		m.expandedRunCards = map[string]bool{}
	}
	m.expandedRunCards[runID] = !m.expandedRunCards[runID]
	m.refreshViewportContent()
	if !m.expandedRunCards[runID] {
		return nil
	}
	idx := m.runCardItemIdx(runID)
	if idx < 0 {
		return nil
	}
	v := m.resolveRunCard(*m.items[idx].RunCard, false, 0)
	return batchNonNil(m.cmdFetchForgeDetail(v.ChangeID), m.cmdFetchForgeRunSteps(runID), m.cmdFetchDeliveryEvents(v.ChangeID))
}

// runCardAction runs Undo or Deliver on the card of a run.
func (m Model) runCardAction(runID, action string) (tea.Model, tea.Cmd) {
	idx := m.runCardItemIdx(runID)
	if idx < 0 {
		return m, nil
	}
	v := m.resolveRunCard(*m.items[idx].RunCard, false, 0)
	switch {
	case action == "undo" && v.CanUndo:
		m.forgeActionPending = "Undoing " + v.DisplayID
		return m, batchNonNil(m.cmdUndoForgeChange(v.ChangeID), m.ensureAnimTick())
	case action == "deliver" && v.CanDeliver:
		m.forgeActionPending = "Delivering " + v.DisplayID
		return m, batchNonNil(m.cmdLandForgeChange(v.ChangeID), m.ensureAnimTick())
	case action == "undo":
		return m, m.setNotice("This change can no longer be undone here, open /changes", noticeTTL)
	}
	return m, m.setNotice("This change is not waiting for delivery", noticeTTL)
}

type deliveryEventsMsg struct {
	changeID string
	events   []brain.DeliveryEvent
	err      error
}

func (m Model) cmdFetchDeliveryEvents(changeID string) tea.Cmd {
	if m.client == nil || changeID == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		evs, err := apiKey[[]brain.DeliveryEvent](client, ctx, http.MethodGet, "/api/v1/forge/changes/"+url.PathEscape(changeID)+"/delivery-events", nil, "events")
		return deliveryEventsMsg{changeID: changeID, events: evs, err: err}
	})
}

// hasLiveRunCard reports whether a card in the conversation still works, so its timer ticks.
func (m Model) hasLiveRunCard() bool {
	for _, it := range m.items {
		if it.RunCard != nil && !runCardEnded(it.RunCard.State) {
			return true
		}
	}
	return false
}

// refreshRunCards redraws the conversation when a card shows the data that just arrived.
func (m *Model) refreshRunCards() {
	if m.activeTab == TabStream && len(m.expandedRunCards) > 0 {
		m.refreshViewportContent()
	}
}
