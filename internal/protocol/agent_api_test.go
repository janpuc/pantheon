package protocol

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/brain"
)

func TestRunMCPRouteRejectsBadToken(t *testing.T) {
	_, h := newTestForgeServer(t, "server-token")
	for _, token := range []string{"", "wrong-token", "server-token"} {
		req := httptest.NewRequest(http.MethodPost, "/mcp/run/test-run", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("run MCP returned HTTP %d: %s", rec.Code, rec.Body.String())
		}
	}
}

func TestAgentRunAPIReturnsFailedRunErrorAndToolDetail(t *testing.T) {
	srv, _ := newTestForgeServer(t, "server-token")
	ctx := t.Context()
	run := &brain.Run{ID: "agent-stop", Status: "failed", Verdict: &brain.RunVerdict{Summary: "Output budget reached."}}
	if err := srv.Brain.Store.UpsertRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	st := &brain.RunStep{RunID: run.ID, Phase: "tool", Status: "done", Detail: "Arguments: {}\nOutput: [REDACTED_TOKEN]"}
	if err := srv.Brain.Store.UpsertRunStep(ctx, st); err != nil {
		t.Fatal(err)
	}
	get := func(path string, out any) {
		t.Helper()
		raw, err := srv.Workflows.PantheonGET(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(raw), out); err != nil {
			t.Fatal(err)
		}
	}
	var got brain.Run
	get("/api/v1/runs/agent-stop", &got)
	if got.Error != run.Verdict.Summary {
		t.Fatalf("run error was not exposed: %+v", got)
	}
	var rail struct{ Steps []brain.RunStep }
	get("/api/v1/runs/agent-stop/steps", &rail)
	if len(rail.Steps) != 1 || rail.Steps[0].Detail != st.Detail {
		t.Fatalf("tool detail was not exposed: %+v", rail)
	}
}

func TestAgentPantheonGETRestrictsRoutes(t *testing.T) {
	srv, _ := newTestForgeServer(t, "server-token")
	for _, allowed := range []string{"/api/v1/runs?limit=1", "/api/v1/snapshot", "/api/v1/rsi/metrics", "/api/v1/agents", "/api/v1/rules", "/api/v1/watchers", "/api/v1/incidents"} {
		if out, err := srv.Workflows.PantheonGET(t.Context(), allowed); err != nil || strings.TrimSpace(out) == "" {
			t.Fatalf("in-process GET failed on allowed path %q: %q, %v", allowed, out, err)
		}
	}
	for _, path := range []string{"/api/v1/config", "/api/v1/runs-extra", "/api/v1/runs/../config", "/api/v1/runs/%2e%2e/config", "https://example.com/api/v1/runs", "//elsewhere/api/v1/runs"} {
		if _, err := srv.Workflows.PantheonGET(t.Context(), path); err == nil {
			t.Errorf("in-process GET allowed %q", path)
		} else if !strings.HasPrefix(err.Error(), agenttools.PolicyRefusalPrefix) || !strings.Contains(err.Error(), "/api/v1/runs") || !strings.Contains(err.Error(), "/api/v1/rsi/metrics") {
			t.Errorf("in-process GET refusal for %q was not labeled with the allowed prefixes: %v", path, err)
		}
	}
}
