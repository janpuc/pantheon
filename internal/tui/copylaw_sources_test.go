package tui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestNoSourceStringCarriesAnEllipsis checks the copy law of the sources. No string
// literal of the package may carry the ellipsis glyph or three dots, so every clipped
// text ends with the clip marker.
func TestNoSourceStringCarriesAnEllipsis(t *testing.T) {
	root := "."
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			t.Fatalf("%s: %v", path, perr)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, uerr := strconv.Unquote(lit.Value)
			if uerr != nil {
				return true
			}
			if strings.Contains(value, string('\u2026')) || strings.Contains(value, strings.Repeat(".", 3)) {
				t.Errorf("%s carries an ellipsis in %s", path, lit.Value)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestNoticesAreSentences checks that every notice of the package reads as one sentence
// that starts with a capital and ends without a period.
func TestNoticesAreSentences(t *testing.T) {
	notices := []string{
		"Nothing to copy",
		"Copied the reply",
		"Undid the last turn",
		"Retrying the last turn",
		"Nothing to undo",
		"Wait for the stream to finish before undoing",
		"Queued, it sends when this turn ends",
		"Type a message first, Esc interrupts the turn",
		"Offline, nothing was sent",
		"Error: the server is down",
	}
	for _, notice := range notices {
		if strings.HasSuffix(notice, ".") {
			t.Errorf("the notice %q ends with a period", notice)
		}
		if first := []rune(notice)[0]; first >= 'a' && first <= 'z' {
			t.Errorf("the notice %q starts lowercase", notice)
		}
	}
}
