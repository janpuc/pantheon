package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	br := NewLocalBridgeClient("http://127.0.0.1:0", "", pinned)
	target := filepath.Join("symlink-to-outside", "newsubdir", "file.txt")
	_, _, inside, err := br.resolvePath(target)
	if err != nil {
		t.Fatalf("resolvePath: %v", err)
	}
	if inside {
		t.Fatalf("expected multi-level symlink escape %q to be treated as OUTSIDE pinned workspace", target)
	}

	if resp := br.HandleCall(context.Background(), codemode.LocalToolRequest{
		CallID: "sym-write", Method: "writeFile",
		Args: map[string]any{"path": target, "content": "escape"},
	}); resp.OK {
		t.Fatal("write outside the workspace was not blocked")
	}
	if resp := br.HandleCall(context.Background(), codemode.LocalToolRequest{
		CallID: "outside-cwd", Method: "exec",
		Args: map[string]any{"cmd": "touch should-not-exist", "cwd": outside},
	}); resp.OK {
		t.Fatal("exec outside the workspace was not blocked")
	}

	// handleReadFile rejects files > 16 MiB before calling os.ReadFile (sparse 17 MiB file).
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
	client := NewLocalBridgeClient("http://127.0.0.1:8080", "tok", dir)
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
