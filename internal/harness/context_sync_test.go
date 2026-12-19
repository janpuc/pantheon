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

func TestSkillGuideListsDescriptionsAndPaths(t *testing.T) {
	raw := "===SKILL:/opt/pantheon/skills/design-taste-frontend===\n---\nname: design-taste-frontend\ndescription: >-\n  Design or critique websites\n  and dashboards.\nhooks: {}\n---\n# Body\n" +
		"===SKILL:.agents/skills/deploy===\n---\ndescription: \"Deploy safely\"\n---\n" +
		"===SKILL:/opt/pantheon/skills/deploy===\n---\ndescription: baked copy\n---\n"
	wc := ParseWorkspaceExtract(raw)
	guide := wc.SkillGuide()
	for _, want := range []string{
		"- deploy: Deploy safely (.agents/skills/deploy/SKILL.md)",
		"- design-taste-frontend: Design or critique websites and dashboards. (/opt/pantheon/skills/design-taste-frontend/SKILL.md)",
	} {
		if !strings.Contains(guide, want) {
			t.Fatalf("guide misses %q:\n%s", want, guide)
		}
	}
	if strings.Contains(guide, "baked copy") {
		t.Fatalf("a repository skill must shadow the baked one:\n%s", guide)
	}
	if (WorkspaceContext{}).SkillGuide() != "" {
		t.Fatal("empty context must give an empty guide")
	}
}
