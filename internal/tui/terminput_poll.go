//go:build darwin || linux

package tui

import "golang.org/x/sys/unix"

func terminalInputReady(fd uintptr) bool {
	// A lone Escape is also a key. Only wait briefly for a possible reply prefix.
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, 15)
	return err == nil && n > 0 && fds[0].Revents&unix.POLLIN != 0
}
