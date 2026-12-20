package workflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/runtime"
)

func TestTrackedProductFilesExcludesGitlinkAtFrontierThreshold(t *testing.T) {
	hash := strings.Repeat("a", 40)
	var listing strings.Builder
	for i := range frontierMinProductFiles - 1 {
		fmt.Fprintf(&listing, "100644 blob %s 1\tsrc/file%d.go\x00", hash, i)
	}
	fmt.Fprintf(&listing, "160000 commit %s -\tdeps/submodule\x00", hash)
	m := &Manager{Runtime: &fakeRuntime{}}
	checkout := workerCheckout{}
	m.setWorkerOutline(t.Context(), runtime.SandboxHandle{}, &checkout, forge.ParseTrackedFiles(listing.String()), nil)
	if checkout.TrackedProductFiles != frontierMinProductFiles-1 {
		t.Fatalf("checkout with one gitlink counted %d product files", checkout.TrackedProductFiles)
	}
}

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
	if err := os.MkdirAll(filepath.Join(warm, ".bin"), 0o750); err != nil {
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
	if fi, err := os.Lstat(link); err != nil || !fi.IsDir() {
		t.Fatalf("web node_modules must be a real writable directory: %v %v", fi, err)
	}
	for _, name := range []string{"marker.txt", ".bin"} {
		target, err := os.Readlink(filepath.Join(link, name))
		if err != nil || target != filepath.Join(warm, name) {
			t.Fatalf("entry %s link = %q, err=%v", name, target, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(link, ".vite-temp"), 0o750); err != nil {
		t.Fatalf("tools must be able to write under web/node_modules: %v", err)
	}
	if _, err := os.Stat(filepath.Join(warm, ".vite-temp")); !os.IsNotExist(err) {
		t.Fatalf("a write under web/node_modules reached the warm dir: %v", err)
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

func TestPrepareAgentWorkspaceSeedsFilesAndDeletes(t *testing.T) {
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
		SpaceID: "seed-space", Title: "Add base files", Status: brain.ForgeStatusReady,
		Files: map[string]string{
			"keep.txt":       "old keep\n",
			"nested/old.txt": "old nested\n",
			"drop.txt":       "delete me\n",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	landed, err := m.Forge.LandChange(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Use the pinned agent checkout path so the test covers the Forge pack
	// attach plus the seed step that runs right after it.
	repo := workerCheckout{Commit: landed.Change.CommitID, Existing: true, RepoURL: "forge://seed-space"}
	root := filepath.Join(dir, "sandbox")
	if err := os.MkdirAll(root, 0o750); err != nil {
		t.Fatal(err)
	}
	h := runtime.SandboxHandle{ID: "seed-test", WorkDir: root, Driver: "local"}
	t.Run("seeds files and deletes", func(t *testing.T) {
		in := RunInput{
			ProjectID: "seed-space",
			SeedFiles: map[string]string{
				"keep.txt":                 "new keep\n",
				"deep/new/parent/file.txt": "fresh nested\n",
			},
			SeedDeleted: []string{"drop.txt"},
		}
		if _, err := m.prepareAgentWorkspace(ctx, h, in, repo); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{
			"keep.txt":                 "new keep\n",
			"deep/new/parent/file.txt": "fresh nested\n",
		} {
			got, err := os.ReadFile(filepath.Join(root, name))
			if err != nil || string(got) != want {
				t.Fatalf("seeded %s = %q, err=%v", name, got, err)
			}
		}
		if _, err := os.Stat(filepath.Join(root, "drop.txt")); !os.IsNotExist(err) {
			t.Fatalf("deleted seed file still exists: %v", err)
		}
		status := m.mustGit(ctx, t, h, "status", "--porcelain")
		for _, want := range []string{"keep.txt", "drop.txt", "deep/"} {
			if !strings.Contains(status, want) {
				t.Fatalf("git status missing %s: %q", want, status)
			}
		}
		diff := m.mustGit(ctx, t, h, "diff", "--stat")
		for _, want := range []string{"keep.txt", "drop.txt"} {
			if !strings.Contains(diff, want) {
				t.Fatalf("git diff missing %s: %q", want, diff)
			}
		}
	})
	t.Run("rejects unsafe paths", func(t *testing.T) {
		for _, bad := range []string{"../escape.txt", "/abs/path.txt", ".git/config", "a/../../escape.txt", "", ".", "back\\slash.txt"} {
			if _, err := cleanSeedPath(bad); err == nil {
				t.Fatalf("seed path %q was accepted", bad)
			}
		}
		cases := []RunInput{
			{SeedFiles: map[string]string{"../escape.txt": "nope\n"}},
			{SeedDeleted: []string{"/abs/path.txt"}},
			{SeedFiles: map[string]string{".git/config": "[core]\n"}},
		}
		for _, in := range cases {
			if _, err := m.prepareAgentWorkspace(ctx, h, in, repo); err == nil {
				t.Fatalf("unsafe seed %v was applied", in)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "escape.txt")); !os.IsNotExist(err) {
			t.Fatalf("seed escaped the workspace: %v", err)
		}
	})
}

func (m *Manager) mustGit(ctx context.Context, t *testing.T, h runtime.SandboxHandle, args ...string) string {
	t.Helper()
	cmd := append([]string{"git", "-c", "safe.directory=*"}, args...)
	res, err := m.Runtime.Exec(ctx, h, cmd, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("git %v failed (exit %d): %s %s %v", args, res.ExitCode, res.Stdout, res.Stderr, err)
	}
	return res.Stdout
}
