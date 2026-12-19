//go:build e2e

package protocol

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
)

func TestDeployGitCredentialCanOnlyCloneItsSpace(t *testing.T) {
	s, store, _ := newFlowTestServer(t)
	for _, id := range []string{"own-space", "other-space"} {
		if err := store.UpsertProject(t.Context(), &brain.Project{ID: id}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Forge.EnsureRepo(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	s.Workflows.LiveApps.Enabled = true
	s.Workflows.LiveApps.Credentials = auth.NewDeployCredentials([]byte("deploy fixture " + t.Name()))
	credential := s.Workflows.LiveApps.Credentials.ForSpace("own-space")
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	dir := t.TempDir()
	runGit := func(args ...string) error {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte(auth.DeployGitUser+":"+credential)))
		return cmd.Run()
	}
	if err := runGit("clone", srv.URL+"/git/own-space.git", "own"); err != nil {
		t.Fatalf("clone own Space: %v", err)
	}
	if _, err := exec.CommandContext(t.Context(), "git", "-C", filepath.Join(dir, "own"), "rev-parse", "HEAD").Output(); err != nil {
		t.Fatalf("clone did not check out source: %v", err)
	}
	if err := runGit("clone", srv.URL+"/git/other-space.git", "other"); err == nil {
		t.Fatal("deploy credential cloned another Space")
	}
	if err := runGit("-C", "own", "push", "origin", "HEAD:refs/heads/forbidden"); err == nil {
		t.Fatal("deploy credential pushed a branch")
	}
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/git/own-space.git/info/refs?service=git-upload-pack", http.StatusOK},
		{http.MethodGet, "/git/own-space.git/info/refs?service=git-receive-pack", http.StatusForbidden},
		{http.MethodPost, "/git/own-space.git/git-receive-pack", http.StatusForbidden},
		{http.MethodGet, "/git/own-space/info/refs?service=git-upload-pack", http.StatusForbidden},
		{http.MethodHead, "/git/own-space.git/info/refs?service=git-upload-pack", http.StatusForbidden},
		{http.MethodGet, "/api/v1/projects", http.StatusUnauthorized},
		{http.MethodGet, "/git/other-space.git/info/refs?service=git-upload-pack", http.StatusForbidden},
		{http.MethodGet, "/git/own-space.git/../other-space.git/info/refs?service=git-upload-pack", http.StatusForbidden},
		{http.MethodGet, "/git/own-space.git%2F..%2Fother-space.git/info/refs?service=git-upload-pack", http.StatusForbidden},
		{http.MethodGet, "/git/own-space.git/info/refs?service=git-upload-pack&service=git-receive-pack", http.StatusOK},
		{http.MethodGet, "/git/own-space.git/info/refs?service=git-receive-pack&service=git-upload-pack", http.StatusForbidden},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.SetBasicAuth(auth.DeployGitUser, credential)
		rec := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(rec, req)
		if tc.want == http.StatusOK && strings.Contains(rec.Body.String(), "git-receive-pack") {
			t.Errorf("%s %s advertised receive-pack", tc.method, tc.path)
		}
		// A redirect to a cleaned path is not access, the client never follows it with the credential.
		if rec.Code >= 300 && rec.Code < 400 && tc.want == http.StatusForbidden {
			continue
		}
		if rec.Code != tc.want || strings.Contains(rec.Body.String(), credential) {
			t.Errorf("%s %s: got %d, want %d", tc.method, tc.path, rec.Code, tc.want)
		}
	}
}
