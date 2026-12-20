package forge

import (
	"context"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestLandChangeRSIProtectedPathLockRequiresExplicitHumanActor(t *testing.T) {
	ctx := context.Background()
	m, store := newTestForge(t)
	change := func(id string) *brain.ForgeChange {
		t.Helper()
		ch := &brain.ForgeChange{
			ID: id, SpaceID: "pantheon", Title: "Attempt protected edit", Status: brain.ForgeStatusReady,
			Files: map[string]string{"internal/router/guard.go": "package router\n"},
		}
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
		return ch
	}
	for _, tc := range []struct {
		name  string
		actor string
	}{
		{"agent", "agent"},
		{"pantheon automation", "pantheon"},
		{"default actor", "user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := change("chg-" + strings.ReplaceAll(tc.name, " ", "-"))
			_, err := m.LandChangeAs(ctx, ch.ID, tc.actor)
			if err == nil || !strings.Contains(err.Error(), "RSI protected path lock") {
				t.Fatalf("actor %q landed protected path: %v", tc.actor, err)
			}
			stored, err := store.GetForgeChange(ctx, ch.ID)
			if err != nil || stored.Status != brain.ForgeStatusFailed {
				t.Fatalf("denied change status = %+v, %v", stored, err)
			}
		})
	}
	human := change("chg-human")
	res, err := m.LandChangeAs(ctx, human.ID, "human")
	if err != nil || res.Change.Status != brain.ForgeStatusLanded || res.Change.StatusActor != "human" {
		t.Fatalf("explicit human land failed: %+v, %v", res, err)
	}
}

func TestAutoDeliveryCommitsLocallyAndPushSpacePushesExplicitly(t *testing.T) {
	m, store := newTestForge(t)
	ctx := t.Context()
	remote := t.TempDir()
	if _, err := runGit(ctx, remote, nil, "init", "--bare", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	m.MirrorEndpoint = func(_ context.Context, _ string) (string, error) { return remote, nil }
	if err := store.UpsertProject(ctx, &brain.Project{
		ID: "accum", Name: "Accum", Stage: brain.StageBuilding,
		RepoURL: "https://github.com/example/accum", Delivery: brain.DeliveryAuto,
	}); err != nil {
		t.Fatal(err)
	}
	ch := &brain.ForgeChange{
		ID: "chg-accum-1", SpaceID: "accum", Title: "Add hello",
		Status: brain.ForgeStatusReady, Files: map[string]string{"hello.txt": "hi\n"},
	}
	if err := store.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	landed, err := m.AutoLandChange(ctx, ch.ID, "", "")
	if err != nil || landed.Change.Status != brain.ForgeStatusLanded {
		t.Fatalf("auto land failed: %+v, %v", landed, err)
	}
	if landed.Mirrored {
		t.Fatal("auto/land delivery must accumulate locally on Space main without auto-pushing to remote")
	}
	if refs, err := runGit(ctx, remote, nil, "for-each-ref", "refs/heads/main"); err != nil || strings.TrimSpace(string(refs)) != "" {
		t.Fatalf("expected remote main untouched before PushSpace, got %q err=%v", string(refs), err)
	}

	pushed, err := m.PushSpace(ctx, "accum")
	if err != nil || !pushed.Pushed || pushed.Commit == "" {
		t.Fatalf("PushSpace failed: %+v, %v", pushed, err)
	}
	if refs, err := runGit(ctx, remote, nil, "rev-parse", "refs/heads/main"); err != nil || strings.TrimSpace(string(refs)) != pushed.Commit {
		t.Fatalf("remote main = %q, want %q (err=%v)", strings.TrimSpace(string(refs)), pushed.Commit, err)
	}
}
