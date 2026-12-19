package workflow

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/runtime"
)

func TestCheckedRulesVerdictRunsInTheSandbox(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "store.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	rt := &runtime.LocalRuntime{BaseDir: filepath.Join(dir, "sandboxes")}
	h, err := rt.Create(ctx, runtime.SandboxSpec{RunID: "rules"})
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{Brain: brain.NewEngine(store, "", ""), Runtime: rt}
	write := func(name, content string) {
		t.Helper()
		full := filepath.Join(h.WorkDir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
		cmd.Dir = h.WorkDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write("README.md", "# Old\n")
	write("old.md", "Old text\n")
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "base")

	if v, ran := m.checkedRulesVerdict(ctx, "space", h, []string{"README.md"}); ran {
		t.Fatalf("no rules must not produce a verdict: %+v", v)
	}
	rule := &brain.CheckedRule{
		Title: "Plain punctuation", Kind: brain.CheckedRuleRegexForbid,
		Spec: json.RawMessage(`{"pattern":"[–—]","paths":["*.md","**/*.md"],"message":"Use a comma or a period instead of a dash"}`),
	}
	if err := store.CreateCheckedRule(ctx, rule); err != nil {
		t.Fatal(err)
	}

	write("README.md", "# Todos\n\nA tiny app — with a dash.\n")
	write("docs/it's.md", "Fine\n")
	if err := os.Remove(filepath.Join(h.WorkDir, "old.md")); err != nil {
		t.Fatal(err)
	}
	paths := m.sandboxChangedPaths(ctx, h, "")
	for _, want := range []string{"README.md", "old.md", "docs/it's.md"} {
		if !strings.Contains(strings.Join(paths, "\n"), want) {
			t.Fatalf("changed paths %v miss %s", paths, want)
		}
	}
	v, ran := m.checkedRulesVerdict(ctx, "space", h, paths)
	if !ran || v.Passed || v.ExitCode != 1 || v.Name != checkedRuleSensor {
		t.Fatalf("dash must fail the rule: %+v", v)
	}
	if !strings.Contains(v.Output, "Use a comma or a period instead of a dash (README.md line 3: A tiny app — with a dash.)") {
		t.Fatalf("failure must name the file and line: %q", v.Output)
	}

	write("README.md", "# Todos\n\nA tiny app, with a comma.\n")
	v, ran = m.checkedRulesVerdict(ctx, "space", h, paths)
	if !ran || !v.Passed || v.PassCount == nil || *v.PassCount != 1 {
		t.Fatalf("fixed file must pass: %+v", v)
	}
}
