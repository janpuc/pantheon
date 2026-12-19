package tui

import (
	"os"
	"testing"
)

// Tests never write to the real revert journal.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "pantheon-revert-test-*")
	if err != nil {
		panic(err)
	}
	os.Setenv("PANTHEON_REVERT_DIR", dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
