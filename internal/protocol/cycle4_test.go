package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/workflow"
)

func TestCycle4CommandModeSuggestPromptOmitsChatTurnsAndFramesShell(t *testing.T) {
	hot := suggestHotContext{
		projectID:    "pantheon",
		mode:         "command",
		state:        "Conversational state that should not distract shell completion.",
		nextAction:   "Talk to user about architecture.",
		claims:       []string{"Some prose claim"},
		localDir:     "~/Development/janpuc/pantheon",
		gitBranch:    "main",
		recentFiles:  []string{"internal/protocol/suggest.go", "go.mod"},
		lastLocalCmd: "go test ./internal/tui",
		inboxTitles:  []string{"Approve release"},
		turns: []suggestTurn{
			{role: "user", text: "Can you explain the architecture in English?"},
			{role: "assistant", text: "Sure, here is a long conversational paragraph."},
		},
	}

	rawPrompt, stops := buildSuggestRawPrompt("local/qwen3-1.7b", hot, "git st")
	if strings.Contains(rawPrompt, "explain the architecture") || strings.Contains(rawPrompt, "conversational paragraph") {
		t.Fatalf("command mode raw prompt must omit conversational chat turns, got:\n%s", rawPrompt)
	}
	if !strings.HasSuffix(rawPrompt, "<|im_start|>assistant\n<think>\n</think>\n$ git st") {
		t.Fatalf("expected command mode ChatML prompt to open shell continuation, got:\n%s", rawPrompt)
	}
	if len(stops) < 2 || stops[0] != "<|im_end|>" || stops[1] != "\n" {
		t.Fatalf("unexpected command mode stops: %v", stops)
	}

	nonChatPrompt, _ := buildSuggestRawPrompt("local/llama3-8b", hot, "go test")
	if strings.Contains(nonChatPrompt, "explain the architecture") || !strings.HasSuffix(nonChatPrompt, "\n$ go test") {
		t.Fatalf("expected non-ChatML command prompt to omit chat turns and end with '$ go test', got:\n%s", nonChatPrompt)
	}

	chatSys := buildSuggestChatSystemPrompt(hot)
	if strings.Contains(chatSys, "Recent conversation:") || strings.Contains(chatSys, "explain the architecture") {
		t.Fatalf("command mode chat system prompt must omit conversational turns, got:\n%s", chatSys)
	}
	if !strings.Contains(chatSys, "Workspace: ~/Development/janpuc/pantheon (branch main)") {
		t.Fatalf("expected workspace context in command mode chat system prompt, got:\n%s", chatSys)
	}

	// Command mode preserves shell arguments with dots and short tokens without prose sentence/stopword trimming.
	got := cleanRawSuggestSuffixForMode(" -race ./internal/... -count=1", "length", "command", false)
	if got != " -race ./internal/..." {
		t.Fatalf("expected clean shell continuation without sentence chopping, got %q", got)
	}
}

func TestCycle4RESTDomain404ErrorsAndNonNullProjectSlices(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	br := brain.NewEngine(store, "", "")
	rt := router.New(store, "gemini/gemini-4-neon")
	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	wf := workflow.NewManager(workflow.Manager{
		Brain:  br,
		Router: rt,
	})
	srv := &Server{
		Brain:     br,
		Router:    rt,
		Workflows: wf,
		Auth:      au,
		Broker:    NewBroker(),
		Version:   "v1.16.4-test",
	}
	h := srv.Handler()

	// Create one empty project to verify non-null slices in handleGetProject.
	if err := store.UpsertProject(ctx, &brain.Project{ID: "empty-proj", Name: "Empty Proj"}); err != nil {
		t.Fatalf("upsert project: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects/empty-proj", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET existing project: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var projResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &projResp); err != nil {
		t.Fatalf("decode project resp: %v", err)
	}
	for _, key := range []string{"tasks", "claims", "runs", "recipes", "policies"} {
		arr, ok := projResp[key].([]any)
		if !ok || arr == nil {
			t.Fatalf("expected non-null JSON array for %q, got %#v (body=%s)", key, projResp[key], rec.Body.String())
		}
	}

	cases := []struct {
		name     string
		method   string
		path     string
		body     string
		wantText string
	}{
		{"get missing project", http.MethodGet, "/api/v1/projects/missing-p", "", `project "missing-p" not found`},
		{"delete missing project", http.MethodDelete, "/api/v1/projects/missing-p", "", `project "missing-p" not found`},
		{"stage missing project", http.MethodPost, "/api/v1/projects/missing-p/stage", `{"stage":"parked"}`, `project "missing-p" not found`},
		{"get missing run", http.MethodGet, "/api/v1/runs/missing-r", "", `run "missing-r" not found`},
		{"cancel missing run", http.MethodPost, "/api/v1/runs/missing-r/cancel", `{"reason":"stop"}`, `run "missing-r" not found`},
		{"steer missing run", http.MethodPost, "/api/v1/runs/missing-r/steer", `{"message":"focus on tests"}`, `run "missing-r" not found`},
		{"steps missing run", http.MethodGet, "/api/v1/runs/missing-r/steps", "", `run "missing-r" not found`},
		{"decide missing inbox", http.MethodPost, "/api/v1/inbox/missing-i/decide", `{"choice":"approve"}`, `inbox card "missing-i" not found`},
		{"decide ship missing inbox", http.MethodPost, "/api/v1/inbox/missing-i/decide", `{"choice":"approve","ship_pr":true}`, `inbox card "missing-i" not found`},
		{"audit missing inbox", http.MethodPost, "/api/v1/inbox/missing-i/audit", `{}`, `inbox card "missing-i" not found`},
		{"ship missing inbox", http.MethodPost, "/api/v1/inbox/missing-i/ship", `{}`, `inbox card "missing-i" not found`},
		{"get missing artifact", http.MethodGet, "/api/v1/artifacts/missing-a", "", `artifact "missing-a" not found`},
		{"download missing artifact", http.MethodGet, "/api/v1/artifacts/missing-a/download", "", `artifact "missing-a" not found`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bodyBuf *bytes.Buffer
			if tc.body != "" {
				bodyBuf = bytes.NewBufferString(tc.body)
			} else {
				bodyBuf = bytes.NewBuffer(nil)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, httptest.NewRequest(tc.method, tc.path, bodyBuf))
			if rr.Code != http.StatusNotFound {
				t.Fatalf("%s %s: expected 404, got %d body=%s", tc.method, tc.path, rr.Code, rr.Body.String())
			}
			bodyStr := rr.Body.String()
			if strings.Contains(bodyStr, "sql: no rows") {
				t.Fatalf("%s %s leaked raw sql error: %s", tc.method, tc.path, bodyStr)
			}
			var errObj struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &errObj); err != nil {
				t.Fatalf("%s %s invalid json error body: %s", tc.method, tc.path, bodyStr)
			}
			if errObj.Error != tc.wantText {
				t.Fatalf("%s %s: expected error %q, got %q", tc.method, tc.path, tc.wantText, errObj.Error)
			}
		})
	}
}

func TestCycle4ArtifactSecurityHeadersAndSanitization(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:   brain.NewEngine(store, "", ""),
		Router:  router.New(store, "gemini/gemini-4-neon"),
		Auth:    au,
		Broker:  NewBroker(),
		Version: "v1.16.4-test",
	}
	h := srv.Handler()

	htmlArt, err := store.SaveFileArtifact(ctx, "p1", "", "../../evil\r\nX-Injected: 1\"page.html", "text/html; charset=utf-8", []byte("<html><script>alert(1)</script></html>"))
	if err != nil {
		t.Fatalf("save html artifact: %v", err)
	}
	svgArt, err := store.SaveFileArtifact(ctx, "p1", "", "icon.svg", "image/svg+xml", []byte("<svg onload=alert(1)></svg>"))
	if err != nil {
		t.Fatalf("save svg artifact: %v", err)
	}
	txtArt, err := store.SaveFileArtifact(ctx, "p1", "", "notes.txt", "text/plain; charset=utf-8", []byte("plain notes"))
	if err != nil {
		t.Fatalf("save txt artifact: %v", err)
	}

	bareID := func(id string) string {
		return strings.TrimPrefix(id, "artifact://")
	}

	// 1. GET /api/v1/artifacts/{id} sets nosniff + sandbox CSP and sanitized filename header.
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+bareID(htmlArt.ID), nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET html artifact: status=%d body=%s", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected nosniff header, got %q", rr.Header().Get("X-Content-Type-Options"))
	}
	if rr.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("expected sandbox CSP header, got %q", rr.Header().Get("Content-Security-Policy"))
	}
	if fn := rr.Header().Get("X-Pantheon-Artifact-Filename"); strings.ContainsAny(fn, "\r\n\"\\/") {
		t.Fatalf("expected sanitized filename header, got %q", fn)
	}

	// 2. GET /api/v1/artifacts/{id}/download?inline=1 forces attachment for text/html and image/svg+xml,
	// sets nosniff + sandbox CSP, and strips CRLF / quotes / traversal from Content-Disposition.
	for _, art := range []*brain.Artifact{htmlArt, svgArt} {
		rr = httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+bareID(art.ID)+"/download?inline=1", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("download %s: status=%d", art.MimeType, rr.Code)
		}
		if rr.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("download %s: expected nosniff", art.MimeType)
		}
		if rr.Header().Get("Content-Security-Policy") != "sandbox" {
			t.Fatalf("download %s: expected sandbox CSP", art.MimeType)
		}
		cd := rr.Header().Get("Content-Disposition")
		if !strings.HasPrefix(cd, "attachment; filename=") {
			t.Fatalf("download %s with inline=1 must force attachment, got %q", art.MimeType, cd)
		}
		if strings.ContainsAny(cd, "\r\n") || strings.Contains(cd, "..") {
			t.Fatalf("download %s Content-Disposition unsafe: %q", art.MimeType, cd)
		}
	}

	// 3. Safe text/plain still honors inline=1 while keeping nosniff + sandbox CSP.
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+bareID(txtArt.ID)+"/download?inline=1", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("download txt: status=%d", rr.Code)
	}
	if !strings.HasPrefix(rr.Header().Get("Content-Disposition"), "inline; filename=") {
		t.Fatalf("expected inline disposition for text/plain, got %q", rr.Header().Get("Content-Disposition"))
	}
	if rr.Header().Get("X-Content-Type-Options") != "nosniff" || rr.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("expected nosniff and sandbox CSP on text/plain download")
	}
}
