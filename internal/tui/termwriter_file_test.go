package tui

import (
	"bytes"
	"os"
	"testing"

	"github.com/charmbracelet/x/term"
)

// Bubble Tea only reads the window size from an output that is a term.File.
var _ term.File = (*TerminalWriter)(nil)

func TestTerminalWriterExposesTheWrappedDescriptor(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := NewTerminalWriter(f, nil).Fd(); got != f.Fd() {
		t.Fatalf("Fd = %d, want %d", got, f.Fd())
	}
	plain := NewTerminalWriter(&bytes.Buffer{}, nil)
	if term.IsTerminal(plain.Fd()) {
		t.Fatal("a buffer must not look like a terminal")
	}
	if err := plain.Close(); err != nil {
		t.Fatal(err)
	}
}
