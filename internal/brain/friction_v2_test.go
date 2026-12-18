package brain

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestEvaluateFrictionCountersAndVoluntaryInvariant(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	for _, p := range []*Project{
		{ID: "space-a", Name: "Space A", Stage: StageLive},
		{ID: "space-b", Name: "Space B", Stage: StageLive},
	} {
		if err := s.UpsertProject(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.OpenBlockedItem(ctx, &BlockedItem{SpaceID: "space-b", Title: "Needs a decision"}); err != nil {
		t.Fatal(err)
	}
	tend := &Agent{ID: "tend-run", SpaceID: "space-a", Name: "tend-run", Purpose: "tend", Status: "done"}
	regular := &Agent{ID: "build-run", SpaceID: "space-a", Name: "build-run", Purpose: "build", Status: "done"}
	active := &Agent{ID: "active-run", SpaceID: "space-a", Name: "active-run", Purpose: "build", Status: "running"}
	if err := s.CreateAgent(ctx, tend); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAgent(ctx, regular); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAgent(ctx, active); err != nil {
		t.Fatal(err)
	}
	appendEvent := func(space, agent, kind string, data any) {
		t.Helper()
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendOrderedEvent(ctx, OrderedEventInput{SpaceID: space, AgentID: agent, Kind: kind, Data: raw}); err != nil {
			t.Fatalf("append %s: %v", kind, err)
		}
	}
	since := time.Now().UTC().Add(-time.Hour)
	appendEvent("space-a", "", EventMsgUser, map[string]any{"text": "Why did you stop? Are you still working on this?"})
	appendEvent("space-a", "", EventMsgUser, map[string]any{"text": "Pasting from another agent the cluster output"})
	appendEvent("space-a", "", EventMsgUser, map[string]any{"text": "ok"})
	appendEvent("space-a", "", EventAgentStalled, map[string]any{"reason": "lease expired"})
	appendEvent("space-a", "", EventGuardRefused, map[string]any{"rule": "kubectl-delete-persistent"})
	for i := 0; i < 2; i++ {
		appendEvent("space-a", "", EventRuleUpdated, map[string]any{"action": "created", "kind": CheckedRuleRegexForbid, "title": "No semicolons"})
	}
	appendEvent("space-a", "", EventSpaceStage, map[string]any{"stage": "live"})
	appendEvent("space-a", tend.ID, EventResultLanded, map[string]any{"change_id": "chg-1", "summary": "Fixed drift"})
	appendEvent("space-a", tend.ID, EventResultPublished, map[string]any{"change_id": "chg-1", "summary": "Fixed drift"})
	appendEvent("space-a", regular.ID, EventResultLanded, map[string]any{"change_id": "chg-2", "summary": "Shipped feature"})
	if err := s.RecordScoreboardSample(ctx, ScoreboardSample{Role: "code", Model: "acme/bench-model", Passed: true, Steps: 2, ActualSpendUSD: 2.0}); err != nil {
		t.Fatal(err)
	}

	report, err := s.EvaluateFriction(ctx, since)
	if err != nil {
		t.Fatal(err)
	}
	if report.LivenessQuestions != 1 || report.RelayPastes != 1 || report.RubberStampAcks != 1 ||
		report.OpaqueStalls != 1 || report.GuardRefusals != 1 || report.RepeatedCorrections != 1 {
		t.Fatalf("forced friction counters = %+v", report)
	}
	if report.IdeasToLive != 1 || report.ResultsDelivered != 2 || report.TendFixesDelivered != 1 || report.LiveSpacesHealthy != 1 {
		t.Fatalf("outcome counters = %+v", report)
	}
	if math.Abs(report.QuotaPerResult-1.0) > 0.0001 {
		t.Fatalf("quota_per_result = %v, want 1.0", report.QuotaPerResult)
	}
	if report.ForcedFrictionTotal() != 6 {
		t.Fatalf("forced total = %d, want 6", report.ForcedFrictionTotal())
	}

	// Voluntary watching and Play steering never counts as friction.
	for i := 0; i < 5; i++ {
		appendEvent("space-a", regular.ID, EventAgentSteered, map[string]any{"message": "ok are you still working relay paste"})
	}
	afterWatch, err := s.EvaluateFriction(ctx, since)
	if err != nil {
		t.Fatal(err)
	}
	if afterWatch.LivenessQuestions != report.LivenessQuestions ||
		afterWatch.RelayPastes != report.RelayPastes ||
		afterWatch.RubberStampAcks != report.RubberStampAcks ||
		afterWatch.OpaqueStalls != report.OpaqueStalls ||
		afterWatch.RepeatedCorrections != report.RepeatedCorrections ||
		afterWatch.GuardRefusals != report.GuardRefusals ||
		afterWatch.ForcedFrictionTotal() != report.ForcedFrictionTotal() {
		t.Fatalf("agent.steered changed friction counters: before=%+v after=%+v", report, afterWatch)
	}
}

func TestEvaluateFrictionVoluntaryPlayDoesNotCountAsLivenessFriction(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	if err := s.UpsertProject(ctx, &Project{ID: "play-space", Name: "Play Space", Stage: StageLive}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAgent(ctx, &Agent{ID: "stalled-play", SpaceID: "play-space", Name: "stalled-play", Purpose: "build", Status: "stalled", WaitReason: "stalled"}); err != nil {
		t.Fatal(err)
	}
	appendUser := func(text string) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"text": text})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendOrderedEvent(ctx, OrderedEventInput{SpaceID: "play-space", Kind: EventMsgUser, Data: raw}); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Now().UTC().Add(-time.Hour)
	appendUser("any progress on the preview?")
	appendUser("looks fun, let's tweak the button")
	report, err := s.EvaluateFriction(ctx, since)
	if err != nil {
		t.Fatal(err)
	}
	if report.LivenessQuestions != 0 {
		t.Fatalf("voluntary Play messages inflated liveness_questions: %+v", report)
	}
	appendUser("why did you stop? still running?")
	report, err = s.EvaluateFriction(ctx, since)
	if err != nil {
		t.Fatal(err)
	}
	if report.LivenessQuestions != 1 {
		t.Fatalf("stalled-agent stuck question liveness_questions = %d, want 1", report.LivenessQuestions)
	}
}
