package router

import (
	"context"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/usage"
)

func TestBackgroundAllowedDefaultsAndOverrides(t *testing.T) {
	rc := RolesConfig{}
	for pool, want := range map[string]bool{
		"":              false,
		"alibaba":       false,
		"metered":       false,
		"claude":        true,
		"chatgpt":       true,
		"google-gemini": true,
		"opencode-go":   true,
		"minimax":       true,
		"custom-flat":   true,
	} {
		if got := rc.IsPoolBackgroundAllowed(pool); got != want {
			t.Errorf("default IsPoolBackgroundAllowed(%q) = %v, want %v", pool, got, want)
		}
	}
	parsed, err := ParseRolesConfigYAML([]byte(`roles:
  backgroundAllowed:
    Alibaba: true
    opencode-go: false
`))
	if err != nil {
		t.Fatalf("ParseRolesConfigYAML: %v", err)
	}
	if !parsed.IsPoolBackgroundAllowed("alibaba") || parsed.IsPoolBackgroundAllowed("opencode-go") || !parsed.IsPoolBackgroundAllowed("minimax") {
		t.Fatalf("explicit backgroundAllowed overrides not honored: %+v", parsed.BackgroundAllowed)
	}
}

func newBackgroundPolicyRouter(t *testing.T, models []ModelConfig, roles RolesConfig) *Router {
	t.Helper()
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r := New(store, "")
	if err := r.SeedConfiguredModels(ctx, "http://gw/v1", "http://sub:9090", models); err != nil {
		t.Fatalf("seed models: %v", err)
	}
	r.SetRolesConfig(roles)
	return r
}

func TestBackgroundPurposesNeverSelectAlibaba(t *testing.T) {
	r := newBackgroundPolicyRouter(t, []ModelConfig{
		{ID: "alibaba/token-plan-model", Tier: TierWorkhorse},
		{ID: "opencode-go/spare-model", Tier: TierWorkhorse},
	}, RolesConfig{
		Chat: RoleConfig{Primary: "alibaba/token-plan-model"},
		Code: RoleConfig{Primary: "alibaba/token-plan-model", Fallbacks: []string{"opencode-go/spare-model"}},
		Fast: RoleConfig{Primary: "alibaba/token-plan-model"},
	})
	if dec := r.ResolveRoleWithContext(context.Background(), RoleCode, "build", "", "", ""); dec.Model != "alibaba/token-plan-model" {
		t.Fatalf("interactive build should still allow the configured primary, got %+v", dec)
	}
	for _, purpose := range []string{"cook", "tend", "self", "harvest"} {
		dec := r.ResolveRoleWithContext(context.Background(), RoleCode, purpose, "", "", "")
		if dec.Model != "opencode-go/spare-model" || dec.Model == "alibaba/token-plan-model" {
			t.Fatalf("background purpose %q selected %q (%s), want opencode-go/spare-model", purpose, dec.Model, dec.Reason)
		}
		chat := r.ResolveRoleWithContext(context.Background(), RoleChat, purpose, "", "", "")
		if chat.Model != "" {
			t.Fatalf("background purpose %q selected chat model %q despite Alibaba block", purpose, chat.Model)
		}
	}
	// Even with no allowed fallback, a background purpose never falls back to Alibaba.
	solo := newBackgroundPolicyRouter(t, []ModelConfig{{ID: "alibaba/token-plan-model", Tier: TierWorkhorse}}, RolesConfig{
		Code: RoleConfig{Primary: "alibaba/token-plan-model"},
	})
	if dec := solo.ResolveRoleWithContext(context.Background(), RoleCode, "cook", "", "", ""); dec.Model != "" {
		t.Fatalf("background fallback selected %q (%s), want no model", dec.Model, dec.Reason)
	}
}

func TestBackgroundUnknownOrDepletedQuotaFundsNoWork(t *testing.T) {
	ctx := context.Background()
	r := newBackgroundPolicyRouter(t, []ModelConfig{
		{ID: "opencode-go/spare-model", Tier: TierWorkhorse},
	}, RolesConfig{Code: RoleConfig{Primary: "opencode-go/spare-model"}})
	r.SetQuotaLookup(func(string) (usage.PlanQuota, bool) { return usage.PlanQuota{}, false })
	for _, purpose := range []string{"cook", "tend", "self", "harvest"} {
		if dec := r.ResolveRoleWithContext(ctx, RoleCode, purpose, "", "", ""); dec.Model != "" {
			t.Fatalf("unknown quota funded background %q with %q (%s)", purpose, dec.Model, dec.Reason)
		}
	}
	depleted := usage.PlanQuota{Pool: "opencode-go", Status: usage.StatusOK, EffectiveRemainingPct: 0, EffectiveUsedPct: 100}
	r.SetQuotaLookup(func(string) (usage.PlanQuota, bool) { return depleted, true })
	if dec := r.ResolveRoleWithContext(ctx, RoleCode, "cook", "", "", ""); dec.Model != "" {
		t.Fatalf("depleted quota funded background cook with %q (%s)", dec.Model, dec.Reason)
	}
	healthy := usage.PlanQuota{Pool: "opencode-go", Status: usage.StatusOK, EffectiveRemainingPct: 80, EffectiveUsedPct: 20}
	r.SetQuotaLookup(func(string) (usage.PlanQuota, bool) { return healthy, true })
	if dec := r.ResolveRoleWithContext(ctx, RoleCode, "cook", "", "", ""); dec.Model != "opencode-go/spare-model" {
		t.Fatalf("healthy allowed quota did not fund background cook: %+v", dec)
	}
	// Explicit background request for Alibaba stays blocked even with healthy quota.
	if dec := r.ResolveRoleWithContext(ctx, RoleCode, "cook", "", "alibaba/token-plan-model", ""); dec.Model == "alibaba/token-plan-model" {
		t.Fatalf("explicit Alibaba escaped background policy: %+v", dec)
	}
}

func TestBackgroundPolicyYAMLParses(t *testing.T) {
	rc, err := ParseRolesConfigYAML([]byte(`roles:
  backgroundAllowed:
    alibaba: false
    claude: true
`))
	if err != nil || rc.IsPoolBackgroundAllowed("claude") != true || rc.IsPoolBackgroundAllowed("alibaba") != false || !rc.IsPoolBackgroundAllowed("opencode-go") {
		t.Fatalf("YAML background policy parse = %+v, %v", rc.BackgroundAllowed, err)
	}
}

func TestBackgroundUnhealthyOrStaleQuotaFundsNoWork(t *testing.T) {
	ctx := context.Background()
	r := newBackgroundPolicyRouter(t, []ModelConfig{
		{ID: "opencode-go/spare-model", Tier: TierWorkhorse},
	}, RolesConfig{Code: RoleConfig{Primary: "opencode-go/spare-model"}})
	unhealthy := []usage.PlanQuota{
		{Pool: "opencode-go", Status: usage.StatusStale, EffectiveRemainingPct: 80, EffectiveUsedPct: 20},
		{Pool: "opencode-go", Status: usage.StatusParseError, EffectiveRemainingPct: 80, EffectiveUsedPct: 20},
		{Pool: "opencode-go", Status: usage.StatusUnconfigured, EffectiveRemainingPct: 80, EffectiveUsedPct: 20},
		{Pool: "opencode-go", Status: usage.StatusOK, Stale: true, EffectiveRemainingPct: 80, EffectiveUsedPct: 20},
		{Pool: "opencode-go", Status: "", EffectiveRemainingPct: 80, EffectiveUsedPct: 20},
	}
	for _, quota := range unhealthy {
		q := quota
		r.SetQuotaLookup(func(string) (usage.PlanQuota, bool) { return q, true })
		for _, purpose := range []string{"cook", "tend", "self", "harvest"} {
			if dec := r.ResolveRoleWithContext(ctx, RoleCode, purpose, "", "", ""); dec.Model != "" {
				t.Fatalf("unhealthy quota %q (stale=%v) funded background %q with %q (%s)", q.Status, q.Stale, purpose, dec.Model, dec.Reason)
			}
		}
	}
}

func TestBackgroundTrialCannotBypassPoolPolicy(t *testing.T) {
	ctx := context.Background()
	r := newBackgroundPolicyRouter(t, []ModelConfig{
		{ID: "alibaba/token-plan-model", Tier: TierWorkhorse},
		{ID: "opencode-go/spare-model", Tier: TierWorkhorse},
	}, RolesConfig{
		Code: RoleConfig{Primary: "opencode-go/spare-model", Fallbacks: []string{"alibaba/token-plan-model"}},
	})
	r.StartTrial("project-a", "alibaba/token-plan-model", 3)
	if dec := r.ResolveRoleWithContext(ctx, RoleCode, "cook", "project-a", "", ""); dec.Model != "opencode-go/spare-model" {
		t.Fatalf("background trial bypassed pool policy: %+v", dec)
	}
	if dec := r.ResolveRole(ctx, RoleCode, "project-a", "", ""); dec.Model != "alibaba/token-plan-model" || dec.Reason != "trial override" {
		t.Fatalf("interactive trial override should still work: %+v", dec)
	}
}
