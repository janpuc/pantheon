package workflow

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/serverconfig"
	"github.com/janpuc/pantheon/internal/usage"
)

func TestSpareQuotaHarvestBindsStartedRunToTriggeringPoolModel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondBundle(w, "Harvest updated main.", map[string]string{"main.go": "package main\n"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	m.WorkerMode = serverconfig.WorkerModeBundle
	m.Forge = nil
	ctx := context.Background()
	pol := DefaultHarvestPolicy()
	pol.Enabled = true
	if _, err := m.SaveHarvestPolicy(ctx, pol); err != nil {
		t.Fatal(err)
	}
	task := &brain.Task{
		ProjectID: "test-space", Title: "Spare maintenance", Brief: "Update main.go",
		Kind: brain.TaskKindMaintenance, Status: brain.TaskStatusReady, Priority: 20,
	}
	if err := m.Brain.Store.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	resetSoon := time.Now().UTC().Add(30 * time.Minute)
	quotas := []usage.PlanQuota{
		{Pool: "claude", Status: usage.StatusOK, EffectiveRemainingPct: 80, EffectiveUsedPct: 20, NextResetAt: &resetSoon},
		{Pool: "chatgpt", Status: usage.StatusOK, EffectiveRemainingPct: 75, EffectiveUsedPct: 25, NextResetAt: &resetSoon},
		{Pool: "alibaba", Status: usage.StatusOK, EffectiveRemainingPct: 90, EffectiveUsedPct: 10, NextResetAt: &resetSoon},
		{Pool: "opencode-go", Status: usage.StatusOK, EffectiveRemainingPct: 95, EffectiveUsedPct: 5, NextResetAt: &resetSoon},
	}
	actions, err := m.RunSpareQuotaHarvest(ctx, quotas, false)
	if err != nil {
		t.Fatalf("RunSpareQuotaHarvest: %v", err)
	}
	var runID, wantModel string
	for _, act := range actions {
		if act.Action == "maintenance_run" {
			runID, wantModel = act.RunID, act.Model
		}
	}
	if runID == "" || wantModel != "opencode-go/title-test" {
		t.Fatalf("harvest did not bind a run to the spare pool model: %+v", actions)
	}
	run, err := m.Brain.Store.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if run.Model != wantModel {
		t.Fatalf("started harvest run model = %q, want %q from triggering opencode-go pool", run.Model, wantModel)
	}
	// Wait for the background worker goroutine to finish before the test store closes.
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		latest, err := m.Brain.Store.GetRun(ctx, runID)
		if err != nil {
			t.Fatalf("GetRun while waiting: %v", err)
		}
		if latest.Status != "queued" && latest.Status != "running" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("harvest run %s did not finish in time", runID)
}
