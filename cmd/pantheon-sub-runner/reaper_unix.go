//go:build linux

package main

import (
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// startPID1ZombieReaper reaps orphaned reparented zombie children when pantheon-sub-runner runs as PID 1.
// To avoid racing Go's own exec.Cmd.Wait() on direct children, a PID is only reaped after it has been
// observed in zombie ('Z') state with PPID == 1 across a brief grace window.
func startPID1ZombieReaper(ctx context.Context) {
	if os.Getpid() != 1 {
		return
	}
	ch := make(chan os.Signal, 16)
	signal.Notify(ch, syscall.SIGCHLD)
	go func() {
		defer signal.Stop(ch)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		seenZombieAt := make(map[int]time.Time)
		reap := func() {
			now := time.Now()
			current := findPID1Zombies()
			for pid := range seenZombieAt {
				if !current[pid] {
					delete(seenZombieAt, pid)
				}
			}
			for pid := range current {
				firstSeen, ok := seenZombieAt[pid]
				if !ok {
					seenZombieAt[pid] = now
					continue
				}
				if now.Sub(firstSeen) >= 500*time.Millisecond {
					var ws syscall.WaitStatus
					if _, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil); err == nil {
						delete(seenZombieAt, pid)
					}
				}
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case <-ch:
				reap()
				// Schedule a follow-up check after the 500ms grace window so freshly reparented orphans are reaped promptly.
				time.AfterFunc(600*time.Millisecond, func() {
					select {
					case ch <- syscall.SIGCHLD:
					default:
					}
				})
			case <-ticker.C:
				reap()
			}
		}
	}()
}

func findPID1Zombies() map[int]bool {
	out := make(map[int]bool)
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	myPID := os.Getpid()
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 1 || pid == myPID {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", ent.Name(), "stat"))
		if err != nil {
			continue
		}
		// Format: "<pid> (<comm>) <state> <ppid>" and more fields. Find the last ")" because comm may contain spaces or parens.
		s := string(raw)
		rparen := strings.LastIndexByte(s, ')')
		if rparen < 0 || rparen+2 >= len(s) {
			continue
		}
		fields := strings.Fields(s[rparen+2:])
		if len(fields) < 2 {
			continue
		}
		if fields[0] != "Z" {
			continue
		}
		ppid, err := strconv.Atoi(fields[1])
		if err == nil && ppid == myPID {
			out[pid] = true
		}
	}
	return out
}
