package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCodeIntelOutlineAndRefs(t *testing.T) {
	dir := t.TempDir()
	src := `package sample

type TodoStore interface {
	List() []string
}

func CreateTodo(name string) string {
	return name
}
`
	if err := os.WriteFile(filepath.Join(dir, "sample.go"), []byte(src), 0o644); err != nil {
		t.Fatalf("write sample.go: %v", err)
	}
	syms, err := collectSymbols(dir)
	if err != nil {
		t.Fatalf("collectSymbols: %v", err)
	}
	if len(syms) != 2 {
		t.Fatalf("expected 2 symbols (TodoStore + CreateTodo), got %+v", syms)
	}
	refs, err := findRefs(dir, "CreateTodo")
	if err != nil || len(refs) != 1 {
		t.Fatalf("expected 1 ref for CreateTodo, got %+v err=%v", refs, err)
	}
}
