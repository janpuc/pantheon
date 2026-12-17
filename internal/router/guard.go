package router

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/redact"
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

// GuardViolation describes a deterministic hard-deny rule matched by a command.
type GuardViolation struct {
	Rule    string `json:"rule"`
	Reason  string `json:"reason"`
	Command string `json:"command,omitempty"`
	Message string `json:"message,omitempty"`
}

func (v *GuardViolation) Error() string {
	if v == nil {
		return ""
	}
	if v.Message != "" {
		return v.Message
	}
	return fmt.Sprintf("hard-deny [%s]: %s", v.Rule, v.Reason)
}

// GuardOverride is a single-use Jan authorization for one exact command hash.
type GuardOverride struct {
	Reason      string `json:"reason"`
	CommandHash string `json:"command_hash"`
	Consumed    bool   `json:"consumed,omitempty"`
}

// CommandHash returns the SHA-256 hex digest of the trimmed normalized command.
func CommandHash(cmd string) string { return brain.CommandHash(cmd) }

// CheckCommandWithOverride enforces the hard-deny list and allows one exact command only when
// a scoped, reasoned, unconsumed override matches its normalized SHA-256 hash.
func CheckCommandWithOverride(cmd string, override *GuardOverride) *GuardViolation {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return nil
	}
	for _, rule := range hardDenyRules {
		if !rule.Pattern.MatchString(trimmed) {
			continue
		}
		if override != nil && strings.TrimSpace(override.Reason) != "" && override.CommandHash == CommandHash(trimmed) && !override.Consumed {
			return nil
		}
		return &GuardViolation{Rule: rule.Name, Reason: rule.Reason, Command: trimmed, Message: fmt.Sprintf("hard-deny [%s]: %s", rule.Name, rule.Reason)}
	}
	return nil
}

// CheckCommand enforces the deterministic Go hard-deny list before executing any command.
func CheckCommand(cmd string) error {
	if violation := CheckCommandWithOverride(cmd, nil); violation != nil {
		return violation
	}
	return nil
}

type guardOverrideContextKey struct{}
type guardApprovalContextKey struct{}

// WithGuardOverride attaches a runtime-scoped override to one execution context.
func WithGuardOverride(ctx context.Context, override *GuardOverride) context.Context {
	return context.WithValue(ctx, guardOverrideContextKey{}, override)
}

// GuardOverrideFromContext returns the runtime-scoped override attached to ctx, if any.
func GuardOverrideFromContext(ctx context.Context) *GuardOverride {
	override, _ := ctx.Value(guardOverrideContextKey{}).(*GuardOverride)
	return override
}

// WithGuardApproval marks ctx as pre-authorized for the exact command hash by the durable store.
func WithGuardApproval(ctx context.Context, commandHash string) context.Context {
	return context.WithValue(ctx, guardApprovalContextKey{}, commandHash)
}

// GuardApprovalHash returns the pre-authorized original command hash attached to ctx.
func GuardApprovalHash(ctx context.Context) string {
	hash, _ := ctx.Value(guardApprovalContextKey{}).(string)
	return hash
}

// RedactSecrets scrubs credentials and bearer tokens from text before storing or displaying it.
func RedactSecrets(text string) string {
	return redact.RedactText(text)
}
