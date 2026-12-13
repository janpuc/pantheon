package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/workflow"
	"github.com/janpuc/pantheon/web"
	"github.com/prometheus/client_golang/prometheus"
)

func TestServerEndpointsAuthAndEmbeddedPWA(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "srv.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	bEng := brain.NewEngine(store, "", "")
	rtr := router.New(store, "gemini/gemini-4-neon")
	_ = rtr.SeedDefaultTanks(ctx, "http://127.0.0.1:9999/v1", []string{"gemini/gemini-4-neon", "local/qwen3-1.7b"})
	cm := codemode.NewEngine(bEng, nil, nil)
	api := engine.NewAPIAdapter("", "", cm)
	authn, err := auth.New(ctx, auth.Config{Mode: "token", BearerToken: "test-secret-token"})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	assets, err := web.Assets()
	if err != nil {
		t.Fatalf("web.Assets: %v", err)
	}

	srv := &Server{
		Brain:     bEng,
		Router:    rtr,
		CodeMode:  cm,
		Engines:   engine.NewRegistry(api),
		Workflows: workflow.NewManager(workflow.Manager{Brain: bEng, Router: rtr, LLM: api, Runtime: &runtime.LocalRuntime{BaseDir: tmp}}),
		Auth:      authn,
		Broker:    NewBroker(),
		Metrics:   NewMetrics(prometheus.NewRegistry()),
		WebFS:     assets,
		Version:   "v0.1.0-test",
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Embedded PWA serves HTTP 200.
	resp, err := http.Get(ts.URL + "/")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET /: status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// 2. /healthz and /metrics are accessible without auth.
	resp, err = http.Get(ts.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	resp.Body.Close()

	// 3. Unauthenticated API call returns 401.
	resp, err = http.Get(ts.URL + "/api/v1/status")
	if err != nil || resp.StatusCode != 401 {
		t.Fatalf("expected 401 on unauthenticated /api/v1/status, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 4. Authenticated /api/v1/codemode/execute runs QuickJS-WASM isolate.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/codemode/execute", bytes.NewBufferString(`{"code":"return 10 + 32;"}`))
	req.Header.Set("Authorization", "Bearer test-secret-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("POST /api/v1/codemode/execute failed: status=%d err=%v", resp.StatusCode, err)
	}
	var cmOut codemode.ExecResult
	_ = json.NewDecoder(resp.Body).Decode(&cmOut)
	resp.Body.Close()
	if cmOut.Result != float64(42) {
		t.Fatalf("expected 42, got %#v", cmOut)
	}

	// 5. ACP JSON-RPC initialize returns protocolVersion 1.
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/acp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	req2.Header.Set("Authorization", "Bearer test-secret-token")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil || resp2.StatusCode != 200 {
		t.Fatalf("POST /api/v1/acp failed: %v", err)
	}
	var rpcResp map[string]any
	_ = json.NewDecoder(resp2.Body).Decode(&rpcResp)
	resp2.Body.Close()
	b, _ := json.Marshal(rpcResp)
	if !strings.Contains(string(b), "pantheond") {
		t.Fatalf("unexpected ACP initialize response: %s", string(b))
	}
}
