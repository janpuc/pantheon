package protocol

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/workflow"
)

func TestCycle6ACPWebSocketCSWSHAndSecurityHeaders(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	br := brain.NewEngine(store, "", "")
	rt := router.New(store, "gemini/gemini-4-neon")
	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:     br,
		Router:    rt,
		Workflows: workflow.NewManager(workflow.Manager{Brain: br, Router: rt}),
		Auth:      au,
		Broker:    NewBroker(),
		Version:   "v1.16.6-test",
	}
	h := srv.Handler()

	// 1. /api/v1/acp/ws upgrader rejects cross-origin while permitting empty and same-origin.
	originCases := []struct {
		name   string
		host   string
		origin string
		want   bool
	}{
		{"empty origin", "pantheon.example.com", "", true},
		{"same origin", "pantheon.example.com", "https://pantheon.example.com", true},
		{"cross origin", "pantheon.example.com", "https://evil.example", false},
	}
	for _, tc := range originCases {
		t.Run("acp_ws_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://"+tc.host+"/api/v1/acp/ws", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if got := srv.upgrader.CheckOrigin(req); got != tc.want {
				t.Fatalf("s.upgrader.CheckOrigin(host=%q, origin=%q) = %v, want %v", tc.host, tc.origin, got, tc.want)
			}
		})
	}

	// 2. Baseline HTTP security headers on /, /api/v1/status, and /preview/.
	headerCases := []struct {
		path       string
		wantFrame  string
		wantStatus int
	}{
		{"/", "DENY", http.StatusOK},
		{"/api/v1/status", "DENY", http.StatusOK},
		{"/preview/run-missing/", "SAMEORIGIN", http.StatusNotFound},
	}
	for _, tc := range headerCases {
		t.Run("headers_"+tc.path, func(t *testing.T) {
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if rr.Code != tc.wantStatus {
				t.Fatalf("GET %s: expected status %d, got %d", tc.path, tc.wantStatus, rr.Code)
			}
			if got := rr.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("GET %s: X-Content-Type-Options = %q, want nosniff", tc.path, got)
			}
			if got := rr.Header().Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
				t.Fatalf("GET %s: Referrer-Policy = %q", tc.path, got)
			}
			if got := rr.Header().Get("Permissions-Policy"); got != "camera=(), microphone=(), geolocation=()" {
				t.Fatalf("GET %s: Permissions-Policy = %q", tc.path, got)
			}
			if got := rr.Header().Get("X-Frame-Options"); got != tc.wantFrame {
				t.Fatalf("GET %s: X-Frame-Options = %q, want %q", tc.path, got, tc.wantFrame)
			}
		})
	}
}
