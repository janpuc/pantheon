package main

import (
	"os"
	"path/filepath"
	"testing"
)

// "here" is always the folder the pane runs in, and access starts off. Only --local or --dir
// start with it on.
func TestResolveLaunchDirHereIsTheFolderAndAccessStartsOff(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	absCwd, err := filepath.Abs(cwd)
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	got, on, err := resolveLaunchDir(false, "")
	if err != nil || got != absCwd || on {
		t.Fatalf("plain launch: dir=%q on=%v err=%v, want %q off", got, on, err, absCwd)
	}
	got, on, err = resolveLaunchDir(true, "")
	if err != nil || got != absCwd || !on {
		t.Fatalf("--local: dir=%q on=%v err=%v, want %q on", got, on, err, absCwd)
	}
	tmpDir := t.TempDir()
	got, on, err = resolveLaunchDir(false, tmpDir)
	if err != nil || got != tmpDir || !on {
		t.Fatalf("--dir: dir=%q on=%v err=%v, want %q on", got, on, err, tmpDir)
	}
}
