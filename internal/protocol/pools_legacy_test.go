package protocol

import (
	"context"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
)

func TestDescribePoolsHidesTheAggregateGooglePoolOnceSplit(t *testing.T) {
	store, err := brain.OpenStore(context.Background(), brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{Router: router.New(store, "")}
	pools := func(snap map[string]usage.PlanQuota) map[string]bool {
		got := map[string]bool{}
		for _, q := range s.describePools(snap, nil, "") {
			got[q.Pool] = true
		}
		return got
	}
	split := pools(map[string]usage.PlanQuota{
		"google":            {Pool: "google"},
		"google-gemini":     {Pool: "google-gemini"},
		"google-claude-gpt": {Pool: "google-claude-gpt"},
		"claude":            {Pool: "claude"},
	})
	if split["google"] || !split["google-gemini"] || !split["google-claude-gpt"] || !split["claude"] {
		t.Fatalf("split pools = %v, want the aggregate hidden and the rest kept", split)
	}
	if legacy := pools(map[string]usage.PlanQuota{"google": {Pool: "google"}}); !legacy["google"] {
		t.Fatalf("an older runner that only reports the aggregate must keep it, got %v", legacy)
	}
}

func TestDescribePoolsKeepsDistinctGooglePoolLabels(t *testing.T) {
	store, err := brain.OpenStore(context.Background(), brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{Router: router.New(store, "")}
	pools := s.describePools(map[string]usage.PlanQuota{
		"google-gemini": {
			Pool: "google-gemini", Status: usage.StatusOK,
			Windows: []usage.QuotaWindow{{Label: "week", RemainingPct: 20, UsedPct: 80}},
		},
		"google-claude-gpt": {
			Pool: "google-claude-gpt", Status: usage.StatusOK,
			Windows: []usage.QuotaWindow{{Label: "week", RemainingPct: 40, UsedPct: 60}},
		},
		"google-ai-ultra": {
			Pool: "google-ai-ultra", Plan: "ultra-pi", Status: usage.StatusOK,
			EffectiveRemainingPct: 100,
		},
	}, nil, "")
	labels := map[string]string{}
	for _, q := range pools {
		labels[q.Pool] = q.Label
	}
	want := map[string]string{
		"google-gemini":     "Google AI Ultra (agy), Gemini",
		"google-claude-gpt": "Google AI Ultra (agy), Claude and GPT",
		"google-ai-ultra":   "Google AI Ultra (Pi per-user)",
	}
	for pool, label := range want {
		if labels[pool] != label {
			t.Fatalf("label for %s = %q, want %q (all labels %v)", pool, labels[pool], label, labels)
		}
	}
}
