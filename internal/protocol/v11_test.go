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
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/workflow"
)

func TestV11PreviewWakeAndHarvestEndpoints(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	b := brain.NewEngine(store, "", "")
	r := router.New(store, "gemini/gemini-4-neon")
	_ = r.SeedDefaultTanks(ctx, "http://gw/v1", nil)
	cm := codemode.NewEngine(b, nil, nil)
	authN, _ := auth.New(ctx, auth.Config{Mode: "none"})
	broker := NewBroker()

	wf := workflow.NewManager(workflow.Manager{
		Brain:   b,
		Router:  r,
		Engines: engine.NewRegistry(),
		Runtime: &runtime.LocalRuntime{BaseDir: t.TempDir()},
		Publish: broker.Publish,
	})
	srv := &Server{
		Brain:     b,
		Router:    r,
		CodeMode:  cm,
		Engines:   engine.NewRegistry(),
		Workflows: wf,
		Auth:      authN,
		Broker:    broker,
		Version:   "v1.1.0-test",
	}
	h := srv.Handler()

	// 1. Live /preview/<run>/ serves static web bundle with sandbox CSP.
	_ = store.UpsertProject(ctx, &brain.Project{ID: "web-demo", Name: "Web Demo", Stage: brain.StageShipping})
	bundle, _ := json.Marshal(map[string]any{
		"files": map[string]string{
			"index.html": "<!doctype html><html><body><h1>Pantheon Live Preview</h1></body></html>",
			"style.css":  "body { color: #22d3ee; }",
		},
	})
	art, err := store.SaveFileArtifact(ctx, "web-demo", "run-web-1", "web-demo-bundle.json", "application/json", bundle)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.UpsertRun(ctx, &brain.Run{
		ID:        "run-web-1",
		ProjectID: "web-demo",
		Status:    "succeeded",
		Verdict:   &brain.RunVerdict{Success: true, ArtifactID: art.ID},
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/preview/run-web-1/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Pantheon Live Preview") {
		t.Fatalf("GET /preview/run-web-1/ status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("expected sandbox CSP header, got %q", rec.Header().Get("Content-Security-Policy"))
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/preview/run-web-1/style.css", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "#22d3ee") {
		t.Fatalf("GET /preview/run-web-1/style.css status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Watch & Wake endpoint wakes parked project with "always" condition.
	_ = store.UpsertProject(ctx, &brain.Project{ID: "sleepy", Name: "Sleepy", Stage: brain.StageParked, WakeCondition: "always"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/superpowers/wake-check", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "sleepy") {
		t.Fatalf("POST wake-check status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Spare-Quota Harvest GET/PUT endpoints.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/superpowers/harvest", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("GET harvest status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/superpowers/harvest", bytes.NewBufferString(`{"enabled":true,"min_remaining_pct":40}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":true`) {
		t.Fatalf("PUT harvest status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Simple Stream Undo last turn endpoint.
	_ = store.AppendEvent(ctx, &brain.Event{SessionID: "default", ProjectID: "web-demo", Kind: brain.EventUserMsg, Payload: json.RawMessage(`{"text":"hi"}`)})
	_ = store.AppendEvent(ctx, &brain.Event{SessionID: "default", ProjectID: "web-demo", Kind: brain.EventAssistantMsg, Payload: json.RawMessage(`{"text":"hello"}`)})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/undo", bytes.NewBufferString(`{"session_id":"default","project_id":"web-demo"}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"removed":2`) {
		t.Fatalf("POST stream/undo status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Self-describing GET /api/v1/endpoints catalog.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/endpoints", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/endpoints status=%d body=%s", rec.Code, rec.Body.String())
	}
	var epResp struct {
		Endpoints []EndpointInfo `json:"endpoints"`
		Count     int            `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &epResp); err != nil {
		t.Fatalf("decode endpoints: %v", err)
	}
	if epResp.Count < 40 || len(epResp.Endpoints) != epResp.Count {
		t.Fatalf("expected >=40 registered endpoints, got count=%d len=%d", epResp.Count, len(epResp.Endpoints))
	}
	seenStatus := false
	for _, ep := range epResp.Endpoints {
		if ep.Method == "" || ep.Path == "" || ep.Summary == "" {
			t.Fatalf("endpoint missing method/path/summary: %+v", ep)
		}
		if ep.Method == http.MethodGet && ep.Path == "/api/v1/status" {
			seenStatus = true
		}
	}
	if !seenStatus {
		t.Fatal("expected GET /api/v1/status in endpoint catalog")
	}
}
