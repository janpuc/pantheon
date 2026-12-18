package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func TestWorkerExecuteJobRunsDirectlyInsideCheckedOutRepo(t *testing.T) {
	builds := t.TempDir()
	repo := filepath.Join(builds, "notes")
	writeExecutable(t, filepath.Join(repo, "scripts", "build.sh"), "#!/bin/sh\nprintf 'pwd=%s args=%s\\n' \"$PWD\" \"$*\"\n", 0o755)
	job := &brain.RemoteJob{ID: "job-exec", WorkerName: "hermes", Repo: "notes", ScriptPath: "scripts/build.sh", ArgsJSON: json.RawMessage(`["hello","--flag"]`)}
	code, out := executeWorkerJob(context.Background(), builds, job)
	if code != 0 || !strings.Contains(out, "pwd="+repo) || !strings.Contains(out, "args=hello --flag") {
		t.Fatalf("execute job code=%d output=%q", code, out)
	}
	fail := &brain.RemoteJob{ID: "job-fail", WorkerName: "hermes", Repo: "notes", ScriptPath: "scripts/fail.sh"}
	writeExecutable(t, filepath.Join(repo, "scripts", "fail.sh"), "#!/bin/sh\necho broken\nexit 3\n", 0o755)
	code, out = executeWorkerJob(context.Background(), builds, fail)
	if code != 3 || !strings.Contains(out, "broken") {
		t.Fatalf("failing job code=%d output=%q", code, out)
	}
	escaped := &brain.RemoteJob{ID: "job-escape", WorkerName: "hermes", Repo: "../outside", ScriptPath: "run.sh"}
	if code, out = executeWorkerJob(context.Background(), builds, escaped); code == 0 || !strings.Contains(out, "safe directory") {
		t.Fatalf("escaping repo was not rejected: code=%d output=%q", code, out)
	}
}

func TestProcessWorkerJobClaimsExecutesAndCompletes(t *testing.T) {
	builds := t.TempDir()
	repo := filepath.Join(builds, "notes")
	writeExecutable(t, filepath.Join(repo, "scripts", "build.sh"), "#!/bin/sh\necho built \"$@\" > result.txt\ncat result.txt\n", 0o755)
	job := &brain.RemoteJob{
		ID: "job-claim", AgentID: "remote-agent", SpaceID: "space-mac", WorkerName: "hermes",
		Repo: "notes", CommitRev: "abc123", ScriptPath: "scripts/build.sh", ArgsJSON: json.RawMessage(`["release"]`),
	}
	claimed := false
	var completed struct {
		ExitCode int    `json:"exit_code"`
		Output   string `json:"output"`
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
	if !claimed || completed.ExitCode != 0 || !strings.Contains(completed.Output, "built release") {
		t.Fatalf("claimed=%v completed=%+v", claimed, completed)
	}
	resultFile, err := os.ReadFile(filepath.Join(repo, "result.txt"))
	if err != nil || strings.TrimSpace(string(resultFile)) != "built release" {
		t.Fatalf("script did not run inside repo: %q %v", resultFile, err)
	}
	processed, err = processWorkerJob(context.Background(), client, "hermes", builds)
	if err != nil || processed {
		t.Fatalf("empty poll processed=%v err=%v", processed, err)
	}
}
