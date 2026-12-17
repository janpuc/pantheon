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
		if !strings.Contains(adapter.lastReq.CompiledPacket, want) {
			t.Errorf("packet missing %q: %s", want, adapter.lastReq.CompiledPacket)
		}
	}
	for _, want := range []string{"pantheon.cancelRun", "pantheon.gitLog", "pantheon.gitShow", "pantheon.gitRead"} {
		if !strings.Contains(adapter.lastReq.SystemPrompt, want) {
			t.Errorf("guidance missing %q", want)
		}
	}
}
