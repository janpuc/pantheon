package router

import (
	"context"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func newTestRouter(t *testing.T) (*Router, *brain.Store) {
	t.Helper()
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r := New(store, "gemini/gemini-4-neon")
	if err := r.SeedDefaultTanks(ctx, "http://gw/v1", nil); err != nil {
		t.Fatalf("seed defaults: %v", err)
	}
	if err := r.SeedSubscriptionTanks(ctx, "http://sub:9090", []string{
		"sub/agy/gemini-4-neon",
		"sub/codex/gpt-6.3-astra",
		"sub/claude/claude-sonnet-5-5",
		"sub/claude/claude-opus-5-5",
		"sub/google-ai-ultra/gemini-3.5-flash-lite",
	}); err != nil {
		t.Fatalf("seed sub tanks: %v", err)
	}
	return r, store
}

func TestFiveRolePoliciesAndFailover(t *testing.T) {
	ctx := context.Background()
	r, store := newTestRouter(t)

	// 1. Default policies: review MUST be OFF by default.
	pols, err := r.EffectivePolicies(ctx, "")
	if err != nil {
		t.Fatalf("EffectivePolicies: %v", err)
	}
	if len(pols) != 5 {
		t.Fatalf("expected 5 work roles, got %d", len(pols))
	}
	for _, p := range pols {
		if p.Role == RoleReview && p.Enabled {
			t.Fatalf("review role must be strictly opt-in (OFF by default)")
		}
	}

	// 2. CHAT role: strictly pinned even when quota hits 0%, emits warning, never swaps!
	_ = store.UpsertTank(ctx, &brain.Tank{
		ID:            "api-gemini-gemini-4-neon",
		LogicalModel:  "gemini/gemini-4-neon",
		EngineAdapter: "api",
		CostTier:      "metered",
		RemainingPct:  0,
		Enabled:       true,
	})
	chatDec := r.ResolveRole(ctx, RoleChat, "", "", "")
	if chatDec.Model != "gemini/gemini-4-neon" {
		t.Fatalf("chat must NEVER silently swap, got %q", chatDec.Model)
	}
	if chatDec.QuotaWarning == "" {
		t.Fatalf("expected QuotaWarning when pinned chat model is at 0%%")
	}

	// 3. CODE role: fails over to next [included] sub when primary pool crosses >=90% used (remaining <= 10%).
	_ = store.UpsertTank(ctx, &brain.Tank{
		ID:            "sub-agy-gemini-4-neon",
		LogicalModel:  "sub/agy/gemini-4-neon",
		EngineAdapter: "acp",
		CostTier:      "included",
		RemainingPct:  9.0, // 91% used -> triggers failover!
		Enabled:       true,
	})
	codeDec := r.ResolveRole(ctx, RoleCode, "", "", "")
	if codeDec.Model != "sub/codex/gpt-6.3-astra" {
		t.Fatalf("expected code failover to sub/codex/gpt-6.3-astra, got %q (%s)", codeDec.Model, codeDec.Reason)
	}
	if !strings.Contains(codeDec.Reason, "agy at 91%") {
		t.Fatalf("expected transparent failover reason containing 'agy at 91%%', got %q", codeDec.Reason)
	}
	if !strings.Contains(codeDec.Badge(), "code · gpt-6.3-astra (agy at 91%)") {
		t.Fatalf("unexpected badge: %q", codeDec.Badge())
	}

	// 4. FAST role: prioritizes cloud flash models ahead of local/qwen3-1.7b.
	fastDec := r.ResolveRole(ctx, RoleFast, "", "", "")
	if fastDec.Model != "alibaba/qwen3.8-flash" {
		t.Fatalf("expected fast role to pick alibaba/qwen3.8-flash ahead of local, got %q", fastDec.Model)
	}

	// 5. DEEP role: resolves to opus / high-reasoning model.
	deepDec := r.ResolveRole(ctx, RoleDeep, "", "", "")
	if deepDec.Model != "sub/claude/claude-opus-5-5" {
		t.Fatalf("expected deep role to pick sub/claude/claude-opus-5-5, got %q", deepDec.Model)
	}

	// 6. REVIEW role: enforces cross-family selection avoiding the code model's family.
	revDec := r.ResolveRole(ctx, RoleReview, "", "", "sub/claude/claude-sonnet-5-5")
	if ModelFamily(revDec.Model) == "anthropic" {
		t.Fatalf("review role must choose a different model family than anthropic, got %q", revDec.Model)
	}
	if !strings.Contains(revDec.Reason, "cross-family") {
		t.Fatalf("expected cross-family reason, got %q", revDec.Reason)
	}

	// 7. Per-project policy override persists and overrides global defaults.
	if _, err := r.SavePolicy(ctx, "project:demo", RoleCode, "sub/claude/claude-sonnet-5-5", []string{"sub/codex/gpt-6.3-astra"}, true); err != nil {
		t.Fatalf("SavePolicy project override: %v", err)
	}
	projCode := r.ResolveRole(ctx, RoleCode, "demo", "", "")
	if projCode.Model != "sub/claude/claude-sonnet-5-5" {
		t.Fatalf("expected project override sub/claude/claude-sonnet-5-5, got %q", projCode.Model)
	}
	if projCode.Reason != "project policy" {
		t.Fatalf("expected 'project policy' reason, got %q", projCode.Reason)
	}

	// 8. Role-bound effort hints: fast=low, chat/code=medium, deep/review=high.
	if chatDec.Effort != "medium" || codeDec.Effort != "medium" || fastDec.Effort != "low" || deepDec.Effort != "high" || revDec.Effort != "high" {
		t.Fatalf("unexpected efforts: chat=%s code=%s fast=%s deep=%s review=%s", chatDec.Effort, codeDec.Effort, fastDec.Effort, deepDec.Effort, revDec.Effort)
	}

	// 9. Micro-task scope strictly narrows local/qwen3-1.7b while RoleFast stays cloud-flash-first.
	micro := r.ResolveMicroTask(ctx)
	if micro.Model != "local/qwen3-1.7b" || micro.Effort != "low" {
		t.Fatalf("expected ResolveMicroTask -> local/qwen3-1.7b (low), got %+v", micro)
	}
}
