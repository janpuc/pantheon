package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/config"
)

// streamOpts returns the render options of a deterministic transcript render.
func streamOpts() StreamRenderOptions {
	return StreamRenderOptions{
		Width: 100, Height: 36, Now: testClock, Keys: config.DefaultKeyMap(),
		ModelName: func(model string) string { return model },
	}
}

func TestStreamKeepsReplyMetaAtCompactHeights(t *testing.T) {
	m := testModel(t, 50, 10)
	m.items = []ChatItem{{Role: "assistant", Text: "Done.", Model: "Local model", DurationMs: 6500, OutputTokens: 9, Thinking: "Thought"}}
	m.refreshViewportContent()
	for _, size := range [][2]int{{50, 15}, {60, 18}, {80, 24}} {
		next, _ := m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		m = next.(Model)
		view := ansi.Strip(m.View())
		if !strings.Contains(view, "Local model  6.5s  9 tok  thought") {
			t.Errorf("%v: missing reply meta in %s", size, view)
		}
		if size[0] == 80 && !strings.Contains(view, "^D quit") {
			t.Errorf("missing idle quit hint in %s", view)
		}
	}
}

// TestUserPromptCostsOneRowPerLineOfText checks the height of a prompt.
func TestUserPromptCostsOneRowPerLineOfText(t *testing.T) {
	items := []ChatItem{{Role: "user", Text: "line one\nline two\nline three"}}
	doc, _, _, _ := renderStreamDocument(ThemeByName("dark"), items, streamOpts())
	lines := strings.Split(ansi.Strip(doc), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected one row per line of text, got %d rows:\n%s", len(lines), doc)
	}
	for i, want := range []string{"line one", "line two", "line three"} {
		if !strings.Contains(lines[i], want) {
			t.Fatalf("expected row %d to carry %q, got %q", i, want, lines[i])
		}
	}
}

// TestSpaceChangePrintsTheDividerOnce checks the divider between two Spaces.
func TestSpaceChangePrintsTheDividerOnce(t *testing.T) {
	items := []ChatItem{
		{Role: "user", Text: "first", ProjectID: "alpha"},
		{Role: "user", Text: "second", ProjectID: "beta"},
	}
	doc, _, _, _ := renderStreamDocument(ThemeByName("dark"), items, streamOpts())
	out := ansi.Strip(doc)
	if n := strings.Count(out, "now in beta"); n != 1 {
		t.Fatalf("expected one divider for the Space change, got %d:\n%s", n, out)
	}
}

// TestFinishedReplyHasTheMetaLine checks the meta line of a finished reply.
func TestFinishedReplyHasTheMetaLine(t *testing.T) {
	items := []ChatItem{{
		Role: "assistant", Text: "the answer", Model: "test/model",
		DurationMs: 1500, OutputTokens: 33,
	}}
	doc, _, _, _ := renderStreamDocument(ThemeByName("dark"), items, streamOpts())
	out := ansi.Strip(doc)
	if !strings.Contains(out, "1.5s") {
		t.Fatalf("expected the meta line to carry the duration, got:\n%s", out)
	}
	if !strings.Contains(out, "33 tok") {
		t.Fatalf("expected the meta line to carry the token count, got:\n%s", out)
	}
	if !strings.Contains(out, "test/model") {
		t.Fatalf("expected the meta line to name the model, got:\n%s", out)
	}
}

// TestCancelledReplyHasTheInterruptedMarker checks the marker of an interrupted reply.
func TestCancelledReplyHasTheInterruptedMarker(t *testing.T) {
	items := []ChatItem{{
		Role: "assistant", Text: "half an answer", Model: "test/model",
		Cancelled: true, CancelledAfter: 5 * time.Second,
	}}
	doc, _, _, _ := renderStreamDocument(ThemeByName("dark"), items, streamOpts())
	out := ansi.Strip(doc)
	if !strings.Contains(out, "interrupted") {
		t.Fatalf("expected the interrupted marker, got:\n%s", out)
	}
	if !strings.Contains(out, "0:05") {
		t.Fatalf("expected the marker to name the moment, got:\n%s", out)
	}
	if !strings.Contains(out, "nothing after this point was sent") {
		t.Fatalf("expected the marker to say what was lost, got:\n%s", out)
	}
}

// TestErrorItemRendersWhatHappenedWhatSurvivedAndWhatToDo checks the three row error.
func TestErrorItemRendersWhatHappenedWhatSurvivedAndWhatToDo(t *testing.T) {
	items := []ChatItem{{
		Role: "error", Text: "The reply was lost", Survived: "Your draft is safe",
		Advice: "Try again in a moment", ErrRetryable: true, ErrDetail: "upstream timeout",
	}}
	doc, _, _, _ := renderStreamDocument(ThemeByName("dark"), items, streamOpts())
	out := ansi.Strip(doc)
	for _, want := range []string{"The reply was lost", "Your draft is safe", "Try again in a moment", "retry"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected the error to carry %q, got:\n%s", want, out)
		}
	}
}

// TestCodeBlockHasACopyZoneWithTheCleanCode checks the copy zone of a code block.
func TestCodeBlockHasACopyZoneWithTheCleanCode(t *testing.T) {
	items := []ChatItem{{
		Role: "assistant", Model: "test/model",
		Text: "Here is the code:\n\n```go\npackage main\n\nfunc main() {}\n```\n",
	}}
	_, zones, _, _ := renderStreamDocument(ThemeByName("dark"), items, streamOpts())
	var codeZone *LineRange
	for i := range zones {
		if zones[i].Kind == "code" {
			codeZone = &zones[i]
		}
	}
	if codeZone == nil {
		t.Fatalf("expected a code zone, got %+v", zones)
	}
	want := "package main\n\nfunc main() {}"
	if codeZone.Ref != want {
		t.Fatalf("expected the clean code %q, got %q", want, codeZone.Ref)
	}
}

// TestTranscriptFocusMarksTheFocusedBlock checks the block cursor.
func TestTranscriptFocusMarksTheFocusedBlock(t *testing.T) {
	items := []ChatItem{
		{Role: "user", Text: "first"},
		{Role: "assistant", Text: "second", Model: "test/model"},
	}
	opts := streamOpts()
	opts.FocusedIdx = 1
	doc, _, _, _ := renderStreamDocument(ThemeByName("dark"), items, opts)
	out := ansi.Strip(doc)
	if !strings.Contains(out, "┃") {
		t.Fatalf("expected the focused block to carry the cursor, got:\n%s", out)
	}
}

func TestLiveStreamLocalWritesNoSystemSplitNoStuckSpinnersAndCleanNotice(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)

	m.streaming = true
	m.items = []ChatItem{
		{Role: "user", Text: "Build todo-go"},
		{Role: "assistant", Streaming: true, StartedAt: time.Now()},
	}

	// 1. Live tool_start for writeFile + internal ACP update_steps (which must be filtered out!).
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:      "tool_start",
		ToolCallID: "tc-1",
		ToolName:   "execute_code",
		ToolArgs:   `{"code":"local.writeFile('go.mod', 'module todo')"}`,
	}})
	m = updated.(Model)

	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:      "tool_start",
		ToolCallID: "tc-internal",
		ToolName:   "Run update steps",
		ToolArgs:   `{}`,
	}})
	m = updated.(Model)

	// 2. Mid-stream bridge write notice arrives BEFORE tool_result: must NOT split m.items with a system item!
	updated, _ = m.Update(bridgeEventMsg{ev: LocalBridgeEvent{
		WriteNotice: "Updated 3 files (+120 -0)",
		WrittenFiles: []LocalWriteSummary{
			{Path: "go.mod", Added: 3, Removed: 0},
			{Path: "cmd/todo/main.go", Added: 80, Removed: 0},
			{Path: "cmd/todo/main_test.go", Added: 37, Removed: 0},
		},
	}})
	m = updated.(Model)

	if len(m.items) != 2 {
		t.Fatalf("mid-stream write notice must NOT append system ChatItem into m.items, got len=%d (%+v)", len(m.items), m.items)
	}
	for _, it := range m.items {
		if it.Role == "system" {
			t.Fatalf("unexpected system ChatItem during live stream: %+v", it)
		}
	}

	// 3. tool_result arrives for tc-1 and matches cleanly without leaving tc-1 stuck spinning.
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:      "tool_result",
		ToolCallID: "tc-1",
		ToolName:   "execute_code",
		ToolResult: `{"ok":true}`,
	}})
	m = updated.(Model)

	asst := m.items[1]
	if len(asst.ToolTraces) != 1 {
		t.Fatalf("expected strictly 1 visible tool trace (update_steps filtered out), got %+v", asst.ToolTraces)
	}
	if asst.ToolTraces[0].Output == "" || asst.ToolTraces[0].DurationMs <= 0 {
		t.Fatalf("expected tc-1 finalized cleanly with output and frozen duration, got %+v", asst.ToolTraces[0])
	}
	if len(asst.LocalWrites) != 3 {
		t.Fatalf("expected 3 local write summaries attached to streaming assistant item, got %+v", asst.LocalWrites)
	}

	vp := stripOSCAndCSI(m.viewport.View())
	if !strings.Contains(vp, "Wrote 3 files (+120 -0)") {
		t.Fatalf("expected consolidated write summary inside assistant turn, got:\n%s", vp)
	}
	if strings.Contains(strings.ToLower(vp), "update steps") {
		t.Fatalf("internal update_steps row must not render in viewport, got:\n%s", vp)
	}

	// 4. The notice slot carries the write summary.
	if !strings.Contains(m.notice, "Updated 3 files") {
		t.Fatalf("expected the notice to name the local writes, got %q", m.notice)
	}
}
