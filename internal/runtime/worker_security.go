package runtime

import "strings"

// isForbiddenWorkerEnv blocks control-plane credentials, API keys, DB DSNs, and tokens
// from ever being injected into untrusted worker sandbox pods.
func isForbiddenWorkerEnv(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if upper == "" {
		return true
	}
	for _, prefix := range []string{
		"PANTHEON_GATEWAY_",
		"PANTHEON_GIT_",
		"PANTHEON_DB_",
		"PANTHEON_BEARER_",
		"PANTHEON_OIDC_",
		"PANTHEON_SUB_RUNNER_",
		"PANTHEON_SPOTLIGHT_TOKEN",
		"PANTHEON_EMBED_API_KEY",
		"PANTHEON_RERANK_API_KEY",
		"GITHUB_TOKEN",
		"GH_TOKEN",
		"OPENAI_API_KEY",
		"ANTHROPIC_API_KEY",
		"GEMINI_API_KEY",
		"AWS_SECRET_",
		"AWS_ACCESS_KEY",
		"KUBECONFIG",
	} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	for _, suffix := range []string{"_SECRET", "_TOKEN", "_API_KEY", "_PASSWORD", "_PRIVATE_KEY"} {
		if strings.HasSuffix(upper, suffix) {
			return true
		}
	}
	return false
}
