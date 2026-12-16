package forge

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/redact"
)

const gitReadOutputLimit = 24 << 10

func (m *Manager) GitLog(ctx context.Context, spaceID string, limit int) (string, error) {
	repo, err := m.RepoPath(spaceID)
	if err != nil {
		return "", err
	}
	if limit <= 0 {
		limit = 10
	}
	return readGitText(ctx, repo, "log", "-n", strconv.Itoa(min(limit, 40)), "--format=%H%x09%s", "refs/heads/main", "--")
}

func (m *Manager) GitShow(ctx context.Context, spaceID, ref string) (string, error) {
	repo, err := m.RepoPath(spaceID)
	if err != nil {
		return "", err
	}
	commit, err := resolveReadCommit(ctx, repo, ref)
	if err != nil {
		return "", err
	}
	return readGitText(ctx, repo, "show", "--format=medium", "--no-ext-diff", "--no-textconv", commit, "--")
}

func (m *Manager) GitRead(ctx context.Context, spaceID, path, ref string) (string, error) {
	repo, err := m.RepoPath(spaceID)
	if err != nil {
		return "", err
	}
	path, ok := sanitizeRelPath(path)
	if !ok || strings.ContainsRune(path, 0) {
		return "", fmt.Errorf("Provide a file path inside the Space repository")
	}
	commit, err := resolveReadCommit(ctx, repo, ref)
	if err != nil {
		return "", err
	}
	return readGitText(ctx, repo, "cat-file", "blob", commit+":"+path)
}

func resolveReadCommit(ctx context.Context, repo, ref string) (string, error) {
	if ref == "" {
		ref = "refs/heads/main"
	}
	if len(ref) > 256 || strings.ContainsRune(ref, 0) {
		return "", fmt.Errorf("Provide a valid commit or ref")
	}
	out, err := runGit(ctx, "", nil, "--git-dir", repo, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("Could not find that commit in the Space repository")
	}
	return strings.TrimSpace(string(out)), nil
}

func readGitText(ctx context.Context, repo string, args ...string) (string, error) {
	cmd := gitCommand(ctx, "", append([]string{"--git-dir", repo, "--no-pager"}, args...)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	// Read extra context so that redaction sees secrets crossing the output boundary.
	const readLimit = 32 << 10
	raw, readErr := io.ReadAll(io.LimitReader(stdout, readLimit+1))
	cut := len(raw) > readLimit
	if cut || readErr != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if readErr != nil || waitErr != nil && !cut {
		return "", fmt.Errorf("Could not read the requested Git data from the Space repository")
	}
	if cut {
		for len(raw) > readLimit && !utf8.RuneStart(raw[len(raw)-1]) {
			raw = raw[:len(raw)-1]
		}
		raw = raw[:len(raw)-1]
		for i := 0; len(raw) > 0 && i < utf8.UTFMax && !utf8.Valid(raw); i++ {
			raw = raw[:len(raw)-1]
		}
	}
	if !utf8.Valid(raw) || strings.ContainsRune(string(raw), 0) {
		return "", fmt.Errorf("Git tools only return UTF-8 text")
	}
	text := redact.RedactText(string(raw))
	if !cut && len(text) <= gitReadOutputLimit {
		return text, nil
	}
	const notice = "\n[Git output truncated. Request fewer commits or read one smaller file.]"
	return truncateUTF8(text, gitReadOutputLimit-len(notice)) + notice, nil
}
