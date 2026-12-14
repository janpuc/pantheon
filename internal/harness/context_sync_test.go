package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/runtime"
)

func TestExtractWorkspaceInstructions(t *testing.T) {
	base := t.TempDir()
	rt := &runtime.LocalRuntime{BaseDir: base}
	h, err := rt.Create(context.Background(), runtime.SandboxSpec{RunID: "sync-test"})
	if err != nil {
		t.Fatalf("create local sandbox: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.WorkDir, "AGENTS.md"), []byte("# Repo Rules\nAlways run go test.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h.WorkDir, "skills", "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.WorkDir, "skills", "deploy", "SKILL.md"), []byte("Deploy safely with helm.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := ExtractWorkspaceInstructions(context.Background(), rt, h)
	if !strings.Contains(got, "===FILE:AGENTS.md===") || !strings.Contains(got, "Always run go test.") {
		t.Fatalf("missing AGENTS.md content: %q", got)
	}
	if !strings.Contains(got, "===FILE:skills/deploy/SKILL.md===") || !strings.Contains(got, "Deploy safely with helm.") {
		t.Fatalf("missing SKILL.md content: %q", got)
	}
}
