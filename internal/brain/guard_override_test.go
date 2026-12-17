package brain

import (
	"context"
	"testing"
)

func TestGuardRefusalOverrideAuditAndSingleUseConsumption(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	const agentID = "agent-guard-1"
	const cmd = "kubectl delete pvc data-0"
	const rule = "kubectl-delete-persistent"
	if err := s.RecordGuardRefusal(ctx, "space-a", agentID, cmd, rule, "deleting persistent volumes is blocked"); err != nil {
		t.Fatalf("RecordGuardRefusal: %v", err)
	}
	items, err := s.ListOpenBlockedItems(ctx, "space-a")
	if err != nil || len(items) != 1 {
		t.Fatalf("open blocked items = %+v, %v", items, err)
	}
	blocked := items[0]
	if blocked.Kind != "irreversible" || blocked.Command != cmd || blocked.Rule != rule || blocked.Resume == "" {
		t.Fatalf("unexpected irreversible blocked item: %+v", blocked)
	}
	events, err := s.ListEventsAfterSeq(ctx, 0, "space-a", agentID, 100)
	if err != nil || len(events) < 2 || events[0].Kind != EventGuardRefused {
		t.Fatalf("guard refusal events = %+v, %v", events, err)
	}
	if err := s.GrantGuardOverride(ctx, "space-a", agentID, blocked.ID, cmd, rule, "Jan approved this exact one-off cleanup"); err != nil {
		t.Fatalf("GrantGuardOverride: %v", err)
	}
	events, _ = s.ListEventsAfterSeq(ctx, 0, "space-a", agentID, 100)
	foundOverridden := false
	for _, ev := range events {
		if ev.Kind == EventGuardOverridden {
			foundOverridden = true
		}
	}
	if !foundOverridden {
		t.Fatalf("missing guard.overridden event: %+v", events)
	}
	closed, err := s.GetBlockedItem(ctx, blocked.ID)
	if err != nil || closed.ClosedAt == nil {
		t.Fatalf("blocked item was not closed with override: %+v, %v", closed, err)
	}
	override, err := s.GetGuardOverride(ctx, agentID, cmd)
	if err != nil || override.Consumed || override.Reason == "" || override.CommandHash != CommandHash(cmd) {
		t.Fatalf("stored override = %+v, %v", override, err)
	}
	ok, err := s.ConsumeGuardOverride(ctx, agentID, cmd)
	if err != nil || !ok {
		t.Fatalf("first consume = %v, %v, want true", ok, err)
	}
	ok, err = s.ConsumeGuardOverride(ctx, agentID, cmd)
	if err != nil || ok {
		t.Fatalf("replay consume = %v, %v, want false", ok, err)
	}
	ok, err = s.ConsumeGuardOverride(ctx, agentID, cmd+" --wait")
	if err != nil || ok {
		t.Fatalf("different command consume = %v, %v, want false", ok, err)
	}
	ok, err = s.ConsumeGuardOverride(ctx, "other-agent", cmd)
	if err != nil || ok {
		t.Fatalf("other agent consume = %v, %v, want false", ok, err)
	}
}
