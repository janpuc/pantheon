package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/usage"
)

func appendNonEmpty(dst []string, vals ...string) []string {
	for _, v := range vals {
		if v != "" {
			dst = append(dst, v)
		}
	}
	return dst
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}

func spreadLine(left, right string, width, minGap int) string {
	return left + strings.Repeat(" ", max(minGap, width-lipgloss.Width(left)-lipgloss.Width(right))) + right
}

func padLinesTo(lines []string, n int, fill string) []string {
	for len(lines) < n {
		lines = append(lines, fill)
	}
	return lines
}

func selectableRowParts(theme Theme, selected, hovered bool, baseText lipgloss.Style) (rail string, primary, secondary lipgloss.Style) {
	switch {
	case selected:
		return theme.BadgeInfo.Render("▎") + " ", pick(hovered, theme.HoverBold, theme.AsstLabel), theme.MetaText
	case hovered:
		return theme.HoverRail + " ", theme.HoverBold, theme.HoverBold
	default:
		return "  ", baseText, theme.MetaText
	}
}

func editLineInput(buf *string, msg tea.KeyMsg) bool {
	switch msg.Type {
	case tea.KeyBackspace:
		if r := []rune(*buf); len(r) > 0 {
			*buf = string(r[:len(r)-1])
		}
		return true
	default:
		if (msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace) && !isStrayTerminalReply(string(msg.Runes)) {
			*buf += msg.String()
			return true
		}
	}
	return false
}

func pluralize(n int, singular, plural string) string {
	return fmt.Sprintf("%d %s", n, pick(n == 1, singular, plural))
}

func formatDurTag(ms int64) string { return pick(ms <= 0, "", "  "+formatHumanDuration(ms)) }

type overlayLayer struct {
	palette                 PaletteState
	usage, keys             bool
	usageScroll, keysScroll int
	context                 config.KeyContext
}

func (m *Model) closeAllOverlays() {
	m.palette.Open, m.usageOpen, m.shortcutsOpen = false, false, false
	m.overlayStack = nil
}

func (m *Model) pushOverlay() {
	if m.anyOverlayOpen() {
		m.overlayStack = append(m.overlayStack, overlayLayer{
			m.palette, m.usageOpen, m.shortcutsOpen, m.usageScroll, m.shortcutsScroll, m.keysContext,
		})
	}
	m.palette.Open, m.usageOpen, m.shortcutsOpen = false, false, false
}

func (m *Model) closeOverlay() {
	m.palette.Open, m.usageOpen, m.shortcutsOpen = false, false, false
	if n := len(m.overlayStack); n > 0 {
		top := m.overlayStack[n-1]
		m.overlayStack = m.overlayStack[:n-1]
		m.palette, m.usageOpen, m.shortcutsOpen = top.palette, top.usage, top.keys
		m.usageScroll, m.shortcutsScroll, m.keysContext = top.usageScroll, top.keysScroll, top.context
	}
}

func (m *Model) openOverlay(kind string) {
	ctx := m.keyContext()
	m.pushOverlay()
	switch kind {
	case "picker":
		m.palette = PaletteState{Open: true}
		m.refreshPaletteItems()
	case "usage":
		m.usageOpen, m.usageScroll = true, 0
	case "keys":
		m.shortcutsOpen, m.shortcutsScroll, m.keysContext = true, 0, ctx
	}
}

// overlayFrame lays an overlay out. From 30 rows up it is one bordered, centred box that
// never reaches the composer zone. Under 30 rows it owns every row between the header and
// the status row, with the title merged into its first row and no padding.
func (m Model) overlayFrame(title, right string, head, body, foot []string, scroll, prefW, regionH int, flushTop bool) (string, int) {
	w, h := m.dims()
	full := m.overlaysFullScreen()
	boxW := min(max(32, w-4), prefW)
	padBottom := pick(h >= 40, 1, 0)
	padTop := pick(flushTop, 0, padBottom)
	innerW := boxW - 6
	maxBody := max(2, regionH-4-2-padTop-padBottom-1-len(head)-len(foot))
	if full {
		boxW, innerW = w, max(20, w-2)
		maxBody = max(1, regionH-1-len(head)-len(foot))
	}
	maxScroll := max(0, len(body)-maxBody)
	scroll = max(0, min(maxScroll, scroll))
	visible := body
	if len(body) > maxBody {
		visible = slices.Clone(body[scroll:min(len(body), scroll+maxBody)])
		if rest := len(body) - scroll - maxBody; rest > 0 && maxBody > 1 {
			visible[len(visible)-1] = m.theme.MetaText.Render(fmt.Sprintf("↓ %d more", rest+1))
		}
	}
	titleRow := spreadLine(m.theme.BadgeInfo.Render(BrandGlyph)+" "+title, right, innerW, 1)
	lines := append([]string{titleRow}, head...)
	if !full {
		lines = append(lines, m.theme.Rule(innerW))
	}
	lines = append(lines, visible...)
	if full {
		lines = padLinesTo(lines, regionH-len(foot), "")
		lines = append(lines, foot...)
		for i, ln := range lines {
			lines[i] = " " + clampPaneLine(ln, innerW) + strings.Repeat(" ", max(0, innerW-ansi.StringWidth(clampPaneLine(ln, innerW)))) + " "
		}
		return m.theme.OverlayFull.Render(strings.Join(lines[:min(len(lines), regionH)], "\n")), maxScroll
	}
	lines = append(lines, foot...)
	return m.theme.OverlayFrame.Padding(padTop, 2, padBottom, 2).Width(boxW).Render(strings.Join(lines, "\n")), maxScroll
}

// PaletteItem is a selectable row in the picker.
type PaletteItem struct {
	Section, Label, Detail, Kind, Payload string
	Note                                  string
	Warn, Active                          bool
	searchOnly                            bool
}

type PaletteState struct {
	Open, Models bool
	Query        string
	Cursor       int
	Items        []PaletteItem
}

func (m Model) openPicker(models bool) Model {
	m.pushOverlay()
	m.palette = PaletteState{Open: true, Models: models}
	m.refreshPaletteItems()
	return m
}

func (m *Model) refreshPaletteItems() { m.palette.Items = m.buildPaletteItems() }

func (m Model) buildPaletteItems() []PaletteItem {
	var items []PaletteItem
	if m.palette.Models {
		if m.status == nil {
			return nil
		}
		seen := map[string]bool{}
		for _, t := range m.status.Tanks {
			if !t.Enabled || seen[t.LogicalModel] {
				continue
			}
			seen[t.LogicalModel] = true
			active := t.LogicalModel == m.foregroundModel()
			parts := appendNonEmpty(nil, tierLabel(t.Tier))
			if t.Pool != "" {
				parts = append(parts, m.tankPoolSummary(t))
			} else if t.CostTier == "metered" {
				parts = append(parts, "metered")
			}
			items = append(items, PaletteItem{Section: "Chat model", Label: defaultIfEmpty(t.DisplayName, shortName(t.LogicalModel)), Detail: strings.Join(parts, "   "), Note: pick(active, "in use", ""), Kind: "select_model", Payload: t.LogicalModel, Active: active})
		}
		return items
	}
	spaces := slices.Clone(m.spaces)
	priority := func(id string) int {
		if id == m.project {
			return 2
		}
		if id == m.lastOtherSpace {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(spaces, func(a, b Space) int {
		if d := priority(a.ID) - priority(b.ID); d != 0 {
			return d
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	for _, p := range spaces {
		if p.ID != "" {
			items = append(items, PaletteItem{Section: "Spaces", Label: p.ID, Detail: pick(p.ID == m.project, "current", formatAgo(p.UpdatedAt, m.now())), Kind: "mount_project", Payload: p.ID, Active: p.ID == m.project})
		}
	}
	items = append(items, PaletteItem{Section: "Spaces", Label: "Stream", Kind: "mount_project", Active: m.project == ""})
	for _, ag := range m.liveAgents() {
		items = append(items, PaletteItem{Section: "Working", Label: agentDisplayName(ag), Kind: "mount_agent", Payload: ag.ID, Detail: ag.SpaceID})
	}
	for _, q := range m.openQuestions() {
		items = append(items, PaletteItem{Section: "Questions", Label: q.Title, Kind: "question", Payload: q.ID, Detail: m.questionLabel(q.BlockedItem)})
	}
	for _, row := range m.agentHistoryItems() {
		row.Section, row.searchOnly = "Past work", true
		items = append(items, row)
	}
	return items
}

func tierLabel(tier string) string {
	switch strings.ToLower(tier) {
	case "frontier":
		return "Frontier"
	case "workhorse":
		return "Workhorse"
	case "fast":
		return "Fast"
	case "micro":
		return "Micro"
	}
	return ""
}

// tankPoolSummary says what a model costs: its pool, limiting window and what is left.
func (m Model) tankPoolSummary(t EnrichedTank) string {
	pool := t.Pool
	if m.status != nil {
		if qi := slices.IndexFunc(m.status.Quotas, func(q usage.PlanQuota) bool { return q.Pool == t.Pool }); qi >= 0 {
			pool = shortPoolName(defaultIfEmpty(m.status.Quotas[qi].Label, pool))
		}
	}
	window := ""
	if w, ok := usage.LimitingWindow(t.Windows); ok {
		window = defaultIfEmpty(w.DisplayLabel, w.Label)
	}
	return strings.TrimSpace(fmt.Sprintf("%s %s %d%% left", pool, window, int(t.RemainingPct+0.5)))
}

// formatAgo renders how long ago something happened in compact words.
func formatAgo(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := max(0, now.Sub(t))
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// Filtered returns the rows of the current scope that match the query. A query that
// matches no Space adds a row that creates one.
func (p *PaletteState) Filtered() []PaletteItem {
	q := strings.ToLower(strings.TrimSpace(p.Query))
	terms := strings.Fields(q)
	var out []PaletteItem
	for _, it := range p.Items {
		if it.searchOnly && q == "" {
			continue
		}
		hay := strings.ToLower(strings.Join([]string{it.Label, it.Detail, it.Note, it.Payload}, " "))
		if slices.ContainsFunc(terms, func(term string) bool { return !strings.Contains(hay, term) }) {
			continue
		}
		out = append(out, it)
	}
	return out
}

type pickerRow struct {
	item   int
	header string
}

// pickerRows interleaves section headers with the filtered items, windowed around the cursor.
func (m Model) pickerRows(maxRows int) (rows []pickerRow, filtered []PaletteItem) {
	filtered = m.palette.Filtered()
	cursor := clampSlashIdx(m.palette.Cursor, len(filtered))
	var all []pickerRow
	cursorRow, last := 0, ""
	for i, it := range filtered {
		if it.Section != last && !m.palette.Models {
			all, last = append(all, pickerRow{item: -1, header: it.Section}), it.Section
		}
		if i == cursor {
			cursorRow = len(all)
		}
		all = append(all, pickerRow{item: i})
	}
	if len(all) <= maxRows {
		return all, filtered
	}
	start := max(0, min(len(all)-maxRows, cursorRow-maxRows/2))
	return all[start : start+maxRows], filtered
}

func (m Model) pickerGeometry(regionH int) (boxW, listW, previewW, maxRows int, full bool) {
	w, h := m.dims()
	full = m.overlaysFullScreen()
	boxW = pick(full, w, min(max(32, w-4), 112))
	inner := pick(full, max(20, w-2), boxW-6)
	// The preview column appears only when there is a Space to show in it.
	if w >= 100 && len(m.spaces) > 0 && !m.palette.Models {
		previewW = min(44, inner*2/5)
	}
	listW = inner - pick(previewW > 0, previewW+3, 0)
	maxRows = max(3, pick(full, regionH-2, min(18, regionH-4-2-2*pick(h >= 40, 1, 0)-3)))
	return boxW, listW, previewW, maxRows, full
}

func (m Model) pickerFilter(innerW int) (query string, col int) {
	title := pick(m.palette.Models, "Chat model", "Go into")
	query = m.theme.AsstLabel.Render(title) + "  " + m.theme.BadgeInfo.Render("› ") +
		visibleOverlayFilter(m.palette.Query, max(1, innerW-lipgloss.Width(title)-8))
	col = lipgloss.Width(query)
	return query + renderGhostCaret(m.theme), col
}

func visibleOverlayFilter(query string, width int) string {
	if lipgloss.Width(query) <= width {
		return query
	}
	return clipText(query, width)
}

func (m Model) renderPicker(w, regionH int) string {
	boxW, listW, previewW, maxRows, full := m.pickerGeometry(regionH)
	query, _ := m.pickerFilter(pick(full, boxW-2, boxW-6))
	rows, filtered := m.pickerRows(maxRows)
	cursor := clampSlashIdx(m.palette.Cursor, len(filtered))
	var list []string
	if len(filtered) == 0 {
		msg := pick(m.palette.Models, "No models match", "Nothing matches")
		list = append(list, m.theme.MetaText.Render(clipText(msg, listW)))
	}
	for _, r := range rows {
		if r.item < 0 {
			list = append(list, m.theme.MetaText.Render(r.header))
			continue
		}
		it := filtered[r.item]
		sel, hov := r.item == cursor, m.hoveredTarget == fmt.Sprintf("palette:%d", r.item)
		lblSt, dimSt := m.theme.TextStyle, m.theme.MetaText
		if it.Warn {
			dimSt = m.theme.NoteStyle
		}
		if sel || hov {
			lblSt, dimSt = m.theme.RowBandBold, pick(it.Warn, m.theme.RowBandWarn, m.theme.RowBandMeta)
		}
		mark := pick(it.Active, "● ", "  ")
		label := clipText(it.Label, listW-5)
		room := listW - 5 - lipgloss.Width(label)
		detail := strings.Join(appendNonEmpty(nil, it.Detail, it.Note), "   ")
		if lipgloss.Width(detail) > room {
			detail = it.Detail
		}
		if lipgloss.Width(detail) > room && it.Kind == "select_model" {
			tier, pool, hasPool := strings.Cut(detail, "   ")
			detail = pick(hasPool && lipgloss.Width(pool) <= room, pool, tier)
		}
		if lipgloss.Width(detail) > room {
			detail = ""
		}
		gap := max(1, listW-2-2-lipgloss.Width(label)-lipgloss.Width(detail))
		line := pick(sel, m.theme.UserEdgeAccent, " ")
		if sel || hov {
			line += m.theme.RowBand.Render(" ") + m.theme.RowBandAccent.Render(mark) + lblSt.Render(label) + m.theme.RowBand.Render(strings.Repeat(" ", gap)) + dimSt.Render(detail)
		} else {
			line += " " + m.theme.BadgeInfo.Render(mark) + lblSt.Render(label) + strings.Repeat(" ", gap) + dimSt.Render(detail)
		}
		list = append(list, line)
	}
	body := list
	if previewW > 0 {
		preview := m.renderSpacePreview(filtered, cursor, previewW, max(len(list), 6))
		body = make([]string, max(len(list), len(preview)))
		for i := range body {
			l, p := "", ""
			if i < len(list) {
				l = list[i]
			}
			if i < len(preview) {
				p = preview[i]
			}
			body[i] = clampPaneLine(l, listW) + strings.Repeat(" ", max(0, listW-ansi.StringWidth(clampPaneLine(l, listW)))) + " " + m.theme.Divider.Render("│") + " " + p
		}
	}
	box, _ := m.overlayFrame(query, "", nil, body, nil, 0, 112, regionH, false)
	return box
}

// renderSpacePreview is the Space card of the Picker: where it stands, what is open and
// how to clone it. It replaces the old Projects view.
func (m Model) renderSpacePreview(filtered []PaletteItem, cursor, width, height int) []string {
	if cursor >= len(filtered) || (filtered[cursor].Kind != "mount_project" && filtered[cursor].Kind != "create_space") {
		return []string{m.theme.MetaText.Render("Select a Space to see it here")}
	}
	it := filtered[cursor]
	if it.Kind == "create_space" {
		return []string{m.theme.AsstLabel.Render(it.Payload), m.theme.MetaText.Render("A new Space with its own git origin,"), m.theme.MetaText.Render("notes and work."), "", m.theme.KeyCap.Render("⏎") + m.theme.MetaText.Render(" create and mount")}
	}
	id := it.Payload
	lines := []string{m.theme.AsstLabel.Render(clipText(id, width))}
	if i := slices.IndexFunc(m.spaces, func(p Space) bool { return p.ID == id }); i >= 0 {
		p := m.spaces[i]
		meta := strings.Join(appendNonEmpty(nil, defaultIfEmpty(p.StageLabel, string(p.Stage)), pick(p.DefaultBranch != "", "⎇ "+p.DefaultBranch, ""), formatAgo(p.UpdatedAt, m.now())), "   ")
		lines = append(lines, m.theme.MetaText.Render(clipText(meta, width)))
		if next := ""; p.Resume != nil && strings.TrimSpace(p.Resume.NextSuggestedAction) != "" {
			next = strings.TrimSpace(p.Resume.NextSuggestedAction)
			for _, wl := range wrapPlainLines(sanitizeForgeDisplayText(next), width)[:min(2, len(wrapPlainLines(sanitizeForgeDisplayText(next), width)))] {
				lines = append(lines, m.theme.TextStyle.Render(wl))
			}
		}
	}
	if d := m.spacePreview[id]; d != nil {
		lines = append(lines, m.theme.MetaText.Render(pluralize(len(d.Claims), "note", "notes")))
	}
	var changes []string
	for _, ch := range m.forgeChanges {
		if ch.SpaceID == id && len(changes) < max(1, height-len(lines)-4) {
			glyph, _ := cardState(m.theme, RunCardView{State: changeCardState(ch.Status)}, StreamRenderOptions{})
			changes = append(changes, glyph+" "+m.theme.TextStyle.Render(clipText(forgeDisplayTitle(ch), max(8, width-3))))
		}
	}
	if len(changes) > 0 {
		lines = append(lines, "", m.theme.MetaText.Render("Recent work"))
		lines = append(lines, changes...)
	}
	return lines
}

func (m Model) paletteRowAt(x, y, w, h int) (idx int, insideBox bool) {
	top, bottom := m.overlayRegion()
	regionH := bottom - top
	boxW, listW, _, maxRows, full := m.pickerGeometry(regionH)
	rows, _ := m.pickerRows(maxRows)
	box := strings.Split(m.renderPicker(w, regionH), "\n")
	startY := top + max(0, (regionH-len(box))/2)
	startX := max(0, (w-boxW)/2)
	if x < startX || x >= startX+boxW || y < startY || y >= startY+len(box) {
		return -1, false
	}
	firstRow := startY + pick(full, 1, 3+pick(h >= 40, 1, 0))
	if r := y - firstRow; r >= 0 && r < len(rows) && rows[r].item >= 0 && x < startX+listW+4 {
		return rows[r].item, true
	}
	return -1, true
}

func (m Model) handlePaletteAction(action string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	n := len(m.palette.Filtered())
	switch action {
	case "up", "down":
		m.stepListCursor(&m.palette.Cursor, pick(action == "up", -1, 1), n)
	case "scroll_up", "scroll_down":
		d := pick(action == "scroll_up", -1, 1)
		m.scrollOverlay(&m.palette.Cursor, 6*d, max(0, n-1), d)
	case "choose":
		return m.executePaletteSelection()
	case "":
		if editLineInput(&m.palette.Query, msg) {
			m.palette.Cursor = 0
		}
	}
	return m, m.maybeFetchSpacePreview()
}

// maybeFetchSpacePreview loads the detail of the highlighted Space for the preview card.
func (m *Model) maybeFetchSpacePreview() tea.Cmd {
	filtered := m.palette.Filtered()
	if w, _ := m.dims(); w < 100 || m.client == nil || m.palette.Cursor >= len(filtered) || filtered[m.palette.Cursor].Kind != "mount_project" {
		return nil
	}
	id := filtered[m.palette.Cursor].Payload
	if _, ok := m.spacePreview[id]; ok {
		return nil
	}
	if m.spacePreview == nil {
		m.spacePreview = make(map[string]*ProjectDetail)
	}
	m.spacePreview[id] = nil
	return m.cmdFetchProjectDetail(id)
}

func (m Model) executePaletteSelection() (tea.Model, tea.Cmd) {
	filtered := m.palette.Filtered()
	if m.palette.Cursor >= len(filtered) {
		return m, nil
	}
	chosen := filtered[m.palette.Cursor]
	m.closeAllOverlays()
	switch chosen.Kind {
	case "mount_project":
		return m.mountProject(chosen.Payload)
	case "mount_agent":
		if ag := m.agentByRef(chosen.Payload); ag != nil {
			return m.diveAgent(*ag)
		}
	case "select_model":
		return m.setPaneModel(chosen.Payload)
	case "question":
		if m.focusedAgentID != "" {
			m.clearAgentFocus()
		}
		for i, q := range m.openQuestions() {
			if q.ID == chosen.Payload {
				m.focusQuestion(i)
				break
			}
		}
	}
	return m, nil
}

func (m Model) handleSheetAction(action string) Model {
	var delta int
	switch action {
	case "up":
		delta = -1
	case "down":
		delta = 1
	case "scroll_up":
		delta = -6
	case "scroll_down":
		delta = 6
	default:
		return m
	}
	top, bottom := m.overlayRegion()
	if m.shortcutsOpen {
		_, limit := m.renderShortcuts(m.width, bottom-top)
		m.scrollOverlay(&m.shortcutsScroll, delta, limit, delta)
	} else {
		_, limit := m.renderCockpit(m.width, bottom-top)
		m.scrollOverlay(&m.usageScroll, delta, limit, delta)
	}
	return m
}

func quotaLeftStyle(theme Theme, left int) lipgloss.Style {
	return pick(left < 10, theme.BadgeErr, pick(left < 25, theme.BadgeNote, theme.BadgeOK))
}

func (m Model) quotaBar(left int) string {
	const cells = 10
	filled := min(cells, max(0, (left*cells+50)/100))
	return quotaLeftStyle(m.theme, left).Render(strings.Repeat("▰", filled)) + m.theme.Divider.Render(strings.Repeat("▱", cells-filled))
}

func (m Model) resetLabel(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "reset unknown"
	}
	return "resets " + formatLocalClock(*t, m.now())
}

func (m Model) cockpitQuotaLines(innerW int, compact bool) []string {
	var quotas []usage.PlanQuota
	if m.status != nil {
		quotas = slices.DeleteFunc(slices.Clone(m.status.Quotas), func(q usage.PlanQuota) bool { return q.Status == usage.StatusUnconfigured })
	}
	if len(quotas) == 0 {
		return []string{m.theme.MetaText.Render("No pool has been probed yet. Press r to refresh.")}
	}
	nameW, winW := pick(innerW < 70, 14, 20), pick(innerW < 70, 12, 26)
	var lines []string
	for _, q := range quotas {
		name := shortPoolLabel(q)
		windows := q.Windows
		if compact {
			if w, ok := usage.LimitingWindow(q.Windows); ok {
				windows = []usage.QuotaWindow{w}
			}
		}
		roles := strings.Join(q.Roles, ", ")
		if len(windows) == 0 {
			note := pick(q.Error != "", clipText(q.Error, max(12, innerW-nameW-4)), "no window reported")
			lines = append(lines, pick(q.Active, m.theme.BadgeInfo.Render("● "), "  ")+m.theme.AsstLabel.Render(fmt.Sprintf("%-*s", nameW, clipText(name, nameW)))+" "+m.theme.MetaText.Render(note))
		}
		for wi, w := range windows {
			left := int(w.RemainingPct + 0.5)
			label := defaultIfEmpty(w.DisplayLabel, w.Label+pick(w.ModelScope != "", ", "+w.ModelScope, ""))
			first := pick(wi == 0, pick(q.Active, m.theme.BadgeInfo.Render("● "), "  ")+m.theme.AsstLabel.Render(fmt.Sprintf("%-*s", nameW, clipText(name, nameW))), strings.Repeat(" ", nameW+2))
			row := first + " " + m.theme.MetaText.Render(fmt.Sprintf("%-*s", winW, clipText(label, winW))) + " " + m.quotaBar(left) + " " +
				quotaLeftStyle(m.theme, left).Render(fmt.Sprintf("%3d%% left", left)) + "  " + m.theme.MetaText.Render(fmt.Sprintf("%-17s", m.resetLabel(w.ResetAt)))
			if wi == 0 && roles != "" {
				row += " " + m.theme.TextStyle.Render(clipText(roles, max(4, innerW-lipgloss.Width(row)-1)))
			}
			lines = append(lines, row)
		}
		var notes []string
		if q.BurnPctPerHour != nil && *q.BurnPctPerHour >= 0.5 {
			burn := fmt.Sprintf("burning %d%% an hour", int(*q.BurnPctPerHour+0.5))
			if q.EmptyAt != nil {
				burn += ", empty " + formatLocalClock(*q.EmptyAt, m.now())
			}
			notes = append(notes, burn)
		}
		if q.LimitedUntil != nil {
			notes = append(notes, "rate limited until "+formatLocalClock(*q.LimitedUntil, m.now()))
		}
		if q.Stale || q.Status == usage.StatusStale {
			age := ""
			if q.LastOKAt != nil {
				age = " " + formatAgo(*q.LastOKAt, m.now())
			}
			notes = append(notes, "stale"+age+", r refresh")
		}
		if len(notes) > 0 && !compact {
			lines = append(lines, strings.Repeat(" ", nameW+3)+m.theme.NoteStyle.Render(strings.Join(notes, "   ")))
		}
	}
	return lines
}

// shortPoolLabel names a pool in plain words without the window, which each row carries.
func shortPoolLabel(q usage.PlanQuota) string {
	label := defaultIfEmpty(q.Label, q.Pool)
	for _, cut := range []string{" week", " 5h", " month", " day"} {
		if i := strings.Index(label, cut); i > 0 {
			label = strings.TrimRight(label[:i], ", ")
		}
	}
	return label
}

func formatUSD(v float64) string { return fmt.Sprintf("$%.2f", max(0, v)) }

func (m Model) renderCockpit(w, regionH int) (string, int) {
	full := m.overlaysFullScreen()
	innerW := pick(full, max(20, w-2), min(max(32, w-4), 104)-6)
	body := m.cockpitQuotaLines(innerW, full)
	var foot []string
	if m.status != nil && len(m.status.Usage) > 0 {
		var metered, saved float64
		for _, u := range m.status.Usage {
			metered, saved = metered+u.CostUSD, saved+u.SavedUSD
		}
		foot = []string{clampPaneLine(m.theme.MetaText.Render("Saved ")+m.theme.BadgeOK.Render(formatUSD(saved))+m.theme.MetaText.Render(" on subscriptions   Spent ")+m.theme.AsstLabel.Render(formatUSD(metered))+m.theme.MetaText.Render(" metered"), innerW)}
	}
	return m.overlayFrame("Quotas", "", nil, body, foot, m.usageScroll, 104, regionH, false)
}

func (m Model) shortcutLines(width int) []string {
	ctx := m.keysContext
	bindings := m.keys.Bindings()
	order := []config.KeyContext{ctx, config.Global, config.Composer, config.Select, config.Question, config.Agent, config.List, config.Side}
	seen := map[config.KeyContext]bool{}
	var lines []string
	for _, c := range order {
		if seen[c] {
			continue
		}
		seen[c] = true
		lines = append(lines, m.theme.AsstLabel.Render(c.Section()))
		for _, b := range bindings {
			if b.Context != c {
				continue
			}
			var keys []string
			for _, chord := range b.Chords {
				keys = append(keys, displayKey(chord))
			}
			if b.Command {
				keys = append(keys, "/"+b.Action)
			}
			label := b.Label
			if b.Custom {
				label += " (custom)"
			}
			line := fmt.Sprintf("  %-26s %s", strings.Join(keys, "  "), label)
			lines = append(lines, m.theme.MetaText.Render(clipText(line, width)))
		}
	}
	return lines
}

func (m Model) renderShortcuts(w, regionH int) (string, int) {
	innerW := pick(m.overlaysFullScreen(), max(20, w-2), min(max(32, w-4), 94)-6)
	return m.overlayFrame("Keys", "", nil, m.shortcutLines(innerW), nil, m.shortcutsScroll, 94, regionH, false)
}

type PeekTurn struct {
	Question, Answer, Model, WorkRole string
	Streaming                         bool
}

// PeekState tracks the Side-Peek sheet. It is ephemeral: Esc discards it.
type PeekState struct {
	Open, Streaming bool
	Turns           []PeekTurn
	Input           string
	Scroll          int
	ChangeID        string
	StartedAt       time.Time
	Cancel          context.CancelFunc
}

func (p *PeekState) HasCompletedTurn() bool {
	return slices.ContainsFunc(p.Turns, func(t PeekTurn) bool { return strings.TrimSpace(t.Answer) != "" && !t.Streaming })
}

func (p *PeekState) LatestAnswer() (question, answer string) {
	for i := len(p.Turns) - 1; i >= 0; i-- {
		if strings.TrimSpace(p.Turns[i].Answer) != "" {
			return p.Turns[i].Question, p.Turns[i].Answer
		}
	}
	return "", ""
}

func (p *PeekState) Reset() {
	cancelAndClear(&p.Cancel)
	*p = PeekState{}
}

// discardPeek closes the Side-Peek and offers to bring a finished answer back for a few seconds.
func (m Model) discardPeek() (tea.Model, tea.Cmd) {
	if m.peek.HasCompletedTurn() {
		saved := m.peek
		saved.Cancel, saved.Streaming = nil, false
		m.peekUndo = &saved
		m.peek.Reset()
		m.resizeLayout()
		return m, m.offerUndo("Peek discarded", func(mm Model) (tea.Model, tea.Cmd) {
			if mm.peekUndo != nil {
				mm.peek, mm.peekUndo = *mm.peekUndo, nil
				mm.peek.Open = true
			}
			return mm, nil
		})
	}
	m.peek.Reset()
	m.resizeLayout()
	return m, nil
}

// peekContentLines renders the Side-Peek exchanges under a title row that names the model
// that answers. A question is a warn coloured row with a question mark and no band.
func (m Model) peekContentLines(width int) []string {
	innerW := max(24, width-2)
	model := ""
	if n := len(m.peek.Turns); n > 0 {
		model = m.displayModelName(m.peek.Turns[n-1].Model)
	}
	scope := pick(m.peek.ChangeID != "", "this change", pick(m.project != "", m.project, "global"))
	title := " " + m.theme.BadgeNote.Render("? Side question") + "  " + m.theme.MetaText.Render(strings.Join(appendNonEmpty(nil, scope, model), "  "))
	if m.peek.Streaming && !m.peek.StartedAt.IsZero() {
		title = spreadLine(title, m.theme.MetaText.Render(m.pulse()+" "+formatLiveTimer(m.now().Sub(m.peek.StartedAt))+" "), width, 1)
	}
	lines := []string{title}
	if len(m.peek.Turns) == 0 {
		return lines
	}
	for _, t := range m.peek.Turns {
		for i, wl := range wrapPlainLines(strings.TrimSpace(t.Question), max(10, innerW-3)) {
			lines = append(lines, " "+pick(i == 0, m.theme.BadgeNote.Render("? "), "  ")+m.theme.NoteStyle.Render(wl))
		}
		if strings.TrimSpace(t.Answer) != "" {
			ans := RenderMarkdownWithTheme(t.Answer, max(24, innerW-2), m.theme.Light)
			if t.Streaming {
				ans = strings.TrimRight(t.Answer, "\n") + m.theme.NoteStyle.Render(ghostCaretGlyph)
			}
			lines = append(lines, strings.Split(indentBlock(ans, "   "), "\n")...)
		}
	}
	return lines
}

func (m Model) handlePeekAction(action string, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch action {
	case "keep":
		if m.peek.HasCompletedTurn() && !m.peek.Streaming {
			return m.promotePeekToStream()
		}
	case "scroll_up":
		m.peek.Scroll = max(0, m.peek.Scroll-6)
	case "scroll_down":
		m.peek.Scroll += 6
	case "send":
		if q := strings.TrimSpace(m.peek.Input); q != "" && !m.peek.Streaming {
			m.peek.Input = ""
			return m.askInPeek(q)
		}
	case "":
		editLineInput(&m.peek.Input, msg)
	}
	return m, nil
}

func (m Model) askInPeek(question string) (tea.Model, tea.Cmd) {
	cleanQ := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(question), "? "))
	if cleanQ == "" {
		return m, nil
	}
	promptToSend := cleanQ
	var prior []string
	if sel := m.forgeChangeByID(m.peek.ChangeID); sel != nil {
		prior = append(prior, fmt.Sprintf("The question is about change %s: %s (state %s).", sel.QualifiedDisplayID(), forgeDisplayTitle(*sel), sel.Status))
	}
	for _, t := range m.peek.Turns {
		if strings.TrimSpace(t.Question) != "" && strings.TrimSpace(t.Answer) != "" {
			prior = append(prior, "User: "+t.Question+"\nAssistant: "+clipText(t.Answer, 600))
		}
	}
	if len(prior) > 0 {
		promptToSend = "Side question context:\n" + strings.Join(prior, "\n\n") + "\n\nQuestion: " + cleanQ
	}
	m.peek.Open = true
	m.peek.Turns = append(m.peek.Turns, PeekTurn{Question: cleanQ, WorkRole: "fast", Streaming: m.client != nil})
	m.resizeLayout()
	if m.client == nil {
		return m, nil
	}
	cancelAndClear(&m.peek.Cancel)
	ctx, cancel := context.WithCancel(context.Background())
	m.peek.Cancel, m.peek.Streaming, m.peek.StartedAt = cancel, true, m.now()
	ch := m.client.StreamChatOpts(ctx, ChatOptions{ProjectID: m.project, Message: promptToSend, Peek: true, LocalCtx: m.bridgeLocalContext(nil)})
	return m, batchNonNil(readNextStreamChunk(ch, true), m.ensureAnimTick())
}

func (m Model) handlePeekChunk(msg streamChunkMsg) (tea.Model, tea.Cmd) {
	if !m.peek.Open || len(m.peek.Turns) == 0 {
		return m, nil
	}
	cur, ch := &m.peek.Turns[len(m.peek.Turns)-1], msg.chunk
	stopPeek := func() { m.peek.Streaming, m.peek.Cancel, cur.Streaming = false, nil, false }
	if ch.Event == "" && ch.Err == nil && ch.Final == nil {
		stopPeek()
		return m, nil
	}
	switch ch.Event {
	case "start":
		cur.Model, cur.WorkRole = defaultIfEmpty(ch.Model, cur.Model), defaultIfEmpty(ch.WorkRole, cur.WorkRole)
	case "delta":
		cur.Answer += ch.Text
	case "done":
		stopPeek()
		if ch.Final != nil {
			cur.Answer, cur.Model, cur.WorkRole = defaultIfEmpty(ch.Final.Text, cur.Answer), defaultIfEmpty(ch.Final.Model, cur.Model), defaultIfEmpty(ch.Final.Role, cur.WorkRole)
		}
		return m, nil
	case "error":
		stopPeek()
		if ch.Err != nil {
			cur.Answer = "The side question failed: " + FormatUserErrorSummary(ch.Err)
		}
		return m, nil
	}
	if msg.ch != nil {
		return m, readNextStreamChunk(msg.ch, true)
	}
	return m, nil
}

func (m Model) postPeekNote(path string, body any, note string) (tea.Model, tea.Cmd) {
	noticeCmd := m.setNotice(note, noticeTTL)
	if m.client == nil {
		return m, noticeCmd
	}
	client := m.client
	return m, batchNonNil(noticeCmd, withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		return actionNoteMsg{note: note, err: client.post(ctx, path, body)}
	}))
}

func (m Model) promotePeekToStream() (tea.Model, tea.Cmd) {
	turns := slices.Clone(m.peek.Turns)
	m.peek.Reset()
	payload := make([]map[string]any, 0, len(turns))
	for _, t := range turns {
		if strings.TrimSpace(t.Question) != "" {
			m.items = append(m.items, ChatItem{Role: "user", Text: t.Question, ProjectID: m.project})
		}
		if strings.TrimSpace(t.Answer) != "" {
			m.items = append(m.items, ChatItem{Role: "assistant", WorkRole: t.WorkRole, Model: t.Model, Text: t.Answer, ProjectID: m.project})
		}
		payload = append(payload, map[string]any{"question": t.Question, "answer": t.Answer, "model": t.Model, "role": t.WorkRole})
	}
	m.autoScroll = true
	m.resizeLayout()
	m.refreshViewportContent()
	return m.postPeekNote("/api/v1/stream/promote", map[string]any{"session_id": "default", "project_id": m.project, "turns": payload}, "Promoted to Stream")
}

// undoOffer is the one undo slot: the last action that can still be taken back.
type undoOffer struct {
	seq   int
	label string
	run   func(Model) (tea.Model, tea.Cmd)
}

// offerUndo shows a notice for eight seconds that names the undo key, instead of asking first.
func (m *Model) offerUndo(label string, run func(Model) (tea.Model, tea.Cmd)) tea.Cmd {
	cmd := m.setNotice(label+"   u undo", undoNoticeTTL)
	m.undo = &undoOffer{seq: m.noticeSeq, label: label, run: run}
	return cmd
}
