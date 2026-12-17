package brain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestSynthesizeWhereWeAreFromEventsAndState(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	engine := NewEngine(s, "", "")

	if err := s.UpsertProject(ctx, &Project{ID: "garden", Name: "Garden", Stage: StageLive, Delivery: DeliveryDeploy}); err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}
	agent := &Agent{ID: "agent-run", SpaceID: "garden", Name: "watering-can", Purpose: "build", Status: "running"}
	if err := s.CreateAgent(ctx, agent); err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}
	if err := s.OpenBlockedItem(ctx, &BlockedItem{SpaceID: "garden", AgentID: agent.ID, Title: "Pick a domain"}); err != nil {
		t.Fatalf("OpenBlockedItem: %v", err)
	}
	if err := s.UpsertPreview(ctx, &Preview{AgentID: agent.ID, SpaceID: "garden", Kind: "static", URL: "/preview/agent-run/"}); err != nil {
		t.Fatalf("UpsertPreview: %v", err)
	}
	landed, _ := json.Marshal(map[string]any{"summary": "Shipped the planter card", "commit": "abc1234"})
	if _, err := s.AppendOrderedEvent(ctx, OrderedEventInput{SpaceID: "garden", AgentID: agent.ID, Kind: EventResultLanded, Data: landed}); err != nil {
		t.Fatalf("AppendOrderedEvent: %v", err)
	}

	card, err := engine.SynthesizeWhereWeAre(ctx, "garden")
	if err != nil {
		t.Fatalf("SynthesizeWhereWeAre: %v", err)
	}
	if card.SpaceID != "garden" || card.Stage != StageLive {
		t.Fatalf("unexpected card identity: %+v", card)
	}
	if card.LastLanded != "Shipped the planter card" {
		t.Fatalf("LastLanded = %q", card.LastLanded)
	}
	if len(card.ActiveAgents) != 1 || card.ActiveAgents[0] != "watering-can" {
		t.Fatalf("ActiveAgents = %+v", card.ActiveAgents)
	}
	if card.OpenBlocked != 1 || card.LatestPreview != "/preview/agent-run/" {
		t.Fatalf("unexpected card state: %+v", card)
	}
	for _, want := range []string{"Garden is live.", "Shipped the planter card", "watering-can", "1 open Blocked items"} {
		if !strings.Contains(card.Summary, want) {
			t.Fatalf("Summary %q missing %q", card.Summary, want)
		}
	}
	if card.UpdatedAt.IsZero() {
		t.Fatal("UpdatedAt was not populated")
	}
	if _, err := engine.SynthesizeWhereWeAre(ctx, "missing-space"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing space error = %v", err)
	}
}

func TestCheckedRulesCRUDAndInstantDisable(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	rule := &CheckedRule{
		SpaceID: "garden", Title: "No semicolons in prose", Kind: CheckedRuleRegexForbid,
		Spec: json.RawMessage(`{"pattern":";","paths":["docs/**/*.md"]}`),
	}
	if err := s.CreateCheckedRule(ctx, rule); err != nil {
		t.Fatalf("CreateCheckedRule: %v", err)
	}
	if !rule.Enabled || rule.ID == "" || rule.CreatedAt.IsZero() {
		t.Fatalf("created rule = %+v", rule)
	}
	global := &CheckedRule{Title: "No trailing whitespace", Kind: CheckedRuleRegexForbid, Spec: json.RawMessage(`{"pattern":"[ \\t]+$"}`)}
	if err := s.CreateCheckedRule(ctx, global); err != nil {
		t.Fatalf("CreateCheckedRule global: %v", err)
	}
	other := &CheckedRule{SpaceID: "other", Title: "Other rule", Kind: CheckedRuleRegexForbid, Spec: json.RawMessage(`{"pattern":"x"}`)}
	if err := s.CreateCheckedRule(ctx, other); err != nil {
		t.Fatalf("CreateCheckedRule other: %v", err)
	}
	listed, err := s.ListCheckedRules(ctx, "garden")
	if err != nil || len(listed) != 2 {
		t.Fatalf("ListCheckedRules = %+v, %v", listed, err)
	}
	disabled, err := s.SetCheckedRuleEnabled(ctx, rule.ID, false)
	if err != nil || disabled.Enabled {
		t.Fatalf("SetCheckedRuleEnabled = %+v, %v", disabled, err)
	}
	results := EvaluateCheckedRules([]CheckedRule{*disabled}, map[string]string{"docs/guide.md": "hello; world"}, nil)
	if len(results) != 0 {
		t.Fatalf("disabled rule executed: %+v", results)
	}
	enabled, err := s.SetCheckedRuleEnabled(ctx, rule.ID, true)
	if err != nil || !enabled.Enabled {
		t.Fatalf("re-enable = %+v, %v", enabled, err)
	}
	if err := s.DeleteCheckedRule(ctx, global.ID); err != nil {
		t.Fatalf("DeleteCheckedRule: %v", err)
	}
	events, err := s.ListEventsAfterSeq(ctx, 0, "garden", "", 100)
	if err != nil {
		t.Fatalf("ListEventsAfterSeq: %v", err)
	}
	var actions []string
	for _, ev := range events {
		if ev.Kind != EventRuleUpdated {
			continue
		}
		var data struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(ev.Data, &data)
		actions = append(actions, data.Action)
	}
	if strings.Join(actions, ",") != "created,disabled,enabled" {
		t.Fatalf("space rule.updated actions = %v", actions)
	}
	allEvents, err := s.ListEventsAfterSeq(ctx, 0, "", "", 100)
	if err != nil {
		t.Fatalf("ListEventsAfterSeq all: %v", err)
	}
	deleted := false
	for _, ev := range allEvents {
		if ev.Kind != EventRuleUpdated {
			continue
		}
		var data struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(ev.Data, &data)
		if data.Action == "deleted" {
			deleted = true
		}
	}
	if !deleted {
		t.Fatal("DeleteCheckedRule did not emit rule.updated")
	}
}

func TestEvaluateCheckedRulesAllKinds(t *testing.T) {
	rules := []CheckedRule{
		{ID: "r1", Title: "Forbid TODO", Kind: CheckedRuleRegexForbid, Enabled: true, Spec: json.RawMessage(`{"pattern":"TODO","paths":["src/**"]}`)},
		{ID: "r2", Title: "Require header", Kind: CheckedRuleRegexRequire, Enabled: true, Spec: json.RawMessage(`{"pattern":"^package ","paths":["*.go"]}`)},
		{ID: "r3", Title: "Forbid migrations", Kind: CheckedRulePathForbid, Enabled: true, Spec: json.RawMessage(`{"patterns":["migrations/**","deploy/prod"]}`)},
		{ID: "r4", Title: "Check command", Kind: CheckedRuleCommand, Enabled: true, Spec: json.RawMessage(`{"command":"lint-files"}`)},
		{ID: "r5", Title: "Disabled forbid", Kind: CheckedRuleRegexForbid, Enabled: false, Spec: json.RawMessage(`{"pattern":"never"}`)},
	}
	files := map[string]string{
		"src/main.go":        "package main\n// TODO remove\n",
		"migrations/001.sql": "select 1;\n",
		"README.md":          "hello\n",
	}
	var ran []string
	results := EvaluateCheckedRules(rules, files, func(_ context.Context, cmd string) (int, string, error) {
		ran = append(ran, cmd)
		return 2, "lint failed", nil
	})
	if len(results) != 4 {
		t.Fatalf("results = %+v", results)
	}
	byID := map[string]RuleCheckResult{}
	for _, result := range results {
		byID[result.RuleID] = result
	}
	if byID["r1"].Passed || !strings.Contains(byID["r1"].Detail, "src/main.go") {
		t.Fatalf("regex_forbid result = %+v", byID["r1"])
	}
	if !byID["r2"].Passed {
		t.Fatalf("regex_require result = %+v", byID["r2"])
	}
	if byID["r3"].Passed || !strings.Contains(byID["r3"].Detail, "migrations/001.sql") {
		t.Fatalf("path_forbid result = %+v", byID["r3"])
	}
	if byID["r4"].Passed || !strings.Contains(byID["r4"].Detail, "exited 2") || !strings.Contains(byID["r4"].Detail, "lint failed") {
		t.Fatalf("command result = %+v", byID["r4"])
	}
	if len(ran) != 1 || ran[0] != "lint-files" {
		t.Fatalf("command invocations = %v", ran)
	}
	passing := EvaluateCheckedRules(rules[1:2], map[string]string{"main.go": "package main\n"}, nil)
	if len(passing) != 1 || !passing[0].Passed {
		t.Fatalf("passing regex_require = %+v", passing)
	}
	failing := EvaluateCheckedRules(rules[1:2], map[string]string{"main.go": "func main() {}\n"}, nil)
	if len(failing) != 1 || failing[0].Passed {
		t.Fatalf("failing regex_require = %+v", failing)
	}
}

func TestCheckedRuleValidation(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	cases := []CheckedRule{
		{Title: "", Kind: CheckedRuleRegexForbid, Spec: json.RawMessage(`{"pattern":"x"}`)},
		{Title: "Bad kind", Kind: "shell", Spec: json.RawMessage(`{"command":"x"}`)},
		{Title: "Bad regex", Kind: CheckedRuleRegexForbid, Spec: json.RawMessage(`{"pattern":"("}`)},
		{Title: "No pattern", Kind: CheckedRuleRegexRequire, Spec: json.RawMessage(`{}`)},
		{Title: "No paths", Kind: CheckedRulePathForbid, Spec: json.RawMessage(`{}`)},
		{Title: "No command", Kind: CheckedRuleCommand, Spec: json.RawMessage(`{}`)},
	}
	for _, rule := range cases {
		if err := s.CreateCheckedRule(ctx, &rule); err == nil {
			t.Fatalf("expected validation failure for %+v", rule)
		}
	}
}

func TestBrainReflectIncludesActiveCheckedRuleTitles(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	engine := NewEngine(s, "", "")
	if err := s.UpsertProject(ctx, &Project{ID: "garden", Name: "Garden"}); err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}
	rule := &CheckedRule{SpaceID: "garden", Title: "No em dashes in prose", Kind: CheckedRuleRegexForbid, Spec: json.RawMessage(`{"pattern":"xx"}`)}
	if err := s.CreateCheckedRule(ctx, rule); err != nil {
		t.Fatalf("CreateCheckedRule: %v", err)
	}
	if _, err := engine.Reflect(ctx, "garden"); err != nil {
		t.Fatalf("Reflect: %v", err)
	}
	cc, err := s.GetCompiledContext(ctx, "project:garden")
	if err != nil || cc == nil {
		t.Fatalf("GetCompiledContext: %+v, %v", cc, err)
	}
	if !strings.Contains(cc.PacketMarkdown, "## Active Checked Rules") || !strings.Contains(cc.PacketMarkdown, "No em dashes in prose") {
		t.Fatalf("Reflect packet missing active rule title:\n%s", cc.PacketMarkdown)
	}
	if _, err := s.SetCheckedRuleEnabled(ctx, rule.ID, false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, err := engine.Reflect(ctx, "garden"); err != nil {
		t.Fatalf("Reflect after disable: %v", err)
	}
	cc, _ = s.GetCompiledContext(ctx, "project:garden")
	if strings.Contains(cc.PacketMarkdown, "## Active Checked Rules") {
		t.Fatalf("disabled rule section still present:\n%s", cc.PacketMarkdown)
	}
}
