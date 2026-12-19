package tui

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// storedEvent builds one stored Stream event from its JSON form.
func storedEvent(t *testing.T, kind, payload string) StreamEventPayload {
	t.Helper()
	var ev StreamEventPayload
	if err := json.Unmarshal([]byte(`{"kind":"`+kind+`","payload":`+payload+`}`), &ev); err != nil {
		t.Fatalf("stored event %s: %v", kind, err)
	}
	return ev
}

// TestDispatchEventShowsTheBuildWhileTheTurnRuns checks that a build the Mouth sent to
// the Forge shows up as soon as the server reports it.
func TestDispatchEventShowsTheBuildWhileTheTurnRuns(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	updated, _ := m.Update(streamChunkMsg{chunk: SSEChunk{Event: "dispatch", Dispatches: []DispatchRef{
		{RunID: "run-1", ChangeID: "ch-1", Number: 12, DisplayID: "#12", SpaceID: "demo", Title: "Add the guard", Model: "test/model"},
	}}})
	m = updated.(Model)
	if len(m.items) == 0 {
		t.Fatal("expected a streaming item")
	}
	it := m.items[0]
	if len(m.items) != 2 || m.items[1].RunCard == nil {
		t.Fatalf("expected a standalone run card, got %+v", m.items)
	}
	if len(it.Dispatches) != 1 || it.Dispatches[0].ChangeID != "ch-1" || it.Dispatches[0].Title != "Add the guard" {
		t.Fatalf("expected the build on the reply, got %+v", it.Dispatches)
	}
	doc, _, _ := RenderStreamDocument(m.theme, m.items, StreamRenderOptions{Width: 120, Now: testClock, Keys: m.keys})
	plain := stripOSCAndCSI(doc)
	if !strings.Contains(plain, "Add the guard") || !strings.Contains(plain, "demo #12") {
		t.Fatalf("expected the dispatch row with the build, got:\n%s", plain)
	}
	if !strings.Contains(plain, "working") || strings.Contains(plain, "Forge") {
		t.Fatalf("expected the dispatch row to say the work started, got:\n%s", plain)
	}
}

// TestErrorEventCarriesWhatSurvived checks the three rows of a failed turn.
func TestErrorEventCarriesWhatSurvived(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	updated, _ := m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:    "error",
		Err:      errors.New("the provider fell over"),
		ErrCode:  "provider_error",
		Survived: "Your build was sent before that and is running in the Forge as #12.",
		Dispatches: []DispatchRef{
			{RunID: "run-1", ChangeID: "ch-1", Number: 12, DisplayID: "#12", Title: "Add the guard"},
		},
	}})
	m = updated.(Model)
	if len(m.items) == 0 {
		t.Fatal("expected an error item")
	}
	idx := slices.IndexFunc(m.items, func(it ChatItem) bool { return it.Role == "error" })
	if idx < 0 {
		t.Fatal("expected a stored error")
	}
	errItem := m.items[idx]
	if errItem.Survived == "" {
		t.Fatal("expected the error item to say what survived")
	}
	if len(errItem.Dispatches) != 1 {
		t.Fatalf("expected the build on the error item, got %+v", errItem.Dispatches)
	}
	if errItem.Advice != runCardAdvice {
		t.Fatalf("expected the advice to point at the build, got %q", errItem.Advice)
	}
	doc, _, _ := RenderStreamDocument(m.theme, m.items, StreamRenderOptions{Width: 120, Now: testClock, Keys: m.keys})
	plain := stripOSCAndCSI(doc)
	for _, want := range []string{"the provider fell over", "Your build was sent before that", "its card below"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected the error block to carry %q, got:\n%s", want, plain)
		}
	}
}

// TestErrorKeepsTheDispatchRowOfTheFailedReply checks that a reply that already shows
// the build keeps it.
func TestErrorKeepsTheDispatchRowOfTheFailedReply(t *testing.T) {
	m := testModel(t, 120, 36)
	m.streaming = true
	updated, _ := m.Update(streamChunkMsg{chunk: SSEChunk{Event: "dispatch", Dispatches: []DispatchRef{
		{RunID: "run-1", ChangeID: "ch-1", Number: 12, DisplayID: "#12", Title: "Add the guard"},
	}}})
	m = updated.(Model)
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{Event: "error", Err: errors.New("the provider fell over")}})
	m = updated.(Model)
	if len(m.items) != 3 || m.items[1].RunCard == nil {
		t.Fatalf("expected the reply, its card, and the error, got %+v", m.items)
	}
	if len(m.items[0].Dispatches) != 1 {
		t.Fatalf("expected the failed reply to keep its build, got %+v", m.items[0].Dispatches)
	}
	doc, _, _ := RenderStreamDocument(m.theme, m.items, StreamRenderOptions{Width: 120, Now: testClock, Keys: m.keys})
	if plain := stripOSCAndCSI(doc); !strings.Contains(plain, "Add the guard") {
		t.Fatalf("expected the dispatch row to survive the error, got:\n%s", plain)
	}
}

// TestDecodeSSEStreamReadsTheBuildsOfATurn checks the decoder for the dispatch event,
// the done payload and the error payload.
func TestDecodeSSEStreamReadsTheBuildsOfATurn(t *testing.T) {
	body := "event: dispatch\ndata: {\"run_id\":\"run-1\",\"change_id\":\"ch-1\",\"short_id\":\"abc\",\"number\":12,\"display_id\":\"#12\",\"space_id\":\"demo\",\"title\":\"Add the guard\",\"model\":\"test/model\"}\n\n" +
		"event: done\ndata: {\"text\":\"All good.\",\"dispatches\":[{\"run_id\":\"run-1\",\"change_id\":\"ch-1\",\"short_id\":\"abc\",\"number\":12,\"display_id\":\"#12\",\"title\":\"Add the guard\",\"model\":\"test/model\"}]}\n\n"
	ch := make(chan SSEChunk, 8)
	if _, terminal, err := decodeSSEStream(strings.NewReader(body), ch); err != nil || !terminal {
		t.Fatalf("expected a terminal stream, got terminal=%v err=%v", terminal, err)
	}
	close(ch)
	var dispatch, done []DispatchRef
	for chunk := range ch {
		switch chunk.Event {
		case "dispatch":
			dispatch = append(dispatch, chunk.Dispatches...)
		case "done":
			done = append(done, chunk.Dispatches...)
		}
	}
	if len(dispatch) != 1 || dispatch[0].RunID != "run-1" || dispatch[0].Number != 12 || dispatch[0].DisplayID != "#12" || dispatch[0].SpaceID != "demo" {
		t.Fatalf("expected the dispatch event to decode, got %+v", dispatch)
	}
	if len(done) != 1 || done[0].ChangeID != "ch-1" || done[0].Title != "Add the guard" {
		t.Fatalf("expected the done payload to decode, got %+v", done)
	}

	errBody := "event: error\ndata: {\"error\":\"the provider fell over\",\"code\":\"provider_error\",\"retryable\":true,\"survived\":\"Your build was sent before that.\",\"dispatches\":[{\"run_id\":\"run-1\",\"change_id\":\"ch-1\",\"short_id\":\"abc\",\"number\":12,\"display_id\":\"#12\"}]}\n\n"
	errCh := make(chan SSEChunk, 4)
	decodeSSEStream(strings.NewReader(errBody), errCh)
	close(errCh)
	for chunk := range errCh {
		if chunk.Event != "error" {
			continue
		}
		if chunk.Survived != "Your build was sent before that." {
			t.Fatalf("expected the survived sentence, got %q", chunk.Survived)
		}
		if len(chunk.Dispatches) != 1 || chunk.Dispatches[0].ChangeID != "ch-1" {
			t.Fatalf("expected the builds of the failed turn, got %+v", chunk.Dispatches)
		}
	}
}

// TestStoredTurnsKeepTheirBuildsAndFailures checks the events of a reload.
func TestStoredTurnsKeepTheirBuildsAndFailures(t *testing.T) {
	m := testModel(t, 120, 36)
	events := []StreamEventPayload{
		storedEvent(t, "assistant_msg", `{"text":"All good.","model":"test/model","dispatches":[{"run_id":"run-1","change_id":"ch-1","short_id":"abc","title":"Add the guard"}]}`),
		storedEvent(t, "turn_error", `{"error":"the provider fell over","code":"provider_error","retryable":true,"survived":"Your build was sent before that.","dispatches":[{"run_id":"run-1","change_id":"ch-1","short_id":"abc"}]}`),
	}
	items := m.mapEventsToChatItems(events)
	if len(items) != 2 {
		t.Fatalf("expected two items, got %d", len(items))
	}
	if len(items[0].Dispatches) != 1 || items[0].Dispatches[0].Title != "Add the guard" {
		t.Fatalf("expected the stored reply to keep its build, got %+v", items[0].Dispatches)
	}
	if items[1].Role != "error" || items[1].Survived == "" || len(items[1].Dispatches) != 1 {
		t.Fatalf("expected the stored failure to keep what survived, got %+v", items[1])
	}
	if items[1].Advice != runCardAdvice {
		t.Fatalf("expected the stored failure to point at the build, got %q", items[1].Advice)
	}
}
