//go:build unix

package tui

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
)

var (
	ptyOSCRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	ptyCSIRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ptyEscRe = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

func cleanPTYOutput(raw string) string {
	s := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "")
	return ptyEscRe.ReplaceAllString(ptyCSIRe.ReplaceAllString(ptyOSCRe.ReplaceAllString(s, ""), ""), "")
}

func buildLocalShellEnv() []string {
	return append(os.Environ(), "PAGER=cat", "GIT_PAGER=cat", "NO_COLOR=1", "TERM=dumb", "PANTHEON_NONINTERACTIVE=1")
}

func runLocalShellPTY(ctx context.Context, shellBin, cmdStr, cwd string) (LocalShellResult, bool, error) {
	start := time.Now()
	cmd := exec.Command(shellBin, "-c", cmdStr)
	if strings.TrimSpace(cwd) != "" {
		cmd.Dir = cwd
	}
	cmd.Env = buildLocalShellEnv()
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 40, Cols: 160})
	if err != nil {
		return LocalShellResult{}, false, err
	}
	defer func() { _ = ptmx.Close() }()

	doneCh := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			if cmd.Process != nil {
				if kerr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); kerr != nil && kerr != syscall.ESRCH {
					_ = cmd.Process.Kill()
				}
			}
			_ = ptmx.Close()
		case <-doneCh:
		}
	}()

	outBuf, buf := cappedBuffer{limit: localMaxCmdOutput}, make([]byte, 4096)
	for {
		n, rerr := ptmx.Read(buf)
		if n > 0 {
			_, _ = outBuf.Write(buf[:n])
		}
		if rerr != nil {
			break
		}
	}

	waitErr := cmd.Wait()
	close(doneCh)
	exitCode := exitCodeFromErr(waitErr)
	if ctx.Err() != nil && waitErr == nil {
		waitErr = ctx.Err()
		if exitCode == 0 {
			exitCode = 1
		}
	}
	cleaned, capTrunc := capString(cleanPTYOutput(outBuf.buf.String()), localMaxCmdOutput)
	return LocalShellResult{cmdStr, cwd, cleaned, "", cleaned, exitCode, time.Since(start).Milliseconds(), outBuf.truncated || capTrunc}, true, waitErr
}
