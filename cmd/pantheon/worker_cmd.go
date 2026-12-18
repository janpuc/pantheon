package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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
	token := fs.String("token", "", "Optional worker bearer token override")
	once := fs.Bool("once", false, "Claim and process at most one job, then exit")
	poll := fs.Duration("poll", workerDefaultPollWait, "Polling interval while waiting for jobs")
	_ = fs.Parse(args)
	if workerToken := firstNonEmptyWorker(strings.TrimSpace(*token), strings.TrimSpace(os.Getenv("PANTHEON_REMOTE_WORKER_TOKEN"))); workerToken != "" {
		client.token = workerToken
	}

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
	info, err := os.Lstat(full)
	if err != nil {
		return "", fmt.Errorf("script_path is not accessible: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("script_path %q must not be a symlink", scriptPath)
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

func workerRunDir(buildsRoot, jobID string) (string, error) {
	raw := strings.TrimSpace(jobID)
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	name := strings.Trim(b.String(), ".")
	if raw == "" || name == "" || name != raw || len(name) > 80 {
		sum := sha256.Sum256([]byte(raw))
		name = "job-" + hex.EncodeToString(sum[:8])
	}
	runsRoot := filepath.Join(buildsRoot, ".runs")
	if err := os.MkdirAll(runsRoot, 0o700); err != nil {
		return "", fmt.Errorf("create worker runs dir: %w", err)
	}
	runDir := filepath.Join(runsRoot, name)
	rel, err := filepath.Rel(runsRoot, runDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("remote job id %q is not a safe run directory name", jobID)
	}
	return runDir, nil
}

func runWorkerGit(ctx context.Context, dir string, args ...string) (string, error) {
	gitCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(gitCtx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s failed: %s", strings.Join(args, " "), msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func verifyWorkerCommit(ctx context.Context, repoRoot, rev string) (string, error) {
	out, err := runWorkerGit(ctx, repoRoot, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(out) != "true" {
		if err == nil {
			err = fmt.Errorf("rev-parse --is-inside-work-tree returned %q", out)
		}
		return "", fmt.Errorf("repo %s is not a valid Git work tree: %w", repoRoot, err)
	}
	commit, err := runWorkerGit(ctx, repoRoot, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil || strings.TrimSpace(commit) == "" {
		return "", fmt.Errorf("commit_rev %q does not resolve to a commit in %s", rev, repoRoot)
	}
	return strings.TrimSpace(commit), nil
}

func verifyTrackedWorkerScript(ctx context.Context, repoRoot, commit, scriptPath string) (string, error) {
	if err := brain.ValidateRemoteScriptPath(scriptPath); err != nil {
		return "", err
	}
	rel, ok := workerSafeRelative(scriptPath)
	if !ok {
		return "", fmt.Errorf("script_path %q is not a safe repository relative path", scriptPath)
	}
	slashRel := filepath.ToSlash(rel)
	gitCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(gitCtx, "git", "-C", repoRoot, "ls-tree", "-z", commit, "--", slashRel)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("inspect committed script %q: %s", scriptPath, msg)
	}
	for _, rawEntry := range bytes.Split(stdout.Bytes(), []byte{0}) {
		if len(rawEntry) == 0 {
			continue
		}
		meta, path, ok := strings.Cut(string(rawEntry), "\t")
		if !ok || path != slashRel {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 3 {
			return "", fmt.Errorf("script_path %q has an unreadable Git tree entry", scriptPath)
		}
		mode, typ := fields[0], fields[1]
		if mode == "120000" {
			return "", fmt.Errorf("script_path %q must not be a symlink in commit %s", scriptPath, commit)
		}
		if typ != "blob" || mode != "100755" {
			return "", fmt.Errorf("script_path %q must be a tracked regular executable blob in commit %s (found mode %s type %s)", scriptPath, commit, mode, typ)
		}
		return slashRel, nil
	}
	return "", fmt.Errorf("script_path %q is not tracked in commit %s", scriptPath, commit)
}

func exportWorkerCommit(ctx context.Context, repoRoot, commit, dest string) error {
	archiveCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(archiveCtx, "git", "-C", repoRoot, "archive", "--format=tar", commit)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("prepare git archive: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start git archive %s: %w", commit, err)
	}
	tr := tar.NewReader(stdout)
	var extractErr error
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			extractErr = fmt.Errorf("read commit archive: %w", err)
			break
		}
		if hdr.Name == "" || hdr.Name == "." || hdr.Name == "./" {
			continue
		}
		clean, ok := workerSafeRelative(hdr.Name)
		if !ok {
			extractErr = fmt.Errorf("commit archive contains unsafe path %q", hdr.Name)
			break
		}
		full := filepath.Join(dest, clean)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(full, 0o700); err != nil {
				extractErr = err
				break
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				extractErr = err
				break
			}
			perm := os.FileMode(hdr.Mode) & 0o777
			if perm == 0 {
				perm = 0o644
			}
			f, err := os.OpenFile(full, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
			if err != nil {
				extractErr = err
				break
			}
			if _, err := io.Copy(f, tr); err != nil {
				_ = f.Close()
				extractErr = err
				break
			}
			if err := f.Close(); err != nil {
				extractErr = err
				break
			}
		case tar.TypeSymlink, tar.TypeLink:
			extractErr = fmt.Errorf("commit archive contains unsupported link %q", hdr.Name)
		case tar.TypeXGlobalHeader, tar.TypeXHeader:
			continue
		default:
			continue
		}
		if extractErr != nil {
			break
		}
	}
	if extractErr != nil {
		_ = stdout.Close()
		_ = cmd.Wait()
		return extractErr
	}
	if err := cmd.Wait(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("git archive %s failed: %s", commit, msg)
	}
	return nil
}

func workerScriptEnv(runDir string) ([]string, error) {
	home := filepath.Join(runDir, ".worker-home")
	tmp := filepath.Join(runDir, ".worker-tmp")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	path := os.Getenv("PATH")
	if strings.TrimSpace(path) == "" {
		path = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	}
	term := os.Getenv("TERM")
	if strings.TrimSpace(term) == "" {
		term = "dumb"
	}
	lang := os.Getenv("LANG")
	if strings.TrimSpace(lang) == "" {
		lang = "C.UTF-8"
	}
	return []string{
		"PATH=" + path,
		"HOME=" + home,
		"TMPDIR=" + tmp,
		"TERM=" + term,
		"LANG=" + lang,
	}, nil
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
	rev := strings.TrimSpace(job.CommitRev)
	if rev == "" {
		return 1, "remote job requires a non-empty commit_rev"
	}
	if strings.HasPrefix(rev, "-") || strings.ContainsAny(rev, " \t\r\n\x00") {
		return 1, fmt.Sprintf("commit_rev %q is not a valid Git revision", rev)
	}
	commit, err := verifyWorkerCommit(ctx, repoRoot, rev)
	if err != nil {
		return 1, err.Error()
	}
	if _, err := verifyTrackedWorkerScript(ctx, repoRoot, commit, job.ScriptPath); err != nil {
		return 1, err.Error()
	}
	runDir, err := workerRunDir(root, job.ID)
	if err != nil {
		return 1, err.Error()
	}
	if err := os.RemoveAll(runDir); err != nil {
		return 1, fmt.Sprintf("clean isolated run directory: %v", err)
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return 1, fmt.Sprintf("create isolated run directory: %v", err)
	}
	defer os.RemoveAll(runDir)
	if err := exportWorkerCommit(ctx, repoRoot, commit, runDir); err != nil {
		return 1, err.Error()
	}
	full, err := validateWorkerScript(runDir, job.ScriptPath)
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
	env, err := workerScriptEnv(runDir)
	if err != nil {
		return 1, fmt.Sprintf("prepare isolated worker environment: %v", err)
	}
	jobCtx, cancel := context.WithTimeout(ctx, workerJobTimeout)
	defer cancel()
	cmd := exec.CommandContext(jobCtx, full, args...)
	cmd.Dir = runDir
	cmd.Env = env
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

func firstNonEmptyWorker(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

var workerCompleteRetryBase = 50 * time.Millisecond

func isTransientWorkerCompleteError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"http 429", "http 500", "http 502", "http 503", "http 504",
		"connection refused", "connection reset", "i/o timeout", "timeout",
		"temporary failure", "server misbehaving", "unexpected eof", "broken pipe",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

func waitWorkerRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func completeWorkerJob(ctx context.Context, client *apiClient, job *brain.RemoteJob, exitCode int, output string) error {
	if job == nil {
		return fmt.Errorf("remote job is required")
	}
	id := strings.TrimSpace(job.ID)
	if id == "" {
		return fmt.Errorf("job id is required")
	}
	payload := map[string]any{
		"exit_code": exitCode, "output": output,
		"worker_name": strings.TrimSpace(job.WorkerName),
		"claim_token": strings.TrimSpace(job.ClaimToken),
	}
	path := "/api/v1/remote-workers/jobs/" + url.PathEscape(id) + "/complete"
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			if err := waitWorkerRetry(ctx, workerCompleteRetryBase<<uint(attempt-1)); err != nil {
				return err
			}
		}
		var resp map[string]any
		lastErr = client.doJSON(http.MethodPost, path, payload, &resp)
		if lastErr == nil {
			return nil
		}
		if !isTransientWorkerCompleteError(lastErr) {
			return lastErr
		}
	}
	return lastErr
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
	if err := completeWorkerJob(ctx, client, job, code, output); err != nil {
		return true, err
	}
	return true, nil
}
