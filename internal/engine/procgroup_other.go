//go:build !unix

package engine

import "os/exec"

func configureSubprocessGroup(_ *exec.Cmd) {}

func killSubprocessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
