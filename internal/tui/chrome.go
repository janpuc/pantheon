package tui

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/usage"
)

const (
	noticeTTL     = 3 * time.Second
	undoNoticeTTL = 8 * time.Second
	minTermWidth  = 40
	minTermHeight = 10
	clipMarker    = "→"
)

// chromeLayout is the single source of row geometry for rendering and mouse hit tests.
// Chrome costs five rows from 30 rows up (header, rule, rail, composer, status), four
// under 30 where the header rule goes, and three under 14 where the status folds into the rail.
type chromeLayout struct {
	w, h     int
	tooSmall bool
	headerH  int
	statusH  int
	bodyTop  int
	bodyH    int
}

func (m Model) layout() chromeLayout {
	w, h := m.dims()
	l := chromeLayout{w: w, h: h, tooSmall: w < minTermWidth || h < minTermHeight, headerH: 1, statusH: 1}
	if h >= 30 {
		l.headerH = pick(m.focusedAgentID != "", 3, 2)
	}
	if h < 14 {
		l.statusH = 0
	}
	l.bodyTop = l.headerH
	l.bodyH = max(1, h-l.headerH-l.statusH)
	return l
}

func (m Model) bodyTopY() int { return m.layout().bodyTop }

// overlaysFullScreen reports whether overlays own every row between header and status row.
func (m Model) overlaysFullScreen() bool {
	_, h := m.dims()
	return h < 30
}

// clipText cuts s to at most maxW cells on a word boundary and marks the cut with the clip
// marker. The full text must always stay reachable elsewhere.
func clipText(s string, maxW int) string {
	s = strings.TrimSpace(s)
	if maxW <= 0 {
		return ""
	}
	if ansi.StringWidth(s) <= maxW {
		return s
	}
	if maxW == 1 {
		return clipMarker
	}
	cut := strings.TrimRight(ansi.Truncate(s, maxW-1, ""), " ")
	if next := []rune(s)[len([]rune(cut)):]; len(next) > 0 && next[0] != ' ' {
		if i := strings.LastIndex(cut, " "); i > 0 {
			cut = strings.TrimRight(cut[:i], " ,.:")
		}
	}
	return cut + clipMarker
}

// formatLiveTimer renders a ticking timer as m:ss.
func formatLiveTimer(d time.Duration) string {
	secs := int(max(0, d).Seconds())
	if secs >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", secs/3600, (secs%3600)/60, secs%60)
	}
	return fmt.Sprintf("%d:%02d", secs/60, secs%60)
}

// formatDurationMs renders a finished duration compactly: 0.4s, 12s, 1m43s.
func formatDurationMs(ms int64) string {
	switch {
	case ms <= 0:
		return ""
	case ms < 10_000:
		return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
	case ms < 60_000:
		return fmt.Sprintf("%ds", ms/1000)
	default:
		return fmt.Sprintf("%dm%02ds", ms/60_000, (ms%60_000)/1000)
	}
}

// formatThoughtDuration renders the length of a thought in whole seconds, so a short
// thought reads as 7s.
func formatThoughtDuration(ms int64) string {
	switch {
	case ms <= 0:
		return ""
	case ms < 60_000:
		return fmt.Sprintf("%ds", ms/1000)
	default:
		return formatDurationMs(ms)
	}
}

// formatLocalClock renders an instant in the user's local zone: a clock time inside 24 h,
// weekday and time inside a week, day and month beyond.
func formatLocalClock(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	lt, ln := t.Local(), now.Local()
	d := lt.Sub(ln)
	switch {
	case d > -24*time.Hour && d < 24*time.Hour:
		return lt.Format("15:04")
	case d > -7*24*time.Hour && d < 7*24*time.Hour:
		return lt.Format("Mon 15:04")
	default:
		return lt.Format("2 Jan")
	}
}

// pulse is the one cell running glyph. Motion stops when the terminal loses focus.
func (m Model) pulse() string {
	if !m.focused {
		return "»"
	}
	return ChevronPulse(m.animFrame)
}

// workCounts counts the work that is not on screen: running and waiting on you. A card in
// view already says it, so it is not counted again. waitingIn names the Space when all
// waiting work sits in one other Space.
type workCounts struct {
	working, waiting, questions int
	waitingIn, questionsIn      string
	firstWorking, firstWaiting  string
}

func (m Model) offscreenWork() workCounts {
	var c workCounts
	spaces := map[string]bool{}
	for _, ch := range m.forgeChanges {
		if idx := m.runCardItemIdx(ch.RunID); idx >= 0 && m.itemOnScreen(idx) {
			continue
		}
		switch {
		case ch.Status == brain.ForgeStatusForging:
			c.working++
			c.firstWorking = pick(c.firstWorking == "", ch.ID, c.firstWorking)
		case waitsOnYou(ch.Status):
			c.waiting++
			c.firstWaiting = pick(c.firstWaiting == "", ch.ID, c.firstWaiting)
			spaces[ch.SpaceID] = true
		}
	}
	if len(spaces) == 1 {
		for sp := range spaces {
			if sp != m.project {
				c.waitingIn = sp
			}
		}
	}
	qSpaces := map[string]bool{}
	for _, q := range m.openQuestions() {
		if q.AgentID != "" && q.SpaceID == m.project {
			if idx := m.runCardItemIdx(q.AgentID); idx >= 0 && m.itemOnScreen(idx) {
				continue
			}
		}
		c.questions++
		qSpaces[q.SpaceID] = true
	}
	if len(qSpaces) == 1 {
		for sp := range qSpaces {
			if sp != m.project {
				c.questionsIn = sp
			}
		}
	}
	return c
}

// itemOnScreen reports whether any row of a conversation item is in the viewport.
func (m Model) itemOnScreen(idx int) bool {
	if idx < 0 || idx >= len(m.streamTurnStarts) {
		return false
	}
	start := m.streamTurnStarts[idx]
	end := m.viewport.TotalLineCount()
	if idx+1 < len(m.streamTurnStarts) {
		end = m.streamTurnStarts[idx+1]
	}
	top, bottom := m.viewport.YOffset, m.viewport.YOffset+m.viewport.Height
	return end > top && start < bottom
}

type chromeChip struct {
	id, text string
	w        int
}

func (m Model) hoverable(id string, normal lipgloss.Style, text string) string {
	return pick(m.hoveredTarget == id, m.theme.HoverBold, normal).Render(text)
}

// headerLayout renders the single header row: identity and surfaces on the left, live
// attention counters and the mounted Space on the right. Zero counters are not drawn.
func (m Model) headerLayout(width int) (string, []HitZone) {
	width = pick(width > 0, width, 80)
	var zones []HitZone
	x := 1
	left := " " + m.theme.LuminousBold.Render(BrandGlyph)
	x += lipgloss.Width(BrandGlyph)
	title := defaultIfEmpty(m.project, "Stream")
	st := pick(m.hoveredTarget == "tab:stream", m.theme.HoverUnderline, m.theme.AsstLabel)
	left += " " + st.Render(title)
	zones = append(zones, HitZone{"tab:stream", x + 1, 0, x + 1 + lipgloss.Width(title), 1})
	x += 1 + lipgloss.Width(title)
	if breadcrumb := m.agentFocusBreadcrumb(); breadcrumb != "" {
		left += "  " + m.theme.MetaText.Render(clipText(breadcrumb, 28))
		x += 2 + lipgloss.Width(clipText(breadcrumb, 28))
	}

	work := m.offscreenWork()
	counters := func(level int) []chromeChip {
		var out []chromeChip
		add := func(id, glyph string, n int, word string, st lipgloss.Style) {
			if n <= 0 {
				return
			}
			txt := fmt.Sprintf("%s %d", glyph, n)
			if level < 2 {
				txt += " " + word
			}
			out = append(out, chromeChip{id, m.hoverable(id, st, txt), lipgloss.Width(txt)})
		}
		add("count:running", m.pulse(), work.working, "working", m.theme.CyanPill)
		add("count:needs", "◆", work.waiting, pick(work.waitingIn != "", "in "+work.waitingIn, "waiting"), m.theme.AmberPill)
		add("count:questions", "◆", work.questions, pick(work.questionsIn != "", "in "+work.questionsIn, pick(work.questions == 1, "question", "questions")), m.theme.AmberPill)
		return out
	}
	avail := width - x - 3
	var chips []chromeChip
	for level := pick(width < 60, 1, 0); level <= 2; level++ {
		chips = counters(level)
		total := 0
		for _, c := range chips {
			total += c.w + 3
		}
		if total-3 <= avail {
			break
		}
	}
	rightW := 0
	parts := make([]string, len(chips))
	for i, c := range chips {
		parts[i] = c.text
		rightW += c.w + pick(i > 0, 3, 0)
	}
	rx := max(x+2, width-1-rightW)
	for _, c := range chips {
		zones = append(zones, HitZone{c.id, rx, 0, rx + c.w, 1})
		rx += c.w + 3
	}
	line := left + strings.Repeat(" ", max(2, width-1-rightW-x)) + strings.Join(parts, "   ")
	return clampPaneLine(line, width), zones
}

func (m Model) renderHeader(width int) string {
	if m.focusedAgentID != "" {
		hh := m.layout().headerH
		rows := m.agentHeaderLines(width, pick(hh >= 3, 2, 1))
		if hh > 1 {
			return strings.Join(rows, "\n") + "\n" + m.theme.Rule(width)
		}
		return rows[0]
	}
	line, _ := m.headerLayout(width)
	if m.layout().headerH > 1 {
		return line + "\n" + m.theme.Rule(width)
	}
	return line
}

// railState describes the one rule above the composer. It carries the live activity, a
// single beam and one timer while something runs, and stays a plain rule when idle.
type railState struct {
	label   string
	accent  lipgloss.Color
	busy    bool
	started time.Time
	right   string
	rightID string
}

func (m Model) currentRail() railState {
	rs := railState{accent: m.theme.Accent}
	switch {
	case m.localCmdRunning:
		rs.label, rs.accent, rs.busy = "Running command", m.theme.Command, true
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].Role == "local_cmd" && !m.items[i].StartedAt.IsZero() {
				rs.started = m.items[i].StartedAt
				break
			}
		}
	case m.streaming:
		rs.label, rs.busy, rs.started = m.activeStreamPhase(), true, m.streamStart
		if msg := strings.TrimSpace(m.streamStatusMessage); msg != "" {
			rs.label, rs.accent = msg, m.theme.Note
		}
	case m.uploadingFiles > 0:
		rs.label, rs.busy, rs.started = fmt.Sprintf("Uploading %d files", m.uploadingFiles), true, m.uploadStart
		if m.pendingSubmit {
			rs.label = "Sending once the upload finishes"
		} else if len(m.uploadingNames) == 1 || (m.uploadingFiles == 1 && len(m.uploadingNames) > 0) {
			rs.label = "Uploading " + m.uploadingNames[0]
		}
	default:
		switch {
		case m.composerMode == modeQuestion:
			rs.label, rs.accent = "? side question", m.theme.Note
		case m.composerMode == modeCommand:
			rs.label, rs.accent = "! shell on this machine", m.theme.Command
		}
	}
	switch {
	case !m.autoScroll && m.viewport.TotalLineCount() > m.viewport.Height:
		below := max(0, m.viewport.TotalLineCount()-m.viewport.YOffset-m.viewport.Height)
		rs.right, rs.rightID = fmt.Sprintf("↓ %s  %s", pluralize(below, "line below", "lines below"), displayKey(m.keys.First("scroll_bottom"))), "stream:jump-bottom"
	case m.composerHiddenLines() > 0:
		rs.right = "↑ " + pluralize(m.composerHiddenLines(), "line above", "lines above")
	case m.lowPoolWarning() != "":
		rs.right, rs.rightID = m.lowPoolWarning(), "rail:quotas"
	case len(m.queued) > 0 && m.layout().h < 18:
		rs.right = fmt.Sprintf("%d queued", len(m.queued))
	case m.layout().statusH == 0 && m.status != nil:
		rs.right = m.displayModelName(m.status.ForegroundModel)
		if tank, _, _ := m.activePool(); tank != nil {
			rs.right += fmt.Sprintf(" %d%% left", int(tank.RemainingPct+0.5))
		}
	}
	return rs
}

// renderRail draws the rail at the full terminal width.
func (m Model) renderRail(width int) string {
	rs := m.currentRail()
	rule := func(n int) string {
		if n <= 0 {
			return ""
		}
		if rs.accent != m.theme.Accent && !rs.busy {
			return m.theme.RuleColored(n, rs.accent)[:0] + m.theme.fgStyleForColor(rs.accent).Render(strings.Repeat("─", n))
		}
		if m.localOn && !rs.busy {
			// The first mark of local access: a double rule, in cyan.
			return m.theme.CyanPill.Render(strings.Repeat("═", n))
		}
		return m.theme.Divider.Render(strings.Repeat("─", n))
	}
	if width < 16 {
		return rule(width)
	}
	left, leftW := "", 0
	if rs.label != "" {
		glyph := ""
		if rs.busy {
			glyph = m.theme.boldStyleForColor(rs.accent).Render(m.pulse()) + " "
		}
		maxLabel := max(6, width/2-6)
		label := clipText(rs.label, maxLabel)
		left = rule(1) + " " + glyph + m.theme.boldStyleForColor(rs.accent).Render(label) + " "
		leftW = 2 + pick(rs.busy, 2, 0) + lipgloss.Width(label) + 1
	}
	right, rightW := "", 0
	if rs.right != "" {
		txt := clipText(rs.right, max(8, width-leftW-12))
		st := pick(rs.rightID == "rail:quotas", m.theme.BadgeNote, m.theme.MetaText)
		right += " " + m.hoverable(rs.rightID, st, txt) + " "
		rightW += lipgloss.Width(txt) + 2
	}
	if rs.busy && !rs.started.IsZero() {
		timer := formatLiveTimer(m.now().Sub(rs.started))
		right += pick(rs.right != "", rule(1), "") + " " + m.theme.MetaText.Render(timer) + " "
		rightW += pick(rs.right != "", 1, 0) + len(timer) + 2
	}
	if right != "" {
		right += rule(1)
		rightW++
	}
	span := width - leftW - rightW
	if span < 1 {
		return clampPaneLine(left+right, width)
	}
	mid := rule(span)
	if rs.busy && span >= 12 {
		const beamW = 6
		pos := 0
		if m.focused {
			pos = (m.animFrame / 2) % (span - beamW + 1)
		} else {
			pos = (span - beamW) / 2
		}
		mid = rule(pos) + m.theme.boldStyleForColor(rs.accent).Render(strings.Repeat("▬", beamW)) + rule(span-pos-beamW)
	}
	return left + mid + right
}

// railRightZone returns the clickable zone of the rail's right annotation.
func (m Model) railRightZone(width, y int) (HitZone, bool) {
	rs := m.currentRail()
	if rs.rightID == "" {
		return HitZone{}, false
	}
	timerW := 0
	if rs.busy && !rs.started.IsZero() {
		timerW = len(formatLiveTimer(m.now().Sub(rs.started))) + 3
	}
	w := lipgloss.Width(rs.right)
	x2 := width - 2 - timerW
	return HitZone{rs.rightID, max(0, x2-w), y, x2, y + 1}, true
}

// lowPoolWarning names the active pool when it runs low, with the model that takes over.
func (m Model) lowPoolWarning() string {
	if m.status == nil {
		return ""
	}
	if w := m.status.LowPoolWarning; w != nil {
		next := ""
		if w.NextModel != nil {
			next = ", next " + defaultIfEmpty(w.NextModel.DisplayName, shortName(w.NextModel.Model))
		}
		return fmt.Sprintf("%s %d%% left%s", shortPoolName(defaultIfEmpty(w.PoolLabel, w.Pool))+" "+w.Window, w.LeftPct, next)
	}
	tank, pool, window := m.activePool()
	if tank == nil || pool == "" || tank.RemainingPct >= 15 {
		return ""
	}
	return fmt.Sprintf("%s %s %d%% left", pool, window, int(tank.RemainingPct+0.5))
}

// activePool resolves the tank behind the Mouth, a short pool name and its limiting window.
func (m Model) activePool() (tank *EnrichedTank, pool, window string) {
	if m.status == nil {
		return nil, "", ""
	}
	i := slices.IndexFunc(m.status.Tanks, func(t EnrichedTank) bool { return t.LogicalModel == m.status.ForegroundModel })
	if i < 0 || m.status.Tanks[i].Pool == "" {
		return nil, "", ""
	}
	tank = &m.status.Tanks[i]
	pool = tank.Pool
	if qi := slices.IndexFunc(m.status.Quotas, func(q usage.PlanQuota) bool { return q.Pool == tank.Pool }); qi >= 0 {
		q := m.status.Quotas[qi]
		if q.Status == usage.StatusUnconfigured || (q.Stale && q.LastOKAt == nil) || (q.LastOKAt != nil && time.Since(*q.LastOKAt) > 30*time.Minute) {
			return nil, "", ""
		}
		pool = shortPoolName(defaultIfEmpty(q.Label, q.Pool))
	}
	limiting := -1
	for wi, w := range tank.Windows {
		if limiting < 0 || w.RemainingPct < tank.Windows[limiting].RemainingPct {
			limiting = wi
		}
	}
	if limiting >= 0 {
		window = tank.Windows[limiting].Label
	}
	return tank, pool, window
}

// shortPoolName keeps the first word of a pool label, for example "Claude" from "Claude Subscription".
func shortPoolName(label string) string {
	if fields := strings.FieldsFunc(label, func(r rune) bool { return r == ' ' || r == '/' }); len(fields) > 0 {
		return fields[0]
	}
	return label
}

type keyHint struct {
	id, key, label string
	primary, warn  bool
}

func (m Model) hintFor(action, label string) keyHint {
	spec, _ := m.keys.Spec(action)
	return keyHint{id: "hint:" + action, key: compactKeyCap(m.keys.First(action)), label: defaultIfEmpty(label, spec.Hint)}
}

// renderHints lays hints out left to right and drops from the front until they fit, so
// the last hint (the way to all keys) always survives.
func (m Model) renderHints(hints []keyHint, maxW, startX, y int) (string, int, []HitZone) {
	type piece struct {
		s  string
		w  int
		id string
	}
	build := func(h keyHint) piece {
		keySt, lblSt := m.theme.KeyCap, m.theme.MetaText
		if h.warn {
			keySt, lblSt = m.theme.BadgeErr, m.theme.MetaText
		}
		plain := h.key + pick(h.label != "", " "+h.label, "")
		if m.hoveredTarget == h.id {
			return piece{m.theme.HoverBold.Render(plain), lipgloss.Width(plain), h.id}
		}
		if h.primary {
			chip := " " + plain + " "
			return piece{m.theme.PrimaryChip.Render(chip), lipgloss.Width(chip), h.id}
		}
		return piece{keySt.Render(h.key) + pick(h.label != "", " "+lblSt.Render(h.label), ""), lipgloss.Width(plain), h.id}
	}
	pieces := make([]piece, len(hints))
	total := 0
	for i, h := range hints {
		pieces[i] = build(h)
		total += pieces[i].w + pick(i > 0, 3, 0)
	}
	for len(pieces) > 1 && total > maxW {
		total -= pieces[0].w + 3
		pieces = pieces[1:]
	}
	if len(pieces) == 1 && total > maxW {
		return "", 0, nil
	}
	var zones []HitZone
	parts := make([]string, len(pieces))
	x := startX
	for i, p := range pieces {
		parts[i] = p.s
		zones = append(zones, HitZone{p.id, x, y, x + p.w, y + 1})
		x += p.w + 3
	}
	return strings.Join(parts, "   "), total, zones
}

// streamHints are the few keys that act right now and are not shown anywhere else on
// screen. The footer stays quiet otherwise: a focused card names its own keys.
func (m Model) streamHints() []keyHint {
	back := keyHint{id: "hint:block_back", key: "Esc", label: "back"}
	switch {
	case m.peek.Open:
		return []keyHint{m.hintFor("peek_promote", ""), m.hintFor("peek_save", ""), m.hintFor("peek_discard", "")}
	case m.focusedAgentID != "":
		hints := []keyHint{back}
		if len(m.agentHelpers()) > 0 {
			hints = append([]keyHint{{id: "hint:watch_helper", key: "Enter", label: "watch helper"}}, hints...)
		}
		if n := m.agentNewSteps(); n > 0 {
			hints = append([]keyHint{{id: "hint:follow", key: "End", label: fmt.Sprintf("follow, %s", pluralize(n, "new step", "new steps"))}}, hints...)
		}
		return hints
	case m.emptyCanvasVisible(), m.anyOverlayOpen():
		return nil
	case m.transcriptFocus && m.focusedRunCard() != nil:
		return []keyHint{back}
	case m.transcriptFocus:
		return []keyHint{m.hintFor("block_copy", ""), back}
	case m.streaming:
		return []keyHint{{id: "hint:send", key: "⏎", label: "queue"}, {id: "hint:interrupt", key: "^C", label: "stop"}}
	case m.localCmdRunning:
		return []keyHint{{id: "hint:interrupt", key: "^C", label: "stop"}}
	case m.ghostSuffix != "":
		return []keyHint{{id: "hint:complete_all", key: "→", label: "accept"}}
	}
	return nil
}

// statusIdentity is the left half of the Stream status row: the Mouth model, the pool it
// draws on with what is left and when it resets, and the context share of the last turn.
func (m Model) statusIdentity(maxW int) string {
	if m.status == nil {
		return m.theme.MetaText.Render(pick(m.client != nil && m.client.BaseURL != "", "connecting", "offline"))
	}
	model := defaultIfEmpty(m.displayModelName(m.status.ForegroundModel), "no model set")
	tank, pool, window := m.activePool()
	var poolPlain, resetPlain string
	poolStyle := m.theme.MetaText
	if tank != nil {
		left := int(tank.RemainingPct + 0.5)
		poolPlain = strings.TrimSpace(fmt.Sprintf("%s %s %d%% left", pool, window, left))
		poolStyle = pick(left < 10, m.theme.BadgeErr, pick(left < 25, m.theme.BadgeNote, m.theme.MetaText))
		if tank.ResetAt != nil && !tank.ResetAt.IsZero() {
			resetPlain = "↻" + formatLocalClock(*tank.ResetAt, m.now())
		}
	} else if i := slices.IndexFunc(m.status.Tanks, func(t EnrichedTank) bool { return t.LogicalModel == m.status.ForegroundModel }); i >= 0 && m.status.Tanks[i].CostTier == "metered" {
		poolPlain = "metered"
	}
	ctxPlain, ctxStyle := "", m.theme.MetaText
	if pct, ok := m.contextPct(); ok {
		ctxPlain = fmt.Sprintf("ctx %d%%", pct)
		if pct >= 90 {
			ctxPlain, ctxStyle = ctxPlain+"  near full", m.theme.BadgeErr
		} else if pct >= 70 {
			ctxStyle = m.theme.BadgeNote
		}
	}
	for drop := 0; drop <= 3; drop++ {
		parts, plainW := []string{m.theme.AsstLabel.Render(model)}, lipgloss.Width(model)
		add := func(plain string, st lipgloss.Style) {
			if plain != "" {
				parts, plainW = append(parts, st.Render(plain)), plainW+2+lipgloss.Width(plain)
			}
		}
		if drop < 3 {
			add(poolPlain, poolStyle)
		}
		if drop < 1 {
			add(resetPlain, m.theme.MetaText)
		}
		if drop < 2 {
			add(ctxPlain, ctxStyle)
		}
		if plainW <= maxW || drop == 3 {
			return strings.Join(parts, "  ")
		}
	}
	return ""
}

// displayModelName prefers the configured display name of a model over its id tail.
func (m Model) displayModelName(model string) string {
	if m.status != nil {
		if i := slices.IndexFunc(m.status.Tanks, func(t EnrichedTank) bool { return t.LogicalModel == model }); i >= 0 && m.status.Tanks[i].DisplayName != "" {
			return m.status.Tanks[i].DisplayName
		}
	}
	return shortName(model)
}

// contextPct is the input tokens of the last Mouth turn in the mounted Space over the
// model window. It is per Space and says nothing until a turn has run there.
func (m Model) contextPct() (int, bool) {
	if m.status != nil && m.status.Context != nil && m.status.Context.Window > 0 && m.status.contextSpace == m.project {
		return min(100, m.status.Context.Pct), m.status.Context.InputTokens > 0
	}
	for i := len(m.items) - 1; i >= 0; i-- {
		if it := m.items[i]; it.Role == "assistant" && it.InputTokens > 0 {
			window := defaultContextWindow
			return int(min(100.0, float64(it.InputTokens)/float64(window)*100.0) + 0.5), true
		}
	}
	return 0, false
}

const defaultContextWindow = 200000

func (m Model) noticeText() (string, lipgloss.Style) {
	if m.exitArmed && m.exitHint != "" {
		return m.exitHint, m.theme.BadgeNote
	}
	n := strings.TrimSpace(m.notice)
	if n == "" && strings.TrimSpace(m.forgeActionPending) != "" {
		return m.pulse() + " " + strings.TrimSpace(m.forgeActionPending), m.theme.BadgeInfo
	}
	low := strings.ToLower(n)
	if strings.HasPrefix(low, "error") || strings.HasPrefix(n, "✕") || strings.Contains(low, " failed") {
		return n, m.theme.BadgeErr
	}
	return n, m.theme.LuminousStyle
}

// statusRowLayout renders the last row. In Stream the left half names the Mouth model and
// its pool. In Forge it carries the actions of the selected change and nothing about the
// Mouth. The left half doubles as the notice slot for a few seconds.
func (m Model) statusRowLayout(width, y int) (string, []HitZone) {
	width = pick(width > 0, width, 80)
	inner := max(10, width-2)
	var hints []keyHint
	var left string
	var zones []HitZone
	leftW := 0
	hints = m.streamHints()
	if notice, st := m.noticeText(); notice != "" {
		txt := clipText(notice, max(8, inner*3/5))
		left, leftW, zones = st.Render(txt), lipgloss.Width(txt), nil
	} else {
		maxHints := pick(width < 80, 2, len(hints))
		hints = hints[max(0, len(hints)-maxHints):]
		hw := 0
		for i, h := range hints {
			hw += lipgloss.Width(h.key) + pick(h.label != "", 1+lipgloss.Width(h.label), 0) + pick(i > 0, 3, 0)
		}
		if m.focusedAgentID == "" {
			left = m.statusIdentity(max(10, inner-hw-3))
			leftW = lipgloss.Width(left)
		} else if m.localOn {
			mark := "⇄ local read/write"
			if dir := ShortenLocalPath(m.hereDir()); dir != "" {
				mark += " " + dir
			}
			mark = clipText(mark, max(10, inner-hw-3))
			left, leftW = m.theme.CyanPill.Render(mark), lipgloss.Width(mark)
		}
	}
	right, rightW, rightZones := m.renderHints(hints, max(0, inner-leftW-2), 0, y)
	shift := 1 + inner - rightW
	for i := range rightZones {
		rightZones[i].X1 += shift
		rightZones[i].X2 += shift
	}
	return " " + left + strings.Repeat(" ", max(1, inner-leftW-rightW)) + right, append(zones, rightZones...)
}

func (m Model) renderStatusRow(width int) string {
	_, h := m.dims()
	line, _ := m.statusRowLayout(width, h-1)
	return clampPaneLine(line, width)
}

// queuedRows shows the messages waiting for the running turn to end.
func (m Model) queuedRows(width int) []string {
	_, h := m.dims()
	if len(m.queued) == 0 || h < 18 {
		return nil
	}
	inner := max(20, width-2)
	hint := displayKey(m.keys.First("queue_edit")) + " edit"
	var rows []string
	start := max(0, len(m.queued)-2)
	for i, q := range m.queued[start:] {
		label := pick(i == 0 && start == 0, "queued for after this turn", fmt.Sprintf("queued %d", start+i+1))
		text := clipText(strings.Join(strings.Fields(q), " "), max(8, inner-len(label)-len(hint)-10))
		left := "   " + m.theme.MetaText.Render(label) + "  " + m.theme.TextStyle.Render("\""+text+"\"")
		rows = append(rows, clampPaneLine(spreadLine(left, m.theme.MetaText.Render(pick(i == len(m.queued[start:])-1, hint, ""))+" ", width, 2), width))
	}
	return rows
}

func (m Model) renderTooSmall(w, h int) string {
	msg := fmt.Sprintf("Pantheon needs %dx%d", minTermWidth, minTermHeight)
	lines := make([]string, max(1, h))
	lines[0] = clampPaneLine(msg, max(1, w))
	return strings.Join(lines, "\n")
}

// updateNoticeExpiry gives every notice a lifetime, so nothing stays in the notice slot
// after its moment has passed.
func (m Model) updateNoticeExpiry(prevNotice string, prevSeq int, cmd tea.Cmd) (Model, tea.Cmd) {
	if m.notice != "" && m.notice != prevNotice && m.noticeSeq == prevSeq {
		return m, batchNonNil(cmd, m.setNotice(m.notice, noticeTTL))
	}
	return m, cmd
}

// caretTracker shares the composer caret cell with the output writer, which parks the
// hardware cursor there after every frame so input methods and magnifiers follow it.
type caretTracker struct {
	row, col atomic.Int32
	visible  atomic.Bool
}

// trackCaret records where the caret of the focused text input is on screen.
func (m Model) trackCaret() {
	if m.caret == nil {
		return
	}
	w, h := m.dims()
	l := m.layout()
	if m.anyOverlayOpen() || m.bootSplashActive || m.sanctuaryActive || l.tooSmall {
		m.caret.visible.Store(false)
		return
	}
	chip, _ := m.composerChip()
	base := 1 + pick(chip != "", lipgloss.Width(chip)+1, 0) + 2
	row := h - 1 - l.statusH
	col := base
	switch {
	case m.peek.Open:
		col = base + lipgloss.Width(m.peek.Input)
	default:
		if !m.composer.Focused() {
			m.caret.visible.Store(false)
			return
		}
		wrapped := wrapComposerLines(m.composer.Value(), composerContentWidth(m.composerInnerWidth()))
		if composerCursorAtEnd(m.composer) || m.composer.Value() == "" {
			col = base + lipgloss.Width(wrapped[len(wrapped)-1])
		} else {
			li := m.composer.LineInfo()
			visRows := min(m.composerMaxRows(), len(wrapped))
			row -= max(0, visRows-1-(m.composer.Line()+li.RowOffset))
			col = base + li.ColumnOffset
		}
		if m.composerMode == modeCommand && m.cmdRiskPreview != nil && strings.TrimSpace(m.composer.Value()) != "" {
			row--
		}
	}
	m.setTrackedCaret(row, col, w, h)
}

func (m Model) setTrackedCaret(row, col, w, h int) {
	m.caret.row.Store(int32(max(0, min(h-1, row))))
	m.caret.col.Store(int32(max(0, min(w-1, col))))
	m.caret.visible.Store(true)
}
