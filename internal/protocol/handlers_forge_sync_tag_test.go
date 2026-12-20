package protocol

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

// syncTagGit runs one git command and returns its trimmed stdout.
func syncTagGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_AUTHOR_NAME=Pantheon", "GIT_AUTHOR_EMAIL=pantheon@example.com",
		"GIT_COMMITTER_NAME=Pantheon", "GIT_COMMITTER_EMAIL=pantheon@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// syncTagCommit writes files, commits them on main and pushes main back to the repository.
func syncTagCommit(t *testing.T, repo, message string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	syncTagGit(t, "", "clone", repo, dir)
	for name, content := range files {
		dst := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	syncTagGit(t, dir, "add", "-A")
	syncTagGit(t, dir, "commit", "-m", message)
	syncTagGit(t, dir, "push", "origin", "HEAD:refs/heads/main")
	return syncTagGit(t, dir, "rev-parse", "HEAD")
}

// newSyncTagSpace seeds a Space whose local main already matches a bare remote main.
func newSyncTagSpace(t *testing.T, spaceID string) (*Server, http.Handler, string) {
	t.Helper()
	srv, h := newTestForgeServer(t, "")
	ctx := t.Context()
	remote := t.TempDir()
	syncTagGit(t, remote, "init", "--bare", "-b", "main", remote)
	header := syncTagCommit(t, remote, "Initialize upstream", map[string]string{"README.md": "# upstream\n"})
	if err := srv.Brain.Store.UpsertProject(ctx, &brain.Project{
		ID: spaceID, Name: spaceID, Stage: brain.StageBuilding,
		RepoURL: "https://github.com/example/" + spaceID, Delivery: brain.DeliveryAuto,
	}); err != nil {
		t.Fatal(err)
	}
	srv.Forge.MirrorEndpoint = func(context.Context, string) (string, error) { return remote, nil }
	repoPath, err := srv.Forge.EnsureRepo(ctx, spaceID)
	if err != nil {
		t.Fatal(err)
	}
	syncTagGit(t, "", "--git-dir", repoPath, "fetch", "--no-tags", "--quiet", "--", remote, "refs/heads/main")
	syncTagGit(t, "", "--git-dir", repoPath, "update-ref", "refs/heads/main", header)
	return srv, h, remote
}

func TestTagSpaceEndpointRejectsInvalidVersionTag(t *testing.T) {
	srv, h, remote := newSyncTagSpace(t, "tag-reject")
	srv.Forge.MirrorEndpoint = func(context.Context, string) (string, error) {
		t.Error("an invalid tag must be refused before any remote call")
		return remote, nil
	}
	for _, body := range []string{`{"tag":"release-one"}`, `{"tag":""}`, `{"tag":"v1.2"}`, `not json`} {
		w := forgeRequest(h, http.MethodPost, "/api/v1/spaces/tag-reject/tag", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("tag %q: status=%d body=%s, want 400", body, w.Code, w.Body)
		}
	}
	if refs := syncTagGit(t, remote, "for-each-ref", "refs/tags"); refs != "" {
		t.Fatalf("rejected tags reached the remote: %q", refs)
	}
}

func TestTagSpaceEndpointPushesMainAndAnnotatedTag(t *testing.T) {
	srv, h, remote := newSyncTagSpace(t, "tag-space")
	repoPath, err := srv.Forge.EnsureRepo(t.Context(), "tag-space")
	if err != nil {
		t.Fatal(err)
	}
	head := syncTagCommit(t, repoPath, "Prepare release", map[string]string{"release.txt": "2.8.4\n"})

	w := forgeRequest(h, http.MethodPost, "/api/v1/spaces/tag-space/tag", `{"tag":"v2.8.4","message":"Release 2.8.4"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("tag failed: status=%d body=%s", w.Code, w.Body)
	}
	var res struct {
		SpaceID string `json:"space_id"`
		Tag     string `json:"tag"`
		Commit  string `json:"commit"`
		Pushed  bool   `json:"pushed"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode tag response: %v", err)
	}
	if res.SpaceID != "tag-space" || res.Tag != "v2.8.4" || res.Commit != head || !res.Pushed {
		t.Fatalf("unexpected tag response: %+v", res)
	}
	if got := syncTagGit(t, remote, "rev-parse", "refs/heads/main"); got != head {
		t.Fatalf("remote main = %s, want %s", got, head)
	}
	if kind := syncTagGit(t, remote, "cat-file", "-t", "refs/tags/v2.8.4"); kind != "tag" {
		t.Fatalf("remote tag type = %q, want an annotated tag", kind)
	}
	if got := syncTagGit(t, remote, "rev-parse", "refs/tags/v2.8.4^{commit}"); got != head {
		t.Fatalf("remote tag commit = %s, want %s", got, head)
	}
	if body := syncTagGit(t, remote, "cat-file", "-p", "refs/tags/v2.8.4"); !strings.Contains(body, "Release 2.8.4") {
		t.Fatalf("remote tag message missing: %q", body)
	}
}

func TestSyncSpaceEndpointFastForwardsLocalMain(t *testing.T) {
	srv, h, remote := newSyncTagSpace(t, "sync-space")
	upstream := syncTagCommit(t, remote, "Second upstream commit", map[string]string{"upstream.txt": "newer\n"})

	w := forgeRequest(h, http.MethodPost, "/api/v1/spaces/sync-space/sync", `{}`)
	if w.Code != http.StatusOK {
		t.Fatalf("sync failed: status=%d body=%s", w.Code, w.Body)
	}
	var res struct {
		Commit  string `json:"commit"`
		Updated bool   `json:"updated"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode sync response: %v", err)
	}
	if !res.Updated || res.Commit != upstream {
		t.Fatalf("unexpected sync response: %+v, want updated commit %s", res, upstream)
	}
	head, err := srv.Forge.HeadCommit(t.Context(), "sync-space")
	if err != nil {
		t.Fatal(err)
	}
	if head != upstream {
		t.Fatalf("local main = %s, want fast-forwarded %s", head, upstream)
	}
}
