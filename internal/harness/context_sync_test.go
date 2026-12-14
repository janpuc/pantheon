package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/runtime"
)

func TestExtractWorkspaceContextAndBrainSync(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	rt := &runtime.LocalRuntime{BaseDir: base}
	h, err := rt.Create(ctx, runtime.SandboxSpec{RunID: "sync-test"})
	if err != nil {
		t.Fatalf("create local sandbox: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.WorkDir, "AGENTS.md"), []byte("# Repo Rules\nAlways run go test.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h.WorkDir, ".agents", "skills", "deploy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.WorkDir, ".agents", "skills", "deploy", "SKILL.md"), []byte("Deploy safely with helm.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wc := ExtractWorkspaceContext(ctx, rt, h)
	if !strings.Contains(wc.Rules, "Always run go test.") || wc.RulesHash == "" {
		t.Fatalf("missing AGENTS.md rules or hash: %+v", wc)
	}
	if wc.Skills["deploy"] != "Deploy safely with helm." {
		t.Fatalf("missing .agents/skills/deploy/SKILL.md: %+v", wc.Skills)
	}
	if !strings.Contains(wc.SkillIndex(), "deploy") {
		t.Fatalf("unexpected skill index: %q", wc.SkillIndex())
	}

	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := brain.NewEngine(store, "", "")
	SyncToBrain(ctx, eng, "demo", wc)

	if got, _ := store.GetMeta(ctx, "skill:demo:deploy"); got != "Deploy safely with helm." {
		t.Fatalf("expected skill cached in meta, got %q", got)
	}
	if gotHash, _ := store.GetMeta(ctx, "repo_rules_hash:demo"); gotHash != wc.RulesHash {
		t.Fatalf("expected rules hash %q in meta, got %q", wc.RulesHash, gotHash)
	}
}
