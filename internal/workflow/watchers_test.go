//go:build e2e

package workflow

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

func newWatcherTestManager(t *testing.T, models []router.ModelConfig, roles router.RolesConfig) (*Manager, *brain.Store) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "watchers.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r := router.New(store, "")
	if err := r.SeedConfiguredModels(ctx, "http://gw.example/v1", "http://sub.example:9090", models); err != nil {
		t.Fatalf("SeedConfiguredModels: %v", err)
	}
	r.SetRolesConfig(roles)
	m := NewManager(Manager{Brain: brain.NewEngine(store, "", ""), Router: r})
	return m, store
}

func defaultWatcherRoles() ([]router.ModelConfig, router.RolesConfig) {
	models := []router.ModelConfig{
		{ID: "alibaba/token-plan-model", Tier: router.TierWorkhorse},
		{ID: "opencode-go/spare-model", Tier: router.TierWorkhorse},
	}
	roles := router.RolesConfig{
		Code: router.RoleConfig{Primary: "opencode-go/spare-model", Fallbacks: []string{"alibaba/token-plan-model"}},
		Fast: router.RoleConfig{Primary: "opencode-go/spare-model"},
	}
	return models, roles
}

func TestWatcherFingerprintDeduplicationCoalescesFindings(t *testing.T) {
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	ctx := context.Background()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageLive}); err != nil {
		t.Fatal(err)
	}
	w := &brain.Watcher{ID: "watch-live", SpaceID: "space-a", Kind: "live", Enabled: true, EverySec: 60, Config: json.RawMessage(`{"url":"https://app.example.test/healthz"}`)}
	if err := store.UpsertWatcher(ctx, w); err != nil {
		t.Fatal(err)
	}
	m.LiveCheck = func(context.Context, brain.LiveCheck, string) (LiveCheckResult, error) {
		return LiveCheckResult{Healthy: false, Detail: "HTTP 503"}, nil
	}
	var tendCalls int
	m.tendStart = func(ctx context.Context, req tendRequest) (string, error) {
		tendCalls++
		return req.RunInput.RunID, nil
	}
	first, err := m.RunWatcherByID(ctx, w.ID)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	second, err := m.RunWatcherByID(ctx, w.ID)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if first.Action != "fired" || second.Action != "coalesced" || tendCalls != 1 {
		t.Fatalf("dedupe failed: first=%+v second=%+v tendCalls=%d", first, second, tendCalls)
	}
	incidents, err := store.ListIncidents(ctx, "space-a")
	if err != nil || len(incidents) != 1 {
		t.Fatalf("incidents = %+v, %v", incidents, err)
	}
	if incidents[0].Fingerprint != first.Fingerprint || incidents[0].Coalesced != 2 || incidents[0].Attempts != 1 {
		t.Fatalf("unexpected incident: %+v", incidents[0])
	}
	events, err := store.ListEventsAfterSeq(ctx, 0, "space-a", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var watchEvents []map[string]any
	for _, ev := range events {
		if ev.Kind != brain.EventWatchFired {
			continue
		}
		var data map[string]any
		_ = json.Unmarshal(ev.Data, &data)
		watchEvents = append(watchEvents, data)
	}
	if len(watchEvents) != 2 {
		t.Fatalf("watch.fired events = %d, want 2", len(watchEvents))
	}
	if coalesced, _ := watchEvents[1]["coalesced"].(float64); coalesced != 2 {
		t.Fatalf("second watch.fired coalesced = %v, want 2", watchEvents[1]["coalesced"])
	}
}

func TestWatcherMaxAttemptsStopsRetriesAndOpensOneBlockedItem(t *testing.T) {
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	ctx := context.Background()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageLive}); err != nil {
		t.Fatal(err)
	}
	w := &brain.Watcher{ID: "watch-live", SpaceID: "space-a", Kind: "live", Enabled: true, EverySec: 60, MaxAttempts: 2, Config: json.RawMessage(`{"url":"https://app.example.test/healthz"}`)}
	if err := store.UpsertWatcher(ctx, w); err != nil {
		t.Fatal(err)
	}
	m.LiveCheck = func(context.Context, brain.LiveCheck, string) (LiveCheckResult, error) {
		return LiveCheckResult{Healthy: false, Detail: "HTTP 503"}, nil
	}
	tendCalls := 0
	m.tendStart = func(ctx context.Context, req tendRequest) (string, error) {
		tendCalls++
		if err := store.ReleaseIncidentAgent(ctx, req.Fingerprint, req.RunInput.RunID, "open"); err != nil {
			return "", err
		}
		return req.RunInput.RunID, nil
	}
	var actions []string
	for i := 0; i < 4; i++ {
		result, err := m.RunWatcherByID(ctx, w.ID)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		actions = append(actions, result.Action)
	}
	if strings.Join(actions, ",") != "fired,fired,blocked,blocked" {
		t.Fatalf("actions = %v, want fired,fired,blocked,blocked", actions)
	}
	if tendCalls != 2 {
		t.Fatalf("tend agents launched = %d, want 2", tendCalls)
	}
	incidents, err := store.ListIncidents(ctx, "space-a")
	if err != nil || len(incidents) != 1 || incidents[0].Attempts != 2 || incidents[0].State != "blocked" {
		t.Fatalf("incident = %+v, %v", incidents, err)
	}
	blocked, err := store.ListOpenBlockedItems(ctx, "space-a")
	if err != nil || len(blocked) != 1 {
		t.Fatalf("open Blocked items = %+v, %v", blocked, err)
	}
	if blocked[0].Kind != "watcher_incident" || blocked[0].Resume == "" || strings.Contains(blocked[0].Resume, "\n") {
		t.Fatalf("blocked item missing one-line resume point: %+v", blocked[0])
	}
}

func TestTendNeverPicksAlibaba(t *testing.T) {
	ctx := context.Background()
	models := []router.ModelConfig{
		{ID: "alibaba/token-plan-model", Tier: router.TierWorkhorse},
		{ID: "opencode-go/spare-model", Tier: router.TierWorkhorse},
	}
	roles := router.RolesConfig{
		Code: router.RoleConfig{Primary: "alibaba/token-plan-model", Fallbacks: []string{"opencode-go/spare-model"}},
	}
	m, _ := newWatcherTestManager(t, models, roles)
	model, err := m.resolveBackgroundModel(ctx, "tend", "space-a")
	if err != nil || model != "opencode-go/spare-model" || strings.HasPrefix(model, "alibaba/") {
		t.Fatalf("resolveBackgroundModel = %q, %v", model, err)
	}
	solo, _ := newWatcherTestManager(t, []router.ModelConfig{{ID: "alibaba/token-plan-model", Tier: router.TierWorkhorse}}, router.RolesConfig{
		Code: router.RoleConfig{Primary: "alibaba/token-plan-model"},
	})
	if model, err := solo.resolveBackgroundModel(ctx, "tend", "space-a"); err == nil || model != "" {
		t.Fatalf("tend selected Alibaba or empty without error: %q, %v", model, err)
	}
	override, _ := newWatcherTestManager(t, models, router.RolesConfig{
		Code:              router.RoleConfig{Primary: "alibaba/token-plan-model"},
		BackgroundAllowed: map[string]bool{"alibaba": true},
	})
	if model, err := override.resolveBackgroundModel(ctx, "tend", "space-a"); err == nil || model == "alibaba/token-plan-model" {
		t.Fatalf("explicit Alibaba override escaped tend hard block: %q, %v", model, err)
	}
}

func TestScheduleWatcherFiresOncePerSlot(t *testing.T) {
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	ctx := context.Background()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageLive}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	nextAt := now.Add(-time.Minute)
	w := &brain.Watcher{ID: "watch-schedule", SpaceID: "space-a", Kind: "schedule", Enabled: true, EverySec: 3600, NextAt: &nextAt, Config: json.RawMessage(`{"prompt":"Review the release checklist"}`)}
	if err := store.UpsertWatcher(ctx, w); err != nil {
		t.Fatal(err)
	}
	var tendCalls int
	m.tendStart = func(ctx context.Context, req tendRequest) (string, error) {
		tendCalls++
		return req.RunInput.RunID, nil
	}
	results, err := m.RunDueWatchers(ctx, now)
	if err != nil || len(results) != 1 || results[0].Action != "fired" {
		t.Fatalf("first schedule tick = %+v, %v", results, err)
	}
	// Rewind next_at to the same due slot and tick again. The slot fingerprint dedupes the run.
	w.NextAt = &nextAt
	if err := store.UpsertWatcher(ctx, w); err != nil {
		t.Fatal(err)
	}
	results, err = m.RunDueWatchers(ctx, now)
	if err != nil || len(results) != 1 || results[0].Action != "coalesced" || results[0].Fingerprint != firstFingerprint(results) {
		t.Fatalf("duplicate schedule slot = %+v, %v", results, err)
	}
	if tendCalls != 1 {
		t.Fatalf("duplicate schedule slot launched %d tend agents, want 1", tendCalls)
	}
	// The next hourly slot fires a fresh run.
	if err := store.AdvanceWatcherNextAt(ctx, w.ID, now.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	results, err = m.RunDueWatchers(ctx, now.Add(45*time.Minute))
	if err != nil || len(results) != 1 || results[0].Action != "fired" {
		t.Fatalf("next schedule slot = %+v, %v", results, err)
	}
	if tendCalls != 2 {
		t.Fatalf("tend calls after next slot = %d, want 2", tendCalls)
	}
}

func firstFingerprint(results []WatcherTickResult) string {
	if len(results) == 0 {
		return ""
	}
	return results[0].Fingerprint
}
