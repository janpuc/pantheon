package tui

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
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

	// Resolved from the live change before every render.
	Title, Now, Facts, PreviewURL string
	ThumbnailID                   string
	Failed, Passed                []brain.CheckFact
	Steps, Tokens                 int
	EndedAt                       time.Time
	CanUndo, CanDeliver           bool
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
	if c == nil {
		return out
	}
	if c.State == "live" && c.SpaceID != "" {
		out = append(out, ChatItem{ID: ev.ID, Role: "run_card", ProjectID: ev.ProjectID, CreatedAt: ev.CreatedAt,
			RunCard: &RunCardView{State: "live", SpaceID: c.SpaceID, PreviewURL: ev.Payload.URL}})
		return out
	}
	if c.RunID == "" {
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

// runCardItemIdx finds the item of a run card by run ID.
func (m Model) runCardItemIdx(runID string) int {
	for i, it := range m.items {
		if runID != "" && it.RunCard != nil && it.RunCard.RunID == runID {
			return i
		}
	}
	return -1
}

func newestFinishedCard(items []ChatItem, resolve func(RunCardView) RunCardView) RunCardView {
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].RunCard == nil {
			continue
		}
		v := resolve(*items[i].RunCard)
		if v.RunID != "" && runCardEnded(v.State) {
			return v
		}
	}
	return RunCardView{}
}

// hasLiveRunCard reports whether a card in the conversation still works, so its timer ticks.
func (m Model) hasLiveRunCard() bool {
	for _, it := range m.items {
		if it.RunCard != nil && it.RunCard.State != "live" && !runCardEnded(it.RunCard.State) {
			return true
		}
	}
	return false
}

var runCardDiffRe = regexp.MustCompile(`(\d+) files? changed, \+(\d+)\s*/\s*-(\d+)`)

// runCardDiff turns a stored diff stat into "3 files +117 −18".
func runCardDiff(stat string) string {
	if m := runCardDiffRe.FindStringSubmatch(stat); m != nil {
		files, _ := strconv.Atoi(m[1])
		return strings.Join(appendNonEmpty(nil, pluralize(files, "file", "files"), "+"+m[2], pick(m[3] != "0", "−"+m[3], "")), " ")
	}
	return ""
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

func (m *Model) mergeLiveCards(events []StreamEventPayload) {
	for _, it := range m.mapEventsToChatItems(events) {
		if it.RunCard == nil {
			continue
		}
		if idx := m.runCardItemIdx(it.RunCard.RunID); idx >= 0 {
			m.items[idx] = it
		} else {
			if it.ID != "" {
				found := false
				for _, old := range m.items {
					if old.ID == it.ID {
						found = true
						break
					}
				}
				if found {
					continue
				}
			}
			m.items = append(m.items, it)
		}
	}
}

func (m *Model) addDispatchCards(dispatches []DispatchRef) {
	for _, d := range dispatches {
		if d.RunID == "" || m.runCardItemIdx(d.RunID) >= 0 {
			continue
		}
		v := dispatchCard(d)
		v.StartedAt = m.now()
		m.items = append(m.items, ChatItem{Role: "run_card", ProjectID: m.project, RunCard: &v})
	}
}

func cardStepText(tool, arg, phase string) string {
	name := strings.ToLower(cleanToolDisplayName(tool))
	file := func(verb string) string {
		base := path.Base(strings.TrimSpace(arg))
		if !cardFilename.MatchString(base) {
			return verb + " files"
		}
		return verb + " " + base
	}
	switch name {
	case "write_file", "edit_file", "write", "edit", "apply_patch":
		return file("Editing")
	case "read_file", "read":
		return file("Reading")
	case "search", "rg", "glob", "list_files", "ls":
		return "Looking through files"
	case "run_sensors", "test", "tests", "go test":
		return "Running tests"
	case "shell", "run", "bash", "exec", "run_command":
		if cardTestCommand.MatchString(strings.TrimSpace(arg)) {
			return "Running tests"
		}
		return "Running a command"
	case "browser", "browser_check", "publish_preview", "preview", "page", "check_page":
		return "Checking the page"
	case "ask_user":
		return "Asking a question"
	case "code":
		return "Running a tool"
	}
	return runPhaseWords(phase)
}

var cardFilename = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,72}$`)
var cardTestCommand = regexp.MustCompile(`^(go test|npm test|pytest|cargo test|make test)( |$)`)

func (m Model) runCardNow(v RunCardView, ch *brain.ForgeChange) string {
	if ch != nil && ch.Status == brain.ForgeStatusFrozen {
		return "Paused"
	}
	var step brain.RunStep
	if m.status != nil {
		step = m.status.ActiveRunSteps[v.RunID]
	}
	phase := step.Phase
	if phase == "" && ch != nil {
		phase = m.forgeMeta[ch.ID].CurrentStep
	}
	if step.WaitReason != "" {
		return waitWords(step.WaitReason)
	}
	tool, arg := agentTool(step)
	if len(step.FilesTouched) > 0 {
		arg = step.FilesTouched[0]
	}
	now := cardStepText(tool, arg, phase)
	if !step.StartedAt.IsZero() && step.Status == "running" {
		if quiet := m.now().Sub(step.StartedAt); quiet > 45*time.Second {
			now += " · no update for " + formatDurationMs(quiet.Milliseconds())
		}
	}
	return now
}

// waitWords says why a run waits, so each waiting state reads differently.
func waitWords(reason string) string {
	switch r := strings.ToLower(reason); {
	case strings.Contains(r, "sandbox") || strings.Contains(r, "slot") || strings.Contains(r, "capacity"):
		return "Waiting for a sandbox"
	case strings.Contains(r, "retry") || strings.Contains(r, "rate"):
		return "Retrying"
	case strings.Contains(r, "disconnect") || strings.Contains(r, "lease"):
		return "Disconnected, reconnecting"
	}
	return "Waiting"
}

// checkWord names a check the way a card reads it.
func checkWord(name string) string {
	switch n := strings.ToLower(name); {
	case strings.Contains(n, "test"):
		return "tests"
	case strings.Contains(n, "build") || strings.Contains(n, "compile"):
		return "build"
	case strings.Contains(n, "lint") || strings.Contains(n, "vet"):
		return "lint"
	case strings.Contains(n, "page") || strings.Contains(n, "preview") || strings.Contains(n, "browser") || strings.Contains(n, "visual"):
		return "page"
	}
	return strings.ReplaceAll(name, "_", " ")
}

// resolveRunCard fills a card from the live change before it is drawn. The live change wins
// over the stored milestone, so a card never shows an older state than the work has.
func (m Model) resolveRunCard(v RunCardView) RunCardView {
	if v.State == "live" {
		return v
	}
	if ag := m.agentByRef(v.RunID); ag != nil {
		v.ThumbnailID = ag.ScreenshotArtifactID
		v.PreviewURL = resolvePreviewURL(m.baseURL(), ag.PreviewURL)
	}
	if ps := m.activePreviewsForAgent(v.RunID); len(ps) > 0 {
		v.ThumbnailID = defaultIfEmpty(v.ThumbnailID, ps[0].ArtifactID)
	}
	ch := m.forgeChangeByID(v.ChangeID)
	if ch == nil {
		ch = m.forgeChangeForRun(v.RunID)
	}
	var row ForgeRow
	if ch != nil {
		row = m.forgeMeta[ch.ID]
		v.ChangeID, v.SpaceID = ch.ID, defaultIfEmpty(ch.SpaceID, v.SpaceID)
		v.DisplayID = defaultIfEmpty(v.DisplayID, brain.ForgeDisplayID(ch.Number))
		v.Title = forgeDisplayTitle(*ch)
		v.Model = defaultIfEmpty(m.forgeChangeModel(*ch), v.Model)
		v.PreviewURL = defaultIfEmpty(resolvePreviewURL(m.baseURL(), ch.PreviewURL), v.PreviewURL)
		v.Tokens = row.Tokens
		switch ch.Status {
		case brain.ForgeStatusLanded:
			v.State = "delivered"
		case brain.ForgeStatusReady:
			v.State = "ready"
		case brain.ForgeStatusGate, brain.ForgeStatusConflict:
			v.State = "waiting"
			v.Now = "Waiting on you"
			if ch.Gate != nil && ch.Gate.Question != "" {
				v.Now = ch.Gate.Question
			} else if ch.Status == brain.ForgeStatusConflict {
				v.Now = "It conflicts with main. Say how to resolve it"
			}
		case brain.ForgeStatusAbandoned, brain.ForgeStatusDeclined:
			v.State = pick(v.State == "failed", "failed", "undone")
		case brain.ForgeStatusFailed:
			v.State = "failed"
			v.Reason = defaultIfEmpty(v.Reason, ch.StatusReason)
		}
		if ch.StatusChangedAt != nil {
			v.EndedAt = *ch.StatusChangedAt
		} else {
			v.EndedAt = ch.UpdatedAt
		}
		if v.DiffStat == "" && (ch.Additions > 0 || ch.Deletions > 0) {
			v.DiffStat = fmt.Sprintf("%d files changed, +%d/-%d", row.FileCount, ch.Additions, ch.Deletions)
		}
	}
	v.Title = defaultIfEmpty(v.Title, "Work in "+defaultIfEmpty(v.SpaceID, "this Space"))
	if v.State == "started" && v.StartedAt.IsZero() {
		for _, r := range m.runs {
			if r.ID == v.RunID {
				v.StartedAt = r.StartedAt
			}
		}
	}
	for _, r := range m.runs {
		if r.ID == v.RunID {
			v.Steps = r.Steps
			v.Tokens = max(v.Tokens, r.InputTokens+r.OutputTokens)
		}
	}
	for i := range v.Forks {
		if v.Forks[i].Name == "" {
			if ag := m.agentByRef(v.Forks[i].ID); ag != nil {
				v.Forks[i].Name = agentDisplayName(*ag)
			}
		}
	}
	var facts []string
	if d := runCardDiff(v.DiffStat); d != "" {
		facts = append(facts, d)
	}
	for _, c := range row.Checks {
		switch c.Status {
		case "passed":
			v.Passed = append(v.Passed, c)
			facts = append(facts, checkWord(c.Name)+" ✓")
		case "failed":
			v.Failed = append(v.Failed, c)
		}
	}
	if row.ElapsedMs != nil && runCardEnded(v.State) {
		facts = append(facts, formatDurationMs(*row.ElapsedMs))
	}
	v.Facts = strings.Join(facts, " · ")
	switch v.State {
	case "delivered":
		v.CanUndo = v.ChangeID != ""
	case "ready":
		v.CanDeliver = v.ChangeID != ""
	case "started", "":
		v.State = "started"
		v.Now = m.runCardNow(v, ch)
	}
	return v
}

// runCardEndLine is the outcome line of a finished card when it has no facts to show.
func runCardEndLine(v RunCardView) string {
	switch v.State {
	case "failed":
		return "Could not finish: " + strings.TrimRight(defaultIfEmpty(v.Reason, "the build stopped"), ".")
	case "undone":
		return "Undone"
	case "ready":
		return "Ready to land, say \"land it\""
	}
	return defaultIfEmpty(v.Text, "Finished")
}

// cardState is the glyph, its style and the state word of a card.
func cardState(theme Theme, v RunCardView, opts StreamRenderOptions) (glyph string, word string) {
	clock := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return " " + t.Local().Format("15:04")
	}
	switch v.State {
	case "delivered":
		return theme.TextStyle.Render("✓"), "landed" + clock(v.EndedAt)
	case "ready":
		return theme.AmberPill.Render("◆"), "ready to land"
	case "waiting":
		return theme.AmberPill.Render("◆"), "waiting on you"
	case "failed":
		return theme.BadgeErr.Render("×"), "failed" + clock(v.EndedAt)
	case "undone", "reverted":
		return theme.MetaText.Render("↶"), "undone"
	}
	word = "working"
	if !v.StartedAt.IsZero() && !opts.Now.IsZero() {
		word += " " + formatLiveTimer(opts.Now.Sub(v.StartedAt))
	}
	return theme.CyanPill.Render(pick(opts.Frame/4%2 == 0, "○", "◌")), word
}

// renderRunCard draws a work card: the title with the change and its state, what happens
// now or what came out, then the evidence. Failed checks stay visible. Keys show only on
// the focused card, so each hint appears once.
func renderRunCard(theme Theme, v RunCardView, docW int, focused, hovered bool, opts StreamRenderOptions) (string, []LineRange) {
	if v.State == "live" {
		left := " " + theme.TextStyle.Render("● "+clipText(v.SpaceID, max(8, docW/3))+" is live")
		if v.PreviewURL != "" {
			room := docW - ansi.StringWidth(left) - 4
			if room > 12 {
				left += "  " + FormatOSC8Link(v.PreviewURL, theme.MetaText.Render(clipText(v.PreviewURL, room)))
			}
		}
		return clampPaneLine(left, docW), nil
	}
	narrow := docW < 70
	inner := max(20, docW-2)
	glyph, word := cardState(theme, v, opts)
	label := v.DisplayID
	if !narrow && v.SpaceID != "" && v.SpaceID != opts.Project {
		label = strings.TrimSpace(v.SpaceID + " " + v.DisplayID)
	}
	right := theme.MetaText.Render(strings.Join(appendNonEmpty(nil, label, word), pick(narrow, " ", " · ")))
	titleW := max(8, inner-ansi.StringWidth(right)-4)
	titleStyle := pick(hovered, theme.HoverBold, theme.AsstLabel)
	if focused {
		titleStyle = titleStyle.Reverse(true)
	}
	title := titleStyle.Render(clipText(v.Title, titleW))
	lines := []string{rowWithRight(" "+glyph+" "+title, right+" ", docW)}
	row := func(left, right string) {
		lines = append(lines, rowWithRight("   "+left, pick(right != "", right+" ", ""), docW))
	}
	textW := func(right string) int { return max(8, inner-3-ansi.StringWidth(right)-2) }

	ended := runCardEnded(v.State)
	switch {
	case v.State == "started":
		model := ""
		if !narrow && v.Model != "" && opts.ModelName != nil {
			model = theme.MetaText.Render(opts.ModelName(v.Model))
		}
		now := v.Now
		if v.Steps > 0 && !narrow {
			now += fmt.Sprintf(" · step %d", v.Steps)
		}
		row(theme.TextStyle.Render(clipText(now, textW(model))), model)
		var seen []string
		for _, c := range v.Passed {
			seen = append(seen, theme.TextStyle.Render("✓ "+checkWord(c.Name)+" passed"))
		}
		for _, c := range v.Failed {
			seen = append(seen, theme.BadgeErr.Render("× ")+theme.TextStyle.Render(clipText(defaultIfEmpty(c.Reason, checkWord(c.Name)+" failed"), max(12, textW("")/2))))
		}
		if len(seen) > 0 {
			row(strings.Join(seen, "   "), "")
		}
	case v.State == "waiting":
		row(theme.AmberPill.Render(clipText(v.Now, textW(""))), "")
	case v.State == "failed":
		row(theme.BadgeErr.Render(clipText(runCardEndLine(v), textW(""))), "")
	case v.Facts != "":
		row(theme.MetaText.Render(clipText(v.Facts, textW(""))), "")
	default:
		row(theme.MetaText.Render(clipText(runCardEndLine(v), textW(""))), "")
	}
	if v.State != "started" {
		for _, c := range v.Failed {
			why := strings.Join(appendNonEmpty(nil, checkWord(c.Name), c.Reason), ": ")
			row(theme.BadgeErr.Render("× ")+theme.TextStyle.Render(clipText(why, textW("")-2)), "")
		}
	}
	if v.PreviewURL != "" && (ended || v.State == "ready") {
		for i, part := range wrapHard(v.PreviewURL, max(16, inner-5)) {
			pref := pick(i == 0, "→ ", "  ")
			row(theme.CyanPill.Render(pref)+FormatOSC8Link(v.PreviewURL, theme.CyanPill.Render(part)), "")
		}
	}
	if v.ThumbnailID != "" && ended {
		preview := previewImage(v.ThumbnailID)
		img := ""
		if opts.thumbnailRun == v.RunID {
			img = renderAttachmentImages(theme, []brain.Artifact{preview}, docW, opts.InlineImagesEnabled, opts.KittyCache)
		}
		if img == "" {
			img = theme.MetaText.Render("preview.png")
		}
		lines = append(lines, strings.Split(indentBlock(img, "   "), "\n")...)
	}
	var tail []string
	if n := len(v.Forks); n > 0 {
		tail = append(tail, pluralize(n, "helper", "helpers"))
	}
	if len(tail) > 0 {
		last := len(lines) - 1
		if lw := ansi.StringWidth(lines[last]); last == 0 || lw+ansi.StringWidth(strings.Join(tail, "   "))+4 > docW || strings.TrimSpace(ansi.Strip(lines[last])) == "" {
			lines = append(lines, "")
			last++
		}
		lines[last] = rowWithRight(strings.TrimRight(lines[last], " "), theme.MetaText.Render(strings.Join(tail, "   "))+" ", docW)
	}
	zones := []LineRange{{0, len(lines), 0, -1, "run_card", v.RunID}}
	card := markFocus(theme, strings.Join(lines, "\n"), focused)
	if opts.Questions != nil {
		if qs := opts.Questions(v.RunID, docW); len(qs) > 0 {
			card += "\n" + strings.Join(qs, "\n")
		}
	}
	return card, zones
}

// runCardAction runs undo or land on the card of a run.
func (m Model) runCardAction(runID, action string) (tea.Model, tea.Cmd) {
	idx := m.runCardItemIdx(runID)
	var card RunCardView
	if idx >= 0 {
		card = *m.items[idx].RunCard
	} else {
		card = RunCardView{RunID: runID}
	}
	v := m.resolveRunCard(card)
	switch {
	case action == "undo" && v.CanUndo:
		m.forgeActionPending = "Undoing " + v.DisplayID
		return m, batchNonNil(m.cmdUndoForgeChange(v.ChangeID), m.ensureAnimTick())
	case action == "land" && v.CanDeliver:
		m.forgeActionPending = "Landing " + v.DisplayID
		return m, batchNonNil(m.cmdLandForgeChange(v.ChangeID), m.ensureAnimTick())
	case action == "undo":
		return m, m.setNotice("This work has not landed, so there is nothing to undo", noticeTTL)
	}
	return m, m.setNotice("This work is not waiting to land", noticeTTL)
}
