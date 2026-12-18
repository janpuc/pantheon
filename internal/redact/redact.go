package redact

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
)

// Rule defines one canonical secret-detection regex rule shared across router and localai.
type Rule struct {
	ID      string
	Label   string
	Pattern *regexp.Regexp
}

// FileFinding describes one detected secret inside a named file.
type FileFinding struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Rule    string `json:"rule"`
	Snippet string `json:"snippet"`
}

var (
	// Rules is the single canonical secret-detection table for the entire repository.
	Rules = []Rule{
		{ID: "private-key-header", Label: "Private key", Pattern: regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP |[A-Z0-9 ]*)?PRIVATE KEY-----`)},
		{ID: "github-pat", Label: "GitHub token", Pattern: regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b`)},
		{ID: "github-fine-grained-pat", Label: "GitHub token", Pattern: regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}\b`)},
		{ID: "anthropic-api-key", Label: "Anthropic API key", Pattern: regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}\b`)},
		{ID: "openai-or-anthropic-key", Label: "OpenAI API key", Pattern: regexp.MustCompile(`\bsk-(?:proj-)?[A-Za-z0-9_-]{24,}\b`)},
		{ID: "aws-access-key", Label: "AWS access key", Pattern: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
		{ID: "google-api-key", Label: "Google API key", Pattern: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{20,}\b`)},
		{ID: "slack-token", Label: "Slack token", Pattern: regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z-]{16,}\b`)},
		{ID: "onepassword-service-token", Label: "1Password token", Pattern: regexp.MustCompile(`\bops_eyJ[A-Za-z0-9_\-]{30,}\b`)},
		{ID: "onepassword-secret-key", Label: "1Password secret key", Pattern: regexp.MustCompile(`\bA3-[A-Z0-9]{6}-[A-Z0-9]{6}-[A-Z0-9]{5}-[A-Z0-9]{5}-[A-Z0-9]{5}\b`)},
		{ID: "jwt-token", Label: "JWT token", Pattern: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)},
		{ID: "bearer-header", Label: "Bearer token", Pattern: regexp.MustCompile(`(?i)\bAuthorization\s*:\s*Bearer\s+[A-Za-z0-9._~+/=-]{12,}`)},
		{ID: "generic-bearer-literal", Label: "credential value", Pattern: regexp.MustCompile(`(?i)\b(?:api_key|api_secret|access_token|secret_key|password)\s*[:=]\s*["'][A-Za-z0-9_\-\/+]{20,}["']`)},
	}

	redactBearerRe = regexp.MustCompile(`(?i)(authorization\s*:\s*bearer\s+)[A-Za-z0-9._\-]{12,}`)
	// redactTokenRe also matches a token between underscores, as in a Go subtest name
	// where spaces became underscores. Word boundaries would skip it there, and the
	// greedy character classes already end the token. Group 2 is the token.
	redactTokenRe  = regexp.MustCompile(`(^|[^A-Za-z0-9])((?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9_\-]{20,}|AIza[0-9A-Za-z\-_]{20,})`)
	redactAssignRe = regexp.MustCompile(`(?i)((?:api[_-]?key|token|secret|password)["']?\s*[=:]\s*["']?)([A-Za-z0-9._\-+/=]{16,})`)
	entropyAssign  = regexp.MustCompile(`(?i)(?:^|[\s,;({])(?:[a-z0-9_]*_)?(?:password|passwd|pwd|secret|api_key|apikey|token)\s*[:=]\s*["']?([^\s"';,]{12,128})["']?`)
)

// RedactText scrubs credentials and bearer tokens from logs or terminal output.
func RedactText(text string) string {
	out := redactBearerRe.ReplaceAllString(text, "${1}[REDACTED]")
	out = redactTokenRe.ReplaceAllString(out, "${1}[REDACTED_TOKEN]")
	out = redactAssignRe.ReplaceAllString(out, "${1}[REDACTED]")
	return out
}

// Redaction locates the first span RedactText would rewrite.
type Redaction struct {
	Line int
	Rule string
}

// redactionRules names the RedactText patterns in the order RedactText applies them.
var redactionRules = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{"bearer-token", redactBearerRe},
	{"api-token", redactTokenRe},
	{"credential-assignment", redactAssignRe},
}

// FindRedaction reports the earliest span RedactText would rewrite, with its
// 1-based line and rule name. It finds a span exactly when RedactText changes text.
func FindRedaction(text string) (Redaction, bool) {
	first, rule := -1, ""
	for _, r := range redactionRules {
		loc := r.pattern.FindStringSubmatchIndex(text)
		if loc == nil {
			continue
		}
		start := loc[0]
		if r.pattern == redactTokenRe {
			// Group 1 is the separator before the token, which may be a newline.
			start = loc[4]
		}
		if first < 0 || start < first {
			first, rule = start, r.name
		}
	}
	if first < 0 {
		return Redaction{}, false
	}
	return Redaction{Line: strings.Count(text[:first], "\n") + 1, Rule: rule}, true
}

// ScanLabels inspects text and returns deduplicated human-readable secret labels (used by pre-upload OCR/file scan).
func ScanLabels(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(label string) {
		if !seen[label] {
			seen[label] = true
			out = append(out, label)
		}
	}
	for _, r := range Rules {
		if r.ID == "generic-bearer-literal" {
			continue
		}
		if r.Pattern.MatchString(text) {
			add(r.Label)
		}
	}
	for _, m := range entropyAssign.FindAllStringSubmatch(text, 8) {
		if len(m) < 2 {
			continue
		}
		val := strings.TrimSpace(m[1])
		if !IsLikelyPlaceholder(val) && ShannonEntropy(val) >= 3.2 {
			add("credential value")
			break
		}
	}
	return out
}

// ScanFiles inspects a map of relative file paths to contents for leaked credentials in deterministic order.
func ScanFiles(files map[string]string) []FileFinding {
	if len(files) == 0 {
		return nil
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var findings []FileFinding
	for _, p := range paths {
		for idx, line := range strings.Split(files[p], "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			for _, rule := range Rules {
				if rule.ID == "jwt-token" || rule.ID == "bearer-header" {
					continue
				}
				if loc := rule.Pattern.FindStringIndex(line); loc != nil {
					findings = append(findings, FileFinding{
						Path:    p,
						Line:    idx + 1,
						Rule:    rule.ID,
						Snippet: RedactMatch(line, loc[0], loc[1]),
					})
					break
				}
			}
		}
	}
	return findings
}

// FormatFileFindings returns a concise summary of detected file secrets.
func FormatFileFindings(findings []FileFinding) string {
	if len(findings) == 0 {
		return ""
	}
	parts := make([]string, len(findings))
	for i, f := range findings {
		parts[i] = fmt.Sprintf("%s:%d [%s]", f.Path, f.Line, f.Rule)
	}
	return strings.Join(parts, ", ")
}

// RedactMatch redacts the matched slice [start:end] inside line, keeping at most a 6-byte prefix.
func RedactMatch(line string, start, end int) string {
	match := line[start:end]
	prefix := ""
	if len(match) > 6 {
		prefix = match[:6]
	}
	redacted := strings.TrimSpace(line[:start] + prefix + "[REDACTED]" + line[end:])
	if len(redacted) > 120 {
		return redacted[:120]
	}
	return redacted
}

// IsLikelyPlaceholder reports whether v looks like an example/template placeholder value.
func IsLikelyPlaceholder(v string) bool {
	lv := strings.ToLower(strings.TrimSpace(v))
	if strings.HasPrefix(lv, "$") || strings.HasPrefix(lv, "<") || strings.HasPrefix(lv, "{{") {
		return true
	}
	for _, marker := range []string{"example", "changeme", "placeholder", "your_", "your-", "dummy", "redacted", "xxxxxxxx"} {
		if strings.Contains(lv, marker) {
			return true
		}
	}
	return false
}

// ShannonEntropy computes per-rune Shannon entropy in bits.
func ShannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	counts := make(map[rune]float64, len(s))
	total := 0.0
	for _, r := range s {
		counts[r]++
		total++
	}
	ent := 0.0
	for _, c := range counts {
		p := c / total
		ent -= p * math.Log2(p)
	}
	return ent
}
