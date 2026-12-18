package protocol

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/redact"
)

var agentPantheonAllowedPrefixes = []string{
	"/api/v1/runs", "/api/v1/forge", "/api/v1/status", "/api/v1/projects",
	"/api/v1/snapshot", "/api/v1/rsi/metrics", "/api/v1/agents", "/api/v1/incidents",
	"/api/v1/watchers", "/api/v1/rules", "/api/v1/scoreboard", "/api/v1/spaces", "/api/v1/reveal",
}

func agentPantheonGET(api *http.ServeMux) func(context.Context, string) (string, error) {
	return func(ctx context.Context, target string) (string, error) {
		u, err := url.ParseRequestURI(target)
		if err != nil || u.IsAbs() || u.RawPath != "" || u.Path != path.Clean(u.Path) || strings.Contains(u.Path, "\\") {
			return "", agenttools.PolicyRefusal("A local Pantheon API path is required. Allowed Pantheon API prefixes: %s", strings.Join(agentPantheonAllowedPrefixes, ", "))
		}
		allowed := false
		for _, prefix := range agentPantheonAllowedPrefixes {
			if u.Path == prefix || strings.HasPrefix(u.Path, prefix+"/") {
				allowed = true
				break
			}
		}
		if !allowed {
			return "", agenttools.PolicyRefusal("This path is not available to the worker. Allowed Pantheon API prefixes: %s", strings.Join(agentPantheonAllowedPrefixes, ", "))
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
