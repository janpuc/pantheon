package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/config"
)

func (m Model) activeStreamPhase() string {
	for i := len(m.items) - 1; i >= 0; i-- {
		if it := m.items[i]; it.Role == "assistant" {
			switch {
			case strings.TrimSpace(it.Text) != "":
				return "Writing"
			case len(it.ToolTraces) > 0:
				return "Running tools"
			case it.Model == "" && strings.TrimSpace(it.Thinking) == "" && it.ThinkTokens == 0 && len(it.RecalledClaims) == 0 && !m.streamStart.IsZero() && time.Since(m.streamStart) < 700*time.Millisecond:
				return "Recalling"
			default:
				return "Thinking"
			}
		}
	}
	return "Thinking"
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
	baseURL := m.baseURL()
	if m.focusedAgentID != "" {
		doc := m.focusedAgentDocument(w)
		m.streamToolLines, m.streamTurnLines, m.streamTurnStarts = nil, nil, nil
		m.streamLinks = ExtractRenderedLinks(doc, baseURL, m.pinnedDir)
		m.streamDocLines = strings.Split(doc, "\n")
		m.viewport.SetContent(doc)
		m.viewport.GotoTop()
		return
	}
	if len(m.items) == 0 {
		vpH := pick(m.viewport.Height > 0, m.viewport.Height, max(4, h-6))
		forgingTitle, forgeReadyN := m.forgeSanctuaryState()
		doc := renderEmptyCanvasEmblem(m.theme, w, vpH, m.animFrame, m.streaming, m.keys, forgingTitle, forgeReadyN, !m.anyOverlayOpen())
		if extra := m.renderStreamExtras(w); extra != "" {
			doc = extra + "\n\n" + doc
		}
		m.streamToolLines, m.streamTurnLines, m.streamTurnStarts = nil, nil, nil
		m.streamLinks = ExtractRenderedLinks(doc, baseURL, m.pinnedDir)
		m.streamDocLines = strings.Split(doc, "\n")
		m.viewport.SetContent(doc)
		if m.autoScroll {
			m.viewport.GotoBottom()
		} else {
			m.viewport.GotoTop()
		}
		return
	}
	if m.streamCache == nil {
		m.streamCache = newStreamItemCache()
	}
	isFrontier := func(model string) bool {
		if m.status == nil {
			return false
		}
		return slices.ContainsFunc(m.status.Tanks, func(t EnrichedTank) bool { return t.LogicalModel == model && strings.EqualFold(t.Tier, "frontier") })
	}
	doc, toolZones, turnLines, starts := renderStreamDocument(m.theme, m.items, StreamRenderOptions{
		Width: w, Height: h, FocusedIdx: pick(m.transcriptFocus, m.blockIdx, -1), Compact: h < 24,
		DefaultExpanded: m.toolsExpanded, ExpandedTools: m.expandedTools, ExpandedLiveTools: m.expandedLiveTools,
		ExpandedThinking: m.expandedThinking, ExpandedMemories: m.expandedMemories, SpinnerView: OculusArcSpinner(m.animFrame),
		Project: m.project, Pulse: m.pulse(), BaseURL: baseURL, PinnedDir: m.pinnedDir, HoveredTarget: m.hoveredTarget,
		DefaultModel: m.foregroundModel(), Now: m.now(), Keys: m.keys, Cache: m.streamCache, KittyCache: m.kittyCache,
		InlineImagesEnabled: m.inlineImagesEnabled, ModelName: m.displayModelName, IsFrontier: isFrontier, ResolveDispatch: m.resolveDispatch,
		ResolveRunCard: m.resolveRunCard, RunCardExpanded: m.expandedRunCards,
	})
	if extra := m.renderStreamExtras(w); extra != "" {
		doc += "\n\n" + extra
	}
	m.streamToolLines, m.streamTurnLines, m.streamTurnStarts = toolZones, turnLines, starts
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

func (m Model) extractActiveSelection(w, h int) string {
	if m.selection.View == "stream" {
		return ExtractSelectionText(m.streamDocLines, m.selection)
	}
	if m.selection.View == "forge" {
		rendered, _ := RenderForgeView(m.theme, &m, w, m.layout().bodyH)
		return ExtractSelectionText(strings.Split(rendered, "\n"), m.selection)
	}
	return ""
}

func (m Model) openClickedLink(lh LinkHit) (tea.Model, tea.Cmd) {
	m.haptics.TriggerClick()
	switch lh.Kind {
	case "artifact":
		if m.client == nil {
			m.notice = "Offline, the artifact was not downloaded"
			return m, nil
		}
		client, artID, hintName := m.client, lh.Target, lh.Label
		if strings.HasPrefix(hintName, "artifact://") || strings.Contains(hintName, "/api/v1/artifacts/") {
			hintName = ""
		}
		m.notice = "Downloading the artifact"
		return m, withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
			dest := UniqueDownloadDest(defaultIfEmpty(hintName, "artifact-"+artID))
			saved, _, err := client.DownloadArtifact(ctx, artID, dest)
			if err != nil {
				return linkOpenedMsg{filepath.Base(dest), err}
			}
			return linkOpenedMsg{filepath.Base(saved), openLocalTargetFn(saved)}
		})
	case "file", "url":
		lbl := pick(lh.Kind == "file", filepath.Base(lh.Target), clipText(lh.Target, 40))
		return m, func() tea.Msg { return linkOpenedMsg{lbl, openLocalTargetFn(lh.Target)} }
	}
	return m, nil
}

func (m Model) hasActiveRuns() bool {
	return len(m.activeWorkerRuns()) > 0 || (m.status != nil && m.status.ActiveRuns > 0)
}
func (m Model) emptyCanvasVisible() bool {
	return m.activeTab == TabStream && len(m.items) == 0 && !m.palette.Open && !m.usageOpen && !m.shortcutsOpen && !m.peek.Open && !m.bootSplashActive && !m.sanctuaryActive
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

// HitZone represents a deterministic clickable rectangle [X1, X2) x [Y1, Y2).
type HitZone struct {
	ID             string
	X1, Y1, X2, Y2 int
}

func (z HitZone) Contains(x, y int) bool { return x >= z.X1 && x < z.X2 && y >= z.Y1 && y < z.Y2 }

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

func (m Model) handleWheelScroll(msg tea.MouseMsg, dir, w, h int) (tea.Model, tea.Cmd) {
	top, bottom := m.overlayRegion()
	switch {
	case m.palette.Open:
		if m.pickerWheelAllowed() {
			m.stepListCursor(&m.palette.Cursor, dir, len(m.palette.Filtered()))
		}
	case m.usageOpen:
		_, maxS := m.renderCockpit(w, bottom-top)
		m.scrollOverlay(&m.usageScroll, dir*3, maxS, dir)
	case m.shortcutsOpen:
		n := pick(m.keysTab == 0, len(m.shortcutsSelectable(m.shortcutRows())), len(m.settingRows()))
		m.stepListCursor(&m.keysCursor, dir, n)
	case m.peek.Open:
		vpEndY, _ := m.streamViewportEndY(m.bodyTopY(), w, h)
		if sheet := m.renderPeekSheet(w, m.layout().bodyH); msg.Y >= vpEndY-len(sheet) {
			m.scrollUnbounded(&m.peek.Scroll, dir*3, dir)
			return m, nil
		}
		return m, m.scrollViewportWheel(msg, dir)
	case m.activeTab == TabChanges && len(m.forgeChanges) > 0:
		layout := m.layout()
		if msg.Y >= layout.bodyTop && msg.Y < layout.bodyTop+layout.bodyH {
			_, meta := RenderForgeView(m.theme, &m, w, layout.bodyH)
			if msg.X < meta.graphW && msg.Y < layout.bodyTop+meta.graphH {
				start := meta.graphStart
				m.scrollOverlay(&start, dir*3, meta.graphMaxScroll, dir)
				m.forgeGraphScroll = &start
				return m, nil
			}
			m.scrollForgeInspector(dir * 3)
		}
	case m.activeTab == TabStream:
		var pickerCur *int
		var pickerLen int
		if matches := m.slashMatches(); len(matches) > 0 {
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
