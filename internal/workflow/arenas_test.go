package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

type arenaChatRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

func readArenaChatRequest(r *http.Request) (string, string) {
	var req arenaChatRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	var b strings.Builder
	for _, msg := range req.Messages {
		b.WriteString(msg.Content)
		b.WriteString("\n")
	}
	return req.Model, b.String()
}

func TestArenaTwoWayFanOutPickAndTasteScoreboard(t *testing.T) {
	ctx := context.Background()
	m := newPlayTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		model, _ := readArenaChatRequest(r)
		writePlayChat(w, filesBundleJSON("Variant for "+model, map[string]string{
			"index.html": "<!doctype html><html><body><h1>" + model + "</h1></body></html>",
		}))
	})
	arena, err := m.StartArena(ctx, ArenaInput{
		SpaceID: "test-space", Prompt: "build a landing page",
		Models: []string{"openai/alpha", "openai/duplicate", "anthropic/gamma"}, Count: 2,
	})
	if err != nil {
		t.Fatalf("StartArena: %v", err)
	}
	if arena.Status != "open" || len(arena.Variants) != 2 {
		t.Fatalf("unexpected arena: %+v", arena)
	}
	if arena.Variants[0].Model != "openai/alpha" || arena.Variants[1].Model != "anthropic/gamma" {
		t.Fatalf("arena did not skip duplicate families: %+v", arena.Variants)
	}
	if arena.Variants[0].Family == arena.Variants[1].Family {
		t.Fatalf("arena variants share a model family: %+v", arena.Variants)
	}
	if arena.Variants[0].Name != "arena-a" || arena.Variants[1].Name != "arena-b" {
		t.Fatalf("unexpected arena names: %+v", arena.Variants)
	}
	for _, variant := range arena.Variants {
		ag, err := m.Brain.Store.GetAgent(ctx, variant.AgentID)
		if err != nil || ag.Purpose != "arena" || ag.Name != variant.Name {
			t.Fatalf("arena Agent = %+v, %v", ag, err)
		}
		preview, err := m.Brain.Store.GetPreview(ctx, variant.AgentID)
		if err != nil || preview.URL != variant.PreviewURL || preview.BlobHash == "" {
			t.Fatalf("arena preview = %+v, %v", preview, err)
		}
		events, _ := m.Brain.Store.ListEventsAfterSeq(ctx, 0, "test-space", variant.AgentID, 100)
		requireEventKind(t, events, brain.EventPreviewReady)
	}
	rows, err := m.Brain.Store.ListScoreboard(ctx)
	if err != nil || len(rows) != 0 {
		t.Fatalf("arena must not auto-pick before Jan chooses: %+v, %v", rows, err)
	}

	winner := arena.Variants[1]
	picked, err := m.PickArena(ctx, arena.ID, ArenaPickInput{WinnerAgentID: winner.AgentID})
	if err != nil {
		t.Fatalf("PickArena: %v", err)
	}
	if picked.Status != "picked" || picked.WinnerAgentID != winner.AgentID || picked.WinnerModel != winner.Model {
		t.Fatalf("unexpected picked arena: %+v", picked)
	}
	rows, err = m.Brain.Store.ListScoreboard(ctx)
	if err != nil || len(rows) != 1 || rows[0].Model != winner.Model || rows[0].CompareWins != 1 {
		t.Fatalf("winner did not update scoreboard_stats: %+v, %v", rows, err)
	}
	files, err := m.Forge.ReadHeadFiles(ctx, "test-space")
	if err != nil || !strings.Contains(files["index.html"], winner.Model) {
		t.Fatalf("picked variant was not delivered to the Space: %+v, %v", files, err)
	}
	loaded, err := m.GetArena(ctx, arena.ID)
	if err != nil || loaded.WinnerAgentID != winner.AgentID {
		t.Fatalf("GetArena = %+v, %v", loaded, err)
	}
}

func TestArenaThreeWayDistinctFamilies(t *testing.T) {
	ctx := context.Background()
	m := newPlayTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		model, _ := readArenaChatRequest(r)
		writePlayChat(w, filesBundleJSON("Three way "+model, map[string]string{
			"index.html": "<!doctype html><html><body><h1>" + model + "</h1></body></html>",
		}))
	})
	arena, err := m.StartArena(ctx, ArenaInput{
		SpaceID: "test-space", Prompt: "three distinct designs",
		Models: []string{"openai/a", "openai/duplicate", "anthropic/b", "google/c"}, Count: 3,
	})
	if err != nil {
		t.Fatalf("StartArena: %v", err)
	}
	if len(arena.Variants) != 3 || arena.Variants[2].Name != "arena-c" {
		t.Fatalf("expected 3-way arena: %+v", arena.Variants)
	}
	families := map[string]bool{}
	for _, variant := range arena.Variants {
		families[variant.Family] = true
		if variant.Status != "ready" || variant.PreviewURL == "" {
			t.Fatalf("variant not ready with preview: %+v", variant)
		}
	}
	if len(families) != 3 || !families["openai"] || !families["anthropic"] || !families["google"] {
		t.Fatalf("three-way families = %+v", families)
	}
}

func TestArenaRemixFeedsSourceFilesAndInstruction(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var remixPrompt string
	m := newPlayTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		model, prompt := readArenaChatRequest(r)
		if strings.Contains(prompt, "take B's motion with A's speed") {
			mu.Lock()
			remixPrompt = prompt
			mu.Unlock()
			writePlayChat(w, filesBundleJSON("Remixed arena result", map[string]string{
				"index.html": "<!doctype html><html><body><h1>remixed motion and speed</h1></body></html>",
			}))
			return
		}
		writePlayChat(w, filesBundleJSON("Variant "+model, map[string]string{
			"index.html": "<!doctype html><html><body><h1>source " + model + "</h1></body></html>",
		}))
	})
	arena, err := m.StartArena(ctx, ArenaInput{
		SpaceID: "test-space", Prompt: "animated landing page",
		Models: []string{"openai/a", "anthropic/b"}, Count: 2,
	})
	if err != nil {
		t.Fatalf("StartArena: %v", err)
	}
	a, b := arena.Variants[0], arena.Variants[1]
	remixed, err := m.PickArena(ctx, arena.ID, ArenaPickInput{
		RemixPrompt: "take B's motion with A's speed", SourceAgentIDs: []string{a.AgentID, b.AgentID},
	})
	if err != nil {
		t.Fatalf("PickArena remix: %v", err)
	}
	if remixed.RemixAgentID == "" || remixed.RemixPreviewURL == "" || len(remixed.Remixes) != 1 {
		t.Fatalf("unexpected remix arena: %+v", remixed)
	}
	if remixed.Remixes[0].Name != "arena-remix" || remixed.Remixes[0].Files["index.html"] == "" {
		t.Fatalf("unexpected remix variant: %+v", remixed.Remixes[0])
	}
	ag, err := m.Brain.Store.GetAgent(ctx, remixed.RemixAgentID)
	if err != nil || ag.Purpose != "arena" {
		t.Fatalf("remix Agent = %+v, %v", ag, err)
	}
	preview, err := m.Brain.Store.GetPreview(ctx, remixed.RemixAgentID)
	if err != nil || preview.URL != remixed.RemixPreviewURL || preview.BlobHash == "" {
		t.Fatalf("remix preview = %+v, %v", preview, err)
	}
	mu.Lock()
	gotPrompt := remixPrompt
	mu.Unlock()
	for _, want := range []string{"take B's motion with A's speed", "source openai/a", "source anthropic/b"} {
		if !strings.Contains(gotPrompt, want) {
			t.Fatalf("remix prompt missing %q: %s", want, gotPrompt)
		}
	}
	rows, _ := m.Brain.Store.ListScoreboard(ctx)
	if len(rows) != 0 {
		t.Fatalf("remix should not record a winner: %+v", rows)
	}
}
