package tui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/muesli/termenv"
)

func TestPerItemToolExpansionLiveClickAndCtrlO(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)

	m.items = []ChatItem{
		{
			Role: "assistant",
			Text: "Earlier reply.",
			ToolTraces: []engine.ToolTrace{
				{Name: "execute_code", Arguments: json.RawMessage(`{"code":"const earlier = 1;"}`), Output: "1", DurationMs: 12},
			},
		},
		{Role: "user", Text: "Run a live check"},
		{
			Role:      "assistant",
			Streaming: true,
			StartedAt: time.Now(),
			ToolTraces: []engine.ToolTrace{
				{
					ToolCallID: "live-1",
					Name:       "execute_code",
					Arguments:  json.RawMessage(`{"code":"return local.readFile('go.mod');"}`),
				},
			},
			ToolStarts: []time.Time{time.Now()},
		},
	}
	m.refreshViewportContent()

	if len(m.streamToolLines) != 2 {
		t.Fatalf("expected 2 tool zones (item 0 + live item 2), got %+v", m.streamToolLines)
	}
	if m.streamToolLines[0].ItemIdx != 0 || m.streamToolLines[1].ItemIdx != 2 {
		t.Fatalf("expected ItemIdx 0 and 2, got %+v", m.streamToolLines)
	}

	// Clicking the live streaming tool block (item #2) expands ONLY item #2 in-place and NEVER expands item #0.
	liveZone := m.streamToolLines[1]
	clickY := m.bodyTopY() + liveZone.Start - m.viewport.YOffset
	updated, _ = m.Update(tea.MouseMsg{X: 10, Y: clickY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)

	if m.isItemExpanded(0) {
		t.Fatalf("clicking live item #2 must NOT expand earlier item #0")
	}
	if !m.isLiveToolExpanded(2, 0) {
		t.Fatalf("clicking live item #2 tool row #0 must expand row #0")
	}
	vp := stripOSCAndCSI(m.viewport.View())
	if !strings.Contains(vp, "local.readFile('go.mod')") {
		t.Fatalf("expected expanded live tool block to reveal inline snippet, got:\n%s", vp)
	}
	if strings.Contains(vp, "const earlier = 1;") {
		t.Fatalf("expected earlier item #0 to stay collapsed without leaking its snippet, got:\n%s", vp)
	}

	// Pressing Ctrl+O toggles global toolsExpanded and clears per-item overrides cleanly.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	if !m.toolsExpanded || !m.isItemExpanded(0) || !m.isItemExpanded(2) {
		t.Fatalf("expected Ctrl+O to expand all items together")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	if m.toolsExpanded || m.isItemExpanded(0) || m.isItemExpanded(2) {
		t.Fatalf("expected second Ctrl+O to collapse all items together")
	}
}

func TestLiveToolStartDeduplicationResultCheckmarkAndHumanizeLabels(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)
	m.streaming = true
	m.items = []ChatItem{{Role: "assistant", Streaming: true, StartedAt: time.Now()}}

	// Duplicate tool_start with same ToolCallID updates in-place instead of appending spinning duplicates.
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:      "tool_start",
		ToolCallID: "tc-42",
		ToolName:   "execute_code",
	}})
	m = updated.(Model)
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:      "tool_start",
		ToolCallID: "tc-42",
		ToolName:   "execute_code",
		ToolArgs:   `{"code":"return local.readFile('README.md');"}`,
	}})
	m = updated.(Model)

	if len(m.items[0].ToolTraces) != 1 {
		t.Fatalf("expected duplicate ToolCallID to update in-place (1 trace), got %d", len(m.items[0].ToolTraces))
	}
	if !strings.Contains(string(m.items[0].ToolTraces[0].Arguments), "README.md") {
		t.Fatalf("expected updated arguments on deduplicated trace, got %s", string(m.items[0].ToolTraces[0].Arguments))
	}

	// Empty tool_result matches by ToolCallID and flips spinner to ✓ cleanly.
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:      "tool_result",
		ToolCallID: "tc-42",
		ToolName:   "execute_code",
		ToolResult: "",
	}})
	m = updated.(Model)
	if m.items[0].ToolTraces[0].Output != "done" || m.items[0].ToolTraces[0].DurationMs <= 0 {
		t.Fatalf("expected empty tool_result to mark Output='done' and positive DurationMs, got %+v", m.items[0].ToolTraces[0])
	}
	vp := stripOSCAndCSI(m.viewport.View())
	if !strings.Contains(vp, "✓") || !strings.Contains(vp, "local README.md") {
		t.Fatalf("expected ✓ checkmark with completed label in live stream, got:\n%s", vp)
	}

	// humanizeToolLabel preserves descriptive non-generic names and only falls back for generic execute_code.
	if got := humanizeToolLabel(engine.ToolTrace{Name: "mcp__flux__get_kustomizations"}, false); got != "get kustomizations" {
		t.Fatalf("expected humanized descriptive MCP name 'get kustomizations', got %q", got)
	}
	if got := humanizeToolLabel(engine.ToolTrace{Name: "Read repository status"}, false); got != "Read repository status" {
		t.Fatalf("expected descriptive ACP title preserved, got %q", got)
	}
	if got := humanizeToolLabel(engine.ToolTrace{Name: "pantheon__execute_code"}, false); got != "Running Code Mode script" {
		t.Fatalf("expected generic execute_code fallback, got %q", got)
	}

	// extractTraceSnippet suppresses literal null / {} / [] so expanded tool blocks stay clean.
	for _, raw := range []string{"", "null", " null ", "{}", "[]"} {
		if got := extractTraceSnippet(engine.ToolTrace{Arguments: json.RawMessage(raw)}); got != "" {
			t.Fatalf("extractTraceSnippet(%q) = %q, want empty string", raw, got)
		}
	}
	if got := extractTraceSnippet(engine.ToolTrace{Arguments: json.RawMessage(`{"code":"return 1;"}`)}); got != "return 1;" {
		t.Fatalf("extractTraceSnippet code = %q, want 'return 1;'", got)
	}
}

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
