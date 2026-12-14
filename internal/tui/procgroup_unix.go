//go:build unix

package tui

import (
	"os/exec"
	"syscall"
	"time"
)

// configureCmdProcessGroup places the child shell into its own process group so cancelling ctx
// terminates the entire process tree cleanly without leaving orphan background processes.
func configureCmdProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond
}
