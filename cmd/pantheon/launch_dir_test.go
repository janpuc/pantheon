package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveLaunchDirPureRemoteFirstAndSessionOptIn(t *testing.T) {
	// 1. Plain pantheon (no --local, no --dir) starts pure remote-first ("").
	got, err := resolveLaunchDir(false, "")
	if err != nil {
		t.Fatalf("resolveLaunchDir empty: %v", err)
	}
	if got != "" {
		t.Fatalf("expected pure remote mode (empty pinnedDir) by default, got %q", got)
	}

	// 2. Explicit --local opts in to os.Getwd() for this session only.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	gotLocal, err := resolveLaunchDir(true, "")
	if err != nil {
		t.Fatalf("resolveLaunchDir(--local): %v", err)
	}
	if gotLocal != absCwd {
		t.Fatalf("resolveLaunchDir(--local) = %q, want %q", gotLocal, absCwd)
	}

	// 3. Explicit --dir <path> opts in to a specific directory for this session only.
	tmpDir := t.TempDir()
	gotDir, err := resolveLaunchDir(false, tmpDir)
	if err != nil {
		t.Fatalf("resolveLaunchDir(--dir): %v", err)
	}
	if gotDir != tmpDir {
		t.Fatalf("resolveLaunchDir(--dir) = %q, want %q", gotDir, tmpDir)
	}
}
