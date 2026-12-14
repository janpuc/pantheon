package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/config"
)

func TestLocalExecAllowlistStrictness(t *testing.T) {
	allow := config.DefaultLocalAutoAllowCommands()

	allowed := []string{
		"git status",
		"git status -sb",
		"git diff internal/tui/app.go",
		"git log -n 5 --oneline",
		"ls -la",
		"rg TODO internal/",
		"find . -maxdepth 2 -name '*.go'",
		"cat README.md",
		"head -n 20 main.go",
		"tail -n 10 main.go",
		"wc -l README.md",
		"pwd",
		"which go",
	}
	for _, cmd := range allowed {
		if !IsCommandAutoAllowed(cmd, allow) {
			t.Fatalf("expected safe read-only command to be auto-allowed: %q", cmd)
		}
	}

	blocked := []string{
		"",
		"rm -rf /",
		"git status && rm -rf /",
		"git status; echo pwned",
		"git status || id",
		"cat foo | sh",
		"ls > out.txt",
		"cat < /etc/passwd",
		"echo $(whoami)",
		"echo `whoami`",
		"git status\nrm -rf /",
		"find . -delete",
		"find . -exec rm {} +",
		"go test ./...",
	}
	for _, cmd := range blocked {
		if IsCommandAutoAllowed(cmd, allow) {
			t.Fatalf("expected unsafe or non-allowlisted command to be blocked: %q", cmd)
		}
	}
}

func TestLocalWriteFileAutoSHA256ConflictAndRevert(t *testing.T) {
	root := t.TempDir()
	filePath := filepath.Join(root, "hello.txt")
	if err := os.WriteFile(filePath, []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	br := NewLocalBridgeClient("http://127.0.0.1:1", "", root, config.DefaultLocalAutoAllowCommands())

	// 1. Auto-approved local.readFile inside pinned dir records SHA-256.
	readResp := br.HandleCall(context.Background(), codemode.LocalToolRequest{
		CallID: "c1",
		Method: "readFile",
		Args:   map[string]any{"path": "hello.txt"},
	})
	if !readResp.OK {
		t.Fatalf("readFile failed: %s", readResp.Error)
	}

	// 2. Auto-approved local.writeFile inside pinned dir succeeds, updates file, and emits write notice.
	writeResp := br.HandleCall(context.Background(), codemode.LocalToolRequest{
		CallID: "c2",
		Method: "writeFile",
		Args:   map[string]any{"path": "hello.txt", "content": "line1\nline2-updated\nline3\n"},
	})
	if !writeResp.OK {
		t.Fatalf("writeFile failed: %s", writeResp.Error)
	}
	got, _ := os.ReadFile(filePath)
	if string(got) != "line1\nline2-updated\nline3\n" {
		t.Fatalf("unexpected written file content: %q", string(got))
	}
	select {
	case ev := <-br.Events:
		if !strings.Contains(ev.WriteNotice, "updated hello.txt") || !strings.Contains(ev.WriteNotice, "/revert") {
			t.Fatalf("unexpected write notice: %q", ev.WriteNotice)
		}
	case <-time.After(time.Second):
		t.Fatal("expected WriteNotice event after auto writeFile")
	}

	// 3. External disk edit triggers SHA-256 conflict error instead of silently clobbering!
	if err := os.WriteFile(filePath, []byte("external user edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	conflictResp := br.HandleCall(context.Background(), codemode.LocalToolRequest{
		CallID: "c3",
		Method: "writeFile",
		Args:   map[string]any{"path": "hello.txt", "content": "stale overwrite\n"},
	})
	if conflictResp.OK || !strings.Contains(conflictResp.Error, "conflict") {
		t.Fatalf("expected SHA-256 conflict error, got ok=%v err=%q", conflictResp.OK, conflictResp.Error)
	}
	stillExternal, _ := os.ReadFile(filePath)
	if string(stillExternal) != "external user edit\n" {
		t.Fatalf("external edit was clobbered: %q", string(stillExternal))
	}

	// 4. /revert restores exact pre-edit bytes cleanly.
	msg, err := br.RevertFile("hello.txt")
	if err != nil {
		t.Fatalf("RevertFile: %v", err)
	}
	if !strings.Contains(msg, "Reverted hello.txt") {
		t.Fatalf("unexpected revert message: %q", msg)
	}
	restored, _ := os.ReadFile(filePath)
	if string(restored) != "line1\nline2\n" {
		t.Fatalf("expected original content restored, got %q", string(restored))
	}
}

func TestLocalExecApprovalGateForNonAllowlistedCommand(t *testing.T) {
	root := t.TempDir()
	br := NewLocalBridgeClient("http://127.0.0.1:1", "", root, config.DefaultLocalAutoAllowCommands())

	// Non-allowlisted command must pause on inline approval event.
	doneCh := make(chan codemode.LocalToolResponse, 1)
	go func() {
		doneCh <- br.HandleCall(context.Background(), codemode.LocalToolRequest{
			CallID: "c-exec-1",
			Method: "exec",
			Args:   map[string]any{"cmd": "echo APPROVED_EXEC"},
		})
	}()

	select {
	case ev := <-br.Events:
		if ev.Approval == nil || ev.Approval.Kind != "exec" || ev.Approval.Command != "echo APPROVED_EXEC" {
			t.Fatalf("unexpected approval event: %+v", ev)
		}
		ev.Approval.Decision <- true
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for exec approval prompt")
	}

	resp := <-doneCh
	if !resp.OK {
		t.Fatalf("expected approved exec to succeed, got error: %s", resp.Error)
	}
	resMap, _ := resp.Result.(map[string]any)
	if !strings.Contains(resMap["stdout"].(string), "APPROVED_EXEC") {
		t.Fatalf("expected stdout to contain APPROVED_EXEC, got %+v", resMap)
	}

	// Denied non-allowlisted command returns "denied by user" cleanly without executing.
	go func() {
		doneCh <- br.HandleCall(context.Background(), codemode.LocalToolRequest{
			CallID: "c-exec-2",
			Method: "exec",
			Args:   map[string]any{"cmd": "echo SHOULD_NOT_RUN"},
		})
	}()
	ev := <-br.Events
	ev.Approval.Decision <- false
	denyResp := <-doneCh
	if denyResp.OK || !strings.Contains(denyResp.Error, "denied by user") {
		t.Fatalf("expected denied by user error, got ok=%v err=%q", denyResp.OK, denyResp.Error)
	}
}
