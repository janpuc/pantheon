package localai

import (
	"regexp"
	"strings"
)

var (
	destructivePatterns = []struct {
		re    *regexp.Regexp
		gloss string
	}{
		{regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f|\brm\s+-[a-z]*f[a-z]*r|\brm\s+--recursive\b`), "recursively force deletes files"},
		{regexp.MustCompile(`(?i)\bgit\s+reset\s+--hard\b`), "discards uncommitted git changes"},
		{regexp.MustCompile(`(?i)\bgit\s+push\b.*(\s--force\b|\s-f\b|\s--force-with-lease\b)`), "force pushes git history"},
		{regexp.MustCompile(`(?i)\bgit\s+clean\s+-[a-z]*f`), "deletes untracked workspace files"},
		{regexp.MustCompile(`(?i)\bgit\s+branch\s+-D\b`), "force deletes git branch"},
		{regexp.MustCompile(`(?i)\bkubectl\s+delete\b`), "deletes Kubernetes resources"},
		{regexp.MustCompile(`(?i)\bflux\s+delete\b`), "deletes Flux resources"},
		{regexp.MustCompile(`(?i)\bhelm\s+(uninstall|delete)\b`), "uninstalls Helm release"},
		{regexp.MustCompile(`(?i)\b(drop\s+table|drop\s+database|truncate\s+table)\b`), "drops database objects"},
		{regexp.MustCompile(`(?i)\bdd\s+.*\bof=/dev/`), "writes raw bytes to disk"},
		{regexp.MustCompile(`(?i)\b(mkfs(\.[a-z0-9]+)?|wipefs|fdisk|parted)\b`), "formats or wipes disk"},
		{regexp.MustCompile(`(?i)\b(shutdown|reboot|poweroff|halt)\b`), "reboots or powers off host"},
		{regexp.MustCompile(`(?i)\bchmod\s+-R\s+777\s+/`), "opens recursive root permissions"},
		{regexp.MustCompile(`(?i)\bfind\b.*\s-delete\b`), "deletes matching files"},
	}

	mutatingPatterns = []struct {
		re    *regexp.Regexp
		gloss string
	}{
		{regexp.MustCompile(`(?i)\bgit\s+commit\b`), "commits staged git changes"},
		{regexp.MustCompile(`(?i)\bgit\s+push\b`), "pushes commits to remote"},
		{regexp.MustCompile(`(?i)\bgit\s+(checkout|switch|merge|rebase|cherry-pick|stash|pull|apply|add)\b`), "updates git working tree"},
		{regexp.MustCompile(`(?i)\b(npm|pnpm|yarn|bun)\s+(install|i|add|remove|update|upgrade)\b`), "modifies Node dependencies"},
		{regexp.MustCompile(`(?i)\b(pip|pip3|uv)\s+(install|uninstall)\b`), "modifies Python packages"},
		{regexp.MustCompile(`(?i)\bgo\s+(get|mod\s+tidy)\b`), "updates Go module dependencies"},
		{regexp.MustCompile(`(?i)\b(brew|apt|apt-get|apk|dnf|yum)\s+(install|upgrade|remove|uninstall)\b`), "changes system packages"},
		{regexp.MustCompile(`(?i)\bkubectl\s+(apply|patch|edit|replace|create|scale|rollout\s+restart|cordon|drain|taint|label|annotate)\b`), "modifies Kubernetes cluster state"},
		{regexp.MustCompile(`(?i)\bhelm\s+(upgrade|install|rollback)\b`), "deploys or updates Helm release"},
		{regexp.MustCompile(`(?i)\bflux\s+(reconcile|suspend|resume)\b`), "triggers Flux reconciliation"},
		{regexp.MustCompile(`(?i)\b(rm|mv|cp|mkdir|rmdir|touch|chmod|chown|ln|tee)\b`), "modifies local filesystem"},
		{regexp.MustCompile(`(?i)\bsed\s+-i\b`), "edits file in place"},
		{regexp.MustCompile(`(?i)\bdocker\s+(run|rm|rmi|stop|kill|prune|push)\b`), "changes container state"},
		{regexp.MustCompile(`(?i)\bgh\s+pr\s+(create|merge|close)\b`), "modifies GitHub pull request"},
	}

	readOnlyPrefixes = []struct {
		prefix string
		gloss  string
	}{
		{"git status", "inspects git workspace status"},
		{"git diff", "shows git diff"},
		{"git log", "shows git commit history"},
		{"git show", "shows git object details"},
		{"git branch", "lists git branches"},
		{"git rev-parse", "resolves git ref"},
		{"kubectl get", "lists Kubernetes resources"},
		{"kubectl describe", "describes Kubernetes resource"},
		{"kubectl logs", "reads Kubernetes pod logs"},
		{"kubectl top", "shows Kubernetes resource usage"},
		{"helm template", "renders Helm templates locally"},
		{"helm lint", "lints Helm chart"},
		{"helm list", "lists installed Helm releases"},
		{"helm status", "checks Helm release status"},
		{"flux get", "lists Flux resources"},
		{"flux logs", "reads Flux controller logs"},
		{"go test", "runs Go unit tests"},
		{"go vet", "checks Go static analysis"},
		{"go list", "lists Go packages"},
		{"go version", "prints Go version"},
		{"ls", "lists directory contents"},
		{"rg", "searches files with ripgrep"},
		{"grep", "searches text patterns"},
		{"find", "searches directory entries"},
		{"cat", "prints file contents"},
		{"head", "prints first file lines"},
		{"tail", "prints trailing file lines"},
		{"wc", "counts lines and words"},
		{"pwd", "prints working directory"},
		{"which", "locates executable path"},
		{"echo", "prints text to output"},
		{"stat", "inspects file metadata"},
		{"file", "checks file type"},
		{"du", "checks disk usage"},
		{"df", "checks filesystem free space"},
		{"uname", "prints system info"},
		{"date", "prints current date"},
		{"ps", "lists running processes"},
		{"env", "lists environment variables"},
		{"gh pr view", "views pull request details"},
		{"gh pr list", "lists pull requests"},
		{"gh run list", "lists workflow runs"},
		{"gh run view", "views workflow run status"},
	}
)

// ClassifyCommandFast evaluates a shell command in 0ms using deterministic safety rules.
// The second return value (authoritative) is true when the deterministic rule is unambiguous
// and does not require async LLM refinement.
func ClassifyCommandFast(command string) (CommandRisk, bool) {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return CommandRisk{Risk: RiskReadOnly, Gloss: "empty command", Authoritative: true}, true
	}

	// 1. Always check destructive rules first, even inside pipes/chains.
	for _, pat := range destructivePatterns {
		if pat.re.MatchString(trimmed) {
			return CommandRisk{Risk: RiskDestructive, Gloss: pat.gloss, Authoritative: true}, true
		}
	}

	hasCompound := strings.ContainsAny(trimmed, "|;&`") || strings.Contains(trimmed, "$(")
	hasRedirect := strings.Contains(trimmed, ">")

	// 2. Check mutating patterns.
	for _, pat := range mutatingPatterns {
		if pat.re.MatchString(trimmed) {
			auth := !hasCompound
			return CommandRisk{Risk: RiskMutating, Gloss: pat.gloss, Authoritative: auth}, auth
		}
	}
	if hasRedirect {
		return CommandRisk{Risk: RiskMutating, Gloss: "writes output to file", Authoritative: !hasCompound}, !hasCompound
	}

	// 3. Check safe read-only prefixes (only authoritative when not chained with arbitrary commands).
	lower := strings.ToLower(trimmed)
	for _, rp := range readOnlyPrefixes {
		if lower == rp.prefix || strings.HasPrefix(lower, rp.prefix+" ") || strings.HasPrefix(lower, rp.prefix+"\t") {
			if hasCompound {
				// Pure read-only pipe to grep/head/tail/wc/sort/jq is still read-only.
				if isPureReadOnlyPipe(trimmed) {
					return CommandRisk{Risk: RiskReadOnly, Gloss: rp.gloss, Authoritative: true}, true
				}
				return CommandRisk{Risk: RiskMutating, Gloss: "runs piped shell command", Authoritative: false}, false
			}
			return CommandRisk{Risk: RiskReadOnly, Gloss: rp.gloss, Authoritative: true}, true
		}
	}

	// 4. Unknown / custom script or compound command -> default cautious mutating and request async refinement.
	return CommandRisk{Risk: RiskMutating, Gloss: "runs local shell command", Authoritative: false}, false
}

func isPureReadOnlyPipe(cmd string) bool {
	if strings.ContainsAny(cmd, ";&`>") || strings.Contains(cmd, "$(") {
		return false
	}
	segs := strings.Split(cmd, "|")
	for i := 1; i < len(segs); i++ {
		seg := strings.ToLower(strings.TrimSpace(segs[i]))
		if seg == "" {
			return false
		}
		ok := false
		for _, safe := range []string{"grep", "rg", "head", "tail", "wc", "sort", "uniq", "cut", "awk", "jq", "tr", "less", "cat"} {
			if seg == safe || strings.HasPrefix(seg, safe+" ") {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

// NormalizeRiskLevel maps free-form model risk strings into canonical RiskLevel values.
func NormalizeRiskLevel(raw string) RiskLevel {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "read-only", "readonly", "read_only", "safe":
		return RiskReadOnly
	case "destructive", "danger", "dangerous", "high":
		return RiskDestructive
	default:
		return RiskMutating
	}
}
