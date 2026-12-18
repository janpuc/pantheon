package workflow

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/serverconfig"
)

func isRootReadme(name string) bool {
	name = strings.ToLower(name)
	return !strings.Contains(name, "/") && (name == "readme" || strings.HasPrefix(name, "readme."))
}

func selectWorkerMode(mode serverconfig.WorkerMode, repo workerCheckout) serverconfig.WorkerMode {
	if mode == serverconfig.WorkerModeAgent || mode == serverconfig.WorkerModeBundle {
		return mode
	}
	if repo.HasNonReadme {
		return serverconfig.WorkerModeAgent
	}
	return serverconfig.WorkerModeBundle
}

func (m *Manager) prepareAgentWorkspace(ctx context.Context, h runtime.SandboxHandle, in RunInput, repo workerCheckout) (string, error) {
	if repo.Cloned {
		return repo.Commit, nil
	}
	if repo.Commit == "" {
		_, err := m.execWorkerGit(ctx, h, "init", "-q")
		return "", err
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
	return repo.Commit, nil
}
