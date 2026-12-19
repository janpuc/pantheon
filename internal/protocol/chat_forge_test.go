package protocol

import (
	"net/http"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
)

func TestChatPacketDescribesMountedSpaceForge(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx, store := t.Context(), srv.Brain.Store
	if err := store.UpsertProject(ctx, &brain.Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	ready := &brain.ForgeChange{ID: "landed", SpaceID: "demo", Status: brain.ForgeStatusReady, Title: "Add the sample text file", Files: map[string]string{"sample.txt": "A small example\n"}}
	running := &brain.ForgeChange{ID: "running", SpaceID: "demo", Title: "Update the sample text file"}
	for _, ch := range []*brain.ForgeChange{ready, running} {
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
	}
	landed, err := srv.Forge.LandChange(ctx, ready.ID)
	if err != nil {
		t.Fatal(err)
	}
	adapter := &capturePromptEngine{name: "api"}
	srv.Engines = engine.NewRegistry(adapter)
	w := forgeRequest(h, http.MethodPost, "/api/v1/stream/chat", `{"project_id":"demo","message":"What is landed?"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("chat failed: %s", w.Body)
	}
	for _, want := range []string{"<space_forge_state>", "main HEAD " + landed.Change.CommitID + ` "` + ready.Title + `"`, ready.DisplayID + ` "` + ready.Title + `" landed`, running.DisplayID + ` "` + running.Title + `" forging`} {
		if !strings.Contains(adapter.lastReq.TurnContext, want) {
			t.Errorf("turn context missing %q: %s", want, adapter.lastReq.TurnContext)
		}
	}
	for _, want := range []string{"pantheon.cancelRun", "pantheon.gitLog", "pantheon.gitShow", "pantheon.gitRead"} {
		if !strings.Contains(adapter.lastReq.SystemPrompt, want) {
			t.Errorf("guidance missing %q", want)
		}
	}
}

// The provider prompt cache keeps the longest unchanged prefix, so the system prompt and the
// packet must be identical turn after turn. What changes per turn rides in TurnContext.
func TestChatSystemPrefixStaysStableAcrossTurns(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	if err := srv.Brain.Store.UpsertProject(t.Context(), &brain.Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	adapter := &capturePromptEngine{name: "api"}
	srv.Engines = engine.NewRegistry(adapter)
	var reqs []engine.TurnRequest
	for _, msg := range []string{"What is landed?", "And what runs now?"} {
		if w := forgeRequest(h, http.MethodPost, "/api/v1/stream/chat", `{"project_id":"demo","message":"`+msg+`"}`); w.Code != http.StatusOK {
			t.Fatalf("chat failed: %s", w.Body)
		}
		reqs = append(reqs, adapter.lastReq)
	}
	if reqs[0].SystemPrompt != reqs[1].SystemPrompt || reqs[0].CompiledPacket != reqs[1].CompiledPacket {
		t.Fatal("the system prompt or packet changed between turns, so the prompt cache misses")
	}
	if strings.Contains(reqs[1].SystemPrompt+reqs[1].CompiledPacket, "local time") || !strings.Contains(reqs[1].TurnContext, "local time") {
		t.Fatalf("the clock belongs in the turn context, got %q", reqs[1].TurnContext)
	}
	if got := engine.AssembleMessages(reqs[1]); !strings.HasPrefix(got[len(got)-1].Content, "<turn_context>") {
		t.Fatalf("the turn context leads the user message, got %q", got[len(got)-1].Content)
	}
}
