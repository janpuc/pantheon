package workflow

import (
	"context"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/serverconfig"
)

func isRootReadme(name string) bool {
	name = strings.ToLower(name)
	return !strings.Contains(name, "/") && (name == "readme" || strings.HasPrefix(name, "readme."))
}

func selectWorkerMode(mode serverconfig.WorkerMode) serverconfig.WorkerMode {
	if mode == serverconfig.WorkerModeBundle {
		return mode
	}
	return serverconfig.WorkerModeAgent
}

func (m *Manager) prepareAgentWorkspace(ctx context.Context, h runtime.SandboxHandle, in RunInput, repo workerCheckout) (string, error) {
	if repo.Cloned {
		if err := m.seedAgentWorkspace(ctx, h, in); err != nil {
			return "", err
		}
		return repo.Commit, nil
	}
	if repo.Commit == "" {
		if _, err := m.execWorkerGit(ctx, h, "init", "-q"); err != nil {
			return "", err
		}
		if err := m.seedAgentWorkspace(ctx, h, in); err != nil {
			return "", err
		}
		return "", nil
	}
	if m.Forge == nil {
		return "", fmt.Errorf("Forge is not available for the pinned agent checkout")
	}

	// The Forge checkout is an archive. Attach the pinned Git objects and index
	// without checking out links or other paths the archive excluded.
	reader, writer := io.Pipe()
	packDone := make(chan error, 1)
	packCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		err := m.Forge.WriteWorkerBasePack(packCtx, in.ProjectID, repo.Commit, writer)
		_ = writer.CloseWithError(err)
		packDone <- err
	}()
	cmd := []string{"sh", "-ec", `
git_safe() { git -c safe.directory='*' "$@"; }
git_safe init -q --object-format="$2"
git_safe index-pack --stdin
printf '%s\n' "$1" > .git/shallow
git_safe update-ref --no-deref HEAD "$1"
git_safe read-tree "$1"
git_safe ls-files -z --deleted | git_safe update-index --skip-worktree -z --stdin
`, "agent-checkout", repo.Commit, "sha1"}
	if len(repo.Commit) == 64 {
		cmd[len(cmd)-1] = "sha256"
	}
	res, err := m.Runtime.Exec(ctx, h, cmd, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 2 * time.Minute, Stdin: reader})
	_ = reader.Close()
	if err != nil || res.ExitCode != 0 {
		cancel()
	}
	packErr := <-packDone
	if err != nil || res.ExitCode != 0 || packErr != nil {
		return "", fmt.Errorf("Could not prepare pinned Git checkout (exit %d): %v %v", res.ExitCode, err, packErr)
	}
	m.prepareWarmWebDeps(ctx, h)
	if err := m.seedAgentWorkspace(ctx, h, in); err != nil {
		return "", err
	}
	return repo.Commit, nil
}

// seedAgentWorkspace applies a rescued run's edited and deleted files to a fresh
// sandbox working tree so the prior work is present in git diff before the agent
// starts. Every path is validated first so a bad seed can never write or delete
// outside the workspace.
func (m *Manager) seedAgentWorkspace(ctx context.Context, h runtime.SandboxHandle, in RunInput) error {
	if len(in.SeedFiles) == 0 && len(in.SeedDeleted) == 0 {
		return nil
	}
	files := make(map[string]string, len(in.SeedFiles))
	for name, content := range in.SeedFiles {
		clean, err := cleanSeedPath(name)
		if err != nil {
			return err
		}
		files[clean] = content
	}
	deleted := make([]string, 0, len(in.SeedDeleted))
	for _, name := range in.SeedDeleted {
		clean, err := cleanSeedPath(name)
		if err != nil {
			return err
		}
		deleted = append(deleted, clean)
	}

	for _, name := range sortedSeedKeys(files) {
		if err := ctx.Err(); err != nil {
			return err
		}
		cmd := []string{"sh", "-ec", `mkdir -p "$(dirname -- "$1")" && cat > "$1"`, "_", name}
		opts := runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second, Stdin: strings.NewReader(files[name])}
		if res, err := m.Runtime.Exec(ctx, h, cmd, opts); err != nil || res.ExitCode != 0 {
			return fmt.Errorf("seed file %s failed (exit %d): %s %s %v", name, res.ExitCode, res.Stdout, res.Stderr, err)
		}
	}

	sort.Strings(deleted)
	for _, name := range deleted {
		if err := ctx.Err(); err != nil {
			return err
		}
		cmd := []string{"rm", "-f", "--", name}
		if res, err := m.Runtime.Exec(ctx, h, cmd, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second}); err != nil || res.ExitCode != 0 {
			return fmt.Errorf("seed delete %s failed (exit %d): %s %s %v", name, res.ExitCode, res.Stdout, res.Stderr, err)
		}
	}

	// The pinned checkout marks every base path skip-worktree because the
	// archive is not extracted. Clear that bit for the seeded paths so the
	// rescued edits and deletions are visible to git diff and git status.
	for _, name := range append(sortedSeedKeys(files), deleted...) {
		cmd := []string{"git", "-c", "safe.directory=*", "update-index", "--no-skip-worktree", "--", name}
		_, _ = m.Runtime.Exec(ctx, h, cmd, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second})
	}
	return nil
}

// cleanSeedPath rejects seed paths that could escape the workspace or clobber
// Git metadata and returns the cleaned slash separated path.
func cleanSeedPath(name string) (string, error) {
	raw := strings.TrimSpace(name)
	if raw == "" {
		return "", fmt.Errorf("seed path is empty")
	}
	if strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("seed path %q contains a null byte", raw)
	}
	if strings.Contains(raw, "\\") {
		return "", fmt.Errorf("seed path %q contains a backslash", raw)
	}
	slash := path.Clean(raw)
	if slash == "" || slash == "." || slash == ".." || strings.HasPrefix(slash, "../") || path.IsAbs(slash) || strings.HasPrefix(slash, "/") {
		return "", fmt.Errorf("seed path %q is not a safe relative path", raw)
	}
	for _, part := range strings.Split(slash, "/") {
		if part == ".." {
			return "", fmt.Errorf("seed path %q is not a safe relative path", raw)
		}
	}
	if slash == ".git" || strings.HasPrefix(slash, ".git/") {
		return "", fmt.Errorf("seed path %q points into Git metadata", raw)
	}
	return slash, nil
}

func sortedSeedKeys(files map[string]string) []string {
	keys := make([]string, 0, len(files))
	for name := range files {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	return keys
}
