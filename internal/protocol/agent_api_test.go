package protocol

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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

func TestAgentPantheonGETRestrictsRoutes(t *testing.T) {
	srv, _ := newTestForgeServer(t, "server-token")
	if out, err := srv.Workflows.PantheonGET(t.Context(), "/api/v1/runs?limit=1"); err != nil || !strings.Contains(out, `"runs"`) {
		t.Fatalf("in-process GET did not reach the runs API: %q, %v", out, err)
	}
	for _, path := range []string{"/api/v1/config", "/api/v1/runs-extra", "/api/v1/runs/../config", "/api/v1/runs/%2e%2e/config", "https://example.com/api/v1/runs", "//elsewhere/api/v1/runs"} {
		if _, err := srv.Workflows.PantheonGET(t.Context(), path); err == nil {
			t.Errorf("in-process GET allowed %q", path)
		}
	}
}
