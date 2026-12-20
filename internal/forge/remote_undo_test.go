//go:build e2e

package forge

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestUndoChangeOnAMirrorPushesRevertWithoutForce(t *testing.T) {
	m, store := newTestForge(t)
	ctx := t.Context()
	const space = "mirror"
	if err := store.UpsertProject(ctx, &brain.Project{ID: space, RepoURL: "https://github.com/example/space.git", Delivery: brain.DeliveryPublish}); err != nil {
		t.Fatal(err)
	}
	repo, err := m.EnsureRepo(ctx, space)
	if err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := runGit(ctx, dir, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	git("", "clone", "--bare", repo, remote)
	m.MirrorEndpoint = func(context.Context, string) (string, error) { return remote, nil }
	land := func(path string) *LandResult {
		t.Helper()
		ch, err := m.SyncChange(ctx, &brain.ForgeChange{SpaceID: space, Title: path, Status: brain.ForgeStatusReady, Files: map[string]string{path: "content\n"}})
		if err != nil {
			t.Fatal(err)
		}
		res, err := m.LandChange(ctx, ch.ID)
		if err != nil || !res.Mirrored {
			t.Fatalf("mirror land: %+v %v", res, err)
		}
		return res
	}
	first := land("first.txt")
	second := land("later.txt")
	if ch, err := m.UndoChange(ctx, first.Change.ID); err != nil || ch.Status != brain.ForgeStatusReady {
		t.Fatalf("undo: %+v %v", ch, err)
	}
	if parent := git("", "--git-dir", remote, "rev-parse", "refs/heads/main^"); parent != second.Change.PostLandOpID {
		t.Fatalf("revert did not preserve later history: parent %s", parent)
	}
	if files := git("", "--git-dir", remote, "ls-tree", "--name-only", "refs/heads/main"); strings.Contains(files, "first.txt") || !strings.Contains(files, "later.txt") {
		t.Fatalf("wrong reverted tree: %s", files)
	}
	other := filepath.Join(t.TempDir(), "other")
	git("", "clone", "--branch", "main", remote, other)
	git(other, "commit", "--allow-empty", "-m", "Remote writer")
	git(other, "push", "origin", "HEAD:refs/heads/main")
	public := git(other, "rev-parse", "HEAD")
	if _, err := m.UndoChange(ctx, second.Change.ID); err == nil {
		t.Fatal("undo overwrote an independent public commit")
	}
	if got := git("", "--git-dir", remote, "rev-parse", "refs/heads/main"); got != public {
		t.Fatalf("remote branch was rewritten: %s != %s", got, public)
	}
}
