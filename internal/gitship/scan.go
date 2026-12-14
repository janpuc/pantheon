package gitship

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// SecretFinding represents one potential secret detected in a file before PR creation.
type SecretFinding struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Rule    string `json:"rule"`
	Snippet string `json:"snippet"`
}

type secretRule struct {
	name string
	re   *regexp.Regexp
}

var defaultSecretRules = []secretRule{
	{name: "private-key-header", re: regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY-----`)},
	{name: "github-pat", re: regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b`)},
	{name: "github-fine-grained-pat", re: regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{30,}\b`)},
	{name: "openai-or-anthropic-key", re: regexp.MustCompile(`\bsk-(?:proj-|ant-)?[A-Za-z0-9_-]{24,}\b`)},
	{name: "aws-access-key", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{name: "google-api-key", re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{name: "slack-token", re: regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z-]{16,}\b`)},
	{name: "onepassword-service-token", re: regexp.MustCompile(`\bops_eyJ[A-Za-z0-9_\-]{30,}\b`)},
	{name: "onepassword-secret-key", re: regexp.MustCompile(`\bA3-[A-Z0-9]{6}-[A-Z0-9]{6}-[A-Z0-9]{5}-[A-Z0-9]{5}-[A-Z0-9]{5}\b`)},
	{name: "generic-bearer-literal", re: regexp.MustCompile(`(?i)\b(?:api_key|api_secret|access_token|secret_key|password)\s*[:=]\s*["'][A-Za-z0-9_\-\/+]{20,}["']`)},
}

// ScanFiles inspects a map of relative file paths to contents for leaked credentials or private keys.
// Deterministic ordering by file path and line number ensures reproducible verdicts.
func ScanFiles(files map[string]string) []SecretFinding {
	if len(files) == 0 {
		return nil
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var findings []SecretFinding
	for _, p := range paths {
		content := files[p]
		lines := strings.Split(content, "\n")
		for idx, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			for _, rule := range defaultSecretRules {
				if loc := rule.re.FindStringIndex(line); loc != nil {
					findings = append(findings, SecretFinding{
						Path:    p,
						Line:    idx + 1,
						Rule:    rule.name,
						Snippet: redactMatch(line, loc[0], loc[1]),
					})
					break
				}
			}
		}
	}
	return findings
}

// FormatFindings returns a concise, redacted summary of detected secrets.
func FormatFindings(findings []SecretFinding) string {
	if len(findings) == 0 {
		return ""
	}
	parts := make([]string, 0, len(findings))
	for _, f := range findings {
		parts = append(parts, fmt.Sprintf("%s:%d [%s]", f.Path, f.Line, f.Rule))
	}
	return strings.Join(parts, ", ")
}

func redactMatch(line string, start, end int) string {
	match := line[start:end]
	prefix := ""
	if len(match) > 6 {
		prefix = match[:6]
	}
	redacted := line[:start] + prefix + "[REDACTED]" + line[end:]
	redacted = strings.TrimSpace(redacted)
	if len(redacted) > 120 {
		redacted = redacted[:120]
	}
	return redacted
}
