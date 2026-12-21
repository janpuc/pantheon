package forge

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestGitIdentityResolutionAndLandCommits(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "id.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	mgr := NewManager(store, filepath.Join(tmp, "repos"), "", nil)
	mgr.DefaultIdentity = brain.GitIdentity{
		AuthorName:  "janpuc",
		AuthorEmail: "contact@janpuc.com",
	}

	landAndReadAuthor := func(spaceID string, gi *brain.GitIdentity) (string, string) {
		t.Helper()
		p := &brain.Project{ID: spaceID, Name: spaceID, Delivery: brain.DeliveryAuto}
		p.Manifest.GitIdentity = gi
		if err := store.UpsertProject(ctx, p); err != nil {
			t.Fatalf("UpsertProject(%s): %v", spaceID, err)
		}
		repoPath, err := mgr.EnsureRepo(ctx, spaceID)
		if err != nil {
			t.Fatalf("EnsureRepo: %v", err)
		}
		head, err := mgr.HeadCommit(ctx, spaceID)
		if err != nil {
			t.Fatalf("HeadCommit: %v", err)
		}
		// Seed commit must still be detected as synthetic regardless of custom identity.
		if !isSyntheticSeedCommit(ctx, repoPath, spaceID, head) {
			t.Fatalf("expected seed commit of %s to be recognized as synthetic", spaceID)
		}
		ch := &brain.ForgeChange{
			SpaceID: spaceID,
			Title:   "Add hello.txt",
			Status:  brain.ForgeStatusReady,
			Files:   map[string]string{"hello.txt": "hello\n"},
		}
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatalf("UpsertForgeChange: %v", err)
		}
		res, err := mgr.LandChange(ctx, ch.ID)
		if err != nil {
			t.Fatalf("LandChange(%s): %v", spaceID, err)
		}
		out, err := runGit(ctx, "", nil, "--git-dir", repoPath, "log", "-1", "--format=%an|%ae|%cn|%ce", res.Change.CommitID)
		if err != nil {
			t.Fatalf("git log: %v", err)
		}
		parts := strings.Split(strings.TrimSpace(string(out)), "|")
		if len(parts) != 4 {
			t.Fatalf("unexpected git log format: %q", string(out))
		}
		return parts[0] + " <" + parts[1] + ">", parts[2] + " <" + parts[3] + ">"
	}

	// 1. Default inherits server DefaultIdentity for both author and committer.
	a, c := landAndReadAuthor("space-default", nil)
	if a != "janpuc <contact@janpuc.com>" || c != "janpuc <contact@janpuc.com>" {
		t.Fatalf("default identity mismatch: author=%q committer=%q", a, c)
	}

	// 2. Per-Space mode=app switches back to Pantheon Forge app identity.
	a, c = landAndReadAuthor("space-app", &brain.GitIdentity{Mode: "app"})
	if a != "Pantheon Forge <forge@pantheon.local>" || c != "Pantheon Forge <forge@pantheon.local>" {
		t.Fatalf("app identity mismatch: author=%q committer=%q", a, c)
	}

	// 3. Per-Space custom override uses custom name/email.
	a, c = landAndReadAuthor("space-custom", &brain.GitIdentity{
		Mode:        "custom",
		AuthorName:  "Faber Bot",
		AuthorEmail: "bot@faber.dev",
	})
	if a != "Faber Bot <bot@faber.dev>" || c != "Faber Bot <bot@faber.dev>" {
		t.Fatalf("custom identity mismatch: author=%q committer=%q", a, c)
	}
}
