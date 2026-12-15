//go:build linux

package main

import (
	"fmt"
	"os"
	"syscall"
)

func execTarget(binPath string, cmdArgs []string) int {
	if err := syscall.Exec(binPath, cmdArgs, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "pantheon-landlock: exec %q: %v\n", binPath, err)
		return 126
	}
	return 0
}
