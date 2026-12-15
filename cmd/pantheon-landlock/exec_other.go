//go:build !linux

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
)

func execTarget(binPath string, cmdArgs []string) int {
	cmd := exec.Command(binPath, cmdArgs[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "pantheon-landlock: run %q: %v\n", binPath, err)
		return 126
	}
	return 0
}
