package tui

import (
	"github.com/janpuc/pantheon/internal/usage"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
)

// isRuleRow reports whether a rendered line is only a horizontal rule.
func isRuleRow(plain string) bool {
	t := strings.TrimSpace(plain)
	if t == "" {
		return false
	}
	for _, r := range t {
		if r != '─' && r != ' ' {
			return false
		}
	}
	return true
}

// chromeGeometry finds the chrome rows of a rendered Stream frame. The header block sits
// at the top, the rail and the composer at the bottom of the body, and the status row last.
func chromeGeometry(t *testing.T, lines []string) (headerRows, statusRows int) {
	t.Helper()
	composer := -1
	for i, ln := range lines {
		if strings.Contains(ansi.Strip(ln), "Message Pantheon") {
			composer = i
			break
		}
	}
	if composer < 0 {
		t.Fatalf("no composer row found in the rendered frame")
	}
	headerRows = 1
	if len(lines) > 1 && isRuleRow(ansi.Strip(lines[1])) {
		headerRows = 2
	}
	statusRows = len(lines) - 1 - composer
	return headerRows, statusRows
}

func TestChromeRowBudgetInStream(t *testing.T) {
	cases := []struct {
		w, h       int
		wantChrome int
	}{
		{120, 36, 5},
		{80, 24, 4},
		{40, 10, 3},
	}
	for _, tc := range cases {
		m := testModel(t, tc.w, tc.h)
		lines := viewLines(m)
		if len(lines) != tc.h {
			t.Fatalf("%dx%d: expected %d rendered lines, got %d", tc.w, tc.h, tc.h, len(lines))
		}
		header, status := chromeGeometry(t, lines)
		chrome := header + 2 + status
		if chrome != tc.wantChrome {
			t.Fatalf("%dx%d: expected %d chrome rows, got %d", tc.w, tc.h, tc.wantChrome, chrome)
		}
	}
}

func TestViewAlwaysHasExactlyHeightLines(t *testing.T) {
	sizes := [][2]int{{160, 48}, {120, 36}, {80, 24}, {60, 18}, {50, 15}, {40, 10}}
	for _, sz := range sizes {
		m := testModel(t, sz[0], sz[1])
		m.items = []ChatItem{
			{Role: "user", Text: "hello there"},
			{Role: "assistant", Text: "hi", Model: "test/model", DurationMs: 900},
		}
		m.refreshViewportContent()
		if got := len(viewLines(m)); got != sz[1] {
			t.Fatalf("%dx%d: expected %d rendered lines, got %d", sz[0], sz[1], sz[1], got)
		}
	}
}

func TestNoRenderedLineIsWiderThanTheTerminal(t *testing.T) {
	sizes := [][2]int{{160, 48}, {120, 36}, {80, 24}, {60, 18}, {50, 15}, {40, 10}}
	states := []brain.ForgeChangeStatus{
		brain.ForgeStatusForging, brain.ForgeStatusFrozen, brain.ForgeStatusGate,
		brain.ForgeStatusConflict, brain.ForgeStatusReady, brain.ForgeStatusLanded,
		brain.ForgeStatusFailed, brain.ForgeStatusAbandoned,
	}
	for _, sz := range sizes {
		w, h := sz[0], sz[1]
		m := testModel(t, w, h)
		m.items = []ChatItem{
			{Role: "user", Text: "a long question about the router that needs several lines"},
			{Role: "assistant", Text: "a long answer that also needs several lines to be read", Model: "test/model", DurationMs: 1200, OutputTokens: 42},
		}
		m.refreshViewportContent()
		assertFrameFits(t, m, w, h)

		for _, status := range states {
			fm := m
			fm.applyForgeRows(testForgeRows())
			for i := range fm.forgeChanges {
				if fm.forgeChanges[i].Status == status {
					fm.items = append(fm.items, ChatItem{Role: "run_card", RunCard: &RunCardView{RunID: fm.forgeChanges[i].RunID, ChangeID: fm.forgeChanges[i].ID, State: "started"}})
				}
			}
			fm.refreshViewportContent()
			assertFrameFits(t, fm, w, h)
		}
	}
}

// assertFrameFits checks that every rendered line fits the terminal width and that the
// frame has exactly the height of the terminal.
func assertFrameFits(t *testing.T, m Model, w, h int) {
	t.Helper()
	lines := viewLines(m)
	if len(lines) != h {
		t.Fatalf("%dx%d: expected %d rendered lines, got %d", w, h, h, len(lines))
	}
	for i, ln := range lines {
		if got := ansi.StringWidth(ln); got > w {
			t.Fatalf("%dx%d: line %d is %d cells wide, limit is %d: %q", w, h, i, got, w, ansi.Strip(ln))
		}
	}
}

func TestOverlaysAndSidePeekNeverOverflowTheTerminal(t *testing.T) {
	sizes := [][2]int{{160, 48}, {120, 36}, {80, 24}, {60, 18}, {50, 15}, {40, 10}}
	for _, sz := range sizes {
		w, h := sz[0], sz[1]
		m := testModel(t, w, h)
		m.items = []ChatItem{{Role: "user", Text: "hello"}}
		m.refreshViewportContent()
		m.forgeChanges = testForgeChanges()
		m.applyForgeRows(testForgeRows())

		for _, overlay := range []string{"picker", "usage", "keys"} {
			om := m
			om.openOverlay(overlay)
			assertFrameFits(t, om, w, h)
		}
		pm := m
		pm.peek.Open, pm.peek.Input = true, "what changed"
		assertFrameFits(t, pm, w, h)
	}
}

func TestHeaderCountersAppearOnlyWhenNotZero(t *testing.T) {
	m := testModel(t, 120, 36)
	m.project = "demo"
	header := ansi.Strip(viewLines(m)[0])
	for _, word := range []string{"working", "waiting"} {
		if strings.Contains(header, word) {
			t.Fatalf("expected no %q counter on an idle header, got %q", word, header)
		}
	}

	m.forgeChanges = []brain.ForgeChange{
		{ID: "ch-run", Status: brain.ForgeStatusForging},
		{ID: "ch-gate", Status: brain.ForgeStatusGate},
		{ID: "ch-ready", Status: brain.ForgeStatusReady},
	}
	header = ansi.Strip(viewLines(m)[0])
	for _, word := range []string{"working", "waiting"} {
		if !strings.Contains(header, word) {
			t.Fatalf("expected the %q counter on the header, got %q", word, header)
		}
	}
}

func TestHeaderNamesTheMountedSpaceOrTheStream(t *testing.T) {
	m := testModel(t, 120, 36)
	if header := ansi.Strip(viewLines(m)[0]); !strings.Contains(header, "Stream") {
		t.Fatalf("expected the global header to say Stream, got %q", header)
	}
	m.project = "demo"
	header := ansi.Strip(viewLines(m)[0])
	if !strings.Contains(header, "demo") || strings.Contains(header, "Stream") || strings.Contains(header, "Forge") {
		t.Fatalf("expected the header to name only the mounted Space, got %q", header)
	}
}

func TestTooSmallTerminalShowsTheSizeMessage(t *testing.T) {
	for _, sz := range [][2]int{{39, 20}, {40, 9}, {30, 10}} {
		m := testModel(t, sz[0], sz[1])
		out := ansi.Strip(m.View())
		if !strings.Contains(out, "Pantheon needs 40x10") {
			t.Fatalf("%dx%d: expected the size message, got %q", sz[0], sz[1], out)
		}
	}
}

func TestFooterFollowsPaneModelAndActivePool(t *testing.T) {
	m := testModel(t, 120, 36)
	m.status = &StatusPayload{
		ForegroundModel: "sub/agy/claude-opus-5-5",
		Tanks: []EnrichedTank{
			{LogicalModel: "sub/agy/claude-opus-5-5", DisplayName: "opus-5.5 ultra", Pool: "google-claude-gpt", RemainingPct: 19, Windows: []usage.QuotaWindow{{Label: "week", RemainingPct: 19}}},
			{LogicalModel: "sub/claude/claude-opus-5-5", DisplayName: "opus-5.5", Pool: "claude", RemainingPct: 58, Windows: []usage.QuotaWindow{{Label: "week", RemainingPct: 58}}},
		},
		Quotas: []usage.PlanQuota{
			{Pool: "google-claude-gpt", Label: "Google AI Ultra", Status: usage.StatusOK},
			{Pool: "claude", Label: "Claude", Status: usage.StatusOK},
		},
	}
	if id := ansi.Strip(m.statusIdentity(100)); !strings.Contains(id, "opus-5.5 ultra") || !strings.Contains(id, "Google week 19% left") {
		t.Fatalf("default footer = %q", id)
	}
	m.paneModel = "sub/claude/claude-opus-5-5"
	id := ansi.Strip(m.statusIdentity(100))
	if strings.Contains(id, "opus-5.5 ultra") || strings.Contains(id, "Google") {
		t.Fatalf("pane model switch left stale server default in footer: %q", id)
	}
	if !strings.Contains(id, "opus-5.5") || !strings.Contains(id, "Claude week 58% left") {
		t.Fatalf("expected switched pane model and Claude pool in footer, got %q", id)
	}
}
