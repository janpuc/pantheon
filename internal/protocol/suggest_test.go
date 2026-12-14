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

func TestCleanSuggestSuffix(t *testing.T) {
	cases := []struct {
		name   string
		prefix string
		raw    string
		want   string
	}{
		{
			name:   "strips think tags and quotes",
			prefix: "check the pods in ",
			raw:    "<think>hmm</think>\n\"namespace ai\"\nextra line",
			want:   "namespace ai",
		},
		{
			name:   "strips unclosed think tag",
			prefix: "deploy ",
			raw:    "<think>reasoning truncated at 20 tokens",
			want:   "",
		},
		{
			name:   "strips echoed prefix case-insensitively",
			prefix: "Check why flux ",
			raw:    "check why flux kustomization failed",
			want:   "kustomization failed",
		},
		{
			name:   "deduplicates trailing word on space boundary",
			prefix: "refactor the ",
			raw:    "the app structure",
			want:   "app structure",
		},
		{
			name:   "preserves mid-word continuation without adding space",
			prefix: "check kuber",
			raw:    "netes pods",
			want:   "netes pods",
		},
		{
			name:   "strips Output label",
			prefix: "add tests for ",
			raw:    "Output: the suggest handler",
			want:   "the suggest handler",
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

func TestStreamSuggestEndpointAndMicroTaskPolicy(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	// Seed hot context: assistant reply + open inbox card.
	_ = store.UpsertProject(ctx, &brain.Project{ID: "todo-demo", Name: "Todo Demo"})
	evPayload, _ := json.Marshal(map[string]any{
		"text": "The todo-demo HTTP server passes all unit tests.",
	})
	_ = store.AppendEvent(ctx, &brain.Event{
		SessionID: "default",
		ProjectID: "todo-demo",
		Kind:      "assistant_msg",
		Payload:   evPayload,
	})
	_ = store.CreateTask(ctx, &brain.Task{
		ProjectID: "todo-demo",
		Kind:      "human_gate",
		Title:     "Approve todo-demo release",
		Status:    brain.TaskStatus("waiting_human"),
		Card:      &brain.InboxCard{Summary: "Approve todo-demo release"},
	})

	// Mock local/qwen3-1.7b gateway verifying enable_thinking=false, max_tokens=20, hot context.
	var capturedBody map[string]any
	mockGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": "<think>plan</think>the new suggest endpoint"}},
			},
		})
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
		Version: "v1.9.0-test",
	}
	h := srv.Handler()

	// 1. Without roles.microTask configured -> returns empty suffix cleanly (zero cloud quota burn).
	reqBody := bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"add unit tests for "}`)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", reqBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 without microTask, got %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "" {
		t.Fatalf("expected empty suffix when microTask unconfigured, got %+v", out)
	}
	if capturedBody != nil {
		t.Fatalf("gateway must not be called when roles.microTask is empty")
	}

	// 2. Configure roles.microTask -> calls local/qwen3-1.7b with hot context + enable_thinking=false.
	rt.SetRolesConfig(router.RolesConfig{MicroTask: "local/qwen3-1.7b"})
	reqBody = bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"add unit tests for "}`)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", reqBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with microTask, got %d: %s", rec.Code, rec.Body.String())
	}
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "the new suggest endpoint" {
		t.Fatalf("expected cleaned suffix, got %+v", out)
	}
	if out["model"] != "local/qwen3-1.7b" {
		t.Fatalf("expected model local/qwen3-1.7b, got %+v", out)
	}
	if capturedBody["model"] != "local/qwen3-1.7b" {
		t.Fatalf("expected gateway model local/qwen3-1.7b, got %+v", capturedBody["model"])
	}
	ctk, _ := capturedBody["chat_template_kwargs"].(map[string]any)
	if ctk == nil || ctk["enable_thinking"] != false {
		t.Fatalf("expected chat_template_kwargs.enable_thinking=false, got %+v", capturedBody["chat_template_kwargs"])
	}
	msgs, _ := capturedBody["messages"].([]any)
	sysMsg, _ := msgs[0].(map[string]any)["content"].(string)
	if !strings.Contains(sysMsg, "/no_think") || !strings.Contains(sysMsg, "Project: todo-demo") || !strings.Contains(sysMsg, "Approve todo-demo release") {
		t.Fatalf("expected compact hot context in system prompt, got %q", sysMsg)
	}

	// 3. Slash prefix -> skipped cleanly without calling gateway.
	capturedBody = nil
	reqBody = bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"/model "}`)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", reqBody))
	if rec.Code != http.StatusOK || capturedBody != nil {
		t.Fatalf("expected slash prefix to skip gateway, code=%d captured=%+v", rec.Code, capturedBody)
	}

	// 4. OpenAPI 3.1 includes stream.suggest.
	recSpec := httptest.NewRecorder()
	h.ServeHTTP(recSpec, httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", nil))
	if recSpec.Code != http.StatusOK || !strings.Contains(recSpec.Body.String(), `"stream.suggest"`) {
		t.Fatalf("expected /api/v1/openapi.json to expose stream.suggest, code=%d", recSpec.Code)
	}

	// 5. Timeout handling: slow gateway (>800ms) returns HTTP 200 {"suffix":""} silently.
	slowGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer slowGW.Close()
	srv.Engines = engine.NewRegistry(engine.NewAPIAdapter(slowGW.URL, "", nil))
	start := time.Now()
	reqBody = bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"check pods "}`)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", reqBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on timeout, got %d", rec.Code)
	}
	if elapsed := time.Since(start); elapsed > 1200*time.Millisecond {
		t.Fatalf("expected strict 800ms timeout, took %s", elapsed)
	}
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "" {
		t.Fatalf("expected empty suffix on timeout, got %+v", out)
	}
}
