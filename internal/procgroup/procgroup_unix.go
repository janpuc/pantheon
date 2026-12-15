//go:build unix

package procgroup

import (
	"os/exec"
	"syscall"
	"time"
)

// Configure places cmd into its own process group so Kill terminates the full tree.
func Configure(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// ConfigureAutoCancel configures a dedicated process group and wires cmd.Cancel to terminate it.
func ConfigureAutoCancel(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	Configure(cmd)
	cmd.Cancel = func() error {
		Kill(cmd)
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond
}

// Kill sends SIGKILL to the command's process group (falling back to Process.Kill).
func Kill(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		_ = cmd.Process.Kill()
	}
}
