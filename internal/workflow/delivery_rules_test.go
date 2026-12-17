package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestDeliveryBlocksOnFailingCheckedRule(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondBundle(w, "Add a Go entry point", map[string]string{"main.go": "package main\n// FORBIDDEN_TOKEN\n"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	ctx := context.Background()
	rule := &brain.CheckedRule{
		SpaceID: "test-space", Title: "No forbidden tokens", Kind: brain.CheckedRuleRegexForbid,
		Spec: json.RawMessage(`{"pattern":"FORBIDDEN_TOKEN","paths":["*.go"]}`),
	}
	if err := m.Brain.Store.CreateCheckedRule(ctx, rule); err != nil {
		t.Fatalf("CreateCheckedRule: %v", err)
	}
	in := testBuildInput(t, m, "Add a Go entry point")
	verdict, err := m.executeRunSteps(ctx, in, nil)
	if err != nil || verdict == nil || !verdict.Success {
		t.Fatalf("run verification: %+v %v", verdict, err)
	}
	ch, err := m.Brain.Store.GetForgeChangeByRun(ctx, in.RunID)
	if err != nil {
		t.Fatalf("GetForgeChangeByRun: %v", err)
	}
	if ch.Status == brain.ForgeStatusLanded {
		t.Fatalf("failing checked rule did not block delivery: %+v", ch)
	}
	events, err := m.Brain.Store.ListDeliveryEvents(ctx, ch.ID)
	if err != nil {
		t.Fatalf("ListDeliveryEvents: %v", err)
	}
	found := false
	for _, ev := range events {
		if ev.Kind == "checked_rule_blocked" && strings.Contains(ev.Detail, "No forbidden tokens") {
			found = true
		}
	}
	if !found {
		t.Fatalf("delivery events missing checked_rule_blocked: %+v", events)
	}
}
