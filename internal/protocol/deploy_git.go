package protocol

import (
	"net/http"
	"strings"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/forge"
)

func (s *Server) deployGitHandler(git http.Handler) http.Handler {
	operatorGit := s.Auth.Middleware(git)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		credential, hasCredential := auth.DeployGitCredential(r)
		if !hasCredential {
			operatorGit.ServeHTTP(w, r)
			return
		}
		repo, endpoint, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/git/"), "/")
		spaceID, hasGitSuffix := strings.CutSuffix(repo, ".git")
		read := (r.Method == http.MethodGet && endpoint == "info/refs" && r.URL.Query().Get("service") == "git-upload-pack") ||
			(r.Method == http.MethodPost && endpoint == "git-upload-pack")
		if !read || !hasGitSuffix || !forge.ValidSpaceID(spaceID) || s.Workflows == nil || !s.Workflows.LiveApps.Enabled ||
			!s.Workflows.LiveApps.Credentials.Valid(spaceID, credential) {
			http.Error(w, "deploy credential does not authorize this request", http.StatusForbidden)
			return
		}
		if _, err := s.Brain.Store.GetProject(r.Context(), spaceID); err != nil {
			http.Error(w, "Space is unavailable", http.StatusNotFound)
			return
		}
		git.ServeHTTP(w, r)
	})
}
