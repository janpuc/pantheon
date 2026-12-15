package protocol

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/workflow"
)

func TestPerformanceMiddlewareAndHeaders(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "perf.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	bEng := brain.NewEngine(store, "", "")
	rtr := router.New(store, "gemini/gemini-4-neon")
	cm := codemode.NewEngine(bEng, nil, nil)
	api := engine.NewAPIAdapter("", "", cm)
	authn, err := auth.New(ctx, auth.Config{Mode: "none"})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	srv := &Server{
		Brain:     bEng,
		Router:    rtr,
		CodeMode:  cm,
		Engines:   engine.NewRegistry(api),
		Workflows: workflow.NewManager(workflow.Manager{Brain: bEng, Router: rtr, LLM: api, Runtime: &runtime.LocalRuntime{BaseDir: tmp}}),
		Auth:      authn,
		Broker:    NewBroker(),
		Version:   "v1.30.0-test",
		WebFS: fstest.MapFS{
			"index.html":           &fstest.MapFile{Data: []byte("<html><body>Pantheon</body></html>")},
			"assets/app-1234ab.js": &fstest.MapFile{Data: []byte("console.log('pantheon');")},
		},
	}
	h := srv.Handler()

	// 1. Gzip compresses JSON when client advertises Accept-Encoding: gzip.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("openapi status=%d", rr.Code)
	}
	if got := rr.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("expected Content-Encoding=gzip, got %q", got)
	}
	gr, err := gzip.NewReader(rr.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	raw, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil {
		t.Fatalf("read gzip: %v", err)
	}
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("unmarshal gunzipped openapi: %v", err)
	}
	paths, _ := spec["paths"].(map[string]any)
	if len(paths) < 61 {
		t.Fatalf("expected >=61 OpenAPI paths, got %d", len(paths))
	}

	// 2. Gzip strictly skips SSE streams (/api/v1/agui/stream).
	sseCtx, cancel := context.WithCancel(ctx)
	cancel()
	sseReq := httptest.NewRequest(http.MethodGet, "/api/v1/agui/stream", nil).WithContext(sseCtx)
	sseReq.Header.Set("Accept-Encoding", "gzip")
	sseReq.Header.Set("Accept", "text/event-stream")
	sseRR := httptest.NewRecorder()
	h.ServeHTTP(sseRR, sseReq)
	if got := sseRR.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("SSE must not be gzipped, got Content-Encoding=%q", got)
	}
	if !strings.Contains(sseRR.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", sseRR.Header().Get("Content-Type"))
	}

	// 3. Immutable Cache-Control on Vite hashed /assets/* bundles.
	assetReq := httptest.NewRequest(http.MethodGet, "/assets/app-1234ab.js", nil)
	assetRR := httptest.NewRecorder()
	h.ServeHTTP(assetRR, assetReq)
	if got := assetRR.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("expected immutable Cache-Control on /assets/*, got %q", got)
	}

	// 4. Artifact download serves ETag, Content-Length, and handles If-None-Match -> 304.
	art, err := store.SaveFileArtifact(ctx, "proj1", "", "demo.txt", "text/plain", []byte("hello zero-copy"))
	if err != nil {
		t.Fatalf("save artifact: %v", err)
	}
	artReq := httptest.NewRequest(http.MethodGet, art.DownloadURL, nil)
	artRR := httptest.NewRecorder()
	h.ServeHTTP(artRR, artReq)
	if artRR.Code != http.StatusOK || artRR.Body.String() != "hello zero-copy" {
		t.Fatalf("artifact download code=%d body=%q", artRR.Code, artRR.Body.String())
	}
	etag := artRR.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag header on artifact download")
	}
	req304 := httptest.NewRequest(http.MethodGet, art.DownloadURL, nil)
	req304.Header.Set("If-None-Match", etag)
	rr304 := httptest.NewRecorder()
	h.ServeHTTP(rr304, req304)
	if rr304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified for matching ETag, got %d", rr304.Code)
	}
}
