package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
)

const (
	workerDefaultName     = "hermes"
	workerDefaultPollWait = 5 * time.Second
	workerJobTimeout      = 30 * time.Minute
)

type workerClaimResponse struct {
	Job     *brain.RemoteJob `json:"job"`
	Claimed bool             `json:"claimed"`
}

func runWorker(cfg config.Config, client *apiClient, args []string) {
	fs := flag.NewFlagSet("worker", flag.ExitOnError)
	name := fs.String("name", workerDefaultName, "Remote worker name to claim jobs for")
	buildsDir := fs.String("builds-dir", "~/Builds", "Local directory containing checked out repositories")
	once := fs.Bool("once", false, "Claim and process at most one job, then exit")
	poll := fs.Duration("poll", workerDefaultPollWait, "Polling interval while waiting for jobs")
	_ = fs.Parse(args)

	dir, err := expandWorkerBuildsDir(*buildsDir)
	if err != nil {
		fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *once {
		if _, err := processWorkerJob(ctx, client, *name, dir); err != nil {
			fatal(err)
		}
		return
	}
	interval := *poll
	if interval <= 0 {
		interval = workerDefaultPollWait
	}
	for {
		if ctx.Err() != nil {
			return
		}
		processed, err := processWorkerJob(ctx, client, *name, dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "pantheon worker: %v\n", err)
		}
		if processed {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func expandWorkerBuildsDir(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		p = "~/Builds"
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		if p == "~" {
			p = home
		} else {
			p = filepath.Join(home, p[2:])
		}
	}
	return filepath.Abs(p)
}

func workerSafeRelative(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.Contains(trimmed, "..") || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "\\") {
		return "", false
	}
	if strings.ContainsAny(trimmed, "\\\x00\r\n\t;&|$`()<>\"'*?[]{}~!#%^") {
		return "", false
	}
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("._-/@+", r) {
			continue
		}
		return "", false
	}
	clean := filepath.Clean(filepath.FromSlash(trimmed))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || filepath.IsAbs(clean) {
		return "", false
	}
	return clean, true
}

func workerWithin(root, target string) bool {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		realRoot, err = filepath.Abs(root)
		if err != nil {
			return false
		}
	}
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(realRoot, realTarget)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func validateWorkerScript(repoRoot, scriptPath string) (string, error) {
	if err := brain.ValidateRemoteScriptPath(scriptPath); err != nil {
		return "", err
	}
	rel, ok := workerSafeRelative(scriptPath)
	if !ok {
		return "", fmt.Errorf("script_path %q is not a safe repository relative path", scriptPath)
	}
	full := filepath.Join(repoRoot, rel)
	info, err := os.Stat(full)
	if err != nil {
		return "", fmt.Errorf("script_path is not accessible: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("script_path %q is not a regular executable file", scriptPath)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("script_path %q is not executable", scriptPath)
	}
	if !workerWithin(repoRoot, full) {
		return "", fmt.Errorf("script_path %q escapes the checked-out repository", scriptPath)
	}
	return full, nil
}

func executeWorkerJob(ctx context.Context, buildsDir string, job *brain.RemoteJob) (int, string) {
	if job == nil {
		return 1, "remote job is required"
	}
	root, err := filepath.Abs(strings.TrimSpace(buildsDir))
	if err != nil {
		return 1, fmt.Sprintf("resolve builds dir: %v", err)
	}
	repoRoot := root
	if repo := strings.TrimSpace(job.Repo); repo != "" {
		rel, ok := workerSafeRelative(repo)
		if !ok {
			return 1, fmt.Sprintf("repo %q is not a safe directory under builds dir", repo)
		}
		repoRoot = filepath.Join(root, rel)
	}
	info, err := os.Stat(repoRoot)
	if err != nil || !info.IsDir() {
		if err == nil {
			err = fmt.Errorf("not a directory")
		}
		return 1, fmt.Sprintf("checked-out repo %s is unavailable: %v", repoRoot, err)
	}
	if !workerWithin(root, repoRoot) {
		return 1, fmt.Sprintf("repo %q escapes the builds directory", job.Repo)
	}
	if rev := strings.TrimSpace(job.CommitRev); rev != "" && !strings.HasPrefix(rev, "-") && strings.ContainsAny(rev, "0123456789abcdefABCDEF") {
		if _, gitErr := os.Stat(filepath.Join(repoRoot, ".git")); gitErr == nil {
			checkoutCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			cmd := exec.CommandContext(checkoutCtx, "git", "-C", repoRoot, "checkout", "--detach", "--force", rev)
			if out, cerr := cmd.CombinedOutput(); cerr != nil {
				return 1, fmt.Sprintf("git checkout %s failed: %s %v", rev, strings.TrimSpace(string(out)), cerr)
			}
		}
	}
	full, err := validateWorkerScript(repoRoot, job.ScriptPath)
	if err != nil {
		return 1, err.Error()
	}
	var args []string
	if len(job.ArgsJSON) > 0 && strings.TrimSpace(string(job.ArgsJSON)) != "" {
		if err := json.Unmarshal(job.ArgsJSON, &args); err != nil {
			return 1, fmt.Sprintf("args_json must be a JSON array of strings: %v", err)
		}
	} else {
		args = append(args, job.Args...)
	}
	jobCtx, cancel := context.WithTimeout(ctx, workerJobTimeout)
	defer cancel()
	cmd := exec.CommandContext(jobCtx, full, args...)
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(),
		"PANTHEON_REMOTE_JOB_ID="+job.ID,
		"PANTHEON_REMOTE_WORKER="+job.WorkerName,
		"PANTHEON_REMOTE_REPO="+repoRoot,
	)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	text := out.String()
	if err == nil {
		return 0, text
	}
	if errors.Is(jobCtx.Err(), context.DeadlineExceeded) {
		return 124, strings.TrimRight(text, "\n") + "\nremote job timed out"
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), text
	}
	return 1, strings.TrimRight(text, "\n") + "\n" + err.Error()
}

func claimWorkerJob(ctx context.Context, client *apiClient, workerName string) (*brain.RemoteJob, error) {
	name := strings.TrimSpace(workerName)
	if name == "" {
		return nil, fmt.Errorf("worker name is required")
	}
	var resp workerClaimResponse
	path := "/api/v1/remote-workers/" + url.PathEscape(name) + "/claim"
	if err := client.doJSON(http.MethodPost, path, nil, &resp); err != nil {
		return nil, err
	}
	if resp.Job != nil {
		return resp.Job, nil
	}
	return nil, nil
}

func completeWorkerJob(ctx context.Context, client *apiClient, jobID string, exitCode int, output string) error {
	id := strings.TrimSpace(jobID)
	if id == "" {
		return fmt.Errorf("job id is required")
	}
	var resp map[string]any
	path := "/api/v1/remote-workers/jobs/" + url.PathEscape(id) + "/complete"
	return client.doJSON(http.MethodPost, path, map[string]any{"exit_code": exitCode, "output": output}, &resp)
}

func processWorkerJob(ctx context.Context, client *apiClient, workerName, buildsDir string) (bool, error) {
	job, err := claimWorkerJob(ctx, client, workerName)
	if err != nil {
		return false, err
	}
	if job == nil {
		return false, nil
	}
	code, output := executeWorkerJob(ctx, buildsDir, job)
	if err := completeWorkerJob(ctx, client, job.ID, code, output); err != nil {
		return true, err
	}
	return true, nil
}
