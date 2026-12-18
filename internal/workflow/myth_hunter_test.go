package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
)

func mythTestManager(t *testing.T) (*Manager, *brain.Store) {
	t.Helper()
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	quota := usage.PlanQuota{Pool: "opencode-go", Status: usage.StatusOK, EffectiveUsedPct: 10, EffectiveRemainingPct: 90}
	setCookQuota(m, &quota)
	return m, store
}

func TestMythScoutZeroWorkWhenQuotaUnknownOrDisallowed(t *testing.T) {
	ctx := context.Background()
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	if err := store.RecordScoreboardSample(ctx, brain.ScoreboardSample{Role: "code", Model: "acme/strong-model", Passed: true, Steps: 2}); err != nil {
		t.Fatal(err)
	}
	d, err := m.ScoutMyth(ctx)
	if err != nil || d != nil {
		t.Fatalf("unknown quota scout = %+v, %v", d, err)
	}
	if pending, _ := store.GetMeta(ctx, mythPendingKey); strings.TrimSpace(pending) != "" {
		t.Fatalf("unknown quota wrote pending myth: %q", pending)
	}
	alibaba, alibabaStore := newWatcherTestManager(t, []router.ModelConfig{{ID: "alibaba/token-plan-model", Tier: router.TierWorkhorse}}, router.RolesConfig{
		Code: router.RoleConfig{Primary: "alibaba/token-plan-model"},
	})
	alibaba.Router.SetQuotaLookup(func(pool string) (usage.PlanQuota, bool) {
		if pool == "alibaba" {
			return usage.PlanQuota{Pool: "alibaba", Status: usage.StatusOK, EffectiveUsedPct: 5, EffectiveRemainingPct: 95}, true
		}
		return usage.PlanQuota{}, false
	})
	if err := alibabaStore.RecordScoreboardSample(ctx, brain.ScoreboardSample{Role: "code", Model: "alibaba/token-plan-model", Passed: true, Steps: 1}); err != nil {
		t.Fatal(err)
	}
	if d, err := alibaba.ScoutMyth(ctx); err != nil || d != nil {
		t.Fatalf("disallowed background pool scout = %+v, %v", d, err)
	}
}

func TestMythScoutFindsModelUpgradeRuleCandidateAndSpaceLink(t *testing.T) {
	ctx := context.Background()

	m, store := mythTestManager(t)
	for i := 0; i < 3; i++ {
		if err := store.RecordScoreboardSample(ctx, brain.ScoreboardSample{
			Role: "code", Model: "acme/strong-model", Passed: true, Steps: 2, TokPerSec: 55, TTFTMs: 200,
			ActualSpendUSD: 0.01, ListValueUSD: 0.03,
		}); err != nil {
			t.Fatal(err)
		}
	}
	d, err := m.ScoutMyth(ctx)
	if err != nil || d == nil {
		t.Fatalf("model upgrade scout = %+v, %v", d, err)
	}
	if d.Kind != MythKindModelUpgrade || d.Title == "" || d.Summary == "" || d.Evidence == "" || d.SuggestedAction == "" || !strings.Contains(d.Title, "acme/strong-model") {
		t.Fatalf("unexpected model upgrade discovery: %+v", d)
	}
	pendingRaw, err := store.GetMeta(ctx, mythPendingKey)
	if err != nil || !strings.Contains(pendingRaw, MythKindModelUpgrade) {
		t.Fatalf("pending myth = %q, %v", pendingRaw, err)
	}

	fm, fstore := mythTestManager(t)
	if err := fstore.UpsertProject(ctx, &brain.Project{ID: "garden", Name: "Garden", Stage: brain.StageLive}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		raw, _ := json.Marshal(map[string]any{"action": "created", "kind": brain.CheckedRuleRegexForbid, "title": "No semicolons"})
		if _, err := fstore.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: "garden", Kind: brain.EventRuleUpdated, Data: raw}); err != nil {
			t.Fatal(err)
		}
	}
	fd, err := fm.ScoutMyth(ctx)
	if err != nil || fd == nil {
		t.Fatalf("rule candidate scout = %+v, %v", fd, err)
	}
	if fd.Kind != MythKindRuleCandidate || !strings.Contains(fd.Title, "repeated corrections") || !strings.Contains(fd.Evidence, "repeated_corrections=1") {
		t.Fatalf("unexpected rule candidate discovery: %+v", fd)
	}

	sm, sstore := mythTestManager(t)
	if err := sstore.UpsertProject(ctx, &brain.Project{ID: "garden", Name: "Garden", Stage: brain.StageLive}); err != nil {
		t.Fatal(err)
	}
	if err := sstore.UpsertProject(ctx, &brain.Project{ID: "garden-notes", Name: "Garden Notes", Stage: brain.StageLive}); err != nil {
		t.Fatal(err)
	}
	sd, err := sm.ScoutMyth(ctx)
	if err != nil || sd == nil {
		t.Fatalf("space link scout = %+v, %v", sd, err)
	}
	if sd.Kind != MythKindSpaceLink || !strings.Contains(sd.Title, "Garden") || !strings.Contains(sd.Title, "Garden Notes") || !strings.Contains(sd.Evidence, "garden") {
		t.Fatalf("unexpected space link discovery: %+v", sd)
	}
}

func TestMythHunterTucksDiscoveryIntoRevealAndDeduplicates(t *testing.T) {
	ctx := context.Background()
	m, store := mythTestManager(t)
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := store.RecordScoreboardSample(ctx, brain.ScoreboardSample{Role: "code", Model: "acme/strong-model", Passed: true, Steps: 2, ActualSpendUSD: 0.01}); err != nil {
			t.Fatal(err)
		}
	}
	discovery, err := m.ScoutMyth(ctx)
	if err != nil || discovery == nil {
		t.Fatalf("first scout = %+v, %v", discovery, err)
	}
	m.cookStep = func(context.Context, cookIterationRequest) (cookIterationOutcome, error) {
		return cookIterationOutcome{RunID: "run-cook-myth", Shipped: "Shipped a polish"}, nil
	}
	reveal, err := m.StartOvernightCook(ctx, CookInput{SpaceID: "space-a", Goal: "Polish", MaxRuns: 1, UntilAt: time.Now().UTC().Add(time.Hour)})
	if err != nil {
		t.Fatalf("StartOvernightCook: %v", err)
	}
	if !strings.Contains(reveal.MythDiscovery, discovery.Title) || reveal.Myth == nil || reveal.Myth.Kind != MythKindModelUpgrade {
		t.Fatalf("reveal did not tuck the discovery: %+v", reveal)
	}
	events, err := store.ListEventsAfterSeq(ctx, 0, "space-a", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	foundReveal := false
	for _, ev := range events {
		if ev.Kind != brain.EventMsgReveal {
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(ev.Data, &raw); err != nil {
			t.Fatal(err)
		}
		if raw["myth"] == nil {
			t.Fatalf("msg.reveal missing structured myth field: %s", ev.Data)
		}
		foundReveal = true
	}
	if !foundReveal {
		t.Fatal("no msg.reveal event emitted")
	}
	if next, err := m.ScoutMyth(ctx); err != nil || next != nil {
		t.Fatalf("duplicate scout repeated the discovery: %+v, %v", next, err)
	}
	second, err := m.StartOvernightCook(ctx, CookInput{SpaceID: "space-a", Goal: "Polish again", MaxRuns: 1, UntilAt: time.Now().UTC().Add(time.Hour)})
	if err != nil {
		t.Fatalf("second StartOvernightCook: %v", err)
	}
	if second.MythDiscovery != "" || second.Myth != nil {
		t.Fatalf("discovery repeated across consecutive reveals: %+v", second)
	}
}

func TestMythDiscoveryClaimedAtomicallyAcrossConcurrentReveals(t *testing.T) {
	ctx := context.Background()
	m, store := mythTestManager(t)
	d := MythDiscovery{
		Title:           "Promote faster workhorse model",
		Kind:            MythKindModelUpgrade,
		Summary:         "Model B beats Model A on pass rate",
		Evidence:        "scoreboard 10/10 vs 7/10",
		SuggestedAction: "Use Model B for code role",
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetMeta(ctx, mythPendingKey, string(raw)); err != nil {
		t.Fatal(err)
	}
	results := make(chan *MythDiscovery, 2)
	errs := make(chan error, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			rev := &MorningReveal{SpaceID: "space-a", Goal: "concurrent reveal"}
			if err := m.appendRevealWithAtomicMyth(ctx, "space-a", rev); err != nil {
				errs <- err
				return
			}
			results <- rev.Myth
		}()
	}
	close(start)
	claimed := 0
	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			t.Fatalf("appendRevealWithAtomicMyth error: %v", err)
		case got := <-results:
			if got != nil {
				claimed++
			}
		}
	}
	if claimed != 1 {
		t.Fatalf("concurrent reveals claimed myth %d times, want exactly 1", claimed)
	}
}
