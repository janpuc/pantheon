package tui

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/usage"
)

func (m *Model) closeAllOverlays() {
	m.palette.Open, m.usageOpen, m.shortcutsOpen = false, false, false
	m.keysRemapping = false
}

func (m *Model) openOverlay(kind string) {
	m.closeAllOverlays()
	switch kind {
	case "picker":
		m.palette = PaletteState{Open: true, Scope: pickerScopeAll}
		m.refreshPaletteItems()
	case "usage":
		m.usageOpen, m.usageScroll = true, 0
	case "keys":
		m.shortcutsOpen, m.shortcutsScroll, m.keysFilter, m.keysCursor, m.keysTab = true, 0, "", 0, 0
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

func (m Model) overlayTabs(labels []string, active int) string {
	parts := make([]string, len(labels))
	for i, l := range labels {
		parts[i] = pick(i == active, m.theme.ActiveTabStyle, m.theme.MetaText).Render(l)
	}
	return strings.Join(parts, m.theme.MetaText.Render("  "))
}

// Picker scopes. Tab cycles them.
const (
	pickerScopeAll = iota
	pickerScopeSpaces
	pickerScopeModels
	pickerScopeActions
)

var pickerScopeNames = []string{"All", "Spaces", "Models", "Actions"}

// PaletteItem is one selectable row of the Picker. Section is its header and its kind.
type PaletteItem struct {
	Section, Label, Detail, Kind, Payload string
	Note                                  string
	Warn, Active                          bool
}

// PaletteState holds the filter, scope and cursor of the Picker.
type PaletteState struct {
	Open    bool
	Query   string
	Cursor  int
	Scope   int
	Items   []PaletteItem
	History bool
}

func (m Model) openPickerScoped(scope int) Model {
	m.closeAllOverlays()
	m.palette = PaletteState{Open: true, Scope: scope}
	m.refreshPaletteItems()
	return m
}

func (m *Model) refreshPaletteItems() { m.palette.Items = m.buildPaletteItems() }

// buildPaletteItems lists Spaces recent first, then the configured models, then actions.
// Legacy surfaces have no rows. A row's right column is live state or a key chord.
func (m Model) buildPaletteItems() []PaletteItem {
	if m.palette.History {
		return m.agentHistoryItems()
	}
	var items []PaletteItem
	spaces := slices.Clone(m.spaces)
	slices.SortStableFunc(spaces, func(a, b brain.Project) int {
		if (a.ID == m.project) != (b.ID == m.project) {
			return pick(a.ID == m.project, -1, 1)
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	for _, p := range spaces {
		if p.ID == "" {
			continue
		}
		var running, needs, ready int
		for _, ch := range m.forgeChanges {
			if ch.SpaceID != p.ID {
				continue
			}
			switch ch.Status {
			case brain.ForgeStatusForging:
				running++
			case brain.ForgeStatusGate, brain.ForgeStatusConflict:
				needs++
			case brain.ForgeStatusReady:
				ready++
			}
		}
		state := strings.Join(appendNonEmpty(nil, pick(running > 0, fmt.Sprintf("» %d", running), ""), pick(needs > 0, fmt.Sprintf("◆ %d", needs), ""), pick(ready > 0, fmt.Sprintf("◇ %d", ready), "")), "  ")
		tail := pick(p.ID == m.project, "mounted", formatAgo(p.UpdatedAt, m.now()))
		items = append(items, PaletteItem{Section: "Spaces", Label: p.ID, Detail: strings.TrimSpace(state + "   " + tail), Kind: "mount_project", Payload: p.ID, Active: p.ID == m.project})
	}
	if m.status != nil {
		seen := make(map[string]bool)
		for _, t := range m.status.Tanks {
			if !t.Enabled || seen[t.LogicalModel] {
				continue
			}
			seen[t.LogicalModel] = true
			active := t.LogicalModel == m.status.ForegroundModel
			parts := appendNonEmpty(nil, tierLabel(t.Tier))
			if t.Pool != "" {
				parts = append(parts, m.tankPoolSummary(t))
			} else if t.CostTier == "metered" {
				parts = append(parts, "metered")
			}
			note := ""
			if active {
				note = "in use"
			}
			items = append(items, PaletteItem{Section: "Chat models", Label: defaultIfEmpty(t.DisplayName, shortName(t.LogicalModel)), Detail: strings.Join(parts, "   "), Note: note, Kind: "select_model", Payload: t.LogicalModel, Warn: strings.EqualFold(t.Tier, "frontier"), Active: active})
		}
	}
	act := func(label, action, kind string) PaletteItem {
		return PaletteItem{Section: "Actions", Label: label, Detail: pick(action != "", displayKey(m.keys.First(action)), ""), Kind: kind}
	}
	if m.project != "" {
		items = append(items, PaletteItem{Section: "Actions", Label: "Back to the global Stream", Detail: "/out", Kind: "leave_project"})
	}
	items = append(items,
		PaletteItem{Section: "Actions", Label: pick(m.activeTab == TabStream, "Change history", "Back to the Stream"), Detail: pick(m.activeTab == TabStream, "/changes", "Esc"), Kind: "change_history"},
		act("Quotas", "usage", "usage"),
		act("Keys and settings", "help", "shortcuts"),
		act("Side question", "side_peek", "fork"),
		act("Fold or unfold tool blocks", "toggle_tools", "toggle_tools"),
		act("Clear the transcript", "", "clear_canvas"),
		act("Refresh quotas", "", "refresh_quotas"),
	)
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
	section := map[int]string{pickerScopeSpaces: "Spaces", pickerScopeModels: "Chat models", pickerScopeActions: "Actions"}[p.Scope]
	q := strings.ToLower(strings.TrimSpace(p.Query))
	terms := strings.Fields(q)
	var out []PaletteItem
	if p.History {
		for _, it := range p.Items {
			hay := strings.ToLower(it.Section + " " + it.Label + " " + it.Detail + " " + it.Note + " " + it.Payload)
			if slices.ContainsFunc(terms, func(term string) bool { return !strings.Contains(hay, term) }) {
				continue
			}
			out = append(out, it)
		}
		return out
	}
	spaceHit := false
	for _, it := range p.Items {
		if section != "" && it.Section != section {
			continue
		}
		hay := strings.ToLower(it.Section + " " + it.Label + " " + it.Detail + " " + it.Note + " " + it.Payload)
		if slices.ContainsFunc(terms, func(term string) bool { return !strings.Contains(hay, term) }) {
			continue
		}
		spaceHit = spaceHit || (it.Kind == "mount_project" && strings.EqualFold(it.Payload, q))
		out = append(out, it)
	}
	if q != "" && !spaceHit && (p.Scope == pickerScopeAll || p.Scope == pickerScopeSpaces) {
		if slug := sanitizeSpaceSlug(strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(q, "new "), "space "))); slug != "" {
			create := PaletteItem{Section: "Spaces", Label: "+ New Space \"" + slug + "\"", Kind: "create_space", Payload: slug}
			idx := 0
			for idx < len(out) && out[idx].Section == "Spaces" {
				idx++
			}
			out = slices.Insert(out, idx, create)
		}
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
		if it.Section != last && m.palette.Scope == pickerScopeAll {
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
	if w >= 100 && len(m.spaces) > 0 && (m.palette.Scope == pickerScopeAll || m.palette.Scope == pickerScopeSpaces) {
		previewW = min(44, inner*2/5)
	}
	listW = inner - pick(previewW > 0, previewW+3, 0)
	maxRows = max(3, pick(full, regionH-2, min(18, regionH-4-2-2*pick(h >= 40, 1, 0)-3)))
	return boxW, listW, previewW, maxRows, full
}

func (m Model) pickerFilter(innerW int) (query, right string, col int) {
	scopes := make([]string, len(pickerScopeNames))
	for i, name := range pickerScopeNames {
		scopes[i] = pick(i == m.palette.Scope, m.theme.ActiveTabStyle, m.theme.MetaText).Render(name)
	}
	right = strings.Join(scopes, "  ") + m.theme.MetaText.Render("   Tab scope   Esc close")
	if innerW-lipgloss.Width(right) < 21 {
		right = scopes[m.palette.Scope] + m.theme.MetaText.Render("   Tab scope   Esc close")
	}
	fieldW := max(1, innerW-lipgloss.Width(right)-6)
	query = m.theme.BadgeInfo.Render("› ") + visibleOverlayFilter(m.palette.Query, fieldW)
	col = lipgloss.Width(query)
	query += renderGhostCaret(m.theme)
	if m.palette.Query == "" {
		query += m.theme.MetaText.Render(pick(fieldW >= 22, "Space, model or action", "Filter"))
	}
	return query, right, col
}

func visibleOverlayFilter(query string, width int) string {
	if lipgloss.Width(query) <= width {
		return query
	}
	return clipText(query, width)
}

func (m Model) renderPicker(w, regionH int) string {
	boxW, listW, previewW, maxRows, full := m.pickerGeometry(regionH)
	query, right, _ := m.pickerFilter(pick(full, boxW-2, boxW-6))
	rows, filtered := m.pickerRows(maxRows)
	cursor := clampSlashIdx(m.palette.Cursor, len(filtered))
	var list []string
	if len(filtered) == 0 {
		msg := pick(m.palette.Scope == pickerScopeModels, "No models match. Try another name.", "Nothing matches.")
		if m.palette.History {
			msg = "No past Agents yet."
		}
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
			dimSt = m.theme.WarnStyle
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
	box, _ := m.overlayFrame(query, right, nil, body, nil, 0, 112, regionH, false)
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
		return []string{m.theme.AsstLabel.Render(it.Payload), m.theme.MetaText.Render("A new Space with its own git origin,"), m.theme.MetaText.Render("memory and Forge changes."), "", m.theme.KeyCap.Render("⏎") + m.theme.MetaText.Render(" create and mount")}
	}
	id := it.Payload
	lines := []string{m.theme.AsstLabel.Render(clipText(id, width))}
	if i := slices.IndexFunc(m.spaces, func(p brain.Project) bool { return p.ID == id }); i >= 0 {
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
		lines = append(lines, m.theme.MetaText.Render(pluralize(len(d.Claims), "memory", "memories")))
	}
	var changes []string
	for _, ch := range m.forgeChanges {
		if ch.SpaceID == id && len(changes) < max(1, height-len(lines)-4) {
			glyph, _ := forgeStatusStyle(m.theme, ch.Status, m.animFrame)
			changes = append(changes, glyph+" "+m.theme.TextStyle.Render(clipText(forgeDisplayTitle(ch), max(8, width-3))))
		}
	}
	if len(changes) > 0 {
		lines = append(lines, "", m.theme.MetaText.Render("Changes"))
		lines = append(lines, changes...)
	}
	lines = append(lines, "", m.theme.MetaText.Render(clipText(forgeCloneCommand(m.baseURL(), id), width)))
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

func (m Model) handlePaletteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(msg.Runes) > 0 && isLeakedMouseSequence(msg.Runes) {
		return m, nil
	}
	n := len(m.palette.Filtered())
	switch msg.Type {
	case tea.KeyEsc:
		m.palette.Open = false
		return m, nil
	case tea.KeyUp:
		m.stepListCursor(&m.palette.Cursor, -1, n)
	case tea.KeyDown:
		m.stepListCursor(&m.palette.Cursor, 1, n)
	case tea.KeyPgUp:
		m.scrollOverlay(&m.palette.Cursor, -6, max(0, n-1), -1)
	case tea.KeyPgDown:
		m.scrollOverlay(&m.palette.Cursor, 6, max(0, n-1), 1)
	case tea.KeyTab, tea.KeyShiftTab:
		m.palette.Scope = (m.palette.Scope + pick(msg.Type == tea.KeyTab, 1, len(pickerScopeNames)-1)) % len(pickerScopeNames)
		m.palette.Cursor = 0
	case tea.KeyEnter:
		return m.executePaletteSelection()
	default:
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
	m.palette.Open = false
	if len(filtered) == 0 || m.palette.Cursor >= len(filtered) {
		return m, nil
	}
	chosen := filtered[m.palette.Cursor]
	switch chosen.Kind {
	case "change_history":
		if m.activeTab == TabChanges {
			m.closeChangeHistory()
			return m, nil
		}
		return m.openChangeHistory()
	case "clear_canvas":
		return m.clearStreamCanvas()
	case "shortcuts":
		m.openOverlay("keys")
	case "usage":
		m.openOverlay("usage")
	case "refresh_quotas":
		m.refreshingQ = true
		return m, batchNonNil(m.cmdRefreshQuotas(), m.ensureAnimTick())
	case "toggle_tools":
		m.toggleAllToolsExpanded()
		m.refreshViewportContent()
	case "fork":
		return m.togglePeek()
	case "leave_project":
		return m.mountProject("")
	case "mount_project", "create_space":
		return m.mountProject(chosen.Payload)
	case "mount_agent":
		if ag := m.agentByRef(chosen.Payload); ag != nil {
			return m.diveAgent(*ag)
		}
		return m, nil
	case "select_model":
		return m, m.cmdSelectModel(chosen.Payload)
	}
	return m, nil
}

// Cockpit: Quotas, Routing and Scoreboard in one overlay.
var cockpitTabs = []string{"Quotas", "Routing", "Scoreboard"}

type scoreboardMsg struct {
	rows []brain.ScoreboardRow
	err  error
}

func (m Model) cmdFetchScoreboard() tea.Cmd {
	if m.client == nil {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		rows, err := apiKey[[]brain.ScoreboardRow](client, ctx, http.MethodGet, "/api/v1/scoreboard", nil, "rows")
		return scoreboardMsg{rows, err}
	})
}

func (m Model) handleCockpitKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	top, bottom := m.overlayRegion()
	_, maxS := m.renderCockpit(m.width, bottom-top)
	switch msg.String() {
	case "esc", "q":
		m.usageOpen = false
	case "tab", "right", "l":
		m.cockpitTab, m.usageScroll = (m.cockpitTab+1)%len(cockpitTabs), 0
	case "shift+tab", "left", "h":
		m.cockpitTab, m.usageScroll = (m.cockpitTab+len(cockpitTabs)-1)%len(cockpitTabs), 0
	case "1", "2", "3":
		m.cockpitTab, m.usageScroll = int(msg.String()[0]-'1'), 0
	case "up", "k":
		m.scrollOverlay(&m.usageScroll, -1, maxS, -1)
	case "down", "j":
		m.scrollOverlay(&m.usageScroll, 1, maxS, 1)
	case "pgup":
		m.scrollOverlay(&m.usageScroll, -6, maxS, -1)
	case "pgdown":
		m.scrollOverlay(&m.usageScroll, 6, maxS, 1)
	case "r":
		m.refreshingQ = true
		return m, batchNonNil(m.cmdRefreshQuotas(), m.cmdFetchScoreboard(), m.ensureAnimTick())
	}
	if m.usageOpen && m.cockpitTab == 2 && m.scoreboard == nil {
		m.scoreboard = []brain.ScoreboardRow{}
		return m, m.cmdFetchScoreboard()
	}
	return m, nil
}

func quotaLeftStyle(theme Theme, left int) lipgloss.Style {
	return pick(left < 10, theme.BadgeErr, pick(left < 25, theme.BadgeWarn, theme.BadgeOK))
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
			lines = append(lines, strings.Repeat(" ", nameW+3)+m.theme.WarnStyle.Render(strings.Join(notes, "   ")))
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

func (m Model) cockpitRoutingLines(innerW int) []string {
	if m.status == nil || len(m.status.Policies) == 0 {
		return []string{m.theme.MetaText.Render("The routing policy has not loaded yet.")}
	}
	var lines []string
	for _, p := range m.status.Policies {
		name := defaultIfEmpty(p.DisplayName, shortName(p.PrimaryModel))
		tier, poolNote := "", ""
		if i := slices.IndexFunc(m.status.Tanks, func(t EnrichedTank) bool { return t.LogicalModel == p.PrimaryModel }); i >= 0 {
			tier = tierLabel(m.status.Tanks[i].Tier)
			if m.status.Tanks[i].Pool != "" {
				poolNote = m.tankPoolSummary(m.status.Tanks[i])
			}
		}
		row := m.theme.AsstLabel.Render(fmt.Sprintf("%-7s", p.Role)) + " " + pick(p.Enabled, m.theme.TextStyle, m.theme.MetaText).Render(fmt.Sprintf("%-22s", clipText(name, 22))) + " " +
			pick(tier == "Frontier", m.theme.WarnStyle, m.theme.MetaText).Render(fmt.Sprintf("%-10s", tier)) + " " + m.theme.MetaText.Render(poolNote)
		if !p.Enabled {
			row += m.theme.MetaText.Render("   off")
		}
		lines = append(lines, row)
		if p.IsOverride {
			lines = append(lines, "        "+m.theme.BadgeWarn.Render("override")+m.theme.MetaText.Render(", config says "+defaultIfEmpty(shortName(p.ConfigPrimary), "nothing")))
		}
		if len(p.Fallbacks) > 0 {
			names := make([]string, len(p.Fallbacks))
			for i, f := range p.Fallbacks {
				names[i] = m.displayModelName(f)
			}
			for _, wl := range wrapPlainLines("then "+strings.Join(names, ", "), max(20, innerW-10)) {
				lines = append(lines, "        "+m.theme.MetaText.Render(wl))
			}
		}
		if p.CostHint != nil {
			hint := p.CostHint.DisplayName + " on " + p.CostHint.PoolLabel
			if p.CostHint.LeftPct != nil {
				hint += fmt.Sprintf(", %d%% left", *p.CostHint.LeftPct)
			}
			lines = append(lines, "        "+m.theme.WarnStyle.Render(clipText("/deep spends "+hint, max(20, innerW-10))))
		}
		if d := strings.TrimSpace(p.Description); d != "" {
			for _, wl := range wrapPlainLines(sanitizeForgeDisplayText(d), max(20, innerW-10)) {
				lines = append(lines, "        "+m.theme.FaintItalic.Render(wl))
			}
		}
		lines = append(lines, "")
	}
	return lines[:max(0, len(lines)-1)]
}

func (m Model) cockpitScoreboardLines(innerW int) []string {
	if len(m.scoreboard) == 0 {
		return []string{m.theme.MetaText.Render("No runs have been scored yet.")}
	}
	widths := []int{7, 24, 5, 6, 7, 5, 9, 9}
	table := [][]string{{"role", "model", "runs", "pass", "tok/s", "wins", "spent", "saved"}}
	for _, r := range m.scoreboard {
		cells := []string{clipText(r.Role, widths[0]), clipText(m.displayModelName(r.Model), widths[1]), fmt.Sprint(r.Runs),
			fmt.Sprintf("%.0f%%", r.PassRate), fmt.Sprintf("%.0f", SanitizeTokPerSec(r.AvgTokPerSec)), fmt.Sprint(r.CompareWins), formatUSD(r.ActualSpendUSD), formatUSD(r.SavingsUSD)}
		for i := 2; i < len(cells); i++ {
			widths[i] = max(widths[i], len(cells[i]))
		}
		table = append(table, cells)
	}
	cols, used := 0, 0
	for _, w := range widths {
		used += w + pick(cols > 0, 1, 0)
		if used > innerW {
			break
		}
		cols++
	}
	var lines []string
	for row, cells := range table {
		var parts []string
		for i, cell := range cells[:cols] {
			pad := strings.Repeat(" ", widths[i]-lipgloss.Width(cell))
			st := m.theme.MetaText
			if i < 2 {
				if row > 0 {
					st = pick(i == 0, m.theme.AsstLabel, m.theme.TextStyle)
				}
				parts = append(parts, st.Render(cell)+pad)
			} else {
				parts = append(parts, pad+st.Render(cell))
			}
		}
		lines = append(lines, strings.Join(parts, " "))
	}
	return lines
}

func formatUSD(v float64) string { return fmt.Sprintf("$%.2f", max(0, v)) }

func (m Model) renderCockpit(w, regionH int) (string, int) {
	full := m.overlaysFullScreen()
	innerW := pick(full, max(20, w-2), min(max(32, w-4), 104)-6)
	hint := pick(m.refreshingQ, m.theme.BadgeInfo.Render("probing providers   Esc close"), m.theme.MetaText.Render(pick(innerW >= 60, "Tab switch   r refresh   Esc close", "r refresh   Esc close")))
	title := m.overlayTabs(cockpitTabs, m.cockpitTab)
	if lipgloss.Width(title)+lipgloss.Width(hint)+3 > innerW {
		title = m.theme.ActiveTabStyle.Render(cockpitTabs[m.cockpitTab])
		if m.refreshingQ {
			hint = m.theme.MetaText.Render("probing   Esc close")
		}
	}
	var body, foot []string
	switch m.cockpitTab {
	case 1:
		body = m.cockpitRoutingLines(innerW)
	case 2:
		body = m.cockpitScoreboardLines(innerW)
	default:
		body = m.cockpitQuotaLines(innerW, full)
		if m.status != nil && len(m.status.Usage) > 0 {
			var metered, saved float64
			for _, u := range m.status.Usage {
				metered, saved = metered+u.CostUSD, saved+u.SavedUSD
			}
			foot = []string{clampPaneLine(m.theme.MetaText.Render("Saved ")+m.theme.BadgeOK.Render(formatUSD(saved))+m.theme.MetaText.Render(" on subscriptions   Spent ")+m.theme.AsstLabel.Render(formatUSD(metered))+m.theme.MetaText.Render(" metered"), innerW)}
		}
	}
	return m.overlayFrame(title, hint, nil, body, foot, m.usageScroll, 104, regionH, m.cockpitTab != 0)
}

// Shortcuts: generated from the key table the handlers dispatch from, so it can not drift.
type shortcutRow struct {
	header string
	spec   config.KeyBindingSpec
}

// screenActions lists the actions that act right now on the current surface and selection.
func (m Model) screenActions() []string {
	if m.activeTab == TabChanges {
		acts, nav := m.forgeHints()
		var out []string
		for _, h := range append(acts, nav...) {
			out = append(out, strings.TrimPrefix(h.id, "hint:"))
		}
		return out
	}
	out := []string{"send", "newline", "peek_char", "focus_blocks", "copy_reply", "undo", "retry", "scroll_page"}
	if m.streaming {
		out = []string{"send", "send_now", "queue_edit", "close"}
	}
	return out
}

func (m Model) shortcutRows() []shortcutRow {
	all := m.keys.AllActions()
	q := strings.ToLower(strings.TrimSpace(m.keysFilter))
	match := func(s config.KeyBindingSpec) bool {
		return q == "" || strings.Contains(strings.ToLower(s.Label+" "+s.Key+" "+s.Category+" "+s.Action+" "+displayKey(s.Key)), q)
	}
	var rows []shortcutRow
	// Each key and meaning shows once: a row listed under This screen is not repeated below.
	shown := map[string]bool{}
	seen := func(spec config.KeyBindingSpec) bool {
		k := spec.Key + "|" + spec.Label
		if shown[k] {
			return true
		}
		shown[k] = true
		return false
	}
	if q == "" {
		rows = append(rows, shortcutRow{header: "This screen"})
		for _, action := range m.screenActions() {
			if spec, ok := m.keys.Spec(action); ok && !seen(spec) {
				rows = append(rows, shortcutRow{spec: spec})
			}
		}
	}
	order := []string{config.SurfaceGlobal, config.SurfaceStream, config.SurfaceTranscript, config.SurfacePeek, config.SurfaceForge, config.SurfaceOverlay}
	// Without a filter the list shows the keys of the current screen. A filter searches all.
	if q == "" {
		order = []string{config.SurfaceGlobal, config.SurfaceStream, config.SurfaceTranscript, config.SurfacePeek, config.SurfaceOverlay}
	}
	if m.activeTab == TabChanges {
		order = pick(q == "", []string{config.SurfaceForge, config.SurfaceGlobal}, []string{config.SurfaceForge, config.SurfaceGlobal, config.SurfaceStream, config.SurfaceTranscript, config.SurfacePeek, config.SurfaceOverlay})
	}
	names := map[string]string{config.SurfaceGlobal: "Everywhere", config.SurfaceStream: "Stream", config.SurfaceTranscript: "Stream blocks", config.SurfacePeek: "Side question", config.SurfaceForge: "Change history", config.SurfaceOverlay: "Overlays"}
	for _, surface := range order {
		header := false
		for _, spec := range all {
			if spec.Surface != surface || !match(spec) || seen(spec) {
				continue
			}
			if !header {
				rows, header = append(rows, shortcutRow{header: names[surface]}), true
			}
			rows = append(rows, shortcutRow{spec: spec})
		}
	}
	return rows
}

// shortcutSplit picks where the second column of the keys screen starts. It always starts at
// a section header, the one that keeps the two columns closest in height.
func shortcutSplit(rows []shortcutRow) int {
	best, bestH := (len(rows)+1)/2, len(rows)+1
	for i := 1; i < len(rows); i++ {
		if rows[i].header == "" {
			continue
		}
		if h := max(i, len(rows)-i); h < bestH {
			best, bestH = i, h
		}
	}
	return best
}

type settingRow struct {
	label, value, key string
	next              string
}

func onOff(b bool) string { return pick(b, "on", "off") }

// settingRows are the toggles that replace the old settings slash commands.
func (m Model) settingRows() []settingRow {
	flip := func(label, key string, cur bool) settingRow {
		return settingRow{label: label, value: onOff(cur), key: key, next: pick(cur, "false", "true")}
	}
	cycle := func(label, key, cur string, opts ...string) settingRow {
		i := slices.Index(opts, cur)
		return settingRow{label: label, value: cur, key: key, next: opts[(i+1)%len(opts)]}
	}
	hp := m.haptics.Config()
	idle := fmt.Sprintf("%d", m.uiCfg.EffectiveSanctuaryIdleSeconds())
	return []settingRow{
		flip("Ghost text suggestions in the composer", "intelligence.autocomplete", m.autocompleteEnabled),
		flip("Next step suggestion on an empty composer", "intelligence.next_step_chip", m.intelCfg.NextStepChipEnabled()),
		flip("Risk check for ! shell commands", "intelligence.command_risk", m.intelCfg.CommandRiskEnabled()),
		flip("One line triage of failed commands", "intelligence.command_triage", m.intelCfg.CommandTriageEnabled()),
		flip("Terminal tab title from the conversation", "intelligence.semantic_tab_title", m.intelCfg.SemanticTabTitleEnabled()),
		flip("Text recognition for attached screenshots", "intelligence.screenshot_ocr", m.intelCfg.ScreenshotOCREnabled()),
		cycle("Local intelligence provider", "intelligence.provider", m.intelCfg.EffectiveProvider(), "auto", "apple", "remote", "off"),
		flip("Force Touch haptics", "haptics.enabled", hp.IsEnabled()),
		flip("Inline images in the transcript", "ui.inline_images", m.uiCfg.InlineImagesEnabled()),
		flip("Boot splash", "ui.boot_splash", m.uiCfg.BootSplashEnabled()),
		cycle("Idle screen after seconds, 0 is off", "ui.sanctuary_idle_seconds", idle, "0", "120", "300", "900"),
	}
}

// applySetting persists one setting and reloads the affected runtime state.
func (m *Model) applySetting(key, value string) tea.Cmd {
	var updated config.Config
	_, _, err := m.updateConfig(func(cfg *config.Config) error {
		cfg.Intelligence, cfg.UI = m.intelCfg, m.uiCfg
		if err := cfg.SetField(key, value); err != nil {
			return err
		}
		if key == "intelligence.autocomplete" {
			on := value == "true"
			cfg.Autocomplete = &on
		}
		updated = *cfg
		return nil
	})
	if err != nil {
		return m.setNotice("Error: "+err.Error(), 2*noticeTTL)
	}
	m.intelCfg, m.uiCfg, m.autocompleteEnabled = updated.Intelligence, updated.UI.Merge(), updated.AutocompleteEnabled()
	m.haptics = NewHapticsEngine(updated.Haptics)
	m.initLocalAI(m.intelCfg)
	if !m.autocompleteEnabled {
		m.clearGhost()
	}
	return batchNonNil(m.setNotice("Saved "+strings.ReplaceAll(key[strings.Index(key, ".")+1:], "_", " ")+" "+value, noticeTTL), m.scheduleSanctuaryIdleCheck())
}

func (m Model) shortcutsSelectable(rows []shortcutRow) []int {
	var idx []int
	for i, r := range rows {
		if r.header == "" {
			idx = append(idx, i)
		}
	}
	return idx
}

func (m Model) handleShortcutsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	rows := m.shortcutRows()
	sel := m.shortcutsSelectable(rows)
	if m.keysRemapping {
		m.keysRemapping = false
		if key == "esc" || len(sel) == 0 {
			return m, m.setNotice("Remap cancelled", noticeTTL)
		}
		spec := rows[sel[clampSlashIdx(m.keysCursor, len(sel))]].spec
		next := m.keys.Clone()
		if next == nil {
			next = config.KeyMap{}
		}
		var err error
		if key == "backspace" {
			err = next.Set(spec.Action, spec.DefaultKey)
		} else {
			err = next.Set(spec.Action, key)
		}
		if err != nil {
			return m, m.setNotice("Error: "+err.Error(), 2*noticeTTL)
		}
		m.keys = next
		_, _, _ = m.updateConfig(func(cfg *config.Config) error { cfg.KeyBindings = m.keys.Overrides(); return nil })
		m.refreshPaletteItems()
		return m, m.setNotice(sentenceCase(spec.Hint)+" is now "+displayKey(m.keys.Key(spec.Action)), noticeTTL)
	}
	n := pick(m.keysTab == 0, len(sel), len(m.settingRows()))
	switch key {
	case "esc":
		if m.keysFilter != "" {
			m.keysFilter, m.keysCursor = "", 0
			return m, nil
		}
		m.shortcutsOpen = false
	case "tab", "shift+tab":
		m.keysTab, m.keysCursor, m.shortcutsScroll = 1-m.keysTab, 0, 0
	case "up":
		m.stepListCursor(&m.keysCursor, -1, n)
	case "down":
		m.stepListCursor(&m.keysCursor, 1, n)
	case "pgup", "pgdown":
		top, bottom := m.overlayRegion()
		_, h := m.dims()
		chrome := pick(m.overlaysFullScreen(), 2, 8+2*pick(h >= 40, 1, 0))
		page := max(1, bottom-top-chrome-1)
		dir := pick(key == "pgup", -1, 1)
		m.scrollOverlay(&m.keysCursor, dir*page, max(0, n-1), dir)
	case "home":
		m.keysCursor = 0
	case "end":
		m.keysCursor = max(0, n-1)
	case "ctrl+r":
		if m.keysTab == 0 && len(sel) > 0 {
			spec := rows[sel[clampSlashIdx(m.keysCursor, len(sel))]].spec
			if spec.Fixed {
				return m, m.setNotice(sentenceCase(spec.Hint)+" is fixed and can not be remapped", noticeTTL)
			}
			m.keysRemapping = true
		}
	case "enter", " ":
		if m.keysTab == 1 {
			rows := m.settingRows()
			if m.keysCursor < len(rows) {
				return m, m.applySetting(rows[m.keysCursor].key, rows[m.keysCursor].next)
			}
			return m, nil
		}
		if key == "enter" && len(sel) > 0 {
			spec := rows[sel[clampSlashIdx(m.keysCursor, len(sel))]].spec
			m.shortcutsOpen = false
			return m.runHintAction(spec.Action)
		}
		if key == " " {
			m.keysFilter += " "
		}
	default:
		if m.keysTab == 0 && editLineInput(&m.keysFilter, msg) {
			m.keysCursor = 0
		}
	}
	return m, nil
}

// shortcutInnerWidth is the width the key table gets inside the overlay frame.
func (m Model) shortcutInnerWidth(w int, full bool) int {
	prefW := pick(w >= 100, 118, 96)
	return pick(full, max(20, w-2), min(max(32, w-4), prefW)-6)
}

// shortcutColumns lays the key table out in one or two columns. The key column is as
// wide as the longest key text of the rows, so short bindings do not waste space and
// long ones stay readable.
func shortcutColumns(rows []shortcutRow, innerW int, twoColumn bool) (cols, colW, keyW int) {
	cols = pick(twoColumn, 2, 1)
	colW = (innerW - (cols-1)*3) / cols
	longest := 0
	for _, r := range rows {
		if r.header != "" {
			continue
		}
		longest = max(longest, lipgloss.Width(displayKey(r.spec.Key)))
	}
	keyW = min(18, max(4, longest))
	return cols, colW, keyW
}

func (m Model) renderShortcuts(w, regionH int) (string, int) {
	full := m.overlaysFullScreen()
	prefW := pick(w >= 100, 118, 96)
	innerW := m.shortcutInnerWidth(w, full)
	title := m.overlayTabs([]string{"Keys", "Settings"}, m.keysTab)
	hint := m.theme.MetaText.Render(pick(innerW >= 70, "⏎ run   ^R remap   Tab settings   Esc close", "⏎ run   Esc close"))
	if m.keysTab == 1 {
		hint = m.theme.MetaText.Render(pick(innerW >= 60, "⏎ change   Tab keys   Esc close", "⏎ change   Esc close"))
		var body []string
		for i, r := range m.settingRows() {
			sel := i == clampSlashIdx(m.keysCursor, len(m.settingRows()))
			val := pick(r.value == "off" || r.value == "0", m.theme.MetaText, m.theme.BadgeOK).Render(r.value)
			line := pick(sel, m.theme.UserEdgeAccent+" ", "  ") + pick(sel, m.theme.AsstLabel, m.theme.TextStyle).Render(clipText(r.label, max(10, innerW-14)))
			body = append(body, spreadLine(line, val+" ", innerW, 2))
		}
		foot := []string{m.theme.MetaText.Render(clipText("Stored in "+defaultIfEmpty(ShortenLocalPath(m.configPath), "~/.config/pantheon/config.toml"), innerW))}
		return m.overlayFrame(title, hint, nil, body, foot, max(0, m.keysCursor-max(2, regionH-10)), prefW, regionH, false)
	}
	rows := m.shortcutRows()
	sel := m.shortcutsSelectable(rows)
	cursorRow := -1
	if len(sel) > 0 {
		cursorRow = sel[clampSlashIdx(m.keysCursor, len(sel))]
	}
	cols, colW, keyW := shortcutColumns(rows, innerW, innerW >= 96 && !m.keysRemapping)
	render := func(i int, r shortcutRow) string {
		if r.header != "" {
			return "  " + m.theme.ToolHeader.Render(r.header)
		}
		isSel := i == cursorRow
		keys := clipText(displayKey(r.spec.Key), keyW)
		label := r.spec.Label
		tail := ""
		if r.spec.Customized {
			tail = " *"
		}
		if m.keysRemapping && isSel {
			label = "Press the new key. Backspace restores " + displayKey(r.spec.DefaultKey) + ". Esc cancels"
			tail = "  " + r.spec.Action
		}
		keySt := pick(r.spec.Guarded, m.theme.BadgeWarn, m.theme.KeyCap)
		line := pick(isSel, m.theme.UserEdgeAccent, " ") + " " + keySt.Render(fmt.Sprintf("%-*s", keyW, keys)) + " " +
			pick(isSel, m.theme.AsstLabel, m.theme.TextStyle).Render(clipText(label, max(8, colW-keyW-4-lipgloss.Width(tail)))) + m.theme.MetaText.Render(tail)
		return line
	}
	var body []string
	if cols == 1 {
		for i, r := range rows {
			body = append(body, render(i, r))
		}
	} else {
		half := shortcutSplit(rows)
		for i := 0; i < max(half, len(rows)-half); i++ {
			left, right := "", ""
			if i < half {
				left = clampPaneLine(render(i, rows[i]), colW)
			}
			if j := half + i; j < len(rows) {
				right = render(j, rows[j])
			}
			body = append(body, left+strings.Repeat(" ", max(0, colW-ansi.StringWidth(left)))+"   "+right)
		}
	}
	head := []string{m.theme.BadgeInfo.Render("› ") + visibleOverlayFilter(m.keysFilter, innerW-3) + renderGhostCaret(m.theme) + pick(m.keysFilter == "", m.theme.MetaText.Render(clipText("Filter all keys. Shift+drag selects text", innerW-3)), "")}
	scroll := 0
	if cursorRow >= 0 {
		visRow := pick(cols == 2 && cursorRow >= shortcutSplit(rows), cursorRow-shortcutSplit(rows), cursorRow)
		scroll = max(0, visRow-max(2, regionH-12))
	}
	return m.overlayFrame(title, hint, head, body, nil, scroll, prefW, regionH, false)
}

// PeekTurn is one exchange of a Side-Peek.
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
	title := " " + m.theme.BadgeWarn.Render("? Side question") + "  " + m.theme.MetaText.Render(strings.Join(appendNonEmpty(nil, scope, model), "  "))
	if m.peek.Streaming && !m.peek.StartedAt.IsZero() {
		title = spreadLine(title, m.theme.MetaText.Render(m.pulse()+" "+formatLiveTimer(m.now().Sub(m.peek.StartedAt))+" "), width, 1)
	}
	lines := []string{title}
	if len(m.peek.Turns) == 0 {
		return append(lines, " "+m.theme.MetaText.Render("Quick question, gone on Esc. Keys are on "+displayKey(m.keys.First("help"))))
	}
	for _, t := range m.peek.Turns {
		for i, wl := range wrapPlainLines(strings.TrimSpace(t.Question), max(10, innerW-3)) {
			lines = append(lines, " "+pick(i == 0, m.theme.BadgeWarn.Render("? "), "  ")+m.theme.WarnStyle.Render(wl))
		}
		if strings.TrimSpace(t.Answer) != "" {
			ans := RenderMarkdownWithTheme(t.Answer, max(24, innerW-2), m.theme.Light)
			if t.Streaming {
				ans = strings.TrimRight(t.Answer, "\n") + m.theme.WarnStyle.Render(ghostCaretGlyph)
			}
			lines = append(lines, strings.Split(indentBlock(ans, "   "), "\n")...)
		}
	}
	return lines
}

func (m Model) handlePeekKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(msg.Runes) > 0 && isLeakedMouseSequence(msg.Runes) {
		return m, nil
	}
	key := msg.String()
	canAct := m.peek.HasCompletedTurn() && !m.peek.Streaming
	switch m.keys.ActionFor(key, config.SurfacePeek) {
	case "peek_promote":
		if canAct {
			return m.promotePeekToStream()
		}
		return m, m.setNotice("Promote works once an answer has arrived", noticeTTL)
	case "peek_save":
		if canAct {
			return m.savePeekToBrain()
		}
		return m, m.setNotice("Save works once an answer has arrived", noticeTTL)
	case "peek_discard":
		return m.discardPeek()
	}
	switch key {
	case "up", "pgup":
		if m.peek.Input == "" || key == "pgup" {
			m.peek.Scroll = max(0, m.peek.Scroll-pick(key == "up", 1, 6))
		}
	case "down", "pgdown":
		if m.peek.Input == "" || key == "pgdown" {
			m.peek.Scroll += pick(key == "down", 1, 6)
		}
	case "enter":
		if q := strings.TrimSpace(m.peek.Input); q != "" && !m.peek.Streaming {
			m.peek.Input = ""
			return m.askInPeek(q)
		}
	default:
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
		prior = append(prior, fmt.Sprintf("The question is about Forge change %s: %s (state %s).", sel.QualifiedDisplayID(), forgeDisplayTitle(*sel), sel.Status))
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

func (m Model) savePeekToBrain() (tea.Model, tea.Cmd) {
	q, ans := m.peek.LatestAnswer()
	m.peek.Reset()
	m.resizeLayout()
	if strings.TrimSpace(ans) == "" {
		return m, nil
	}
	proj := strings.TrimSpace(m.project)
	statement := pick(strings.TrimSpace(q) != "", q+": ", "") + strings.TrimSpace(ans)
	return m.postPeekNote("/api/v1/brain/retain", map[string]any{"scope": pick(proj != "", "project:"+proj, "global"), "statement": statement, "confidence": 0.9, "source": "side-peek"}, "Saved to the Brain")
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

// takeUndo runs the pending undo when its notice is still showing.
func (m Model) takeUndo() (tea.Model, tea.Cmd, bool) {
	if m.undo == nil || m.undo.seq != m.noticeSeq || m.notice == "" {
		return m, nil, false
	}
	run := m.undo.run
	m.undo, m.notice = nil, ""
	next, cmd := run(m)
	return next, cmd, true
}
