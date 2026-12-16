package usage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestLegacyGooglePoolKeepsAggregateAndUnscopedWindows(t *testing.T) {
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	q := PlanQuota{Pool: "google", Status: StatusOK, Windows: []QuotaWindow{
		{Label: "week", RemainingPct: 8, UsedPct: 92, ModelScope: "gemini"},
		{Label: "5h", RemainingPct: 60, UsedPct: 40},
	}}
	buckets := splitGoogleQuota(q, now)
	aggregate, ok := buckets["google"]
	if !ok {
		t.Fatalf("aggregate pool missing: %+v", buckets)
	}
	if len(aggregate.Windows) != 2 {
		t.Fatalf("aggregate dropped windows: %+v", aggregate.Windows)
	}
	rem, _, matched := EffectiveForModel(aggregate, "sub/agy/unknown-alias", now)
	if rem != 8 || len(matched) != 2 {
		t.Fatalf("alias reading = %v with %d windows", rem, len(matched))
	}
	gemini := buckets["google-gemini"]
	if len(gemini.Windows) != 2 || gemini.EffectiveRemainingPct != 8 {
		t.Fatalf("unscoped window dropped from the Gemini bucket: %+v", gemini)
	}
	claude := buckets["google-claude-gpt"]
	if len(claude.Windows) != 1 || claude.Windows[0].Label != "5h" || claude.EffectiveRemainingPct != 60 {
		t.Fatalf("unscoped window dropped from the Claude and GPT bucket: %+v", claude)
	}
}

func TestManagerKeepsAggregateReadingForLegacyGooglePool(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "pantheon.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()
	if err := store.UpsertTank(ctx, &brain.Tank{
		ID: "sub-agy-unknown-alias", LogicalModel: "sub/agy/unknown-alias",
		EngineAdapter: "acp", CostTier: "included", RemainingPct: 100, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertTank: %v", err)
	}
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	mgr := NewManager(Config{Store: store, SubRunnerURL: "http://sub-runner.test"})
	mgr.nowFn = func() time.Time { return now }
	mgr.probeMinimaxFn = func(context.Context) PlanQuota { return PlanQuota{Pool: "minimax", Status: StatusUnconfigured} }
	mgr.probeOpencodeFn = func(context.Context) PlanQuota { return PlanQuota{Pool: "opencode-go", Status: StatusUnconfigured} }
	mgr.fetchSubFn = func(context.Context) (map[string]PlanQuota, error) {
		return map[string]PlanQuota{
			"google": {
				Pool: "google", Status: StatusOK,
				Windows: []QuotaWindow{{Label: "week", RemainingPct: 12, UsedPct: 88}},
			},
		}, nil
	}
	snap := mgr.Refresh(ctx)
	aggregate, ok := snap["google"]
	if !ok || aggregate.EffectiveRemainingPct != 12 {
		t.Fatalf("aggregate reading missing: %+v", snap)
	}
	tanks, err := store.ListTanks(ctx)
	if err != nil || len(tanks) != 1 || tanks[0].RemainingPct != 12 {
		t.Fatalf("legacy pool tank not updated: %+v (%v)", tanks, err)
	}
}

func TestManagerSynthesizesAggregateWhenRunnerReportsOnlySplitBuckets(t *testing.T) {
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	mgr := NewManager(Config{SubRunnerURL: "http://sub-runner.test"})
	mgr.nowFn = func() time.Time { return now }
	mgr.probeMinimaxFn = func(context.Context) PlanQuota { return PlanQuota{Pool: "minimax", Status: StatusUnconfigured} }
	mgr.probeOpencodeFn = func(context.Context) PlanQuota { return PlanQuota{Pool: "opencode-go", Status: StatusUnconfigured} }
	mgr.fetchSubFn = func(context.Context) (map[string]PlanQuota, error) {
		return map[string]PlanQuota{
			"google-gemini": {
				Pool: "google-gemini", Status: StatusOK,
				Windows: []QuotaWindow{{Label: "week", RemainingPct: 8, UsedPct: 92}},
			},
			"google-claude-gpt": {
				Pool: "google-claude-gpt", Status: StatusOK,
				Windows: []QuotaWindow{{Label: "week", RemainingPct: 40, UsedPct: 60}},
			},
		}, nil
	}
	snap := mgr.Refresh(context.Background())
	aggregate, ok := snap["google"]
	if !ok || aggregate.Status != StatusOK || aggregate.EffectiveRemainingPct != 8 || len(aggregate.Windows) != 1 {
		t.Fatalf("aggregate reading not synthesized: %+v", snap)
	}
}
