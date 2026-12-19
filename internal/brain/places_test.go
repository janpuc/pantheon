package brain

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// Each place keeps its own conversation, and work progress never floods it (first run
// finding 9: build events landed in a session nothing read).
func TestListEventsKeepsPlacesApart(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "p.db"), filepath.Join(tmp, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	say := func(project, text string) {
		t.Helper()
		if err := store.AppendEvent(ctx, &Event{SessionID: "default", ProjectID: project, Kind: EventUserMsg, Payload: json.RawMessage(`{"text":"` + text + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	say("", "global hello")
	say("clock", "clock hello")
	for range 5 {
		if _, err := store.AppendOrderedEvent(ctx, OrderedEventInput{SpaceID: "clock", AgentID: "a1", Kind: EventAgentStep, Data: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	global, _ := store.ListEvents(ctx, "", 10)
	clock, _ := store.ListEvents(ctx, "clock", 10)
	if len(global) != 1 || eventField(global[0].Payload, "text") != "global hello" {
		t.Fatalf("global = %+v", global)
	}
	if len(clock) != 1 || eventField(clock[0].Payload, "text") != "clock hello" {
		t.Fatalf("clock = %+v", clock)
	}
}
