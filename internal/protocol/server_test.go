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
	"github.com/janpuc/pantheon/internal/usage"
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

func TestQuotaRefreshEndpointAndPrometheusGauges(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "quota.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	bEng := brain.NewEngine(store, "", "")
	rtr := router.New(store, "sub/agy/gemini-4-neon")
	_ = rtr.SeedSubscriptionTanks(ctx, "http://127.0.0.1:9090", []string{
		"sub/agy/gemini-4-neon",
		"sub/google-ai-ultra/gemini-4-neon",
		"sub/codex/gpt-6.3-astra",
	})

	subSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/usage" {
			_, _ = w.Write([]byte(`{"quotas":{
				"google":{"pool":"google","label":"Google AI Ultra","plan":"ultra","status":"ok","windows":[{"label":"5h","remaining_pct":96,"used_pct":4,"model_scope":"gemini"}]},
				"chatgpt":{"pool":"chatgpt","label":"ChatGPT / Codex","plan":"plus","status":"parse_error","error":"schema changed"}
			}}`))
			return
		}
		_, _ = w.Write([]byte(`{"enabled":true,"reachable":true}`))
	}))
	defer subSrv.Close()

	reg := prometheus.NewRegistry()
	metrics := NewMetrics(reg)
	uMgr := usage.NewManager(usage.Config{
		Store:        store,
		Metrics:      metrics,
		SubRunnerURL: subSrv.URL,
	})
	authn, _ := auth.New(ctx, auth.Config{Mode: "token", BearerToken: "tok"})
	api := engine.NewAPIAdapter("", "", codemode.NewEngine(bEng, nil, nil))
	srv := &Server{
		Brain:        bEng,
		Router:       rtr,
		CodeMode:     codemode.NewEngine(bEng, nil, nil),
		Engines:      engine.NewRegistry(api),
		Workflows:    workflow.NewManager(workflow.Manager{Brain: bEng, Router: rtr, LLM: api, Runtime: &runtime.LocalRuntime{BaseDir: tmp}}),
		Auth:         authn,
		Broker:       NewBroker(),
		Metrics:      metrics,
		Usage:        uMgr,
		SubRunnerURL: subSrv.URL,
		Version:      "v0.6.0-test",
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/tanks/refresh", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("POST /api/v1/tanks/refresh failed: status=%v err=%v", resp, err)
	}
	var out struct {
		Quotas []usage.PlanQuota `json:"quotas"`
		Tanks  []EnrichedTank    `json:"tanks"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode refresh resp: %v", err)
	}
	resp.Body.Close()

	foundGoogle, foundChatGPTParseErr := false, false
	for _, q := range out.Quotas {
		if q.Pool == "google" && q.Status == usage.StatusOK && q.EffectiveRemainingPct == 96 {
			foundGoogle = true
		}
		if q.Pool == "chatgpt" && q.Status == usage.StatusParseError {
			foundChatGPTParseErr = true
		}
	}
	if !foundGoogle || !foundChatGPTParseErr {
		t.Fatalf("expected google=ok(96) and chatgpt=parse_error, got %+v", out.Quotas)
	}

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("reg.Gather: %v", err)
	}
	seenRem, seenProbeOK := false, false
	for _, mf := range mfs {
		if mf.GetName() == "pantheon_tank_remaining_pct" {
			seenRem = true
		}
		if mf.GetName() == "pantheon_quota_probe_ok" {
			seenProbeOK = true
		}
	}
	if !seenRem || !seenProbeOK {
		t.Fatalf("expected pantheon_tank_remaining_pct and pantheon_quota_probe_ok in registry, got rem=%v probeOK=%v", seenRem, seenProbeOK)
	}
}

func TestChatSSEStreamingEndpoint(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "sse.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Stream\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer llmSrv.Close()

	bEng := brain.NewEngine(store, "", "")
	rtr := router.New(store, "gemini/gemini-4-neon")
	_ = rtr.SeedDefaultTanks(ctx, llmSrv.URL, []string{"gemini/gemini-4-neon"})
	cm := codemode.NewEngine(bEng, nil, nil)
	api := engine.NewAPIAdapter(llmSrv.URL, "", cm)
	authn, _ := auth.New(ctx, auth.Config{Mode: "token", BearerToken: "tok"})
	srv := &Server{
		Brain:     bEng,
		Router:    rtr,
		CodeMode:  cm,
		Engines:   engine.NewRegistry(api),
		Workflows: workflow.NewManager(workflow.Manager{Brain: bEng, Router: rtr, LLM: api, Runtime: &runtime.LocalRuntime{BaseDir: tmp}}),
		Auth:      authn,
		Broker:    NewBroker(),
		Metrics:   NewMetrics(prometheus.NewRegistry()),
		Version:   "v0.7.0-test",
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/stream/chat", bytes.NewBufferString(`{"message":"hi","fork":true,"stream":true}`))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("POST /api/v1/stream/chat stream=true failed: resp=%v err=%v", resp, err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	var raw bytes.Buffer
	_, _ = raw.ReadFrom(resp.Body)
	body := raw.String()
	if !strings.Contains(body, "event: start") || !strings.Contains(body, "event: delta") || !strings.Contains(body, "Hello ") || !strings.Contains(body, "event: done") || !strings.Contains(body, "tokens_per_sec") {
		t.Fatalf("unexpected SSE chat stream output: %s", body)
	}
}
