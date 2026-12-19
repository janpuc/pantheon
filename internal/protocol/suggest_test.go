//go:build e2e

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

	"github.com/janpuc/pantheon/internal/modelinfo"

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
			name:             "trims chopped trailing half-word and dangling stopword when finish_reason is length",
			text:             " the deployment and service YAMLs for panth",
			finishReason:     "length",
			hadTrailingSpace: false,
			want:             " the deployment and service YAMLs",
		},
		{
			name:             "trims dangling trailing stopword after trailing space when finish_reason is length",
			text:             " of all the possible ways to make a ",
			finishReason:     "length",
			hadTrailingSpace: false,
			want:             " of all the possible ways to make",
		},
		{
			name:             "trims multiple consecutive dangling stopwords when finish_reason is length",
			text:             " possible ways to the",
			finishReason:     "length",
			hadTrailingSpace: false,
			want:             " possible ways",
		},
		{
			name:             "discards suggestion that reduces solely to dangling stopwords on length",
			text:             " to the",
			finishReason:     "length",
			hadTrailingSpace: false,
			want:             "",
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
			got := cleanRawSuggestSuffixForMode(tc.text, tc.finishReason, "normal", tc.hadTrailingSpace)
			if got != tc.want {
				t.Fatalf("cleanRawSuggestSuffixForMode(%q, %q, normal, %v) = %q, want %q", tc.text, tc.finishReason, tc.hadTrailingSpace, got, tc.want)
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
	t.Cleanup(func() { modelinfo.Load(nil) })
	modelinfo.Load(map[string]modelinfo.Info{"local/qwen3-1.7b": {Traits: modelinfo.Traits{ChatML: true}}})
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

	// 6. Timeout handling: slow gateway (>2500ms) returns HTTP 200 {"suffix":""} silently.
	slowGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(3500 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer slowGW.Close()
	srv.Engines = engine.NewRegistry(engine.NewAPIAdapter(slowGW.URL, "", nil))
	start := time.Now()
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"project_id":"todo-demo","prefix":"check pods "}`)))
	if rec.Code != http.StatusOK || time.Since(start) > 3000*time.Millisecond {
		t.Fatalf("expected 200 within 2500ms timeout, code=%d elapsed=%s", rec.Code, time.Since(start))
	}
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "" {
		t.Fatalf("expected empty suffix on timeout, got %+v", out)
	}
}

func TestStreamSuggestRichWorkspaceContextAndAnthropicCompatibility(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	_ = store.UpsertProject(ctx, &brain.Project{ID: "pantheon", Name: "Pantheon"})
	for _, stmt := range []string{
		"Control plane uses PostgreSQL and Restate.",
		"Helm chart is validated by values.schema.json.",
		"TUI connects to pantheond over SSE and WebSocket.",
		"Fourth older claim should be capped to top 3.",
	} {
		_ = store.CreateClaim(ctx, &brain.Claim{
			Scope:      "project:pantheon",
			Statement:  stmt,
			Confidence: 0.9,
			Status:     "active",
		})
	}

	var capturedPath string
	var capturedBody map[string]any
	mockGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedBody = nil
		_ = json.NewDecoder(r.Body).Decode(&capturedBody)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"text": " test ./internal/tui/...", "finish_reason": "stop"},
				},
			})
		case "/chat/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"role": "assistant", "content": " does the cache expire?"}},
				},
			})
		default:
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer mockGW.Close()

	rt := router.New(store, "gemini/gemini-4-neon")
	t.Cleanup(func() { modelinfo.Load(nil) })
	modelinfo.Load(map[string]modelinfo.Info{"local/qwen3-1.7b": {Traits: modelinfo.Traits{ChatML: true}}})
	rt.SetRolesConfig(router.RolesConfig{MicroTask: "local/qwen3-1.7b"})
	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:   brain.NewEngine(store, "", ""),
		Router:  rt,
		Engines: engine.NewRegistry(engine.NewAPIAdapter(mockGW.URL, "", nil)),
		Auth:    au,
		Broker:  NewBroker(),
		Version: "v1.15.1-test",
	}
	h := srv.Handler()

	// 1. Command mode with local_dir, git_branch, recent_files, and last_local_cmd omits prose/chat noise
	// and opens directly inside an active shell command line ("$ go").
	reqBody := `{
		"project_id": "pantheon",
		"prefix": "go",
		"local_dir": "~/Development/janpuc/pantheon",
		"git_branch": "main",
		"recent_files": ["internal/tui/ghost.go", "internal/protocol/suggest.go"],
		"last_local_cmd": "git status (exit 0): clean working tree",
		"mode": "command"
	}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(reqBody)))
	if rec.Code != http.StatusOK || capturedPath != "/completions" {
		t.Fatalf("expected 200 via /completions, code=%d path=%q body=%s", rec.Code, capturedPath, rec.Body.String())
	}
	promptStr, _ := capturedBody["prompt"].(string)
	for _, want := range []string{
		"predicting concise local shell commands",
		"Workspace: ~/Development/janpuc/pantheon (branch main).",
		"Recent files: internal/tui/ghost.go, internal/protocol/suggest.go.",
		"Last command: git status (exit 0): clean working tree",
		"<|im_start|>assistant\n<think>\n</think>\n$ go",
	} {
		if !strings.Contains(promptStr, want) {
			t.Fatalf("expected prompt to contain %q, got:\n%s", want, promptStr)
		}
	}
	if maxTok, _ := capturedBody["max_tokens"].(float64); int(maxTok) != 16 {
		t.Fatalf("expected max_tokens=16, got %v", capturedBody["max_tokens"])
	}

	// 1b. Normal mode includes top-3 Brain claims in the prompt.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"project_id":"pantheon","prefix":"Check the"}`)))
	if rec.Code != http.StatusOK || capturedPath != "/completions" {
		t.Fatalf("expected 200 via /completions in normal mode, code=%d path=%q", rec.Code, capturedPath)
	}
	normalPrompt, _ := capturedBody["prompt"].(string)
	if !strings.Contains(normalPrompt, "Brain: ") {
		t.Fatalf("expected normal mode prompt to include Brain claims, got:\n%s", normalPrompt)
	}

	// 2. Anthropic Claude 5.5 microTask goes straight to /chat/completions and omits temperature + chat_template_kwargs.
	modelinfo.Load(map[string]modelinfo.Info{"anthropic/claude-haiku-5-5": {Traits: modelinfo.Traits{AnthropicWire: true, OmitTemperature: true}}})
	rt.SetRolesConfig(router.RolesConfig{MicroTask: "anthropic/claude-haiku-5-5"})
	capturedPath = ""
	capturedBody = nil
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"project_id":"pantheon","prefix":"When","mode":"question"}`)))
	if rec.Code != http.StatusOK || capturedPath != "/chat/completions" {
		t.Fatalf("expected direct /chat/completions for Anthropic model, code=%d path=%q body=%s", rec.Code, capturedPath, rec.Body.String())
	}
	if _, hasTemp := capturedBody["temperature"]; hasTemp {
		t.Fatalf("expected temperature omitted for Anthropic Claude 5.5, got payload %+v", capturedBody)
	}
	if _, hasKwargs := capturedBody["chat_template_kwargs"]; hasKwargs {
		t.Fatalf("expected chat_template_kwargs omitted for Anthropic model, got payload %+v", capturedBody)
	}

	// 3. OpenAPI 3.1 schema advertises all new stream.suggest request fields.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", nil))
	specJSON := rec.Body.String()
	for _, field := range []string{`"local_dir"`, `"git_branch"`, `"recent_files"`, `"last_local_cmd"`, `"mode"`} {
		if !strings.Contains(specJSON, field) {
			t.Fatalf("expected OpenAPI spec to advertise %s on stream.suggest", field)
		}
	}
	if !strings.Contains(specJSON, `"brain.reindex"`) {
		t.Fatalf("expected OpenAPI spec to advertise brain.reindex")
	}

	// 4. Non-local cloud microTask (e.g. gemini/gemini-3.5-flash-lite) goes directly to /chat/completions
	// without probing /completions, and falls back to microTaskFallback when primary fails.
	var sawCompletionsCloud bool
	var modelsTried []string
	cloudGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/completions" {
			sawCompletionsCloud = true
			http.Error(w, "should not probe /completions for cloud microTask", http.StatusNotFound)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		m, _ := body["model"].(string)
		modelsTried = append(modelsTried, m)
		if m == "gemini/gemini-3.5-flash-lite" {
			http.Error(w, "upstream overloaded", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": " the deployment status"}},
			},
		})
	}))
	defer cloudGW.Close()

	rt.SetRolesConfig(router.RolesConfig{
		MicroTask:         "gemini/gemini-3.5-flash-lite",
		MicroTaskFallback: "anthropic/claude-haiku-5-5",
	})
	srv.Engines = engine.NewRegistry(engine.NewAPIAdapter(cloudGW.URL, "", nil))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"prefix":"Check"}`)))
	if sawCompletionsCloud {
		t.Fatalf("cloud microTask must skip /completions probe and call /chat/completions directly")
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["model"] != "anthropic/claude-haiku-5-5" || out["suffix"] != " the deployment status" {
		t.Fatalf("expected clean fallback to microTaskFallback, got %+v (modelsTried=%v)", out, modelsTried)
	}
}

func TestStreamSuggestSingleLetterExamplesAndSanitizeFirewall(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	var capturedPrompt string
	nextRaw := "ell me what changed on this branch"
	mockGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		capturedPrompt, _ = body["prompt"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"text": nextRaw, "finish_reason": "stop"},
			},
		})
	}))
	defer mockGW.Close()

	rt := router.New(store, "gemini/gemini-4-neon")
	t.Cleanup(func() { modelinfo.Load(nil) })
	modelinfo.Load(map[string]modelinfo.Info{"local/qwen3-1.7b": {Traits: modelinfo.Traits{ChatML: true}}})
	rt.SetRolesConfig(router.RolesConfig{MicroTask: "local/qwen3-1.7b"})
	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:   brain.NewEngine(store, "", ""),
		Router:  rt,
		Engines: engine.NewRegistry(engine.NewAPIAdapter(mockGW.URL, "", nil)),
		Auth:    au,
		Broker:  NewBroker(),
		Version: "v1.20.2-test",
	}
	h := srv.Handler()

	// 1. Single-letter normal prompt seeds natural ChatML few-shot turns (zero arrow syntax) and accepts valid suffix.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"prefix":"T"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(capturedPrompt, "<|im_start|>user\nTell me what changed on this branch<|im_end|>") {
		t.Fatalf("expected natural ChatML few-shot turn in prompt, got:\n%s", capturedPrompt)
	}
	if strings.Contains(capturedPrompt, " -> ") {
		t.Fatalf("raw ChatML prompt must not contain arrow notation that small models echo, got:\n%s", capturedPrompt)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "ell me what changed on this branch" {
		t.Fatalf("expected valid single-letter suffix, got %+v", out)
	}

	// 2. Single-letter boilerplate / uppercase glue / arrow leakage is blocked by SanitizeGhostSuffix.
	for _, badRaw := range []string{
		"Continue with next action prompt",
		` -> "check the pod logs in the ai namespace`,
		" $ system message bar $ cat",
	} {
		nextRaw = badRaw
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"prefix":"T"}`)))
		out = nil
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out["suffix"] != "" {
			t.Fatalf("expected %q to be rejected, got %+v", badRaw, out)
		}
	}

	// 3. Single-letter command prompt uses natural multi-turn "$ " command examples (zero arrow syntax) and accepts valid suffix.
	nextRaw = "it status -sb"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", bytes.NewBufferString(`{"prefix":"g","mode":"command"}`)))
	if !strings.Contains(capturedPrompt, "$ git status -sb<|im_end|>") || strings.Contains(capturedPrompt, " -> ") {
		t.Fatalf("expected natural multi-turn command examples without arrow notation, got:\n%s", capturedPrompt)
	}
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["suffix"] != "it status -sb" {
		t.Fatalf("expected valid single-letter command suffix, got %+v", out)
	}
}
