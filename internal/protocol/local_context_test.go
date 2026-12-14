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
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
)

type captureAdapter struct {
	lastPrompt string
}

func (c *captureAdapter) Name() string { return "api" }

func (c *captureAdapter) RunTurn(_ context.Context, req engine.TurnRequest, _ func(engine.StreamEvent)) (*engine.TurnResult, error) {
	c.lastPrompt = req.UserPrompt
	return &engine.TurnResult{
		Engine: "api",
		Model:  req.Model,
		Text:   "captured",
	}, nil
}

func TestStreamChatLocalContextInlinesSmallUTF8AndListsBinary(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	textArt, err := store.SaveFileArtifact(ctx, "", "", "main.go", "text/plain", []byte("package main\nfunc main() {}\n"))
	if err != nil {
		t.Fatalf("save text artifact: %v", err)
	}
	binArt, err := store.SaveFileArtifact(ctx, "", "", "logo.bin", "application/octet-stream", []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01})
	if err != nil {
		t.Fatalf("save binary artifact: %v", err)
	}

	capEngine := &captureAdapter{}
	reg := engine.NewRegistry(capEngine)

	b := brain.NewEngine(store, "", "")
	authN, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:    b,
		Router:   router.New(store, "test/model"),
		Engines:  reg,
		CodeMode: codemode.NewEngine(b, nil, nil),
		Broker:   NewBroker(),
		Auth:     authN,
		Version:  "v1.14.0-test",
	}
	h := srv.Handler()

	// 1. Verify OpenAPI 3.1 exposes local_context on POST /api/v1/stream/chat.
	specRec := httptest.NewRecorder()
	h.ServeHTTP(specRec, httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", nil))
	if specRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/openapi.json status=%d", specRec.Code)
	}
	if !strings.Contains(specRec.Body.String(), `"local_context"`) {
		t.Fatalf("expected local_context in OpenAPI 3.1 spec")
	}

	// 2. Verify small UTF-8 file is inlined and binary file is referenced with readArtifact note.
	body, _ := json.Marshal(map[string]any{
		"message":     "Explain @cmd/main.go and @logo.bin",
		"attachments": []string{textArt.ID, binArt.ID},
		"local_context": map[string]any{
			"pinned_dir": "/workspace/demo",
			"os":         "linux",
			"arch":       "amd64",
			"git_branch": "main",
			"files": []map[string]any{
				{"path": "cmd/main.go", "artifact_id": textArt.ID, "size_bytes": textArt.SizeBytes},
				{"path": "logo.bin", "artifact_id": binArt.ID, "size_bytes": binArt.SizeBytes},
			},
		},
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/chat", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/stream/chat status=%d body=%s", rec.Code, rec.Body.String())
	}

	if !strings.Contains(capEngine.lastPrompt, `<local_workspace dir=/workspace/demo platform=linux/amd64 branch=main />`) {
		t.Fatalf("expected local_workspace header in prompt, got:\n%s", capEngine.lastPrompt)
	}
	if !strings.Contains(capEngine.lastPrompt, `<local_file path="cmd/main.go" artifact_id="`+textArt.ID+`">`) ||
		!strings.Contains(capEngine.lastPrompt, "package main\nfunc main() {}") {
		t.Fatalf("expected small UTF-8 file inlined in prompt, got:\n%s", capEngine.lastPrompt)
	}
	if !strings.Contains(capEngine.lastPrompt, `path="logo.bin"`) || !strings.Contains(capEngine.lastPrompt, `use pantheon.readArtifact`) {
		t.Fatalf("expected binary file listed with readArtifact note, got:\n%s", capEngine.lastPrompt)
	}
}
