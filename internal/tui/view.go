package tui

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/usage"
)

func (m Model) renderHeader(width int) string {
	topBar := m.renderTopBar(width)
	if m.activeTab != TabStream {
		if nowBar := m.renderNowRunningBar(width); nowBar != "" {
			topBar += "\n" + nowBar
		}
	}
	return topBar
}

func (m *Model) resizeLayout() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	m.composer.SetWidth(max(24, m.width-2))
	bodyH := max(1, m.height-lipgloss.Height(m.renderHeader(m.width))-lipgloss.Height(m.renderPiFooter(m.width)))
	dock, _ := m.streamBottomDockLayout(m.width)
	m.viewport.Width, m.viewport.Height = max(24, m.width-2), max(3, bodyH-lipgloss.Height(dock))
}

func (m Model) activeStreamPhase() string {
	for i := len(m.items) - 1; i >= 0; i-- {
		if it := m.items[i]; it.Role == "assistant" {
			switch {
			case strings.TrimSpace(it.Text) != "":
				return "Writing"
			case len(it.ToolTraces) > 0:
				return "Running tools"
			case it.Model == "" && strings.TrimSpace(it.Thinking) == "" && len(it.RecalledClaims) == 0 && !m.streamStart.IsZero() && time.Since(m.streamStart) < 700*time.Millisecond:
				return "Recalling"
			default:
				return "Thinking"
			}
		}
	}
	return "Thinking"
}

func (m Model) renderStreamBottomDock(width int) string {
	dock, _ := m.streamBottomDockLayout(width)
	return dock
}

func (m Model) streamViewportEndY(topY, w, h int) (vpEndY int, hit streamDockHitMap) {
	bodyH := max(1, h-topY-lipgloss.Height(m.renderPiFooter(w)))
	dockStr, hit := m.streamBottomDockLayout(w)
	return topY + max(3, bodyH-lipgloss.Height(dockStr)), hit
}

type streamDockHitMap struct {
	jumpLine, slashStart, slashIdx0, slashCount int
	atStart, atIdx0, atCount                    int
	attachStart, attachCount, workerLine        int
}

func (m Model) streamBottomDockLayout(width int) (string, streamDockHitMap) {
	var dock []string
	lineOffset := 0
	hit := streamDockHitMap{-1, -1, 0, 0, -1, 0, 0, -1, 0, -1}
	appendBlock := func(s string) {
		dock = append(dock, s)
		lineOffset += strings.Count(s, "\n") + 1
	}

	if !m.autoScroll && m.viewport.TotalLineCount() > m.viewport.Height {
		hit.jumpLine = lineOffset
		jumpLbl := pick(m.streaming || m.localCmdRunning, "↓ New output  ", "↓ Jump to latest  ") + displayKey(m.keys.Merge().ScrollBottom)
		pillStyle := pick(m.hoveredTarget == "stream:jump-bottom", m.theme.JumpPill.Foreground(m.theme.HoverColor()).Bold(true), m.theme.JumpPill)
		appendBlock(lipgloss.PlaceHorizontal(width, lipgloss.Center, pillStyle.Render(jumpLbl)))
	}
	if ap := m.pendingApproval; ap != nil {
		rail, actionsHint := m.theme.BadgeWarn.Render("▎"), m.theme.BadgeOK.Render("Enter/y Allow")+"   "+m.theme.MetaText.Render("Esc/n Deny")
		row2 := "  " + rail + " " + actionsHint
		var row1 string
		switch ap.Kind {
		case "write":
			row1 = fmt.Sprintf("  %s %s  %s  %s", rail, m.theme.BadgeWarn.Render("Write outside workspace"), m.theme.AsstLabel.Render(truncateStr(ShortenLocalPath(ap.Path), max(16, width-36))), m.theme.MetaText.Render(ap.Summary))
		case "read":
			row1 = fmt.Sprintf("  %s %s  %s", rail, m.theme.BadgeWarn.Render("Read outside workspace"), m.theme.AsstLabel.Render(truncateStr(ShortenLocalPath(ap.Path), max(16, width-32))))
		default:
			row1 = fmt.Sprintf("  %s %s  %s", rail, m.theme.BadgeCmd.Render("Local command ("+defaultIfEmpty(ShortenLocalPath(ap.Cwd), "local")+")"), m.theme.AsstLabel.Render(truncateStr(ap.Command, max(16, width-32))))
			if badge := renderRiskBadge(m.theme, m.approvalRisk); badge != "" {
				row2 = fmt.Sprintf("  %s %s   %s", rail, badge, actionsHint)
			}
		}
		appendBlock(m.theme.RuleColored(max(20, width-1), m.theme.Warning) + "\n" + row1 + "\n" + row2)
	}
	if p := m.pendingSecret; p != nil {
		appendBlock(m.theme.RuleColored(max(20, width-1), m.theme.Warning) + "\n" +
			fmt.Sprintf("  %s %s (%s)   %s  %s",
				m.theme.BadgeWarn.Render("Possible secret in"), m.theme.AsstLabel.Render(truncateStr(p.Filename, max(14, width-56))),
				defaultIfEmpty(strings.Join(p.Kinds, ", "), "secret"), m.theme.BadgeWarn.Render("[Attach anyway (y)]"), m.theme.BadgeOK.Render("[Drop (n)]")))
	}

	appendPicker := func(hdr string, total, idx, maxRows int, rowFn func(i, sel int) string) (int, int, int) {
		sel := clampSlashIdx(idx, total)
		start, end := listWindowBounds(total, sel, maxRows)
		startLine := lineOffset + 1
		rows := make([]string, 0, 1+end-start)
		rows = append(rows, "  "+m.theme.MetaText.Render(fmt.Sprintf(hdr, sel+1, total)))
		for i := start; i < end; i++ {
			rows = append(rows, rowFn(i, sel))
		}
		appendBlock(strings.Join(rows, "\n"))
		return startLine, start, end - start
	}
	if matches := MatchingSlashCommands(m.composer.Value()); len(matches) > 0 {
		hit.slashStart, hit.slashIdx0, hit.slashCount = appendPicker("Commands (%d/%d)   ↑↓ move   Tab/Enter select", len(matches), m.slashIdx, 5, func(i, sel int) string {
			hov := m.hoveredTarget == fmt.Sprintf("stream:slash:%d", i)
			rail, hintSt, _ := selectableRowParts(m.theme, i == sel, hov, m.theme.MetaText)
			return "  " + rail + pick(hov && i != sel, m.theme.HoverBold, m.theme.BadgeInfo).Render(fmt.Sprintf("%-14s", matches[i].Cmd)) + " " + hintSt.Render(truncateStr(matches[i].Hint, max(14, width-22)))
		})
	} else if _, _, _, atMatches := m.activeAtMatches(); len(atMatches) > 0 {
		hit.atStart, hit.atIdx0, hit.atCount = appendPicker("Workspace files (%d/%d)   ↑↓ move   Tab/Enter attach", len(atMatches), m.atIdx, 6, func(i, sel int) string {
			rail, lblSt, _ := selectableRowParts(m.theme, i == sel, m.hoveredTarget == fmt.Sprintf("stream:at:%d", i), m.theme.MetaText)
			return "  " + rail + lblSt.Render("@"+truncateStr(atMatches[i], max(20, width-14)))
		})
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
			hint := pick(i == len(nonInlinePending)-1 && m.composer.Value() == "", m.theme.MetaText.Render("  Backspace to remove"), "")
			rows = append(rows, "  "+chip+removeBtn+hint)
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
		appendBlock("  " + strings.Join(tokens, "  "))
	}
	if activeRuns := m.activeWorkerRuns(); len(activeRuns) > 0 {
		var stepMap map[string]brain.RunStep
		if m.status != nil {
			stepMap = m.status.ActiveRunSteps
		}
		if strip := RenderStreamWorkerStrip(m.theme, activeRuns, stepMap, m.animFrame, width, m.hoveredTarget == "stream:worker-strip", m.now()); strip != "" {
			hit.workerLine = lineOffset
			appendBlock(strip)
		}
	}

	ruleW := max(20, width-1)
	elapsedSince := func(t time.Time) string { return pick(t.IsZero(), "", FormatCompactElapsed(time.Since(t))) }
	switch {
	case m.localCmdRunning:
		elapsed := ""
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].Role == "local_cmd" && !m.items[i].StartedAt.IsZero() {
				elapsed = elapsedSince(m.items[i].StartedAt)
				break
			}
		}
		appendBlock(m.theme.OculusStatusRule(ruleW, m.animFrame, "Running command", elapsed, m.theme.Command, true))
	case m.streaming:
		phase, accent := m.activeStreamPhase(), m.theme.Accent
		if msg := strings.TrimSpace(m.streamStatusMessage); msg != "" {
			phase, accent = msg, m.theme.Warning
		}
		appendBlock(m.theme.OculusStatusRule(ruleW, m.animFrame, phase, elapsedSince(m.streamStart), accent, true))
	case m.uploadingFiles > 0:
		phase := fmt.Sprintf("Uploading %d files", m.uploadingFiles)
		if m.pendingSubmit {
			phase = "Sending once upload finishes"
		} else if len(m.uploadingNames) == 1 || (m.uploadingFiles == 1 && len(m.uploadingNames) > 0) {
			phase = "Uploading " + m.uploadingNames[0]
		}
		appendBlock(m.theme.OculusStatusRule(ruleW, m.animFrame, phase, elapsedSince(m.uploadStart), m.theme.Accent, true))
	default:
		appendBlock(m.composerModeRule(ruleW))
	}
	appendBlock(renderComposerWithGhostAndAttachments(m.composer, m.theme, m.ghostSuffix, width, m.composerMode, m.composerAttachments, m.armedDeleteAttID, m.animFrame))
	if m.composerMode == modeCommand && m.cmdRiskPreview != nil && strings.TrimSpace(m.composer.Value()) != "" {
		if badge := renderRiskBadge(m.theme, m.cmdRiskPreview); badge != "" {
			appendBlock("  " + badge)
		}
	}
	return strings.Join(dock, "\n"), hit
}

func (m Model) composerModeRule(ruleW int) string {
	switch m.composerMode {
	case modeQuestion:
		return m.theme.RuleColored(ruleW, m.theme.Warning)
	case modeCommand:
		return m.theme.RuleColored(ruleW, m.theme.Command)
	default:
		return m.theme.Rule(ruleW)
	}
}

func toggleMapBool[K comparable](mp *map[K]bool, key K, current bool) {
	if *mp == nil {
		*mp = make(map[K]bool)
	}
	(*mp)[key] = !current
}

func (m Model) isItemExpanded(idx int) bool {
	return lookupBoolOverride(m.expandedTools, idx, m.toolsExpanded)
}
func (m *Model) toggleItemExpanded(idx int) {
	toggleMapBool(&m.expandedTools, idx, m.isItemExpanded(idx))
}
func (m Model) isLiveToolExpanded(itemIdx, toolIdx int) bool {
	if v, ok := m.expandedLiveTools[fmt.Sprintf("%d:%d", itemIdx, toolIdx)]; ok {
		return v
	}
	return m.isItemExpanded(itemIdx)
}
func (m Model) isItemThinkingExpanded(idx int) bool {
	if v, ok := m.expandedThinking[idx]; ok {
		return v
	}
	if idx >= 0 && idx < len(m.items) {
		it := m.items[idx]
		if !(it.Streaming && strings.TrimSpace(it.Text) == "" && len(it.ToolTraces) == 0) && strings.TrimSpace(it.Thinking) != "" {
			w, _ := m.dims()
			if len(wrapPlainLines(strings.TrimSpace(it.Thinking), max(20, max(30, w-2)-4))) <= 6 {
				return true
			}
		}
	}
	return m.toolsExpanded
}
func (m *Model) toggleAllToolsExpanded() { m.toolsExpanded = !m.toolsExpanded; m.resetExpandedStates() }

func (m *Model) refreshViewportContent() {
	w, h := m.dims()
	if len(m.items) == 0 {
		vpH := pick(m.viewport.Height > 0, m.viewport.Height, max(12, h-6))
		forgingTitle, forgeReadyN := m.forgeSanctuaryState()
		doc := RenderEmptyCanvasEmblemWithForge(m.theme, max(24, w-2), vpH, m.animFrame, m.project, 0, m.streaming, m.keys, forgingTitle, forgeReadyN)
		m.streamToolLines, m.streamTurnLines, m.streamLinks, m.streamDocLines = nil, nil, nil, strings.Split(doc, "\n")
		m.viewport.SetContent(doc)
		m.viewport.GotoTop()
		return
	}
	liveStats, baseURL := pick(m.streaming, FormatLiveSpeed(m.streamStart, m.streamTTFTMs, m.streamTokSec, m.streamApproxTk), ""), m.baseURL()
	if m.streamCache == nil {
		m.streamCache = newStreamItemCache()
	}
	doc, toolZones, turnLines := RenderStreamDocument(m.theme, m.items, StreamRenderOptions{
		Width: w, DefaultExpanded: m.toolsExpanded, ExpandedTools: m.expandedTools, ExpandedLiveTools: m.expandedLiveTools,
		ExpandedThinking: m.expandedThinking, ExpandedMemories: m.expandedMemories, SpinnerView: OculusArcSpinner(m.animFrame),
		LiveStats: liveStats, Project: m.project, BaseURL: baseURL, PinnedDir: m.pinnedDir, HoveredTarget: m.hoveredTarget,
		Keys: m.keys, Cache: m.streamCache, KittyCache: m.kittyCache, InlineImagesEnabled: m.inlineImagesEnabled,
	})
	m.streamToolLines, m.streamTurnLines = toolZones, turnLines
	m.streamLinks = ExtractRenderedLinks(doc, baseURL, m.pinnedDir)
	if strings.HasPrefix(m.hoveredTarget, "stream:link:") {
		if idx, err := strconv.Atoi(strings.TrimPrefix(m.hoveredTarget, "stream:link:")); err == nil && idx >= 0 && idx < len(m.streamLinks) {
			doc = highlightHoveredLinkLine(doc, m.streamLinks[idx], m.theme)
		}
	}
	m.streamDocLines = strings.Split(doc, "\n")
	m.viewport.SetContent(doc)
	if m.autoScroll {
		m.viewport.GotoBottom()
	}
}

func highlightHoveredLinkLine(doc string, lh LinkHit, theme Theme) string {
	lines := strings.Split(doc, "\n")
	if lh.Line < 0 || lh.Line >= len(lines) {
		return doc
	}
	line := lines[lh.Line]
	lineW := ansi.StringWidth(line)
	c1, c2 := max(0, min(lh.StartCol, lineW)), max(0, min(lh.EndCol, lineW))
	if c2 <= c1 {
		return doc
	}
	lines[lh.Line] = ansi.Cut(line, 0, c1) + theme.HoverUnderline.Render(ansi.Strip(ansi.Cut(line, c1, c2))) + ansi.Cut(line, c2, lineW)
	return strings.Join(lines, "\n")
}

func peekSheetHeight(bodyH int) int { return max(6, min(max(6, bodyH-4), (bodyH*38)/100)) }

func (m Model) extractActiveSelection(w, h int) string {
	if m.selection.View == "stream" {
		return ExtractSelectionText(m.streamDocLines, m.selection)
	}
	bodyH := max(1, h-m.bodyTopY()-lipgloss.Height(m.renderPiFooter(w)))
	switch m.selection.View {
	case "peek":
		if lines := strings.Split(RenderPeekDockedSheet(m.theme, &m.peek, m.project, w, peekSheetHeight(bodyH), m.animFrame), "\n"); len(lines) > 2 {
			return ExtractSelectionText(lines[1:len(lines)-1], m.selection)
		}
	case "forge":
		rendered, _ := RenderForgeView(m.theme, &m, w, bodyH)
		return ExtractSelectionText(strings.Split(rendered, "\n"), m.selection)
	case "inbox":
		return ExtractSelectionText(strings.Split(RenderInboxView(m.theme, &m.inbox, w, bodyH, m.keys), "\n"), m.selection)
	case "projects":
		return ExtractSelectionText(strings.Split(RenderProjectsView(m.theme, &m.projects, m.recentRuns(), w, bodyH, m.keys), "\n"), m.selection)
	}
	return ""
}

func (m Model) openClickedLink(lh LinkHit) (tea.Model, tea.Cmd) {
	m.haptics.TriggerClick()
	switch lh.Kind {
	case "artifact":
		if m.client == nil {
			m.notice = "offline: cannot download artifact"
			return m, nil
		}
		client, artID, hintName := m.client, lh.Target, lh.Label
		if strings.HasPrefix(hintName, "artifact://") || strings.Contains(hintName, "/api/v1/artifacts/") {
			hintName = ""
		}
		m.notice = "downloading artifact"
		return m, withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
			dest := UniqueDownloadDest(defaultIfEmpty(hintName, "artifact-"+artID))
			saved, _, err := client.DownloadArtifact(ctx, artID, dest)
			if err != nil {
				return linkOpenedMsg{filepath.Base(dest), err}
			}
			return linkOpenedMsg{filepath.Base(saved), openLocalTargetFn(saved)}
		})
	case "file", "url":
		lbl := pick(lh.Kind == "file", filepath.Base(lh.Target), truncateStr(lh.Target, 40))
		return m, func() tea.Msg { return linkOpenedMsg{lbl, openLocalTargetFn(lh.Target)} }
	}
	return m, nil
}

func (m Model) renderBaseView(w, h int) string {
	topBar, footer := m.renderHeader(w), m.renderPiFooter(w)
	bodyH := max(1, h-lipgloss.Height(topBar)-lipgloss.Height(footer))
	clampBody := func(s string) string { return m.theme.TextStyle.Width(w).Height(bodyH).MaxHeight(bodyH).Render(s) }
	highlight := func(s, view string, offset int) string {
		if m.selection.IsNonEmpty() && m.selection.View == view {
			return ApplySelectionHighlight(s, offset, m.selection, m.theme.Light)
		}
		return s
	}

	renderVP := func(vpH int) (string, int) {
		vp := m.viewport
		vp.Height = max(3, vpH)
		if m.autoScroll {
			vp.GotoBottom()
		}
		return vp.View(), vp.YOffset
	}
	var body string
	switch {
	case m.peek.Open:
		peekH := peekSheetHeight(bodyH)
		vpView, _ := renderVP(bodyH - peekH - 1)
		body = vpView + "\n\n" + highlight(RenderPeekDockedSheet(m.theme, &m.peek, m.project, w, peekH, m.animFrame), "peek", max(0, m.peek.Scroll-1))
	case m.activeTab == TabForge:
		rendered, _ := RenderForgeView(m.theme, &m, w, bodyH)
		body = highlight(rendered, "forge", 0)
	case m.activeTab == TabInbox:
		body = highlight(RenderInboxViewWithHover(m.theme, &m.inbox, w, bodyH, m.hoveredTarget, m.keys), "inbox", 0)
	case m.activeTab == TabProjects:
		body = highlight(RenderProjectsView(m.theme, &m.projects, m.recentRuns(), w, bodyH, m.keys), "projects", 0)
	default:
		bottomDock, _ := m.streamBottomDockLayout(w)
		vpView, yOff := renderVP(bodyH - lipgloss.Height(bottomDock))
		body = highlight(vpView, "stream", yOff) + "\n" + bottomDock
	}
	return lipgloss.JoinVertical(lipgloss.Left, topBar, clampBody(body), footer)
}

func (m Model) View() string {
	w, h := m.dims()
	if m.bootSplashActive {
		progress := 1.0
		if holdMs := m.uiCfg.EffectiveBootSplashMs(); holdMs > 0 {
			progress = max(0.0, min(1.0, (m.now().Sub(m.bootSplashStart).Seconds()*1000.0)/float64(holdMs)))
		}
		statusLine := "Ready"
		if m.status == nil {
			host := defaultIfEmpty(m.baseURL(), "cluster")
			if u, err := url.Parse(host); err == nil && u.Host != "" {
				host = u.Host
			}
			statusLine = "Connecting to " + host
		}
		return RenderBootSplashScreen(m.theme, w, h, m.animFrame, progress, statusLine)
	}
	if m.sanctuaryActive {
		workerLine := ""
		if active := m.activeWorkerRuns(); len(active) > 0 {
			var step *brain.RunStep
			if m.status != nil {
				if st, ok := m.status.ActiveRunSteps[active[0].ID]; ok {
					step = &st
				}
			}
			workerLine = ChevronPulse(m.animFrame) + " " + formatWorkerSummaryLine(active[0], step, m.now())
		}
		forgingTitle, forgeReadyN := m.forgeSanctuaryState()
		return RenderSanctuaryScreenWithForge(m.theme, w, h, m.animFrame, workerLine, 0, forgingTitle, forgeReadyN)
	}
	base := m.renderBaseView(w, h)
	var modal string
	switch {
	case m.workers.Open:
		modal, _ = RenderWorkersBox(m.theme, &m.workers, m.animFrame, w, h, m.hoveredTarget, m.now())
	case m.palette.Open:
		modal = RenderPaletteBox(m.theme, &m.palette, w, h, m.hoveredTarget)
	case m.shortcutsOpen:
		modal, _ = RenderShortcutsBox(m.theme, m.keys, m.configPath, w, h, m.shortcutsScroll)
	case m.usageOpen:
		modal, _ = m.renderUsageBox(w, h)
	default:
		return base
	}
	return CompositeOverlay(base, modal, w, h, m.theme.Light)
}

func (m Model) hasActiveRuns() bool {
	return len(m.activeWorkerRuns()) > 0 || (m.status != nil && m.status.ActiveRuns > 0)
}
func (m Model) inboxWaitingCount() int {
	n := len(m.inbox.Cards)
	if m.status != nil && m.status.InboxOpenCount > n {
		return m.status.InboxOpenCount
	}
	return n
}
func (m Model) emptyCanvasVisible() bool {
	return m.activeTab == TabStream && len(m.items) == 0 && !m.palette.Open && !m.usageOpen && !m.shortcutsOpen && !m.peek.Open && !m.workers.Open && !m.bootSplashActive && !m.sanctuaryActive
}
func (m *Model) trackBgFetch(cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	m.bgFetching++
	if m.bgFetching == 1 && !m.streaming && !m.localCmdRunning && !m.peek.Streaming {
		return batchNonNil(cmd, m.ensureAnimTick())
	}
	return cmd
}

func (m Model) renderTopBar(width int) string {
	left, right, _ := m.topBarLayout(width)
	ruleW := max(20, width-1)
	rule := pick(m.bgFetching > 0 || m.refreshingQ, m.theme.ShimmerRule(ruleW, m.animFrame, m.theme.Accent), m.theme.Rule(ruleW))
	return spreadLine(left, right, width-1, 1) + "\n" + rule
}

func (m Model) renderNowRunningBar(width int) string {
	if m.status == nil || m.status.ActiveRuns <= 0 {
		return ""
	}
	active := m.firstActiveRun()
	if active == nil {
		return ""
	}
	phase, model := m.activeRunStep(active)
	left := m.theme.RenderMicroBeam(m.animFrame, m.theme.Accent, true) + " " + m.theme.BadgeInfo.Render("Now running") + " " +
		m.theme.AsstLabel.Render(active.ProjectID) + " " + m.theme.MetaText.Render(fmt.Sprintf("[%s  %s  %s]", phase, model, time.Since(active.StartedAt).Round(time.Second)))
	right := m.theme.MetaText.Render(fmt.Sprintf("/steps %s   /steer <msg>", truncateStr(active.ID, 10)))
	if lipgloss.Width(left)+lipgloss.Width(right)+2 > width {
		return left
	}
	return spreadLine(left, right, width-1, 1)
}

func (m Model) renderPiFooter(width int) string {
	innerW, scopeName, scopeBranch := max(24, width-2), m.project, ""
	if m.project != "" {
		if m.projects.Detail != nil && m.projects.Detail.Project.ID == m.project {
			scopeBranch = m.projects.Detail.Project.DefaultBranch
		}
	} else if m.pinnedDir != "" {
		scopeBranch = DetectLocalGitBranch(m.pinnedDir)
	}
	_, waitingN := m.forgeCounts()
	runsN := 0
	if m.status != nil {
		runsN = m.status.ActiveRuns
	}
	var right1Parts []string
	if m.exitArmed && m.exitHint != "" {
		right1Parts = append(right1Parts, m.theme.BadgeWarn.Render(m.exitHint))
	} else {
		if waitingN > 0 {
			right1Parts = append(right1Parts, m.theme.AmberPill.Render(fmt.Sprintf("%d waiting", waitingN)))
		}
		if runsN > 0 {
			right1Parts = append(right1Parts, m.theme.CyanPill.Render(fmt.Sprintf("%d running", runsN)))
		}
	}
	connDot := pick(m.status != nil, m.theme.MemoryLine.Render("●"), m.theme.MetaText.Render("○"))
	brainLabel := connDot + " " + m.theme.MetaText.Render(pick(m.project != "", "brain "+m.project, "brain"))
	if m.activeTab == TabStream && m.ghostSuffix != "" && !m.exitArmed {
		brainLabel = m.theme.KeyCap.Render("Tab") + " " + m.theme.MetaText.Render("word") + "  " +
			m.theme.KeyCap.Render("→") + " " + m.theme.MetaText.Render("all") + "  " + m.theme.KeyCap.Render("Esc")
	}
	right1Full, right1Compact := strings.Join(append(slices.Clone(right1Parts), brainLabel), "  "), strings.Join(right1Parts, "  ")

	extraParts := appendNonEmpty(nil,
		pick(ShortenLocalPath(m.pinnedDir) != "", "local: "+ShortenLocalPath(m.pinnedDir), ""),
		pick(scopeBranch != "", "⎇ "+scopeBranch, ""))
	leftSegments := appendNonEmpty(nil,
		pick(scopeName != "", m.theme.ScopePillMounted.Render(scopeName), ""),
		pick(len(extraParts) > 0, m.theme.MetaText.Render(strings.Join(extraParts, "  ")), ""))
	if len(leftSegments) == 0 {
		leftSegments = []string{m.theme.MetaText.Render("cluster")}
	}
	line1Left, right1 := strings.Join(leftSegments, "  "), right1Full
	if lipgloss.Width(line1Left)+lipgloss.Width(right1)+2 > innerW {
		right1 = right1Compact
	}
	if lipgloss.Width(line1Left)+lipgloss.Width(right1)+2 > innerW {
		maxLeft := max(10, innerW-lipgloss.Width(right1)-2)
		if scopeName != "" {
			line1Left = m.theme.ScopePillMounted.Render(truncateStr(scopeName, maxLeft))
		} else if len(extraParts) > 0 {
			line1Left = m.theme.MetaText.Render(truncateStr(strings.Join(extraParts, "  "), maxLeft))
		}
	}
	line1 := spreadLine(line1Left, right1, innerW, 1)

	modelLabel, tier := "connecting", ""
	var matchedTank *EnrichedTank
	var matchedQuota *usage.PlanQuota
	if m.status != nil {
		modelLabel = shortName(m.status.ForegroundModel)
		if i := slices.IndexFunc(m.status.Tanks, func(t EnrichedTank) bool { return t.LogicalModel == m.status.ForegroundModel }); i >= 0 {
			matchedTank, tier = &m.status.Tanks[i], m.status.Tanks[i].CostTier
			if matchedTank.Pool != "" {
				if qi := slices.IndexFunc(m.status.Quotas, func(q usage.PlanQuota) bool { return q.Pool == matchedTank.Pool }); qi >= 0 {
					matchedQuota = &m.status.Quotas[qi]
				}
			}
		}
	}
	showQuota, quotaUsedPct, quotaWinLbl, quotaReset := false, 0.0, "5h", ""
	if matchedTank != nil && matchedTank.Pool != "" {
		showQuota, quotaUsedPct, quotaReset = true, 100-matchedTank.RemainingPct, FormatCountdown(matchedTank.ResetAt)
		if len(matchedTank.Windows) > 0 && matchedTank.Windows[0].Label != "" {
			quotaWinLbl = matchedTank.Windows[0].Label
		}
		if matchedQuota != nil && (matchedQuota.Status == usage.StatusUnconfigured ||
			(matchedQuota.LastOKAt != nil && time.Since(*matchedQuota.LastOKAt) > 30*time.Minute) ||
			(matchedQuota.Stale && matchedQuota.LastOKAt == nil)) {
			showQuota = false
		}
	}
	speedStr := ""
	if m.streaming {
		speedStr = FormatLiveSpeed(m.streamStart, m.streamTTFTMs, m.streamTokSec, m.streamApproxTk)
	} else if saneTok := SanitizeTokPerSec(m.lastTokSec); saneTok > 0 {
		speedStr = fmt.Sprintf("%.1f t/s  %.2fs", saneTok, float64(m.lastTTFTMs)/1000.0)
	}
	ctxTokens := 0
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].InputTokens > 0 {
			ctxTokens = m.items[i].InputTokens
			break
		}
	}
	if ctxTokens == 0 && m.projects.Detail != nil && m.projects.Detail.CompiledContext != nil {
		ctxTokens = m.projects.Detail.CompiledContext.TokenCount
	}
	ctxPct := min(100.0, (float64(ctxTokens)/128000.0)*100.0)
	buildLine2 := func(gaugeCells int, showCtx, showReset bool) (string, string) {
		mPart := m.theme.AsstLabel.Render(modelLabel) + pick(tier != "", "  "+m.theme.MetaText.Render(tier), "")
		if showQuota {
			mPart += fmt.Sprintf("  %s %s %.0f%%", m.theme.MetaText.Render(quotaWinLbl), m.theme.RenderSegmentedGauge(quotaUsedPct, gaugeCells), 100-quotaUsedPct) +
				pick(showReset && quotaReset != "", m.theme.MetaText.Render("  "+quotaReset), "")
		}
		var rParts []string
		if speedStr != "" {
			rParts = append(rParts, m.theme.MetaText.Render(speedStr))
		}
		if showCtx {
			rParts = append(rParts, pick(width >= 76,
				m.theme.MetaText.Render("ctx ")+m.theme.RenderContextMeter(ctxPct)+m.theme.MetaText.Render(fmt.Sprintf(" %.0f%%", ctxPct)),
				m.theme.MetaText.Render(fmt.Sprintf("ctx %.0f%%", ctxPct))))
		}
		return mPart, strings.Join(rParts, "  ")
	}
	l2, r2 := buildLine2(8, true, true)
	for _, cfg := range [][2]int{{6, 1}, {4, 0}} {
		if lipgloss.Width(l2)+lipgloss.Width(r2)+2 > innerW {
			l2, r2 = buildLine2(cfg[0], cfg[1] == 1, false)
		}
	}
	if lipgloss.Width(l2)+lipgloss.Width(r2)+2 > innerW {
		r2 = ""
	}
	line2 := spreadLine(l2, r2, innerW, 1)
	footerRule := pick(m.activeTab == TabStream, m.composerModeRule(max(20, width)), m.theme.Rule(max(20, width)))
	return footerRule + "\n" + m.theme.FooterStyle.Render(line1+"\n"+line2)
}

// HitZone represents a deterministic clickable rectangle [X1, X2) x [Y1, Y2).
type HitZone struct {
	ID             string
	X1, Y1, X2, Y2 int
}

func (z HitZone) Contains(x, y int) bool { return x >= z.X1 && x < z.X2 && y >= z.Y1 && y < z.Y2 }

type topBarTrigger struct{ ID, Cap, Label string }

func displayKey(k string) string    { return config.FormatKeyDisplay(k) }
func compactKeyCap(k string) string { return compactKeyCapForOS(k, runtime.GOOS) }

func compactKeyCapForOS(k, goos string) string {
	disp := displayKey(k)
	switch {
	case disp == "Shift+Tab":
		return "⇧Tab"
	case strings.HasPrefix(disp, "Ctrl+"):
		return "^" + strings.TrimPrefix(disp, "Ctrl+")
	case strings.HasPrefix(disp, "Alt+") && goos == "darwin":
		return "⌥" + strings.TrimPrefix(disp, "Alt+")
	default:
		return disp
	}
}

func (m Model) dims() (int, int) {
	return pick(m.width > 0, m.width, 80), pick(m.height > 0, m.height, 24)
}

func (m *Model) closeAllOverlays() {
	m.palette.Open, m.usageOpen, m.shortcutsOpen, m.workers.Open = false, false, false, false
}

func (m *Model) openOverlay(kind string) {
	m.closeAllOverlays()
	switch kind {
	case "picker":
		m.palette.Open, m.palette.Query, m.palette.Cursor = true, "", 0
		m.refreshPaletteItems()
	case "usage":
		m.usageOpen, m.usageScroll = true, 0
	case "keys":
		m.shortcutsOpen, m.shortcutsScroll = true, 0
	}
}

func (m *Model) scrollOverlay(cur *int, delta, maxS, dir int) {
	prev := *cur
	*cur = max(0, min(maxS, *cur+delta))
	if *cur != prev {
		m.haptics.TriggerOverlayScroll(dir, *cur == 0 || *cur == maxS)
	}
}

func (m *Model) scrollUnbounded(cur *int, delta, dir int) {
	prev := *cur
	*cur = max(0, *cur+delta)
	if *cur != prev {
		m.haptics.TriggerScrollWheel(dir, dir < 0 && *cur == 0, false)
	}
}

func (m *Model) stepListCursor(cur *int, dir, count int) bool {
	if count <= 0 {
		return false
	}
	prev := *cur
	*cur = max(0, min(count-1, *cur+dir))
	if *cur == prev {
		return false
	}
	m.haptics.TriggerOverlayScroll(dir, *cur == 0 || *cur == count-1)
	return true
}

func (m *Model) scrollViewportWheel(msg tea.MouseMsg, dir int) tea.Cmd {
	prevOffset := m.viewport.YOffset
	var cmd tea.Cmd
	m.viewport, cmd = m.viewport.Update(msg)
	nextOffset := m.viewport.YOffset
	m.autoScroll = m.viewport.AtBottom()
	if nextOffset != prevOffset {
		landedEdge := nextOffset == 0 || m.viewport.AtBottom()
		m.haptics.TriggerScrollWheel(dir, landedEdge, !landedEdge && crossedTurnBoundary(m.streamTurnLines, prevOffset, nextOffset))
	}
	return cmd
}

func (m *Model) startDragSelection(view string, row, col int) {
	col = max(0, col)
	m.selection = TextSelection{Active: true, Dragging: true, View: view, AnchorRow: row, AnchorCol: col, EndRow: row, EndCol: col}
}

func (m Model) topBarLayout(width int) (left, right string, zones []HitZone) {
	width = pick(width > 0, width, 80)
	forgingN, forgeAttentionN := m.forgeCounts()
	kb := m.keys.Merge()
	phiMark := m.theme.LuminousBold.Render(BrandGlyph)
	brand := pick(width < 72, phiMark, phiMark+" "+m.theme.AsstLabel.Render("Pantheon"))
	brandDiv := pick(width < 72, " "+m.theme.Divider.Render("│")+" ", "  "+m.theme.Divider.Render("│")+"  ")
	tabSep := pick(width < 80, "  ", "   ")
	cursorX := lipgloss.Width(brand) + lipgloss.Width(brandDiv)
	var pills []string
	for i, tb := range []struct {
		id      string
		tab     ViewTab
		label   string
		forging int
		badge   int
	}{
		{"tab:stream", TabStream, "Stream", 0, 0},
		{"tab:forge", TabForge, "Forge", forgingN, forgeAttentionN},
	} {
		hov, act := m.hoveredTarget == tb.id, m.activeTab == tb.tab
		st := pick(act, pick(hov, m.theme.HoverUnderline, m.theme.ActiveTabStyle), pick(hov, m.theme.HoverBold, m.theme.MetaText))
		rendered := st.Render(tb.label)
		if tb.forging > 0 {
			rendered += " " + m.theme.BadgeInfo.Render(ChevronPulse(m.animFrame))
		}
		if tb.badge > 0 {
			rendered += " " + m.theme.AmberPill.Render(fmt.Sprintf("%d", tb.badge))
		}
		w := lipgloss.Width(rendered)
		zones, pills = append(zones, HitZone{tb.id, cursorX, 0, cursorX + w, 1}), append(pills, rendered)
		cursorX += w + pick(i == 0, len(tabSep), 0)
	}
	left = brand + brandDiv + strings.Join(pills, tabSep)

	compact, activeRunsN := width < 92, len(m.activeWorkerRuns())
	if activeRunsN == 0 && m.status != nil && m.status.ActiveRuns > 0 {
		activeRunsN = m.status.ActiveRuns
	}
	if activeRunsN == 0 && forgingN > 0 {
		activeRunsN = forgingN
	}
	var triggers []topBarTrigger
	if activeRunsN > 0 {
		triggers = append(triggers, topBarTrigger{"util:workers", ChevronPulse(m.animFrame), fmt.Sprintf("%d active", activeRunsN)})
	}
	triggers = append(triggers,
		topBarTrigger{"util:picker", compactKeyCap(kb.Palette), "Picker"},
		topBarTrigger{"util:usage", compactKeyCap(kb.Usage), "Quotas"},
		topBarTrigger{"util:keys", compactKeyCap(kb.Shortcuts), "Keys"},
	)
	sep, rParts, rWidths := pick(compact, "  ", "   "), make([]string, len(triggers)), make([]int, len(triggers))
	for i, tr := range triggers {
		hov := m.hoveredTarget == tr.ID
		var r string
		switch {
		case tr.ID == "util:workers":
			r = pick(hov, m.theme.HoverBold.Render(tr.Cap+" "+tr.Label), m.theme.BadgeInfo.Render(tr.Cap)+" "+m.theme.CyanPill.Render(tr.Label))
		case compact:
			r = pick(hov, m.theme.HoverBold, m.theme.KeyCap).Render(tr.Cap)
		default:
			r = pick(hov, m.theme.HoverBold, m.theme.KeyCap).Render(tr.Cap) + " " + pick(hov, m.theme.HoverBold, m.theme.MetaText).Render(tr.Label)
		}
		rParts[i], rWidths[i] = r, lipgloss.Width(r)
	}
	rightTriggers, prefixNotice := strings.Join(rParts, sep), ""
	noticeText := strings.TrimSpace(m.notice)
	if noticeText == "" && m.activeTab == TabForge && strings.TrimSpace(m.forgeActionPending) != "" {
		noticeText = ChevronPulse(m.animFrame) + " " + strings.TrimSpace(m.forgeActionPending)
	}
	if noticeText != "" {
		if nMax := min(48, width-lipgloss.Width(left)-lipgloss.Width(rightTriggers)-10); nMax >= 12 {
			prefixNotice = m.theme.BadgeInfo.Render(clampPlainText(noticeText, nMax)) + "   "
		}
	}
	right = prefixNotice + rightTriggers
	rx := lipgloss.Width(left) + max(1, width-lipgloss.Width(left)-lipgloss.Width(right)-1) + lipgloss.Width(prefixNotice)
	for i, tr := range triggers {
		zones = append(zones, HitZone{tr.ID, rx, 0, rx + rWidths[i], 1})
		rx += rWidths[i] + len(sep)
	}
	return left, right, zones
}

func (m Model) bodyTopY() int {
	w, _ := m.dims()
	return pick(m.activeTab != TabStream && m.renderNowRunningBar(w) != "", 3, 2)
}

func (m Model) paletteRowAt(x, y, w, h int) (idx int, insideBox bool) {
	boxW, boxH, startX, startY, startIdx, endIdx := paletteLayout(&m.palette, w, h)
	if x < startX || x >= startX+boxW || y < startY || y >= startY+boxH {
		return -1, false
	}
	if rowY := y - (startY + 5); rowY >= 0 && startIdx+rowY < endIdx && startIdx+rowY < len(m.palette.Filtered()) {
		return startIdx + rowY, true
	}
	return -1, true
}

func (m Model) streamDockTargetAt(y, vpEndY int, hit streamDockHitMap) (kind string, idx int) {
	switch {
	case hit.jumpLine >= 0 && y == vpEndY+hit.jumpLine:
		return "jump-bottom", -1
	case hit.slashStart >= 0 && y >= vpEndY+hit.slashStart && y < vpEndY+hit.slashStart+hit.slashCount:
		return "slash", hit.slashIdx0 + (y - (vpEndY + hit.slashStart))
	case hit.atStart >= 0 && y >= vpEndY+hit.atStart && y < vpEndY+hit.atStart+hit.atCount:
		return "at", hit.atIdx0 + (y - (vpEndY + hit.atStart))
	case hit.attachStart >= 0 && y >= vpEndY+hit.attachStart && y < vpEndY+hit.attachStart+hit.attachCount:
		return "attach", y - (vpEndY + hit.attachStart)
	case hit.workerLine >= 0 && y == vpEndY+hit.workerLine:
		return "worker-strip", -1
	default:
		return "", -1
	}
}

func (m Model) inboxTargetAt(x, y, topY, w, h int) (kind string, idx int, pillID string, art *brain.Artifact, g splitPaneGeo) {
	bodyH := max(1, h-topY-lipgloss.Height(m.renderPiFooter(w)))
	g = computeSplitPane(len(m.inbox.Cards), m.inbox.Cursor, topY, w, bodyH, m.inbox.StatusNote != "", 96, 0, 38, 2)
	if x < g.clickListW && y >= g.listStartY && y < g.listStartY+g.vis {
		if i := g.start + (y - g.listStartY); i >= 0 && i < len(m.inbox.Cards) {
			return "card", i, "", nil, g
		}
	}
	card := m.inbox.Cards[clampSlashIdx(m.inbox.Cursor, len(m.inbox.Cards))]
	actionRowY := g.detailStartY + 2
	if y == actionRowY && x >= g.detailX {
		px := g.detailX + 2
		for _, p := range buildInboxActionPills(m.theme, m.keys, card) {
			if x >= px && x < px+p.Width {
				return "pill", -1, p.ID, nil, g
			}
			px += p.Width + 2
		}
	}
	if x >= g.detailX && y > actionRowY {
		_, meta := renderInboxCardDetailWithMeta(m.theme, &m.inbox, m.keys, card, g.detailW, g.detailH, "")
		if meta.artifactRowStart >= 0 {
			if artIdx := y - (g.detailStartY + meta.artifactRowStart); artIdx >= 0 && artIdx < len(meta.artifacts) {
				a := meta.artifacts[artIdx]
				return "artifact", artIdx, "", &a, g
			}
		}
	}
	return "", -1, "", nil, g
}

func (m Model) handleMouseMsg(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	w, h := m.dims()
	if msg.Action == tea.MouseActionMotion && m.selection.Dragging {
		topY := m.bodyTopY()
		switch m.selection.View {
		case "stream":
			m.selection.EndRow = m.viewport.YOffset + max(0, msg.Y-topY)
		case "peek":
			m.selection.EndRow = m.peek.Scroll + max(0, msg.Y-(m.peekTopY(h)+1))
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
				return m, tea.Batch(CopyTextDual(m.statusReporter, extracted), tickSeqAfter("sel_flash", m.selection.FlashSeq, 180*time.Millisecond), m.setNotice(formatCopiedNotice(extracted), 2*time.Second))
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
	for _, ov := range []struct {
		open   *bool
		cursor *int
		rowAt  func(int, int, int, int) (int, bool)
		onPick func(Model) (tea.Model, tea.Cmd)
	}{
		{&m.workers.Open, &m.workers.Cursor, m.workerRowAt, Model.selectWorkerCursor},
		{&m.palette.Open, &m.palette.Cursor, m.paletteRowAt, Model.executePaletteSelection},
	} {
		if *ov.open {
			if idx, inside := ov.rowAt(msg.X, msg.Y, w, h); !inside {
				*ov.open = false
			} else if idx >= 0 {
				*ov.cursor = idx
				m.haptics.TriggerClick()
				return ov.onPick(m)
			}
			return m, nil
		}
	}
	switch {
	case m.shortcutsOpen || m.usageOpen:
		m.shortcutsOpen, m.usageOpen = false, false
		return m, nil
	case m.peek.Open:
		if peekY := m.peekTopY(h); msg.Y >= peekY+1 && msg.Y < h-2 {
			m.startDragSelection("peek", m.peek.Scroll+(msg.Y-(peekY+1)), msg.X)
		}
		return m, nil
	case msg.Y == 0:
		_, _, zones := m.topBarLayout(w)
		for _, z := range zones {
			if z.Contains(msg.X, msg.Y) {
				m.haptics.TriggerClick()
				switch z.ID {
				case "tab:stream":
					return m.switchTab(TabStream, false)
				case "tab:forge":
					return m.switchTab(TabForge, false)
				case "util:workers":
					return m.openWorkersOverlay("")
				case "util:picker", "util:usage", "util:keys":
					m.openOverlay(strings.TrimPrefix(z.ID, "util:"))
				}
				return m, nil
			}
		}
		return m, nil
	case msg.Y >= h-2:
		m.haptics.TriggerClick()
		m.openOverlay(pick(msg.X < w/2, "usage", "keys"))
		return m, nil
	}
	topY := m.bodyTopY()
	switch m.activeTab {
	case TabStream:
		return m.handleStreamClick(msg.X, msg.Y, topY)
	case TabForge:
		return m.handleForgeClick(msg.X, msg.Y, topY, w, h)
	case TabInbox:
		return m.handleInboxClick(msg.X, msg.Y, topY, w, h)
	case TabProjects:
		return m.handleProjectsClick(msg.X, msg.Y, topY, w, h)
	}
	return m, nil
}

func (m Model) handleWheelScroll(msg tea.MouseMsg, dir, w, h int) (tea.Model, tea.Cmd) {
	switch {
	case m.workers.Open:
		g := computeWorkersGeometry(&m.workers, w, h)
		if g.split && msg.X-(g.startX+3) >= 0 && msg.X-(g.startX+3) < g.leftW {
			if m.pickerWheelAllowed() && m.stepListCursor(&m.workers.Cursor, dir, len(m.workers.Runs)) {
				return m.selectWorkerCursor()
			}
			return m, nil
		}
		_, maxS := RenderWorkersBox(m.theme, &m.workers, m.animFrame, w, h, m.hoveredTarget, m.now())
		m.scrollOverlay(&m.workers.StepScroll, dir*3, maxS, dir)
	case m.palette.Open:
		if m.pickerWheelAllowed() {
			m.stepListCursor(&m.palette.Cursor, dir, len(m.palette.Filtered()))
		}
	case m.usageOpen:
		_, maxS := m.renderUsageBox(w, h)
		m.scrollOverlay(&m.usageScroll, dir*3, maxS, dir)
	case m.shortcutsOpen:
		_, maxS := RenderShortcutsBox(m.theme, m.keys, m.configPath, w, h, m.shortcutsScroll)
		m.scrollOverlay(&m.shortcutsScroll, dir*3, maxS, dir)
	case m.peek.Open:
		if msg.Y < m.peekTopY(h) {
			return m, m.scrollViewportWheel(msg, dir)
		}
		m.scrollUnbounded(&m.peek.Scroll, dir*3, dir)
	case m.activeTab == TabForge && len(m.forgeChanges) > 0:
		topY := m.bodyTopY()
		bodyH := max(1, h-topY-lipgloss.Height(m.renderPiFooter(w)))
		g := computeForgeGeo(len(m.forgeChanges), m.forgeIdx, topY, w, bodyH, false)
		if g.split && msg.X < g.clickListW {
			if m.pickerWheelAllowed() && m.stepListCursor(&m.forgeIdx, dir, len(m.forgeChanges)) {
				m.forgeScroll = 0
				if !m.forgeXRayMode {
					m.forgeTab = forgeTabAuto
				}
				return m, m.maybePrefetchForgeDetails()
			}
			return m, nil
		}
		_, meta := RenderForgeView(m.theme, &m, w, bodyH)
		m.scrollOverlay(&m.forgeScroll, dir*3, meta.maxScroll, dir)
	case m.activeTab == TabInbox && m.inbox.Inspecting != nil:
		m.scrollUnbounded(&m.inbox.InspectScroll, dir*3, dir)
	case m.activeTab == TabStream:
		var pickerCur *int
		var pickerLen int
		if matches := MatchingSlashCommands(m.composer.Value()); len(matches) > 0 {
			pickerCur, pickerLen = &m.slashIdx, len(matches)
		} else if _, _, _, matches := m.activeAtMatches(); len(matches) > 0 {
			pickerCur, pickerLen = &m.atIdx, len(matches)
		}
		if pickerCur != nil {
			if m.pickerWheelAllowed() {
				m.stepListCursor(pickerCur, dir, pickerLen)
			}
			return m, nil
		}
		return m, m.scrollViewportWheel(msg, dir)
	}
	return m, nil
}

func (m Model) handleStreamClick(x, y, topY int) (tea.Model, tea.Cmd) {
	w, h := m.dims()
	vpEndY, hit := m.streamViewportEndY(topY, w, h)
	if y >= topY && y < vpEndY {
		docLine := m.viewport.YOffset + (y - topY)
		for _, rng := range m.streamToolLines {
			if docLine >= rng.Start && docLine < rng.End {
				switch rng.Kind {
				case "live_tool":
					toggleMapBool(&m.expandedLiveTools, fmt.Sprintf("%d:%d", rng.ItemIdx, rng.ToolIdx), m.isLiveToolExpanded(rng.ItemIdx, rng.ToolIdx))
				case "thinking":
					toggleMapBool(&m.expandedThinking, rng.ItemIdx, m.isItemThinkingExpanded(rng.ItemIdx))
				case "memories":
					toggleMapBool(&m.expandedMemories, rng.ItemIdx, lookupBoolOverride(m.expandedMemories, rng.ItemIdx, m.toolsExpanded))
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
	case "jump-bottom":
		m.haptics.TriggerClick()
		m.viewport.GotoBottom()
		m.autoScroll = true
	case "slash":
		if matches := MatchingSlashCommands(m.composer.Value()); idx >= 0 && idx < len(matches) {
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
	case "worker-strip":
		m.haptics.TriggerClick()
		focusID := ""
		if active := m.activeWorkerRuns(); len(active) > 0 {
			focusID = active[0].ID
		}
		return m.openWorkersOverlay(focusID)
	default:
		if y >= vpEndY {
			m.composer.Focus()
		}
	}
	return m, nil
}

func (m Model) handleInboxClick(x, y, topY, w, h int) (tea.Model, tea.Cmd) {
	if m.inbox.Inspecting != nil {
		if y == topY+1 {
			tabs, _ := inspectorTabs(m.inbox.Inspecting)
			cx := 0
			for i, name := range tabs {
				tw := lipgloss.Width(pick(i == m.inbox.InspectTab, m.theme.TabActive, m.theme.TabInactive).Render(name))
				if x >= cx && x < cx+tw {
					m.inbox.InspectTab, m.inbox.InspectScroll = i, 0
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
	kind, idx, pillID, art, g := m.inboxTargetAt(x, y, topY, w, h)
	switch kind {
	case "card":
		m.inbox.Cursor = idx
		return m, m.maybePrefetchInboxArtifact()
	case "pill":
		m.haptics.TriggerClick()
		return m.triggerInboxAction(pillID)
	case "artifact":
		m.haptics.TriggerClick()
		m.inbox.StatusNote = "Pulling " + art.Filename
		return m, m.cmdPullArtifactsToCwd([]brain.Artifact{*art}, "inbox")
	}
	if x >= g.detailX && y >= g.detailStartY {
		m.startDragSelection("inbox", max(0, y-topY), x)
	}
	return m, nil
}

func (m Model) handleProjectsClick(x, y, topY, w, h int) (tea.Model, tea.Cmd) {
	if len(m.projects.Projects) == 0 {
		return m, nil
	}
	bodyH := max(1, h-topY-lipgloss.Height(m.renderPiFooter(w)))
	g := computeSplitPane(len(m.projects.Projects), m.projects.Cursor, topY, w, bodyH, m.projects.StatusNote != "", 76, 20, 32, 3)
	if x < g.clickListW && y >= g.listStartY && y < g.listStartY+g.vis {
		if idx := g.start + (y - g.listStartY); idx >= 0 && idx < len(m.projects.Projects) {
			m.projects.Cursor, m.projects.SelectedRunID = idx, ""
			return m, m.cmdFetchProjectDetail(m.projects.Projects[idx].ID)
		}
	}
	if x >= g.detailX && y >= g.detailStartY {
		_, meta := renderProjectDetail(m.theme, &m.projects, m.recentRuns(), g.detailW, g.detailH)
		if runRowIdx := y - (g.detailStartY + meta.runsStartRow); runRowIdx >= 0 && runRowIdx < len(meta.visibleRuns) {
			run := meta.visibleRuns[runRowIdx]
			m.projects.SelectedRunID, m.projects.StatusNote = run.ID, "Inspecting Step Rail"
			return m, withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
				if m.client == nil {
					return runStepsMsg{runID: run.ID}
				}
				steps, _, err := m.client.FetchRunSteps(ctx, run.ID)
				return runStepsMsg{run.ID, steps, err}
			})
		}
		m.startDragSelection("projects", max(0, y-topY), x)
	}
	return m, nil
}

// RenderShortcutsBox renders the framed Monolithic Basalt Shortcuts modal box.
func RenderShortcutsBox(theme Theme, kb config.KeyMap, configPath string, width, height, scroll int) (string, int) {
	boxW := min(max(32, width-4), 96)
	innerW := max(22, boxW-6)
	headerLines := []string{
		modalHeader(theme, "Shortcuts", theme.MetaText.Render("↑↓ scroll   Esc"), innerW, 1),
		theme.MetaText.Render(truncateStr("Config: "+defaultIfEmpty(configPath, "~/.config/pantheon/config.toml"), innerW)),
		theme.Rule(innerW),
	}
	var bodyLines []string
	lastCat := ""
	for _, sp := range kb.Merge().AllActions() {
		if sp.Category != lastCat {
			if lastCat != "" {
				bodyLines = append(bodyLines, "")
			}
			bodyLines, lastCat = append(bodyLines, theme.ToolHeader.Render(sp.Category)), sp.Category
		}
		keyStr := displayKey(sp.Key)
		bodyLines = append(bodyLines, pick(innerW < 58,
			theme.BadgeInfo.Render(fmt.Sprintf(" %-10s", truncateStr(keyStr, 10)))+" "+theme.TextStyle.Render(truncateStr(sp.Label, max(10, innerW-13))),
			theme.BadgeInfo.Render(fmt.Sprintf("  %-14s", keyStr))+" "+theme.MetaText.Render(fmt.Sprintf("%-14s", sp.Action))+" "+
				theme.TextStyle.Render(truncateStr(sp.Label, max(12, innerW-34)))+pick(sp.Customized, " "+theme.BadgeWarn.Render("custom"), "")))
	}
	footerLines := []string{
		theme.Rule(innerW),
		theme.MetaText.Render(truncateStr("Ghost: Tab word   → accept all   Esc dismiss   /suggest on|off", innerW)),
		theme.MetaText.Render(truncateStr("Drag text to copy   ⇧Tab switch views   Shift+Enter newline", innerW)),
	}
	return renderScrollableModalBox(theme, boxW, height, headerLines, bodyLines, footerLines, scroll)
}
