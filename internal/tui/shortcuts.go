package tui

import (
	"fmt"
	"runtime"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
)

// HitZone represents a deterministic clickable rectangle [X1, X2) x [Y1, Y2).
type HitZone struct {
	ID string
	X1 int
	Y1 int
	X2 int
	Y2 int
}

// Contains reports whether (x, y) falls inside the HitZone.
func (z HitZone) Contains(x, y int) bool {
	return x >= z.X1 && x < z.X2 && y >= z.Y1 && y < z.Y2
}

type topBarTrigger struct {
	ID    string // util:picker | util:usage | util:keys
	Cap   string
	Label string
}

func compactKeyCap(k string) string {
	return compactKeyCapForOS(k, runtime.GOOS)
}

func compactKeyCapForOS(k, goos string) string {
	disp := displayKey(k)
	if strings.HasPrefix(disp, "Ctrl+") {
		return "^" + strings.TrimPrefix(disp, "Ctrl+")
	}
	if strings.HasPrefix(disp, "Alt+") && goos == "darwin" {
		return "⌥" + strings.TrimPrefix(disp, "Alt+")
	}
	return disp
}

func (m Model) topBarLayout(width int) (left string, right string, zones []HitZone) {
	if width <= 0 {
		width = 80
	}
	inboxN := len(m.inbox.Cards)
	if m.status != nil && m.status.InboxOpenCount > inboxN {
		inboxN = m.status.InboxOpenCount
	}
	kb := m.keys.Merge()
	tabs := []struct {
		id    string
		tab   ViewTab
		key   string
		label string
		badge int
	}{
		{"tab:stream", TabStream, compactKeyCap(kb.ViewStream), "Stream", 0},
		{"tab:inbox", TabInbox, compactKeyCap(kb.ViewInbox), "Inbox", inboxN},
		{"tab:projects", TabProjects, compactKeyCap(kb.ViewProjects), "Projects", 0},
	}

	phiCol := lipgloss.Color("#38bdf8")
	if m.theme.Light {
		phiCol = lipgloss.Color("#0284c7")
	}
	phiMark := lipgloss.NewStyle().Foreground(phiCol).Bold(true).Render(BrandGlyph)
	brand := phiMark + " " + lipgloss.NewStyle().Bold(true).Foreground(m.theme.Text).Render("Pantheon")
	if width < 76 {
		brand = phiMark
	}
	brandSep := "   "
	if width < 76 {
		brandSep = "  "
	}

	var pills []string
	cursorX := lipgloss.Width(brand) + lipgloss.Width(brandSep)
	activeTextStyle := lipgloss.NewStyle().Bold(true).Foreground(m.theme.Text)
	inactiveTextStyle := lipgloss.NewStyle().Foreground(m.theme.Muted)
	hoverCol := m.theme.HoverColor()
	hoverTextStyle := lipgloss.NewStyle().Bold(true).Foreground(hoverCol)
	hoverCapStyle := m.theme.KeyCap.Foreground(hoverCol).Bold(true)
	showTabCaps := width >= 72
	for i, tb := range tabs {
		isHovered := m.hoveredTarget == tb.id
		capStr := ""
		if showTabCaps && tb.key != "" {
			if isHovered {
				capStr = hoverCapStyle.Render(tb.key) + " "
			} else {
				capStr = m.theme.KeyCap.Render(tb.key) + " "
			}
		}
		var rendered string
		if m.activeTab == tb.tab {
			lblStyle := activeTextStyle
			if isHovered {
				lblStyle = hoverTextStyle
			}
			rendered = m.theme.BadgeInfo.Render("▎") + " " + capStr + lblStyle.Render(tb.label)
		} else {
			lblStyle := inactiveTextStyle
			if isHovered {
				lblStyle = hoverTextStyle
			}
			rendered = capStr + lblStyle.Render(tb.label)
		}
		if tb.badge > 0 {
			rendered += " " + m.theme.AmberPill.Render(fmt.Sprintf("%d", tb.badge))
		}
		w := lipgloss.Width(rendered)
		zones = append(zones, HitZone{ID: tb.id, X1: cursorX, Y1: 0, X2: cursorX + w, Y2: 1})
		pills = append(pills, rendered)
		cursorX += w
		if i < len(tabs)-1 {
			cursorX += 2 // two-space separator
		}
	}
	left = brand + brandSep + strings.Join(pills, "  ")

	compact := width < 96
	triggers := []topBarTrigger{
		{ID: "util:picker", Cap: compactKeyCap(kb.Palette), Label: "picker"},
		{ID: "util:usage", Cap: compactKeyCap(kb.Usage), Label: "quotas"},
		{ID: "util:keys", Cap: compactKeyCap(kb.Shortcuts), Label: "keys"},
	}

	var rParts []string
	var rWidths []int
	sep := "  "
	if compact {
		sep = " "
	}
	sepW := lipgloss.Width(sep)
	for _, tr := range triggers {
		isHovered := m.hoveredTarget == tr.ID
		var r string
		if compact {
			if isHovered {
				r = hoverCapStyle.Render(tr.Cap)
			} else {
				r = m.theme.KeyCap.Render(tr.Cap)
			}
		} else {
			if isHovered {
				r = hoverCapStyle.Render(tr.Cap) + " " + hoverTextStyle.Render(tr.Label)
			} else {
				r = m.theme.KeyCap.Render(tr.Cap) + " " + m.theme.MetaText.Render(tr.Label)
			}
		}
		rParts = append(rParts, r)
		rWidths = append(rWidths, lipgloss.Width(r))
	}
	rightTriggers := strings.Join(rParts, sep)
	prefixNotice := ""
	if m.notice != "" {
		noticeMax := maxInt(10, width-lipgloss.Width(left)-lipgloss.Width(rightTriggers)-6)
		if noticeMax >= 12 {
			prefixNotice = m.theme.BadgeInfo.Render(truncateStr(m.notice, noticeMax)) + "  "
		}
	}
	right = prefixNotice + rightTriggers
	pad := maxInt(1, width-lipgloss.Width(left)-lipgloss.Width(right)-1)
	rightStartX := lipgloss.Width(left) + pad + lipgloss.Width(prefixNotice)

	rx := rightStartX
	for i, tr := range triggers {
		zones = append(zones, HitZone{ID: tr.ID, X1: rx, Y1: 0, X2: rx + rWidths[i], Y2: 1})
		rx += rWidths[i]
		if i < len(triggers)-1 {
			rx += sepW
		}
	}
	return left, right, zones
}

func (m Model) bodyTopY() int {
	y := 2 // topbar line 0 + hairline rule line 1
	w := m.width
	if w <= 0 {
		w = 80
	}
	if m.renderNowRunningBar(w) != "" {
		y++
	}
	return y
}

// handleMouseMsg supports deterministic left-clicks on topbar tabs, topbar utility triggers
// (Picker, Usage, Keys), Inbox cards & inline action pills, Projects & Runs rows, collapsible
// Stream Code Mode tool blocks, composer focus, Palette items, and smooth wheel scrolling.
func (m Model) handleMouseMsg(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	w := m.width
	if w <= 0 {
		w = 80
	}
	h := m.height
	if h <= 0 {
		h = 24
	}

	// Hover motion over visibly highlighted interactive targets triggers calibrated Force Touch hover haptics.
	// Short-circuit immediately when the hovered target ID has not changed to avoid redundant work under fast trackpad motion.
	if msg.Action == tea.MouseActionMotion {
		nextTarget := m.hoverTargetAt(msg.X, msg.Y, w, h)
		if nextTarget == m.hoveredTarget {
			return m, nil
		}
		prevTarget := m.hoveredTarget
		m.hoveredTarget = nextTarget
		m.haptics.TriggerHover(nextTarget)
		if isViewportHoverTarget(prevTarget) || isViewportHoverTarget(nextTarget) {
			m.refreshViewportContent()
		}
		return m, nil
	}

	// Wheel scrolling inside Side-Peek, Stream, or Artifact Inspector.
	// Rule 1: Zero movement (nextOffset == prevOffset) fires ZERO haptics.
	// Rule 2: Moving onto the top or bottom wall fires ONE firm scroll_edge haptic on arrival.
	if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
		dir := 1
		if msg.Button == tea.MouseButtonWheelUp {
			dir = -1
		}
		if m.peek.Open {
			prev := m.peek.Scroll
			if dir < 0 {
				m.peek.Scroll = maxInt(0, m.peek.Scroll-3)
			} else {
				m.peek.Scroll += 3
			}
			if m.peek.Scroll == prev {
				return m, nil
			}
			landedEdge := dir < 0 && m.peek.Scroll == 0
			m.haptics.TriggerScrollWheel(dir, landedEdge, false)
			return m, nil
		}
		if m.activeTab == TabInbox && m.inbox.Inspecting != nil && !m.palette.Open && !m.usageOpen && !m.shortcutsOpen {
			prev := m.inbox.InspectScroll
			if dir < 0 {
				m.inbox.InspectScroll = maxInt(0, m.inbox.InspectScroll-3)
			} else {
				m.inbox.InspectScroll += 3
			}
			if m.inbox.InspectScroll == prev {
				return m, nil
			}
			landedEdge := dir < 0 && m.inbox.InspectScroll == 0
			m.haptics.TriggerScrollWheel(dir, landedEdge, false)
			return m, nil
		}
		if m.activeTab == TabStream && !m.palette.Open && !m.usageOpen && !m.shortcutsOpen {
			prevOffset := m.viewport.YOffset
			var cmd tea.Cmd
			m.viewport, cmd = m.viewport.Update(msg)
			nextOffset := m.viewport.YOffset
			m.autoScroll = m.viewport.AtBottom()
			if nextOffset == prevOffset {
				return m, cmd
			}
			landedEdge := nextOffset == 0 || m.viewport.AtBottom()
			crossed := !landedEdge && crossedTurnBoundary(m.streamTurnLines, prevOffset, nextOffset)
			m.haptics.TriggerScrollWheel(dir, landedEdge, crossed)
			return m, cmd
		}
		return m, nil
	}

	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
		return m, nil
	}

	// 1. Active overlays intercept clicks so clicks never leak through to hidden UI underneath.
	if m.shortcutsOpen {
		m.shortcutsOpen = false
		return m, nil
	}
	if m.usageOpen {
		m.usageOpen = false
		return m, nil
	}
	if m.palette.Open {
		return m.handlePaletteClick(msg.X, msg.Y, w, h)
	}
	if m.peek.Open {
		return m, nil
	}

	// 2. Row 0: Topbar tabs and utility triggers (Picker, Usage, Keys).
	if msg.Y == 0 {
		_, _, zones := m.topBarLayout(w)
		for _, z := range zones {
			if z.Contains(msg.X, msg.Y) {
				m.haptics.TriggerClick()
				switch z.ID {
				case "tab:stream":
					m.activeTab = TabStream
					m.composer.Focus()
					m.syncProgramStatus()
					return m, nil
				case "tab:inbox":
					m.activeTab = TabInbox
					m.syncProgramStatus()
					return m, m.cmdFetchInbox()
				case "tab:projects":
					m.activeTab = TabProjects
					m.syncProgramStatus()
					return m, m.cmdFetchProjects()
				case "util:picker":
					m.usageOpen = false
					m.shortcutsOpen = false
					m.palette.Open = true
					m.palette.Query = ""
					m.palette.Cursor = 0
					m.palette.Items = BuildPaletteItemsWithContext(m.status, m.autocompleteEnabled, m.project, m.projects.Projects, m.keys)
					return m, nil
				case "util:usage":
					m.palette.Open = false
					m.shortcutsOpen = false
					m.usageOpen = true
					return m, nil
				case "util:keys":
					m.palette.Open = false
					m.usageOpen = false
					m.shortcutsOpen = true
					return m, nil
				}
			}
		}
		return m, nil
	}

	// 2b. Footer bar clicks (bottom 2 rows): left half (model + quota gauge) opens Usage, right half opens Shortcuts.
	if msg.Y >= h-2 {
		m.haptics.TriggerClick()
		if msg.X < w/2 {
			m.palette.Open = false
			m.shortcutsOpen = false
			m.usageOpen = true
		} else {
			m.palette.Open = false
			m.usageOpen = false
			m.shortcutsOpen = true
		}
		return m, nil
	}

	topY := m.bodyTopY()

	// 3. View-specific click targets.
	switch m.activeTab {
	case TabStream:
		return m.handleStreamClick(msg.X, msg.Y, topY)
	case TabInbox:
		return m.handleInboxClick(msg.X, msg.Y, topY, w, h)
	case TabProjects:
		return m.handleProjectsClick(msg.X, msg.Y, topY, w, h)
	}
	return m, nil
}

func (m Model) handlePaletteClick(x, y, w, h int) (tea.Model, tea.Cmd) {
	boxW, boxH, startX, startY, startIdx, endIdx := paletteLayout(&m.palette, w, h)
	if x < startX || x >= startX+boxW || y < startY || y >= startY+boxH {
		m.palette.Open = false
		return m, nil
	}
	// Rows start after border(1) + paddingTop(1) + header(1) + query(1) + rule(1) = +5
	rowY := y - (startY + 5)
	filtered := m.palette.Filtered()
	idx := startIdx + rowY
	if rowY >= 0 && idx >= startIdx && idx < endIdx && idx < len(filtered) {
		m.palette.Cursor = idx
		m.haptics.TriggerClick()
		return m.executePaletteSelection()
	}
	return m, nil
}

func (m Model) handleStreamClick(x, y, topY int) (tea.Model, tea.Cmd) {
	_ = x
	w := m.width
	if w <= 0 {
		w = 80
	}
	h := m.height
	if h <= 0 {
		h = 24
	}
	footerH := lipgloss.Height(m.renderPiFooter(w))
	bodyH := maxInt(1, h-topY-footerH)
	dockStr, hit := m.streamBottomDockLayout(w)
	dockLines := lipgloss.Height(dockStr)
	vpHeight := maxInt(3, bodyH-dockLines)
	vpEndY := topY + vpHeight

	// Click inside Stream viewport -> toggle ONLY the clicked item's 1-line tool, thinking, memories, or error header.
	if y >= topY && y < vpEndY {
		docLine := m.viewport.YOffset + (y - topY)
		for _, rng := range m.streamToolLines {
			if docLine >= rng.Start && docLine < rng.End {
				switch rng.Kind {
				case "thinking":
					m.toggleItemThinkingExpanded(rng.ItemIdx)
				case "memories":
					m.toggleItemMemoriesExpanded(rng.ItemIdx)
				default:
					m.toggleItemExpanded(rng.ItemIdx)
				}
				m.haptics.TriggerClick()
				m.refreshViewportContent()
				return m, nil
			}
		}
		return m, nil
	}

	// Click on "Jump to bottom" line when scrolled up.
	if hit.jumpLine >= 0 && y == vpEndY+hit.jumpLine {
		m.haptics.TriggerClick()
		m.viewport.GotoBottom()
		m.autoScroll = true
		return m, nil
	}

	// Click on an inline / slash-command picker row selects that command.
	if hit.slashStart >= 0 && y >= vpEndY+hit.slashStart && y < vpEndY+hit.slashStart+hit.slashCount {
		idx := hit.slashIdx0 + (y - (vpEndY + hit.slashStart))
		matches := MatchingSlashCommands(m.composer.Value())
		if idx >= 0 && idx < len(matches) {
			m.composer.SetValue(matches[idx].Cmd + " ")
			m.composer.CursorEnd()
			m.slashIdx = 0
			m.clearGhost()
			m.haptics.TriggerClick()
			return m, nil
		}
	}

	// Click on an inline @ workspace file picker row inserts that file reference.
	if hit.atStart >= 0 && y >= vpEndY+hit.atStart && y < vpEndY+hit.atStart+hit.atCount {
		idx := hit.atIdx0 + (y - (vpEndY + hit.atStart))
		if start, end, _, matches := m.activeAtMatches(); idx >= 0 && idx < len(matches) {
			m.atIdx = idx
			m.applyAtSelection(start, end, matches)
			m.haptics.TriggerClick()
			return m, nil
		}
	}

	// Click on a pending attachment row removes that specific attachment cleanly.
	if hit.attachStart >= 0 && len(m.pendingAttachments) > 0 {
		attachY := vpEndY + hit.attachStart
		if y >= attachY && y < attachY+hit.attachCount {
			idx := y - attachY
			if idx >= 0 && idx < len(m.pendingAttachments) {
				removed := m.pendingAttachments[idx]
				m.pendingAttachments = append(m.pendingAttachments[:idx], m.pendingAttachments[idx+1:]...)
				m.notice = fmt.Sprintf("removed %s", removed.Filename)
				m.haptics.TriggerClick()
				m.resizeLayout()
				return m, nil
			}
		}
	}

	// Click on composer region focuses the composer.
	if y >= vpEndY {
		m.composer.Focus()
		return m, nil
	}
	return m, nil
}

func (m Model) handleInboxClick(x, y, topY, w, h int) (tea.Model, tea.Cmd) {
	// Artifact Inspector tab clicks.
	if m.inbox.Inspecting != nil {
		if y == topY+1 {
			tabs, _ := inspectorTabs(m.inbox.Inspecting)
			cx := 0
			for i, name := range tabs {
				var r string
				if i == m.inbox.InspectTab {
					r = m.theme.TabActive.Render(name)
				} else {
					r = m.theme.TabInactive.Render(name)
				}
				tw := lipgloss.Width(r)
				if x >= cx && x < cx+tw {
					m.inbox.InspectTab = i
					m.inbox.InspectScroll = 0
					return m, nil
				}
				cx += tw + 1
			}
		}
		return m, nil
	}

	if len(m.inbox.Cards) == 0 {
		return m, nil
	}

	footerH := lipgloss.Height(m.renderPiFooter(w))
	bodyH := maxInt(1, h-topY-footerH)
	listStartY := topY
	if m.inbox.StatusNote != "" {
		listStartY++
	}

	// Determine list and detail pane geometry matching RenderInboxView windowing.
	listW, start, end := inboxListWindow(&m.inbox, w, bodyH)
	visibleRows := end - start
	var clickListW, detailX, detailStartY int
	if w >= 96 {
		clickListW = listW
		detailX = listW + 2 // "  " gap
		detailStartY = listStartY
	} else {
		clickListW = w
		detailX = 0
		detailStartY = listStartY + visibleRows + 1 // windowed list + rule
	}

	// Left list (or stacked top list) card selection: 1 row per visible windowed card.
	if x < clickListW && y >= listStartY && y < listStartY+visibleRows {
		idx := start + (y - listStartY)
		if idx >= 0 && idx < len(m.inbox.Cards) {
			m.inbox.Cursor = idx
			return m, m.maybePrefetchInboxArtifact()
		}
	}

	// Inline action pills row inside detail pane:
	// ToolBar has BorderLeft(1) + PaddingLeft(1) = +2 horizontal offset, 0 vertical offset.
	// Action bar is on Row 2 inside renderInboxCardDetail (after title + meta).
	actionRowY := detailStartY + 2
	if y == actionRowY && x >= detailX {
		card := m.inbox.Cards[minInt(maxInt(0, m.inbox.Cursor), len(m.inbox.Cards)-1)]
		pills := buildInboxActionPills(m.theme, m.keys, card)
		px := detailX + 2 // ToolBar left border + padding
		for _, p := range pills {
			if x >= px && x < px+p.Width {
				return m.triggerInboxAction(p.ID)
			}
			px += p.Width + 2 // "  " separator
		}
	}
	return m, nil
}

func (m Model) handleProjectsClick(x, y, topY, w, h int) (tea.Model, tea.Cmd) {
	if len(m.projects.Projects) == 0 {
		return m, nil
	}

	footerH := lipgloss.Height(m.renderPiFooter(w))
	bodyH := maxInt(1, h-topY-footerH)
	listStartY := topY
	if m.projects.StatusNote != "" {
		listStartY++
	}

	listW, start, end := projectListWindow(&m.projects, w, bodyH)
	visibleRows := end - start
	var clickListW, detailX, detailW, detailStartY, detailMaxLines int
	if w >= 96 {
		clickListW = listW
		detailX = listW + 2
		detailW = maxInt(24, w-listW-3)
		detailStartY = listStartY
		detailMaxLines = maxInt(4, bodyH)
	} else {
		clickListW = w
		detailX = 0
		detailW = w - 2
		detailStartY = listStartY + visibleRows + 1
		detailMaxLines = maxInt(4, bodyH-visibleRows-1)
	}

	// Project row click: 1 line per visible windowed project.
	if x < clickListW && y >= listStartY && y < listStartY+visibleRows {
		idx := start + (y - listStartY)
		if idx >= 0 && idx < len(m.projects.Projects) {
			m.projects.Cursor = idx
			m.projects.SelectedRunID = ""
			return m, m.cmdFetchProjectDetail(m.projects.Projects[idx].ID)
		}
	}

	// Run row click inside right/bottom detail pane.
	if x >= detailX && y >= detailStartY {
		var recent []brain.Run
		if m.status != nil {
			recent = m.status.RecentRuns
		}
		_, meta := renderProjectDetail(m.theme, &m.projects, recent, detailW, detailMaxLines)
		runRowIdx := y - (detailStartY + meta.runsStartRow)
		if runRowIdx >= 0 && runRowIdx < len(meta.visibleRuns) {
			run := meta.visibleRuns[runRowIdx]
			m.projects.SelectedRunID = run.ID
			m.projects.StatusNote = "Inspecting Step Rail"
			return m, m.cmdFetchRunSteps(run.ID)
		}
	}
	return m, nil
}

// RenderShortcutsOverlay renders the categorized Cyber-Roman Keyboard Shortcuts overlay using active [keybindings].
func RenderShortcutsOverlay(theme Theme, kb config.KeyMap, configPath string, width, height int) string {
	boxW := minInt(maxInt(60, width-8), 86)
	if configPath == "" {
		configPath = "~/.config/pantheon/config.toml"
	}

	var b strings.Builder
	b.WriteString(theme.AsstLabel.Render("Pantheon Keyboard Shortcuts"))
	b.WriteString("\n")
	b.WriteString(theme.MetaText.Render("Config: " + configPath + " [keybindings]"))
	b.WriteString("\n")
	b.WriteString(theme.MetaText.Render("Remap live: /bind <action> <key>   Reset: /bind reset"))
	b.WriteString("\n")
	b.WriteString(theme.Rule(maxInt(20, boxW-4)))
	b.WriteString("\n")

	textStyle := lipgloss.NewStyle().Foreground(theme.Text)
	specs := kb.Merge().AllActions()
	lastCat := ""
	for _, sp := range specs {
		if sp.Category != lastCat {
			if lastCat != "" {
				b.WriteString("\n")
			}
			b.WriteString(theme.ToolHeader.Render(sp.Category) + "\n")
			lastCat = sp.Category
		}
		keyStr := displayKey(sp.Key)
		left := theme.BadgeInfo.Render(fmt.Sprintf("  %-14s", keyStr))
		actionTag := theme.MetaText.Render(fmt.Sprintf("%-14s", sp.Action))
		customBadge := ""
		if sp.Customized {
			customBadge = " " + theme.BadgeWarn.Render("[custom]")
		}
		b.WriteString(left + " " + actionTag + " " + textStyle.Render(sp.Label) + customBadge + "\n")
	}

	b.WriteString("\n")
	b.WriteString(theme.MetaText.Render("Ghost text: Tab word   → / Shift+Tab accept   Esc dismiss   /suggest on|off"))
	b.WriteString("\n")
	b.WriteString(theme.MetaText.Render("Also: Enter send   Shift+Enter newline   Ctrl+C (x2) exit   Mouse clicks + wheel"))
	b.WriteString("\n")
	b.WriteString(theme.MetaText.Render("Press Esc, q, click anywhere, or " + displayKey(kb.Merge().Shortcuts) + " to close"))

	box := theme.OverlayFrame.Width(boxW).Render(b.String())
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}

func displayKey(k string) string {
	return config.FormatKeyDisplay(k)
}
