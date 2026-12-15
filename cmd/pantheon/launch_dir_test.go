package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveLaunchDirClusterFirstDefaultAndOptIn(t *testing.T) {
	// 1. Plain pantheon (no --dir, no matching [project_dirs]) starts pure Cluster-First ("").
	got, err := resolveLaunchDir("", "", nil)
	if err != nil {
		t.Fatalf("resolveLaunchDir empty: %v", err)
	}
	if got != "" {
		t.Fatalf("expected pure cluster mode (empty pinnedDir) by default, got %q", got)
	}

	// 2. Explicit --dir "." opts in and resolves to absolute cwd.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	gotDot, err := resolveLaunchDir(".", "", nil)
	if err != nil {
		t.Fatalf("resolveLaunchDir(.): %v", err)
	}
	if gotDot != absCwd {
		t.Fatalf("resolveLaunchDir('.') = %q, want %q", gotDot, absCwd)
	}

	// 3. Explicit [project_dirs] entry for mounted project opts in cleanly.
	tmpDir := t.TempDir()
	gotProj, err := resolveLaunchDir("", "myproj", map[string]string{"myproj": tmpDir})
	if err != nil {
		t.Fatalf("resolveLaunchDir(myproj): %v", err)
	}
	if gotProj != tmpDir {
		t.Fatalf("resolveLaunchDir(myproj) = %q, want %q", gotProj, tmpDir)
	}

	// 4. Project with no [project_dirs] match stays pure cluster mode ("").
	gotUnmapped, err := resolveLaunchDir("", "otherproj", map[string]string{"myproj": tmpDir})
	if err != nil {
		t.Fatalf("resolveLaunchDir(otherproj): %v", err)
	}
	if gotUnmapped != "" {
		t.Fatalf("expected unmapped project to stay pure cluster mode, got %q", gotUnmapped)
	}
}
