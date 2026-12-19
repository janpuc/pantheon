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
		l.headerH = 2
	}
	if h < 14 && (m.activeTab == TabStream || m.peek.Open) {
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

// forgeAttention counts changes by what they ask of the user. It is the one vocabulary
// for the header, the run strip, the graph and the inspector.
type forgeAttention struct {
	running, needsYou, ready             int
	firstRunning, firstNeeds, firstReady string
}

func (m Model) attention() forgeAttention {
	var a forgeAttention
	for i := len(m.forgeChanges) - 1; i >= 0; i-- {
		ch := m.forgeChanges[i]
		switch ch.Status {
		case brain.ForgeStatusForging:
			a.running++
			a.firstRunning = pick(a.firstRunning == "", ch.ID, a.firstRunning)
		case brain.ForgeStatusGate, brain.ForgeStatusConflict:
			a.needsYou++
			a.firstNeeds = pick(a.firstNeeds == "", ch.ID, a.firstNeeds)
		case brain.ForgeStatusReady:
			a.ready++
			a.firstReady = pick(a.firstReady == "", ch.ID, a.firstReady)
		}
	}
	return a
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
	// The Stream is the only surface. The change history opens over it and names itself.
	title := pick(m.activeTab == TabChanges, "Changes", "Stream")
	st := pick(m.hoveredTarget == "tab:stream", m.theme.HoverUnderline, m.theme.ActiveTabStyle)
	left += "  " + st.Render(title)
	zones = append(zones, HitZone{"tab:stream", x + 2, 0, x + 2 + len(title), 1})
	x += 2 + len(title)
	if m.activeTab == TabChanges && !m.forgeZoomed && !m.forgeInlinePromptActive() {
		hint := "Esc close"
		left += "  " + m.hoverable("hint:close", m.theme.MetaText, hint)
		zones = append(zones, HitZone{"hint:close", x + 2, 0, x + 2 + len(hint), 1})
		x += 2 + len(hint)
	}
	if breadcrumb := m.agentFocusBreadcrumb(); breadcrumb != "" {
		left += "  " + m.theme.MetaText.Render(clipText(breadcrumb, 28))
		x += 2 + lipgloss.Width(clipText(breadcrumb, 28))
	}

	att := m.attention()
	counters := func(level int) []chromeChip {
		var out []chromeChip
		add := func(id, glyph string, n int, word string, st lipgloss.Style) {
			if n <= 0 {
				return
			}
			txt := fmt.Sprintf("%s %d", glyph, n)
			if level == 0 || (level == 1 && id != "count:ready") {
				txt += " " + word
			}
			out = append(out, chromeChip{id, m.hoverable(id, st, txt), lipgloss.Width(txt)})
		}
		add("count:running", m.pulse(), att.running, "running", m.theme.CyanPill)
		add("count:needs", "◆", att.needsYou, "needs you", m.theme.AmberPill)
		add("count:ready", "◇", att.ready, "ready", m.theme.BadgeOK)
		return out
	}
	spaceChip := func(level int) chromeChip {
		name, branch := m.project, ""
		if name == "" {
			return chromeChip{"space", m.hoverable("space", m.theme.MetaText, "global"), 6}
		}
		if m.spaceDetail != nil && m.spaceDetail.Project.ID == m.project {
			branch = m.spaceDetail.Project.DefaultBranch
		}
		if level >= 2 {
			name = clipText(name, 12)
		}
		txt := name
		styled := m.hoverable("space", m.theme.ScopePillMounted, name)
		if level == 0 && branch != "" {
			txt += " ⎇ " + branch
			styled += m.theme.MetaText.Render(" ⎇ " + branch)
		}
		return chromeChip{"space", styled, lipgloss.Width(txt)}
	}
	startLevel := pick(width < 60, 2, pick(width < 100, 1, 0))
	avail := width - x - 3
	var chips []chromeChip
	for level := startLevel; level <= 3; level++ {
		chips = counters(min(level, 2))
		if level < 3 || avail >= 8 {
			chips = append(chips, spaceChip(min(level, 2)))
		}
		total := 0
		for _, c := range chips {
			total += c.w + 3
		}
		if total-3 <= avail {
			break
		}
		if level == 3 {
			chips = counters(2)
		}
	}
	rightW := 0
	parts := make([]string, len(chips))
	for i, c := range chips {
		parts[i] = c.text
		rightW += c.w + pick(i > 0, 3, 0)
	}
	rx := max(x+2, width-1-rightW)
	for i, c := range chips {
		zones = append(zones, HitZone{c.id, rx, 0, rx + c.w, 1})
		rx += c.w + 3
		_ = i
	}
	line := left + strings.Repeat(" ", max(2, width-1-rightW-x)) + strings.Join(parts, "   ")
	return clampPaneLine(line, width), zones
}

func (m Model) renderHeader(width int) string {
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
			rs.label, rs.accent = msg, m.theme.Warning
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
		case m.forgeComposerFocused():
			rs.label = m.forgeComposerLabel()
		case m.transcriptFocus:
			rs.label = "blocks"
		case m.composerMode == modeQuestion:
			rs.label, rs.accent = "? side question", m.theme.Warning
		case m.composerMode == modeCommand:
			rs.label, rs.accent = "! shell on this machine", m.theme.Command
		}
	}
	switch {
	case m.activeTab == TabStream && !m.autoScroll && m.viewport.TotalLineCount() > m.viewport.Height:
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
		st := pick(rs.rightID == "rail:quotas", m.theme.BadgeWarn, m.theme.MetaText)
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
	if m.status == nil || m.activeTab != TabStream {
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

// streamHints are the keys that act right now in Stream.
func (m Model) streamHints() []keyHint {
	switch {
	case m.peek.Open:
		return []keyHint{m.hintFor("peek_promote", ""), m.hintFor("peek_save", ""), m.hintFor("peek_discard", "")}
	case m.emptyCanvasVisible(), m.anyOverlayOpen():
		// The line under the basilica already teaches the keys, and an overlay names its own
		// keys in its header, so the row stays quiet.
		return nil
	case m.focusedAgentID != "":
		return []keyHint{{id: "hint:agent_trace", key: "x", label: pick(m.focusedTraceOpen, "hide trace", "trace")}, {id: "hint:out", key: "Esc", label: "out"}}
	case m.transcriptFocus && m.focusedRunCard() != nil:
		v := m.resolveRunCard(*m.focusedRunCard(), false, 0)
		hints := []keyHint{{id: "hint:block_move", key: "j/k", label: "move"}, m.hintFor("block_fold", "details")}
		if v.CanUndo {
			hints = append(hints, m.hintFor("block_undo", ""))
		}
		if v.CanDeliver {
			hints = append(hints, m.hintFor("block_deliver", ""))
		}
		return append(hints, m.hintFor("block_open", ""), keyHint{id: "hint:block_back", key: "Esc", label: "back"})
	case m.transcriptFocus:
		return []keyHint{{id: "hint:block_move", key: "j/k", label: "move"}, m.hintFor("block_copy", ""), m.hintFor("block_fold", ""), {id: "hint:block_back", key: "Esc", label: "back"}}
	case m.streaming:
		return []keyHint{{id: "hint:send", key: "⏎", label: "queue"}, m.hintFor("send_now", ""), {id: "hint:close", key: "Esc", label: "interrupt"}}
	case m.localCmdRunning:
		return []keyHint{{id: "hint:interrupt", key: "^C", label: "stop command"}}
	case m.ghostSuffix != "":
		return []keyHint{{id: "hint:complete", key: "Tab", label: "word"}, {id: "hint:complete_all", key: "→", label: "all"}, {id: "hint:close", key: "Esc", label: "dismiss"}}
	default:
		hints, help := []keyHint{m.hintFor("palette", "picker")}, m.hintFor("help", "")
		if w, _ := m.dims(); w >= 80 && m.composer.Value() == "" {
			withQuit := append(slices.Clone(hints), m.hintFor("quit", ""), help)
			if _, _, zones := m.renderHints(withQuit, w-lipgloss.Width(m.statusIdentity(10))-4, 0, 0); len(zones) == len(withQuit) {
				return withQuit
			}
		}
		return append(hints, help)
	}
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
		poolStyle = pick(left < 10, m.theme.BadgeErr, pick(left < 25, m.theme.BadgeWarn, m.theme.MetaText))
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
			ctxPlain, ctxStyle = ctxPlain+"  /clear", m.theme.BadgeErr
		} else if pct >= 70 {
			ctxStyle = m.theme.BadgeWarn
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
		return m.exitHint, m.theme.BadgeWarn
	}
	n := strings.TrimSpace(m.notice)
	if n == "" && m.activeTab == TabChanges && strings.TrimSpace(m.forgeActionPending) != "" {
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
	if m.activeTab == TabChanges && !m.peek.Open {
		var actions []keyHint
		actions, hints = m.forgeHints()
		reserve := 12
		if m.forgeZoomed {
			reserve += len("Esc back   ")
		}
		left, leftW, zones = m.renderHints(actions, max(8, inner-reserve), 1, y)
	} else {
		hints = m.streamHints()
	}
	if notice, st := m.noticeText(); notice != "" {
		txt := clipText(notice, max(8, inner*3/5))
		left, leftW, zones = st.Render(txt), lipgloss.Width(txt), nil
	} else if m.activeTab != TabChanges || m.peek.Open {
		maxHints := pick(width < 80, 2, len(hints))
		hints = hints[max(0, len(hints)-maxHints):]
		hw := 0
		for i, h := range hints {
			hw += lipgloss.Width(h.key) + pick(h.label != "", 1+lipgloss.Width(h.label), 0) + pick(i > 0, 3, 0)
		}
		left = m.statusIdentity(max(10, inner-hw-3))
		leftW = lipgloss.Width(left)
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

// runStripRows lists one row per change that is running or needs the user, newest first.
// Under 24 rows it folds to one summary row.
func (m Model) runStripRows(width int) (rows []string, ids []string) {
	var live []brain.ForgeChange
	for _, ch := range m.forgeChanges {
		// Work started from this conversation already shows as a card in the Stream.
		if (ch.Status == brain.ForgeStatusForging || ch.Status == brain.ForgeStatusGate || ch.Status == brain.ForgeStatusConflict) && !m.hasRunCard(ch.RunID) {
			live = append(live, ch)
		}
	}
	if len(live) == 0 {
		return nil, nil
	}
	_, h := m.dims()
	inner := max(20, width-2)
	if h < 24 || width < 70 {
		var parts []string
		for _, ch := range live[:min(len(live), 3)] {
			if ch.Status == brain.ForgeStatusForging {
				parts = append(parts, m.theme.CyanPill.Render(m.pulse()+" "+m.forgeChangeLabel(ch))+m.theme.MetaText.Render(pick(ch.CreatedAt.IsZero(), "", " "+formatLiveTimer(m.now().Sub(ch.CreatedAt)))))
			} else {
				parts = append(parts, m.theme.AmberPill.Render("◆ "+m.forgeChangeLabel(ch))+m.theme.MetaText.Render(" needs you"))
			}
		}
		line := " " + spreadLine(strings.Join(parts, "   "), m.hoverable("stream:strip:0", m.theme.MetaText, "/changes"), inner, 2)
		return []string{clampPaneLine(line, width)}, []string{live[0].ID}
	}
	maxRows := pick(h < 30, 2, 3)
	for i, ch := range live[:min(len(live), maxRows)] {
		id := fmt.Sprintf("stream:strip:%d", i)
		hov := m.hoveredTarget == id
		title := forgeDisplayTitle(ch)
		var glyph, mid, tail string
		if ch.Status == brain.ForgeStatusForging {
			glyph = m.theme.CyanPill.Render(m.pulse())
			mid = m.runCardNow(RunCardView{RunID: ch.RunID}, &ch)
			tail = strings.Join(appendNonEmpty(nil, m.displayModelName(m.forgeChangeModel(ch)), pick(ch.CreatedAt.IsZero(), "", formatLiveTimer(m.now().Sub(ch.CreatedAt)))), "  ")
		} else {
			glyph = m.theme.AmberPill.Render("◆")
			mid = m.forgeGateAsk(ch)
			tail = "/changes"
		}
		label := m.forgeChangeLabel(ch)
		titleW := max(12, min(36, inner/3))
		midW := max(0, inner-6-titleW-lipgloss.Width(tail)-lipgloss.Width(label)-3)
		line := fmt.Sprintf(" %s %s  %s  %s", glyph, pick(hov, m.theme.HoverBold, m.theme.KeyCap).Render(label),
			pick(hov, m.theme.HoverBold, m.theme.TextStyle).Render(fmt.Sprintf("%-*s", titleW, clipText(title, titleW))),
			m.theme.MetaText.Render(clipText(mid, midW)))
		rows = append(rows, clampPaneLine(spreadLine(line, m.theme.MetaText.Render(tail)+" ", width, 2), width))
		ids = append(ids, ch.ID)
	}
	if extra := len(live) - len(rows); extra > 0 && len(rows) > 0 {
		rows[len(rows)-1] = clampPaneLine(spreadLine(strings.TrimRight(ansi.Truncate(rows[len(rows)-1], width-14, ""), " "), m.theme.MetaText.Render(fmt.Sprintf("+%d more ", extra)), width, 1), width)
	}
	return rows, ids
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
	case m.activeTab == TabChanges && !m.peek.Open:
		if m.forgePrompt.kind == "" {
			m.caret.visible.Store(false)
			return
		}
		col = 1 + lipgloss.Width(map[string]string{"fork": "fork", "export": "export", "filter": "/", "retry_model": "model"}[m.forgePrompt.kind]+m.forgeComposerChipFor()) + 3 + lipgloss.Width(m.forgePrompt.input)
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

func (m Model) forgeComposerChipFor() string {
	if k := m.forgePrompt.kind; k == "ask" || k == "steer" || k == "steer_now" {
		return m.forgeComposerChip()
	}
	return ""
}
