package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
)

func TestCleanRawSuggestSuffix(t *testing.T) {
	cases := []struct {
		name             string
		text             string
		finishReason     string
		hadTrailingSpace bool
		want             string
	}{
		{
			name:             "trailing space strips single leading space cleanly",
			text:             " deployment is failing",
			finishReason:     "stop",
			hadTrailingSpace: true,
			want:             "deployment is failing",
		},
		{
			name:             "trailing space discards mid-word suffix",
			text:             "ux deployment",
			finishReason:     "stop",
			hadTrailingSpace: true,
			want:             "",
		},
		{
			name:             "trailing space discards comma continuation",
			text:             ", then restart pods",
			finishReason:     "stop",
			hadTrailingSpace: true,
			want:             "",
		},
		{
			name:             "no trailing space preserves leading space naturally",
			text:             " deployment is not running in namespace ai.",
			finishReason:     "stop",
			hadTrailingSpace: false,
			want:             " deployment is not running in namespace ai.",
		},
		{
			name:             "no trailing space preserves comma naturally",
			text:             ", what is the best way to test it?",
			finishReason:     "stop",
			hadTrailingSpace: false,
			want:             ", what is the best way to test it?",
		},
		{
			name:             "no trailing space preserves mid-word letters naturally",
			text:             "iveness probe for the pantheon deployment.",
			finishReason:     "stop",
			hadTrailingSpace: false,
			want:             "iveness probe for the pantheon deployment.",
		},
		{
			name:             "trims cleanly after first complete sentence when >=12 chars",
			text:             " in namespace ai. What is the status of restate",
			finishReason:     "length",
			hadTrailingSpace: false,
			want:             " in namespace ai.",
		},
		{
			name:             "trims chopped trailing half-word when finish_reason is length",
			text:             " the deployment and service YAMLs for panth",
			finishReason:     "length",
			hadTrailingSpace: false,
			want:             " the deployment and service YAMLs for",
		},
		{
			name:             "strips accidental think and im_end tags",
			text:             "<think>hmm</think> logs for pantheon<|im_end|>",
			finishReason:     "stop",
			hadTrailingSpace: false,
			want:             " logs for pantheon",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := cleanRawSuggestSuffix(tc.text, tc.finishReason, tc.hadTrailingSpace)
			if got != tc.want {
				t.Fatalf("cleanRawSuggestSuffix(%q, %q, %v) = %q, want %q", tc.text, tc.finishReason, tc.hadTrailingSpace, got, tc.want)
			}
		})
	}
}

func TestCleanSuggestSuffixFallback(t *testing.T) {
	cases := []struct {
		name   string
		prefix string
		raw    string
		want   string
	}{
		{
			name:   "mid-word stays attached on short prefix token",
			prefix: "check why the fl",
			raw:    "ux",
			want:   "ux",
		},
		{
			name:   "inserts leading space for standalone word after finished word",
			prefix: "to the cluster",
			raw:    "with the expected namespace",
			want:   " with the expected namespace",
		},
		{
			name:   "punctuation stays attached directly after finished word",
			prefix: "check the cluster",
			raw:    ", then restart",
			want:   ", then restart",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := cleanSuggestSuffix(tc.prefix, tc.raw)
			if got != tc.want {
				t.Fatalf("cleanSuggestSuffix(%q, %q) = %q, want %q", tc.prefix, tc.raw, got, tc.want)
			}
		})
	}
}

func TestStreamSuggestRawCompletionsBPEAndFallback(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	_ = store.UpsertProject(ctx, &brain.Project{
		ID:   "todo-demo",
		Name: "Todo Demo",
		Resume: &brain.ProjectResume{
			CurrentState:        "HTTP handlers and SQLite tests are passing.",
			NextSuggestedAction: "Wire Prometheus metrics and deploy to ai namespace.",
		},
	})
	appendMsg := func(kind, text string) {
		p, _ := json.Marshal(map[string]any{"text": text})
		_ = store.AppendEvent(ctx, &brain.Event{
			SessionID: "default",
			ProjectID: "todo-demo",
			Kind:      brain.EventKind(kind),
			Payload:   p,
		})
	}
	appendMsg("user_msg", "How is the todo-demo build looking?")
	appendMsg("tool_event", "tool telemetry noise")
	appendMsg("assistant_msg", "The todo-demo HTTP server passes all unit tests.")
	appendMsg("user_msg", "Check the flux kustomization in ai.")
	appendMsg("assistant_msg", "Flux kustomization pantheon is ready.")

	_ = store.CreateTask(ctx, &brain.Task{
		ProjectID: "todo-demo",
		Kind:      "human_gate",
		Title:     "Approve todo-demo release",
		Status:    brain.TaskStatus("waiting_human"),
		Card:      &brain.InboxCard{Summary: "Approve todo-demo release"},
	})

	var capturedPath string
	var capturedBody map[string]any
	nextRawText := " deployment is failing"
	nextFinishReason := "stop"
	mockGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedBody = nil
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/completions" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"text": nextRawText, "finish_reason": nextFinishReason},
				},
			})
			return
		}
		http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
	}))
	defer mockGW.Close()

	rt := router.New(store, "gemini/gemini-4-neon")
	reg := engine.NewRegistry(engine.NewAPIAdapter(mockGW.URL, "", nil))
	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:   brain.NewEngine(store, "", ""),
		Router:  rt,
		Engines: reg,
		Auth:    au,
		Broker:  NewBroker(),
		Version: "v1.9.3-test",
	}
	h := srv.Handler()

	// 1. Without roles.microTask -> returns empty suffix with zero gateway calls.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"Check why the flux "}`)))
	if rec.Code != http.StatusOK || capturedBody != nil {
		t.Fatalf("expected empty suffix and zero calls without microTask, code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. With roles.microTask (Qwen3) -> calls /completions with open <|im_start|>user\n<sendPrefix>,
	// stripping trailing space before sending and stripping single leading space from response.
	rt.SetRolesConfig(router.RolesConfig{MicroTask: "local/qwen3-1.7b"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"Check why the flux "}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if capturedPath != "/completions" {
		t.Fatalf("expected primary /completions call, got %q", capturedPath)
	}
	promptStr, _ := capturedBody["prompt"].(string)
	if !strings.HasSuffix(promptStr, "<|im_start|>user\nCheck why the flux") {
		t.Fatalf("expected open ChatML user turn with stripped trailing space, got:\n%s", promptStr)
	}
	for _, want := range []string{
		"<|im_start|>system\nYou are Pantheon, a helpful engineering assistant.",
		"Project: todo-demo.",
		"Open inbox: Approve todo-demo release",
		"<|im_start|>user\nHow is the todo-demo build looking?<|im_end|>",
		"<|im_start|>assistant\n<think>\n</think>\nThe todo-demo HTTP server passes all unit tests.<|im_end|>",
		"<|im_start|>user\nCheck the flux kustomization in ai.<|im_end|>",
	} {
		if !strings.Contains(promptStr, want) {
			t.Fatalf("expected prompt to contain %q, got:\n%s", want, promptStr)
		}
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "deployment is failing" {
		t.Fatalf("expected trailing-space normalized suffix 'deployment is failing', got %+v", out)
	}

	// 3. Trailing space + comma/mid-word response is safely discarded.
	nextRawText = ", then check logs"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"Check why the flux "}`)))
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "" {
		t.Fatalf("expected comma after trailing space to be discarded, got %+v", out)
	}

	// 4. No trailing space preserves leading comma and trims chopped word on finish_reason=='length'.
	nextRawText = ", what is the best way to test panth"
	nextFinishReason = "length"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"When deployed to the cluster"}`)))
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != ", what is the best way to test" {
		t.Fatalf("expected natural comma + trimmed trailing partial word, got %+v", out)
	}

	// 5. HTTP 404/405/501 on /completions cleanly falls back to /chat/completions.
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented} {
		var sawCompletions, sawChat bool
		fallbackGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/completions":
				sawCompletions = true
				http.Error(w, "not supported", status)
			case "/chat/completions":
				sawChat = true
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{
						{"message": map[string]any{"role": "assistant", "content": "with the expected namespace"}},
					},
				})
			}
		}))
		srv.Engines = engine.NewRegistry(engine.NewAPIAdapter(fallbackGW.URL, "", nil))
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"to the cluster"}`)))
		fallbackGW.Close()
		if !sawCompletions || !sawChat {
			t.Fatalf("status %d: expected /completions then /chat/completions fallback (completions=%v chat=%v)", status, sawCompletions, sawChat)
		}
		out = nil
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out["suffix"] != " with the expected namespace" {
			t.Fatalf("status %d: expected fallback suffix ' with the expected namespace', got %+v", status, out)
		}
	}

	// 6. Timeout handling: slow gateway (>1500ms) returns HTTP 200 {"suffix":""} silently.
	slowGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2200 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer slowGW.Close()
	srv.Engines = engine.NewRegistry(engine.NewAPIAdapter(slowGW.URL, "", nil))
	start := time.Now()
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"check pods "}`)))
	if rec.Code != http.StatusOK || time.Since(start) > 2000*time.Millisecond {
		t.Fatalf("expected 200 within 1500ms timeout, code=%d elapsed=%s", rec.Code, time.Since(start))
	}
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "" {
		t.Fatalf("expected empty suffix on timeout, got %+v", out)
	}
}
