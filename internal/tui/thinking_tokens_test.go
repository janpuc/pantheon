package tui

import (
	"strings"
	"testing"
	"time"
)

// TestThoughtTokensShowTheProgressOfAHiddenThought checks that a model that hides its
// thinking text still shows that it thinks.
func TestThoughtTokensShowTheProgressOfAHiddenThought(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	m.streamStart = testClock.Add(-7 * time.Second)
	updated, _ := m.Update(streamChunkMsg{chunk: SSEChunk{Event: "thought", Tokens: 50}})
	m = updated.(Model)
	if len(m.items) == 0 {
		t.Fatal("expected a streaming item")
	}
	it := &m.items[len(m.items)-1]
	if it.ThinkTokens != 50 {
		t.Fatalf("expected the item to keep 50 thinking tokens, got %d", it.ThinkTokens)
	}
	if it.StartedAt.IsZero() {
		t.Fatal("expected the first thinking token to start the clock")
	}
	it.StartedAt = testClock.Add(-7 * time.Second)
	doc, _, _ := RenderStreamDocument(m.theme, m.items, StreamRenderOptions{Width: 120, Now: testClock, Keys: m.keys})
	plain := stripOSCAndCSI(doc)
	if !strings.Contains(plain, "▾ Thinking  0:07  about 50 tok") {
		t.Fatalf("expected the live thinking row with the token count, got:\n%s", plain)
	}
	if strings.Contains(plain, "▸ Thought") {
		t.Fatalf("expected the live row while the thought runs, got:\n%s", plain)
	}
	if label := m.currentRail().label; label != "Thinking" {
		t.Fatalf("expected the rail to say Thinking, got %q", label)
	}
}

// TestThoughtTokensFoldIntoTheFinishedThoughtRow checks that the thought ends as one
// row with its length.
func TestThoughtTokensFoldIntoTheFinishedThoughtRow(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	updated, _ := m.Update(streamChunkMsg{chunk: SSEChunk{Event: "thought", Tokens: 120}})
	m = updated.(Model)
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{Event: "delta", Text: "All good."}})
	m = updated.(Model)
	it := &m.items[len(m.items)-1]
	it.ThinkDurationMs = 7000
	doc, _, _ := RenderStreamDocument(m.theme, m.items, StreamRenderOptions{Width: 120, Now: testClock, Keys: m.keys})
	plain := stripOSCAndCSI(doc)
	if !strings.Contains(plain, "▸ Thought  7s") {
		t.Fatalf("expected the finished thought row, got:\n%s", plain)
	}
	if strings.Contains(plain, "about 120 tok") {
		t.Fatalf("expected the finished row to drop the token count, got:\n%s", plain)
	}
}

// TestDecodeSSEStreamKeepsATokenOnlyThought checks that the decoder does not drop a
// thought that carries no text.
func TestDecodeSSEStreamKeepsATokenOnlyThought(t *testing.T) {
	body := "event: thought\ndata: {\"text\":\"\",\"tokens\":50}\n\nevent: delta\ndata: {\"text\":\"All good.\"}\n\n"
	ch := make(chan SSEChunk, 8)
	received, terminal, err := decodeSSEStream(strings.NewReader(body), ch)
	if err != nil || !received || terminal {
		t.Fatalf("expected a live stream, got received=%v terminal=%v err=%v", received, terminal, err)
	}
	close(ch)
	var sawTokens bool
	for chunk := range ch {
		if chunk.Event == "thought" {
			if chunk.Text != "" {
				t.Fatalf("expected no text in the thought, got %q", chunk.Text)
			}
			if chunk.Tokens != 50 {
				t.Fatalf("expected 50 thinking tokens, got %d", chunk.Tokens)
			}
			sawTokens = true
		}
	}
	if !sawTokens {
		t.Fatal("expected the token only thought to reach the client")
	}
}
