package router

import (
	"fmt"
	"regexp"
	"strings"
)

// GuardRule defines one deterministic hard-deny pattern enforced in Go.
type GuardRule struct {
	Name    string
	Pattern *regexp.Regexp
	Reason  string
}

var hardDenyRules = []GuardRule{
	{
		Name:    "git-force-push-default",
		Pattern: regexp.MustCompile(`(?i)\bgit\b.*\bpush\b.*(--force\b|-f\b|--mirror\b).*\b(main|master)\b`),
		Reason:  "force push or mirror push on default branch is blocked by hard-deny policy",
	},
	{
		Name:    "git-delete-default-branch",
		Pattern: regexp.MustCompile(`(?i)\bgit\b.*\bpush\b.*(--delete\b|:main\b|:master\b)`),
		Reason:  "deleting a remote default branch is blocked by hard-deny policy",
	},
	{
		Name:    "kubectl-delete-persistent",
		Pattern: regexp.MustCompile(`(?i)\bkubectl\b.*\bdelete\b.*\b(ns|namespace|namespaces|pv|pvc|persistentvolume|persistentvolumeclaim|persistentvolumes|persistentvolumeclaims)\b`),
		Reason:  "deleting namespaces, persistent volumes, or claims is blocked by hard-deny policy",
	},
	{
		Name:    "talos-destructive",
		Pattern: regexp.MustCompile(`(?i)\btalosctl\b.*\b(reset|wipe|upgrade-k8s)\b`),
		Reason:  "destructive talosctl operations are blocked by hard-deny policy",
	},
	{
		Name:    "iac-destroy",
		Pattern: regexp.MustCompile(`(?i)\b(terraform|tofu)\b.*\bdestroy\b`),
		Reason:  "infrastructure destroy commands are blocked by hard-deny policy",
	},
	{
		Name:    "zfs-destroy",
		Pattern: regexp.MustCompile(`(?i)\bzfs\b.*\bdestroy\b`),
		Reason:  "ZFS dataset or snapshot deletion is blocked by hard-deny policy",
	},
	{
		Name:    "gh-repo-delete",
		Pattern: regexp.MustCompile(`(?i)\bgh\b.*\brepo\b.*\bdelete\b`),
		Reason:  "GitHub repository deletion is blocked by hard-deny policy",
	},
}

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(authorization\s*:\s*bearer\s+)[A-Za-z0-9._\-]{12,}`),
	regexp.MustCompile(`\b(ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9_\-]{20,}|AIza[0-9A-Za-z\-_]{20,})\b`),
	regexp.MustCompile(`(?i)((?:api[_-]?key|token|secret|password)\s*[=:]\s*["']?)([A-Za-z0-9._\-+/=]{16,})`),
}

// CheckCommand enforces the deterministic Go hard-deny list before executing any command.
func CheckCommand(cmd string) error {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return nil
	}
	for _, rule := range hardDenyRules {
		if rule.Pattern.MatchString(trimmed) {
			return fmt.Errorf("hard-deny [%s]: %s", rule.Name, rule.Reason)
		}
	}
	return nil
}

// RedactSecrets scrubs credentials and bearer tokens from text before storing or displaying it.
func RedactSecrets(text string) string {
	out := text
	out = secretPatterns[0].ReplaceAllString(out, "${1}[REDACTED]")
	out = secretPatterns[1].ReplaceAllString(out, "[REDACTED_TOKEN]")
	out = secretPatterns[2].ReplaceAllString(out, "${1}[REDACTED]")
	return out
}
