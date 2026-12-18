package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

func writeExecutable(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func workerGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

func initWorkerGitRepo(t *testing.T, repo string) {
	t.Helper()
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	workerGit(t, repo, "init", "--initial-branch=main")
	workerGit(t, repo, "config", "user.email", "worker@example.test")
	workerGit(t, repo, "config", "user.name", "Worker Test")
	workerGit(t, repo, "config", "commit.gpgsign", "false")
}

func commitWorkerFiles(t *testing.T, repo, message string) string {
	t.Helper()
	workerGit(t, repo, "add", "-A")
	workerGit(t, repo, "commit", "--allow-empty", "-m", message)
	return workerGit(t, repo, "rev-parse", "HEAD")
}

func TestWorkerScriptValidationRejectsEscapesSymlinksAndNonExecutables(t *testing.T) {
	repo := t.TempDir()
	writeExecutable(t, filepath.Join(repo, "scripts", "build.sh"), "#!/bin/sh\necho ok\n", 0o755)
	if full, err := validateWorkerScript(repo, "scripts/build.sh"); err != nil || !strings.HasSuffix(full, filepath.Join("scripts", "build.sh")) {
		t.Fatalf("valid script = %q, %v", full, err)
	}
	writeExecutable(t, filepath.Join(repo, "scripts", "plain.sh"), "#!/bin/sh\necho no\n", 0o644)
	writeExecutable(t, filepath.Join(repo, "scripts", "dir"), "x", 0o755)
	if err := os.Remove(filepath.Join(repo, "scripts", "dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, "scripts", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.sh")
	writeExecutable(t, outside, "#!/bin/sh\necho escaped\n", 0o755)
	if err := os.Symlink(outside, filepath.Join(repo, "scripts", "link.sh")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"", "../escape.sh", "/etc/passwd", "scripts/plain.sh", "scripts/dir",
		"scripts/link.sh", "scripts/run.sh;id", "scripts/$(id).sh", "scripts/run two.sh",
	} {
		if _, err := validateWorkerScript(repo, path); err == nil {
			t.Fatalf("unsafe or invalid script path %q was accepted", path)
		}
	}
}

func TestWorkerExecuteJobRunsCommittedScriptInIsolatedCheckout(t *testing.T) {
	builds := t.TempDir()
	repo := filepath.Join(builds, "notes")
	initWorkerGitRepo(t, repo)
	writeExecutable(t, filepath.Join(repo, "scripts", "build.sh"), "#!/bin/sh\nprintf 'pwd=%s args=%s\\n' \"$PWD\" \"$*\"\necho isolated > result.txt\n", 0o755)
	writeExecutable(t, filepath.Join(repo, "scripts", "fail.sh"), "#!/bin/sh\necho broken\nexit 3\n", 0o755)
	rev := commitWorkerFiles(t, repo, "Add worker scripts")
	job := &brain.RemoteJob{ID: "job-exec", WorkerName: "hermes", Repo: "notes", CommitRev: rev, ScriptPath: "scripts/build.sh", ArgsJSON: json.RawMessage(`["hello","--flag"]`)}
	code, out := executeWorkerJob(context.Background(), builds, job)
	runDir := filepath.Join(builds, ".runs", "job-exec")
	if code != 0 || !strings.Contains(out, "pwd="+runDir) || strings.Contains(out, "pwd="+repo+" ") || !strings.Contains(out, "args=hello --flag") {
		t.Fatalf("execute job code=%d output=%q", code, out)
	}
	if _, err := os.Stat(filepath.Join(repo, "result.txt")); !os.IsNotExist(err) {
		t.Fatalf("worker wrote into the live checkout: %v", err)
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Fatalf("isolated run directory was not cleaned up: %v", err)
	}
	fail := &brain.RemoteJob{ID: "job-fail", WorkerName: "hermes", Repo: "notes", CommitRev: rev, ScriptPath: "scripts/fail.sh"}
	code, out = executeWorkerJob(context.Background(), builds, fail)
	if code != 3 || !strings.Contains(out, "broken") {
		t.Fatalf("failing job code=%d output=%q", code, out)
	}
	escaped := &brain.RemoteJob{ID: "job-escape", WorkerName: "hermes", Repo: "../outside", CommitRev: rev, ScriptPath: "run.sh"}
	if code, out = executeWorkerJob(context.Background(), builds, escaped); code == 0 || !strings.Contains(out, "safe directory") {
		t.Fatalf("escaping repo was not rejected: code=%d output=%q", code, out)
	}
}

func TestWorkerExecuteJobRejectsEmptyCommitUntrackedNonExecutableAndSymlink(t *testing.T) {
	builds := t.TempDir()
	repo := filepath.Join(builds, "notes")
	initWorkerGitRepo(t, repo)
	writeExecutable(t, filepath.Join(repo, "scripts", "build.sh"), "#!/bin/sh\necho ok\n", 0o755)
	rev := commitWorkerFiles(t, repo, "Add executable script")

	run := func(job *brain.RemoteJob) (int, string) {
		t.Helper()
		return executeWorkerJob(context.Background(), builds, job)
	}
	if code, out := run(&brain.RemoteJob{ID: "job-empty", Repo: "notes", ScriptPath: "scripts/build.sh"}); code == 0 || !strings.Contains(out, "commit_rev") {
		t.Fatalf("empty commit rev accepted: code=%d output=%q", code, out)
	}
	writeExecutable(t, filepath.Join(repo, "scripts", "untracked.sh"), "#!/bin/sh\necho untracked\n", 0o755)
	if code, out := run(&brain.RemoteJob{ID: "job-untracked", Repo: "notes", CommitRev: rev, ScriptPath: "scripts/untracked.sh"}); code == 0 || !strings.Contains(out, "not tracked") {
		t.Fatalf("untracked script accepted: code=%d output=%q", code, out)
	}
	writeExecutable(t, filepath.Join(repo, "scripts", "plain.sh"), "#!/bin/sh\necho plain\n", 0o644)
	plainRev := commitWorkerFiles(t, repo, "Add non executable script")
	if code, out := run(&brain.RemoteJob{ID: "job-plain", Repo: "notes", CommitRev: plainRev, ScriptPath: "scripts/plain.sh"}); code == 0 || !strings.Contains(out, "tracked regular executable blob") {
		t.Fatalf("non executable script accepted: code=%d output=%q", code, out)
	}
	if err := os.Symlink("build.sh", filepath.Join(repo, "scripts", "link.sh")); err != nil {
		t.Fatal(err)
	}
	linkRev := commitWorkerFiles(t, repo, "Add symlink script")
	if code, out := run(&brain.RemoteJob{ID: "job-link", Repo: "notes", CommitRev: linkRev, ScriptPath: "scripts/link.sh"}); code == 0 || !strings.Contains(out, "symlink") {
		t.Fatalf("symlink script accepted: code=%d output=%q", code, out)
	}
}

func TestWorkerExecuteJobUsesMinimalSanitizedEnvironment(t *testing.T) {
	builds := t.TempDir()
	repo := filepath.Join(builds, "notes")
	initWorkerGitRepo(t, repo)
	marker := "leak-" + "marker-value"
	t.Setenv("PANTHEON_WORKER_TEST_SECRET", marker)
	writeExecutable(t, filepath.Join(repo, "scripts", "env.sh"), "#!/bin/sh\nprintf 'secret=%s\\n' \"$PANTHEON_WORKER_TEST_SECRET\"\nprintf 'home=%s\\ntmp=%s\\nterm=%s\\nlang=%s\\npath=%s\\n' \"$HOME\" \"$TMPDIR\" \"$TERM\" \"$LANG\" \"$PATH\"\n", 0o755)
	rev := commitWorkerFiles(t, repo, "Add env script")
	code, out := executeWorkerJob(context.Background(), builds, &brain.RemoteJob{ID: "job-env", Repo: "notes", CommitRev: rev, ScriptPath: "scripts/env.sh"})
	if code != 0 {
		t.Fatalf("env job code=%d output=%q", code, out)
	}
	if strings.Contains(out, marker) || !strings.Contains(out, "secret=\n") {
		t.Fatalf("host secret leaked into worker environment: %q", out)
	}
	runDir := filepath.Join(builds, ".runs", "job-env")
	for _, want := range []string{"home=" + filepath.Join(runDir, ".worker-home"), "tmp=" + filepath.Join(runDir, ".worker-tmp"), "path="} {
		if !strings.Contains(out, want) {
			t.Fatalf("sanitized environment missing %q: %q", want, out)
		}
	}
}

func TestProcessWorkerJobClaimsExecutesAndCompletes(t *testing.T) {
	builds := t.TempDir()
	repo := filepath.Join(builds, "notes")
	initWorkerGitRepo(t, repo)
	writeExecutable(t, filepath.Join(repo, "scripts", "build.sh"), "#!/bin/sh\necho built \"$@\" > result.txt\ncat result.txt\n", 0o755)
	rev := commitWorkerFiles(t, repo, "Add build script")
	claimToken := "claim-" + "token-" + "one"
	job := &brain.RemoteJob{
		ID: "job-claim", AgentID: "remote-agent", SpaceID: "space-mac", WorkerName: "hermes",
		Repo: "notes", CommitRev: rev, ScriptPath: "scripts/build.sh", ArgsJSON: json.RawMessage(`["release"]`),
		ClaimToken: claimToken,
	}
	claimed := false
	var completed struct {
		ExitCode   int    `json:"exit_code"`
		Output     string `json:"output"`
		WorkerName string `json:"worker_name"`
		ClaimToken string `json:"claim_token"`
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/remote-workers/hermes/claim":
			if claimed {
				_ = json.NewEncoder(w).Encode(map[string]any{"job": nil, "claimed": false})
				return
			}
			claimed = true
			_ = json.NewEncoder(w).Encode(map[string]any{"job": job, "claimed": true})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/remote-workers/jobs/job-claim/complete":
			if err := json.NewDecoder(r.Body).Decode(&completed); err != nil {
				t.Errorf("decode complete body: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"completed": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	client := &apiClient{baseURL: ts.URL, http: ts.Client()}
	processed, err := processWorkerJob(context.Background(), client, "hermes", builds)
	if err != nil || !processed {
		t.Fatalf("processWorkerJob processed=%v err=%v", processed, err)
	}
	if !claimed || completed.ExitCode != 0 || !strings.Contains(completed.Output, "built release") ||
		completed.WorkerName != "hermes" || completed.ClaimToken != claimToken {
		t.Fatalf("claimed=%v completed=%+v", claimed, completed)
	}
	if _, err := os.Stat(filepath.Join(repo, "result.txt")); !os.IsNotExist(err) {
		t.Fatalf("script modified the live checkout: %v", err)
	}
	processed, err = processWorkerJob(context.Background(), client, "hermes", builds)
	if err != nil || processed {
		t.Fatalf("empty poll processed=%v err=%v", processed, err)
	}
}

func TestProcessWorkerJobRetriesTransientCompletionFailure(t *testing.T) {
	builds := t.TempDir()
	repo := filepath.Join(builds, "notes")
	initWorkerGitRepo(t, repo)
	writeExecutable(t, filepath.Join(repo, "scripts", "build.sh"), "#!/bin/sh\necho ok\n", 0o755)
	rev := commitWorkerFiles(t, repo, "Add build script")
	job := &brain.RemoteJob{
		ID: "job-retry", WorkerName: "hermes", Repo: "notes", CommitRev: rev,
		ScriptPath: "scripts/build.sh", ClaimToken: "claim-" + "token-" + "retry",
	}
	oldBase := workerCompleteRetryBase
	workerCompleteRetryBase = time.Millisecond
	t.Cleanup(func() { workerCompleteRetryBase = oldBase })
	claimed := false
	completeAttempts := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/remote-workers/hermes/claim":
			w.Header().Set("Content-Type", "application/json")
			if !claimed {
				claimed = true
				_ = json.NewEncoder(w).Encode(map[string]any{"job": job, "claimed": true})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"job": nil, "claimed": false})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/remote-workers/jobs/job-retry/complete":
			completeAttempts++
			if completeAttempts < 3 {
				http.Error(w, "temporary outage", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"completed": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	client := &apiClient{baseURL: ts.URL, http: ts.Client()}
	processed, err := processWorkerJob(context.Background(), client, "hermes", builds)
	if err != nil || !processed {
		t.Fatalf("processWorkerJob processed=%v err=%v", processed, err)
	}
	if completeAttempts != 3 {
		t.Fatalf("completion attempts = %d, want 3", completeAttempts)
	}
}
