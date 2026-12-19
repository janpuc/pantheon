package tui

import (
	"encoding/json"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/engine"
)

// TestFooterStaysQuietWhereTheScreenNamesItsKeys checks that the footer shows no key hints
// under the basilica, which teaches the keys itself, or under an overlay, whose header names
// its own keys. Each hint shows once.
func TestFooterStaysQuietWhereTheScreenNamesItsKeys(t *testing.T) {
	for _, overlay := range []string{"", "picker", "keys", "usage"} {
		m := testModel(t, 120, 36)
		if overlay != "" {
			m.openOverlay(overlay)
		}
		if footer := stripOSCAndCSI(m.renderStatusRow(80)); strings.Contains(footer, "Esc") {
			t.Fatalf("unexpected key hints in the Stream: %q", footer)
		}
	}
}

// TestFoldedTurnKeepsItsFailedCallVisible checks that a folded turn still draws a failed
// tool call with the line that says why, and counts the failure in its meta row.
func TestFoldedTurnKeepsItsFailedCallVisible(t *testing.T) {
	m := testModel(t, 120, 36)
	args, _ := json.Marshal(map[string]any{"command": "go test ./..."})
	m.items = []ChatItem{
		{Role: "user", Text: "Why does the test fail?"},
		{Role: "assistant", Text: "The handler parses the body first.", Model: "fast", DurationMs: 900, ToolTraces: []engine.ToolTrace{
			{Name: "read_file", Arguments: json.RawMessage(`{"path":"server.go"}`), Output: "package main", DurationMs: 12},
			{Name: "run", Arguments: args, Output: "--- FAIL: TestPatch (0.00s)\n    server_test.go:88: got 400, want 404\nFAIL", DurationMs: 1800, IsError: true},
		}},
	}
	m.refreshViewportContent()
	view := ansi.Strip(m.View())
	for _, want := range []string{"2 tools, 1 failed", "✕ run", "go test ./...", "↳ server_test.go:88: got 400, want 404"} {
		if !strings.Contains(view, want) {
			t.Fatalf("expected %q in the folded turn, got:\n%s", want, view)
		}
	}
	if strings.Contains(view, "read_file") {
		t.Fatalf("expected the successful call to stay folded, got:\n%s", view)
	}
}

// TestFoldedTurnCountsFailuresItDoesNotDraw checks that a folded turn with many failed calls
// draws the first three and says how many more failed.
func TestFoldedTurnCountsFailuresItDoesNotDraw(t *testing.T) {
	m := testModel(t, 120, 40)
	var traces []engine.ToolTrace
	for i := range 4 {
		traces = append(traces, engine.ToolTrace{Name: "run", Arguments: json.RawMessage(`{"command":"make ` + string(rune('a'+i)) + `"}`), Output: "error: boom", DurationMs: 100, IsError: true})
	}
	m.items = []ChatItem{{Role: "user", Text: "Build it"}, {Role: "assistant", Text: "It did not build.", Model: "fast", DurationMs: 900, ToolTraces: traces}}
	m.refreshViewportContent()
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "4 tools, 4 failed") || !strings.Contains(view, "+1 more failed") || strings.Count(view, "✕ run") != 3 {
		t.Fatalf("expected three failed calls and a counter for the fourth, got:\n%s", view)
	}
}

func TestEmptyCanvasReturnsWithoutKeyHints(t *testing.T) {
	m := testModel(t, 120, 36)
	if view := ansi.Strip(m.View()); strings.Contains(view, "/keys") || !strings.Contains(view, "░▒▓█▓▒░") {
		t.Fatal("expected the basilica without hints")
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlP})
	m = next.(Model)
	view := ansi.Strip(m.View())
	if strings.Contains(view, "/keys") || !strings.Contains(view, "░▒▓█▓▒░") {
		t.Fatalf("expected the basilica without its key line under the Picker, got:\n%s", view)
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if view := ansi.Strip(m.View()); strings.Contains(view, "/keys") || !strings.Contains(view, "░▒▓█▓▒░") {
		t.Fatal("expected the basilica without hints after Esc")
	}
}
