package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestStreamThinkingRenderedOnceAndClickablePerItem(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)

	m.streaming = true
	m.streamStart = time.Now().Add(-3 * time.Second)
	m.items = []ChatItem{
		{
			Role:            "assistant",
			Text:            "Earlier answer.",
			Thinking:        "Earlier secret reasoning line for item zero.",
			ThinkDurationMs: 2100,
		},
		{Role: "user", Text: "Analyze this live"},
		{
			Role:      "assistant",
			Streaming: true,
			StartedAt: time.Now().Add(-3 * time.Second),
		},
	}
	m.refreshViewportContent()

	// 1. In thinking phase with no text/tools yet, "Thinking" must appear EXACTLY ONCE (never 2x).
	vpBefore := stripOSCAndCSI(m.viewport.View())
	if got := strings.Count(vpBefore, "Thinking"); got != 1 {
		t.Fatalf("expected 'Thinking' exactly once in viewport, got %d:\n%s", got, vpBefore)
	}

	// 2. Receive live thought_delta SSE chunks via handleStreamChunk.
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{Event: "thought", Text: "Checking live cluster pods.\n"}})
	m = updated.(Model)
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{Event: "thought", Text: "Comparing replicas across nodes."}})
	m = updated.(Model)

	vpCollapsed := stripOSCAndCSI(m.viewport.View())
	if got := strings.Count(vpCollapsed, "Thinking"); got != 1 {
		t.Fatalf("expected 'Thinking' exactly once while thought chunks stream, got %d:\n%s", got, vpCollapsed)
	}
	if strings.Contains(vpCollapsed, "Earlier secret reasoning line") {
		t.Fatalf("item #0 thinking must remain collapsed by default, got:\n%s", vpCollapsed)
	}

	// Find thinking hit zones for item 0 and live item 2.
	var zone0, zone2 *LineRange
	for i := range m.streamToolLines {
		z := &m.streamToolLines[i]
		if z.Kind == "thinking" && z.ItemIdx == 0 {
			zone0 = z
		}
		if z.Kind == "thinking" && z.ItemIdx == 2 {
			zone2 = z
		}
	}
	if zone0 == nil || zone2 == nil {
		t.Fatalf("expected thinking hit zones for items 0 and 2, got %+v", m.streamToolLines)
	}

	// 3. Clicking live item #2 thinking zone expands ONLY item #2 live reasoning text.
	clickY := m.bodyTopY() + zone2.Start - m.viewport.YOffset
	updated, _ = m.Update(tea.MouseMsg{X: 10, Y: clickY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)

	if m.isItemThinkingExpanded(0) {
		t.Fatalf("clicking live item #2 thinking must NOT expand item #0")
	}
	if !m.isItemThinkingExpanded(2) {
		t.Fatalf("clicking live item #2 thinking must expand item #2")
	}
	vpExpanded := stripOSCAndCSI(m.viewport.View())
	if !strings.Contains(vpExpanded, "Checking live cluster pods.") || !strings.Contains(vpExpanded, "Comparing replicas across nodes.") {
		t.Fatalf("expected expanded live thinking text in viewport, got:\n%s", vpExpanded)
	}
	if strings.Contains(vpExpanded, "Earlier secret reasoning line") {
		t.Fatalf("item #0 thinking must still stay collapsed, got:\n%s", vpExpanded)
	}

	// 4. First text delta freezes ThinkDurationMs and switches Thinking -> Thought cleanly.
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{Event: "delta", Text: "Replicas look healthy."}})
	m = updated.(Model)
	if m.items[2].ThinkDurationMs <= 0 {
		t.Fatalf("expected positive ThinkDurationMs once reply delta arrives, got %d", m.items[2].ThinkDurationMs)
	}

	// 5. Ctrl+O toggles both tools and thinking cleanly and clears overrides.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	if !m.isItemThinkingExpanded(0) || !m.isItemThinkingExpanded(2) {
		t.Fatalf("expected Ctrl+O to expand all thinking blocks")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	if m.isItemThinkingExpanded(0) || m.isItemThinkingExpanded(2) {
		t.Fatalf("expected second Ctrl+O to collapse all thinking blocks")
	}
}

func TestClientStreamChatDecodesThoughtSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: start\ndata: {\"model\":\"test-model\"}\n\n")
		_, _ = fmt.Fprint(w, "event: thought\ndata: {\"text\":\"Weighing options.\"}\n\n")
		_, _ = fmt.Fprint(w, "event: delta\ndata: {\"text\":\"Answer.\"}\n\n")
		_, _ = fmt.Fprint(w, "event: done\ndata: {\"text\":\"Answer.\",\"thinking\":\"Weighing options.\",\"model\":\"test-model\"}\n\n")
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "")
	ch := c.StreamChat(context.Background(), "", "hi", "", false, nil)
	var gotThought string
	var gotFinalThinking string
	for chunk := range ch {
		if chunk.Event == "thought" {
			gotThought += chunk.Text
		}
		if chunk.Event == "done" && chunk.Final != nil {
			gotFinalThinking = chunk.Final.Thinking
		}
	}
	if gotThought != "Weighing options." {
		t.Fatalf("gotThought = %q, want %q", gotThought, "Weighing options.")
	}
	if gotFinalThinking != "Weighing options." {
		t.Fatalf("gotFinalThinking = %q, want %q", gotFinalThinking, "Weighing options.")
	}
}
