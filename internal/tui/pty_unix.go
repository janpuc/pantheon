//go:build unix

package tui

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
)

var (
	ptyOSCRe  = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	ptyCSIRe  = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ptyEscRe  = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

// cleanPTYOutput normalizes PTY CR/LF line endings and strips ANSI/OSC escape sequences
// so captured command output renders crisply in Stream and tool traces.
func cleanPTYOutput(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "")
	s = ptyOSCRe.ReplaceAllString(s, "")
	s = ptyCSIRe.ReplaceAllString(s, "")
	s = ptyEscRe.ReplaceAllString(s, "")
	return s
}

func buildLocalShellEnv() []string {
	env := os.Environ()
	env = append(env,
		"PAGER=cat",
		"GIT_PAGER=cat",
		"NO_COLOR=1",
		"TERM=dumb",
		"PANTHEON_NONINTERACTIVE=1",
	)
	return env
}

// runLocalShellPTY executes cmdStr using shellBin -c inside a lightweight pseudo-terminal so
// TTY-sensitive commands (such as eza, fish aliases, bat, or ls) behave natively instead of
// outputting 0 bytes on /dev/null stdin. Returns usedPTY=false if PTY allocation fails so the
// caller can fall back cleanly to standard pipes.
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
				// pty.StartWithSize starts the child in its own session/process group (Setsid=true).
				if kerr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); kerr != nil && kerr != syscall.ESRCH {
					_ = cmd.Process.Kill()
				}
			}
			_ = ptmx.Close()
		case <-doneCh:
		}
	}()

	var outBuf cappedBuffer
	outBuf.limit = localMaxCmdOutput
	buf := make([]byte, 4096)
	for {
		n, rerr := ptmx.Read(buf)
		if n > 0 {
			_, _ = outBuf.Write(buf[:n])
		}
		if rerr != nil {
			// On Linux, reading from PTY master after slave closes returns EIO, which is normal EOF.
			if errors.Is(rerr, io.EOF) || errors.Is(rerr, syscall.EIO) || errors.Is(rerr, os.ErrClosed) {
				break
			}
			break
		}
	}

	waitErr := cmd.Wait()
	close(doneCh)
	dur := time.Since(start).Milliseconds()

	exitCode := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
		}
	}
	if ctx.Err() != nil && waitErr == nil {
		waitErr = ctx.Err()
		if exitCode == 0 {
			exitCode = 1
		}
	}

	cleaned := cleanPTYOutput(outBuf.buf.String())
	truncated := outBuf.truncated
	if len(cleaned) > localMaxCmdOutput {
		cleaned = cleaned[:localMaxCmdOutput]
		truncated = true
	}

	return LocalShellResult{
		Command:    cmdStr,
		Cwd:        cwd,
		Stdout:     cleaned,
		Stderr:     "",
		Combined:   cleaned,
		ExitCode:   exitCode,
		DurationMs: dur,
		Truncated:  truncated,
	}, true, waitErr
}
