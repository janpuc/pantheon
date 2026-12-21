package forge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func initBareRemote(t *testing.T, dir string) string {
	t.Helper()
	ctx := context.Background()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, "", nil, "init", "--bare", "--initial-branch=main", dir); err != nil {
		t.Fatalf("init bare remote %s: %v", dir, err)
	}
	return dir
}

func TestMultiRepoLandPushSyncTagAndUndo(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "brain.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	reposDir := filepath.Join(t.TempDir(), "repos")
	remoteAPI := initBareRemote(t, filepath.Join(t.TempDir(), "remote-api.git"))
	remoteWeb := initBareRemote(t, filepath.Join(t.TempDir(), "remote-web.git"))

	apiURL := "https://github.com/example/api.git"
	webURL := "https://github.com/example/web.git"

	mgr := NewManager(store, reposDir, "", nil)
	mgr.DefaultIdentity = brain.GitIdentity{
		AuthorName:  "janpuc",
		AuthorEmail: "contact@janpuc.com",
	}
	mgr.MirrorEndpoint = func(_ context.Context, rawURL string) (string, error) {
		switch rawURL {
		case apiURL:
			return remoteAPI, nil
		case webURL:
			return remoteWeb, nil
		default:
			return "", os.ErrNotExist
		}
	}

	if err := store.UpsertProject(ctx, &brain.Project{
		ID:       "workspace",
		Name:     "Workspace",
		Delivery: brain.DeliveryLand,
		Manifest: brain.ProjectManifest{
			Repos: []brain.ProjectRepo{
				{Name: "api", URL: apiURL, DefaultBranch: "main"},
				{Name: "web", URL: webURL, DefaultBranch: "main"},
			},
		},
	}); err != nil {
		t.Fatalf("upsert project: %v", err)
	}

	if _, err := mgr.EnsureRepo(ctx, "workspace"); err != nil {
		t.Fatalf("ensure space repo: %v", err)
	}
	spacePre, err := mgr.HeadCommit(ctx, "workspace")
	if err != nil {
		t.Fatalf("space head: %v", err)
	}
	apiRepoPath, err := mgr.EnsureSubRepo(ctx, "workspace", "api")
	if err != nil {
		t.Fatalf("ensure api sub-repo: %v", err)
	}
	webRepoPath, err := mgr.EnsureSubRepo(ctx, "workspace", "web")
	if err != nil {
		t.Fatalf("ensure web sub-repo: %v", err)
	}
	apiPre, _ := mgr.headCommitUnlocked(ctx, apiRepoPath)
	webPre, _ := mgr.headCommitUnlocked(ctx, webRepoPath)

	ch := &brain.ForgeChange{
		ID:      "chg-multi-1",
		SpaceID: "workspace",
		Title:   "Update API handler, web view, and Space notes",
		Status:  brain.ForgeStatusReady,
		Files: map[string]string{
			"notes/STATE.md": "# State\n\nUpdated.\n",
			"api/main.go":    "package main\nfunc main() {}\n",
			"web/app.ts":     "export const ok = true;\n",
		},
	}
	if err := store.UpsertForgeChange(ctx, ch); err != nil {
		t.Fatalf("upsert change: %v", err)
	}

	landed, err := mgr.LandChangeAs(ctx, ch.ID, "jan")
	if err != nil {
		t.Fatalf("LandChangeAs: %v", err)
	}
	if len(landed.Change.RepoOps) != 2 {
		t.Fatalf("expected 2 RepoOps, got %+v", landed.Change.RepoOps)
	}

	// Verify Space repo has notes/STATE.md and NOT api/main.go or web/app.ts.
	spaceFiles, err := mgr.ReadHeadFiles(ctx, "workspace")
	if err != nil {
		t.Fatalf("read space files: %v", err)
	}
	if !strings.Contains(spaceFiles["notes/STATE.md"], "Updated.") {
		t.Fatalf("expected notes/STATE.md in Space repo, got %+v", spaceFiles)
	}
	if _, leaked := spaceFiles["api/main.go"]; leaked {
		t.Fatalf("api/main.go should not be committed into Space repo")
	}

	// Verify api sub-repo has main.go (stripped prefix) and janpuc author identity.
	apiFiles, err := mgr.readHeadFilesUnlocked(ctx, apiRepoPath)
	if err != nil {
		t.Fatalf("read api files: %v", err)
	}
	if !strings.Contains(apiFiles["main.go"], "package main") {
		t.Fatalf("expected main.go in api sub-repo, got %+v", apiFiles)
	}
	if _, leaked := apiFiles["notes/STATE.md"]; leaked {
		t.Fatalf("notes/STATE.md leaked into api sub-repo")
	}
	authorOut, err := runGit(ctx, "", nil, "--git-dir", apiRepoPath, "log", "-1", "--format=%an <%ae>")
	if err != nil {
		t.Fatalf("read api author: %v", err)
	}
	if got := strings.TrimSpace(string(authorOut)); got != "janpuc <contact@janpuc.com>" {
		t.Fatalf("expected personal identity on sub-repo commit, got %q", got)
	}

	// Push all repos -> both remotes get their own repo commits, neither gets Space notes.
	pushRes, err := mgr.PushSpaceRepo(ctx, "workspace", "")
	if err != nil {
		t.Fatalf("PushSpaceRepo all: %v", err)
	}
	if !pushRes.Pushed || len(pushRes.Repos) != 2 {
		t.Fatalf("unexpected push result: %+v", pushRes)
	}
	remoteAPIFiles, err := mgr.readHeadFilesUnlocked(ctx, remoteAPI)
	if err != nil || !strings.Contains(remoteAPIFiles["main.go"], "package main") {
		t.Fatalf("expected main.go on remoteAPI, got %+v err=%v", remoteAPIFiles, err)
	}
	if _, leaked := remoteAPIFiles["notes/STATE.md"]; leaked {
		t.Fatalf("Space notes leaked to remoteAPI")
	}
	remoteWebFiles, err := mgr.readHeadFilesUnlocked(ctx, remoteWeb)
	if err != nil || !strings.Contains(remoteWebFiles["app.ts"], "ok = true") {
		t.Fatalf("expected app.ts on remoteWeb, got %+v err=%v", remoteWebFiles, err)
	}

	// Tag only the "api" repo.
	tagRes, err := mgr.TagSpaceRepo(ctx, "workspace", "api", "v1.0.0", "First API release")
	if err != nil {
		t.Fatalf("TagSpaceRepo: %v", err)
	}
	if tagRes.Repo != "api" || !tagRes.Pushed {
		t.Fatalf("unexpected tag result: %+v", tagRes)
	}
	if _, err := runGit(ctx, "", nil, "--git-dir", remoteAPI, "rev-parse", "--verify", "refs/tags/v1.0.0"); err != nil {
		t.Fatalf("expected v1.0.0 tag on remoteAPI: %v", err)
	}

	// Sync a single repo (already up to date).
	syncRes, err := mgr.SyncSpaceRepo(ctx, "workspace", "web")
	if err != nil {
		t.Fatalf("SyncSpaceRepo web: %v", err)
	}
	if syncRes.Updated || len(syncRes.Repos) != 1 || syncRes.Repos[0].Repo != "web" {
		t.Fatalf("unexpected sync result: %+v", syncRes)
	}

	// UndoChange atomically resets Space main and both sub-repos back to pre-land commits.
	undone, err := mgr.UndoChange(ctx, ch.ID)
	if err != nil {
		t.Fatalf("UndoChange: %v", err)
	}
	if undone.Status != brain.ForgeStatusReady || len(undone.RepoOps) != 0 {
		t.Fatalf("expected undone change ready with cleared RepoOps, got %+v", undone)
	}
	spaceAfter, _ := mgr.HeadCommit(ctx, "workspace")
	apiAfter, _ := mgr.headCommitUnlocked(ctx, apiRepoPath)
	webAfter, _ := mgr.headCommitUnlocked(ctx, webRepoPath)
	if spaceAfter != spacePre || apiAfter != apiPre || webAfter != webPre {
		t.Fatalf("undo did not restore all 3 repos: space=%s/%s api=%s/%s web=%s/%s", spaceAfter, spacePre, apiAfter, apiPre, webAfter, webPre)
	}
}

func TestParseSmartHTTPPathMultiRepo(t *testing.T) {
	space, alias, ep, ok := parseSmartHTTPPath("/git/pantheon.git/info/refs")
	if !ok || space != "pantheon" || alias != "" || ep != "info/refs" {
		t.Fatalf("single-repo parse failed: %q %q %q %v", space, alias, ep, ok)
	}
	space, alias, ep, ok = parseSmartHTTPPath("/git/homelab/home-ops.git/git-upload-pack")
	if !ok || space != "homelab" || alias != "home-ops" || ep != "git-upload-pack" {
		t.Fatalf("multi-repo parse failed: %q %q %q %v", space, alias, ep, ok)
	}
	if _, _, _, ok := parseSmartHTTPPath("/git/a/b/c.git/info/refs"); ok {
		t.Fatalf("expected 3-segment path to be rejected")
	}
	if _, _, _, ok := parseSmartHTTPPath("/git/../escape.git/info/refs"); ok {
		t.Fatalf("expected traversal path to be rejected")
	}
}
