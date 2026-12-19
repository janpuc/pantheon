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
		if !strings.Contains(ev.WriteNotice, "Updated hello.txt") || len(ev.WrittenFiles) != 1 || ev.WrittenFiles[0].Path != "hello.txt" {
			t.Fatalf("unexpected write notice event: %+v", ev)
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

	// 4. Revert refuses to overwrite the external user edit, keeping the journal entry intact.
	if _, err := br.RevertFile("hello.txt"); err == nil || !strings.Contains(err.Error(), "changed since Pantheon wrote it") {
		t.Fatalf("expected revert to refuse clobbering external edit, got %v", err)
	}
	// Restore Pantheon's post-write bytes and verify revert now restores exact pre-edit bytes.
	if err := os.WriteFile(filePath, []byte("line1\nline2-updated\nline3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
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
	br.SetGuardMode("prompt")

	// Non-allowlisted command in explicit guard_mode="prompt" pauses on inline approval event.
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

func TestLocalExecIntentGuardAutoAllowsAndHardBlocksWithoutPopups(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	br := NewLocalBridgeClient("http://127.0.0.1:1", "", root, config.DefaultLocalAutoAllowCommands())
	// Default guard_mode must be "intent" (zero y/n popups).

	// 1. Compound read-only command auto-allows immediately without any approval event.
	roResp := br.HandleCall(context.Background(), codemode.LocalToolRequest{
		CallID: "intent-1",
		Method: "exec",
		Args:   map[string]any{"cmd": "which sh; ls -la"},
	})
	if !roResp.OK {
		t.Fatalf("expected compound read-only command to auto-allow in intent mode, got err: %s", roResp.Error)
	}

	// 2. Scoped workspace mutation inside pinned dir auto-allows immediately.
	mutResp := br.HandleCall(context.Background(), codemode.LocalToolRequest{
		CallID: "intent-2",
		Method: "exec",
		Args:   map[string]any{"cmd": "touch intent_ok.txt"},
	})
	if !mutResp.OK {
		t.Fatalf("expected scoped workspace mutation to auto-allow in intent mode, got err: %s", mutResp.Error)
	}

	// 3. Hard-denied catastrophic and destructive commands are hard-blocked with zero y/n popup and emit BlockedNotice.
	for _, badCmd := range []string{
		"rm -rf /",
		"git reset --hard HEAD~1",
		"cat ~/.ssh/id_rsa",
		"kubectl delete pvc data-0",
	} {
		resp := br.HandleCall(context.Background(), codemode.LocalToolRequest{
			CallID: "intent-bad",
			Method: "exec",
			Args:   map[string]any{"cmd": badCmd},
		})
		if resp.OK || !strings.Contains(resp.Error, "Blocked by safety guard") {
			t.Fatalf("expected %q to be hard-blocked, got ok=%v err=%q", badCmd, resp.OK, resp.Error)
		}
		select {
		case ev := <-br.Events:
			if ev.Approval != nil {
				t.Fatalf("intent mode must NEVER emit y/n approval popup for %q", badCmd)
			}
			if ev.BlockedNotice == "" {
				t.Fatalf("expected BlockedNotice for %q, got %+v", badCmd, ev)
			}
		case <-time.After(time.Second):
			t.Fatalf("expected BlockedNotice event for %q", badCmd)
		}
	}

	// 4. Write outside pinned workspace is hard-blocked in intent mode (no y/n popup).
	outWrite := br.HandleCall(context.Background(), codemode.LocalToolRequest{
		CallID: "intent-out-write",
		Method: "writeFile",
		Args:   map[string]any{"path": filepath.Join(outside, "escape.txt"), "content": "nope"},
	})
	if outWrite.OK || !strings.Contains(outWrite.Error, "outside the pinned workspace") {
		t.Fatalf("expected outside write blocked in intent mode, got ok=%v err=%q", outWrite.OK, outWrite.Error)
	}
}

func TestRunLocalShellCommandPTYNativeTTY(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Verify stdin is a genuine terminal (isatty(0) == true) inside RunLocalShellCommand on Unix,
	// matching why eza / fish aliases produce full output instead of 0 bytes!
	res, err := RunLocalShellCommandWithShell(ctx, `if [ -t 0 ]; then echo PTY_TTY_OK; else echo NOT_A_TTY; fi`, t.TempDir(), "/bin/sh")
	if err != nil {
		t.Fatalf("RunLocalShellCommandWithShell failed: %v (output=%q)", err, res.Combined)
	}
	if !strings.Contains(res.Combined, "PTY_TTY_OK") {
		t.Fatalf("expected PTY_TTY_OK inside pseudo-terminal, got %q", res.Combined)
	}
	if strings.Contains(res.Combined, "\r") {
		t.Fatalf("expected normalized LF output with zero CR bytes, got %q", res.Combined)
	}
}
