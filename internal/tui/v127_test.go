package tui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/muesli/termenv"
)

func TestStackedLiveStreamingToolRowsClickableHoverAndCleanNames(t *testing.T) {
	prevProfile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prevProfile)

	// Verify cleanToolDisplayName and humanizeToolLabel strip "MCP Tool " / "mcp tool:" cleanly.
	if got := cleanToolDisplayName("MCP Tool discover_apis"); got != "discover_apis" {
		t.Fatalf("cleanToolDisplayName('MCP Tool discover_apis') = %q, want 'discover_apis'", got)
	}
	if got := cleanToolDisplayName("mcp tool: execute_code"); got != "execute_code" {
		t.Fatalf("cleanToolDisplayName('mcp tool: execute_code') = %q, want 'execute_code'", got)
	}
	if got := humanizeToolLabel(engine.ToolTrace{Name: "MCP Tool discover_apis"}, true); strings.Contains(strings.ToLower(got), "mcp tool") {
		t.Fatalf("humanizeToolLabel leaked 'MCP Tool' prefix: %q", got)
	}
	if got := humanizeToolLabel(engine.ToolTrace{Name: "MCP Tool list_pods"}, false); got != "list pods" {
		t.Fatalf("humanizeToolLabel('MCP Tool list_pods') = %q, want 'list pods'", got)
	}

	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)

	now := time.Now()
	m.items = []ChatItem{
		{Role: "user", Text: "Inspect workspace"},
		{
			Role:      "assistant",
			Streaming: true,
			StartedAt: now,
			ToolTraces: []engine.ToolTrace{
				{
					ToolCallID: "t0",
					Name:       "MCP Tool discover_apis",
					Arguments:  json.RawMessage(`{"query":"local files"}`),
					Output:     "discover ok",
					DurationMs: 27,
				},
				{
					ToolCallID: "t1",
					Name:       "execute_code",
					Arguments:  json.RawMessage(`{"code":"return local.readFile('README.md');"}`),
					Output:     "readme body",
					DurationMs: 1800,
				},
				{
					ToolCallID: "t2",
					Name:       "execute_code",
					Arguments:  json.RawMessage(`{"code":"return local.exec('find . -path');"}`),
					Output:     "find output",
					DurationMs: 2900,
				},
				{
					ToolCallID: "t3",
					Name:       "MCP Tool list_pods",
					Arguments:  json.RawMessage(`{"namespace":"ai"}`),
				},
			},
			ToolStarts: []time.Time{now, now, now, now},
		},
	}
	m.refreshViewportContent()

	if len(m.streamToolLines) != 4 {
		t.Fatalf("expected 4 distinct live_tool hitzones for 4 stacked rows, got %+v", m.streamToolLines)
	}
	seenLines := make(map[int]bool)
	for i, z := range m.streamToolLines {
		if z.Kind != "live_tool" || z.ItemIdx != 1 || z.ToolIdx != i {
			t.Fatalf("zone[%d] = %+v, want Kind='live_tool' ItemIdx=1 ToolIdx=%d", i, z, i)
		}
		if seenLines[z.Start] {
			t.Fatalf("duplicate Start line %d across stacked live tool zones: %+v", z.Start, m.streamToolLines)
		}
		seenLines[z.Start] = true
	}

	plainDoc := stripOSCAndCSI(m.viewport.View())
	if strings.Contains(strings.ToLower(plainDoc), "mcp tool") {
		t.Fatalf("live streaming tool tree must never show 'MCP Tool' prefix, got:\n%s", plainDoc)
	}

	// Hovering row #2 (third stacked row) highlights ONLY row #2 in Oculus ice (#7dd3fc -> 38;2;125;211;252).
	row2Y := m.bodyTopY() + m.streamToolLines[2].Start - m.viewport.YOffset
	updated, _ = m.Update(tea.MouseMsg{X: 12, Y: row2Y, Action: tea.MouseActionMotion})
	m = updated.(Model)
	if m.hoveredTarget != "stream:live_tool:1:2" {
		t.Fatalf("expected hoveredTarget 'stream:live_tool:1:2', got %q", m.hoveredTarget)
	}
	rawVP := m.viewport.View()
	if !strings.Contains(rawVP, "38;2;125;211;252") {
		t.Fatalf("expected Oculus ice #7dd3fc highlight on hovered stacked live tool row #2")
	}

	// Clicking row #2 expands ONLY row #2 independently (rows 0, 1, 3 stay collapsed).
	updated, _ = m.Update(tea.MouseMsg{X: 12, Y: row2Y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.isLiveToolExpanded(1, 2) {
		t.Fatalf("expected live tool row #2 to expand on click")
	}
	if m.isLiveToolExpanded(1, 0) || m.isLiveToolExpanded(1, 1) || m.isLiveToolExpanded(1, 3) {
		t.Fatalf("expanding row #2 must not expand sibling live tool rows")
	}
	afterRow2 := stripOSCAndCSI(m.viewport.View())
	if !strings.Contains(afterRow2, "find . -path") {
		t.Fatalf("expected row #2 snippet visible after clicking row #2, got:\n%s", afterRow2)
	}
	if strings.Contains(afterRow2, "local.readFile('README.md')") {
		t.Fatalf("expected row #1 snippet to stay hidden while only row #2 is expanded, got:\n%s", afterRow2)
	}

	// Clicking row #3 (shifted downward after row #2 expanded!) independently expands row #3 as well.
	row3Y := m.bodyTopY() + m.streamToolLines[3].Start - m.viewport.YOffset
	updated, _ = m.Update(tea.MouseMsg{X: 12, Y: row3Y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.isLiveToolExpanded(1, 3) || !m.isLiveToolExpanded(1, 2) {
		t.Fatalf("expected both row #2 and row #3 independently expanded")
	}
}

func TestFixedHeightPaletteAndOverlayDiscreteScrollHaptics(t *testing.T) {
	th := DefaultTheme()
	var items []PaletteItem
	for i := 0; i < 24; i++ {
		items = append(items, PaletteItem{
			Group:   "Model",
			Label:   "model-item-" + string(rune('a'+i)),
			Detail:  "included",
			Kind:    "select_model",
			Payload: "model-" + string(rune('a'+i)),
		})
	}

	p := PaletteState{Open: true, Items: items, Cursor: 0}
	_, boxH0, _, startY0, _, _ := paletteLayout(&p, 110, 34)
	rendered0 := RenderPaletteBox(th, &p, 110, 34, "")
	h0 := lipgloss.Height(rendered0)

	// Scroll to middle and bottom: boxH, startY, and rendered height MUST stay identical.
	for _, cursor := range []int{0, 5, 14, 20, 23} {
		p.Cursor = cursor
		_, bh, _, sy, _, _ := paletteLayout(&p, 110, 34)
		rh := lipgloss.Height(RenderPaletteBox(th, &p, 110, 34, ""))
		if bh != boxH0 || sy != startY0 || rh != h0 {
			t.Fatalf("palette height/position jumped at cursor=%d: got (boxH=%d startY=%d renderedH=%d), want (%d,%d,%d)",
				cursor, bh, sy, rh, boxH0, startY0, h0)
		}
	}
	// Verify bottom scroll footer shows ↑ N above when scrolled down.
	p.Cursor = 23
	if !strings.Contains(stripOSCAndCSI(RenderPaletteBox(th, &p, 110, 34, "")), "↑") {
		t.Fatalf("expected upward overflow indicator in scrolled palette footer")
	}

	// Filter to 2 items and 0 items: boxH, startY, and rendered height MUST stay identical.
	for _, query := range []string{"model-item-a", "zzzz-no-match"} {
		p.Query = query
		p.Cursor = 0
		_, bh, _, sy, _, _ := paletteLayout(&p, 110, 34)
		rh := lipgloss.Height(RenderPaletteBox(th, &p, 110, 34, ""))
		if bh != boxH0 || sy != startY0 || rh != h0 {
			t.Fatalf("palette height/position jumped for query=%q: got (boxH=%d startY=%d renderedH=%d), want (%d,%d,%d)",
				query, bh, sy, rh, boxH0, startY0, h0)
		}
	}

	// Verify discrete overlay scroll haptics + one-shot edge + stationary silence across Ctrl+K, Ctrl+/, Ctrl+U.
	now := time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
	var fired []int
	he := NewHapticsEngine(config.DefaultHapticsConfig())
	he.nowFn = func() time.Time { return now }
	he.performFn = func(pattern int) bool {
		fired = append(fired, pattern)
		return true
	}

	m := NewModel(nil, "")
	m.haptics = he
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 22})
	m = updated.(Model)

	// 1. Ctrl+K Picker: keyboard down + wheel down + edge arrival + stationary silence.
	m.palette = PaletteState{Open: true, Items: items[:4], Cursor: 0}
	// Row 0 -> 1 (not edge): light scroll_boundary (0).
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if len(fired) != 1 || fired[0] != 0 {
		t.Fatalf("expected light scroll_boundary (0) moving palette 0->1, got %v", fired)
	}
	// Advance 20ms (< 60ms throttle): row 1 -> 2 must be throttled.
	now = now.Add(20 * time.Millisecond)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if len(fired) != 1 {
		t.Fatalf("expected <60ms movement to be throttled, got %v", fired)
	}
	// Advance 200ms and move 2 -> 3 (bottom edge): one-shot strong scroll_edge (2).
	now = now.Add(200 * time.Millisecond)
	updated, _ = m.Update(tea.MouseMsg{X: 50, Y: 10, Button: tea.MouseButtonWheelDown})
	m = updated.(Model)
	if len(fired) != 2 || fired[1] != 2 {
		t.Fatalf("expected strong scroll_edge (2) landing at bottom of palette, got %v", fired)
	}
	// Repeated wheel down + key down parked at bottom edge: ZERO haptics!
	now = now.Add(500 * time.Millisecond)
	updated, _ = m.Update(tea.MouseMsg{X: 50, Y: 10, Button: tea.MouseButtonWheelDown})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if len(fired) != 2 {
		t.Fatalf("expected 0 haptics when stationary at bottom edge, got %v", fired)
	}

	// 2. Ctrl+/ Shortcuts overlay on compact height where scrolling overflows: key down + wheel up to top edge.
	m.palette.Open = false
	m.shortcutsOpen = true
	m.shortcutsScroll = 0
	fired = nil
	now = now.Add(300 * time.Millisecond)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.shortcutsScroll == 0 || len(fired) != 1 || fired[0] != 0 {
		t.Fatalf("expected shortcuts key down to scroll and fire light (0), scroll=%d fired=%v", m.shortcutsScroll, fired)
	}
	now = now.Add(300 * time.Millisecond)
	updated, _ = m.Update(tea.MouseMsg{X: 50, Y: 10, Button: tea.MouseButtonWheelUp})
	m = updated.(Model)
	if m.shortcutsScroll != 0 || len(fired) != 2 || fired[1] != 2 {
		t.Fatalf("expected shortcuts wheel up to hit top edge with strong (2), scroll=%d fired=%v", m.shortcutsScroll, fired)
	}
	// Stationary wheel up at top edge -> silent.
	now = now.Add(500 * time.Millisecond)
	updated, _ = m.Update(tea.MouseMsg{X: 50, Y: 10, Button: tea.MouseButtonWheelUp})
	m = updated.(Model)
	if len(fired) != 2 {
		t.Fatalf("expected stationary shortcuts top-edge silence, got %v", fired)
	}
}
