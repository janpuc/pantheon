package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
)

// TestDumpScreens writes plain text frames of the main TUI states to $PANTHEON_TUI_DUMP, so a
// design change can be reviewed screen by screen without a server or a model. Skipped otherwise.
func TestDumpScreens(t *testing.T) {
	dir := os.Getenv("PANTHEON_TUI_DUMP")
	if dir == "" {
		t.Skip("set PANTHEON_TUI_DUMP to a directory to write the frames")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dump := func(name string, m Model) {
		frame := strings.Join(strippedLines(m), "\n")
		if err := os.WriteFile(filepath.Join(dir, name+".txt"), []byte(frame+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	args := func(v map[string]any) json.RawMessage { b, _ := json.Marshal(v); return b }
	conversation := func(m Model) Model {
		m.status = &StatusPayload{Version: "v2.4.1", ForegroundModel: "alibaba/deepseek-v4.1-flash"}
		m.items = []ChatItem{
			{Role: "user", Text: "Why does the todo test fail on PATCH?", CreatedAt: testClock},
			{
				Role: "assistant", Model: "alibaba/deepseek-v4.1-flash", WorkRole: "chat", CreatedAt: testClock,
				InputTokens: 12840, CachedTokens: 11020, OutputTokens: 412, DurationMs: 6200,
				Text: "The handler returns 400 for an unknown id because it parses the body before it looks the todo up.\n\nSwap the two steps in `server.go` so a missing todo answers 404 first.",
				ToolTraces: []engine.ToolTrace{
					{Name: "read_file", Arguments: args(map[string]any{"path": "server.go"}), Output: "package main\n...", DurationMs: 12},
					{Name: "run", Arguments: args(map[string]any{"command": "go test ./..."}), Output: "--- FAIL: TestPatchUnknown (0.00s)\n    server_test.go:88: got 400, want 404\nFAIL", DurationMs: 1840, IsError: true},
					{Name: "grep", Arguments: args(map[string]any{"pattern": "func handlePatch"}), Output: "server.go:61:func handlePatch(w http.ResponseWriter, r *http.Request) {", DurationMs: 8},
				},
			},
			{Role: "user", Text: "Fix it", CreatedAt: testClock},
			{Role: "assistant", Model: "alibaba/deepseek-v4.1-flash", WorkRole: "chat", Streaming: true, StartedAt: testClock.Add(-4 * time.Second), Text: "Moving the lookup above the body parse"},
		}
		m.streaming = true
		m.refreshViewportContent()
		m.viewport.GotoBottom()
		return m
	}
	for _, size := range [][2]int{{120, 36}, {80, 24}} {
		w, h := size[0], size[1]
		suffix := "-" + strings.Join([]string{itoa(w), itoa(h)}, "x")
		m := testModel(t, w, h)
		dump("home"+suffix, m)
		m = conversation(testModel(t, w, h))
		dump("conversation"+suffix, m)
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyF1})
		dump("keys"+suffix, next.(Model))
		next, _ = testModel(t, w, h).Update(tea.KeyMsg{Type: tea.KeyCtrlP})
		dump("picker"+suffix, next.(Model))
		done := conversation(testModel(t, w, h))
		done.items = done.items[:2]
		done.streaming = false
		done.refreshViewportContent()
		dump("done"+suffix, done)
		next, _ = done.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
		dump("unfolded"+suffix, next.(Model))
		slash := testModel(t, w, h)
		slash.composer.SetValue("/")
		slash.syncComposerHeight()
		slash.resizeLayout()
		dump("slash"+suffix, slash)
		work := conversation(testModel(t, w, h))
		work.streaming = false
		work.items = work.items[:2]
		started := testClock.Add(-90 * time.Second)
		work.forgeChanges = []brain.ForgeChange{
			{ID: "c1", SpaceID: "todo", DisplayID: "#3", Number: 3, Title: "Answer 404 for a missing todo", Status: brain.ForgeStatusForging, StatusChangedAt: &started, Additions: 12, Deletions: 4},
			{ID: "c2", SpaceID: "todo", DisplayID: "#2", Number: 2, Title: "Add a due date to todos", Status: brain.ForgeStatusGate},
			{ID: "c3", SpaceID: "todo", DisplayID: "#1", Number: 1, Title: "First version of the todo API", Status: brain.ForgeStatusLanded, Additions: 240},
		}
		work.refreshViewportContent()
		work.resizeLayout()
		dump("work"+suffix, work)
		work.activeTab = TabChanges
		dump("changes"+suffix, work)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
