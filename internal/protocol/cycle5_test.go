package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/modelinfo"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/workflow"
)

func TestCycle5LocalBridgeCheckOriginAndCommandTemperature(t *testing.T) {
	// 1. Local Bridge CheckOrigin blocks CSWSH while permitting empty Origin (CLI/TUI) and same-origin.
	cases := []struct {
		name   string
		host   string
		origin string
		want   bool
	}{
		{"empty origin (CLI/TUI)", "pantheon.example.com", "", true},
		{"same origin https", "pantheon.example.com", "https://pantheon.example.com", true},
		{"same origin case-insensitive", "Pantheon.Example.com", "https://pantheon.example.com", true},
		{"same origin with port", "localhost:8080", "http://localhost:8080", true},
		{"cross origin evil", "pantheon.example.com", "https://evil.example", false},
		{"cross origin subdomain spoof", "pantheon.example.com", "https://pantheon.example.com.evil.example", false},
		{"malformed origin", "pantheon.example.com", "://bad-origin", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://"+tc.host+"/api/v1/local/bridge?session_id=s1", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			got := localBridgeUpgrader.CheckOrigin(req)
			if got != tc.want {
				t.Fatalf("CheckOrigin(host=%q, origin=%q) = %v, want %v", tc.host, tc.origin, got, tc.want)
			}
		})
	}

	// 2. Command-mode suggest uses greedy temperature 0.0 and omits <placeholder> tokens in instruction.
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	var captured map[string]any
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = nil
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"text": "atus", "finish_reason": "stop"}},
		})
	}))
	defer gw.Close()

	br := brain.NewEngine(store, "", "")
	rt := router.New(store, "gemini/gemini-4-neon")
	t.Cleanup(func() { modelinfo.Load(nil) })
	modelinfo.Load(map[string]modelinfo.Info{"local/qwen3-1.7b": {Traits: modelinfo.Traits{ChatML: true}}})
	rt.SetRolesConfig(router.RolesConfig{MicroTask: "local/qwen3-1.7b"})
	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	wf := workflow.NewManager(workflow.Manager{Brain: br, Router: rt})
	srv := &Server{
		Brain:     br,
		Router:    rt,
		Workflows: wf,
		Engines:   engine.NewRegistry(engine.NewAPIAdapter(gw.URL, "", nil)),
		Auth:      au,
		Broker:    NewBroker(),
		Version:   "v1.16.5-test",
	}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"prefix":"git st","mode":"command"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("command suggest status=%d body=%s", rec.Code, rec.Body.String())
	}
	temp, ok := captured["temperature"].(float64)
	if !ok || temp != 0.0 {
		t.Fatalf("expected greedy temperature=0.0 in command mode, got %v (present=%v)", captured["temperature"], ok)
	}
	if prompt, _ := captured["prompt"].(string); !strings.Contains(prompt, "common runnable command") {
		t.Fatalf("expected runnable command prompt guidance, got:\n%s", prompt)
	}

	// 3. POST /api/v1/runs/race returns HTTP 404 domain error for nonexistent project.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/runs/race", bytes.NewBufferString(`{"project_id":"missing-race-proj","brief":"build feature"}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for nonexistent race project, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `project \"missing-race-proj\" not found`) {
		t.Fatalf("expected clean domain error in race 404, got %s", rec.Body.String())
	}
}
