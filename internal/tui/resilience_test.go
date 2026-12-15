package tui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientIdempotentGETRetryAndNonRetriedPOST(t *testing.T) {
	var getAttempts atomic.Int32
	var postAttempts atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/status":
			n := getAttempts.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"Pantheon server temporarily unavailable","code":"server_unavailable","retryable":true}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":          "v1.23.0",
				"foreground_model": "test/model",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/tanks/refresh":
			postAttempts.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"Quota probe temporarily unavailable","code":"upstream_unavailable","retryable":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "tok")
	client.GETRetryBackoffs = []time.Duration{time.Millisecond, time.Millisecond}

	st, err := client.FetchStatus(context.Background())
	if err != nil {
		t.Fatalf("expected GET /api/v1/status to succeed on attempt 2, got err: %v", err)
	}
	if st == nil || st.Version != "v1.23.0" {
		t.Fatalf("unexpected status payload: %+v", st)
	}
	if got := getAttempts.Load(); got != 2 {
		t.Fatalf("expected 2 GET attempts, got %d", got)
	}

	// Mutations (POST) must NOT auto-retry.
	err = client.doJSON(context.Background(), http.MethodPost, "/api/v1/tanks/refresh", nil, nil)
	if err == nil {
		t.Fatalf("expected POST 503 to return error")
	}
	if got := postAttempts.Load(); got != 1 {
		t.Fatalf("expected exactly 1 POST attempt (no mutation retry), got %d", got)
	}
	clean := FormatUserErrorSummary(err)
	if clean != "Quota probe temporarily unavailable" {
		t.Fatalf("expected structured error message, got %q", clean)
	}
}

func TestFormatUserErrorSanitizesTransportAndClusterIPs(t *testing.T) {
	raw := errors.New(`call subscription runner: Post "http://pantheon-sub-runner:9090/v1/turn": dial tcp 10.43.88.84:9090: connect: connection refused`)
	clean, detail, retryable := FormatUserError(raw)
	if strings.Contains(clean, "10.43.88.84") || strings.Contains(clean, "dial tcp") {
		t.Fatalf("FormatUserError leaked raw transport details: %q", clean)
	}
	if clean == "" || detail == "" || !retryable {
		t.Fatalf("expected non-empty summary/detail and retryable=true, got summary=%q detail=%q retryable=%v", clean, detail, retryable)
	}
}

func TestBridgeReconnectBackoffLadder(t *testing.T) {
	want := []time.Duration{
		1 * time.Second,
		2 * time.Second,
		5 * time.Second,
		10 * time.Second,
		30 * time.Second,
	}
	if len(bridgeReconnectLadder) != len(want) {
		t.Fatalf("expected %d backoff steps, got %d", len(want), len(bridgeReconnectLadder))
	}
	for i := range want {
		if bridgeReconnectLadder[i] != want[i] {
			t.Fatalf("step %d: expected %v, got %v", i, want[i], bridgeReconnectLadder[i])
		}
	}
}
