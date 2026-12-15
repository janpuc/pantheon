package tui

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/muesli/termenv"
)

func TestHapticsEngineCadenceCooldownsAndHoverDedupe(t *testing.T) {
	now := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	var fired []int

	eng := NewHapticsEngine(config.DefaultHapticsConfig())
	eng.nowFn = func() time.Time { return now }
	eng.performFn = func(pattern int) bool {
		fired = append(fired, pattern)
		return true
	}

	// 1. Hover deduplicates same target and enforces hover_cooldown_ms (80ms default).
	if !eng.TriggerHover("tab:stream") {
		t.Fatalf("expected initial hover on tab:stream to fire")
	}
	if eng.TriggerHover("tab:stream") {
		t.Fatalf("expected repeated hover on same target to be suppressed")
	}
	now = now.Add(50 * time.Millisecond)
	if eng.TriggerHover("tab:inbox") {
		t.Fatalf("expected hover within 80ms cooldown to be suppressed")
	}
	now = now.Add(40 * time.Millisecond)
	if !eng.TriggerHover("tab:projects") {
		t.Fatalf("expected hover after 80ms cooldown on new target to fire")
	}
	if len(fired) != 2 || fired[0] != config.HapticPatternLight || fired[1] != config.HapticPatternLight {
		t.Fatalf("expected 2 light hover pulses, got %v", fired)
	}

	// 2. Scroll wheel defaults to "off" (quiet out of the box), opt-in via config respects scroll_every_steps=6 and scroll_cooldown_ms=90ms.
	fired = nil
	now = now.Add(200 * time.Millisecond)
	for i := 0; i < 12; i++ {
		now = now.Add(100 * time.Millisecond)
		if eng.TriggerScrollWheel(1, false, false) {
			t.Fatalf("default scroll_wheel=off must not fire wheel ticks")
		}
	}
	cfg := config.DefaultHapticsConfig()
	cfg.ScrollWheel = "light"
	eng.SetConfig(cfg)
	for i := 1; i <= 5; i++ {
		now = now.Add(100 * time.Millisecond)
		if eng.TriggerScrollWheel(1, false, false) {
			t.Fatalf("step %d of 6 should not fire", i)
		}
	}
	now = now.Add(100 * time.Millisecond)
	if !eng.TriggerScrollWheel(1, false, false) {
		t.Fatalf("step 6 of 6 should fire scroll_wheel when enabled")
	}
	// Immediate next 6 steps within 90ms cooldown must be gated.
	now = now.Add(20 * time.Millisecond)
	for i := 0; i < 5; i++ {
		eng.TriggerScrollWheel(1, false, false)
	}
	if eng.TriggerScrollWheel(1, false, false) {
		t.Fatalf("scroll_wheel inside 90ms cooldown should be suppressed")
	}
	if len(fired) != 1 || fired[0] != config.HapticPatternLight {
		t.Fatalf("expected 1 light scroll_wheel pulse, got %v", fired)
	}

	// 3. Scroll boundary (110ms cooldown) vs one-shot strong scroll_edge (latched until scrolling away).
	fired = nil
	now = now.Add(200 * time.Millisecond)
	if !eng.TriggerScrollWheel(1, false, true) {
		t.Fatalf("crossing turn boundary should fire scroll_boundary")
	}
	now = now.Add(95 * time.Millisecond)
	if eng.TriggerScrollWheel(1, false, true) {
		t.Fatalf("scroll_boundary inside 110ms cooldown should be suppressed")
	}
	now = now.Add(25 * time.Millisecond)
	if !eng.TriggerScrollWheel(1, true, false) {
		t.Fatalf("arriving at edge should fire one-shot strong scroll_edge")
	}
	// Repeated edge hits in the same direction stay silent even after edge_cooldown_ms until user scrolls away.
	now = now.Add(500 * time.Millisecond)
	if eng.TriggerScrollWheel(1, true, false) {
		t.Fatalf("repeated stationary edge hit must stay 100%% silent until scrolling away")
	}
	// Scrolling away resets edge latch; arriving again after cooldown fires once more.
	eng.TriggerScrollWheel(-1, false, false)
	now = now.Add(200 * time.Millisecond)
	if !eng.TriggerScrollWheel(1, true, false) {
		t.Fatalf("expected scroll_edge to fire again after scrolling away and re-arriving")
	}
	if len(fired) != 3 || fired[0] != config.HapticPatternLight || fired[1] != config.HapticPatternStrong || fired[2] != config.HapticPatternStrong {
		t.Fatalf("unexpected boundary/edge pulse sequence: %v", fired)
	}

	// 4. tab_accept and mode_switch default to "off".
	fired = nil
	if eng.TriggerTabAccept() || eng.TriggerModeSwitch() {
		t.Fatalf("expected tab_accept and mode_switch to default to off")
	}
	if !eng.TriggerClick() || !eng.TriggerAlert() {
		t.Fatalf("expected click and alert to fire by default")
	}
	if len(fired) != 2 || fired[0] != config.HapticPatternMedium || fired[1] != config.HapticPatternMedium {
		t.Fatalf("expected medium pulses for click and alert, got %v", fired)
	}
}

func TestHapticsSlashCommandLiveTuningAndPersistence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	m := NewModel(nil, "")
	m.configPath = cfgPath

	var previewed []int
	m.haptics.performFn = func(pattern int) bool {
		previewed = append(previewed, pattern)
		return true
	}

	// Inspect current values.
	updated, _ := m.handleHapticsCommand("")
	m = updated.(Model)
	if len(m.items) == 0 || !strings.Contains(m.items[len(m.items)-1].Text, "scroll_every_steps=6") {
		t.Fatalf("expected /haptics status output with scroll_every_steps=6, got %+v", m.items)
	}

	// Tune individual keys live and verify persistence.
	for _, arg := range []string{
		"scroll_wheel light",
		"scroll_edge strong",
		"scroll_every_steps 2",
	} {
		updated, _ = m.handleHapticsCommand(arg)
		m = updated.(Model)
	}
	hp := m.haptics.Config()
	if hp.ScrollWheel != "light" || hp.ScrollEdge != "strong" || hp.EffectiveScrollEverySteps() != 2 {
		t.Fatalf("unexpected live haptics config after /haptics commands: %+v", hp)
	}
	if len(previewed) == 0 || previewed[len(previewed)-1] != config.HapticPatternStrong {
		t.Fatalf("expected strong preview pulse when setting scroll_edge strong, got %v", previewed)
	}

	reloaded := config.LoadFromDir(dir)
	if reloaded.Haptics.ScrollWheel != "light" || reloaded.Haptics.ScrollEdge != "strong" || reloaded.Haptics.EffectiveScrollEverySteps() != 2 {
		t.Fatalf("expected /haptics edits persisted to config.toml, got %+v", reloaded.Haptics)
	}

	// Toggle off, then reset back to calibrated defaults.
	updated, _ = m.handleHapticsCommand("off")
	m = updated.(Model)
	if m.haptics.Config().IsEnabled() {
		t.Fatalf("expected /haptics off to disable haptics")
	}

	updated, _ = m.handleHapticsCommand("reset")
	m = updated.(Model)
	resetCfg := m.haptics.Config()
	if !resetCfg.IsEnabled() || resetCfg.ScrollWheel != "off" || resetCfg.ScrollEdge != "strong" || resetCfg.EffectiveScrollEverySteps() != 6 {
		t.Fatalf("expected /haptics reset to restore calibrated defaults, got %+v", resetCfg)
	}
}

func TestLeakedSGRMouseFragmentsBlockedFromAllInputs(t *testing.T) {
	leaked := []string{
		"[<65;43;42M",
		"[<65;43;42M[<65;43;42M",
		"[<35;10;20M",
		"[<64;12;5m",
		"\x1b[<65;43;42M",
		"[<",
		"[<65;43;",
		"65;43;42M",
	}

	// 1. Stream composer blocks all leaked SGR fragments while allowing normal text.
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)
	for _, frag := range leaked {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(frag)})
		m = updated.(Model)
	}
	if got := m.composer.Value(); got != "" {
		t.Fatalf("expected leaked SGR fragments to be stripped from composer, got %q", got)
	}
	for _, r := range []rune("[ok]") {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(Model)
	}
	if got := m.composer.Value(); got != "[ok]" {
		t.Fatalf("expected normal typing '[ok]' to pass through, got %q", got)
	}

	// 2. Command Palette query blocks leaked SGR fragments.
	m.palette.Open = true
	m.palette.Query = ""
	for _, frag := range leaked {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(frag)})
		m = updated.(Model)
	}
	if m.palette.Query != "" {
		t.Fatalf("expected leaked SGR fragments to be stripped from palette query, got %q", m.palette.Query)
	}
	m.palette.Open = false

	// 3. Side-Peek input blocks leaked SGR fragments.
	m.peek.Open = true
	m.peek.Input = ""
	for _, frag := range leaked {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(frag)})
		m = updated.(Model)
	}
	if m.peek.Input != "" {
		t.Fatalf("expected leaked SGR fragments to be stripped from peek input, got %q", m.peek.Input)
	}
}

func TestScrollEdgeOneShotAndZeroStationaryBuzz(t *testing.T) {
	now := time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC)
	var fired []int

	m := NewModel(nil, "")
	m.haptics.nowFn = func() time.Time { return now }
	m.haptics.performFn = func(pattern int) bool {
		fired = append(fired, pattern)
		return true
	}
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m = updated.(Model)

	for i := 0; i < 8; i++ {
		m.items = append(m.items,
			ChatItem{Role: "user", Text: "Turn prompt line for scrolling physics verification"},
			ChatItem{Role: "assistant", Text: "Reply paragraph one.\n\nReply paragraph two.\n\nReply paragraph three."},
		)
	}
	m.refreshViewportContent()
	m.viewport.GotoBottom()
	m.autoScroll = true

	// 1. Already at bottom: wheel down must produce zero movement and ZERO haptics.
	for i := 0; i < 5; i++ {
		now = now.Add(300 * time.Millisecond)
		updated, _ = m.Update(tea.MouseMsg{X: 20, Y: 8, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
		m = updated.(Model)
	}
	if len(fired) != 0 {
		t.Fatalf("expected 0 haptics when scrolling down while already at bottom, got %v", fired)
	}

	// 2. Scroll all the way up until reaching top edge: must fire strong scroll_edge ONCE on arrival.
	strongCount := 0
	for i := 0; i < 60 && m.viewport.YOffset > 0; i++ {
		now = now.Add(300 * time.Millisecond)
		updated, _ = m.Update(tea.MouseMsg{X: 20, Y: 8, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
		m = updated.(Model)
	}
	if m.viewport.YOffset != 0 {
		t.Fatalf("expected viewport to reach top edge, got YOffset=%d", m.viewport.YOffset)
	}
	for _, p := range fired {
		if p == config.HapticPatternStrong {
			strongCount++
		}
	}
	if strongCount != 1 {
		t.Fatalf("expected exactly 1 strong scroll_edge haptic on arriving at top, got %d (sequence=%v)", strongCount, fired)
	}

	// 3. Continuing to scroll up while parked at top must fire ZERO additional haptics.
	beforeMore := len(fired)
	for i := 0; i < 5; i++ {
		now = now.Add(300 * time.Millisecond)
		updated, _ = m.Update(tea.MouseMsg{X: 20, Y: 8, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
		m = updated.(Model)
	}
	if len(fired) != beforeMore {
		t.Fatalf("expected 0 haptics when scrolling up while already at top, fired %d extra (%v)", len(fired)-beforeMore, fired[beforeMore:])
	}
}

func TestHoverHapticsStrictlyPairedWithVisibleHeaderHighlight(t *testing.T) {
	prevProfile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prevProfile)

	now := time.Date(2026, 12, 15, 14, 15, 0, 0, time.UTC)
	var fired []int

	m := NewModel(nil, "")
	m.haptics.nowFn = func() time.Time { return now }
	m.haptics.performFn = func(pattern int) bool {
		fired = append(fired, pattern)
		return true
	}
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)

	m.items = []ChatItem{
		{Role: "user", Text: "Inspect cluster pods"},
		{
			Role: "assistant",
			Text: "All pods healthy.",
			ToolTraces: []engine.ToolTrace{
				{
					Name:       "mcp__pantheon-codemode__execute_code",
					Arguments:  json.RawMessage(`{"code":"const a = 1;\nconst b = 2;\nreturn a + b;"}`),
					Output:     "3 pods running",
					DurationMs: 120,
				},
			},
		},
	}
	// Expand the tool block so it renders a 1-line header + multi-line expanded code/output body.
	m.expandedTools = map[int]bool{1: true}
	m.refreshViewportContent()

	var toolZone *LineRange
	for i := range m.streamToolLines {
		if m.streamToolLines[i].Kind == "tools" && m.streamToolLines[i].ItemIdx == 1 {
			toolZone = &m.streamToolLines[i]
			break
		}
	}
	if toolZone == nil {
		t.Fatalf("expected tool hit zone for item 1, got %+v", m.streamToolLines)
	}
	if toolZone.End-toolZone.Start != 1 {
		t.Fatalf("tool hit zone must be strictly 1-line header, got Start=%d End=%d", toolZone.Start, toolZone.End)
	}

	topY := m.bodyTopY()
	headerScreenY := topY + toolZone.Start - m.viewport.YOffset
	bodyScreenY := headerScreenY + 2

	// 1. Hovering the expanded multi-line tool body must NOT fire hover haptics.
	updated, _ = m.Update(tea.MouseMsg{X: 12, Y: bodyScreenY, Action: tea.MouseActionMotion})
	m = updated.(Model)
	if len(fired) != 0 || m.hoveredTarget != "" {
		t.Fatalf("hovering expanded tool body must fire 0 haptics and have empty hoveredTarget, got fired=%v target=%q", fired, m.hoveredTarget)
	}

	// 2. Hovering the bottom footer chrome must NOT fire hover haptics (no invisible hover targets).
	now = now.Add(200 * time.Millisecond)
	updated, _ = m.Update(tea.MouseMsg{X: 12, Y: 29, Action: tea.MouseActionMotion})
	m = updated.(Model)
	if len(fired) != 0 || m.hoveredTarget != "" {
		t.Fatalf("hovering non-highlighted footer must fire 0 haptics, got fired=%v target=%q", fired, m.hoveredTarget)
	}

	// 3. Hovering the 1-line tool header BOTH fires 1 light hover tick AND visibly highlights the header in Oculus ice (#7dd3fc).
	now = now.Add(200 * time.Millisecond)
	updated, _ = m.Update(tea.MouseMsg{X: 12, Y: headerScreenY, Action: tea.MouseActionMotion})
	m = updated.(Model)
	if len(fired) != 1 || fired[0] != config.HapticPatternLight {
		t.Fatalf("expected 1 light hover tick on tool header, got %v", fired)
	}
	if m.hoveredTarget != "stream:tools:1" {
		t.Fatalf("expected hoveredTarget stream:tools:1, got %q", m.hoveredTarget)
	}
	vpLines := strings.Split(m.viewport.View(), "\n")
	relRow := toolZone.Start - m.viewport.YOffset
	if relRow < 0 || relRow >= len(vpLines) {
		t.Fatalf("header row %d out of viewport bounds %d", relRow, len(vpLines))
	}
	// #7dd3fc -> RGB 125;211;252 in TrueColor ANSI escape sequence.
	if !strings.Contains(vpLines[relRow], "38;2;125;211;252") {
		t.Fatalf("expected hovered 1-line tool header to visibly highlight in Oculus ice #7dd3fc, got %q", vpLines[relRow])
	}

	// 4. Hovering a topbar tab fires 1 light hover tick AND visibly highlights the tab in Oculus ice (#7dd3fc).
	_, _, zones := m.topBarLayout(110)
	var inboxZone HitZone
	for _, z := range zones {
		if z.ID == "tab:inbox" {
			inboxZone = z
			break
		}
	}
	now = now.Add(200 * time.Millisecond)
	updated, _ = m.Update(tea.MouseMsg{X: inboxZone.X1 + 1, Y: 0, Action: tea.MouseActionMotion})
	m = updated.(Model)
	if len(fired) != 2 || m.hoveredTarget != "tab:inbox" {
		t.Fatalf("expected hover tick on tab:inbox, got fired=%v target=%q", fired, m.hoveredTarget)
	}
	topL, _, _ := m.topBarLayout(110)
	if !strings.Contains(topL, "38;2;125;211;252") {
		t.Fatalf("expected hovered topbar tab to visibly highlight in Oculus ice #7dd3fc, got %q", topL)
	}
}
