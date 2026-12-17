package main

import (
	"bytes"
	"slices"
	"testing"
)

func TestParseCLI(t *testing.T) {
	t.Run("defaults_plus_extra_paths", func(t *testing.T) {
		var stderr bytes.Buffer
		policy, cmdArgs, err := parseCLI([]string{
			"--ro", "/custom/ro",
			"--rw", "/custom/rw",
			"--strict",
			"--",
			"/bin/echo", "-n", "hi",
		}, &stderr)
		if err != nil {
			t.Fatalf("parseCLI error: %v", err)
		}
		if !policy.Strict {
			t.Errorf("policy.Strict = false, want true")
		}
		if !slices.Contains(policy.ReadOnlyPaths, "/usr") || !slices.Contains(policy.ReadOnlyPaths, "/custom/ro") {
			t.Errorf("ReadOnlyPaths = %v, want /usr and /custom/ro", policy.ReadOnlyPaths)
		}
		if !slices.Contains(policy.ReadWritePaths, "/workspace") || !slices.Contains(policy.ReadWritePaths, "/custom/rw") {
			t.Errorf("ReadWritePaths = %v, want /workspace and /custom/rw", policy.ReadWritePaths)
		}
		wantCmd := []string{"/bin/echo", "-n", "hi"}
		if !slices.Equal(cmdArgs, wantCmd) {
			t.Errorf("cmdArgs = %v, want %v", cmdArgs, wantCmd)
		}
	})

	t.Run("strict_defaults_on", func(t *testing.T) {
		var stderr bytes.Buffer
		policy, cmdArgs, err := parseCLI([]string{"--", "true"}, &stderr)
		if err != nil {
			t.Fatalf("parseCLI error: %v", err)
		}
		if !policy.Strict {
			t.Errorf("policy.Strict = false, want true by default")
		}
		if !slices.Equal(cmdArgs, []string{"true"}) {
			t.Errorf("cmdArgs = %v, want [true]", cmdArgs)
		}
	})

	t.Run("no_defaults", func(t *testing.T) {
		var stderr bytes.Buffer
		policy, cmdArgs, err := parseCLI([]string{
			"--no-defaults",
			"--ro", "/only-ro",
			"--rw", "/only-rw",
			"--",
			"sh", "-c", "true",
		}, &stderr)
		if err != nil {
			t.Fatalf("parseCLI error: %v", err)
		}
		if !slices.Equal(policy.ReadOnlyPaths, []string{"/only-ro"}) {
			t.Errorf("ReadOnlyPaths = %v, want [/only-ro]", policy.ReadOnlyPaths)
		}
		if !slices.Equal(policy.ReadWritePaths, []string{"/only-rw"}) {
			t.Errorf("ReadWritePaths = %v, want [/only-rw]", policy.ReadWritePaths)
		}
		if !slices.Equal(cmdArgs, []string{"sh", "-c", "true"}) {
			t.Errorf("cmdArgs = %v, want [sh -c true]", cmdArgs)
		}
	})

	t.Run("missing_command", func(t *testing.T) {
		var stderr bytes.Buffer
		if _, _, err := parseCLI([]string{"--strict"}, &stderr); err == nil {
			t.Fatalf("expected error for missing command")
		}
	})
}
