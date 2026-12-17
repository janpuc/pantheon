package codemode

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

type fakeFlowController struct {
	cook CookInput
	live MakeLiveInput
}

func (f *fakeFlowController) StartOvernightCook(_ context.Context, in CookInput) (any, error) {
	f.cook = in
	return map[string]any{"space_id": in.SpaceID, "goal": in.Goal, "summary": "Morning Reveal ready"}, nil
}

func (f *fakeFlowController) MakeSpaceLive(_ context.Context, in MakeLiveInput) (any, error) {
	f.live = in
	return map[string]any{"space_id": in.SpaceID, "slug": in.Slug, "url": "https://" + in.Slug + ".apps.pantheon.janpuc.com", "dry_run": in.DryRun}, nil
}

func TestCodeModeFlowBindings(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "flow.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "demo", Name: "Demo", Stage: brain.StageBuilding, DefaultBranch: "main"}); err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}

	engine := NewEngine(brain.NewEngine(store, "", ""), nil, nil)
	defer engine.Close()
	flow := &fakeFlowController{}
	engine.Flow = flow

	decls, err := engine.DiscoverAPIs(ctx, "", nil)
	if err != nil {
		t.Fatalf("DiscoverAPIs: %v", err)
	}
	for _, want := range []string{
		"startCook(spaceId: string, goal: string",
		"makeSpaceLive(spaceId: string",
		"addCheckedRule(spaceId: string, title: string, kind:",
		"listWatchers(spaceId?: string)",
		"addWatcher(spaceId: string, kind:",
		"whereWeAre(spaceId: string)",
	} {
		if !strings.Contains(decls, want) {
			t.Fatalf("DiscoverAPIs missing %q:\n%s", want, decls)
		}
	}

	res, err := engine.ExecuteCode(ctx, ExecRequest{ProjectID: "demo", Code: `
const reveal = pantheon.startCook("demo", "Polish onboarding", { until_at: "2026-12-18T07:30:00Z", max_pool_used_pct: 40, max_runs: 2 });
const live = pantheon.makeSpaceLive("demo", { slug: "demo-app", registry: "registry.example.com/apps", dry_run: true });
const rule = pantheon.addCheckedRule("demo", "No forbidden tokens", "regex_forbid", { pattern: "FORBIDDEN" });
const watcher = pantheon.addWatcher("demo", "ci", { every_sec: 60, config: { target: "main" } });
const watchers = pantheon.listWatchers("demo");
const card = pantheon.whereWeAre("demo");
return { reveal, live, rule, watcher, watchers, card };
`})
	if err != nil {
		t.Fatalf("ExecuteCode: %v", err)
	}
	got, ok := res.Result.(map[string]any)
	if !ok {
		t.Fatalf("unexpected result: %#v", res.Result)
	}
	if flow.cook.SpaceID != "demo" || flow.cook.Goal != "Polish onboarding" || flow.cook.UntilAt.UTC() != time.Date(2026, 12, 18, 7, 30, 0, 0, time.UTC) || flow.cook.MaxPoolUsedPct != 40 || flow.cook.MaxRuns != 2 {
		t.Fatalf("cook input = %+v", flow.cook)
	}
	if flow.live.SpaceID != "demo" || flow.live.Slug != "demo-app" || flow.live.Registry != "registry.example.com/apps" || !flow.live.DryRun {
		t.Fatalf("make-live input = %+v", flow.live)
	}
	live, _ := got["live"].(map[string]any)
	if live["url"] != "https://demo-app.apps.pantheon.janpuc.com" {
		t.Fatalf("make-live result = %+v", live)
	}
	rules, err := store.ListCheckedRules(ctx, "demo")
	if err != nil || len(rules) != 1 || rules[0].Title != "No forbidden tokens" || rules[0].Kind != brain.CheckedRuleRegexForbid || !rules[0].Enabled {
		t.Fatalf("checked rules = %+v, err=%v", rules, err)
	}
	watchers, err := store.ListWatchers(ctx, "demo")
	if err != nil || len(watchers) != 1 || watchers[0].Kind != "ci" || watchers[0].EverySec != 60 || !watchers[0].Enabled {
		t.Fatalf("watchers = %+v, err=%v", watchers, err)
	}
	list, _ := got["watchers"].([]any)
	if len(list) != 1 {
		t.Fatalf("listWatchers result = %#v", got["watchers"])
	}
	card, _ := got["card"].(map[string]any)
	if card["space_id"] != "demo" || card["stage"] != "building" {
		t.Fatalf("whereWeAre result = %+v", card)
	}
}

func TestCodeModeFlowBindingsRequireControllers(t *testing.T) {
	engine := NewEngine(nil, nil, nil)
	defer engine.Close()
	if _, err := engine.ExecuteCode(context.Background(), ExecRequest{Code: `return pantheon.startCook("demo", "Polish");`}); err == nil || !strings.Contains(err.Error(), "flow controller not configured") {
		t.Fatalf("expected missing flow controller error, got %v", err)
	}
	if _, err := engine.ExecuteCode(context.Background(), ExecRequest{Code: `return pantheon.addCheckedRule("demo", "Rule", "regex_forbid", { pattern: "x" });`}); err == nil || !strings.Contains(err.Error(), "brain store not configured") {
		t.Fatalf("expected missing brain store error, got %v", err)
	}
}
