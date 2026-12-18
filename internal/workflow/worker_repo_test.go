package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/runtime"
)

func TestInstallForgeTreeLinksWarmWebNodeModulesAndExcludesIt(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "state.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	m := NewManager(Manager{
		Forge:   forge.NewManager(store, filepath.Join(dir, "repos"), "", nil),
		Runtime: &runtime.LocalRuntime{},
	})
	ch, err := m.Forge.SyncChange(ctx, &brain.ForgeChange{
		SpaceID: "web-space", Title: "Add web package", Status: brain.ForgeStatusReady,
		Files: map[string]string{"web/package.json": "{\"scripts\":{\"build\":\"vite build\"}}\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	landed, err := m.Forge.LandChange(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if warmWebNodeModulesPath != "/opt/web/node_modules" {
		t.Fatalf("warm web node_modules path = %q", warmWebNodeModulesPath)
	}
	warm := t.TempDir()
	if err := os.WriteFile(filepath.Join(warm, "marker.txt"), []byte("warm"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldWarm := warmWebNodeModulesPath
	warmWebNodeModulesPath = warm
	t.Cleanup(func() { warmWebNodeModulesPath = oldWarm })

	root := filepath.Join(dir, "sandbox")
	if err := os.MkdirAll(root, 0o750); err != nil {
		t.Fatal(err)
	}
	h := runtime.SandboxHandle{ID: "web-test", WorkDir: root, Driver: "local"}
	if err := m.installForgeTree(ctx, h, "web-space", landed.Change.CommitID); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "web", "node_modules")
	target, err := os.Readlink(link)
	if err != nil || target != warm {
		t.Fatalf("web node_modules link = %q, err=%v, want %q", target, err, warm)
	}
	if _, err := os.Stat(filepath.Join(link, "marker.txt")); err != nil {
		t.Fatalf("warm dependency is not reachable through the link: %v", err)
	}

	if err := os.MkdirAll(filepath.Join(root, ".git", "info"), 0o750); err != nil {
		t.Fatal(err)
	}
	m.prepareWarmWebDeps(ctx, h)
	exclude, err := os.ReadFile(filepath.Join(root, ".git", "info", "exclude"))
	if err != nil || !strings.Contains(string(exclude), "web/node_modules") {
		t.Fatalf("git exclude = %q, err=%v", exclude, err)
	}
	if !isWarmWebDepsPath("web/node_modules") || !isWarmWebDepsPath("./web/node_modules/pkg/index.js") || isWarmWebDepsPath("web/src/App.tsx") {
		t.Fatalf("warm dependency path matching is incorrect")
	}
}
