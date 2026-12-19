package tui

import (
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestResolveRunArgByForgeNumber(t *testing.T) {
	m := Model{
		project: "demo",
		runs: []brain.Run{
			{ID: "run-other", Status: "running"},
			{ID: "run-demo", Status: "running"},
		},
		forgeChanges: []brain.ForgeChange{
			{ID: "chg-other", SpaceID: "other", RunID: "run-other", Number: 12},
			{ID: "chg-demo", SpaceID: "demo", RunID: "run-demo", Number: 12},
		},
	}
	for ref, want := range map[string]string{
		"#12": "run-demo", "12": "run-demo", "other#12": "run-other",
		"chg-other": "run-other", "run-demo": "run-demo", "missing#12": "",
	} {
		got, note := m.resolveRunArg(ref + " keep the tests")
		if got != want || (got != "" && note != "keep the tests") {
			t.Errorf("%s: got %q %q, want run %q", ref, got, note, want)
		}
	}
	m.project = ""
	m.runs = m.runs[:1]
	if got, _ := m.resolveRunArg("#12 keep the tests"); got != "" {
		t.Fatalf("unqualified number targeted a global run: %s", got)
	}
	if got, note := m.resolveRunArg("keep the tests"); got != "run-other" || note != "keep the tests" {
		t.Fatalf("plain note no longer targets the only running change: %q %q", got, note)
	}
}
