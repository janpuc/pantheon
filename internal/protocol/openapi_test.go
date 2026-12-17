package protocol

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/router"
)

func TestOpenAPI31SpecAndInteractiveDocs(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	b := brain.NewEngine(store, "", "")
	authN, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:    b,
		Router:   router.New(store, "sub/agy/gemini-4-neon"),
		CodeMode: codemode.NewEngine(b, nil, nil),
		Auth:     authN,
		Version:  "v1.7.0-test",
	}
	h := srv.Handler()

	// 1. GET /api/v1/openapi.json returns valid OpenAPI 3.1.0 with operations and typed schemas.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/openapi.json status=%d body=%s", rec.Code, rec.Body.String())
	}
	var doc struct {
		OpenAPI string `json:"openapi"`
		Info    struct {
			Title   string `json:"title"`
			Version string `json:"version"`
		} `json:"info"`
		Paths map[string]map[string]struct {
			OperationID string   `json:"operationId"`
			Summary     string   `json:"summary"`
			Tags        []string `json:"tags"`
			Parameters  []struct {
				Name     string `json:"name"`
				In       string `json:"in"`
				Required bool   `json:"required"`
			} `json:"parameters"`
			RequestBody *struct {
				Content map[string]struct {
					Schema struct {
						Properties map[string]struct {
							Type string `json:"type"`
						} `json:"properties"`
					} `json:"schema"`
				} `json:"content"`
			} `json:"requestBody"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode openapi: %v", err)
	}
	if doc.OpenAPI != "3.1.0" || doc.Info.Version != "v1.7.0-test" {
		t.Fatalf("unexpected OpenAPI header: %+v", doc.Info)
	}

	// Verify key operations, path params, and typed body schemas.
	startOp := doc.Paths["/api/v1/runs"]["post"]
	if startOp.OperationID != "runs.start" || startOp.RequestBody == nil || startOp.RequestBody.Content["application/json"].Schema.Properties["budget"].Type != "object" {
		t.Fatalf("expected object budget on runs.start: %+v", startOp)
	}
	steerOp := doc.Paths["/api/v1/runs/{id}/steer"]["post"]
	if steerOp.OperationID != "runs.steer" || len(steerOp.Parameters) != 1 || steerOp.Parameters[0].Name != "id" {
		t.Fatalf("unexpected runs.steer operation: %+v", steerOp)
	}
	if steerOp.RequestBody == nil || steerOp.RequestBody.Content["application/json"].Schema.Properties["message"].Type != "string" {
		t.Fatalf("expected string message property on runs.steer")
	}

	snapshotOp := doc.Paths["/api/v1/snapshot"]["get"]
	if snapshotOp.OperationID != "snapshot.get" {
		t.Fatalf("expected snapshot.get operation: %+v", snapshotOp)
	}
	eventsOp := doc.Paths["/api/v1/events"]["get"]
	if eventsOp.OperationID != "events.stream" {
		t.Fatalf("expected events.stream operation: %+v", eventsOp)
	}
	agentsListOp := doc.Paths["/api/v1/agents"]["get"]
	if agentsListOp.OperationID != "agents.list" || len(agentsListOp.Parameters) != 3 {
		t.Fatalf("expected agents.list with filters: %+v", agentsListOp)
	}
	agentGetOp := doc.Paths["/api/v1/agents/{id}"]["get"]
	if agentGetOp.OperationID != "agents.get" {
		t.Fatalf("expected agents.get operation: %+v", agentGetOp)
	}
	agentSteerOp := doc.Paths["/api/v1/agents/{id}/steer"]["post"]
	if agentSteerOp.OperationID != "agents.steer" || agentSteerOp.RequestBody == nil || agentSteerOp.RequestBody.Content["application/json"].Schema.Properties["message"].Type != "string" {
		t.Fatalf("expected agents.steer with message body: %+v", agentSteerOp)
	}
	agentStopOp := doc.Paths["/api/v1/agents/{id}/stop"]["post"]
	if agentStopOp.OperationID != "agents.stop" {
		t.Fatalf("expected agents.stop operation: %+v", agentStopOp)
	}
	blockedAnswerOp := doc.Paths["/api/v1/blocked/{id}/answer"]["post"]
	if blockedAnswerOp.OperationID != "blocked.answer" {
		t.Fatalf("expected blocked.answer operation: %+v", blockedAnswerOp)
	}

	harvestOp := doc.Paths["/api/v1/superpowers/harvest"]["put"]
	if harvestOp.OperationID != "harvest.set" || harvestOp.RequestBody == nil || harvestOp.RequestBody.Content["application/json"].Schema.Properties["enabled"].Type != "boolean" {
		t.Fatalf("expected boolean enabled property on harvest.set: %+v", harvestOp)
	}

	landOp := doc.Paths["/api/v1/forge/changes/{id}/land"]["post"]
	if landOp.OperationID != "forge.land" {
		t.Fatalf("expected forge.land operation: %+v", landOp)
	}
	symOp := doc.Paths["/api/v1/spaces/{id}/symbols"]["get"]
	if symOp.OperationID != "spaces.symbols" {
		t.Fatalf("expected spaces.symbols operation: %+v", symOp)
	}
	xrayOp := doc.Paths["/api/v1/forge/changes/{id}/xray"]["get"]
	if xrayOp.OperationID != "forge.xray" {
		t.Fatalf("expected forge.xray operation: %+v", xrayOp)
	}
	blobOp := doc.Paths["/api/v1/blobs"]["put"]
	if blobOp.OperationID != "fabric.blob-put" {
		t.Fatalf("expected fabric.blob-put operation: %+v", blobOp)
	}
	syncOp := doc.Paths["/api/v1/sync/snapshot"]["get"]
	if syncOp.OperationID != "sync.snapshot" {
		t.Fatalf("expected sync.snapshot operation: %+v", syncOp)
	}

	if outPath := os.Getenv("PANTHEON_WRITE_OPENAPI"); outPath != "" {
		if ver := os.Getenv("PANTHEON_OPENAPI_VERSION"); ver != "" {
			srv.Version = ver
			rec2 := httptest.NewRecorder()
			h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", nil))
			var parsed any
			if err := json.Unmarshal(rec2.Body.Bytes(), &parsed); err != nil {
				t.Fatalf("decode regenerated openapi: %v", err)
			}
			pretty, _ := json.MarshalIndent(parsed, "", "  ")
			pretty = append(pretty, '\n')
			if err := os.WriteFile(outPath, pretty, 0o644); err != nil {
				t.Fatalf("write openapi: %v", err)
			}
		}
	}

	// 2. GET /api/docs serves zero-CDN Obsidian/Cyan HTML docs referencing /api/v1/openapi.json.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/docs", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET /api/docs status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	if !strings.Contains(body, "/api/v1/openapi.json") || !strings.Contains(body, "#0a0b0e") || !strings.Contains(body, "#22d3ee") {
		t.Fatalf("expected Pantheon Obsidian/Cyan docs HTML")
	}
	if strings.Contains(body, "cdn.") || strings.Contains(body, "unpkg.com") || strings.Contains(body, "jsdelivr") {
		t.Fatalf("docs HTML must not rely on external CDNs")
	}
}
