package forge

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// forgeTestStore is the slice of the Forge store the push helpers need.
type forgeTestStore interface {
	UpsertProject(ctx context.Context, p *brain.Project) error
	UpsertForgeChange(ctx context.Context, ch *brain.ForgeChange) error
}

// pushTestSpace creates a bare remote, a project and a landed change for push tests.
func pushTestSpace(t *testing.T, m *Manager, store forgeTestStore, spaceID string, mode brain.DeliveryMode, excludes []string, files map[string]string) (*brain.Project, string) {
	t.Helper()
	ctx := t.Context()
	remote := t.TempDir()
	if _, err := runGit(ctx, remote, nil, "init", "--bare", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	m.MirrorEndpoint = func(_ context.Context, _ string) (string, error) { return remote, nil }
	proj := &brain.Project{
		ID: spaceID, Name: spaceID, Stage: brain.StageBuilding,
		RepoURL: "https://github.com/example/" + spaceID, Delivery: mode,
		DeliveryExcludePaths: excludes,
	}
	if err := store.UpsertProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	ch := &brain.ForgeChange{
		ID: "chg-" + spaceID, SpaceID: spaceID, Title: "Land for " + spaceID,
		Status: brain.ForgeStatusReady, Files: files,
	}
	if err := store.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LandChangeAs(ctx, ch.ID, "user"); err != nil {
		t.Fatalf("land failed: %v", err)
	}
	return proj, remote
}

func TestUndoChangeLocalDeliveryRevertsWithoutPushing(t *testing.T) {
	for _, mode := range []brain.DeliveryMode{brain.DeliveryLand, brain.DeliveryAuto} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := t.Context()
			m, store := newTestForge(t)
			spaceID := "local-" + string(mode)
			_, remote := pushTestSpace(t, m, store, spaceID, mode, nil, map[string]string{"note.txt": "hello\n"})
			var pushes int32
			m.MirrorEndpoint = func(_ context.Context, _ string) (string, error) {
				atomic.AddInt32(&pushes, 1)
				return remote, nil
			}
			stored, err := store.GetForgeChange(ctx, "chg-"+spaceID)
			if err != nil {
				t.Fatal(err)
			}
			preLand := stored.PreLandOpID
			undone, err := m.UndoChange(ctx, stored.ID)
			if err != nil {
				t.Fatalf("undo failed: %v", err)
			}
			if undone.Status != brain.ForgeStatusReady || undone.PostLandOpID != "" {
				t.Fatalf("undone change = %+v", undone)
			}
			head, err := m.HeadCommit(ctx, stored.SpaceID)
			if err != nil {
				t.Fatal(err)
			}
			if head != preLand {
				t.Fatalf("main after local undo = %s, want pre-land %s", head, preLand)
			}
			if got := atomic.LoadInt32(&pushes); got != 0 {
				t.Fatalf("%s delivery undo called mirrorPushMain %d times", mode, got)
			}
			if refs, err := runGit(ctx, remote, nil, "for-each-ref", "refs/heads/main"); err != nil || strings.TrimSpace(string(refs)) != "" {
				t.Fatalf("remote main changed by local undo: %q err=%v", string(refs), err)
			}
		})
	}
}

func TestUndoChangePublishDeliveryPushesRevert(t *testing.T) {
	for _, mode := range []brain.DeliveryMode{brain.DeliveryPublish, brain.DeliveryDeploy} {
		t.Run(string(mode), func(t *testing.T) {
			ctx := t.Context()
			m, store := newTestForge(t)
			var pushes int32
			_, remote := pushTestSpace(t, m, store, "public-"+string(mode), mode, nil, map[string]string{"note.txt": "hello\n"})
			m.MirrorEndpoint = func(c context.Context, u string) (string, error) {
				atomic.AddInt32(&pushes, 1)
				return remote, nil
			}
			spaceID := "public-" + string(mode)
			before, err := m.HeadCommit(ctx, spaceID)
			if err != nil {
				t.Fatal(err)
			}
			remoteBefore, err := runGit(ctx, remote, nil, "rev-parse", "refs/heads/main")
			if err != nil || strings.TrimSpace(string(remoteBefore)) != before {
				t.Fatalf("%s land did not publish: remote=%q head=%q err=%v", mode, strings.TrimSpace(string(remoteBefore)), before, err)
			}
			undone, err := m.UndoChange(ctx, "chg-"+spaceID)
			if err != nil {
				t.Fatalf("undo failed: %v", err)
			}
			if undone.Status != brain.ForgeStatusReady {
				t.Fatalf("undone status = %q", undone.Status)
			}
			head, err := m.HeadCommit(ctx, spaceID)
			if err != nil {
				t.Fatal(err)
			}
			if head == before {
				t.Fatalf("%s undo reset main instead of pushing a revert", mode)
			}
			msg, err := runGit(ctx, "", nil, "--git-dir", mustRepoPath(t, m, spaceID), "log", "-1", "--format=%s", head)
			if err != nil || !strings.HasPrefix(strings.TrimSpace(string(msg)), "Revert Forge landing ") {
				t.Fatalf("undo commit %q is not a revert (err=%v)", strings.TrimSpace(string(msg)), err)
			}
			remoteHead, err := runGit(ctx, remote, nil, "rev-parse", "refs/heads/main")
			if err != nil || strings.TrimSpace(string(remoteHead)) != head {
				t.Fatalf("%s remote main = %q, want revert %q (err=%v)", mode, strings.TrimSpace(string(remoteHead)), head, err)
			}
			if got := atomic.LoadInt32(&pushes); got != 1 {
				t.Fatalf("%s undo pushed %d times, want exactly one revert push", mode, got)
			}
		})
	}
}

// spaceLockProbe acquires the Space lock off the main goroutine so a test can tell
// whether the lock is currently held without blocking the code under test.
type spaceLockProbe struct {
	acquired chan struct{}
	released chan struct{}
}

func probeSpaceLock(m *Manager, spaceID string) *spaceLockProbe {
	p := &spaceLockProbe{acquired: make(chan struct{}), released: make(chan struct{})}
	go func() {
		unlock := m.lockSpace(spaceID)
		close(p.acquired)
		unlock()
		close(p.released)
	}()
	return p
}

// heldFor reports true when the lock stayed unavailable for the whole wait.
func (p *spaceLockProbe) heldFor(wait time.Duration) bool {
	select {
	case <-p.acquired:
		return false
	case <-time.After(wait):
		return true
	}
}

func (p *spaceLockProbe) wait(t *testing.T) {
	t.Helper()
	select {
	case <-p.released:
	case <-time.After(10 * time.Second):
		t.Fatal("space lock probe never finished, the lock leaked")
	}
}

func mustRepoPath(t *testing.T, m *Manager, spaceID string) string {
	t.Helper()
	repoPath, err := m.RepoPath(spaceID)
	if err != nil {
		t.Fatal(err)
	}
	return repoPath
}

func assertSpaceLockFree(t *testing.T, m *Manager, spaceID string) {
	t.Helper()
	p := probeSpaceLock(m, spaceID)
	if p.heldFor(2 * time.Second) {
		t.Fatalf("space %q lock is still held after the call returned", spaceID)
	}
	p.wait(t)
}

func TestPushSpaceHoldsSpaceLockAcrossExcludeCheckAndPush(t *testing.T) {
	ctx := t.Context()
	m, store := newTestForge(t)
	spaceID := "locked"
	proj := &brain.Project{
		ID: spaceID, Name: spaceID, Stage: brain.StageBuilding,
		RepoURL: "https://github.com/example/locked", Delivery: brain.DeliveryAuto,
		DeliveryExcludePaths: []string{"secret/"},
	}
	if err := store.UpsertProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	remote := t.TempDir()
	if _, err := runGit(ctx, remote, nil, "init", "--bare", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	ch := &brain.ForgeChange{
		ID: "chg-locked", SpaceID: spaceID, Title: "Add note", Status: brain.ForgeStatusReady,
		Files: map[string]string{"note.txt": "hi\n"},
	}
	if err := store.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LandChangeAs(ctx, ch.ID, "user"); err != nil {
		t.Fatal(err)
	}

	var probes []*spaceLockProbe
	var lockHeldDuringCheck, lockHeldDuringPush bool
	var calls int32
	m.MirrorEndpoint = func(_ context.Context, _ string) (string, error) {
		p := probeSpaceLock(m, spaceID)
		probes = append(probes, p)
		held := p.heldFor(200 * time.Millisecond)
		if atomic.AddInt32(&calls, 1) == 1 {
			lockHeldDuringCheck = held
		} else {
			lockHeldDuringPush = held
		}
		return remote, nil
	}

	pushed, err := m.PushSpace(ctx, spaceID)
	for _, p := range probes {
		p.wait(t)
	}
	if err != nil || !pushed.Pushed {
		t.Fatalf("PushSpace failed: %+v, %v", pushed, err)
	}
	if !lockHeldDuringCheck {
		t.Fatal("PushSpace read HEAD and checked exclude paths without holding the Space lock")
	}
	if !lockHeldDuringPush {
		t.Fatal("PushSpace pushed without holding the Space lock")
	}
	assertSpaceLockFree(t, m, spaceID)
}

func TestPushSpaceRefusesExcludedOutgoingFilesAndSucceedsAfterClearing(t *testing.T) {
	ctx := t.Context()
	m, store := newTestForge(t)
	spaceID := "excluded"
	proj := &brain.Project{
		ID: spaceID, Name: spaceID, Stage: brain.StageBuilding,
		RepoURL: "https://github.com/example/excluded", Delivery: brain.DeliveryAuto,
		DeliveryExcludePaths: []string{"dist/"},
	}
	if err := store.UpsertProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	remote := t.TempDir()
	if _, err := runGit(ctx, remote, nil, "init", "--bare", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	m.MirrorEndpoint = func(_ context.Context, _ string) (string, error) { return remote, nil }
	ch := &brain.ForgeChange{
		ID: "chg-excluded", SpaceID: spaceID, Title: "Add build output", Status: brain.ForgeStatusReady,
		Files: map[string]string{"src/app.js": "export {}\n", "dist/app.js": "bundled\n"},
	}
	if err := store.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatal(err)
	}
	if _, err := m.LandChangeAs(ctx, ch.ID, "user"); err != nil {
		t.Fatal(err)
	}

	_, err := m.PushSpace(ctx, spaceID)
	if err == nil || !strings.Contains(err.Error(), "delivery exclude paths") || !strings.Contains(err.Error(), "dist/app.js") {
		t.Fatalf("PushSpace error = %v, want an exclude path refusal", err)
	}
	if refs, err := runGit(ctx, remote, nil, "for-each-ref", "refs/heads/main"); err != nil || strings.TrimSpace(string(refs)) != "" {
		t.Fatalf("refused push reached the remote: %q err=%v", string(refs), err)
	}
	assertSpaceLockFree(t, m, spaceID)

	// The projects table keeps the stored exclude json when an upsert sends [], so
	// the policy is replaced with one that no longer matches the outgoing files.
	if _, err := store.UpdateProjectDeliveryPolicy(ctx, spaceID, "", []string{"vendor/"}, nil); err != nil {
		t.Fatal(err)
	}
	pushed, err := m.PushSpace(ctx, spaceID)
	if err != nil || !pushed.Pushed {
		t.Fatalf("PushSpace after clearing excludes failed: %+v, %v", pushed, err)
	}
	if refs, err := runGit(ctx, remote, nil, "rev-parse", "refs/heads/main"); err != nil || strings.TrimSpace(string(refs)) != pushed.Commit {
		t.Fatalf("remote main = %q, want %q (err=%v)", strings.TrimSpace(string(refs)), pushed.Commit, err)
	}
	assertSpaceLockFree(t, m, spaceID)
}
