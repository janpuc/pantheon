package redact

import (
	"math"
	"regexp"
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
	// jwtTokenRe matches a three segment JWT.
	jwtTokenRe = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)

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
		{ID: "jwt-token", Label: "JWT token", Pattern: jwtTokenRe},
		{ID: "bearer-header", Label: "Bearer token", Pattern: regexp.MustCompile(`(?i)\bAuthorization\s*:\s*Bearer\s+[A-Za-z0-9._~+/=-]{12,}`)},
		{ID: "generic-bearer-literal", Label: "credential value", Pattern: regexp.MustCompile(`(?i)\b(?:api_key|api_secret|access_token|secret_key|password)\s*[:=]\s*["'][A-Za-z0-9_\-\/+]{20,}["']`)},
	}

	redactBearerRe = regexp.MustCompile(`(?i)(authorization\s*:\s*bearer\s+)[A-Za-z0-9._\-]{12,}`)
	// redactTokenRe also matches a token between underscores, as in a Go subtest name
	// where spaces became underscores. Word boundaries would skip it there, and the
	// greedy character classes already end the token. Group 2 is the token.
	redactTokenRe  = regexp.MustCompile(`(^|[^A-Za-z0-9])((?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9_\-]{20,}|AIza[0-9A-Za-z\-_]{20,})`)
	redactAssignRe = regexp.MustCompile(`(?i)((?:api[_-]?key|token|secret|password)["']?\s*[=:]\s*["']?)([A-Za-z0-9._\-+/=]{16,})`)
	// dottedCodeIdentRe matches an unquoted Go or JS selector chain such as
	// srvCfg.Brain.EmbedAPIKey. Those are code references, never credential
	// values, and rewriting them corrupts source files.
	dottedCodeIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)+$`)
	// jwtValueRe matches a JWT shaped value inside a match that reaches past the
	// token itself, so a JWT assigned to a token key is still redacted.
	jwtValueRe    = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	entropyAssign = regexp.MustCompile(`(?i)(?:^|[\s,;({])(?:[a-z0-9_]*_)?(?:password|passwd|pwd|secret|api_key|apikey|token)\s*[:=]\s*["']?([^\s"';,]{12,128})["']?`)
)

// redactionSpan locates the exact byte range one rule replaces inside a match.
type redactionSpan func([]int) (int, int)

// groupSpan replaces capture group n of a match.
func groupSpan(n int) redactionSpan {
	return func(loc []int) (int, int) { return loc[2*n], loc[2*n+1] }
}

// bearerSpan replaces the token that follows the "Authorization: Bearer "
// prefix, so the prefix itself survives redaction.
func bearerSpan(loc []int) (int, int) { return loc[3], loc[1] }

// redactionRule binds one RedactText rule to the span it rewrites. RedactText and
// FindRedaction both walk this table, which keeps the two in lockstep.
type redactionRule struct {
	name    string
	repl    string
	pattern *regexp.Regexp
	span    redactionSpan
	skip    func(string) bool
}

// redactionRules lists the RedactText patterns in the order RedactText applies them.
var redactionRules = []redactionRule{
	{name: "bearer-token", repl: "[REDACTED]", pattern: redactBearerRe, span: bearerSpan},
	{name: "api-token", repl: "[REDACTED_TOKEN]", pattern: redactTokenRe, span: groupSpan(2), skip: skipCodeIdent},
	{name: "credential-assignment", repl: "[REDACTED]", pattern: redactAssignRe, span: groupSpan(2), skip: skipCodeIdent},
}

// RedactText scrubs credentials and bearer tokens from logs or terminal output.
func RedactText(text string) string {
	out := text
	for _, r := range redactionRules {
		out = replaceSpans(out, r)
	}
	return out
}

// skipCodeIdent reports whether a matched value is an unquoted dotted code
// identifier such as srvCfg.Brain.EmbedAPIKey rather than a literal credential.
// A JWT also fits the identifier shape, so the JWT check keeps it redactable.
func skipCodeIdent(value string) bool {
	return dottedCodeIdentRe.MatchString(value) && !jwtValueRe.MatchString(value)
}

// replaceSpans replaces each span the rule selects and preserves every other
// byte of text untouched.
func replaceSpans(text string, rule redactionRule) string {
	var b strings.Builder
	last := 0
	for _, loc := range rule.pattern.FindAllStringSubmatchIndex(text, -1) {
		start, end := rule.span(loc)
		if start < 0 || end < 0 || start < last || start == end {
			continue
		}
		if rule.skip != nil && rule.skip(text[start:end]) {
			continue
		}
		b.WriteString(text[last:start])
		b.WriteString(rule.repl)
		last = end
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

// Redaction locates the first span RedactText would rewrite.
type Redaction struct {
	Line int
	Rule string
}

// FindRedaction reports the earliest span RedactText would rewrite, with its
// 1-based line and rule name. It finds a span exactly when RedactText changes text.
func FindRedaction(text string) (Redaction, bool) {
	first, rule := -1, ""
	for _, r := range redactionRules {
		start := firstRewriteStart(text, r)
		if start < 0 {
			continue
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

// firstRewriteStart returns the offset of the first span RedactText would
// rewrite for rule, or -1 when the rule rewrites nothing in text.
func firstRewriteStart(text string, rule redactionRule) int {
	for _, loc := range rule.pattern.FindAllStringSubmatchIndex(text, -1) {
		start, end := rule.span(loc)
		if start < 0 || end < 0 || start == end {
			continue
		}
		if rule.skip != nil && rule.skip(text[start:end]) {
			continue
		}
		return start
	}
	return -1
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
