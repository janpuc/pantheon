package workflow

import (
	"strings"
	"testing"
)

func TestDeriveAgentNameProducesReadableSlugs(t *testing.T) {
	cases := map[string]string{
		"Fix CI":                     "fix-ci",
		"Polish the stream":          "polish-stream",
		"Add dark mode":              "add-dark-mode",
		"Update the README docs.":    "update-readme-docs",
		"   ":                        "agent-task",
		"01ARZ3NDEKTSV4RRFFQ69G5FAV": "agent-task",
		"refactor":                   "refactor-task",
	}
	for intent, want := range cases {
		if got := DeriveAgentName(intent, nil); got != want {
			t.Errorf("DeriveAgentName(%q) = %q, want %q", intent, got, want)
		}
	}
	long := DeriveAgentName("Implement comprehensive realtime observability dashboards for cluster workloads", nil)
	if len(long) > maxAgentNameLen || strings.Contains(long, "--") || strings.TrimSpace(long) != long {
		t.Fatalf("long name is not bounded or clean: %q (%d)", long, len(long))
	}
}

func TestDeriveAgentNameCollisionSuffixes(t *testing.T) {
	if got := DeriveAgentName("Fix CI", []string{"fix-ci"}); got != "fix-ci-2" {
		t.Fatalf("first collision = %q, want fix-ci-2", got)
	}
	if got := DeriveAgentName("Fix CI", []string{"fix-ci", "fix-ci-2"}); got != "fix-ci-3" {
		t.Fatalf("second collision = %q, want fix-ci-3", got)
	}
	longBase := DeriveAgentName("Implement comprehensive realtime observability dashboards", nil)
	collided := DeriveAgentName("Implement comprehensive realtime observability dashboards", []string{longBase})
	if len(collided) > maxAgentNameLen || !strings.HasSuffix(collided, "-2") {
		t.Fatalf("collision suffix exceeded limit or missing: %q (%d)", collided, len(collided))
	}
}

func TestDeriveAgentNameNeverUsesRawULIDOrCode(t *testing.T) {
	raw := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	got := DeriveAgentName("Worker "+raw, nil)
	if strings.Contains(strings.ToLower(got), strings.ToLower(raw)) || got == raw {
		t.Fatalf("derived name leaked raw ULID: %q", got)
	}
	for _, part := range strings.Split(got, "-") {
		if len(part) == 3 && isAllDigits(part) {
			t.Fatalf("random 3-letter numeric code in name %q", got)
		}
	}
}
