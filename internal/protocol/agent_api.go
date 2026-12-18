package protocol

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"

	"github.com/janpuc/pantheon/internal/redact"
)

func agentPantheonGET(api *http.ServeMux) func(context.Context, string) (string, error) {
	return func(ctx context.Context, target string) (string, error) {
		u, err := url.ParseRequestURI(target)
		if err != nil || u.IsAbs() || u.RawPath != "" || u.Path != path.Clean(u.Path) || strings.Contains(u.Path, "\\") {
			return "", fmt.Errorf("A local Pantheon API path is required")
		}
		allowed := false
		for _, prefix := range []string{
			"/api/v1/runs", "/api/v1/forge", "/api/v1/status", "/api/v1/projects",
			"/api/v1/snapshot", "/api/v1/rsi/metrics", "/api/v1/agents", "/api/v1/incidents",
			"/api/v1/watchers", "/api/v1/rules", "/api/v1/scoreboard", "/api/v1/spaces", "/api/v1/reveal",
		} {
			if u.Path == prefix || strings.HasPrefix(u.Path, prefix+"/") {
				allowed = true
				break
			}
		}
		if !allowed {
			return "", fmt.Errorf("This path is not available to the worker")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.RequestURI(), nil)
		if err != nil {
			return "", err
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			return "", fmt.Errorf("Pantheon API returned HTTP %d", rec.Code)
		}
		return redact.RedactText(rec.Body.String()), nil
	}
}
