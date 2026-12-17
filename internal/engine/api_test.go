package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAPIStreamOutputLimitPreservesUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking\"},\"finish_reason\":\"length\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":80}}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	res, err := NewAPIAdapter(srv.URL, "", nil).RunTurn(t.Context(), TurnRequest{Model: "test"}, func(StreamEvent) {})
	if ee := ClassifyError(err, 0); ee == nil || ee.Code != ErrCodeOutputLimit {
		t.Fatalf("expected output limit, got %v", err)
	}
	if res.FinishReason != "length" || res.InputTokens != 10 || res.OutputTokens != 80 {
		t.Fatalf("lost finish reason or usage: %+v", res)
	}
}

func TestAPIStreamDeadlineDoesNotReturnPartialText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1}}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	res, err := NewAPIAdapter(srv.URL, "", nil).RunTurn(ctx, TurnRequest{Model: "test"}, func(StreamEvent) {})
	if ee := ClassifyError(err, 0); ee == nil || ee.Code != ErrCodeTimeout {
		t.Fatalf("expected timeout, got %v", err)
	}
	if res.Text != "" || res.InputTokens != 5 || res.OutputTokens != 1 {
		t.Fatalf("returned partial text or lost usage: %+v", res)
	}
}
