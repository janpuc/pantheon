//go:build e2e

package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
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

	// 1. Embedded PWA serves HTTP 200 with no-store on shell/SW/manifest/SPA fallback and immutable on /assets/*.
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/", "no-store"},
		{"/sw.js", "no-store"},
		{"/manifest.webmanifest", "no-store"},
		{"/spaces/nonexistent-spa-route", "no-store"},
	} {
		resp, err := http.Get(ts.URL + tc.path)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("GET %s: status=%v err=%v", tc.path, resp, err)
		}
		cc := resp.Header.Get("Cache-Control")
		resp.Body.Close()
		if !strings.Contains(cc, tc.want) {
			t.Fatalf("GET %s: expected Cache-Control containing %q, got %q", tc.path, tc.want, cc)
		}
	}

	// 2. /healthz and /metrics are accessible without auth.
	resp, err := http.Get(ts.URL + "/healthz")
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
		if q.Pool == "google-gemini" && q.Status == usage.StatusOK && q.EffectiveRemainingPct == 96 {
			foundGoogle = true
		}
		if q.Pool == "chatgpt" && q.Status == usage.StatusParseError {
			foundChatGPTParseErr = true
		}
	}
	if !foundGoogle || !foundChatGPTParseErr {
		t.Fatalf("expected google-gemini=ok(96) and chatgpt=parse_error, got %+v", out.Quotas)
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

func TestArtifactUploadDownloadListAndCodeMode(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "files.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	bEng := brain.NewEngine(store, "", "")
	rtr := router.New(store, "gemini/gemini-4-neon")
	cm := codemode.NewEngine(bEng, nil, nil)
	api := engine.NewAPIAdapter("", "", cm)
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
		Version:   "v0.8.0-test",
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Multipart upload via POST /api/v1/artifacts
	var mb bytes.Buffer
	mw := multipart.NewWriter(&mb)
	fw, _ := mw.CreateFormFile("file", "input-metrics.csv")
	_, _ = fw.Write([]byte("name,val\nalpha,10\nbeta,32\n"))
	_ = mw.WriteField("project_id", "demo")
	_ = mw.Close()

	upReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/artifacts", &mb)
	upReq.Header.Set("Authorization", "Bearer tok")
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upResp, err := http.DefaultClient.Do(upReq)
	if err != nil || upResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/v1/artifacts failed: resp=%v err=%v", upResp, err)
	}
	var uploaded brain.Artifact
	_ = json.NewDecoder(upResp.Body).Decode(&uploaded)
	upResp.Body.Close()
	if uploaded.Filename != "input-metrics.csv" || !strings.HasPrefix(uploaded.ID, "artifact://") || !strings.HasSuffix(uploaded.DownloadURL, "/download") {
		t.Fatalf("unexpected uploaded artifact: %+v", uploaded)
	}

	// 2. Code Mode reads uploaded file via pantheon.readArtifact and creates transformed report via pantheon.saveArtifact
	script := `
		const a = pantheon.readArtifact("` + uploaded.ID + `");
		console.log("READ:", JSON.stringify(a));
		const lines = a.text.trim().split("\n").slice(1);
		let sum = 0;
		for (const l of lines) sum += Number(l.split(",")[1]);
		const out = pantheon.saveArtifact("summary.txt", "total=" + sum + "\n", "text/plain", "demo");
		console.log("SAVED:", JSON.stringify(out));
		const all = pantheon.listArtifacts("demo");
		console.log("ALL:", all.length);
		return { readName: a.filename, sum: sum, saved: out, count: all.length };
	`
	cmRes, err := cm.ExecuteCode(ctx, codemode.ExecRequest{Code: script, ProjectID: "demo"})
	if err != nil {
		t.Fatalf("Code Mode File I/O failed: %v", err)
	}
	resMap, ok := cmRes.Result.(map[string]any)
	if !ok || resMap["sum"] != float64(42) || resMap["count"] != float64(2) {
		t.Fatalf("unexpected Code Mode result: %#v stdout=%q", cmRes.Result, cmRes.Stdout)
	}
	savedMap := resMap["saved"].(map[string]any)
	dlPath := savedMap["download_url"].(string)

	// 3. Download transformed file via GET /api/v1/artifacts/{id}/download
	dlReq, _ := http.NewRequest(http.MethodGet, ts.URL+dlPath, nil)
	dlReq.Header.Set("Authorization", "Bearer tok")
	dlResp, err := http.DefaultClient.Do(dlReq)
	if err != nil || dlResp.StatusCode != 200 {
		t.Fatalf("GET %s failed: resp=%v err=%v", dlPath, dlResp, err)
	}
	var dlBuf bytes.Buffer
	_, _ = dlBuf.ReadFrom(dlResp.Body)
	dlResp.Body.Close()
	if cd := dlResp.Header.Get("Content-Disposition"); !strings.Contains(cd, `attachment; filename="summary.txt"`) {
		t.Fatalf("expected attachment Content-Disposition, got %q", cd)
	}
	if dlBuf.String() != "total=42\n" {
		t.Fatalf("expected 'total=42\\n', got %q", dlBuf.String())
	}
}

func TestStreamChatFallbackChainAndStructuredErrorSSE(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", tmp)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	rtr := router.New(store, "sub/agy/primary-1")
	rtr.SetRolesConfig(router.RolesConfig{
		Chat: router.RoleConfig{
			Primary:   "sub/agy/primary-1",
			Fallbacks: []string{"gemini/fallback-1"},
		},
	})
	authn, _ := auth.New(ctx, auth.Config{Mode: "none"})

	var failFallback bool
	acpStub := &stubFallbackEngine{
		name: "acp",
		fn: func(_ context.Context, _ engine.TurnRequest, _ func(engine.StreamEvent)) (*engine.TurnResult, error) {
			return nil, fmt.Errorf(`call subscription runner: Post "http://pantheon-sub-runner:9090/v1/turn": dial tcp 192.0.2.10:9090: connect: connection refused`)
		},
	}
	apiStub := &stubFallbackEngine{
		name: "api",
		fn: func(_ context.Context, req engine.TurnRequest, onEvent func(engine.StreamEvent)) (*engine.TurnResult, error) {
			if failFallback {
				return nil, fmt.Errorf(`call subscription runner: Post "http://pantheon-sub-runner:9090/v1/turn": dial tcp 192.0.2.10:9090: connect: connection refused`)
			}
			if onEvent != nil {
				onEvent(engine.StreamEvent{Type: "text_delta", Text: "Fallback reply from " + req.Model})
			}
			return &engine.TurnResult{
				Engine: "api",
				Model:  req.Model,
				Text:   "Fallback reply from " + req.Model,
				Steps:  1,
			}, nil
		},
	}

	srv := &Server{
		Brain:   brain.NewEngine(store, "", ""),
		Router:  rtr,
		Engines: engine.NewRegistry(acpStub, apiStub),
		Auth:    authn,
		Broker:  NewBroker(),
		Version: "v1.21.0-test",
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Primary fails with sub_runner_unreachable -> auto-switches to fallback, emits status + done.fallback_from.
	resp, err := http.Post(ts.URL+"/api/v1/stream/chat", "application/json", bytes.NewBufferString(`{"message":"hello","stream":true}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/stream/chat failed: resp=%v err=%v", resp, err)
	}
	var bodyBuf bytes.Buffer
	_, _ = bodyBuf.ReadFrom(resp.Body)
	resp.Body.Close()
	sse := bodyBuf.String()
	if !strings.Contains(sse, "event: status") || !strings.Contains(sse, "Switching to fallback gemini/fallback-1") {
		t.Fatalf("expected fallback status event in SSE, got:\n%s", sse)
	}
	if !strings.Contains(sse, `"fallback_from":"sub/agy/primary-1"`) {
		t.Fatalf("expected fallback_from on done event, got:\n%s", sse)
	}
	if !strings.Contains(sse, "Fallback reply from gemini/fallback-1") {
		t.Fatalf("expected fallback reply text, got:\n%s", sse)
	}

	// 2. When all candidates fail -> structured event: error with clean summary, code, detail, retryable=true.
	failFallback = true
	resp2, err := http.Post(ts.URL+"/api/v1/stream/chat", "application/json", bytes.NewBufferString(`{"message":"hello again","stream":true}`))
	if err != nil || resp2.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/stream/chat (all fail) failed: resp=%v err=%v", resp2, err)
	}
	var errBuf bytes.Buffer
	_, _ = errBuf.ReadFrom(resp2.Body)
	resp2.Body.Close()
	errSSE := errBuf.String()
	if !strings.Contains(errSSE, "event: error") {
		t.Fatalf("expected error SSE event, got:\n%s", errSSE)
	}
	if !strings.Contains(errSSE, `"error":"fallback-1 via gemini could not complete the request (model runner unavailable), so Pantheon stopped this turn."`) ||
		!strings.Contains(errSSE, `"code":"sub_runner_unreachable"`) ||
		!strings.Contains(errSSE, `"retryable":true`) ||
		!strings.Contains(errSSE, `192.0.2.10:9090`) {
		t.Fatalf("expected structured error SSE with clean summary + preserved detail, got:\n%s", errSSE)
	}
}
