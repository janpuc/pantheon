package tui

import (
	"encoding/json"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWorkspaceScannerGitignoreAndExclusions(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	mustWrite(".gitignore", "*.log\nsecret_dir/\n")
	mustWrite(".git/HEAD", "ref: refs/heads/main\n")
	mustWrite("node_modules/pkg/index.js", "module.exports = 1\n")
	mustWrite("dist/bundle.js", "console.log(1)\n")
	mustWrite("secret_dir/key.txt", "hidden\n")
	mustWrite("debug.log", "ignored log\n")
	mustWrite("README.md", "# Demo\n")
	mustWrite("cmd/pantheon/main.go", "package main\n")
	mustWrite("internal/tui/app.go", "package tui\n")

	entries := ScanWorkspaceFiles(root, 4000)
	joined := strings.Join(entries, "\n")

	for _, forbidden := range []string{".git/", "node_modules/", "dist/", "secret_dir/", "debug.log"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("expected %q to be ignored, got:\n%s", forbidden, joined)
		}
	}
	for _, want := range []string{"README.md", "cmd/", "cmd/pantheon/main.go", "internal/tui/app.go"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in scanned workspace entries, got:\n%s", want, joined)
		}
	}
	if branch := DetectLocalGitBranch(root); branch != "main" {
		t.Fatalf("expected git branch 'main', got %q", branch)
	}
}

func TestBeyondPinnedDirListingAndFuzzyRanking(t *testing.T) {
	outer := t.TempDir()
	pinned := filepath.Join(outer, "workspace")
	sibling := filepath.Join(outer, "sibling-notes.txt")
	if err := os.MkdirAll(pinned, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. @../ traversal finds sibling outside pinned dir.
	relMatches := ListBeyondPinnedDir("../sib", pinned, 6)
	if len(relMatches) == 0 || relMatches[0] != "../sibling-notes.txt" {
		t.Fatalf("expected ../sibling-notes.txt from beyond-pinned listing, got %v", relMatches)
	}

	// 2. @/abs/path listing works even with empty pinnedDir.
	absQuery := filepath.ToSlash(outer) + "/sib"
	absMatches := ListBeyondPinnedDir(absQuery, "", 6)
	if len(absMatches) == 0 || !strings.HasSuffix(absMatches[0], "/sibling-notes.txt") {
		t.Fatalf("expected absolute beyond-pinned match, got %v", absMatches)
	}

	// 3. @~/ traversal expands home directory safely.
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	if err := os.WriteFile(filepath.Join(fakeHome, "alpha.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	homeMatches := ListBeyondPinnedDir("~/alp", "", 6)
	if len(homeMatches) == 0 || homeMatches[0] != "~/alpha.txt" {
		t.Fatalf("expected ~/alpha.txt from home listing, got %v", homeMatches)
	}

	// 4. Fuzzy ranking prioritizes exact / prefix / basename matches over deep subsequence matches.
	ranked := RankWorkspaceMatches([]string{
		"internal/very/deep/something_main_helper.go",
		"cmd/pantheon/main.go",
		"main.go",
		"internal/tui/app.go",
	}, "main.go", 4)
	if len(ranked) < 2 || ranked[0] != "main.go" || ranked[1] != "cmd/pantheon/main.go" {
		t.Fatalf("unexpected fuzzy ranking order: %v", ranked)
	}
}

func TestAtTokenExtractionSkipsEmailsAndPopupKeepsComposerVisible(t *testing.T) {
	// Email address must NOT trigger @ file picker.
	if _, _, _, ok := ExtractActiveAtToken("mail alice@example.com", len("mail alice@example.com")); ok {
		t.Fatalf("email address must not trigger active @ token")
	}
	start, end, q, ok := ExtractActiveAtToken("inspect @cmd/ma", len("inspect @cmd/ma"))
	if !ok || start != 8 || end != 15 || q != "cmd/ma" {
		t.Fatalf("unexpected @ token parse: start=%d end=%d q=%q ok=%v", start, end, q, ok)
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "cmd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "cmd", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# Hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := NewModel(nil, "")
	m.setPinnedDir(root)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	m = updated.(Model)

	m.composer.SetValue("check @")
	m.composer.CursorEnd()

	// View must show @ popup AND keep the composer prompt visible (never clipped!).
	v := m.View()
	if !strings.Contains(v, "@README.md") && !strings.Contains(v, "@cmd/") {
		t.Fatalf("expected @ file picker candidates in View(), got:\n%s", v)
	}
	if !strings.Contains(v, "› check @") {
		t.Fatalf("expected composer line to remain visible while @ picker is open, got:\n%s", v)
	}

	// Arrow Down moves selection, Tab inserts chosen entry.
	updated, _ = m.handleStreamKey(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	updated, _ = m.handleStreamKey(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if !strings.Contains(m.composer.Value(), "@") || m.composer.Value() == "check @" {
		t.Fatalf("expected Tab to complete @ candidate, got %q", m.composer.Value())
	}

	// Esc dismisses active @ picker cleanly.
	m.composer.SetValue("check @REA")
	m.composer.CursorEnd()
	if !m.hasActiveAtPicker() {
		t.Fatalf("expected active @ picker for @REA")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.hasActiveAtPicker() {
		t.Fatalf("expected Esc to dismiss active @ picker")
	}
}

func TestLocalToggleAndRemoteProjectNeverMountsLocalDir(t *testing.T) {
	dirA := t.TempDir()

	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 24})
	m = updated.(Model)

	// /in payments-api in pure remote mode NEVER attaches a local directory.
	updated, _ = m.submitComposerText("/in payments-api")
	m = updated.(Model)
	if m.project != "payments-api" {
		t.Fatalf("expected mounted project payments-api, got %q", m.project)
	}
	if m.pinnedDir != "" {
		t.Fatalf("expected /in payments-api to stay pure remote with empty pinnedDir, got %q", m.pinnedDir)
	}

	// /local <dirA> grants ephemeral session access and shows crisp local: badge in footer.
	updated, _ = m.submitComposerText("/local " + dirA)
	m = updated.(Model)
	if m.pinnedDir != dirA {
		t.Fatalf("expected pinnedDir=%q after /local, got %q", dirA, m.pinnedDir)
	}
	footer := m.notice
	if strings.Contains(footer, "·") {
		t.Fatalf("expected zero middle dots in footer, got %q", footer)
	}
	if !strings.Contains(footer, "Local: "+ShortenLocalPath(dirA)) {
		t.Fatalf("expected 'Local: %s' badge in footer, got %q", ShortenLocalPath(dirA), footer)
	}

	// Switching to another remote project via /in never swaps or overrides local dir.
	updated, _ = m.submitComposerText("/in billing-svc")
	m = updated.(Model)
	if m.project != "billing-svc" || m.pinnedDir != dirA {
		t.Fatalf("expected /in billing-svc to keep session dir %q untouched, got project=%q pinnedDir=%q", dirA, m.project, m.pinnedDir)
	}

	// /local off revokes ephemeral access cleanly and hides local path from footer.
	updated, _ = m.submitComposerText("/local off")
	m = updated.(Model)
	if m.pinnedDir != "" {
		t.Fatalf("expected empty pinnedDir after /local off, got %q", m.pinnedDir)
	}
	// The /local alias keeps working and /local off clears the session again.
	updated, _ = m.submitComposerText("/local " + dirA)
	m = updated.(Model)
	if m.pinnedDir != dirA {
		t.Fatalf("expected /local to set pinnedDir=%q, got %q", dirA, m.pinnedDir)
	}
	updated, _ = m.submitComposerText("/local off")
	m = updated.(Model)
	if m.pinnedDir != "" {
		t.Fatalf("expected /local off to clear pinnedDir, got %q", m.pinnedDir)
	}
}

func TestInboundAtFileUploadDeduplicationAndLocalContext(t *testing.T) {
	root := t.TempDir()
	targetPath := filepath.Join(root, "app.go")
	if err := os.WriteFile(targetPath, []byte("package main\nfunc hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var uploadCalls int32
	var lastChatPayload struct {
		Message      string        `json:"message"`
		Attachments  []string      `json:"attachments"`
		LocalContext *LocalContext `json:"local_context"`
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/artifacts":
			n := atomic.AddInt32(&uploadCalls, 1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(brain.Artifact{
				ID:          "artifact://art-" + string(rune('0'+n)),
				Filename:    "app.go",
				ContentType: "text/plain",
				SizeBytes:   29,
			})
		case "/api/v1/stream/chat":
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &lastChatPayload)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: done\ndata: {\"text\":\"ok\",\"model\":\"test\"}\n\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	m := NewModel(NewClient(srv.URL, ""), "")
	m.setPinnedDir(root)

	// Turn 1: uploads app.go once (skipping non-existent @alice handle cleanly).
	updated, cmd := m.submitComposerText("review @app.go with @alice")
	m = updated.(Model)
	if cmd == nil {
		t.Fatalf("expected async upload cmd for @app.go")
	}
	msg := cmd()
	upMsg, ok := msg.(localRefsUploadedMsg)
	if !ok {
		t.Fatalf("expected localRefsUploadedMsg, got %T", msg)
	}
	updated, streamCmd := m.Update(upMsg)
	m = updated.(Model)
	// Drain stream chunks so HTTP /api/v1/stream/chat completes.
	if streamCmd != nil {
		if batch, ok := streamCmd().(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub != nil {
					if sc, ok := sub().(streamChunkMsg); ok {
						updated, _ = m.handleStreamChunk(sc)
						m = updated.(Model)
					}
				}
			}
		}
	}
	if atomic.LoadInt32(&uploadCalls) != 1 {
		t.Fatalf("expected 1 upload call on first reference, got %d", uploadCalls)
	}
	if lastChatPayload.LocalContext == nil || len(lastChatPayload.LocalContext.Files) != 1 {
		t.Fatalf("expected local_context.files with 1 file, got %+v", lastChatPayload.LocalContext)
	}
	if lastChatPayload.LocalContext.Files[0].Path != "app.go" || lastChatPayload.LocalContext.Files[0].ArtifactID != "artifact://art-1" {
		t.Fatalf("unexpected local_context file entry: %+v", lastChatPayload.LocalContext.Files[0])
	}

	// Turn 2: unchanged @app.go hits SHA-256 session cache -> 0 new uploads!
	m.streaming = false
	updated, cmd2 := m.submitComposerText("check @app.go again")
	m = updated.(Model)
	if cmd2 != nil {
		if batch, ok := cmd2().(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub != nil {
					if sc, ok := sub().(streamChunkMsg); ok {
						updated, _ = m.handleStreamChunk(sc)
						m = updated.(Model)
					}
				}
			}
		}
	}
	if atomic.LoadInt32(&uploadCalls) != 1 {
		t.Fatalf("expected cached SHA-256 hit with 0 additional uploads, got %d total uploads", uploadCalls)
	}

	// Turn 3: modify app.go -> new SHA-256 triggers a fresh upload!
	m.streaming = false
	if err := os.WriteFile(targetPath, []byte("package main\nfunc hello() { println(1) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	updated, cmd3 := m.submitComposerText("re-check @app.go")
	m = updated.(Model)
	msg3 := cmd3()
	upMsg3, ok := msg3.(localRefsUploadedMsg)
	if !ok {
		t.Fatalf("expected localRefsUploadedMsg after file modification, got %T", msg3)
	}
	updated, _ = m.Update(upMsg3)
	_ = updated
	if atomic.LoadInt32(&uploadCalls) != 2 {
		t.Fatalf("expected 2nd upload after modifying app.go, got %d", uploadCalls)
	}
}

// TestUTF8FuzzyScoreAndSpacedAtFiles checks the file picker with UTF-8 names.
func TestUTF8FuzzyScoreAndSpacedAtFiles(t *testing.T) {
	score := fuzzyPathScore("źródło/zażółć_gęślą_jaźń.go", "źzgj")
	if score <= 0 {
		t.Fatalf("expected a positive fuzzyPathScore for a UTF-8 path, got %d", score)
	}

	dir := t.TempDir()
	spacedRel := filepath.Join("docs", "my design notes.md")
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, spacedRel), []byte("notes"), 0o644); err != nil {
		t.Fatalf("write spaced file: %v", err)
	}
	m := NewModel(nil, "")
	m.setPinnedDir(dir)
	m.composer.SetValue("Review @notes")
	m.composer.CursorEnd()
	m.applyAtSelection(7, 13, []string{"docs/my design notes.md"})
	if m.composer.Value() != `Review @"docs/my design notes.md" ` {
		t.Fatalf("expected a quoted spaced @path insertion, got %q", m.composer.Value())
	}
	refs := ExtractReferencedLocalFiles(`Check @"docs/my design notes.md" please`, dir)
	if len(refs) != 1 || refs[0].DisplayPath != "docs/my design notes.md" {
		t.Fatalf("expected the spaced quoted @file to resolve, got %+v", refs)
	}
}
