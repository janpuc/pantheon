package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/localai"
)

// HapticsEngine manages calibrated macOS Force Touch tactile feedback with per-event patterns,
// hover target deduplication, scroll-step cadence, boundary/edge detection, and cooldown gating.
type HapticsEngine struct {
	mu              sync.Mutex
	cfg             config.HapticsConfig
	nowFn           func() time.Time
	performFn       func(pattern int) bool
	lastHoverTarget string
	lastHoverAt     time.Time
	lastScrollAt    time.Time
	lastEdgeAt      time.Time
	scrollSteps     int
	lastScrollDir   int
	atEdgeLatched   bool
	lastEdgeDir     int
}

// NewHapticsEngine constructs a HapticsEngine initialized with merged defaults from cfg.
func NewHapticsEngine(cfg config.HapticsConfig) *HapticsEngine {
	return &HapticsEngine{
		cfg:       cfg.Merge(),
		nowFn:     time.Now,
		performFn: localai.PerformHaptic,
	}
}

// Config returns the active merged HapticsConfig.
func (h *HapticsEngine) Config() config.HapticsConfig {
	if h == nil {
		return config.DefaultHapticsConfig()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cfg.Merge()
}

// SetConfig replaces the live HapticsConfig and resets cadence state.
func (h *HapticsEngine) SetConfig(cfg config.HapticsConfig) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cfg = cfg.Merge()
	h.scrollSteps = 0
	h.lastScrollDir = 0
	h.atEdgeLatched = false
	h.lastEdgeDir = 0
}

func (h *HapticsEngine) now() time.Time {
	if h.nowFn != nil {
		return h.nowFn()
	}
	return time.Now()
}

func (h *HapticsEngine) emitLocked(patternName string) bool {
	if !h.cfg.IsEnabled() {
		return false
	}
	code := config.HapticPatternCode(patternName)
	if code < 0 {
		return false
	}
	if h.performFn == nil {
		return false
	}
	return h.performFn(code)
}

// TriggerHover fires a hover pulse only when transitioning onto a new non-empty interactive target
// and the configured hover_cooldown_ms has elapsed. Passing "" clears the active hover target.
func (h *HapticsEngine) TriggerHover(targetID string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if targetID == "" {
		h.lastHoverTarget = ""
		return false
	}
	if targetID == h.lastHoverTarget {
		return false
	}
	h.lastHoverTarget = targetID
	now := h.now()
	cd := time.Duration(h.cfg.EffectiveHoverCooldownMs()) * time.Millisecond
	if !h.lastHoverAt.IsZero() && now.Sub(h.lastHoverAt) < cd {
		return false
	}
	if h.emitLocked(h.cfg.Hover) {
		h.lastHoverAt = now
		return true
	}
	return false
}

// TriggerClick fires the configured click haptic pattern.
func (h *HapticsEngine) TriggerClick() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.emitLocked(h.cfg.Click)
}

// TriggerScrollWheel handles wheel tick cadence (scroll_every_steps + scroll_cooldown_ms),
// crossing a user prompt turn boundary (scroll_boundary), and one-shot arrival at the top/bottom wall (scroll_edge).
// Callers must only invoke TriggerScrollWheel when the viewport offset actually changed.
// dir is -1 for wheel up and +1 for wheel down.
func (h *HapticsEngine) TriggerScrollWheel(dir int, atEdge bool, crossedBoundary bool) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()

	if atEdge {
		h.scrollSteps = 0
		if h.atEdgeLatched && (dir == 0 || dir == h.lastEdgeDir) {
			return false
		}
		h.atEdgeLatched = true
		h.lastEdgeDir = dir
		cd := time.Duration(h.cfg.EffectiveEdgeCooldownMs()) * time.Millisecond
		if !h.lastEdgeAt.IsZero() && now.Sub(h.lastEdgeAt) < cd {
			return false
		}
		if h.emitLocked(h.cfg.ScrollEdge) {
			h.lastEdgeAt = now
			return true
		}
		return false
	}

	h.atEdgeLatched = false
	h.lastEdgeDir = 0

	if crossedBoundary {
		h.scrollSteps = 0
		cdMs := h.cfg.EffectiveScrollCooldownMs()
		if cdMs > 0 && cdMs < 110 {
			cdMs = 110
		}
		cd := time.Duration(cdMs) * time.Millisecond
		if !h.lastScrollAt.IsZero() && now.Sub(h.lastScrollAt) < cd {
			return false
		}
		if h.emitLocked(h.cfg.ScrollBoundary) {
			h.lastScrollAt = now
			return true
		}
		return false
	}

	if dir != 0 && dir != h.lastScrollDir {
		h.scrollSteps = 0
		h.lastScrollDir = dir
	}
	h.scrollSteps++
	every := h.cfg.EffectiveScrollEverySteps()
	if h.scrollSteps%every != 0 {
		return false
	}
	cd := time.Duration(h.cfg.EffectiveScrollCooldownMs()) * time.Millisecond
	if !h.lastScrollAt.IsZero() && now.Sub(h.lastScrollAt) < cd {
		return false
	}
	if h.emitLocked(h.cfg.ScrollWheel) {
		h.lastScrollAt = now
		return true
	}
	return false
}

// TriggerOverlayScroll fires calibrated discrete tactile feedback inside overlays (Ctrl+K Picker,
// Ctrl+U Quotas, Ctrl+/ Shortcuts) for both mouse wheel and keyboard navigation.
// Callers must only invoke TriggerOverlayScroll when the row or scroll position actually changed.
// Moving between items emits a throttled (>= 60ms) scroll_boundary tap; landing on the top or
// bottom edge emits a one-shot latched scroll_edge stop and stays silent on repeated edge ticks.
func (h *HapticsEngine) TriggerOverlayScroll(dir int, atEdge bool) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()

	if atEdge {
		h.scrollSteps = 0
		if h.atEdgeLatched && (dir == 0 || dir == h.lastEdgeDir) {
			return false
		}
		h.atEdgeLatched = true
		h.lastEdgeDir = dir
		cd := time.Duration(h.cfg.EffectiveEdgeCooldownMs()) * time.Millisecond
		if !h.lastEdgeAt.IsZero() && now.Sub(h.lastEdgeAt) < cd {
			return false
		}
		if h.emitLocked(h.cfg.ScrollEdge) {
			h.lastEdgeAt = now
			return true
		}
		return false
	}

	h.atEdgeLatched = false
	h.lastEdgeDir = 0
	cdMs := h.cfg.EffectiveScrollCooldownMs()
	if cdMs < 60 {
		cdMs = 60
	}
	cd := time.Duration(cdMs) * time.Millisecond
	if !h.lastScrollAt.IsZero() && now.Sub(h.lastScrollAt) < cd {
		return false
	}
	if h.emitLocked(h.cfg.ScrollBoundary) {
		h.lastScrollAt = now
		return true
	}
	return false
}

// crossedTurnBoundary reports whether scrolling from prevOffset to nextOffset crossed any
// user prompt turn band start line in turnLines.
func crossedTurnBoundary(turnLines []int, prevOffset, nextOffset int) bool {
	if prevOffset == nextOffset || len(turnLines) == 0 {
		return false
	}
	for _, line := range turnLines {
		if prevOffset < line && nextOffset >= line {
			return true
		}
		if prevOffset > line && nextOffset <= line {
			return true
		}
	}
	return false
}

// TriggerTabAccept fires when Tab accepts ghost text, a next-step chip, or a completion.
func (h *HapticsEngine) TriggerTabAccept() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.emitLocked(h.cfg.TabAccept)
}

// TriggerModeSwitch fires when changing composer prefix modes (? / ! / normal).
func (h *HapticsEngine) TriggerModeSwitch() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.emitLocked(h.cfg.ModeSwitch)
}

// TriggerAlert fires on errors, secret-guard warnings, or approval prompts.
func (h *HapticsEngine) TriggerAlert() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.emitLocked(h.cfg.Alert)
}

// PreviewPattern immediately emits a single pulse for patternName (used by /haptics live tuning).
func (h *HapticsEngine) PreviewPattern(patternName string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.emitLocked(patternName)
}

func (m Model) hoverTargetAt(x, y, w, h int) string {
	if m.bootSplashActive || m.sanctuaryActive || m.shortcutsOpen || m.usageOpen || m.peek.Open {
		return ""
	}
	if m.workers.Open {
		g := computeWorkersGeometry(&m.workers, w, h)
		if x >= g.startX && x < g.startX+g.boxW && y >= g.startY && y < g.startY+g.boxH {
			bodyY := y - (g.startY + 4)
			innerX := x - (g.startX + 3)
			inLeftRail := innerX >= 0 && innerX < g.leftW
			if !g.split {
				inLeftRail = innerX >= 0 && innerX < g.innerW
			}
			if inLeftRail && bodyY >= 0 && bodyY < (g.listEndIdx-g.listStartIdx) {
				idx := g.listStartIdx + bodyY
				if idx >= 0 && idx < len(m.workers.Runs) {
					return fmt.Sprintf("workers:run:%d", idx)
				}
			}
		}
		return ""
	}
	if m.palette.Open {
		boxW, boxH, startX, startY, startIdx, endIdx := paletteLayout(&m.palette, w, h)
		if x >= startX && x < startX+boxW && y >= startY && y < startY+boxH {
			rowY := y - (startY + 5)
			filtered := m.palette.Filtered()
			idx := startIdx + rowY
			if rowY >= 0 && idx >= startIdx && idx < endIdx && idx < len(filtered) {
				return fmt.Sprintf("palette:%d", idx)
			}
		}
		return ""
	}

	if y == 0 {
		_, _, zones := m.topBarLayout(w)
		for _, z := range zones {
			if z.Contains(x, y) {
				return z.ID
			}
		}
		return ""
	}

	// Non-highlighted chrome (such as the bottom status footer) never triggers hover haptics.
	topY := m.bodyTopY()
	if m.activeTab == TabStream {
		footerH := lipgloss.Height(m.renderPiFooter(w))
		bodyH := maxInt(1, h-topY-footerH)
		dockStr, hit := m.streamBottomDockLayout(w)
		dockLines := lipgloss.Height(dockStr)
		vpHeight := maxInt(3, bodyH-dockLines)
		vpEndY := topY + vpHeight

		if y >= topY && y < vpEndY {
			docLine := m.viewport.YOffset + (y - topY)
			for _, rng := range m.streamToolLines {
				// Strictly restrict hover hit-testing to the 1-line clickable header or expand row.
				if docLine == rng.Start {
					if rng.Kind == "live_tool" {
						return fmt.Sprintf("stream:live_tool:%d:%d", rng.ItemIdx, rng.ToolIdx)
					}
					return fmt.Sprintf("stream:%s:%d", rng.Kind, rng.ItemIdx)
				}
			}
			for li, lh := range m.streamLinks {
				if lh.Line == docLine && x >= lh.StartCol && x < lh.EndCol {
					return fmt.Sprintf("stream:link:%d", li)
				}
			}
			return ""
		}
		if hit.jumpLine >= 0 && y == vpEndY+hit.jumpLine {
			return "stream:jump-bottom"
		}
		if hit.slashStart >= 0 && y >= vpEndY+hit.slashStart && y < vpEndY+hit.slashStart+hit.slashCount {
			return fmt.Sprintf("stream:slash:%d", hit.slashIdx0+(y-(vpEndY+hit.slashStart)))
		}
		if hit.atStart >= 0 && y >= vpEndY+hit.atStart && y < vpEndY+hit.atStart+hit.atCount {
			return fmt.Sprintf("stream:at:%d", hit.atIdx0+(y-(vpEndY+hit.atStart)))
		}
		if hit.attachStart >= 0 && y >= vpEndY+hit.attachStart && y < vpEndY+hit.attachStart+hit.attachCount {
			return fmt.Sprintf("stream:attach:%d", y-(vpEndY+hit.attachStart))
		}
		if hit.workerLine >= 0 && y == vpEndY+hit.workerLine {
			return "stream:worker-strip"
		}
		return ""
	}

	if m.activeTab == TabInbox && m.inbox.Inspecting == nil && len(m.inbox.Cards) > 0 {
		footerH := lipgloss.Height(m.renderPiFooter(w))
		bodyH := maxInt(1, h-topY-footerH)
		listStartY := topY
		if m.inbox.StatusNote != "" {
			listStartY++
		}
		listW, start, end := inboxListWindow(&m.inbox, w, bodyH)
		visibleRows := end - start
		var clickListW, detailX, detailStartY, detailW, detailMaxLines int
		if w >= 96 {
			clickListW = listW
			detailX = listW + 2
			detailStartY = listStartY
			detailW = maxInt(24, w-listW-3)
			detailMaxLines = maxInt(4, bodyH)
		} else {
			clickListW = w
			detailX = 0
			detailStartY = listStartY + visibleRows + 1
			detailW = w - 2
			detailMaxLines = maxInt(4, bodyH-visibleRows-1)
		}
		if x < clickListW && y >= listStartY && y < listStartY+visibleRows {
			idx := start + (y - listStartY)
			if idx >= 0 && idx < len(m.inbox.Cards) {
				return fmt.Sprintf("inbox:card:%d", idx)
			}
		}
		card := m.inbox.Cards[minInt(maxInt(0, m.inbox.Cursor), len(m.inbox.Cards)-1)]
		actionRowY := detailStartY + 2
		if y == actionRowY && x >= detailX {
			pills := buildInboxActionPills(m.theme, m.keys, card)
			px := detailX + 2
			for _, p := range pills {
				if x >= px && x < px+p.Width {
					return "inbox:pill:" + p.ID
				}
				px += p.Width + 2
			}
		}
		if x >= detailX && y > actionRowY {
			_, meta := renderInboxCardDetailWithMeta(m.theme, &m.inbox, m.keys, card, detailW, detailMaxLines, "")
			if meta.artifactRowStart >= 0 {
				artIdx := y - (detailStartY + meta.artifactRowStart)
				if artIdx >= 0 && artIdx < len(meta.artifacts) {
					return fmt.Sprintf("inbox:artifact:%d", artIdx)
				}
			}
		}
		return ""
	}

	return ""
}

func isViewportHoverTarget(id string) bool {
	return strings.HasPrefix(id, "stream:tools:") ||
		strings.HasPrefix(id, "stream:live_tool:") ||
		strings.HasPrefix(id, "stream:tools_expand:") ||
		strings.HasPrefix(id, "stream:thinking:") ||
		strings.HasPrefix(id, "stream:memories:") ||
		strings.HasPrefix(id, "stream:error:") ||
		strings.HasPrefix(id, "stream:link:")
}

func (m Model) handleHapticsCommand(rest string) (tea.Model, tea.Cmd) {
	fields := strings.Fields(rest)
	path := m.configPath
	if path == "" {
		path = config.DefaultTOMLPath()
	}
	hp := m.haptics.Config()

	if len(fields) == 0 {
		supported := "macOS Force Touch ready"
		if !localai.HapticsSupported() {
			supported = "inactive on this platform (macOS Apple Silicon native build required)"
		}
		lines := []string{
			fmt.Sprintf("Haptics: enabled=%v (%s)", hp.IsEnabled(), supported),
			fmt.Sprintf("  hover=%s  click=%s  alert=%s", hp.Hover, hp.Click, hp.Alert),
			fmt.Sprintf("  scroll_wheel=%s  scroll_boundary=%s  scroll_edge=%s", hp.ScrollWheel, hp.ScrollBoundary, hp.ScrollEdge),
			fmt.Sprintf("  tab_accept=%s  mode_switch=%s", hp.TabAccept, hp.ModeSwitch),
			fmt.Sprintf("  scroll_every_steps=%d  hover_cooldown_ms=%d  scroll_cooldown_ms=%d  edge_cooldown_ms=%d",
				hp.EffectiveScrollEverySteps(), hp.EffectiveHoverCooldownMs(), hp.EffectiveScrollCooldownMs(), hp.EffectiveEdgeCooldownMs()),
			"Usage: /haptics [on|off|reset|<key> <value>]  (patterns: off, light, medium, strong)",
		}
		m.items = append(m.items, ChatItem{Role: "system", Text: strings.Join(lines, "\n")})
		m.refreshViewportContent()
		return m, nil
	}

	first := strings.ToLower(strings.TrimSpace(fields[0]))
	cfg := config.LoadFromDir(filepath.Dir(path))
	cfg.Haptics = hp

	switch first {
	case "on", "enable", "true":
		_ = cfg.Haptics.SetField("enabled", "true")
		m.haptics.SetConfig(cfg.Haptics)
		saveNote := saveHapticsConfig(path, cfg)
		m.haptics.PreviewPattern(cfg.Haptics.Merge().Click)
		m.notice = "haptics enabled"
		m.items = append(m.items, ChatItem{Role: "system", Text: fmt.Sprintf("Haptics enabled (%s)", saveNote)})
		m.refreshViewportContent()
		return m, nil
	case "off", "disable", "false":
		_ = cfg.Haptics.SetField("enabled", "false")
		m.haptics.SetConfig(cfg.Haptics)
		saveNote := saveHapticsConfig(path, cfg)
		m.notice = "haptics disabled"
		m.items = append(m.items, ChatItem{Role: "system", Text: fmt.Sprintf("Haptics disabled (%s)", saveNote)})
		m.refreshViewportContent()
		return m, nil
	case "reset", "defaults":
		cfg.Haptics = config.DefaultHapticsConfig()
		m.haptics.SetConfig(cfg.Haptics)
		saveNote := saveHapticsConfig(path, cfg)
		m.haptics.PreviewPattern(cfg.Haptics.Click)
		m.notice = "haptics reset to defaults"
		m.items = append(m.items, ChatItem{Role: "system", Text: fmt.Sprintf("Reset [haptics] to calibrated defaults (%s)", saveNote)})
		m.refreshViewportContent()
		return m, nil
	}

	if len(fields) < 2 {
		m.items = append(m.items, ChatItem{
			Role: "system",
			Text: "Usage: /haptics [on|off|reset|<key> <value>]\nKeys: " + strings.Join(config.ValidHapticsKeys(), ", "),
		})
		m.refreshViewportContent()
		return m, nil
	}

	key, val := first, strings.TrimSpace(fields[1])
	if err := cfg.Haptics.SetField(key, val); err != nil {
		m.items = append(m.items, ChatItem{Role: "error", Text: err.Error()})
		m.refreshViewportContent()
		return m, nil
	}
	cfg.Haptics = cfg.Haptics.Merge()
	m.haptics.SetConfig(cfg.Haptics)
	saveNote := saveHapticsConfig(path, cfg)
	if p, ok := config.ParseHapticPattern(val, "light"); ok && p != "off" {
		m.haptics.PreviewPattern(p)
	}
	m.notice = fmt.Sprintf("haptics.%s = %s", key, val)
	m.items = append(m.items, ChatItem{
		Role: "system",
		Text: fmt.Sprintf("Updated haptics.%s = %s (%s)", key, val, saveNote),
	})
	m.refreshViewportContent()
	return m, nil
}

func saveHapticsConfig(path string, cfg config.Config) string {
	if err := config.SaveTOML(path, cfg); err != nil {
		return "save error: " + err.Error()
	}
	return "saved"
}
