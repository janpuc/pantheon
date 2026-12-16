package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/codemode"
)

func TestCycle2BridgeSecurityContainmentSizeAndProcessGroup(t *testing.T) {
	pinned := t.TempDir()
	outside := t.TempDir()

	// 1. Multi-level symlink containment: <pinned>/symlink-to-outside/newsubdir/file.txt
	// must resolve as OUTSIDE pinned and require explicit approval.
	linkPath := filepath.Join(pinned, "symlink-to-outside")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	br := NewLocalBridgeClient("http://127.0.0.1:0", "", pinned, nil)
	br.SetGuardMode("prompt")
	target := filepath.Join("symlink-to-outside", "newsubdir", "file.txt")
	_, _, inside, err := br.resolvePath(target)
	if err != nil {
		t.Fatalf("resolvePath: %v", err)
	}
	if inside {
		t.Fatalf("expected multi-level symlink escape %q to be treated as OUTSIDE pinned workspace", target)
	}

	// Verify handleWriteFile pauses for explicit approval (and fails when denied).
	done := make(chan codemode.LocalToolResponse, 1)
	go func() {
		done <- br.HandleCall(context.Background(), codemode.LocalToolRequest{
			CallID: "sym-write",
			Method: "writeFile",
			Args:   map[string]any{"path": target, "content": "escape"},
		})
	}()
	select {
	case ev := <-br.Events:
		if ev.Approval == nil || ev.Approval.Kind != "write" {
			t.Fatalf("expected write approval prompt for multi-level symlink escape, got %+v", ev)
		}
		ev.Approval.Decision <- false
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for write approval prompt on multi-level symlink escape")
	}
	resp := <-done
	if resp.OK {
		t.Fatalf("expected denied symlink escape write to fail")
	}

	// 2. handleExec with cwd outside pinned workspace must NOT auto-run even for allowlisted "git status".
	execDone := make(chan codemode.LocalToolResponse, 1)
	go func() {
		execDone <- br.HandleCall(context.Background(), codemode.LocalToolRequest{
			CallID: "outside-cwd",
			Method: "exec",
			Args:   map[string]any{"cmd": "git status", "cwd": outside},
		})
	}()
	select {
	case ev := <-br.Events:
		if ev.Approval == nil || ev.Approval.Kind != "exec" {
			t.Fatalf("expected exec approval prompt when cwd is outside pinned workspace, got %+v", ev)
		}
		ev.Approval.Decision <- false
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for exec approval prompt for outside cwd")
	}
	if r := <-execDone; r.OK {
		t.Fatalf("expected denied outside-cwd exec to fail")
	}

	// 3. IsCommandAutoAllowed blocks .., ~, absolute / paths, and dangerous git flags.
	allow := []string{"git status", "git log", "git diff", "ls", "cat"}
	for _, blocked := range []string{
		"cat ../secret.txt",
		"ls ~/.ssh",
		"cat /etc/passwd",
		"git status -c core.pager=sh",
		"git diff --ext-diff",
		"git log --pager=sh",
		"git log --exec=id",
		"git diff --upload-pack=sh",
		"git status -C /tmp",
	} {
		if IsCommandAutoAllowed(blocked, allow) {
			t.Fatalf("expected IsCommandAutoAllowed(%q) == false", blocked)
		}
	}
	if !IsCommandAutoAllowed("git status --short", allow) {
		t.Fatalf("expected safe 'git status --short' to remain auto-allowed")
	}

	// 4. handleReadFile rejects files > 16 MiB before calling os.ReadFile (sparse 17 MiB file).
	hugePath := filepath.Join(pinned, "huge.bin")
	f, err := os.Create(hugePath)
	if err != nil {
		t.Fatalf("create huge file: %v", err)
	}
	if err := f.Truncate(17 * 1024 * 1024); err != nil {
		f.Close()
		t.Fatalf("truncate huge file: %v", err)
	}
	_ = f.Close()
	readResp := br.HandleCall(context.Background(), codemode.LocalToolRequest{
		CallID: "huge-read",
		Method: "readFile",
		Args:   map[string]any{"path": "huge.bin"},
	})
	if readResp.OK || !strings.Contains(readResp.Error, "too large") {
		t.Fatalf("expected >16 MiB read rejection, got %+v", readResp)
	}

	// 5. Process-group cancellation terminates child subshell promptly without hanging.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _ = RunLocalShellCommandWithShell(ctx, "sleep 10 & wait", pinned, "")
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("expected cancelled process group to exit promptly, took %s", elapsed)
	}
}

func TestBatchReadBatchWriteAndFastAgentExec(t *testing.T) {
	dir := t.TempDir()
	client := NewLocalBridgeClient("http://127.0.0.1:8080", "tok", dir, nil)
	ctx := context.Background()

	// 1. batchWrite writes 3 files atomically in one RPC call and emits one concise event.
	writeResp := client.HandleCall(ctx, codemode.LocalToolRequest{
		CallID: "bw-1",
		Method: "batchWrite",
		Args: map[string]any{
			"files": []any{
				map[string]any{"path": "go.mod", "content": "module example.com/todo\n\ngo 1.24\n"},
				map[string]any{"path": "cmd/todo/main.go", "content": "package main\nfunc main() {}\n"},
				map[string]any{"path": "README.md", "content": "# Todo\n"},
			},
		},
	})
	if !writeResp.OK {
		t.Fatalf("batchWrite failed: %s", writeResp.Error)
	}
	resMap := writeResp.Result.(map[string]any)
	if resMap["count"] != 3 {
		t.Fatalf("expected count=3, got %+v", resMap)
	}
	select {
	case ev := <-client.Events:
		if !strings.HasPrefix(ev.WriteNotice, "Updated 3 files") || len(ev.WrittenFiles) != 3 {
			t.Fatalf("unexpected batchWrite event: %+v", ev)
		}
	default:
		t.Fatalf("expected concise batchWrite bridge event")
	}

	// 2. batchRead reads all 3 files in one RPC call.
	readResp := client.HandleCall(ctx, codemode.LocalToolRequest{
		CallID: "br-1",
		Method: "batchRead",
		Args: map[string]any{
			"paths": []any{"go.mod", "cmd/todo/main.go", "README.md"},
		},
	})
	if !readResp.OK {
		t.Fatalf("batchRead failed: %s", readResp.Error)
	}
	readMap := readResp.Result.(map[string]any)
	if readMap["read_count"] != 3 || readMap["error_count"] != 0 {
		t.Fatalf("unexpected batchRead counts: %+v", readMap)
	}

	// 3. expected_sha256 conflict check rejects stale write cleanly.
	conflictResp := client.HandleCall(ctx, codemode.LocalToolRequest{
		CallID: "bw-conflict",
		Method: "batchWrite",
		Args: map[string]any{
			"files": []any{
				map[string]any{"path": "README.md", "content": "# Changed\n", "expected_sha256": "deadbeef"},
			},
		},
	})
	if conflictResp.OK || !strings.Contains(conflictResp.Error, "conflict:") {
		t.Fatalf("expected sha256 conflict error, got %+v", conflictResp)
	}

	// 4. Revert restores newly created file cleanly.
	if _, err := client.RevertFile("README.md"); err != nil {
		t.Fatalf("RevertFile README.md: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "README.md")); !os.IsNotExist(err) {
		t.Fatalf("expected reverted new file README.md to be removed, stat err=%v", err)
	}

	// 5. Fast non-interactive agent local.exec executes POSIX sh directly over pipes quickly.
	execStart := time.Now()
	execResp := client.HandleCall(ctx, codemode.LocalToolRequest{
		CallID: "ex-1",
		Method: "exec",
		Args:   map[string]any{"cmd": "printf 'fast-posix' && test -f go.mod"},
	})
	elapsed := time.Since(execStart)
	if !execResp.OK {
		t.Fatalf("agent exec failed: %s", execResp.Error)
	}
	execMap := execResp.Result.(map[string]any)
	if execMap["exit_code"] != 0 || execMap["stdout"] != "fast-posix" {
		t.Fatalf("unexpected agent exec result: %+v", execMap)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected fast non-interactive agent exec, took %s", elapsed)
	}
}

// TestLocalBridgeNeedsTheLocalOptIn checks that the local bridge only starts after /local.
func TestLocalBridgeNeedsTheLocalOptIn(t *testing.T) {
	m := NewModel(NewClient("http://127.0.0.1:18080", "test-tok"), "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)

	if cmd := m.ensureBridgeStarted(); cmd != nil {
		t.Fatalf("expected ensureBridgeStarted() to return nil when unpinned")
	}
	if m.bridge != nil || m.pinnedDir != "" {
		t.Fatalf("expected a pure cluster-first unpinned state, got bridge=%v pinnedDir=%q", m.bridge != nil, m.pinnedDir)
	}

	// A bare /local opts in to the current directory and starts the bridge.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	absCwd, _ := filepath.Abs(cwd)
	updated, pinCmd := m.handleLocalCommand("")
	m = updated.(Model)
	defer m.stopBridge()
	if m.pinnedDir != absCwd {
		t.Fatalf("expected bare /local to attach abs cwd %q, got %q", absCwd, m.pinnedDir)
	}
	if m.bridge == nil || pinCmd == nil {
		t.Fatalf("expected /local to opt in and start the LocalBridgeClient")
	}
	if !strings.Contains(m.notice, "Local: "+ShortenLocalPath(absCwd)) {
		t.Fatalf("expected the notice to name the local directory, got %q", m.notice)
	}

	// /local off stops the bridge and returns to the pure remote mode.
	updated, _ = m.handleLocalCommand("off")
	m = updated.(Model)
	if m.bridge != nil || m.pinnedDir != "" {
		t.Fatalf("expected a clean remote state after /local off")
	}
}
