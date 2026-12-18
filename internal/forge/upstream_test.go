package forge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestPinWorkerBaseSyncsExternalUpstreamCommitsAndIndexesSymbols(t *testing.T) {
	ctx := context.Background()
	m, store := newTestForge(t)
	const space = "pantheon"
	const upstreamURL = "https://github.com/example/pantheon.git"
	if err := store.UpsertProject(ctx, &brain.Project{ID: space, RepoURL: upstreamURL, DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := runGit(ctx, dir, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	git(work, "init", "--initial-branch=main")
	writeSource := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, "main.go"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		git(work, "add", "main.go")
		git(work, "commit", "-m", "Update main")
	}
	writeSource("package main\n\nfunc UpstreamV1() {}\n")
	upstream := filepath.Join(t.TempDir(), "upstream.git")
	git("", "clone", "--bare", work, upstream)
	m.MirrorEndpoint = func(context.Context, string) (string, error) { return upstream, nil }

	first := git(work, "rev-parse", "HEAD")
	pinned, seed, err := m.PinWorkerBase(ctx, space, "", "", "")
	if err != nil || seed || pinned != first {
		t.Fatalf("first sync pinned=%q seed=%v err=%v, want %q", pinned, seed, err, first)
	}
	if head, err := m.HeadCommit(ctx, space); err != nil || head != first {
		t.Fatalf("Forge main = %q, err=%v, want %q", head, err, first)
	}
	syms, err := store.SearchSpaceSymbols(ctx, space, "UpstreamV1", 10)
	if err != nil || len(syms) == 0 {
		t.Fatalf("first upstream sync did not index symbols: %+v %v", syms, err)
	}

	writeSource("package main\n\nfunc UpstreamV1() {}\n\nfunc UpstreamV2() {}\n")
	second := git(work, "rev-parse", "HEAD")
	git(work, "push", upstream, "HEAD:refs/heads/main")
	pinned, seed, err = m.PinWorkerBase(ctx, space, "", "", "")
	if err != nil || seed || pinned != second {
		t.Fatalf("second sync pinned=%q seed=%v err=%v, want %q", pinned, seed, err, second)
	}
	if head, err := m.HeadCommit(ctx, space); err != nil || head != second {
		t.Fatalf("Forge main = %q, err=%v, want %q", head, err, second)
	}
	syms, err = store.SearchSpaceSymbols(ctx, space, "UpstreamV2", 10)
	if err != nil || len(syms) == 0 {
		t.Fatalf("external upstream commit did not refresh symbols: %+v %v", syms, err)
	}
}

func TestPinWorkerBaseFallsBackToLocalMainWhenUpstreamFails(t *testing.T) {
	ctx := context.Background()
	m, store := newTestForge(t)
	const space = "offline-space"
	if _, err := m.EnsureRepo(ctx, space); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertProject(ctx, &brain.Project{ID: space, RepoURL: "https://github.com/example/offline.git", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	m.MirrorEndpoint = func(context.Context, string) (string, error) {
		return "", os.ErrNotExist
	}
	head, err := m.HeadCommit(ctx, space)
	if err != nil {
		t.Fatal(err)
	}
	pinned, seed, err := m.PinWorkerBase(ctx, space, "", "", "")
	if err != nil || !seed || pinned != head {
		t.Fatalf("offline fallback pinned=%q seed=%v err=%v, want local %q", pinned, seed, err, head)
	}
}
