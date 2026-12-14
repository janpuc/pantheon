//go:build !unix

package tui

import "os/exec"

func configureCmdProcessGroup(_ *exec.Cmd) {}
