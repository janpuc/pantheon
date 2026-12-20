package agenttools

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGitDiffLeavesRepositoryIndexUntouched proves repo.git_diff is read only. The
// untracked file shows up in the diff, yet the real index keeps no intent-to-add entry.
func TestGitDiffLeavesRepositoryIndexUntouched(t *testing.T) {
	tools, dir := localToolset(t, Options{})
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init")
	write("tracked.txt", "base\n")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "commit", "-m", "Base")
	tools.opts.BaseCommit = git("rev-parse", "HEAD")
	write("tracked.txt", "changed\n")
	write("untracked.txt", "fresh\n")

	indexPath := filepath.Join(dir, git("rev-parse", "--git-path", "index"))
	beforeIndex, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeStatus := git("status", "--porcelain")

	out, err := tools.gitDiff(t.Context(), gitDiffArgs{})
	if err != nil {
		t.Fatalf("gitDiff: %v", err)
	}
	if !strings.Contains(out, "untracked.txt") || !strings.Contains(out, "+fresh") {
		t.Fatalf("diff missed the untracked file: %q", out)
	}
	if !strings.Contains(out, "-base\n+changed") {
		t.Fatalf("diff missed the tracked change: %q", out)
	}

	afterIndex, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	if afterStatus := git("status", "--porcelain"); afterStatus != beforeStatus {
		t.Fatalf("git status changed from %q to %q", beforeStatus, afterStatus)
	}
	if !bytes.Equal(beforeIndex, afterIndex) {
		t.Fatalf("real index changed: %d bytes before, %d bytes after", len(beforeIndex), len(afterIndex))
	}
	if staged := git("diff", "--cached", "--name-only"); staged != "" {
		t.Fatalf("git_diff left intent-to-add entries behind: %q", staged)
	}
	if entries, err := filepath.Glob(filepath.Join(os.TempDir(), "pantheon-agenttools-index.*")); err == nil && len(entries) > 0 {
		t.Fatalf("git_diff left temporary index files behind: %v", entries)
	}
}
