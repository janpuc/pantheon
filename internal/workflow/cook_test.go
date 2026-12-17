package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
)

type recordingNotifier struct {
	calls int
	title string
	body  string
}

func (n *recordingNotifier) Notify(_ context.Context, title, message, _ string) error {
	n.calls++
	n.title, n.body = title, message
	return nil
}

func setCookQuota(m *Manager, quota *usage.PlanQuota) {
	m.Router.SetQuotaLookup(func(pool string) (usage.PlanQuota, bool) {
		if pool != "opencode-go" {
			return usage.PlanQuota{}, false
		}
		return *quota, true
	})
}

func TestOvernightCookBoundedIterationsAndReveal(t *testing.T) {
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	ctx := context.Background()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	quota := usage.PlanQuota{Pool: "opencode-go", Status: usage.StatusOK, EffectiveUsedPct: 20, EffectiveRemainingPct: 80}
	setCookQuota(m, &quota)
	var requests []cookIterationRequest
	m.cookStep = func(_ context.Context, req cookIterationRequest) (cookIterationOutcome, error) {
		requests = append(requests, req)
		return cookIterationOutcome{
			RunID: "run-cook", Shipped: fmt.Sprintf("Shipped iteration %d", req.Iteration),
			Preview: "/preview/cook/", InputTokens: 100, OutputTokens: 40, CostUSD: 0.02,
		}, nil
	}
	reveal, err := m.StartOvernightCook(ctx, CookInput{
		SpaceID: "space-a", Goal: "Polish onboarding", MaxRuns: 2, MaxPoolUsedPct: 40,
		UntilAt: time.Now().UTC().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("StartOvernightCook: %v", err)
	}
	if len(requests) != 2 {
		t.Fatalf("cook iterations = %d, want 2", len(requests))
	}
	if requests[0].Iteration != 1 || requests[1].Iteration != 2 || requests[0].Model != "opencode-go/spare-model" {
		t.Fatalf("unexpected cook requests: %+v", requests)
	}
	if len(reveal.Shipped) != 2 || len(reveal.Previews) != 2 || len(reveal.RolledBack) != 0 {
		t.Fatalf("unexpected reveal: %+v", reveal)
	}
	if reveal.QuotaSpent.Tokens != 280 || reveal.QuotaSpent.CostUSD < 0.039 {
		t.Fatalf("unexpected quota spent: %+v", reveal.QuotaSpent)
	}
	if reveal.MythDiscovery != "" || reveal.Summary == "" {
		t.Fatalf("reveal summary/myth = %+v", reveal)
	}
	events, err := store.ListEventsAfterSeq(ctx, 0, "space-a", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	revealEvents := 0
	for _, ev := range events {
		if ev.Kind == brain.EventMsgReveal {
			revealEvents++
		}
	}
	if revealEvents != 1 {
		t.Fatalf("msg.reveal events = %d, want exactly 1", revealEvents)
	}
	latest, err := m.LatestMorningReveal(ctx, "space-a")
	if err != nil || latest == nil || latest.Summary != reveal.Summary || len(latest.Shipped) != 2 {
		t.Fatalf("LatestMorningReveal = %+v, %v", latest, err)
	}
}

func TestOvernightCookStopsAtQuotaCeiling(t *testing.T) {
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	ctx := context.Background()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	quota := usage.PlanQuota{Pool: "opencode-go", Status: usage.StatusOK, EffectiveUsedPct: 30, EffectiveRemainingPct: 70}
	setCookQuota(m, &quota)
	calls := 0
	m.cookStep = func(_ context.Context, req cookIterationRequest) (cookIterationOutcome, error) {
		calls++
		quota.EffectiveUsedPct = 45
		return cookIterationOutcome{RunID: "run-1", Shipped: "Shipped first iteration", InputTokens: 50, OutputTokens: 10}, nil
	}
	reveal, err := m.StartOvernightCook(ctx, CookInput{SpaceID: "space-a", Goal: "Try everything", MaxRuns: 5, MaxPoolUsedPct: 40})
	if err != nil {
		t.Fatalf("StartOvernightCook: %v", err)
	}
	if calls != 1 {
		t.Fatalf("cook iterations = %d, want 1 before quota ceiling", calls)
	}
	if len(reveal.Shipped) != 1 || len(reveal.ParkedNotes) == 0 {
		t.Fatalf("reveal did not note the quota ceiling stop: %+v", reveal)
	}
	foundCeiling := false
	for _, note := range reveal.ParkedNotes {
		if strings.Contains(note, "40% pool quota ceiling") {
			foundCeiling = true
		}
	}
	if !foundCeiling {
		t.Fatalf("parked notes = %v", reveal.ParkedNotes)
	}
	if reveal.QuotaSpent.PoolUsedPct["opencode-go"] < 15 {
		t.Fatalf("pool usage delta missing: %+v", reveal.QuotaSpent)
	}
	// Already over the ceiling means zero work.
	quota.EffectiveUsedPct = 60
	calls = 0
	reveal2, err := m.StartOvernightCook(ctx, CookInput{SpaceID: "space-a", Goal: "Already full", MaxRuns: 3, MaxPoolUsedPct: 40})
	if err != nil || calls != 0 || len(reveal2.Shipped) != 0 {
		t.Fatalf("already-over-ceiling cook = %+v, calls=%d, err=%v", reveal2, calls, err)
	}
}

func TestOvernightCookZeroWorkWhenQuotaUnknown(t *testing.T) {
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	ctx := context.Background()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	m.cookStep = func(context.Context, cookIterationRequest) (cookIterationOutcome, error) {
		calls++
		return cookIterationOutcome{}, nil
	}
	if _, err := m.StartOvernightCook(ctx, CookInput{SpaceID: "space-a", Goal: "Unknown quota"}); err == nil {
		t.Fatal("cook ran without a known quota source")
	}
	m.Router.SetQuotaLookup(func(string) (usage.PlanQuota, bool) { return usage.PlanQuota{}, false })
	if _, err := m.StartOvernightCook(ctx, CookInput{SpaceID: "space-a", Goal: "Unknown quota"}); err == nil {
		t.Fatal("cook ran with an unknown quota reading")
	}
	if calls != 0 {
		t.Fatalf("cook iterations = %d, want 0 when quota is unknown", calls)
	}
}

func TestOvernightCookNeverUsesAlibaba(t *testing.T) {
	ctx := context.Background()
	models := []router.ModelConfig{
		{ID: "alibaba/token-plan-model", Tier: router.TierWorkhorse},
		{ID: "opencode-go/spare-model", Tier: router.TierWorkhorse},
	}
	roles := router.RolesConfig{Code: router.RoleConfig{Primary: "alibaba/token-plan-model", Fallbacks: []string{"opencode-go/spare-model"}}}
	m, store := newWatcherTestManager(t, models, roles)
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	quota := usage.PlanQuota{Pool: "opencode-go", Status: usage.StatusOK, EffectiveUsedPct: 10, EffectiveRemainingPct: 90}
	setCookQuota(m, &quota)
	var picked []string
	m.cookStep = func(_ context.Context, req cookIterationRequest) (cookIterationOutcome, error) {
		picked = append(picked, req.Model)
		return cookIterationOutcome{RunID: "run"}, nil
	}
	if _, err := m.StartOvernightCook(ctx, CookInput{SpaceID: "space-a", Goal: "Cook safely", MaxRuns: 1}); err != nil {
		t.Fatalf("StartOvernightCook: %v", err)
	}
	if len(picked) != 1 || picked[0] != "opencode-go/spare-model" || strings.HasPrefix(picked[0], "alibaba/") {
		t.Fatalf("cook selected models = %v", picked)
	}
	solo, soloStore := newWatcherTestManager(t, []router.ModelConfig{{ID: "alibaba/token-plan-model", Tier: router.TierWorkhorse}}, router.RolesConfig{
		Code: router.RoleConfig{Primary: "alibaba/token-plan-model"},
	})
	if err := soloStore.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	alibabaQuota := usage.PlanQuota{Pool: "alibaba", Status: usage.StatusOK, EffectiveUsedPct: 5, EffectiveRemainingPct: 95}
	solo.Router.SetQuotaLookup(func(string) (usage.PlanQuota, bool) { return alibabaQuota, true })
	soloCalls := 0
	solo.cookStep = func(context.Context, cookIterationRequest) (cookIterationOutcome, error) {
		soloCalls++
		return cookIterationOutcome{}, nil
	}
	if _, err := solo.StartOvernightCook(ctx, CookInput{SpaceID: "space-a", Goal: "No alibaba"}); err == nil || soloCalls != 0 {
		t.Fatalf("Alibaba-only cook = err %v calls %d", err, soloCalls)
	}
	override, overrideStore := newWatcherTestManager(t, models, router.RolesConfig{
		Code:              router.RoleConfig{Primary: "alibaba/token-plan-model"},
		BackgroundAllowed: map[string]bool{"alibaba": true},
	})
	if err := overrideStore.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	override.Router.SetQuotaLookup(func(pool string) (usage.PlanQuota, bool) {
		if pool == "alibaba" {
			return alibabaQuota, true
		}
		return quota, true
	})
	if _, err := override.StartOvernightCook(ctx, CookInput{SpaceID: "space-a", Goal: "No override"}); err == nil {
		t.Fatal("explicit Alibaba background override escaped cook hard block")
	}
}

func TestOvernightCookMorningRevealSynthesisWithParkNoticesAndPush(t *testing.T) {
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	ctx := context.Background()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	quota := usage.PlanQuota{Pool: "opencode-go", Status: usage.StatusOK, EffectiveUsedPct: 15, EffectiveRemainingPct: 85}
	setCookQuota(m, &quota)
	if err := m.saveParkNotices(ctx, []ParkNotice{{SpaceID: "old-space", Name: "Old Space", Note: "Parked Old Space quietly after 14 days.", Reversible: true}}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetMeta(ctx, "myth_discovery_latest", "Found a lighter OCI builder"); err != nil {
		t.Fatal(err)
	}
	iteration := 0
	m.cookStep = func(_ context.Context, req cookIterationRequest) (cookIterationOutcome, error) {
		iteration++
		if iteration == 1 {
			return cookIterationOutcome{RunID: "run-1", Shipped: "Added dark mode", Preview: "/preview/run-1/", InputTokens: 200, OutputTokens: 80}, nil
		}
		return cookIterationOutcome{RunID: "run-2", RolledBack: "Reverted a bad migration"}, nil
	}
	notifier := &recordingNotifier{}
	m.Notifier = notifier
	reveal, err := m.StartOvernightCook(ctx, CookInput{SpaceID: "space-a", Goal: "Ship polish", MaxRuns: 2})
	if err != nil {
		t.Fatalf("StartOvernightCook: %v", err)
	}
	if len(reveal.Shipped) != 1 || reveal.Shipped[0] != "Added dark mode" {
		t.Fatalf("shipped = %v", reveal.Shipped)
	}
	if len(reveal.Previews) != 1 || reveal.Previews[0] != "/preview/run-1/" {
		t.Fatalf("previews = %v", reveal.Previews)
	}
	if len(reveal.RolledBack) != 1 || reveal.RolledBack[0] != "Reverted a bad migration" {
		t.Fatalf("rolled_back = %v", reveal.RolledBack)
	}
	if len(reveal.ParkedNotes) != 1 || reveal.ParkedNotes[0] != "Parked Old Space quietly after 14 days." {
		t.Fatalf("parked_notes = %v", reveal.ParkedNotes)
	}
	if reveal.MythDiscovery != "Found a lighter OCI builder" {
		t.Fatalf("myth_discovery = %q", reveal.MythDiscovery)
	}
	if reveal.QuotaSpent.Tokens != 280 || reveal.Summary == "" {
		t.Fatalf("reveal quota/summary = %+v", reveal)
	}
	if notifier.calls != 1 || notifier.title != "Morning Reveal" || notifier.body != reveal.Summary {
		t.Fatalf("push notifications = %+v", notifier)
	}
	notices, err := m.loadParkNotices(ctx)
	if err != nil || len(notices) != 0 {
		t.Fatalf("park notices were not consumed by reveal: %+v, %v", notices, err)
	}
	raw, err := store.GetMeta(ctx, "momentum_park_notices")
	if err != nil || raw != "[]" {
		t.Fatalf("momentum_park_notices = %q, %v", raw, err)
	}
}

func TestMorningRevealEventShape(t *testing.T) {
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	ctx := context.Background()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	quota := usage.PlanQuota{Pool: "opencode-go", Status: usage.StatusOK, EffectiveUsedPct: 10, EffectiveRemainingPct: 90}
	setCookQuota(m, &quota)
	m.cookStep = func(context.Context, cookIterationRequest) (cookIterationOutcome, error) {
		return cookIterationOutcome{RunID: "run"}, nil
	}
	if _, err := m.StartOvernightCook(ctx, CookInput{SpaceID: "space-a", Goal: "Shape check", MaxRuns: 1}); err != nil {
		t.Fatal(err)
	}
	events, err := store.ListEventsAfterSeq(ctx, 0, "space-a", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if ev.Kind != brain.EventMsgReveal {
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(ev.Data, &raw); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"shipped", "previews", "rolled_back", "parked_notes", "quota_spent", "myth_discovery"} {
			if _, ok := raw[key]; !ok {
				t.Fatalf("msg.reveal missing key %q: %s", key, ev.Data)
			}
		}
		found = true
	}
	if !found {
		t.Fatal("no msg.reveal event emitted")
	}
}
