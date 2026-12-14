package gitship

import (
	"context"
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

func TestParseGitHubRepo(t *testing.T) {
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
		owner, repo, err := ParseGitHubRepo(tc.in)
		if err != nil {
			t.Fatalf("ParseGitHubRepo(%q) error: %v", tc.in, err)
		}
		if owner != tc.owner || repo != tc.repo {
			t.Fatalf("ParseGitHubRepo(%q) = %s/%s, want %s/%s", tc.in, owner, repo, tc.owner, tc.repo)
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
