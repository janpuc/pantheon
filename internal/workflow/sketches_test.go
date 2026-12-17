package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/fabric"
)

func writePlayChat(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []map[string]any{{"message": map[string]any{"content": content}}},
		"usage":   map[string]any{"prompt_tokens": 12, "completion_tokens": 21},
	})
}

func filesBundleJSON(summary string, files map[string]string) string {
	raw, _ := json.Marshal(map[string]any{"summary": summary, "files": files})
	return string(raw)
}

func newPlayTestManager(t *testing.T, handler http.HandlerFunc) *Manager {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	m := buildTestManager(t, srv)
	blobs, err := fabric.NewBlobStore(t.TempDir(), fabric.IrohConfig{})
	if err != nil {
		t.Fatal(err)
	}
	m.Blobs = blobs
	return m
}

func sessionPrompt(r *http.Request) string {
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	var b strings.Builder
	for _, msg := range req.Messages {
		b.WriteString(msg.Content)
		b.WriteString("\n")
	}
	return b.String()
}

func TestSketchLifecyclePreviewIteratePromoteAndDiscard(t *testing.T) {
	ctx := context.Background()
	m := newPlayTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		prompt := sessionPrompt(r)
		if strings.Contains(prompt, "make it neon") {
			writePlayChat(w, filesBundleJSON("Neon clock sketch", map[string]string{
				"index.html": "<!doctype html><html><body><h1>clock neon</h1></body></html>",
			}))
			return
		}
		writePlayChat(w, filesBundleJSON("Retro clock sketch", map[string]string{
			"index.html": "<!doctype html><html><body><h1>clock v1</h1></body></html>",
			"style.css":  "body { background: #111; }",
		}))
	})

	sk, err := m.StartSketch(ctx, SketchInput{Prompt: "build a retro clock", Model: "openai/primary-test", Kind: "static"})
	if err != nil {
		t.Fatalf("StartSketch: %v", err)
	}
	if sk.Status != "active" || sk.PreviewURL != "/preview/"+sk.AgentID+"/" || sk.PreviewID == "" {
		t.Fatalf("unexpected sketch: %+v", sk)
	}
	if !strings.HasPrefix(sk.Name, "sketch-") {
		t.Fatalf("sketch name is not readable sketch slug: %q", sk.Name)
	}
	ag, err := m.Brain.Store.GetAgent(ctx, sk.AgentID)
	if err != nil || ag.Purpose != "sketch" || ag.Name != sk.Name || ag.SpaceID != "sketch-"+sk.ID {
		t.Fatalf("sketch Agent = %+v, %v", ag, err)
	}
	preview, err := m.Brain.Store.GetPreview(ctx, sk.AgentID)
	if err != nil || preview.Kind != "static" || preview.BlobHash == "" || preview.URL != sk.PreviewURL {
		t.Fatalf("sketch preview = %+v, %v", preview, err)
	}
	events, err := m.Brain.Store.ListEventsAfterSeq(ctx, 0, sk.SpaceID, sk.AgentID, 100)
	if err != nil {
		t.Fatal(err)
	}
	requireEventKind(t, events, brain.EventPreviewReady)

	iterated, err := m.IterateSketch(ctx, sk.ID, "make it neon")
	if err != nil {
		t.Fatalf("IterateSketch: %v", err)
	}
	if !strings.Contains(iterated.Files["index.html"], "clock neon") || iterated.Files["style.css"] == "" {
		t.Fatalf("iterate did not merge updated files: %+v", iterated.Files)
	}
	if iterated.PreviewID != sk.PreviewID {
		t.Fatalf("iterate changed preview id: %q -> %q", sk.PreviewID, iterated.PreviewID)
	}
	events, _ = m.Brain.Store.ListEventsAfterSeq(ctx, 0, sk.SpaceID, sk.AgentID, 100)
	requireEventKind(t, events, brain.EventPreviewUpdated)

	promoted, err := m.PromoteSketch(ctx, sk.ID, PromoteSketchInput{SpaceID: "clock-space", Name: "Clock", Stage: brain.StageBuilding})
	if err != nil {
		t.Fatalf("PromoteSketch: %v", err)
	}
	if promoted.Status != "promoted" || promoted.PromotedSpaceID != "clock-space" || promoted.PromotedCommit == "" {
		t.Fatalf("unexpected promoted sketch: %+v", promoted)
	}
	proj, err := m.Brain.Store.GetProject(ctx, "clock-space")
	if err != nil || proj.Name != "Clock" || proj.Stage != brain.StageBuilding {
		t.Fatalf("promoted Space = %+v, %v", proj, err)
	}
	head, err := m.Forge.HeadCommit(ctx, "clock-space")
	if err != nil || head != promoted.PromotedCommit {
		t.Fatalf("promoted Forge head = %q, want %q, err=%v", head, promoted.PromotedCommit, err)
	}
	files, err := m.Forge.ReadHeadFiles(ctx, "clock-space")
	if err != nil || !strings.Contains(files["index.html"], "clock neon") {
		t.Fatalf("promoted Forge files = %+v, %v", files, err)
	}
	spaceEvents, err := m.Brain.Store.ListEventsAfterSeq(ctx, 0, "clock-space", "", 100)
	if err != nil || len(spaceEvents) < 2 || spaceEvents[0].Kind != brain.EventSpaceCreated || spaceEvents[1].Kind != brain.EventSpaceStage {
		t.Fatalf("promotion ordered events = %+v, %v", spaceEvents, err)
	}
	if spaceEvents[0].Seq >= spaceEvents[1].Seq {
		t.Fatalf("space events are not commit ordered: %+v", spaceEvents)
	}

	discarded, err := m.DiscardSketch(ctx, sk.ID)
	if err != nil || discarded.Status != "discarded" {
		t.Fatalf("DiscardSketch = %+v, %v", discarded, err)
	}
	expired, err := m.Brain.Store.GetPreviewByID(ctx, sk.PreviewID)
	if err != nil || expired.Status != "expired" {
		t.Fatalf("discarded preview = %+v, %v", expired, err)
	}
	events, _ = m.Brain.Store.ListEventsAfterSeq(ctx, 0, sk.SpaceID, sk.AgentID, 100)
	requireEventKind(t, events, brain.EventPreviewExpired)

	list, err := m.ListSketches(ctx)
	if err != nil || len(list) != 1 || list[0].ID != sk.ID {
		t.Fatalf("ListSketches = %+v, %v", list, err)
	}
}

func requireEventKind(t *testing.T, events []brain.OrderedEvent, kind string) {
	t.Helper()
	for _, ev := range events {
		if ev.Kind == kind {
			return
		}
	}
	t.Fatalf("missing ordered event %q in %+v", kind, events)
}

func eventKinds(events []brain.OrderedEvent) []string {
	out := make([]string, 0, len(events))
	for _, ev := range events {
		out = append(out, ev.Kind)
	}
	return out
}
