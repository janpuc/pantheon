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

	"github.com/janpuc/pantheon/internal/localai"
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

func TestFormatUserErrorUnwrapsEmbeddedJSON(t *testing.T) {
	raw := errors.New(`HTTP 404: {"error":"project \"demo\" not found","code":"not_found","detail":"project \"demo\" not found","retryable":false}`)
	summary, detail, retryable := FormatUserError(raw)
	if summary != `project "demo" not found` {
		t.Fatalf("expected unwrapped server summary, got %q", summary)
	}
	if detail == "" || retryable {
		t.Fatalf("expected non-empty detail and retryable=false, got detail=%q retryable=%v", detail, retryable)
	}
}

type fakeProvider struct {
	st localai.ProviderStatus
}

func (f *fakeProvider) Name() string                                                               { return f.st.Active }
func (f *fakeProvider) Status() localai.ProviderStatus                                             { return f.st }
func (f *fakeProvider) Prewarm(context.Context, localai.PrewarmRequest)                            {}
func (f *fakeProvider) StreamComplete(context.Context, localai.CompleteRequest, func(string)) (string, error) {
	return "", nil
}
func (f *fakeProvider) NextStep(context.Context, localai.NextStepRequest) (string, error)          { return "", nil }
func (f *fakeProvider) ClassifyCommand(context.Context, localai.ClassifyCommandRequest) (localai.CommandRisk, error) {
	return localai.CommandRisk{}, nil
}
func (f *fakeProvider) TriageOutput(context.Context, localai.TriageOutputRequest) (string, error)  { return "", nil }
func (f *fakeProvider) SummarizeTitle(context.Context, localai.TabTitleRequest) (string, error)    { return "", nil }
func (f *fakeProvider) OCRImage(context.Context, string) (string, error)                           { return "", nil }

func TestAppleRecoveryProbeSchedulingGating(t *testing.T) {
	// 1. Non-native build (Linux/Windows/Intel): strictly zero ticks.
	mLinux := NewModel(nil, "")
	mLinux.intelCfg.Provider = "auto"
	mLinux.localAI = &fakeProvider{st: localai.ProviderStatus{Requested: "auto", Active: "remote", NativeCompiled: false}}
	if mLinux.shouldScheduleAppleRecoveryProbe() || mLinux.maybeArmAppleRecoveryProbe() != nil {
		t.Fatalf("expected zero Apple recovery probes on non-native build")
	}

	// 2. Native macOS build with provider=remote or off: strictly zero ticks.
	for _, mode := range []string{"remote", "off"} {
		m := NewModel(nil, "")
		m.intelCfg.Provider = mode
		m.localAI = &fakeProvider{st: localai.ProviderStatus{Requested: mode, Active: mode, NativeCompiled: true}}
		if m.shouldScheduleAppleRecoveryProbe() || m.maybeArmAppleRecoveryProbe() != nil {
			t.Fatalf("expected zero Apple recovery probes when provider=%q", mode)
		}
	}

	// 3. Native macOS build already active on apple: strictly zero ticks.
	mActive := NewModel(nil, "")
	mActive.intelCfg.Provider = "auto"
	mActive.localAI = &fakeProvider{st: localai.ProviderStatus{Requested: "auto", Active: "apple", NativeCompiled: true, AppleAvailable: true}}
	if mActive.shouldScheduleAppleRecoveryProbe() || mActive.maybeArmAppleRecoveryProbe() != nil {
		t.Fatalf("expected zero Apple recovery probes when Apple ANE is already active")
	}

	// 4. Native macOS build fallen back to remote under auto/apple: arms exactly once.
	for _, mode := range []string{"auto", "apple"} {
		mFallback := NewModel(nil, "")
		mFallback.intelCfg.Provider = mode
		mFallback.localAI = &fakeProvider{st: localai.ProviderStatus{Requested: mode, Active: "remote", NativeCompiled: true, AppleAvailable: false}}
		if !mFallback.shouldScheduleAppleRecoveryProbe() {
			t.Fatalf("expected recovery probe eligible when NativeCompiled=true and Active=remote (mode=%q)", mode)
		}
		if cmd := mFallback.maybeArmAppleRecoveryProbe(); cmd == nil {
			t.Fatalf("expected non-nil tick command on first arm (mode=%q)", mode)
		}
		if cmd := mFallback.maybeArmAppleRecoveryProbe(); cmd != nil {
			t.Fatalf("expected second arm while already armed to return nil (mode=%q)", mode)
		}
	}
}
