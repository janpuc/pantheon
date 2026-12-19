package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
)

func TestMicroEndpoints(t *testing.T) {
	ctx := context.Background()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := ""
		if len(body.Messages) > 0 {
			sys = body.Messages[0].Content
		}
		reply := "run go test"
		switch {
		case strings.Contains(sys, "Classify the shell command"):
			reply = `{"risk":"mutating","gloss":"runs custom deploy script"}`
		case strings.Contains(sys, "root cause"):
			reply = "nil pointer dereference in auth.go:42"
		case strings.Contains(sys, "terminal tab title"):
			reply = "Fix SQLite Lock"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": reply}},
			},
		})
	}))
	defer llmSrv.Close()

	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(t.TempDir(), "micro.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	rt := router.New(store, "test/chat-model")
	rt.SetRolesConfig(router.RolesConfig{
		MicroTask: "test/micro-1b",
	})
	api := engine.NewAPIAdapter(llmSrv.URL, "", nil)
	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:   brain.NewEngine(store, "", ""),
		Router:  rt,
		Engines: engine.NewRegistry(api),
		Auth:    au,
		Broker:  NewBroker(),
	}
	mux := srv.Handler()

	post := func(path string, payload any) map[string]any {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}

	// 1. Fast-path destructive classify-cmd returns immediately without downgrading.
	r1 := post("/api/v1/micro/classify-cmd", map[string]any{"command": "rm -rf /tmp/foo", "cwd": "."})
	if r1["risk"] != "destructive" {
		t.Fatalf("expected destructive risk, got %+v", r1)
	}

	// 2. Non-authoritative custom command delegates cleanly to microTask.
	r2 := post("/api/v1/micro/classify-cmd", map[string]any{"command": "./scripts/deploy.sh", "cwd": "."})
	if r2["risk"] != "mutating" || r2["gloss"] != "runs custom deploy script" {
		t.Fatalf("unexpected custom classify-cmd: %+v", r2)
	}

	// 3. Triage output summarizes failure cleanly.
	r3 := post("/api/v1/micro/triage-output", map[string]any{
		"command":   "go test ./...",
		"exit_code": 1,
		"output":    "panic: nil pointer in auth.go:42\ngoroutine 1 [running]",
	})
	if r3["summary"] != "nil pointer dereference in auth.go:42" {
		t.Fatalf("unexpected triage summary: %+v", r3)
	}

	// 4. Tab title returns sanitized 2-4 word title.
	r4 := post("/api/v1/micro/tab-title", map[string]any{
		"prompt":        "Fix the sqlite busy error",
		"reply_snippet": "Added busy_timeout pragma.",
		"project":       "pantheon",
	})
	if r4["title"] != "Fix SQLite Lock" {
		t.Fatalf("unexpected tab title: %+v", r4)
	}

}

func TestStreamSuggestRejectsRemovedNextStepMode(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", strings.NewReader(`{"mode":"next_step"}`))
	w := httptest.NewRecorder()
	(&Server{}).handleSuggestStream()(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("next step mode status = %d, body = %s", w.Code, w.Body)
	}

	r = httptest.NewRequest(http.MethodPost, "/api/v1/stream/suggest", strings.NewReader(`{"prefix":""}`))
	w = httptest.NewRecorder()
	(&Server{}).handleSuggestStream()(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"suffix":""`) {
		t.Fatalf("empty composer status = %d, body = %s", w.Code, w.Body)
	}
	for _, mode := range []string{"normal", "command", "question"} {
		prompt := buildSuggestChatSystemPrompt(suggestHotContext{mode: mode})
		if strings.Contains(prompt, "Examples:") || strings.Contains(prompt, "Output:") {
			t.Fatalf("suggestion prompt for %s contains examples: %s", mode, prompt)
		}
	}
}
