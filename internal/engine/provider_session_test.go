package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/modelinfo"

	"github.com/janpuc/pantheon/internal/codemode"
)

func TestAPIProviderSessionHeaderOnEveryRequestPath(t *testing.T) {
	const model, id = "opencode-go/test-model", "worker-run-test"
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if got := r.Header.Get("x-opencode-session"); got != id {
			t.Errorf("path %s got session %q, want %q", r.URL.Path, got, id)
		}
		switch {
		case r.URL.Path == "/completions":
			_, _ = io.WriteString(w, `{"choices":[{"text":"ok"}]}`)
		case strings.Contains(r.Header.Get("Accept"), "text/event-stream"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
		default:
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
		}
	}))
	defer srv.Close()
	ad := NewAPIAdapter(srv.URL, "", nil)
	ad.Providers = map[string]ProviderEndpoint{"opencode-go": {BaseURL: srv.URL}}
	ctx := WithProviderSession(t.Context(), id)
	for _, call := range []func() error{
		func() error { _, err := ad.RunTurn(t.Context(), TurnRequest{Model: model, RunID: id}, nil); return err },
		func() error { _, err := ad.RunTurn(ctx, TurnRequest{Model: model}, func(StreamEvent) {}); return err },
		func() error { _, err := ad.Complete(ctx, model, "", "test"); return err },
		func() error { _, _, err := ad.CompleteWithUsage(ctx, model, "", "test"); return err },
		func() error { _, err := ad.CompleteRaw(ctx, model, "test", 8, 0, nil); return err },
		func() error { _, err := ad.CompleteSuggest(ctx, model, "", "test", 8, 0); return err },
	} {
		if err := call(); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 6 {
		t.Fatalf("got %d requests", calls.Load())
	}
}

func TestCustomProviderSessionHeaderMatchesEndpointPrefix(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("x-custom-session"); got != "custom-session" {
			t.Errorf("got custom provider session %q", got)
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer srv.Close()
	ad := NewAPIAdapter("", "", nil)
	ad.Providers = map[string]ProviderEndpoint{"custom": {BaseURL: srv.URL, SessionHeader: "x-custom-session"}}
	ctx := WithProviderSession(t.Context(), "custom-session")
	if _, err := ad.Complete(ctx, "CUSTOM /test-model", "", "test"); err != nil {
		t.Fatal(err)
	}
}

func TestProviderStatusControlsRetryAndPreservesSession(t *testing.T) {
	for _, status := range []int{400, 401, 403, 404, 408, 409, 422, 425, 429, 500, 502, 507} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int32
			var session string
			var mu sync.Mutex
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				n := calls.Add(1)
				got := r.Header.Get("x-opencode-session")
				if n == 1 {
					session = got
				}
				if got == "" || got != session {
					t.Errorf("session %q on attempt %d, want %q", got, n, session)
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "MissingSessionID at https://example.com/help")
			}))
			defer srv.Close()
			ad := NewAPIAdapter(srv.URL, "", nil)
			ad.RetryBackoffs = []time.Duration{time.Millisecond}
			_, err := ad.Complete(context.Background(), "opencode-go/test-model", "", "test")
			ee := ClassifyError(err, 0)
			want := int32(2)
			switch status {
			case 400, 401, 403, 404, 422:
				want = 1
			}
			if calls.Load() != want || ee.RefusedModel() != (want == 1) {
				t.Fatalf("calls %d, want %d, error %+v", calls.Load(), want, ee)
			}
			mapped := ee.WithModelOutcome("opencode-go/test-model", "Pantheon switched to the next model")
			action := "could not complete the request"
			if want == 1 {
				action = "refused the request"
			}
			expected := "test-model via OpenCode Go " + action + " (missing session header), so Pantheon switched to the next model."
			if mapped.Summary != expected || !strings.Contains(mapped.Detail, "https://example.com/help") {
				t.Fatalf("unexpected provider outcome: %+v", mapped)
			}
		})
	}
}

func TestDataInspectionFailedSkipsRetriesImmediately(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"code":"data_inspection_failed","message":"Input data may contain inappropriate content."}}`)
	}))
	defer srv.Close()

	ad := NewAPIAdapter(srv.URL, "", nil)
	ad.RetryBackoffs = []time.Duration{time.Millisecond, time.Millisecond}
	_, err := ad.Complete(context.Background(), "alibaba/test-model", "", "hello")
	if calls.Load() != 1 {
		t.Fatalf("expected 1 attempt with zero retries on data_inspection_failed, got %d", calls.Load())
	}
	ee := ClassifyError(err, 0)
	if ee.Retryable || !ee.RefusedModel() {
		t.Fatalf("expected non-retryable RefusedModel error, got %+v", ee)
	}
	mapped := ee.WithModelOutcome("alibaba/test-model", "Pantheon switched to the next model")
	if !strings.Contains(mapped.Summary, "content filter rejected the request") {
		t.Fatalf("expected content filter reason in summary, got %q", mapped.Summary)
	}
}

func TestModelOmitsTemperature(t *testing.T) {
	t.Cleanup(func() { modelinfo.Load(nil) })
	modelinfo.Load(map[string]modelinfo.Info{
		"vendor-a/test-model-a": {Traits: modelinfo.Traits{OmitTemperature: true}},
		"vendor-b/test-model-b": {Traits: modelinfo.Traits{OmitTemperature: true}},
		"vendor-c/test-model-c": {},
	})
	if modelOmitsTemperature("vendor-c/test-model-c") || modelOmitsTemperature("vendor-z/unknown") {
		t.Fatal("a model without the trait, or an unknown one, keeps its temperature")
	}
	for _, m := range []string{"vendor-a/test-model-a", "vendor-b/test-model-b"} {
		if !modelOmitsTemperature(m) {
			t.Errorf("expected modelOmitsTemperature(%q) == true", m)
		}
	}
	if modelOmitsTemperature("alibaba/qwen4-max") {
		t.Error("expected modelOmitsTemperature(alibaba/qwen4-max) == false")
	}
}

func TestDisableToolsOmitsCodeModeSchemas(t *testing.T) {
	var seenTools bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if _, ok := body["tools"]; ok {
			seenTools = true
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"summary\":\"ok\",\"files\":{\"a.go\":\"package a\"}}"}}]}`)
	}))
	defer srv.Close()

	ad := NewAPIAdapter(srv.URL, "", &codemode.Engine{})
	res, err := ad.RunTurn(context.Background(), TurnRequest{
		Model:        "alibaba/test-model",
		UserPrompt:   "emit json",
		MaxSteps:     1,
		DisableTools: true,
	}, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if seenTools {
		t.Fatal("expected tools omitted when DisableTools=true")
	}
	if !strings.Contains(res.Text, `"a.go"`) {
		t.Fatalf("unexpected response text: %q", res.Text)
	}
}
