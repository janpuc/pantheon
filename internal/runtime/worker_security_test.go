package runtime

import "testing"

func TestIsForbiddenWorkerEnv(t *testing.T) {
	forbidden := []string{
		"PANTHEON_GATEWAY_API_KEY",
		"PANTHEON_GIT_TOKEN",
		"PANTHEON_DB_DSN",
		"PANTHEON_BEARER_TOKEN",
		"PANTHEON_OIDC_CLIENT_SECRET",
		"GITHUB_TOKEN",
		"OPENAI_API_KEY",
		"CUSTOM_PASSWORD",
		"MY_PRIVATE_KEY",
	}
	for _, k := range forbidden {
		if !isForbiddenWorkerEnv(k) {
			t.Errorf("expected %q to be blocked from worker pods", k)
		}
	}
	allowed := []string{
		"HOME",
		"GOCACHE",
		"GOPATH",
		"GOMODCACHE",
		"GOFLAGS",
		"CGO_ENABLED",
		"BUILDKIT_HOST",
		"PATH",
		"CI",
	}
	for _, k := range allowed {
		if isForbiddenWorkerEnv(k) {
			t.Errorf("expected %q to be allowed in worker pods", k)
		}
	}
}
