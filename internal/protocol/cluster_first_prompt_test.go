package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
)

type capturePromptEngine struct {
	name    string
	lastReq engine.TurnRequest
}

func (c *capturePromptEngine) Name() string { return c.name }
func (c *capturePromptEngine) RunTurn(_ context.Context, req engine.TurnRequest, _ func(engine.StreamEvent)) (*engine.TurnResult, error) {
	c.lastReq = req
	return &engine.TurnResult{Engine: c.name, Model: req.Model, Text: "ok", Steps: 1}, nil
}

func TestClusterFirstLawInWorkspaceSystemPrompt(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	capEng := &capturePromptEngine{name: "acp"}
	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:   brain.NewEngine(store, "", ""),
		Router:  router.New(store, "sub/agy/gemini-4-neon"),
		Engines: engine.NewRegistry(capEng),
		Auth:    au,
		Broker:  NewBroker(),
	}
	h := srv.Handler()

	// 1. Pure cluster mode (no local bridge): base workspace system prompt enforces Cluster-First Law.
	body, _ := json.Marshal(map[string]any{
		"message": "Scaffold todo-go",
		"fork":    true,
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/chat", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("stream chat status=%d body=%s", rec.Code, rec.Body.String())
	}
	if capEng.lastReq.LocalSystemPrompt != "" {
		t.Fatalf("expected empty LocalSystemPrompt when no local bridge is connected, got %q", capEng.lastReq.LocalSystemPrompt)
	}
	for _, want := range []string{
		"message board",
		"pantheon.createProject",
		"pantheon.startRun",
		"pantheon.post(note, about?)",
	} {
		if !strings.Contains(capEng.lastReq.SystemPrompt, want) {
			t.Fatalf("base workspace system prompt missing %q:\n%s", want, capEng.lastReq.SystemPrompt)
		}
	}

	// 2. Opt-in ephemeral /local staging shelf: prompt reinforces that local.* is a temporary local staging shelf, never the project's canonical home.
	pinnedPrompt := buildRemoteVsLocalSystemPrompt(&localContext{
		OS:        "darwin",
		Arch:      "arm64",
		Shell:     "fish",
		ShellBin:  "/opt/homebrew/bin/fish",
		PinnedDir: "/Users/dev/todo-go",
		GitBranch: "main",
		LocalOn:   true,
	})
	offPrompt := buildRemoteVsLocalSystemPrompt(&localContext{OS: "darwin", PinnedDir: "/Users/dev/todo-go"})
	for _, want := range []string{"local access is OFF", "call local.on() first", "Never touch their machine while access is off"} {
		if !strings.Contains(offPrompt, want) {
			t.Fatalf("access off prompt missing %q:\n%s", want, offPrompt)
		}
	}
	for _, want := range []string{
		"turned local access on",
		"local.readFile",
		"never see this folder",
		"pantheon.startRun",
	} {
		if !strings.Contains(pinnedPrompt, want) {
			t.Fatalf("pinned local system prompt missing %q:\n%s", want, pinnedPrompt)
		}
	}
}
