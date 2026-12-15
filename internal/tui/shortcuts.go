package tui

import (
	"fmt"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/usage"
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
	if disp == "Shift+Tab" {
		return "⇧Tab"
	}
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
		label string
		badge int
	}{
		{"tab:stream", TabStream, "Stream", 0},
		{"tab:inbox", TabInbox, "Inbox", inboxN},
		{"tab:projects", TabProjects, "Projects", 0},
	}

	phiCol := lipgloss.Color("#38bdf8")
	activeCol := lipgloss.Color("#f2f4f8")
	if m.theme.Light {
		phiCol = lipgloss.Color("#0284c7")
		activeCol = lipgloss.Color("#111319")
	}
	phiMark := lipgloss.NewStyle().Foreground(phiCol).Bold(true).Render(BrandGlyph)
	brand := phiMark + " " + lipgloss.NewStyle().Bold(true).Foreground(m.theme.Text).Render("Pantheon")
	if width < 72 {
		brand = phiMark
	}
	brandDivider := "  " + m.theme.Divider.Render("│") + "  "
	if width < 72 {
		brandDivider = " " + m.theme.Divider.Render("│") + " "
	}

	var pills []string
	cursorX := lipgloss.Width(brand) + lipgloss.Width(brandDivider)
	activeTextStyle := lipgloss.NewStyle().Bold(true).Foreground(activeCol).Underline(true)
	inactiveTextStyle := lipgloss.NewStyle().Foreground(m.theme.Muted)
	hoverCol := m.theme.HoverColor()
	hoverTextStyle := lipgloss.NewStyle().Bold(true).Foreground(hoverCol)
	hoverActiveStyle := lipgloss.NewStyle().Bold(true).Foreground(hoverCol).Underline(true)
	hoverCapStyle := m.theme.KeyCap.Foreground(hoverCol).Bold(true)
	tabSep := "   "
	if width < 80 {
		tabSep = "  "
	}
	tabSepW := lipgloss.Width(tabSep)

	// Fixed-X tab labels: zero shifting separator glyphs across tab switches.
	for i, tb := range tabs {
		isHovered := m.hoveredTarget == tb.id
		var rendered string
		if m.activeTab == tb.tab {
			if isHovered {
				rendered = hoverActiveStyle.Render(tb.label)
			} else {
				rendered = activeTextStyle.Render(tb.label)
			}
		} else {
			if isHovered {
				rendered = hoverTextStyle.Render(tb.label)
			} else {
				rendered = inactiveTextStyle.Render(tb.label)
			}
		}
		if tb.badge > 0 {
			rendered += " " + m.theme.AmberPill.Render(fmt.Sprintf("%d", tb.badge))
		}
		w := lipgloss.Width(rendered)
		zones = append(zones, HitZone{ID: tb.id, X1: cursorX, Y1: 0, X2: cursorX + w, Y2: 1})
		pills = append(pills, rendered)
		cursorX += w
		if i < len(tabs)-1 {
			cursorX += tabSepW
		}
	}

	left = brand + brandDivider + strings.Join(pills, tabSep)

	compact := width < 92
	activeRunsN := len(m.activeWorkerRuns())
	if activeRunsN == 0 && m.status != nil && m.status.ActiveRuns > 0 {
		activeRunsN = m.status.ActiveRuns
	}
	var triggers []topBarTrigger
	if activeRunsN > 0 {
		triggers = append(triggers, topBarTrigger{
			ID:    "util:workers",
			Cap:   ChevronPulse(m.animFrame),
			Label: fmt.Sprintf("%d active", activeRunsN),
		})
	}
	triggers = append(triggers,
		topBarTrigger{ID: "util:picker", Cap: compactKeyCap(kb.Palette), Label: "Picker"},
		topBarTrigger{ID: "util:usage", Cap: compactKeyCap(kb.Usage), Label: "Quotas"},
		topBarTrigger{ID: "util:keys", Cap: compactKeyCap(kb.Shortcuts), Label: "Keys"},
	)

	var rParts []string
	var rWidths []int
	sep := "   "
	if compact {
		sep = "  "
	}
	sepW := lipgloss.Width(sep)
	for _, tr := range triggers {
		isHovered := m.hoveredTarget == tr.ID
		var r string
		if tr.ID == "util:workers" {
			if isHovered {
				r = hoverTextStyle.Render(tr.Cap + " " + tr.Label)
			} else {
				r = m.theme.BadgeInfo.Render(tr.Cap) + " " + m.theme.CyanPill.Render(tr.Label)
			}
		} else if compact {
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
		availNotice := width - lipgloss.Width(left) - lipgloss.Width(rightTriggers) - 10
		noticeMax := minInt(34, availNotice)
		if noticeMax >= 12 {
			prefixNotice = m.theme.BadgeInfo.Render(truncateStr(m.notice, noticeMax)) + "   "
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
	if m.activeTab == TabStream {
		return y
	}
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

	// Active drag-to-select updates selection end without firing hover haptics.
	if msg.Action == tea.MouseActionMotion && m.selection.Dragging {
		topY := m.bodyTopY()
		switch m.selection.View {
		case "stream":
			m.selection.EndRow = m.viewport.YOffset + maxInt(0, msg.Y-topY)
			m.selection.EndCol = maxInt(0, msg.X)
		case "peek":
			peekBodyTop := m.peekTopY(h) + 1
			m.selection.EndRow = m.peek.Scroll + maxInt(0, msg.Y-peekBodyTop)
			m.selection.EndCol = maxInt(0, msg.X)
		default:
			m.selection.EndRow = maxInt(0, msg.Y-topY)
			m.selection.EndCol = maxInt(0, msg.X)
		}
		return m, nil
	}

	// Mouse release finalizes drag-to-select auto-copy (or dispatches single-click link open on 0-drag release).
	if msg.Action == tea.MouseActionRelease && m.selection.Dragging {
		m.selection.Dragging = false
		if m.selection.IsNonEmpty() {
			extracted := m.extractActiveSelection(w, h)
			if strings.TrimSpace(extracted) != "" {
				m.selection.Flash = true
				m.selection.FlashSeq++
				m.noticeSeq++
				m.notice = formatCopiedNotice(extracted)
				m.haptics.PreviewPattern("light")
				copyCmd := CopyTextDual(m.statusReporter, extracted)
				return m, tea.Batch(
					copyCmd,
					clearSelectionFlashAfter(m.selection.FlashSeq, 180*time.Millisecond),
					clearNoticeAfter(m.noticeSeq, 2*time.Second),
				)
			}
			m.selection = TextSelection{}
			return m, nil
		}
		// Zero-drag release: check if user clicked a rendered link/file/artifact in Stream.
		pane := m.selection.View
		anchorRow := m.selection.AnchorRow
		anchorCol := m.selection.AnchorCol
		m.selection = TextSelection{}
		if pane == "stream" && m.activeTab == TabStream && !m.peek.Open {
			for _, lh := range m.streamLinks {
				if lh.Line == anchorRow && anchorCol >= lh.StartCol && anchorCol < lh.EndCol {
					return m.openClickedLink(lh)
				}
			}
		}
		return m, nil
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

	// Wheel scrolling inside overlays, Side-Peek (position-aware), Stream, or Artifact Inspector.
	// Rule 1: Zero movement (nextOffset == prevOffset) fires ZERO haptics.
	// Rule 2: Moving onto the top or bottom wall fires ONE firm scroll_edge haptic on arrival.
	if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
		dir := 1
		if msg.Button == tea.MouseButtonWheelUp {
			dir = -1
		}
		if m.workers.Open {
			g := computeWorkersGeometry(&m.workers, w, h)
			innerX := msg.X - (g.startX + 3)
			inLeftRail := g.split && innerX >= 0 && innerX < g.leftW
			if inLeftRail {
				if !m.pickerWheelAllowed() {
					return m, nil
				}
				prev := m.workers.Cursor
				if dir < 0 {
					m.workers.Cursor = maxInt(0, m.workers.Cursor-1)
				} else if len(m.workers.Runs) > 0 {
					m.workers.Cursor = minInt(len(m.workers.Runs)-1, m.workers.Cursor+1)
				}
				if m.workers.Cursor != prev {
					m.workers.StepScroll = 0
					landed := m.workers.Cursor == 0 || m.workers.Cursor == len(m.workers.Runs)-1
					m.haptics.TriggerOverlayScroll(dir, landed)
					if sel := m.workers.selectedRun(); sel != nil {
						m.workers.SelectedRunID = sel.ID
						m.workers.Steps = nil
						m.workers.Steers = nil
						return m, m.cmdFetchWorkerDetail(sel.ID)
					}
				}
				return m, nil
			}
			_, maxS := RenderWorkersBox(m.theme, &m.workers, m.animFrame, w, h, m.hoveredTarget, m.now())
			prev := m.workers.StepScroll
			m.workers.StepScroll = maxInt(0, minInt(maxS, m.workers.StepScroll+dir*3))
			if m.workers.StepScroll != prev {
				landed := m.workers.StepScroll == 0 || m.workers.StepScroll == maxS
				m.haptics.TriggerOverlayScroll(dir, landed)
			}
			return m, nil
		}
		if m.palette.Open {
			if !m.pickerWheelAllowed() {
				return m, nil
			}
			filtered := m.palette.Filtered()
			prev := m.palette.Cursor
			if dir < 0 {
				m.palette.Cursor = maxInt(0, m.palette.Cursor-1)
			} else if len(filtered) > 0 {
				m.palette.Cursor = minInt(len(filtered)-1, m.palette.Cursor+1)
			}
			if m.palette.Cursor != prev {
				landed := m.palette.Cursor == 0 || m.palette.Cursor == len(filtered)-1
				m.haptics.TriggerOverlayScroll(dir, landed)
			}
			return m, nil
		}
		if m.usageOpen {
			prev := m.usageScroll
			var quotas []usage.PlanQuota
			var ledger []TankUsageLedger
			if m.status != nil {
				quotas = m.status.Quotas
				ledger = m.status.Usage
			}
			_, maxS := RenderUsageBox(m.theme, quotas, ledger, m.refreshingQ, w, h, m.usageScroll)
			m.usageScroll = maxInt(0, minInt(maxS, m.usageScroll+dir*3))
			if m.usageScroll != prev {
				landed := m.usageScroll == 0 || m.usageScroll == maxS
				m.haptics.TriggerOverlayScroll(dir, landed)
			}
			return m, nil
		}
		if m.shortcutsOpen {
			prev := m.shortcutsScroll
			_, maxS := RenderShortcutsBox(m.theme, m.keys, m.configPath, w, h, m.shortcutsScroll)
			m.shortcutsScroll = maxInt(0, minInt(maxS, m.shortcutsScroll+dir*3))
			if m.shortcutsScroll != prev {
				landed := m.shortcutsScroll == 0 || m.shortcutsScroll == maxS
				m.haptics.TriggerOverlayScroll(dir, landed)
			}
			return m, nil
		}
		if m.peek.Open {
			// Position-aware scrolling: wheel above Side-Peek scrolls Stream; wheel inside Side-Peek scrolls Side-Peek.
			if msg.Y < m.peekTopY(h) {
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
		if m.activeTab == TabInbox && m.inbox.Inspecting != nil {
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
		if m.activeTab == TabStream {
			if matches := MatchingSlashCommands(m.composer.Value()); len(matches) > 0 {
				if !m.pickerWheelAllowed() {
					return m, nil
				}
				prev := m.slashIdx
				if dir < 0 {
					m.slashIdx = maxInt(0, m.slashIdx-1)
				} else {
					m.slashIdx = minInt(len(matches)-1, m.slashIdx+1)
				}
				if m.slashIdx != prev {
					landed := m.slashIdx == 0 || m.slashIdx == len(matches)-1
					m.haptics.TriggerOverlayScroll(dir, landed)
				}
				return m, nil
			}
			if _, _, _, matches := m.activeAtMatches(); len(matches) > 0 {
				if !m.pickerWheelAllowed() {
					return m, nil
				}
				prev := m.atIdx
				if dir < 0 {
					m.atIdx = maxInt(0, m.atIdx-1)
				} else {
					m.atIdx = minInt(len(matches)-1, m.atIdx+1)
				}
				if m.atIdx != prev {
					landed := m.atIdx == 0 || m.atIdx == len(matches)-1
					m.haptics.TriggerOverlayScroll(dir, landed)
				}
				return m, nil
			}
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
	if m.workers.Open {
		return m.handleWorkersClick(msg.X, msg.Y, w, h)
	}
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
		peekY := m.peekTopY(h)
		if msg.Y >= peekY+1 && msg.Y < h-2 {
			m.selection = TextSelection{
				Active:    true,
				Dragging:  true,
				View:      "peek",
				AnchorRow: m.peek.Scroll + (msg.Y - (peekY + 1)),
				AnchorCol: maxInt(0, msg.X),
				EndRow:    m.peek.Scroll + (msg.Y - (peekY + 1)),
				EndCol:    maxInt(0, msg.X),
			}
		}
		return m, nil
	}

	// 2. Row 0: Topbar tabs and utility triggers (Picker, Quotas, Keys).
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
				case "util:workers":
					return m.openWorkersOverlay("")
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
					m.usageScroll = 0
					m.usageOpen = true
					return m, nil
				case "util:keys":
					m.palette.Open = false
					m.usageOpen = false
					m.shortcutsScroll = 0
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

	// Click inside Stream viewport:
	// - Clicking a 1-line tool/thinking/memories/error/expand header toggles it immediately.
	// - Otherwise starts a drag-to-select anchor (and zero-drag release on a link opens it).
	if y >= topY && y < vpEndY {
		docLine := m.viewport.YOffset + (y - topY)
		for _, rng := range m.streamToolLines {
			if docLine >= rng.Start && docLine < rng.End {
				switch rng.Kind {
				case "live_tool":
					m.toggleLiveToolExpanded(rng.ItemIdx, rng.ToolIdx)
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
		m.selection = TextSelection{
			Active:    true,
			Dragging:  true,
			View:      "stream",
			AnchorRow: docLine,
			AnchorCol: maxInt(0, x),
			EndRow:    docLine,
			EndCol:    maxInt(0, x),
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

	// Click on Live Cluster Worker Strip opens the Worker Inspector directly on the active run.
	if hit.workerLine >= 0 && y == vpEndY+hit.workerLine {
		m.haptics.TriggerClick()
		focusID := ""
		if active := m.activeWorkerRuns(); len(active) > 0 {
			focusID = active[0].ID
		}
		return m.openWorkersOverlay(focusID)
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
	card := m.inbox.Cards[minInt(maxInt(0, m.inbox.Cursor), len(m.inbox.Cards)-1)]
	actionRowY := detailStartY + 2
	if y == actionRowY && x >= detailX {
		pills := buildInboxActionPills(m.theme, m.keys, card)
		px := detailX + 2 // ToolBar left border + padding
		for _, p := range pills {
			if x >= px && x < px+p.Width {
				m.haptics.TriggerClick()
				return m.triggerInboxAction(p.ID)
			}
			px += p.Width + 2 // "  " separator
		}
	}
	// Click on a listed artifact row inside the Inbox card downloads that exact artifact straight to cwd.
	if x >= detailX && y > actionRowY {
		detailW := w - 2
		detailMaxLines := maxInt(4, bodyH-visibleRows-1)
		if w >= 96 {
			detailW = maxInt(24, w-listW-3)
			detailMaxLines = maxInt(4, bodyH)
		}
		_, meta := renderInboxCardDetailWithMeta(m.theme, &m.inbox, m.keys, card, detailW, detailMaxLines, "")
		if meta.artifactRowStart >= 0 {
			artIdx := y - (detailStartY + meta.artifactRowStart)
			if artIdx >= 0 && artIdx < len(meta.artifacts) {
				m.haptics.TriggerClick()
				art := meta.artifacts[artIdx]
				m.inbox.StatusNote = "Pulling " + art.Filename
				return m, m.cmdPullArtifactsToCwd([]brain.Artifact{art}, "inbox")
			}
		}
	}
	if x >= detailX && y >= detailStartY {
		m.selection = TextSelection{
			Active:    true,
			Dragging:  true,
			View:      "inbox",
			AnchorRow: maxInt(0, y-topY),
			AnchorCol: maxInt(0, x),
			EndRow:    maxInt(0, y-topY),
			EndCol:    maxInt(0, x),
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
	if w >= 76 {
		clickListW = listW
		detailX = listW + 3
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
		m.selection = TextSelection{
			Active:    true,
			Dragging:  true,
			View:      "projects",
			AnchorRow: maxInt(0, y-topY),
			AnchorCol: maxInt(0, x),
			EndRow:    maxInt(0, y-topY),
			EndCol:    maxInt(0, x),
		}
	}
	return m, nil
}

// RenderShortcutsOverlay renders the Keyboard Shortcuts overlay centered in width x height.
func RenderShortcutsOverlay(theme Theme, kb config.KeyMap, configPath string, width, height int) string {
	box, _ := RenderShortcutsBox(theme, kb, configPath, width, height, 0)
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}

// RenderShortcutsBox renders the framed Monolithic Basalt Shortcuts modal box strictly clamped within
// (width-4) x (height-4) with vertical scrolling, returning the rendered box and maxScroll.
func RenderShortcutsBox(theme Theme, kb config.KeyMap, configPath string, width, height, scroll int) (string, int) {
	maxBoxW := maxInt(32, width-4)
	boxW := minInt(maxBoxW, 96)
	innerW := maxInt(22, boxW-6)
	if configPath == "" {
		configPath = "~/.config/pantheon/config.toml"
	}

	title := theme.BadgeInfo.Render(BrandGlyph) + " " + theme.AsstLabel.Render("Shortcuts")
	closeHint := theme.MetaText.Render("↑↓ scroll   Esc")
	hdrPad := maxInt(1, innerW-lipgloss.Width(title)-lipgloss.Width(closeHint))
	cfgLine := "Config: " + configPath
	if lipgloss.Width(cfgLine) > innerW {
		cfgLine = truncateStr(cfgLine, innerW)
	}
	headerLines := []string{
		title + strings.Repeat(" ", hdrPad) + closeHint,
		theme.MetaText.Render(cfgLine),
		theme.Rule(innerW),
	}

	textStyle := lipgloss.NewStyle().Foreground(theme.Text)
	specs := kb.Merge().AllActions()
	var bodyLines []string
	lastCat := ""
	for _, sp := range specs {
		if sp.Category != lastCat {
			if lastCat != "" {
				bodyLines = append(bodyLines, "")
			}
			bodyLines = append(bodyLines, theme.ToolHeader.Render(sp.Category))
			lastCat = sp.Category
		}
		keyStr := displayKey(sp.Key)
		if innerW < 58 {
			left := theme.BadgeInfo.Render(fmt.Sprintf(" %-10s", truncateStr(keyStr, 10)))
			bodyLines = append(bodyLines, left+" "+textStyle.Render(truncateStr(sp.Label, maxInt(10, innerW-13))))
		} else {
			left := theme.BadgeInfo.Render(fmt.Sprintf("  %-14s", keyStr))
			actionTag := theme.MetaText.Render(fmt.Sprintf("%-14s", sp.Action))
			customBadge := ""
			if sp.Customized {
				customBadge = " " + theme.BadgeWarn.Render("custom")
			}
			lblMax := maxInt(12, innerW-34)
			bodyLines = append(bodyLines, left+" "+actionTag+" "+textStyle.Render(truncateStr(sp.Label, lblMax))+customBadge)
		}
	}

	footerLines := []string{
		theme.Rule(innerW),
		theme.MetaText.Render(truncateStr("Ghost: Tab word   → accept all   Esc dismiss   /suggest on|off", innerW)),
		theme.MetaText.Render(truncateStr("Drag text to copy   ⇧Tab switch views   Shift+Enter newline", innerW)),
	}

	maxBoxH := maxInt(10, height-4)
	maxInner := maxInt(4, maxBoxH-4)
	maxBody := maxInt(2, maxInner-len(headerLines)-len(footerLines))
	maxScroll := maxInt(0, len(bodyLines)-maxBody)
	if scroll < 0 {
		scroll = 0
	}
	if scroll > maxScroll {
		scroll = maxScroll
	}
	visibleBody := bodyLines
	if len(bodyLines) > maxBody {
		end := minInt(len(bodyLines), scroll+maxBody)
		if end < len(bodyLines) && maxBody > 1 {
			visibleBody = append(append([]string(nil), bodyLines[scroll:end-1]...), theme.MetaText.Render("  ↓ more"))
		} else {
			visibleBody = bodyLines[scroll:end]
		}
	}

	lines := make([]string, 0, len(headerLines)+len(visibleBody)+len(footerLines))
	lines = append(lines, headerLines...)
	lines = append(lines, visibleBody...)
	lines = append(lines, footerLines...)

	return theme.OverlayFrame.Width(boxW).Render(strings.Join(lines, "\n")), maxScroll
}

func displayKey(k string) string {
	return config.FormatKeyDisplay(k)
}
