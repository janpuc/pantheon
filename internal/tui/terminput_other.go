//go:build !darwin && !linux

package tui

func terminalInputReady(uintptr) bool { return false }
