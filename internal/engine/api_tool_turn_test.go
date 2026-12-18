package engine

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAPIAdapterClassifiesWorkErrorsAndRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, body, code string
		status           int
		agentOnly        bool
	}{
		{"zero choices", `{"choices":[]}`, ErrCodeWorkError, http.StatusOK, false},
		{"empty choice", `{"choices":[{"finish_reason":"stop","message":{"content":" "}}]}`, ErrCodeWorkError, http.StatusOK, false},
		{"invalid tool json", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"function":{"name":"finish","arguments":"{"}}]}}]}`, ErrCodeWorkError, http.StatusOK, true},
		{"invalid tool wire type", `{"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"function":{"name":"finish","arguments":{}}}]}}]}`, ErrCodeWorkError, http.StatusOK, false},
		{"malformed tool request", `{"error":{"message":"Malformed tool arguments","type":"invalid_request_error"}}`, ErrCodeWorkError, http.StatusBadRequest, false},
		{"invalid request", `{"error":{"message":"Invalid field: messages"}}`, ErrCodeInvalidRequest, http.StatusBadRequest, false},
		{"explicit provider rejection", `{"error":{"code":"model_not_found","type":"invalid_request_error"}}`, ErrCodeProviderError, http.StatusBadRequest, false},
		{"finish filter", `{"choices":[{"finish_reason":"content_filter","message":{"content":""}}]}`, ErrCodeProviderError, http.StatusOK, false},
		{"refusal", `{"choices":[{"finish_reason":"stop","message":{"refusal":"I cannot help with that"}}]}`, ErrCodeProviderError, http.StatusOK, false},
		{"data inspection success status", `{"error":{"code":"data_inspection_failed"}}`, ErrCodeProviderError, http.StatusOK, false},
		{"data inspection error status", `{"error":{"code":"data_inspection_failed"}}`, ErrCodeProviderError, http.StatusBadRequest, false},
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
				if !tc.agentOnly {
					_, err = adapter.RunTurn(t.Context(), req, events)
					check("bundle", err)
				}
			}
		})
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
					`data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":4}}`,
					"data: " + payload, "data: [DONE]", "",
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
