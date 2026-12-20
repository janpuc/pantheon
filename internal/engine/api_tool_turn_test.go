package engine

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAPIAdapterClassifiesWorkErrorsAndRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, body, code string
		status           int
	}{
		{"zero choices", `{"choices":[]}`, ErrCodeWorkError, http.StatusOK},
		{"empty choice", `{"choices":[{"finish_reason":"stop","message":{"content":" "}}]}`, ErrCodeWorkError, http.StatusOK},
		{"invalid tool json", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"function":{"name":"finish","arguments":"{"}}]}}]}`, ErrCodeWorkError, http.StatusOK},
		{"invalid tool list", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":{}}}]}`, ErrCodeWorkError, http.StatusOK},
		{"invalid tool name", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"function":{"name":17}}]}}]}`, ErrCodeWorkError, http.StatusOK},
		{"invalid tool type", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"type":[]}]}}]}`, ErrCodeWorkError, http.StatusOK},
		{"invalid tool wire type", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"function":{"name":"finish","arguments":{}}}]}}]}`, ErrCodeWorkError, http.StatusOK},
		{"malformed tool request", `{"error":{"message":"Malformed tool arguments for content_filter","type":"invalid_request_error"}}`, ErrCodeWorkError, http.StatusBadRequest},
		{"invalid request", `{"error":{"message":"Invalid field: content_filter"}}`, ErrCodeInvalidRequest, http.StatusBadRequest},
		{"explicit provider rejection", `{"error":{"code":"model_not_found","type":"invalid_request_error"}}`, ErrCodeProviderError, http.StatusBadRequest},
		{"provider max_tokens range rejection", `{"error":{"code":"invalid_parameter_error","message":"Range of max_tokens should be [1, 131072]","type":"invalid_request_error"}}`, ErrCodeProviderError, http.StatusBadRequest},
		{"finish filter", `{"choices":[{"finish_reason":"content_filter","message":{"content":""}}]}`, ErrCodeProviderError, http.StatusOK},
		{"refusal", `{"choices":[{"finish_reason":"stop","message":{"refusal":"I cannot help with that"}}]}`, ErrCodeProviderError, http.StatusOK},
		{"data inspection success status", `{"error":{"code":"data_inspection_failed"}}`, ErrCodeProviderError, http.StatusOK},
		{"data inspection error status", `{"error":{"code":"data_inspection_failed","message":"Malformed tool arguments"}}`, ErrCodeProviderError, http.StatusBadRequest},
		{"filter type", `{"type":"content_policy_violation"}`, ErrCodeProviderError, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			adapter := NewAPIAdapter(srv.URL, "", nil)
			req := TurnRequest{Model: "test-model", DisableTools: true}
			check := func(path string, err error) {
				t.Helper()
				var failure *EngineError
				provider := tc.code == ErrCodeProviderError
				if !errors.As(err, &failure) || failure.Code != tc.code ||
					failure.ProviderFailure() != provider || failure.RefusedModel() != provider || failure.Retryable {
					t.Errorf("%s returned %+v (%v), want %s with provider failure %t", path, failure, err, tc.code, provider)
				}
			}
			for _, events := range []func(StreamEvent){nil, func(StreamEvent) {}} {
				_, err := adapter.CompleteToolTurn(t.Context(), req, nil, 0, events)
				check("agent", err)
				_, err = adapter.RunTurn(t.Context(), req, events)
				check("bundle", err)
			}
		})
	}
}

func TestBuildChatPayloadCapsUnconfiguredTurnMaxTokens(t *testing.T) {
	adapter := NewAPIAdapter("http://example.invalid", "", nil)
	raw, err := adapter.buildChatPayload(TurnRequest{Model: "alibaba/glm-5.4", apiMaxOutputTokens: 200000}, "alibaba/glm-5.4", []Message{{Role: "user", Content: "hi"}}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"max_tokens":32768`) {
		t.Fatalf("expected unconfigured turn max_tokens to clamp to 32768, got %s", raw)
	}
	adapter.ModelOptions = map[string]APIModelOptions{"alibaba/glm-5.4": {MaxOutputTokens: 65536}}
	raw, err = adapter.buildChatPayload(TurnRequest{Model: "alibaba/glm-5.4", apiMaxOutputTokens: 200000}, "alibaba/glm-5.4", []Message{{Role: "user", Content: "hi"}}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"max_tokens":65536`) {
		t.Fatalf("expected explicit MaxOutputTokens to win, got %s", raw)
	}
}

func TestAPIAdapterClassifiesStreamedRefusals(t *testing.T) {
	for _, payload := range []string{
		`{"choices":[{"finish_reason":"content_filter","delta":{}}]}`,
		`{"choices":[{"finish_reason":"stop","delta":{"refusal":"I cannot help with that"}}]}`,
		`{"error":{"code":"data_inspection_failed"}}`,
	} {
		t.Run(payload, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, strings.Join([]string{
					"data: " + payload,
					`data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":4}}`,
					"data: [DONE]", "",
				}, "\n\n"))
			}))
			defer srv.Close()
			adapter := NewAPIAdapter(srv.URL, "", nil)
			req := TurnRequest{Model: "test-model", DisableTools: true}
			turn, err := adapter.CompleteToolTurn(t.Context(), req, nil, 0, func(StreamEvent) {})
			if failure := ClassifyError(err, 0); !failure.ProviderFailure() || turn.Usage.OutputTokens != 4 {
				t.Fatalf("agent returned failure %+v and usage %+v", failure, turn.Usage)
			}
			res, err := adapter.RunTurn(t.Context(), req, func(StreamEvent) {})
			if failure := ClassifyError(err, 0); !failure.ProviderFailure() || res.OutputTokens != 4 {
				t.Fatalf("bundle returned failure %+v and result %+v", failure, res)
			}
		})
	}
}

func TestAPIAdapterStreamKeepsFirstErrorAndLaterUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{
			`data: {"choices":[{"delta":{"tool_calls":[{"function":{"name":"finish","arguments":{}}}]}}]}`,
			`data: {"error":{"code":"data_inspection_failed"}}`,
			`data: {"usage":{"prompt_tokens":12,"prompt_tokens_details":{"cached_tokens":5},"completion_tokens":4}}`,
			"data: [DONE]", "",
		}, "\n\n"))
	}))
	defer srv.Close()
	adapter := NewAPIAdapter(srv.URL, "", nil)
	turn, err := adapter.CompleteToolTurn(t.Context(), TurnRequest{Model: "test-model"}, nil, 0, func(StreamEvent) {})
	var failure *EngineError
	if !errors.As(err, &failure) || failure.Code != ErrCodeWorkError || failure.ProviderFailure() ||
		turn.Usage != (CompletionUsage{InputTokens: 12, CachedTokens: 5, OutputTokens: 4}) {
		t.Fatalf("lost first error or final usage: %+v %v", turn.Usage, err)
	}
}

// A provider error frame followed by keepalives must return within the short
// usage drain so the fallback starts while the original stream is still open.
func TestAPIAdapterStreamProviderErrorDoesNotWaitForKeepalives(t *testing.T) {
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"error\":{\"message\":\"Service unavailable\"}}\n\n")
		flusher.Flush()
		for {
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
				if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil {
					return
				}
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()
	defer close(done)
	adapter := NewAPIAdapter(srv.URL, "", nil)
	start := time.Now()
	_, err := adapter.CompleteToolTurn(t.Context(), TurnRequest{Model: "test-model"}, nil, 0, func(StreamEvent) {})
	var failure *EngineError
	if !errors.As(err, &failure) || !failure.ProviderFailure() {
		t.Fatalf("want a provider failure, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > postErrorUsageDrain+2*time.Second {
		t.Fatalf("provider error waited %s for the stream to end", elapsed)
	}
}
