//go:build e2e

package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/fabric"
	"github.com/janpuc/pantheon/internal/router"
)

func newPreviewTestServer(t *testing.T) (*Server, *brain.Store, http.Handler, *fabric.BlobStore) {
	t.Helper()
	dir := t.TempDir()
	store, err := brain.OpenStore(context.Background(), brain.DriverSQLite, filepath.Join(dir, "preview.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	blobs, err := fabric.NewBlobStore(filepath.Join(dir, "blobs"), fabric.IrohConfig{})
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}
	eng := brain.NewEngine(store, "", "")
	authN, err := auth.New(context.Background(), auth.Config{Mode: "none"})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	srv := &Server{
		Brain:    eng,
		Router:   router.New(store, "test/model"),
		CodeMode: codemode.NewEngine(eng, nil, nil),
		Blobs:    blobs,
		Auth:     authN,
		Broker:   NewBroker(),
		Version:  "v2-preview-test",
	}
	return srv, store, srv.Handler(), blobs
}

func TestPreviewForgeChangeRemainsViewableAfterLand(t *testing.T) {
	_, store, handler, _ := newPreviewTestServer(t)
	ctx := context.Background()
	now := time.Now().UTC()
	ch := &brain.ForgeChange{
		ID: "chg-preview", SpaceID: "space-a", ChangeID: "chg-preview", Title: "Preview change",
		Status: brain.ForgeStatusReady, Files: map[string]string{"index.html": "<h1>Landing survives</h1>"},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.SaveForgeChange(ctx, ch, ""); err != nil {
		t.Fatalf("SaveForgeChange ready: %v", err)
	}
	getPreview := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/preview/"+ch.ID+"/index.html", nil))
		return rec
	}
	if rec := getPreview(); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Landing survives") {
		t.Fatalf("ready preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	landed, err := store.GetForgeChange(ctx, ch.ID)
	if err != nil {
		t.Fatalf("GetForgeChange: %v", err)
	}
	landed.Status = brain.ForgeStatusLanded
	if err := store.SaveForgeChange(ctx, landed, ""); err != nil {
		t.Fatalf("SaveForgeChange landed: %v", err)
	}
	if rec := getPreview(); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Landing survives") {
		t.Fatalf("landed preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	abandoned, _ := store.GetForgeChange(ctx, ch.ID)
	abandoned.Status = brain.ForgeStatusAbandoned
	if err := store.SaveForgeChange(ctx, abandoned, brain.ForgeStatusLanded); err != nil {
		t.Fatalf("SaveForgeChange abandoned: %v", err)
	}
	if rec := getPreview(); rec.Code != http.StatusGone {
		t.Fatalf("abandoned preview status=%d, want 410", rec.Code)
	}
}

func TestBlobBackedStaticPreviewServing(t *testing.T) {
	_, store, handler, blobs := newPreviewTestServer(t)
	ctx := context.Background()
	bundle, _ := json.Marshal(map[string]any{
		"files": map[string]string{
			"index.html": "<!doctype html><html><body><h1>Blob Preview</h1></body></html>",
			"app.js":     "console.log('blob');",
		},
	})
	meta, err := blobs.Put(ctx, bytes.NewReader(bundle), maxPreviewBlobBytes)
	if err != nil {
		t.Fatalf("BlobStore.Put: %v", err)
	}
	p := &brain.Preview{
		AgentID: "agent-static", SpaceID: "space-a", Kind: "static", URL: "/preview/agent-static/", BlobHash: meta.Hash,
	}
	if err := store.UpsertPreview(ctx, p); err != nil {
		t.Fatalf("UpsertPreview: %v", err)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/preview/agent-static/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Blob Preview") {
		t.Fatalf("blob preview status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("blob preview CSP = %q", rec.Header().Get("Content-Security-Policy"))
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/preview/agent-static/app.js", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "console.log('blob')") {
		t.Fatalf("blob preview js status=%d body=%s", rec.Code, rec.Body.String())
	}
	past := time.Now().UTC().Add(-time.Minute)
	p.ExpiresAt = &past
	if err := store.UpsertPreview(ctx, p); err != nil {
		t.Fatalf("UpsertPreview expired: %v", err)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/preview/agent-static/", nil))
	if rec.Code != http.StatusGone {
		t.Fatalf("expired blob preview status=%d, want 410", rec.Code)
	}
}

func TestDynamicPreviewReverseProxy(t *testing.T) {
	_, store, handler, _ := newPreviewTestServer(t)
	ctx := context.Background()
	type seenRequest struct {
		method, path, query, authorization, cookie, hop, testHeader string
	}
	seenCh := make(chan seenRequest, 4)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenCh <- seenRequest{
			method: r.Method, path: r.URL.Path, query: r.URL.RawQuery,
			authorization: r.Header.Get("Authorization"), cookie: r.Header.Get("Cookie"),
			hop: r.Header.Get("X-Hop"), testHeader: r.Header.Get("X-Test"),
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("dynamic-ok"))
	}))
	defer target.Close()

	initialExpiry := time.Now().UTC().Add(5 * time.Minute)
	p := &brain.Preview{
		AgentID: "agent-dyn", SpaceID: "space-a", Kind: "dynamic", URL: "/preview/agent-dyn/",
		TargetURL: target.URL, ExpiresAt: &initialExpiry,
	}
	if err := store.UpsertPreview(ctx, p); err != nil {
		t.Fatalf("UpsertPreview: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/preview/agent-dyn/hello/world?x=1", nil)
	req.Header.Set("Authorization", "Bearer should-not-leak")
	req.Header.Set("Cookie", "pantheon_session=should-not-leak")
	req.Header.Set("Connection", "X-Hop")
	req.Header.Set("X-Hop", "secret-hop")
	req.Header.Set("X-Test", "present")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "dynamic-ok" {
		t.Fatalf("dynamic proxy status=%d body=%q", rec.Code, rec.Body.String())
	}
	seen := <-seenCh
	if seen.method != http.MethodGet || seen.path != "/hello/world" || seen.query != "x=1" || seen.testHeader != "present" {
		t.Fatalf("proxied request = %+v", seen)
	}
	if seen.authorization != "" || seen.cookie != "" || seen.hop != "" {
		t.Fatalf("sensitive or hop-by-hop headers forwarded: %+v", seen)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/preview/agent-dyn/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("dynamic root proxy status=%d body=%s", rec.Code, rec.Body.String())
	}
	if root := <-seenCh; root.path != "/" {
		t.Fatalf("dynamic root path = %q, want /", root.path)
	}

	refreshed, err := store.GetPreviewByID(ctx, p.ID)
	if err != nil || refreshed.ExpiresAt == nil || !refreshed.ExpiresAt.After(initialExpiry.Add(time.Hour)) {
		t.Fatalf("dynamic preview idle TTL not refreshed to about 2h: %+v, %v", refreshed, err)
	}

	badTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer badTarget.Close()
	bad := &brain.Preview{
		AgentID: "agent-ssrf", SpaceID: "space-a", Kind: "dynamic", URL: "/preview/agent-ssrf/",
		TargetURL: "http://example.com:8080",
	}
	if err := store.UpsertPreview(ctx, bad); err != nil {
		t.Fatalf("UpsertPreview bad target: %v", err)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/preview/agent-ssrf/", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("invalid target status=%d body=%s, want 502", rec.Code, rec.Body.String())
	}
}

func TestPreviewExpiryJanitorEmitsExpiredAndReturnsGone(t *testing.T) {
	_, store, handler, blobs := newPreviewTestServer(t)
	ctx := context.Background()
	bundle, _ := json.Marshal(map[string]any{"files": map[string]string{"index.html": "<h1>Soon gone</h1>"}})
	meta, err := blobs.Put(ctx, bytes.NewReader(bundle), maxPreviewBlobBytes)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	past := time.Now().UTC().Add(-time.Minute)
	p := &brain.Preview{
		AgentID: "agent-expiring", SpaceID: "space-a", Kind: "static", URL: "/preview/agent-expiring/",
		BlobHash: meta.Hash, ExpiresAt: &past,
	}
	if err := store.UpsertPreview(ctx, p); err != nil {
		t.Fatalf("UpsertPreview: %v", err)
	}
	expired, err := store.ExpireStalePreviews(ctx, nil)
	if err != nil || len(expired) != 1 || expired[0].ID != p.ID {
		t.Fatalf("ExpireStalePreviews = %+v, %v", expired, err)
	}
	events, err := store.ListEventsAfterSeq(ctx, 0, "space-a", "agent-expiring", 0)
	if err != nil || len(events) != 2 || events[1].Kind != brain.EventPreviewExpired {
		t.Fatalf("preview events = %+v, %v", events, err)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/preview/agent-expiring/", nil))
	if rec.Code != http.StatusGone {
		body, _ := io.ReadAll(rec.Body)
		t.Fatalf("expired preview status=%d body=%s, want 410", rec.Code, body)
	}
}
