package codemode

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

type fakePlayController struct {
	sketchPrompt   SketchInput
	promoteID      string
	promoteInput   PromoteSketchInput
	arenaInput     ArenaInput
	pickArenaID    string
	pickArenaInput ArenaPickInput
}

func (f *fakePlayController) StartSketch(_ context.Context, in SketchInput) (any, error) {
	f.sketchPrompt = in
	return map[string]any{"id": "sk-1", "name": "sketch-retro-clock", "preview_url": "/preview/sk-1/", "kind": in.Kind}, nil
}

func (f *fakePlayController) PromoteSketch(_ context.Context, sketchID string, in PromoteSketchInput) (any, error) {
	f.promoteID, f.promoteInput = sketchID, in
	return map[string]any{"id": sketchID, "status": "promoted", "promoted_space_id": in.SpaceID}, nil
}

func (f *fakePlayController) StartArena(_ context.Context, in ArenaInput) (any, error) {
	f.arenaInput = in
	return map[string]any{
		"id": "ar-1", "space_id": in.SpaceID, "status": "open",
		"variants": []any{map[string]any{"agent_id": "ag-a", "name": "arena-a", "preview_url": "/preview/ag-a/"}},
	}, nil
}

func (f *fakePlayController) PickArena(_ context.Context, arenaID string, in ArenaPickInput) (any, error) {
	f.pickArenaID, f.pickArenaInput = arenaID, in
	return map[string]any{"id": arenaID, "status": "picked", "winner_agent_id": in.WinnerAgentID, "remix_preview_url": "/preview/remix/"}, nil
}

func TestCodeModePlayBindings(t *testing.T) {
	ctx := context.Background()
	engine := NewEngine(nil, nil, nil)
	defer engine.Close()
	play := &fakePlayController{}
	engine.Play = play

	decls, err := engine.DiscoverAPIs(ctx, "", nil)
	if err != nil {
		t.Fatalf("DiscoverAPIs: %v", err)
	}
	for _, want := range []string{"startSketch(prompt: string", "promoteSketch(id: string", "startArena(prompt: string", "pickArena(id: string"} {
		if !strings.Contains(decls, want) {
			t.Fatalf("DiscoverAPIs missing %q:\n%s", want, decls)
		}
	}

	res, err := engine.ExecuteCode(ctx, ExecRequest{ProjectID: "demo", Code: `
const sketch = pantheon.startSketch("retro clock", { model: "test/model", kind: "static" });
const promoted = pantheon.promoteSketch(sketch.id, { space_id: "clock", name: "clock" });
const arena = pantheon.startArena("three landing pages", { count: 3 });
const picked = pantheon.pickArena(arena.id, { winner_agent_id: "arena-b" });
const remixed = pantheon.pickArena(arena.id, { remix_prompt: "take B motion with A speed", source_agent_ids: ["arena-a", "arena-b"] });
return { sketch, promoted, arena, picked, remixed };
`})
	if err != nil {
		t.Fatalf("ExecuteCode: %v", err)
	}
	got, ok := res.Result.(map[string]any)
	if !ok {
		t.Fatalf("unexpected result: %#v", res.Result)
	}
	sketch, _ := got["sketch"].(map[string]any)
	promoted, _ := got["promoted"].(map[string]any)
	arena, _ := got["arena"].(map[string]any)
	picked, _ := got["picked"].(map[string]any)
	if sketch["name"] != "sketch-retro-clock" || sketch["kind"] != "static" || promoted["promoted_space_id"] != "clock" ||
		arena["id"] != "ar-1" || picked["winner_agent_id"] != "arena-b" {
		t.Fatalf("unexpected play results: %+v", got)
	}
	if play.sketchPrompt.Prompt != "retro clock" || play.sketchPrompt.Model != "test/model" || play.sketchPrompt.Kind != "static" {
		t.Fatalf("startSketch input = %+v", play.sketchPrompt)
	}
	if play.promoteID != "sk-1" || play.promoteInput.Name != "clock" {
		t.Fatalf("promoteSketch input = %q %+v", play.promoteID, play.promoteInput)
	}
	if play.arenaInput.Prompt != "three landing pages" || play.arenaInput.SpaceID != "demo" || play.arenaInput.Count != 3 {
		t.Fatalf("startArena input = %+v", play.arenaInput)
	}
	if play.pickArenaID != "ar-1" || play.pickArenaInput.RemixPrompt != "take B motion with A speed" {
		t.Fatalf("pickArena input = %q %+v", play.pickArenaID, play.pickArenaInput)
	}
	if !reflect.DeepEqual(play.pickArenaInput.SourceAgentIDs, []string{"arena-a", "arena-b"}) {
		t.Fatalf("pickArena sources = %v", play.pickArenaInput.SourceAgentIDs)
	}

	// Without a mounted Space the Arena falls back to the shared play Space.
	if _, err := engine.ExecuteCode(ctx, ExecRequest{Code: `return pantheon.startArena("two variants");`}); err != nil {
		t.Fatalf("ExecuteCode global startArena: %v", err)
	}
	if play.arenaInput.SpaceID != "play" {
		t.Fatalf("global startArena SpaceID = %q, want play", play.arenaInput.SpaceID)
	}
}

func TestCodeModePlayBindingsRequireConfiguredController(t *testing.T) {
	engine := NewEngine(nil, nil, nil)
	defer engine.Close()
	if _, err := engine.ExecuteCode(t.Context(), ExecRequest{Code: `return pantheon.startSketch("clock");`}); err == nil || !strings.Contains(err.Error(), "play controller not configured") {
		t.Fatalf("expected missing play controller error, got %v", err)
	}
}
