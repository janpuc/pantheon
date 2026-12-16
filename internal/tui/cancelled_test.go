package tui

import (
	"strings"
	"testing"
)

// TestCancelledEventEndsTheTurnWithoutAnErrorBlock checks that a cancelled turn ends
// like an interrupt.
func TestCancelledEventEndsTheTurnWithoutAnErrorBlock(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	updated, _ := m.Update(streamChunkMsg{chunk: SSEChunk{Event: "delta", Text: "Half an answer"}})
	m = updated.(Model)
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{Event: "cancelled"}})
	m = updated.(Model)
	if m.streaming {
		t.Fatal("expected the cancelled event to end the stream")
	}
	if len(m.items) != 1 {
		t.Fatalf("expected one reply, got %d items", len(m.items))
	}
	if !m.items[0].Cancelled {
		t.Fatal("expected the reply to be marked as cancelled")
	}
	if m.items[0].Role == "error" {
		t.Fatal("expected no error block for a cancelled turn")
	}
	doc, _, _ := RenderStreamDocument(m.theme, m.items, StreamRenderOptions{Width: 120, Now: testClock, Keys: m.keys})
	plain := stripOSCAndCSI(doc)
	if !strings.Contains(plain, "interrupted") {
		t.Fatalf("expected the interrupted marker, got:\n%s", plain)
	}
}

// TestStoredCancelledTurnKeepsItsMarker checks that the marker survives a reload.
func TestStoredCancelledTurnKeepsItsMarker(t *testing.T) {
	m := testModel(t, 120, 36)
	items := m.mapEventsToChatItems([]StreamEventPayload{
		storedEvent(t, "assistant_msg", `{"text":"Turn cancelled.","status":"cancelled","model":"test/model"}`),
	})
	if len(items) != 1 {
		t.Fatalf("expected one reply, got %d", len(items))
	}
	if !items[0].Cancelled {
		t.Fatal("expected the stored reply to keep the interrupted marker")
	}
	doc, _, _ := RenderStreamDocument(m.theme, items, StreamRenderOptions{Width: 120, Now: testClock, Keys: m.keys})
	if plain := stripOSCAndCSI(doc); !strings.Contains(plain, "interrupted") {
		t.Fatalf("expected the interrupted marker after the reload, got:\n%s", plain)
	}
}

// TestDecodeSSEStreamEndsOnACancelledEvent checks that the decoder reports the
// cancelled event as the end of the turn.
func TestDecodeSSEStreamEndsOnACancelledEvent(t *testing.T) {
	body := "event: cancelled\ndata: {\"turn_id\":\"turn-1\"}\n\n"
	ch := make(chan SSEChunk, 4)
	_, terminal, err := decodeSSEStream(strings.NewReader(body), ch)
	if err != nil || !terminal {
		t.Fatalf("expected a terminal stream, got terminal=%v err=%v", terminal, err)
	}
	close(ch)
	var sawCancelled bool
	for chunk := range ch {
		if chunk.Event == "cancelled" {
			sawCancelled = true
		}
	}
	if !sawCancelled {
		t.Fatal("expected the cancelled event to reach the client")
	}
}
