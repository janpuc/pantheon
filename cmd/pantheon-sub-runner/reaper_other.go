//go:build !linux

package main

import "context"

func startPID1ZombieReaper(_ context.Context) {}
