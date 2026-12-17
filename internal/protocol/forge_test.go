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
	"github.com/janpuc/pantheon/internal/fabric"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/workflow"
)

func newTestForgeServer(t *testing.T, bearerToken string) (*Server, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	store, err := brain.OpenStore(context.Background(), brain.DriverSQLite, dir+"/test.db", dir+"/artifacts")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	mode := "none"
	if bearerToken != "" {
		mode = "token"
	}
	authenticator, err := auth.New(context.Background(), auth.Config{Mode: mode, BearerToken: bearerToken})
	if err != nil {
		t.Fatalf("auth init: %v", err)
	}
	b := brain.NewEngine(store, "", "")
	r := router.New(store, "test/model")
	fm := forge.NewManager(store, dir+"/repos", "", nil)
	blobs, _ := fabric.NewBlobStore(dir+"/blobs", fabric.IrohConfig{})
	cm := codemode.NewEngine(b, nil, nil)
	wf := workflow.NewManager(workflow.Manager{Brain: b, Router: r, Forge: fm})

	srv := &Server{
		Brain:     b,
		Router:    r,
		CodeMode:  cm,
		Engines:   engine.NewRegistry(),
		Workflows: wf,
		Forge:     fm,
		Blobs:     blobs,
		Auth:      authenticator,
		Version:   "v1.32.0",
	}
	return srv, srv.Handler()
}

func TestForgeEndpointsAndSmartHTTP(t *testing.T) {
	const tok = "forge-secret-token"
	srv, handler := newTestForgeServer(t, tok)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	doJSON := func(method, path string, body any) (*http.Response, []byte) {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req, err := http.NewRequest(method, ts.URL+path, &buf)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(resp.Body)
		return resp, out.Bytes()
	}

	// 1. Create Space -> auto-initializes bare repo.
	resp, raw := doJSON(http.MethodPost, "/api/v1/projects", map[string]any{"id": "demo-space", "name": "Demo Space"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create space status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 2. Smart-HTTP rejects unauthenticated requests, accepts Basic auth token.
	unauthResp, err := http.Get(ts.URL + "/git/demo-space.git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauth /git/, got %d", unauthResp.StatusCode)
	}

	gitReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/git/demo-space.git/info/refs?service=git-upload-pack", nil)
	gitReq.SetBasicAuth("pantheon", tok)
	gitResp, err := http.DefaultClient.Do(gitReq)
	if err != nil {
		t.Fatal(err)
	}
	var gitBuf bytes.Buffer
	_, _ = gitBuf.ReadFrom(gitResp.Body)
	_ = gitResp.Body.Close()
	if gitResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on authed /git/ info/refs, got %d body=%s", gitResp.StatusCode, gitBuf.String())
	}
	if !strings.Contains(gitBuf.String(), "refs/heads/main") {
		t.Fatalf("expected refs/heads/main in Smart-HTTP advertisement, got %q", gitBuf.String())
	}

	// 3. Subscribe to realtime pulse and sync a new ForgeChange with Go + HTML files.
	pulseCh := srv.Realtime().Subscribe()
	defer srv.Realtime().Unsubscribe(pulseCh)

	resp, raw = doJSON(http.MethodPost, "/api/v1/forge/changes", map[string]any{
		"space_id": "demo-space",
		"title":    "Add Greeting endpoint and landing preview",
		"summary":  "Introduces Greet handler and preview page",
		"status":   "ready",
		"files": map[string]string{
			"greet.go":   "package demo\n\nfunc Greet(name string) string { return \"hi \" + name }\n",
			"index.html": "<!doctype html><html><body><h1>Forge Preview</h1></body></html>",
		},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("sync change status=%d body=%s", resp.StatusCode, string(raw))
	}
	var ch brain.ForgeChange
	if err := json.Unmarshal(raw, &ch); err != nil {
		t.Fatalf("decode change: %v", err)
	}
	if ch.ID == "" || !ch.BehaviorChanged || ch.Additions == 0 {
		t.Fatalf("unexpected synced change: %+v", ch)
	}

	select {
	case ev := <-pulseCh:
		if ev.Kind != brain.PulseForgeUpdated {
			t.Fatalf("expected forge_updated pulse, got %+v", ev)
		}
	default:
		t.Fatalf("expected immediate forge_updated pulse on sync")
	}

	// 4. Preview route serves the ForgeChange HTML file before Land.
	prevReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/preview/"+ch.ID+"/index.html", nil)
	prevReq.Header.Set("Authorization", "Bearer "+tok)
	prevResp, err := http.DefaultClient.Do(prevReq)
	if err != nil {
		t.Fatal(err)
	}
	var prevBuf bytes.Buffer
	_, _ = prevBuf.ReadFrom(prevResp.Body)
	_ = prevResp.Body.Close()
	if prevResp.StatusCode != http.StatusOK || !strings.Contains(prevBuf.String(), "Forge Preview") {
		t.Fatalf("preview failed status=%d body=%s", prevResp.StatusCode, prevBuf.String())
	}

	// 5. Land directly onto main -> refreshes SCIP/AST symbols while the preview stays viewable.
	resp, raw = doJSON(http.MethodPost, "/api/v1/forge/changes/"+ch.ID+"/land", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("land status=%d body=%s", resp.StatusCode, string(raw))
	}
	var landOut struct {
		Change         brain.ForgeChange `json:"change"`
		SymbolsIndexed int               `json:"symbols_indexed"`
	}
	if err := json.Unmarshal(raw, &landOut); err != nil {
		t.Fatalf("decode land response: %v", err)
	}
	if landOut.Change.Status != brain.ForgeStatusLanded || landOut.Change.PreLandOpID == "" || landOut.SymbolsIndexed == 0 {
		t.Fatalf("unexpected land output: %+v", landOut)
	}

	// 6. Search Space symbols returns Greet immediately.
	resp, raw = doJSON(http.MethodGet, "/api/v1/spaces/demo-space/symbols?q=Greet", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "Greet") {
		t.Fatalf("symbol search failed status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 7. Preview remains viewable with 200 OK after Land.
	prevReq2, _ := http.NewRequest(http.MethodGet, ts.URL+"/preview/"+ch.ID+"/index.html", nil)
	prevReq2.Header.Set("Authorization", "Bearer "+tok)
	prevResp2, err := http.DefaultClient.Do(prevReq2)
	if err != nil {
		t.Fatal(err)
	}
	var prevBuf2 bytes.Buffer
	_, _ = prevBuf2.ReadFrom(prevResp2.Body)
	_ = prevResp2.Body.Close()
	if prevResp2.StatusCode != http.StatusOK || !strings.Contains(prevBuf2.String(), "Forge Preview") {
		t.Fatalf("expected 200 OK for landed preview, got %d body=%s", prevResp2.StatusCode, prevBuf2.String())
	}

	// 8. Undo atomic rollback restores main and sets status back to ready.
	resp, raw = doJSON(http.MethodPost, "/api/v1/forge/changes/"+ch.ID+"/undo", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("undo status=%d body=%s", resp.StatusCode, string(raw))
	}
	var undoOut struct {
		Change brain.ForgeChange `json:"change"`
	}
	_ = json.Unmarshal(raw, &undoOut)
	if undoOut.Change.Status != brain.ForgeStatusReady {
		t.Fatalf("expected ready status after undo, got %+v", undoOut.Change)
	}

	// 9. X-Ray telemetry endpoint returns recorded events for the change.
	if err := srv.Brain.Store.InsertXRayEvent(context.Background(), &brain.ForgeXRayEvent{
		ChangeID: ch.ID, Source: "kernel", Kind: "blocked", Binary: "cat", Target: "/var/run/secrets", Detail: "landlock EACCES",
	}); err != nil {
		t.Fatalf("insert xray event: %v", err)
	}
	resp, raw = doJSON(http.MethodGet, "/api/v1/forge/changes/"+ch.ID+"/xray", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "/var/run/secrets") {
		t.Fatalf("xray endpoint failed status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 10. Abandon works cleanly.
	resp, raw = doJSON(http.MethodPost, "/api/v1/forge/changes/"+ch.ID+"/abandon", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"abandoned"`) {
		t.Fatalf("abandon failed status=%d body=%s", resp.StatusCode, string(raw))
	}
}
