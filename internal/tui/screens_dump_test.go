//go:build e2e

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
		m.status = &StatusPayload{Version: "v2.6.2", ForegroundModel: "test/chat-model"}
		m.items = []ChatItem{
			{Role: "user", Text: "Why does the todo test fail on PATCH?", CreatedAt: testClock},
			{
				Role: "assistant", Model: "test/chat-model", WorkRole: "chat", CreatedAt: testClock,
				InputTokens: 12840, CachedTokens: 11020, OutputTokens: 412, DurationMs: 6200,
				Text: "The handler returns 400 for an unknown id because it parses the body before it looks the todo up.\n\nSwap the two steps in `server.go` so a missing todo answers 404 first.",
				ToolTraces: []engine.ToolTrace{
					{Name: "read_file", Arguments: args(map[string]any{"path": "server.go"}), Output: "package main\n...", DurationMs: 12},
					{Name: "run", Arguments: args(map[string]any{"command": "go test ./..."}), Output: "--- FAIL: TestPatchUnknown (0.00s)\n    server_test.go:88: got 400, want 404\nFAIL", DurationMs: 1840, IsError: true},
					{Name: "grep", Arguments: args(map[string]any{"pattern": "func handlePatch"}), Output: "server.go:61:func handlePatch(w http.ResponseWriter, r *http.Request) {", DurationMs: 8},
				},
			},
			{Role: "user", Text: "Fix it", CreatedAt: testClock},
			{Role: "assistant", Model: "test/chat-model", WorkRole: "chat", Streaming: true, StartedAt: testClock.Add(-4 * time.Second), Text: "Moving the lookup above the body parse"},
		}
		m.streaming = true
		m.refreshViewportContent()
		m.viewport.GotoBottom()
		return m
	}
	// The design mocks of plans/tui-v26-design.md, at their exact sizes.
	clock := func(w, h int, stage string) Model {
		m := testModel(t, w, h)
		m.project = "clock"
		m.status = &StatusPayload{ForegroundModel: "test/chat-model"}
		ask := "A one-page web app showing the current time in Kraków, New York and Tokyo, served by a tiny Go server on port 8080, with a test"
		card := func(key, state string) ChatItem {
			return ChatItem{Role: "run_card", RunCard: &RunCardView{RunID: "run-1", SpaceID: "clock", ChangeID: "ch-1", DisplayID: "#1", State: state, StartedAt: testClock.Add(-72 * time.Second), Model: "test/worker-model"}}
		}
		m.items = []ChatItem{{Role: "user", Text: ask, CreatedAt: testClock}, {Role: "assistant", Text: "A Go server with an html/template page and a test. Starting it now.", CreatedAt: testClock}}
		started := testClock.Add(-72 * time.Second)
		ch := brain.ForgeChange{ID: "ch-1", RunID: "run-1", SpaceID: "clock", Number: 1, Title: "Go world clock web app", StatusChangedAt: &started, Additions: 505}
		switch stage {
		case "working":
			ch.Status = brain.ForgeStatusForging
			m.items = append(m.items, card("a", "started"))
			m.applyForgeRows([]ForgeRow{{ForgeChange: ch, FileCount: 5, Model: "test/worker-model", Tokens: 8400, Checks: []brain.CheckFact{{Name: "tests", Status: "passed"}, {Name: "page preview", Status: "failed", Reason: "preview shows template text"}}}})
		case "landed":
			ch.Status, ch.PreviewURL = brain.ForgeStatusLanded, "https://pantheon.example.com/preview/chg-01MA6W2B"
			ms := int64(125000)
			m.items = append(m.items, card("a", "delivered"))
			m.applyForgeRows([]ForgeRow{{ForgeChange: ch, FileCount: 5, ElapsedMs: &ms, Checks: []brain.CheckFact{{Name: "tests", Status: "passed"}, {Name: "page preview", Status: "passed"}}}})
		}
		m.refreshViewportContent()
		m.viewport.GotoBottom()
		return m
	}
	dump("mock-empty-90x30", testModel(t, 90, 30))
	dump("mock-working-90x30", clock(90, 30, "working"))
	dump("mock-landed-180x60", clock(180, 60, "landed"))
	dump("mock-landed-90x60", clock(90, 60, "landed"))
	dump("mock-landed-60x24", clock(60, 24, "landed"))
	dump("mock-working-60x24", clock(60, 24, "working"))
	focused := clock(90, 30, "landed")
	focused.moveCard(1, true)
	dump("mock-focused-90x30", focused)
	dump("mock-agent-90x30", agentViewModel(t, 90, 30, 0))
	dump("mock-agent-60x24", agentViewModel(t, 60, 24, 0))
	dump("mock-agent-180x60", agentViewModel(t, 180, 60, 0))
	loc := clock(90, 30, "landed")
	loc.localOn, loc.herePath = true, "/home/user/dev/clock"
	loc.resizeLayout()
	loc.refreshViewportContent()
	dump("mock-local-90x30", loc)
	qm := clock(60, 24, "working")
	qm.blocked = []brain.BlockedItem{{ID: "q1", SpaceID: "clock", AgentID: "run-1", Kind: brain.KindQuestion, Title: "Follow the system theme until one is chosen?", Options: []string{"Yes", "No"}, Default: "Yes", OpenedAt: testClock}}
	qm.focusQuestion(0)
	dump("mock-question-60x24", qm)

	for _, size := range [][2]int{{120, 36}, {80, 24}} {
		w, h := size[0], size[1]
		suffix := "-" + strings.Join([]string{itoa(w), itoa(h)}, "x")
		m := testModel(t, w, h)
		dump("home"+suffix, m)
		m = conversation(testModel(t, w, h))
		dump("conversation"+suffix, m)
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlUnderscore})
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
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
