package forge

import (
	"context"
	"os"
	"path/filepath"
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

// commitToClonedRepo clones a repository, commits files on main and pushes the commit
// back, so a test can advance a bare remote or a Space repository on purpose.
func commitToClonedRepo(t *testing.T, repo, message string, files map[string]string) string {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	if _, err := runGit(ctx, "", nil, "clone", repo, dir); err != nil {
		t.Fatalf("clone %s: %v", repo, err)
	}
	if files == nil {
		files = map[string]string{"upstream.txt": message + "\n"}
	}
	for name, content := range files {
		dst := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runGit(ctx, dir, nil, "add", "-A"); err != nil {
		t.Fatalf("stage %q: %v", message, err)
	}
	if _, err := runGit(ctx, dir, nil, "commit", "-m", message); err != nil {
		t.Fatalf("commit %q: %v", message, err)
	}
	if _, err := runGit(ctx, dir, nil, "push", "origin", "HEAD:refs/heads/main"); err != nil {
		t.Fatalf("push %q: %v", message, err)
	}
	head, err := runGit(ctx, dir, nil, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(head))
}

// syncTestSpace creates a bare remote with one commit plus a Space project whose local
// main already matches the remote.
func syncTestSpace(t *testing.T, m *Manager, store *brain.Store, spaceID string) (string, string) {
	t.Helper()
	ctx := t.Context()
	remote := t.TempDir()
	if _, err := runGit(ctx, remote, nil, "init", "--bare", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	upstreamHead := commitToClonedRepo(t, remote, "Initialize upstream", map[string]string{"README.md": "# upstream\n"})
	if err := store.UpsertProject(ctx, &brain.Project{
		ID: spaceID, Name: spaceID, Stage: brain.StageBuilding,
		RepoURL: "https://github.com/example/" + spaceID, Delivery: brain.DeliveryAuto,
	}); err != nil {
		t.Fatal(err)
	}
	m.MirrorEndpoint = func(_ context.Context, _ string) (string, error) { return remote, nil }
	repoPath, err := m.EnsureRepo(ctx, spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "fetch", "--no-tags", "--quiet", "--", remote, "refs/heads/main"); err != nil {
		t.Fatalf("fetch upstream head: %v", err)
	}
	if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "update-ref", "refs/heads/main", upstreamHead); err != nil {
		t.Fatalf("align local main with upstream: %v", err)
	}
	return repoPath, remote
}

func TestSyncSpaceFastForwardsLocalMainFromUpstream(t *testing.T) {
	ctx := t.Context()
	m, store := newTestForge(t)
	repoPath, remote := syncTestSpace(t, m, store, "synced")

	var probes []*spaceLockProbe
	m.MirrorEndpoint = func(_ context.Context, _ string) (string, error) {
		p := probeSpaceLock(m, "synced")
		probes = append(probes, p)
		if !p.heldFor(100 * time.Millisecond) {
			t.Error("SyncSpace fetched upstream without holding the Space lock")
		}
		return remote, nil
	}

	upstreamHead := commitToClonedRepo(t, remote, "Second upstream commit", nil)
	res, err := m.SyncSpace(ctx, "synced")
	for _, p := range probes {
		p.wait(t)
	}
	if err != nil || !res.Updated {
		t.Fatalf("SyncSpace = %+v, %v; want an update", res, err)
	}
	if res.Commit != upstreamHead || res.SpaceID != "synced" || res.Remote == "" {
		t.Fatalf("SyncSpace result = %+v, want commit %s", res, upstreamHead)
	}
	head, err := m.HeadCommit(ctx, "synced")
	if err != nil {
		t.Fatal(err)
	}
	if head != upstreamHead {
		t.Fatalf("local main = %s, want fast-forwarded %s", head, upstreamHead)
	}

	again, err := m.SyncSpace(ctx, "synced")
	if err != nil {
		t.Fatalf("second SyncSpace failed: %v", err)
	}
	if again.Updated || again.Commit != upstreamHead {
		t.Fatalf("second SyncSpace = %+v, want no update at %s", again, upstreamHead)
	}
	if _, err := runGit(ctx, "", nil, "--git-dir", repoPath, "rev-parse", "refs/heads/main"); err != nil {
		t.Fatalf("local main missing after sync: %v", err)
	}
	assertSpaceLockFree(t, m, "synced")
}

func TestSyncSpaceRejectsDivergedLocalCommits(t *testing.T) {
	ctx := t.Context()
	m, store := newTestForge(t)
	repoPath, remote := syncTestSpace(t, m, store, "diverged")

	localHead := commitToClonedRepo(t, repoPath, "Unpushed local work", map[string]string{"local.txt": "local\n"})
	upstreamHead := commitToClonedRepo(t, remote, "Upstream work", nil)

	res, err := m.SyncSpace(ctx, "diverged")
	if err == nil || !strings.Contains(err.Error(), "diverged") {
		t.Fatalf("SyncSpace = %+v, %v; want a divergence refusal", res, err)
	}
	if !strings.Contains(err.Error(), upstreamHead) {
		t.Fatalf("divergence error %q does not name the upstream commit %s", err, upstreamHead)
	}
	head, err := m.HeadCommit(ctx, "diverged")
	if err != nil {
		t.Fatal(err)
	}
	if head != localHead {
		t.Fatalf("local main moved to %s on a divergent sync, want untouched %s", head, localHead)
	}
	assertSpaceLockFree(t, m, "diverged")
}

func TestSyncSpaceReplacesSyntheticSeedCommit(t *testing.T) {
	ctx := t.Context()
	m, store := newTestForge(t)
	spaceID := "fresh"
	remote := t.TempDir()
	if _, err := runGit(ctx, remote, nil, "init", "--bare", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	upstreamHead := commitToClonedRepo(t, remote, "Initialize upstream", map[string]string{"README.md": "# upstream\n"})
	if err := store.UpsertProject(ctx, &brain.Project{
		ID: spaceID, Name: spaceID, Stage: brain.StageBuilding,
		RepoURL: "https://github.com/example/" + spaceID, Delivery: brain.DeliveryAuto,
	}); err != nil {
		t.Fatal(err)
	}
	m.MirrorEndpoint = func(_ context.Context, _ string) (string, error) { return remote, nil }

	repoPath, err := m.EnsureRepo(ctx, spaceID)
	if err != nil {
		t.Fatal(err)
	}
	seedHead, err := m.HeadCommit(ctx, spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if subject, err := runGit(ctx, "", nil, "--git-dir", repoPath, "log", "-1", "--format=%s", seedHead); err != nil || strings.TrimSpace(string(subject)) != "Initialize space "+spaceID {
		t.Fatalf("seeded main is not the synthetic seed commit: %q err=%v", string(subject), err)
	}

	res, err := m.SyncSpace(ctx, spaceID)
	if err != nil || !res.Updated || res.Commit != upstreamHead {
		t.Fatalf("SyncSpace over a seeded main = %+v, %v; want an update to %s", res, err, upstreamHead)
	}
	head, err := m.HeadCommit(ctx, spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if head != upstreamHead {
		t.Fatalf("local main = %s after replacing the seed commit, want %s", head, upstreamHead)
	}

	localHead := commitToClonedRepo(t, repoPath, "Unpushed local work", map[string]string{"local.txt": "local\n"})
	_ = commitToClonedRepo(t, remote, "Upstream work", nil)
	res, err = m.SyncSpace(ctx, spaceID)
	if err == nil || !strings.Contains(err.Error(), "diverged") {
		t.Fatalf("SyncSpace = %+v, %v; want a divergence refusal for a real local commit", res, err)
	}
	head, err = m.HeadCommit(ctx, spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if head != localHead {
		t.Fatalf("local main moved to %s on a divergent sync, want untouched %s", head, localHead)
	}
	assertSpaceLockFree(t, m, spaceID)
}

func TestTagSpaceRejectsInvalidVersionTags(t *testing.T) {
	ctx := t.Context()
	m, store := newTestForge(t)
	syncTestSpace(t, m, store, "tagged-invalid")
	for _, tag := range []string{"", " ", "v1.2", "1.2.3.4", "v1.2.3 ", "release/1.2.3", "v1.2.3..4", "../v1.2.3", "v1.2.3-beta..1", "latest"} {
		if _, err := m.TagSpace(ctx, "tagged-invalid", tag, ""); err == nil || !strings.Contains(err.Error(), "invalid version tag") {
			t.Fatalf("TagSpace(%q) error = %v, want an invalid version tag refusal", tag, err)
		}
	}
	assertSpaceLockFree(t, m, "tagged-invalid")
}

func TestTagSpaceRefusesExcludedOutgoingFiles(t *testing.T) {
	ctx := t.Context()
	m, store := newTestForge(t)
	_, remote := syncTestSpace(t, m, store, "tagged-excluded")
	if _, err := store.UpdateProjectDeliveryPolicy(ctx, "tagged-excluded", "", []string{"dist/"}, nil); err != nil {
		t.Fatal(err)
	}
	repoPath := mustRepoPath(t, m, "tagged-excluded")
	head := commitToClonedRepo(t, repoPath, "Add build output", map[string]string{"src/app.js": "export {}\n", "dist/app.js": "bundled\n"})

	_, err := m.TagSpace(ctx, "tagged-excluded", "v0.1.0", "Blocked release")
	if err == nil || !strings.Contains(err.Error(), "delivery exclude paths") || !strings.Contains(err.Error(), "dist/app.js") {
		t.Fatalf("TagSpace error = %v, want an exclude path refusal", err)
	}
	if refs, err := runGit(ctx, remote, nil, "for-each-ref", "refs/tags"); err != nil || strings.TrimSpace(string(refs)) != "" {
		t.Fatalf("refused tag reached the remote: %q err=%v", string(refs), err)
	}
	if refs, err := runGit(ctx, remote, nil, "rev-parse", "refs/heads/main"); err != nil || strings.TrimSpace(string(refs)) == head {
		t.Fatalf("refused tag pushed main: %q err=%v", strings.TrimSpace(string(refs)), err)
	}
	assertSpaceLockFree(t, m, "tagged-excluded")
}

func TestTagSpacePushesMainAndAnnotatedTagUnderSpaceLock(t *testing.T) {
	ctx := t.Context()
	m, store := newTestForge(t)
	spaceID := "tagged"
	repoPath, remote := syncTestSpace(t, m, store, spaceID)
	head := commitToClonedRepo(t, repoPath, "Prepare release", map[string]string{"release.txt": "1.0.0\n"})

	var probes []*spaceLockProbe
	var calls, unlocked int32
	m.MirrorEndpoint = func(_ context.Context, _ string) (string, error) {
		atomic.AddInt32(&calls, 1)
		p := probeSpaceLock(m, spaceID)
		probes = append(probes, p)
		if !p.heldFor(100 * time.Millisecond) {
			atomic.AddInt32(&unlocked, 1)
		}
		return remote, nil
	}

	res, err := m.TagSpace(ctx, spaceID, "v1.0.0", "Release 1.0.0")
	for _, p := range probes {
		p.wait(t)
	}
	if err != nil || !res.Pushed {
		t.Fatalf("TagSpace = %+v, %v", res, err)
	}
	if got := atomic.LoadInt32(&unlocked); got != 0 {
		t.Fatalf("TagSpace called the remote %d times without holding the Space lock", got)
	}
	if res.Tag != "v1.0.0" || res.Commit != head || res.Remote == "" {
		t.Fatalf("TagSpace result = %+v, want tag v1.0.0 at %s", res, head)
	}

	remoteMain, err := runGit(ctx, remote, nil, "rev-parse", "refs/heads/main")
	if err != nil || strings.TrimSpace(string(remoteMain)) != head {
		t.Fatalf("remote main = %q, want %q (err=%v)", strings.TrimSpace(string(remoteMain)), head, err)
	}
	tagType, err := runGit(ctx, remote, nil, "cat-file", "-t", "refs/tags/v1.0.0")
	if err != nil || strings.TrimSpace(string(tagType)) != "tag" {
		t.Fatalf("remote tag type = %q, want an annotated tag (err=%v)", strings.TrimSpace(string(tagType)), err)
	}
	tagCommit, err := runGit(ctx, remote, nil, "rev-parse", "refs/tags/v1.0.0^{commit}")
	if err != nil || strings.TrimSpace(string(tagCommit)) != head {
		t.Fatalf("remote tag commit = %q, want %q (err=%v)", strings.TrimSpace(string(tagCommit)), head, err)
	}
	tagMessage, err := runGit(ctx, remote, nil, "cat-file", "-p", "refs/tags/v1.0.0")
	if err != nil || !strings.Contains(string(tagMessage), "Release 1.0.0") {
		t.Fatalf("remote tag message missing: %q err=%v", string(tagMessage), err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("TagSpace made %d remote calls, want a main push and a tag push", got)
	}
	assertSpaceLockFree(t, m, spaceID)
}
