package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/usage"
)

func TestWatchAndWakeAndSpareQuotaHarvest(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	b := brain.NewEngine(store, "", "")
	r := router.New(store, "sub/claude/claude-opus-5-5")
	_ = r.SeedDefaultTanks(ctx, "http://gw/v1", nil)
	mgr := NewManager(Manager{
		Brain:   b,
		Router:  r,
		Runtime: &runtime.LocalRuntime{BaseDir: t.TempDir()},
	})

	// 1. Watch & Wake: parked project with after:1ms condition wakes cleanly.
	old := time.Now().UTC().Add(-2 * time.Hour)
	_ = store.UpsertProject(ctx, &brain.Project{
		ID:            "parked-app",
		Name:          "Parked App",
		Stage:         brain.StageParked,
		WakeCondition: "after:1h",
		LastTouchedAt: old,
	})
	woken, err := mgr.EvaluateWakeConditions(ctx, nil)
	if err != nil || len(woken) != 1 || woken[0] != "parked-app" {
		t.Fatalf("expected parked-app to wake, got woken=%v err=%v", woken, err)
	}
	proj, _ := store.GetProject(ctx, "parked-app")
	if proj.Stage != brain.StageShaping || proj.WakeCondition != "" {
		t.Fatalf("expected woken project in shaping stage with cleared condition, got %+v", proj)
	}

	// 2. Spare-Quota Harvest: OFF by default, skips pinned chat pool (claude), alibaba, and 5h-tight chatgpt, runs compaction on expiring eligible pool.
	resetSoon := time.Now().UTC().Add(30 * time.Minute)
	quotas := []usage.PlanQuota{
		{Pool: "claude", Status: usage.StatusOK, EffectiveRemainingPct: 80, EffectiveUsedPct: 20, NextResetAt: &resetSoon},
		{Pool: "chatgpt", Status: usage.StatusOK, EffectiveRemainingPct: 75, EffectiveUsedPct: 25, NextResetAt: &resetSoon},
		{Pool: "alibaba", Status: usage.StatusOK, EffectiveRemainingPct: 90, EffectiveUsedPct: 10, NextResetAt: &resetSoon},
		{Pool: "opencode-go", Status: usage.StatusOK, EffectiveRemainingPct: 95, EffectiveUsedPct: 5, NextResetAt: &resetSoon},
	}
	actionsOff, err := mgr.RunSpareQuotaHarvest(ctx, quotas, false)
	if err != nil || len(actionsOff) != 0 {
		t.Fatalf("expected 0 actions when harvest disabled, got %+v err=%v", actionsOff, err)
	}

	// Enable harvest and seed 10 uncompiled WAL events so compaction triggers.
	pol := DefaultHarvestPolicy()
	pol.Enabled = true
	if _, err := mgr.SaveHarvestPolicy(ctx, pol); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		p, _ := json.Marshal(map[string]any{"text": "harvest note"})
		_ = store.AppendEvent(ctx, &brain.Event{SessionID: "default", ProjectID: "parked-app", Kind: brain.EventUserMsg, Payload: p})
	}
	actionsOn, err := mgr.RunSpareQuotaHarvest(ctx, quotas, false)
	if err != nil || len(actionsOn) == 0 {
		t.Fatalf("expected harvest action, got %+v err=%v", actionsOn, err)
	}
	if actionsOn[0].Pool != "opencode-go" {
		t.Fatalf("expected harvest to skip claude, chatgpt, and alibaba and use opencode-go, got %+v", actionsOn[0])
	}
}
