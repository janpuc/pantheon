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
			name:   "mid-word stays attached on short prefix token",
			prefix: "check why the fl",
			raw:    "ux",
			want:   "ux",
		},
		{
			name:   "short inflection suffix stays attached on longer word",
			prefix: "check deploy",
			raw:    "ment status",
			want:   "ment status",
		},
		{
			name:   "inserts leading space for standalone word after finished word (no clusterwith mash)",
			prefix: "to the cluster",
			raw:    "with the expected namespace",
			want:   " with the expected namespace",
		},
		{
			name:   "inserts leading space for full non-inflection word after >=4 char word",
			prefix: "check the cluster",
			raw:    "health right now",
			want:   " health right now",
		},
		{
			name:   "punctuation stays attached directly after finished word",
			prefix: "check the cluster",
			raw:    ", then restart",
			want:   ", then restart",
		},
		{
			name:   "strips trailing partial-word overlap cleanly",
			prefix: "check why the f",
			raw:    "flux logs in ai",
			want:   "lux logs in ai",
		},
		{
			name:   "strips partial-word overlap on single character prompt",
			prefix: "c",
			raw:    "check flux kustomizations",
			want:   "heck flux kustomizations",
		},
		{
			name:   "preserves single leading space after finished word",
			prefix: "refactor todo-demo",
			raw:    " and add unit tests",
			want:   " and add unit tests",
		},
		{
			name:   "inserts leading space before standalone continuation word after finished word",
			prefix: "refactor todo-demo",
			raw:    "and add unit tests",
			want:   " and add unit tests",
		},
		{
			name:   "strips Output label and preserves intentional leading space",
			prefix: "refactor todo-demo",
			raw:    "Output:  to use postgres",
			want:   " to use postgres",
		},
		{
			name:   "handles multi-line prefix active line overlap",
			prefix: "First line context\ncheck f",
			raw:    "flux reconcile status",
			want:   "lux reconcile status",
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

	// Seed project resume state, multi-turn user+assistant history (interleaved with tool events), and open inbox card.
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
	appendMsg("tool_event", "noisy tool telemetry should not crowd out conversation")
	appendMsg("assistant_msg", "The todo-demo HTTP server passes all unit tests.")
	appendMsg("user_msg", "What should we ship next for todo-demo?")
	appendMsg("assistant_msg", "Next we should add Prometheus metrics and verify the Helm rollout.")

	_ = store.CreateTask(ctx, &brain.Task{
		ProjectID: "todo-demo",
		Kind:      "human_gate",
		Title:     "Approve todo-demo release",
		Status:    brain.TaskStatus("waiting_human"),
		Card:      &brain.InboxCard{Summary: "Approve todo-demo release"},
	})

	// Mock local/qwen3-1.7b gateway verifying enable_thinking=false, max_tokens=36, and rich multi-turn context.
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
				{"message": map[string]any{"role": "assistant", "content": "<think>plan</think>flux kustomization logs"}},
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
		Version: "v1.9.1-test",
	}
	h := srv.Handler()

	// 1. Without roles.microTask configured -> returns empty suffix cleanly (zero cloud quota burn).
	reqBody := bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"check f"}`)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", reqBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 without microTask, got %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "" || capturedBody != nil {
		t.Fatalf("expected empty suffix and zero gateway calls when microTask unconfigured, out=%+v", out)
	}

	// 2. Configure roles.microTask -> 1-char prefix and partial-word overlap work, rich multi-turn context included.
	rt.SetRolesConfig(router.RolesConfig{MicroTask: "local/qwen3-1.7b"})
	reqBody = bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"f"}`)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", reqBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for 1-char prefix, got %d: %s", rec.Code, rec.Body.String())
	}
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "lux kustomization logs" {
		t.Fatalf("expected partial-word stripped suffix 'lux kustomization logs', got %+v", out)
	}
	if maxTok, _ := capturedBody["max_tokens"].(float64); int(maxTok) != suggestMaxTokens {
		t.Fatalf("expected max_tokens=%d, got %v", suggestMaxTokens, capturedBody["max_tokens"])
	}
	ctk, _ := capturedBody["chat_template_kwargs"].(map[string]any)
	if ctk == nil || ctk["enable_thinking"] != false {
		t.Fatalf("expected chat_template_kwargs.enable_thinking=false, got %+v", capturedBody["chat_template_kwargs"])
	}
	msgs, _ := capturedBody["messages"].([]any)
	sysMsg, _ := msgs[0].(map[string]any)["content"].(string)
	for _, want := range []string{
		"/no_think",
		"Project: todo-demo",
		"Project state: HTTP handlers and SQLite tests are passing.",
		"Next action: Wire Prometheus metrics and deploy to ai namespace.",
		"User: How is the todo-demo build looking?",
		"Assistant: The todo-demo HTTP server passes all unit tests.",
		"User: What should we ship next for todo-demo?",
		"Assistant: Next we should add Prometheus metrics and verify the Helm rollout.",
		"Inbox: Approve todo-demo release",
	} {
		if !strings.Contains(sysMsg, want) {
			t.Fatalf("expected system prompt to contain %q, got:\n%s", want, sysMsg)
		}
	}

	for _, leaked := range []string{"the new suggest endpoint", "refactor todo-demo", "kustomization failed to reconcile"} {
		if strings.Contains(sysMsg, leaked) {
			t.Fatalf("system prompt must not contain leaky domain example %q, got:\n%s", leaked, sysMsg)
		}
	}
	capturedBody = nil
	reqBody = bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"Line one details\ncheck f"}`)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", reqBody))
	if rec.Code != http.StatusOK || capturedBody == nil {
		t.Fatalf("expected multi-line prefix to call gateway, code=%d", rec.Code)
	}
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "lux kustomization logs" {
		t.Fatalf("expected multi-line partial-word suffix 'lux kustomization logs', got %+v", out)
	}

	// 4. Slash prefix -> skipped cleanly without calling gateway.
	capturedBody = nil
	reqBody = bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"/model "}`)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", reqBody))
	if rec.Code != http.StatusOK || capturedBody != nil {
		t.Fatalf("expected slash prefix to skip gateway, code=%d captured=%+v", rec.Code, capturedBody)
	}

	// 5. Timeout handling: slow gateway (>1500ms) returns HTTP 200 {"suffix":""} silently.
	slowGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2200 * time.Millisecond):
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
	if elapsed := time.Since(start); elapsed > 2000*time.Millisecond {
		t.Fatalf("expected strict 1500ms timeout, took %s", elapsed)
	}
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "" {
		t.Fatalf("expected empty suffix on timeout, got %+v", out)
	}
}
