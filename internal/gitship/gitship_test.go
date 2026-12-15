package gitship

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScanFilesDetectsSecrets(t *testing.T) {
	files := map[string]string{
		"main.go":   "package main\nfunc main() {}\n",
		"leak.env":  "GITHUB_TOKEN=ghp_1234567890abcdef1234567890abcdef1234\n",
		"id_rsa":    "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n",
		"clean.txt": "hello world\n",
	}
	findings := ScanFiles(files)
	if len(findings) != 2 {
		t.Fatalf("expected 2 findings, got %d: %+v", len(findings), findings)
	}
	if findings[0].Path != "id_rsa" || findings[0].Rule != "private-key-header" {
		t.Fatalf("unexpected first finding: %+v", findings[0])
	}
	if findings[1].Path != "leak.env" || findings[1].Rule != "github-pat" {
		t.Fatalf("unexpected second finding: %+v", findings[1])
	}
	if strings.Contains(findings[1].Snippet, "1234567890abcdef1234567890abcdef") {
		t.Fatalf("expected snippet to redact secret, got %q", findings[1].Snippet)
	}
}

func TestParseRepoURLGitHub(t *testing.T) {
	cases := []struct {
		in    string
		owner string
		repo  string
	}{
		{"https://github.com/octocat/hello-world.git", "octocat", "hello-world"},
		{"https://github.com/octocat/hello-world", "octocat", "hello-world"},
		{"git@github.com:octocat/hello-world.git", "octocat", "hello-world"},
		{"octocat/hello-world", "octocat", "hello-world"},
	}
	for _, tc := range cases {
		owner, repo, _, err := ParseRepoURL(tc.in, "github.com")
		if err != nil {
			t.Fatalf("ParseRepoURL(%q) error: %v", tc.in, err)
		}
		if owner != tc.owner || repo != tc.repo {
			t.Fatalf("ParseRepoURL(%q) = %s/%s, want %s/%s", tc.in, owner, repo, tc.owner, tc.repo)
		}
	}
}

func TestShipBlocksSecretsAndOpensPR(t *testing.T) {
	shipper := NewShipper("")
	// Dry-run succeeds on clean files.
	dryRes, err := shipper.Ship(context.Background(), ShipRequest{
		RepoURL: "https://github.com/octocat/demo",
		Title:   "Demo ship",
		Files:   map[string]string{"README.md": "# Demo\n"},
	})
	if err != nil || !dryRes.DryRun {
		t.Fatalf("expected dry-run success, got res=%+v err=%v", dryRes, err)
	}

	// Secret scan blocks even in dry-run.
	_, err = shipper.Ship(context.Background(), ShipRequest{
		RepoURL: "https://github.com/octocat/demo",
		Files:   map[string]string{"config.go": `const key = "sk-ant-1234567890abcdefghijklmnop"`},
	})
	if err == nil || !strings.Contains(err.Error(), "secret scan") {
		t.Fatalf("expected secret scan block error, got %v", err)
	}

	// Live API flow against mock GitHub server.
	var steps []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		steps = append(steps, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/git/ref/heads/main"):
			_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]any{"sha": "base-sha-1"}})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/git/commits/base-sha-1"):
			_ = json.NewEncoder(w).Encode(map[string]any{"tree": map[string]any{"sha": "base-tree-1"}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/blobs"):
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "blob-sha-1"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/trees"):
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "new-tree-1"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/commits"):
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "new-commit-1"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/refs"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/pantheon/test"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls"):
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 42, "html_url": "https://github.com/octocat/demo/pull/42"})
		default:
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer ts.Close()

	live := NewShipper("test-token")
	live.APIBase = ts.URL
	res, err := live.Ship(context.Background(), ShipRequest{
		RepoURL:    "https://github.com/octocat/demo",
		BaseBranch: "main",
		BranchName: "pantheon/test",
		Title:      "Add verified feature",
		Body:       "All sensors passed.",
		Files:      map[string]string{"main.go": "package main\n"},
	})
	if err != nil {
		t.Fatalf("live ship failed: %v", err)
	}
	if res.PRNumber != 42 || res.PRURL != "https://github.com/octocat/demo/pull/42" || res.CommitSHA != "new-commit-1" {
		t.Fatalf("unexpected ship result: %+v", res)
	}
	if len(steps) != 7 {
		t.Fatalf("expected 7 GitHub API calls, got %d: %v", len(steps), steps)
	}
}

func TestForgejoGiteaAndCustomHostShipping(t *testing.T) {
	// 1. ParseRepoURL supports custom enterprise and Forgejo hosts (HTTPS + SSH).
	owner, repo, host, err := ParseRepoURL("https://git.example.org/acme/service.git", "git.example.org")
	if err != nil || owner != "acme" || repo != "service" || host != "git.example.org" {
		t.Fatalf("ParseRepoURL https failed: owner=%q repo=%q host=%q err=%v", owner, repo, host, err)
	}
	owner, repo, host, err = ParseRepoURL("git@git.example.org:acme/service.git", "git.example.org")
	if err != nil || owner != "acme" || repo != "service" || host != "git.example.org" {
		t.Fatalf("ParseRepoURL ssh failed: owner=%q repo=%q host=%q err=%v", owner, repo, host, err)
	}

	// 2. Forgejo/Gitea live PR flow uses "Authorization: token ...", creates branch, upserts file, opens PR.
	var sawAuth string
	var steps []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		steps = append(steps, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/service/branches":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"name":"pantheon/forgejo-test"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/service/contents/README.md":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/service/contents/README.md":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"commit":{"sha":"forgejo-commit-1"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/service/pulls":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"number":9,"html_url":"https://git.example.org/acme/service/pulls/9"}`))
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer ts.Close()

	sh := NewShipperWithConfig("forgejo-tok", "forgejo", "git.example.org", ts.URL)
	res, err := sh.Ship(context.Background(), ShipRequest{
		RepoURL:    "https://git.example.org/acme/service",
		BaseBranch: "main",
		BranchName: "pantheon/forgejo-test",
		Title:      "Ship on Forgejo",
		Body:       "Verified.",
		Files:      map[string]string{"README.md": "# Hello\n"},
	})
	if err != nil {
		t.Fatalf("forgejo ship failed: %v", err)
	}
	if sawAuth != "token forgejo-tok" {
		t.Fatalf("expected Forgejo 'token ...' auth header, got %q", sawAuth)
	}
	if res.PRNumber != 9 || res.PRURL != "https://git.example.org/acme/service/pulls/9" || res.CommitSHA != "forgejo-commit-1" {
		t.Fatalf("unexpected Forgejo ship result: %+v", res)
	}
}

func TestCycle7NormalizedPathsSlashedBranchesAndSanitizeBranch(t *testing.T) {
	// 1. GitHub: normalized paths ("./main.go", "/src/app.go") commit full non-empty contents,
	// and slashed base/target branches keep "/" separators on GET and PATCH ref URLs.
	var blobContents []string
	var sawBaseRefPath, sawPatchRefPath string
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		rawPath := r.URL.EscapedPath()
		switch {
		case r.Method == http.MethodGet && strings.Contains(rawPath, "/git/ref/heads/"):
			sawBaseRefPath = rawPath
			if rawPath != "/repos/octocat/demo/git/ref/heads/release/v1" {
				http.Error(w, "wrong escaped base ref "+rawPath, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]any{"sha": "base-sha-v1"}})
		case r.Method == http.MethodGet && rawPath == "/repos/octocat/demo/git/commits/base-sha-v1":
			_ = json.NewEncoder(w).Encode(map[string]any{"tree": map[string]any{"sha": "base-tree-v1"}})
		case r.Method == http.MethodPost && rawPath == "/repos/octocat/demo/git/blobs":
			var body struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			dec, _ := base64.StdEncoding.DecodeString(body.Content)
			blobContents = append(blobContents, string(dec))
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "blob-sha"})
		case r.Method == http.MethodPost && rawPath == "/repos/octocat/demo/git/trees":
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "tree-sha"})
		case r.Method == http.MethodPost && rawPath == "/repos/octocat/demo/git/commits":
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "commit-sha"})
		case r.Method == http.MethodPost && rawPath == "/repos/octocat/demo/git/refs":
			// Simulate retry where branch already exists so PATCH /git/refs/heads/... runs.
			http.Error(w, "Reference already exists", http.StatusUnprocessableEntity)
		case r.Method == http.MethodPatch && strings.Contains(rawPath, "/git/refs/heads/"):
			sawPatchRefPath = rawPath
			if rawPath != "/repos/octocat/demo/git/refs/heads/pantheon/ship-123" {
				http.Error(w, "wrong escaped patch ref "+rawPath, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/pantheon/ship-123"})
		case r.Method == http.MethodPost && rawPath == "/repos/octocat/demo/pulls":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "html_url": "https://github.com/octocat/demo/pull/7"})
		default:
			http.Error(w, "unexpected "+r.Method+" "+rawPath, http.StatusNotFound)
		}
	}))
	defer ghSrv.Close()

	ghShipper := NewShipper("tok")
	ghShipper.APIBase = ghSrv.URL
	if _, err := ghShipper.Ship(context.Background(), ShipRequest{
		RepoURL:    "https://github.com/octocat/demo",
		BaseBranch: "release/v1",
		BranchName: "pantheon/ship-123",
		Title:      "Normalized paths",
		Files: map[string]string{
			"./main.go":   "package main\nfunc main() {}\n",
			"/src/app.go": "package src\nconst OK = true\n",
		},
	}); err != nil {
		t.Fatalf("GitHub ship with normalized paths and slashed branches failed: %v", err)
	}
	if sawBaseRefPath != "/repos/octocat/demo/git/ref/heads/release/v1" {
		t.Fatalf("expected unescaped slash in base ref path, got %q", sawBaseRefPath)
	}
	if sawPatchRefPath != "/repos/octocat/demo/git/refs/heads/pantheon/ship-123" {
		t.Fatalf("expected unescaped slash in patch ref path, got %q", sawPatchRefPath)
	}
	if len(blobContents) != 2 || blobContents[0] != "package main\nfunc main() {}\n" || blobContents[1] != "package src\nconst OK = true\n" {
		t.Fatalf("expected full non-empty blob contents for normalized paths, got %#v", blobContents)
	}

	// 2. Gitea/Forgejo: normalized paths ("./main.go", "/src/app.go") commit full non-empty contents.
	giteaContents := map[string]string{}
	giteaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/branches":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"name":"pantheon/ship-123"}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/app/contents/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/repos/acme/app/contents/"):
			var body struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			dec, _ := base64.StdEncoding.DecodeString(body.Content)
			rel := strings.TrimPrefix(r.URL.Path, "/repos/acme/app/contents/")
			giteaContents[rel] = string(dec)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"commit":{"sha":"gitea-sha"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/pulls":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"number":11,"html_url":"https://git.example.org/acme/app/pulls/11"}`))
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer giteaSrv.Close()

	giteaShipper := NewShipperWithConfig("gtok", "gitea", "git.example.org", giteaSrv.URL)
	if _, err := giteaShipper.Ship(context.Background(), ShipRequest{
		RepoURL:    "https://git.example.org/acme/app",
		BaseBranch: "main",
		BranchName: "pantheon/ship-123",
		Title:      "Normalized paths on Gitea",
		Files: map[string]string{
			"./main.go":   "package main\n",
			"/src/app.go": "package src\n",
		},
	}); err != nil {
		t.Fatalf("Gitea ship failed: %v", err)
	}
	if giteaContents["main.go"] != "package main\n" || giteaContents["src/app.go"] != "package src\n" {
		t.Fatalf("expected non-empty normalized file contents on Gitea, got %#v", giteaContents)
	}

	// 3. sanitizeBranch collapses repeated slashes and dots cleanly.
	got := sanitizeBranch("feat///foo...bar")
	if strings.Contains(got, "..") || strings.Contains(got, "//") || got != "feat/foo-.bar" {
		t.Fatalf("sanitizeBranch('feat///foo...bar') = %q (must have no '..' or '//')", got)
	}
}

func TestClassifyForgeHTTPStatus(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		wantCode  string
		wantRetry bool
		wantSub   string
	}{
		{"401 unauthorized", http.StatusUnauthorized, `{"message":"Bad credentials"}`, "forge_auth_failed", false, "token invalid"},
		{"403 forbidden", http.StatusForbidden, `{"message":"Resource not accessible by integration"}`, "forge_forbidden", false, "lacks repository access"},
		{"403 rate limit", http.StatusForbidden, `{"message":"API rate limit exceeded for user"}`, "forge_rate_limited", true, "rate-limited"},
		{"404 not found", http.StatusNotFound, `{"message":"Not Found"}`, "forge_not_found", false, "not found"},
		{"409 conflict", http.StatusConflict, `{"message":"Reference already exists"}`, "forge_conflict", false, "Branch already exists"},
		{"422 branch exists", http.StatusUnprocessableEntity, `{"message":"Reference already exists"}`, "forge_unprocessable", false, "Branch already exists"},
		{"422 validation", http.StatusUnprocessableEntity, `{"message":"Validation Failed"}`, "forge_unprocessable", false, "rejected"},
		{"429 rate limited", http.StatusTooManyRequests, `{"message":"Too many requests"}`, "forge_rate_limited", true, "rate-limited"},
		{"503 unavailable", http.StatusServiceUnavailable, `upstream unavailable`, "forge_error", true, "temporarily unavailable"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fe := classifyForgeHTTPStatus("github", tc.status, "/repos/acme/app/git/refs", tc.body)
			if fe.Code != tc.wantCode {
				t.Fatalf("expected code %q, got %q (summary=%q)", tc.wantCode, fe.Code, fe.Summary)
			}
			if fe.Retryable != tc.wantRetry {
				t.Fatalf("expected retryable=%v, got %v", tc.wantRetry, fe.Retryable)
			}
			if !strings.Contains(strings.ToLower(fe.Summary), strings.ToLower(tc.wantSub)) {
				t.Fatalf("expected summary %q to contain %q", fe.Summary, tc.wantSub)
			}
		})
	}
}
