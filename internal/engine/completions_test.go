package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAPIAdapterCompleteRawSuccessAndUnsupportedFallback(t *testing.T) {
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/completions" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"text": " deployment is healthy.", "finish_reason": "stop"},
			},
		})
	}))
	defer srv.Close()

	a := NewAPIAdapter(srv.URL, "tok", nil)
	res, err := a.CompleteRaw(context.Background(), "local/qwen3-1.7b", "<|im_start|>user\nCheck", 24, 0.1, []string{"<|im_end|>", "\n"})
	if err != nil {
		t.Fatalf("CompleteRaw: %v", err)
	}
	if res.Text != " deployment is healthy." || res.FinishReason != "stop" {
		t.Fatalf("unexpected CompleteRaw result: %+v", res)
	}
	if captured["model"] != "local/qwen3-1.7b" {
		t.Fatalf("expected model in payload, got %+v", captured)
	}

	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented} {
		unsupportedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unsupported", status)
		}))
		ua := NewAPIAdapter(unsupportedSrv.URL, "", nil)
		_, err := ua.CompleteRaw(context.Background(), "cloud/model", "prompt", 24, 0.1, nil)
		unsupportedSrv.Close()
		if !errors.Is(err, ErrCompletionsUnsupported) {
			t.Fatalf("status %d: expected ErrCompletionsUnsupported, got %v", status, err)
		}
	}
}
