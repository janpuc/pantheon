//go:build e2e

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEngineErrorProviderFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  *EngineError
		want bool
	}{
		{"rate limit", ClassifyError(errors.New("too many requests"), http.StatusTooManyRequests), true},
		{"quota", ClassifyError(errors.New("insufficient_quota"), 0), true},
		{"upstream", ClassifyError(errors.New("gateway unavailable"), http.StatusServiceUnavailable), true},
		{"sub-runner", ClassifySubRunnerError(errors.New("connection refused"), 0, 0), true},
		{"auth", ClassifyError(errors.New("login expired"), 0), true},
		{"content filter", ClassifyError(ModelFinishRefusal("data_inspection_failed"), 0), true},
		{"model refusal", ClassifyError(errors.New("model unavailable"), http.StatusNotFound), true},
		{"timeout", ClassifyError(context.DeadlineExceeded, 0), true},
		{"provider error", &EngineError{Code: ErrCodeProviderError}, true},
		{"output limit", &EngineError{Code: ErrCodeOutputLimit}, false},
		{"tool use failed echoing model text", ClassifyError(errors.New(`{"error":{"code":"tool_use_failed","failed_generation":"show model not found"}}`), http.StatusBadRequest), false},
		{"work error with provider-shaped text", &EngineError{Code: ErrCodeWorkError, Detail: "data_inspection_failed"}, false},
		{"cancelled", ClassifyError(context.Canceled, 0), false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.ProviderFailure(); got != tc.want {
				t.Errorf("ProviderFailure() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClassifyErrorCategories(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		status    int
		wantCode  string
		wantRetry bool
		wantText  string
	}{
		{
			name:      "subscription runner connection refused hides ClusterIP",
			err:       errors.New(`call subscription runner: Post "http://pantheon-sub-runner:9090/v1/turn": dial tcp 192.0.2.10:9090: connect: connection refused`),
			wantCode:  ErrCodeSubRunnerUnreachable,
			wantRetry: true,
			wantText:  "Subscription runner temporarily unreachable",
		},
		{
			name:      "rate limited 429 is retryable",
			err:       errors.New("llm gateway status 429: too many requests"),
			status:    http.StatusTooManyRequests,
			wantCode:  ErrCodeRateLimited,
			wantRetry: true,
			wantText:  "Model rate-limited by provider",
		},
		{
			name:      "upstream 503 is retryable",
			err:       errors.New("llm gateway status 503: service unavailable"),
			status:    http.StatusServiceUnavailable,
			wantCode:  ErrCodeUpstreamUnavailable,
			wantRetry: true,
			wantText:  "Model provider temporarily unavailable",
		},
		{
			name:      "upstream 529 overloaded is retryable",
			err:       errors.New("llm gateway status 529: overloaded"),
			status:    529,
			wantCode:  ErrCodeUpstreamUnavailable,
			wantRetry: true,
			wantText:  "Model provider temporarily unavailable",
		},
		{
			name:      "deadline exceeded is retryable timeout",
			err:       context.DeadlineExceeded,
			wantCode:  ErrCodeTimeout,
			wantRetry: true,
			wantText:  "Model timed out before responding",
		},
		{
			name:      "401 auth expired is non-retryable",
			err:       errors.New("subscription runner status 401: login expired"),
			status:    http.StatusUnauthorized,
			wantCode:  ErrCodeAuthExpired,
			wantRetry: false,
			wantText:  "Subscription login expired (run pantheon doctor)",
		},
		{
			name:      "400 invalid request is non-retryable",
			err:       errors.New("llm gateway status 400: invalid model parameter"),
			status:    http.StatusBadRequest,
			wantCode:  ErrCodeInvalidRequest,
			wantRetry: false,
			wantText:  "Request rejected by model provider",
		},
		{
			name:      "context canceled is never retryable",
			err:       context.Canceled,
			wantCode:  ErrCodeCancelled,
			wantRetry: false,
			wantText:  "Request cancelled",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ee := ClassifyError(tc.err, tc.status)
			if ee.Code != tc.wantCode || ee.Retryable != tc.wantRetry || ee.Summary != tc.wantText {
				t.Fatalf("ClassifyError(%q, %d) = %+v, want code=%s retryable=%v summary=%q", tc.err, tc.status, ee, tc.wantCode, tc.wantRetry, tc.wantText)
			}
			if strings.Contains(ee.Summary, "192.0.2.") {
				t.Fatalf("summary must never expose internal ClusterIP: %q", ee.Summary)
			}
		})
	}
}

type flakyRoundTripper struct {
	attempts *atomic.Int32
	failFor  int32
	base     http.RoundTripper
}

func (f *flakyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	n := f.attempts.Add(1)
	if n <= f.failFor {
		return nil, errors.New(`Post "http://pantheon-sub-runner:9090/v1/turn": dial tcp 192.0.2.10:9090: connect: connection refused`)
	}
	return f.base.RoundTrip(req)
}

func TestRemoteSubAdapterRetriesConnectionRefusedAndRecovers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(TurnResult{
			Engine: "acp",
			Model:  "sub/agy/gemini-4-neon",
			Text:   "Recovered cleanly after rollout",
			Steps:  1,
		})
	}))
	defer srv.Close()

	var attempts atomic.Int32
	ad := NewRemoteSubAdapter("acp", srv.URL, "tok", "agy")
	ad.RetryBackoffs = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}
	ad.HTTPClient = &http.Client{
		Transport: &flakyRoundTripper{attempts: &attempts, failFor: 2, base: srv.Client().Transport},
	}

	var statuses []string
	res, err := ad.RunTurn(context.Background(), TurnRequest{
		Model:      "sub/agy/gemini-4-neon",
		UserPrompt: "check status",
	}, func(ev StreamEvent) {
		if ev.Type == "status" {
			statuses = append(statuses, ev.Message)
		}
	})
	if err != nil {
		t.Fatalf("expected recovery on attempt 3, got err: %v", err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("attempts = %d, want 3", attempts.Load())
	}
	if res.Text != "Recovered cleanly after rollout" {
		t.Fatalf("unexpected text: %q", res.Text)
	}
	if len(statuses) != 2 || !strings.Contains(statuses[0], "(2/4)") || !strings.Contains(statuses[1], "(3/4)") {
		t.Fatalf("expected 2 retry status events, got %+v", statuses)
	}
}

func TestRemoteSubAdapterNoDuplicateRetryAfterPartialStream(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		_ = json.NewEncoder(w).Encode(RemoteSubStreamEvent{
			Type:  "event",
			Event: &StreamEvent{Type: "text_delta", Text: "partial answer"},
		})
		if fl != nil {
			fl.Flush()
		}
		// Close without final result to simulate mid-stream drop.
	}))
	defer srv.Close()

	ad := NewRemoteSubAdapter("acp", srv.URL, "tok", "agy")
	ad.RetryBackoffs = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}

	var gotDelta string
	_, err := ad.RunTurn(context.Background(), TurnRequest{
		Model:      "sub/agy/gemini-4-neon",
		UserPrompt: "stream me",
	}, func(ev StreamEvent) {
		if ev.Type == "text_delta" {
			gotDelta += ev.Text
		}
	})
	if err == nil {
		t.Fatalf("expected error on stream drop without final result")
	}
	if gotDelta != "partial answer" {
		t.Fatalf("expected partial delta before drop, got %q", gotDelta)
	}
	if attempts.Load() != 1 {
		t.Fatalf("must NOT retry after partial output was already emitted: attempts=%d", attempts.Load())
	}
}

func TestAPIAdapterRetries429RetryAfterAndFastFails401(t *testing.T) {
	// 1. 429 with Retry-After recovers on attempt 2.
	var attempts429 atomic.Int32
	srv429 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts429.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": "OK after 429"}},
			},
		})
	}))
	defer srv429.Close()

	api := NewAPIAdapter(srv429.URL, "key", nil)
	api.RetryBackoffs = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}

	var statuses []string
	start := time.Now()
	res, err := api.RunTurn(context.Background(), TurnRequest{
		Model:      "gemini/gemini-4-neon",
		UserPrompt: "hi",
	}, func(ev StreamEvent) {
		if ev.Type == "status" {
			statuses = append(statuses, ev.Message)
		}
	})
	if err != nil {
		t.Fatalf("expected recovery after 429, got %v", err)
	}
	if attempts429.Load() != 2 || res.Text != "OK after 429" {
		t.Fatalf("attempts=%d text=%q", attempts429.Load(), res.Text)
	}
	if time.Since(start) < 900*time.Millisecond {
		t.Fatalf("expected Retry-After: 1 to be honored, elapsed=%s", time.Since(start))
	}
	if len(statuses) != 1 || !strings.Contains(statuses[0], "(2/3)") {
		t.Fatalf("expected 1 retry status event, got %+v", statuses)
	}

	// 2. 401 fast-fails on attempt 1 with ErrCodeAuthExpired and Retryable=false.
	var attempts401 atomic.Int32
	srv401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts401.Add(1)
		http.Error(w, "invalid api key", http.StatusUnauthorized)
	}))
	defer srv401.Close()

	api401 := NewAPIAdapter(srv401.URL, "bad", nil)
	api401.RetryBackoffs = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
	_, err = api401.RunTurn(context.Background(), TurnRequest{
		Model:      "gemini/gemini-4-neon",
		UserPrompt: "hi",
	}, nil)
	if err == nil {
		t.Fatalf("expected 401 error")
	}
	if attempts401.Load() != 1 {
		t.Fatalf("401 must fast-fail without retrying: attempts=%d", attempts401.Load())
	}
	var ee *EngineError
	if !errors.As(err, &ee) || ee.Code != ErrCodeAuthExpired || ee.Retryable {
		t.Fatalf("expected non-retryable ErrCodeAuthExpired, got %#v (%v)", ee, err)
	}

	// 3. ParseRetryAfter caps waits at 10s.
	if d := ParseRetryAfter("120"); d != 10*time.Second {
		t.Fatalf("ParseRetryAfter(120) = %s, want 10s", d)
	}
	if d := ParseRetryAfter("2"); d != 2*time.Second {
		t.Fatalf("ParseRetryAfter(2) = %s, want 2s", d)
	}
	_ = fmt.Sprintf("checked")
}
