//go:build !unix

package procgroup

import "os/exec"

// Configure is a no-op on non-Unix platforms.
func Configure(_ *exec.Cmd) {}

// ConfigureAutoCancel is a no-op on non-Unix platforms.
func ConfigureAutoCancel(_ *exec.Cmd) {}

// Kill terminates the direct child process on non-Unix platforms.
func Kill(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
