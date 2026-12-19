package tui

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
)

// streamDockHitMap records where the clickable rows of the Stream dock sit, as line
// offsets from the top of the dock.
type streamDockHitMap struct {
	slashStart, slashIdx0, slashCount int
	atStart, atIdx0, atCount          int
	attachStart, attachCount          int
	stripStart, stripCount            int
	agentStart, agentCount            int
	railLine, composerLine            int
	stripIDs, agentIDs                []string
}

// composerChip names the target of the composer on its left: the Space, a mode or a change.
func (m Model) composerChip() (string, lipgloss.Color) {
	switch {
	case m.peek.Open:
		return "? side question", m.theme.Warning
	case m.focusedAgentID != "":
		name := m.focusedAgentName
		if name == "" {
			name = m.agentDisplayNameForID(m.focusedAgentID)
		}
		return clipText("in "+name, 20), m.theme.Accent
	case m.forgeComposerFocused():
		return m.forgeComposerChip(), m.theme.Accent
	case m.composerMode == modeQuestion:
		return "? side question", m.theme.Warning
	case m.composerMode == modeCommand:
		return "! shell", m.theme.Command
	case strings.HasPrefix(strings.TrimSpace(m.composer.Value()), "/deep"):
		return "Frontier", m.theme.Warning
	case m.project != "":
		return clipText(m.project, 20), m.theme.Accent
	default:
		return "", m.theme.Accent
	}
}

// composerInnerWidth is the width left for the textarea once the chip is drawn.
func (m Model) composerInnerWidth() int {
	w, _ := m.dims()
	chip, _ := m.composerChip()
	return max(16, w-1-pick(chip != "", lipgloss.Width(chip)+1, 0))
}

// composerMaxRows lets the composer grow to 8 rows or 40 percent of the height.
func (m Model) composerMaxRows() int {
	_, h := m.dims()
	return max(1, min(8, h*40/100))
}

// composerHiddenLines counts draft lines scrolled out above the visible composer rows.
func (m Model) composerHiddenLines() int {
	return max(0, len(wrapComposerLines(m.composer.Value(), composerContentWidth(m.composerInnerWidth())))-m.composerMaxRows())
}

func (m *Model) syncComposerHeight() {
	lines := min(m.composerMaxRows(), max(1, len(wrapComposerLines(m.composer.Value(), composerContentWidth(m.composerInnerWidth())))))
	if m.composer.Height() != lines {
		m.composer.SetHeight(lines)
		m.resizeLayout()
	}
}

// renderComposerBand draws the composer rows with the mode chip on the left of the first row.
func (m Model) renderComposerBand(width int) string {
	chip, col := m.composerChip()
	innerW := m.composerInnerWidth()
	var body string
	if m.peek.Open {
		body = m.theme.BadgeWarn.Render("› ") + pick(m.peek.Input == "",
			renderGhostFirstRune(pick(len(m.peek.Turns) > 0, "Follow up", "Quick question, gone on Esc"), m.theme.WarnStyle.Underline(true), m.theme.MetaText),
			m.theme.TextStyle.Render(m.peek.Input)+m.theme.WarnStyle.Render(ghostCaretGlyph))
	} else {
		body = renderComposerWithGhostAndAttachments(m.composer, m.theme, m.ghostSuffix, innerW, m.composerMode, m.composerAttachments, m.armedDeleteAttID, m.animFrame, m.composerMaxRows())
	}
	lines := strings.Split(body, "\n")
	prefix, pad := " ", " "
	if chip != "" {
		prefix = " " + m.theme.boldStyleForColor(col).Render(chip) + " "
		pad = strings.Repeat(" ", lipgloss.Width(chip)+2)
	}
	for i := range lines {
		lines[i] = clampPaneLine(pick(i == 0, prefix, pad)+lines[i], width)
	}
	return strings.Join(lines, "\n")
}

// renderSlashMenu draws the grouped, bordered slash menu: up to 8 rows, command, dim
// argument hint, description and the key equivalent at the right edge.
func (m Model) renderSlashMenu(matches []SlashCommand, width int) (lines []string, idx0, count int) {
	_, h := m.dims()
	maxRows := max(3, min(8, h/3))
	sel := clampSlashIdx(m.slashIdx, len(matches))
	start, end := listWindowBounds(len(matches), sel, maxRows)
	grouped := width >= 60 && strings.TrimSpace(m.composer.Value()) == "/"
	argW := 0
	if width >= 60 {
		argW = 12
		for _, sc := range matches {
			argW = max(argW, min(20, lipgloss.Width(sc.Arg)+2))
		}
	}
	counter := fmt.Sprintf(" %d of %d   Esc close ", sel+1, len(matches))
	title := " Commands "
	lines = append(lines, m.theme.Divider.Render("─")+m.theme.MetaText.Render(title)+m.theme.Divider.Render(strings.Repeat("─", max(1, width-2-len(title)-len(counter))))+m.theme.MetaText.Render(counter)+m.theme.Divider.Render("─"))
	lastGroup := ""
	for i := start; i < end; i++ {
		sc := matches[i]
		groupTag := ""
		if grouped && sc.Group != lastGroup {
			groupTag, lastGroup = sc.Group, sc.Group
		}
		selected, hov := i == sel, m.hoveredTarget == fmt.Sprintf("stream:slash:%d", i)
		name := sc.Cmd
		var cmdCell string
		runes := []rune(strings.TrimPrefix(name, "/"))
		base, hit := m.theme.TextStyle, m.theme.BadgeInfo
		if selected || hov {
			base, hit = m.theme.RowBandBold, m.theme.RowBandAccent
		}
		cmdCell = base.Render("/")
		for ri, r := range runes {
			cmdCell += pick(slices.Contains(sc.Match, ri), hit, base).Render(string(r))
		}
		pad := func(s string, plainW, w int) string { return s + strings.Repeat(" ", max(1, w-plainW)) }
		dim := pick(selected || hov, m.theme.RowBandMeta, m.theme.MetaText)
		text := pick(selected || hov, m.theme.RowBand, m.theme.MetaText)
		groupCol := ""
		if grouped {
			groupCol = pad(dim.Render(groupTag), lipgloss.Width(groupTag), 8)
		}
		keyHint := pick(sc.Key != "", displayKey(sc.Key), "")
		arg := ""
		if argW > 0 {
			arg = pad(dim.Render(sc.Arg), lipgloss.Width(sc.Arg), argW)
		}
		row := pick(selected, m.theme.UserEdgeAccent, " ") + pick(selected || hov, m.theme.RowBand.Render(" "), " ") + groupCol +
			pad(cmdCell, lipgloss.Width(name), 12) + arg
		descW := width - lipgloss.Width(row) - lipgloss.Width(keyHint) - 2
		row += text.Render(clipText(sc.Hint, descW))
		rowW := lipgloss.Width(row)
		fill := max(1, width-rowW-lipgloss.Width(keyHint)-1)
		if selected || hov {
			row += m.theme.RowBand.Render(strings.Repeat(" ", fill)) + m.theme.RowBandMeta.Render(keyHint+" ")
		} else {
			row += strings.Repeat(" ", fill) + m.theme.MetaText.Render(keyHint) + " "
		}
		lines = append(lines, clampPaneLine(row, width))
	}
	return lines, start, end - start
}

func (m Model) streamBottomDockLayout(width int) (string, streamDockHitMap) {
	var dock []string
	lineOffset := 0
	hit := streamDockHitMap{slashStart: -1, atStart: -1, attachStart: -1, stripStart: -1, agentStart: -1, railLine: -1, composerLine: -1}
	appendBlock := func(s string) {
		dock = append(dock, s)
		lineOffset += strings.Count(s, "\n") + 1
	}

	if ap := m.pendingApproval; ap != nil {
		rail, actionsHint := m.theme.BadgeWarn.Render("▎"), m.theme.BadgeOK.Render("Enter or y allow")+"   "+m.theme.MetaText.Render("Esc or n deny")
		row2 := "  " + rail + " " + actionsHint
		var row1 string
		switch ap.Kind {
		case "write":
			row1 = fmt.Sprintf("  %s %s  %s  %s", rail, m.theme.BadgeWarn.Render("Write outside the workspace"), m.theme.AsstLabel.Render(clipText(ShortenLocalPath(ap.Path), max(16, width-36))), m.theme.MetaText.Render(ap.Summary))
		case "read":
			row1 = fmt.Sprintf("  %s %s  %s", rail, m.theme.BadgeWarn.Render("Read outside the workspace"), m.theme.AsstLabel.Render(clipText(ShortenLocalPath(ap.Path), max(16, width-32))))
		default:
			row1 = fmt.Sprintf("  %s %s  %s", rail, m.theme.BadgeCmd.Render("Local command ("+defaultIfEmpty(ShortenLocalPath(ap.Cwd), "local")+")"), m.theme.AsstLabel.Render(clipText(ap.Command, max(16, width-32))))
			if badge := renderRiskBadge(m.theme, m.approvalRisk); badge != "" {
				row2 = fmt.Sprintf("  %s %s   %s", rail, badge, actionsHint)
			}
		}
		appendBlock(m.theme.RuleColored(width, m.theme.Warning) + "\n" + clampPaneLine(row1, width) + "\n" + clampPaneLine(row2, width))
	}
	if p := m.pendingSecret; p != nil {
		appendBlock(m.theme.RuleColored(width, m.theme.Warning) + "\n" + clampPaneLine(
			fmt.Sprintf("  %s %s (%s)   %s  %s",
				m.theme.BadgeWarn.Render("Possible secret in"), m.theme.AsstLabel.Render(clipText(p.Filename, max(14, width-56))),
				defaultIfEmpty(strings.Join(p.Kinds, ", "), "secret"), m.theme.BadgeWarn.Render("y attach anyway"), m.theme.BadgeOK.Render("n drop")), width))
	}

	if matches := m.slashMatches(); len(matches) > 0 && !m.peek.Open {
		lines, idx0, count := m.renderSlashMenu(matches, width)
		hit.slashStart, hit.slashIdx0, hit.slashCount = lineOffset+1, idx0, count
		appendBlock(strings.Join(lines, "\n"))
	} else if _, _, _, atMatches := m.activeAtMatches(); len(atMatches) > 0 && !m.peek.Open {
		sel := clampSlashIdx(m.atIdx, len(atMatches))
		start, end := listWindowBounds(len(atMatches), sel, 6)
		counter := fmt.Sprintf(" %d of %d ", sel+1, len(atMatches))
		rows := []string{m.theme.Divider.Render("─") + m.theme.MetaText.Render(" Files ") + m.theme.Divider.Render(strings.Repeat("─", max(1, width-9-len(counter)))) + m.theme.MetaText.Render(counter) + m.theme.Divider.Render("─")}
		for i := start; i < end; i++ {
			rail, lblSt, _ := selectableRowParts(m.theme, i == sel, m.hoveredTarget == fmt.Sprintf("stream:at:%d", i), m.theme.MetaText)
			rows = append(rows, clampPaneLine(" "+rail+lblSt.Render("@"+clipText(atMatches[i], max(20, width-8))), width))
		}
		hit.atStart, hit.atIdx0, hit.atCount = lineOffset+1, start, end-start
		appendBlock(strings.Join(rows, "\n"))
	}

	inlineIDs, inlineNames := make(map[string]bool, len(m.composerAttachments)), make(map[string]bool, len(m.composerAttachments))
	for _, ca := range m.composerAttachments {
		if ca.Artifact != nil && ca.Artifact.ID != "" {
			inlineIDs[ca.Artifact.ID] = true
		}
		inlineNames[strings.ToLower(ca.Filename)] = true
	}
	nonInlinePending := slices.DeleteFunc(slices.Clone(m.pendingAttachments), func(a brain.Artifact) bool {
		return inlineIDs[a.ID] || inlineNames[strings.ToLower(a.Filename)]
	})
	if len(nonInlinePending) > 0 {
		hit.attachStart, hit.attachCount = lineOffset, len(nonInlinePending)
		baseURL, rows := m.baseURL(), make([]string, 0, len(nonInlinePending))
		for i, a := range nonInlinePending {
			chipText, hov := RenderArtifactChip(baseURL, a), m.hoveredTarget == fmt.Sprintf("stream:attach:%d", i)
			chip, removeBtn := pick(hov, m.theme.HoverBold, m.theme.BadgeInfo).Render(chipText), pick(hov, m.theme.BadgeErr, m.theme.MetaText).Render("  ×")
			hint := pick(i == len(nonInlinePending)-1 && m.composer.Value() == "", m.theme.MetaText.Render("  Backspace removes"), "")
			rows = append(rows, clampPaneLine("  "+chip+removeBtn+hint, width))
		}
		appendBlock(strings.Join(rows, "\n"))
	}
	if m.uploadingFiles > 0 && len(m.composerAttachments) == 0 {
		names := slices.Clone(m.uploadingNames)
		for i := len(names); i < m.uploadingFiles; i++ {
			names = append(names, fmt.Sprintf("file-%d", i+1))
		}
		tokens := make([]string, len(names))
		for i, name := range names {
			tokens[i] = m.theme.RenderUploadingToken(len(m.pendingAttachments)+1+i, name, m.animFrame)
		}
		appendBlock(clampPaneLine("  "+strings.Join(tokens, "  "), width))
	}
	if rows, ids := m.runStripRows(width); len(rows) > 0 {
		hit.stripStart, hit.stripCount, hit.stripIDs = lineOffset, len(rows), ids
		appendBlock(strings.Join(rows, "\n"))
	}
	if rows := m.queuedRows(width); len(rows) > 0 {
		appendBlock(strings.Join(rows, "\n"))
	}
	if rows, ids := m.liveAgentRows(width); len(rows) > 0 {
		hit.agentStart, hit.agentCount, hit.agentIDs = lineOffset, len(rows), ids
		appendBlock(strings.Join(rows, "\n"))
	}

	hit.railLine = lineOffset
	appendBlock(m.renderRail(width))
	hit.composerLine = lineOffset
	appendBlock(m.renderComposerBand(width))
	if m.composerMode == modeCommand && m.cmdRiskPreview != nil && strings.TrimSpace(m.composer.Value()) != "" && !m.peek.Open {
		if badge := renderRiskBadge(m.theme, m.cmdRiskPreview); badge != "" {
			appendBlock("  " + badge)
		}
	}
	return strings.Join(dock, "\n"), hit
}

func (m Model) streamViewportEndY(topY, w, h int) (vpEndY int, hit streamDockHitMap) {
	l := m.layout()
	dockStr, hit := m.streamBottomDockLayout(w)
	return topY + max(1, l.bodyH-lipgloss.Height(dockStr)), hit
}

func (m *Model) resizeLayout() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	l := m.layout()
	m.composer.SetWidth(m.composerInnerWidth())
	dock, _ := m.streamBottomDockLayout(m.width)
	bannerH := m.streamBannerHeight(m.width)
	m.viewport.Width, m.viewport.Height = max(24, m.width), max(1, l.bodyH-bannerH-lipgloss.Height(dock))
}

func (m Model) streamDockTargetAt(y, vpEndY int, hit streamDockHitMap) (kind string, idx int) {
	rel := y - vpEndY
	switch {
	case rel < 0:
		return "", -1
	case hit.slashStart >= 0 && rel >= hit.slashStart && rel < hit.slashStart+hit.slashCount:
		return "slash", hit.slashIdx0 + (rel - hit.slashStart)
	case hit.atStart >= 0 && rel >= hit.atStart && rel < hit.atStart+hit.atCount:
		return "at", hit.atIdx0 + (rel - hit.atStart)
	case hit.attachStart >= 0 && rel >= hit.attachStart && rel < hit.attachStart+hit.attachCount:
		return "attach", rel - hit.attachStart
	case hit.stripStart >= 0 && rel >= hit.stripStart && rel < hit.stripStart+hit.stripCount:
		return "strip", rel - hit.stripStart
	case hit.agentStart >= 0 && rel >= hit.agentStart && rel < hit.agentStart+hit.agentCount:
		return "agent", rel - hit.agentStart
	case rel == hit.railLine:
		return "rail", -1
	default:
		return "", -1
	}
}

// renderPeekSheet returns the Side-Peek sheet rows. The sheet hugs its content, three rows
// at least and 40 percent of the body at most, and overlays the bottom of the transcript.
func (m Model) renderPeekSheet(width, bodyH int) []string {
	maxH := max(3, bodyH*40/100)
	contentLines := m.peekContentLines(width)
	if len(contentLines) > maxH {
		maxScroll := len(contentLines) - maxH
		if m.peek.Streaming {
			m.peek.Scroll = maxScroll
		}
		scroll := max(0, min(maxScroll, m.peek.Scroll))
		contentLines = contentLines[scroll : scroll+maxH]
	}
	for len(contentLines) < 2 {
		contentLines = append(contentLines, "")
	}
	out := make([]string, 0, len(contentLines)+1)
	out = append(out, m.theme.RuleColored(width, m.theme.Warning))
	for _, ln := range contentLines {
		out = append(out, m.theme.TextStyle.Width(width).MaxWidth(width).Render(clampPaneLine(ln, width)))
	}
	return out
}

func (m Model) renderBaseView(w, h int) string {
	l := m.layout()
	header := m.renderHeader(w)
	clampBody := func(s string) string { return m.theme.TextStyle.Width(w).Height(l.bodyH).MaxHeight(l.bodyH).Render(s) }
	highlight := func(s, view string, offset int) string {
		if m.selection.IsNonEmpty() && m.selection.View == view {
			return ApplySelectionHighlight(s, offset, m.selection, m.theme.Light)
		}
		return s
	}
	var body string
	if m.activeTab == TabChanges && !m.peek.Open {
		rendered, _ := RenderForgeView(m.theme, &m, w, l.bodyH)
		body = highlight(rendered, "forge", 0)
	} else {
		bottomDock, _ := m.streamBottomDockLayout(w)
		banner := m.renderTopBanner(w)
		bannerH := 0
		if banner != "" {
			bannerH = lipgloss.Height(banner)
		}
		vp := m.viewport
		vp.Height = max(1, l.bodyH-bannerH-lipgloss.Height(bottomDock))
		if m.autoScroll {
			vp.GotoBottom()
		}
		vpView := highlight(vp.View(), "stream", vp.YOffset)
		if m.peek.Open {
			vpLines := padLinesTo(strings.Split(vpView, "\n"), vp.Height, "")
			sheet := m.renderPeekSheet(w, l.bodyH)
			if len(sheet) > len(vpLines) {
				sheet = sheet[len(sheet)-len(vpLines):]
			}
			copy(vpLines[len(vpLines)-len(sheet):], sheet)
			vpView = strings.Join(vpLines, "\n")
		}
		if banner != "" {
			body = banner + "\n" + vpView + "\n" + bottomDock
		} else {
			body = vpView + "\n" + bottomDock
		}
	}
	parts := []string{header, clampBody(body)}
	if l.statusH > 0 {
		parts = append(parts, m.renderStatusRow(w))
	}
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

// overlayRegion is the row range an overlay may use: every row between the header and the
// status row under 30 rows, and the body above the composer zone from 30 rows up.
func (m Model) overlayRegion() (top, bottom int) {
	l := m.layout()
	return l.bodyTop, l.h - l.statusH
}

func (m Model) View() string {
	w, h := m.dims()
	if m.caret != nil {
		m.caret.visible.Store(false)
	}
	if l := m.layout(); l.tooSmall {
		return m.renderTooSmall(w, h)
	}
	if m.bootSplashActive {
		progress := 1.0
		if holdMs := m.uiCfg.EffectiveBootSplashMs(); holdMs > 0 {
			progress = max(0.0, min(1.0, (m.now().Sub(m.bootSplashStart).Seconds()*1000.0)/float64(holdMs)))
		}
		statusLine := "Ready"
		if m.status == nil {
			host := defaultIfEmpty(m.baseURL(), "the server")
			if u, err := url.Parse(host); err == nil && u.Host != "" {
				host = u.Host
			}
			statusLine = "Connecting to " + host
		}
		return RenderBootSplashScreen(m.theme, w, h, m.animFrame, progress, statusLine)
	}
	if m.sanctuaryActive {
		return m.renderSanctuary(w, h)
	}
	base := m.renderBaseView(w, h)
	m.trackCaret()
	top, bottom := m.overlayRegion()
	var modal string
	switch {
	case m.palette.Open:
		modal = m.renderPicker(w, bottom-top)
	case m.shortcutsOpen:
		modal, _ = m.renderShortcuts(w, bottom-top)
	case m.usageOpen:
		modal, _ = m.renderCockpit(w, bottom-top)
	default:
		return base
	}
	if m.caret != nil && (m.palette.Open || (m.shortcutsOpen && m.keysTab == 0 && !m.keysRemapping)) {
		_, x, y := overlayBoxPlacement(modal, w, top, bottom)
		full := m.overlaysFullScreen()
		row := y + pick(full, 0, 1+pick(h >= 40, 1, 0))
		col := x + pick(full, 1, 3)
		if m.palette.Open {
			boxW, _, _, _, _ := m.pickerGeometry(bottom - top)
			_, _, fieldCol := m.pickerFilter(pick(full, boxW-2, boxW-6))
			col += lipgloss.Width(BrandGlyph) + 1 + fieldCol
		} else {
			row++
			col += 2 + lipgloss.Width(visibleOverlayFilter(m.keysFilter, m.shortcutInnerWidth(w, full)-3))
		}
		m.setTrackedCaret(row, col, w, h)
	}
	return compositeOverlayIn(base, modal, w, h, top, bottom, m.theme)
}

// renderSanctuary is the idle screen. It keeps one status row whenever something runs or
// needs the user, so idle never hides work.
func (m Model) renderSanctuary(w, h int) string {
	att := m.attention()
	line := ""
	switch {
	case att.needsYou > 0:
		line = "◆ " + pluralize(att.needsYou, "change needs you", "changes need you")
	case att.running > 0:
		line = m.pulse() + " " + pluralize(att.running, "change running", "changes running")
	}
	forgingTitle, forgeReadyN := m.forgeSanctuaryState()
	return RenderSanctuaryScreenWithForge(m.theme, w, h, m.animFrame, line, forgingTitle, forgeReadyN)
}

// compositeOverlayIn dims the base view and places the overlay inside rows [top, bottom).
// An overlay as tall as the region owns it completely, so nothing bleeds at small sizes.
func compositeOverlayIn(baseView, modalBox string, width, height, top, bottom int, theme Theme) string {
	baseRaw := strings.Split(baseView, "\n")
	baseLines := make([]string, height)
	for i := 0; i < height; i++ {
		line := ""
		if i < len(baseRaw) {
			line = baseRaw[i]
		}
		if i >= top && i < bottom {
			plain := ansi.Strip(line)
			if ansi.StringWidth(plain) > width {
				plain = ansi.Truncate(plain, width, "")
			}
			line = theme.DimBackdrop.Render(plain + strings.Repeat(" ", max(0, width-ansi.StringWidth(plain))))
		}
		baseLines[i] = line
	}
	modalRaw, startX, startY := overlayBoxPlacement(modalBox, width, top, bottom)
	for i, ml := range modalRaw {
		row := startY + i
		if row < top || row >= bottom || row >= height {
			continue
		}
		mLine := ml
		if ansi.StringWidth(mLine) > width-startX {
			mLine = ansi.Truncate(mLine, width-startX, "")
		}
		right := max(0, width-startX-ansi.StringWidth(mLine))
		baseLines[row] = strings.Repeat(" ", startX) + mLine + strings.Repeat(" ", right)
	}
	return strings.Join(baseLines, "\n")
}

func overlayBoxPlacement(modal string, width, top, bottom int) (lines []string, x, y int) {
	lines = strings.Split(strings.TrimRight(modal, "\n"), "\n")
	regionH := max(1, bottom-top)
	lines = lines[:min(len(lines), regionH)]
	modalW := 0
	for _, line := range lines {
		modalW = max(modalW, ansi.StringWidth(line))
	}
	return lines, max(0, (width-modalW)/2), top + max(0, (regionH-len(lines))/2)
}

func (m Model) handleMouseMsg(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	w, h := m.dims()
	l := m.layout()
	if msg.Action == tea.MouseActionMotion && m.selection.Dragging {
		topY := l.bodyTop
		switch m.selection.View {
		case "stream":
			m.selection.EndRow = m.viewport.YOffset + max(0, msg.Y-topY)
		default:
			m.selection.EndRow = max(0, msg.Y-topY)
		}
		m.selection.EndCol = max(0, msg.X)
		return m, nil
	}
	if msg.Action == tea.MouseActionRelease && m.selection.Dragging {
		m.selection.Dragging = false
		if m.selection.IsNonEmpty() {
			if extracted := m.extractActiveSelection(w, h); strings.TrimSpace(extracted) != "" {
				m.selection.Flash = true
				m.selection.FlashSeq++
				m.haptics.PreviewPattern("light")
				return m, tea.Batch(CopyTextDual(m.statusReporter, extracted), tickSeqAfter("sel_flash", m.selection.FlashSeq, 180*time.Millisecond), m.setNotice(formatCopiedNotice(extracted), noticeTTL))
			}
			m.selection = TextSelection{}
			return m, nil
		}
		pane, anchorRow, anchorCol := m.selection.View, m.selection.AnchorRow, m.selection.AnchorCol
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
	if msg.Action == tea.MouseActionMotion {
		if next := m.hoverTargetAt(msg.X, msg.Y, w, h); next != m.hoveredTarget {
			prev := m.hoveredTarget
			m.hoveredTarget = next
			m.forgeHoverTarget = pick(strings.HasPrefix(next, "forge:"), next, "")
			m.haptics.TriggerHover(next)
			if isViewportHoverTarget(prev) || isViewportHoverTarget(next) {
				m.refreshViewportContent()
			}
		}
		return m, nil
	}
	if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
		return m.handleWheelScroll(msg, pick(msg.Button == tea.MouseButtonWheelUp, -1, 1), w, h)
	}
	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
		return m, nil
	}
	if m.palette.Open {
		if idx, inside := m.paletteRowAt(msg.X, msg.Y, w, h); !inside {
			m.palette.Open = false
		} else if idx >= 0 {
			m.palette.Cursor = idx
			m.haptics.TriggerClick()
			return m.executePaletteSelection()
		}
		return m, nil
	}
	if m.shortcutsOpen || m.usageOpen {
		if top, bottom := m.overlayRegion(); msg.Y < top || msg.Y >= bottom {
			m.closeAllOverlays()
		}
		return m, nil
	}
	if msg.Y == 0 {
		_, zones := m.headerLayout(w)
		for _, z := range zones {
			if z.Contains(msg.X, msg.Y) {
				m.haptics.TriggerClick()
				return m.activateChrome(z.ID)
			}
		}
		return m, nil
	}
	if l.statusH > 0 && msg.Y == h-1 {
		_, zones := m.statusRowLayout(w, h-1)
		for _, z := range zones {
			if z.Contains(msg.X, msg.Y) {
				m.haptics.TriggerClick()
				return m.activateChrome(z.ID)
			}
		}
		return m, nil
	}
	if m.activeTab == TabChanges && !m.peek.Open {
		return m.handleForgeClick(msg.X, msg.Y, l.bodyTop, w, h)
	}
	return m.handleStreamClick(msg.X, msg.Y, l.bodyTop)
}

// activateChrome runs the action behind a clicked header counter, tab or key hint. Every
// hint on the last row is a click target for the same action as its key.
func (m Model) activateChrome(id string) (tea.Model, tea.Cmd) {
	switch id {
	case "tab:stream":
		if m.activeTab == TabChanges {
			m.closeChangeHistory()
		}
		return m, nil
	case "space":
		return m.openPickerScoped(pickerScopeSpaces), nil
	case "count:running":
		return m.openForgeOnChange(m.attention().firstRunning)
	case "count:needs":
		return m.openForgeOnChange(m.attention().firstNeeds)
	case "count:ready":
		return m.openForgeOnChange(m.attention().firstReady)
	case "rail:quotas":
		m.openOverlay("usage")
		return m, nil
	case "stream:jump-bottom":
		m.viewport.GotoBottom()
		m.autoScroll = true
		return m, nil
	}
	if action, ok := strings.CutPrefix(id, "hint:"); ok {
		return m.runHintAction(action)
	}
	return m, nil
}

// runHintAction performs a key table action as if its first key had been pressed.
func (m Model) runHintAction(action string) (tea.Model, tea.Cmd) {
	switch action {
	case "close":
		return m.handleEscape()
	case "interrupt":
		return m.handleInterruptKey()
	case "send":
		return m.handleComposerEnter()
	case "complete_all":
		return m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyRight})
	case "block_back":
		m.setTranscriptFocus(false)
		return m, nil
	case "changes":
		return m.openChangeHistory()
	}
	key := m.keys.First(action)
	if key == "" {
		return m, nil
	}
	return m.handleKeyMsgCore(keyMsgFromString(key))
}

// keyMsgFromString builds the Bubble Tea key message for a key table binding.
func keyMsgFromString(key string) tea.KeyMsg {
	named := map[string]tea.KeyType{
		"enter": tea.KeyEnter, "esc": tea.KeyEsc, "tab": tea.KeyTab, "shift+tab": tea.KeyShiftTab, "up": tea.KeyUp, "down": tea.KeyDown,
		"left": tea.KeyLeft, "right": tea.KeyRight, "home": tea.KeyHome, "end": tea.KeyEnd, "pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown,
		"f1": tea.KeyF1, "f2": tea.KeyF2, "f3": tea.KeyF3, "f4": tea.KeyF4, "f5": tea.KeyF5, "f6": tea.KeyF6, "f7": tea.KeyF7,
		"ctrl+p": tea.KeyCtrlP, "ctrl+l": tea.KeyCtrlL, "ctrl+g": tea.KeyCtrlG, "ctrl+o": tea.KeyCtrlO, "ctrl+d": tea.KeyCtrlD,
		"ctrl+/": tea.KeyCtrlUnderscore, "ctrl+home": tea.KeyCtrlHome, "ctrl+end": tea.KeyCtrlEnd, "ctrl+j": tea.KeyCtrlJ,
	}
	if t, ok := named[key]; ok {
		return tea.KeyMsg{Type: t}
	}
	if rest, ok := strings.CutPrefix(key, "alt+"); ok {
		inner := keyMsgFromString(rest)
		inner.Alt = true
		return inner
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
}

func (m Model) handleStreamClick(x, y, topY int) (tea.Model, tea.Cmd) {
	w, h := m.dims()
	vpEndY, hit := m.streamViewportEndY(topY, w, h)
	if m.peek.Open {
		return m, nil
	}
	vpTopY := topY + m.streamBannerHeight(w)
	if y >= vpTopY && y < vpEndY {
		docLine := m.viewport.YOffset + (y - vpTopY)
		for _, rng := range m.streamToolLines {
			if docLine >= rng.Start && docLine < rng.End {
				switch rng.Kind {
				case "live_tool":
					toggleMapBool(&m.expandedLiveTools, fmt.Sprintf("%d:%d", rng.ItemIdx, rng.ToolIdx), m.isLiveToolExpanded(rng.ItemIdx, rng.ToolIdx))
				case "thinking":
					toggleMapBool(&m.expandedThinking, rng.ItemIdx, m.isItemThinkingExpanded(rng.ItemIdx))
				case "memories":
					toggleMapBool(&m.expandedMemories, rng.ItemIdx, lookupBoolOverride(m.expandedMemories, rng.ItemIdx, m.toolsExpanded))
				case "dispatch":
					m.haptics.TriggerClick()
					return m.openForgeOnChange(rng.Ref)
				case "run_card":
					m.haptics.TriggerClick()
					return m, m.toggleRunCard(rng.Ref)
				case "run_card_undo", "run_card_deliver":
					m.haptics.TriggerClick()
					return m.runCardAction(rng.Ref, strings.TrimPrefix(rng.Kind, "run_card_"))
				case "code":
					m.haptics.TriggerClick()
					return m, batchNonNil(CopyTextDual(m.statusReporter, rng.Ref), m.setNotice(formatCopiedNotice(rng.Ref), noticeTTL))
				default:
					m.toggleItemExpanded(rng.ItemIdx)
				}
				m.haptics.TriggerClick()
				m.refreshViewportContent()
				return m, nil
			}
		}
		m.startDragSelection("stream", docLine, x)
		return m, nil
	}
	kind, idx := m.streamDockTargetAt(y, vpEndY, hit)
	switch kind {
	case "slash":
		if matches := m.slashMatches(); idx >= 0 && idx < len(matches) {
			m.selectSlashCommand(matches[idx].Cmd)
			m.haptics.TriggerClick()
		}
	case "at":
		if start, end, _, matches := m.activeAtMatches(); idx >= 0 && idx < len(matches) {
			m.atIdx = idx
			m.applyAtSelection(start, end, matches)
			m.haptics.TriggerClick()
		}
	case "attach":
		if idx >= 0 && idx < len(m.pendingAttachments) {
			m.removePendingAttachment(idx)
			m.haptics.TriggerClick()
		}
	case "strip":
		m.haptics.TriggerClick()
		if idx >= 0 && idx < len(hit.stripIDs) {
			return m.openForgeOnChange(hit.stripIDs[idx])
		}
		return m.openChangeHistory()
	case "agent":
		if idx >= 0 && idx < hit.agentCount {
			m.agentSel = idx
			m.haptics.TriggerClick()
			m.refreshViewportContent()
		}
		return m, nil
	case "rail":
		if z, ok := m.railRightZone(w, y); ok && z.Contains(x, y) {
			m.haptics.TriggerClick()
			return m.activateChrome(z.ID)
		}
	default:
		if y >= vpEndY {
			m.setTranscriptFocus(false)
			m.composer.Focus()
		}
	}
	return m, nil
}

func (m Model) hoverTargetAt(x, y, w, h int) string {
	l := m.layout()
	switch {
	case m.bootSplashActive || m.sanctuaryActive || m.shortcutsOpen || m.usageOpen:
		return ""
	case m.palette.Open:
		if idx, _ := m.paletteRowAt(x, y, w, h); idx >= 0 {
			return fmt.Sprintf("palette:%d", idx)
		}
		return ""
	case y == 0:
		_, zones := m.headerLayout(w)
		for _, z := range zones {
			if z.Contains(x, y) {
				return z.ID
			}
		}
		return ""
	case l.statusH > 0 && y == h-1:
		_, zones := m.statusRowLayout(w, h-1)
		for _, z := range zones {
			if z.Contains(x, y) {
				return z.ID
			}
		}
		return ""
	case m.peek.Open:
		return ""
	}
	topY := l.bodyTop
	if m.activeTab == TabChanges {
		return m.forgeHoverAt(x, y, topY, w, h)
	}
	vpEndY, hit := m.streamViewportEndY(topY, w, h)
	vpTopY := topY + m.streamBannerHeight(w)
	if y >= vpTopY && y < vpEndY {
		docLine := m.viewport.YOffset + (y - vpTopY)
		for _, rng := range m.streamToolLines {
			if docLine == rng.Start {
				return pick(rng.Kind == "live_tool", fmt.Sprintf("stream:live_tool:%d:%d", rng.ItemIdx, rng.ToolIdx), fmt.Sprintf("stream:%s:%d", rng.Kind, rng.ItemIdx))
			}
		}
		for li, lh := range m.streamLinks {
			if lh.Line == docLine && x >= lh.StartCol && x < lh.EndCol {
				return fmt.Sprintf("stream:link:%d", li)
			}
		}
		return ""
	}
	kind, idx := m.streamDockTargetAt(y, vpEndY, hit)
	switch kind {
	case "":
		return ""
	case "rail":
		if z, ok := m.railRightZone(w, y); ok && z.Contains(x, y) {
			return z.ID
		}
		return ""
	}
	return pick(idx >= 0, fmt.Sprintf("stream:%s:%d", kind, idx), "stream:"+kind)
}
