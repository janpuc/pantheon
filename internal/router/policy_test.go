package router

import (
	"context"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/modelinfo"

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

	r := New(store, "gemini/model-chat")
	t.Cleanup(func() { modelinfo.Load(nil) })
	modelinfo.Load(map[string]modelinfo.Info{
		"sub/claude/sonnet-1": {Family: "anthropic"}, "sub/claude/opus-1": {Family: "anthropic"}, "anthropic/sonnet-1": {Family: "anthropic"},
		"sub/codex/coder-1": {Family: "openai"}, "openai/gpt-1": {Family: "openai"}, "gemini/model-chat": {Family: "google"}, "sub/agy/pro-1": {Family: "google"},
	})
	if err := r.SeedDefaultTanks(ctx, "http://gw/v1", []string{
		"local/tiny-1b",
		"gemini/model-chat",
		"cloud-fast/flash-1",
		"anthropic/sonnet-1",
		"openai/gpt-1",
	}); err != nil {
		t.Fatalf("seed defaults: %v", err)
	}
	if err := r.SeedSubscriptionTanks(ctx, "http://sub:9090", []string{
		"sub/agy/pro-1",
		"sub/codex/coder-1",
		"sub/claude/sonnet-1",
		"sub/claude/opus-1",
	}); err != nil {
		t.Fatalf("seed sub tanks: %v", err)
	}
	r.SetRolesConfig(RolesConfig{
		Chat:      RoleConfig{Primary: "gemini/model-chat"},
		Code:      RoleConfig{Primary: "sub/agy/pro-1", Fallbacks: []string{"sub/codex/coder-1", "sub/claude/sonnet-1"}},
		Fast:      RoleConfig{Primary: "cloud-fast/flash-1", Fallbacks: []string{"local/tiny-1b"}},
		Deep:      RoleConfig{Primary: "sub/claude/opus-1", Fallbacks: []string{"sub/agy/pro-1"}},
		Review:    RoleConfig{Primary: "sub/claude/sonnet-1", Fallbacks: []string{"sub/codex/coder-1", "sub/agy/pro-1"}},
		MicroTask: "local/tiny-1b",
	})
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

	// 2. CHAT role: strictly pinned even when quota hits 0%, emits warning, never swaps.
	_ = store.UpsertTank(ctx, &brain.Tank{
		ID:            "api-gemini-model-chat",
		LogicalModel:  "gemini/model-chat",
		EngineAdapter: "api",
		CostTier:      "metered",
		RemainingPct:  0,
		Enabled:       true,
	})
	chatDec := r.ResolveRole(ctx, RoleChat, "", "", "")
	if chatDec.Model != "gemini/model-chat" {
		t.Fatalf("chat must NEVER silently swap, got %q", chatDec.Model)
	}
	if chatDec.QuotaWarning == "" {
		t.Fatalf("expected QuotaWarning when pinned chat model is at 0%%")
	}

	// 3. CODE role: fails over to next [included] sub when primary pool crosses >=90% used (remaining <= 10%).
	_ = store.UpsertTank(ctx, &brain.Tank{
		ID:            "sub-agy-pro-1",
		LogicalModel:  "sub/agy/pro-1",
		EngineAdapter: "acp",
		CostTier:      "included",
		RemainingPct:  9.0, // 91% used -> triggers failover!
		Enabled:       true,
	})
	codeDec := r.ResolveRole(ctx, RoleCode, "", "", "")
	if codeDec.Model != "sub/codex/coder-1" {
		t.Fatalf("expected code failover to sub/codex/coder-1, got %q (%s)", codeDec.Model, codeDec.Reason)
	}
	if codeDec.ReasonCode != "agy at 91%" || !strings.Contains(codeDec.Reason, "pro-1 skipped (Google AI Ultra 91% used), using coder-1") {
		t.Fatalf("unexpected failover reason: %+v", codeDec)
	}
	if !strings.Contains(codeDec.Badge(), "code · coder-1 (pro-1 skipped") {
		t.Fatalf("unexpected badge: %q", codeDec.Badge())
	}

	// 4. FAST role: resolves declarative config primary ahead of micro-task model.
	fastDec := r.ResolveRole(ctx, RoleFast, "", "", "")
	if fastDec.Model != "cloud-fast/flash-1" {
		t.Fatalf("expected fast role to pick cloud-fast/flash-1, got %q", fastDec.Model)
	}

	// 5. DEEP role: resolves declarative high-reasoning primary.
	deepDec := r.ResolveRole(ctx, RoleDeep, "", "", "")
	if deepDec.Model != "sub/claude/opus-1" {
		t.Fatalf("expected deep role to pick sub/claude/opus-1, got %q", deepDec.Model)
	}

	// 6. REVIEW role: enforces cross-family selection avoiding the code model's family.
	revDec := r.ResolveRole(ctx, RoleReview, "", "", "sub/claude/sonnet-1")
	if modelFamily(revDec.Model) == "anthropic" {
		t.Fatalf("review role must choose a different model family than anthropic, got %q", revDec.Model)
	}
	if !strings.Contains(revDec.Reason, "cross-family") {
		t.Fatalf("expected cross-family reason, got %q", revDec.Reason)
	}

	// 7. Per-project DB override takes precedence over config.yaml.
	if _, err := r.SavePolicy(ctx, "project:demo", RoleCode, "sub/claude/sonnet-1", []string{"sub/codex/coder-1"}, true); err != nil {
		t.Fatalf("SavePolicy project override: %v", err)
	}
	projCode := r.ResolveRole(ctx, RoleCode, "demo", "", "")
	if projCode.Model != "sub/claude/sonnet-1" {
		t.Fatalf("expected project override sub/claude/sonnet-1, got %q", projCode.Model)
	}
	if projCode.Reason != "project policy" {
		t.Fatalf("expected 'project policy' reason, got %q", projCode.Reason)
	}

	// 8. Role-bound effort hints: fast=low, chat/code/review=high, deep=max.
	if chatDec.Effort != "high" || codeDec.Effort != "high" || fastDec.Effort != "low" || deepDec.Effort != "max" || revDec.Effort != "high" {
		t.Fatalf("unexpected efforts: chat=%s code=%s fast=%s deep=%s review=%s", chatDec.Effort, codeDec.Effort, fastDec.Effort, deepDec.Effort, revDec.Effort)
	}

	// 9. Micro-task uses declarative roles.microTask.
	micro := r.ResolveMicroTask(ctx)
	if micro.Model != "local/tiny-1b" || micro.Effort != "low" {
		t.Fatalf("expected ResolveMicroTask -> local/tiny-1b (low), got %+v", micro)
	}
}

func TestYAMLConfigLoadingAndDynamicFallbackWithoutHardcodedModels(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	// 1. Empty config: derive all 5 roles purely from configured tanks (zero hardcoded vendor models).
	r := New(store, "")
	if err := r.SeedDefaultTanks(ctx, "http://gw/v1", []string{"openai/my-gpt", "anthropic/my-claude"}); err != nil {
		t.Fatalf("seed tanks: %v", err)
	}
	pols, err := r.EffectivePolicies(ctx, "")
	if err != nil {
		t.Fatalf("EffectivePolicies: %v", err)
	}
	byRole := make(map[Role]PolicyView)
	for _, p := range pols {
		byRole[p.Role] = p
		if strings.Contains(p.PrimaryModel, "gemini-4-neon") || strings.Contains(p.PrimaryModel, "qwen3.8") || strings.Contains(p.PrimaryModel, "MiniMax") {
			t.Fatalf("hardcoded personal model leaked into dynamic default for %s: %+v", p.Role, p)
		}
	}
	if byRole[RoleChat].PrimaryModel != "openai/my-gpt" {
		t.Fatalf("expected dynamic chat primary openai/my-gpt, got %q", byRole[RoleChat].PrimaryModel)
	}
	if byRole[RoleReview].Enabled {
		t.Fatal("review must be disabled by default")
	}
	if byRole[RoleReview].PrimaryModel != "anthropic/my-claude" {
		t.Fatalf("expected dynamic cross-family review primary anthropic/my-claude, got %q", byRole[RoleReview].PrimaryModel)
	}
	// MicroTask without config falls back to RoleFast with low effort.
	micro := r.ResolveMicroTask(ctx)
	if micro.Model != "openai/my-gpt" || micro.Effort != "low" {
		t.Fatalf("expected dynamic micro-task fallback openai/my-gpt (low), got %+v", micro)
	}

	// 2. Parse declarative YAML config (/etc/pantheon/config.yaml format).
	yamlBody := `roles:
  chat:
    primary: anthropic/my-claude
    fallbacks: []
  code:
    primary: openai/my-gpt
    fallbacks:
      - anthropic/my-claude
  fast:
    primary: openai/my-gpt
  deep:
    primary: anthropic/my-claude
  review:
    enabled: true
    primary: openai/my-gpt
  microTask: openai/my-gpt
`
	rc, err := ParseRolesConfigYAML([]byte(yamlBody))
	if err != nil {
		t.Fatalf("ParseRolesConfigYAML: %v", err)
	}
	r.SetRolesConfig(rc)
	pols, err = r.EffectivePolicies(ctx, "")
	if err != nil {
		t.Fatalf("EffectivePolicies after YAML: %v", err)
	}
	for _, p := range pols {
		byRole[p.Role] = p
	}
	if byRole[RoleChat].PrimaryModel != "anthropic/my-claude" {
		t.Fatalf("expected YAML chat primary anthropic/my-claude, got %q", byRole[RoleChat].PrimaryModel)
	}
	if byRole[RoleCode].PrimaryModel != "openai/my-gpt" || len(byRole[RoleCode].Fallbacks) != 1 {
		t.Fatalf("unexpected YAML code policy: %+v", byRole[RoleCode])
	}
	if !byRole[RoleReview].Enabled {
		t.Fatal("expected YAML review.enabled=true")
	}

	// 3. Runtime DB override beats YAML config.
	if _, err := r.SavePolicy(ctx, "global", RoleCode, "anthropic/my-claude", nil, true); err != nil {
		t.Fatalf("SavePolicy global override: %v", err)
	}
	dec := r.ResolveRole(ctx, RoleCode, "", "", "")
	if dec.Model != "anthropic/my-claude" {
		t.Fatalf("expected runtime DB override anthropic/my-claude to beat YAML, got %q", dec.Model)
	}
}

func TestDeclarativeFourTierRolesExcludeFrontierFromWorkhorseRoles(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	// 1. DefaultRolesConfig() is strictly model-agnostic and defaults frontier escalation to "gate".
	def := DefaultRolesConfig()
	if def.Chat.Primary != "" || def.Code.Primary != "" || def.Deep.Primary != "" || def.MicroTask != "" {
		t.Fatalf("DefaultRolesConfig must not hardcode model IDs: %+v", def)
	}
	if def.EffectiveFrontierEscalation() != "gate" {
		t.Fatalf("expected default escalateToFrontier=gate, got %q", def.EffectiveFrontierEscalation())
	}

	// 2. Seed arbitrary custom models purely from declarative YAML config with tiers.
	rawYAML := []byte(`
models:
  - id: sub/claude/custom-frontier-x
    tier: frontier
  - id: sub/codex/custom-worker-y
    tier: workhorse
  - id: sub/agy/custom-worker-g
    tier: workhorse
  - id: opencode-go/custom-fast-f
    tier: fast
  - id: local/custom-micro-m
    tier: micro
`)
	models, err := ParseModelsConfigYAML(rawYAML)
	if err != nil {
		t.Fatalf("ParseModelsConfigYAML: %v", err)
	}
	r := New(store, "")
	if err := r.SeedConfiguredModels(ctx, "http://gw/v1", "http://sub:9090", models); err != nil {
		t.Fatalf("SeedConfiguredModels: %v", err)
	}

	pols, err := r.EffectivePolicies(ctx, "")
	if err != nil {
		t.Fatalf("EffectivePolicies: %v", err)
	}
	byRole := make(map[Role]PolicyView, len(pols))
	for _, p := range pols {
		byRole[p.Role] = p
	}
	for _, nonDeep := range []Role{RoleChat, RoleCode, RoleFast, RoleReview} {
		p := byRole[nonDeep]
		if r.IsFrontier(p.PrimaryModel) {
			t.Fatalf("%s primary must not be a frontier model, got %q", nonDeep, p.PrimaryModel)
		}
		for _, fb := range p.Fallbacks {
			if r.IsFrontier(fb) {
				t.Fatalf("%s fallback must not contain frontier model %q", nonDeep, fb)
			}
		}
	}
	if byRole[RoleDeep].PrimaryModel != "sub/claude/custom-frontier-x" {
		t.Fatalf("expected RoleDeep to pick configured frontier model, got %+v", byRole[RoleDeep])
	}
	if byRole[RoleFast].PrimaryModel != "opencode-go/custom-fast-f" {
		t.Fatalf("expected RoleFast to pick configured fast model, got %+v", byRole[RoleFast])
	}
	if micro := r.ResolveMicroTask(ctx); micro.Model != "local/custom-micro-m" || micro.Effort != "low" {
		t.Fatalf("expected ResolveMicroTask to pick configured tier:micro model, got %+v", micro)
	}

	// 3. Even if all workhorse tanks are drained, emergency fallback for RoleCode
	// must NEVER pick a model marked tier: frontier in declarative config.
	tanks, _ := store.ListTanks(ctx)
	for _, tk := range tanks {
		if !r.IsFrontier(tk.LogicalModel) {
			tk.RemainingPct = 0
			_ = store.UpsertTank(ctx, &tk)
		}
	}
	codeDec := r.ResolveRole(ctx, RoleCode, "", "", "")
	if r.IsFrontier(codeDec.Model) {
		t.Fatalf("RoleCode emergency fallback must never select config tier:frontier model, got %q (%s)", codeDec.Model, codeDec.Reason)
	}
}

func TestPolicyRowWithEmptyFallbackListInheritsConfiguredChain(t *testing.T) {
	ctx := context.Background()
	r, store := newTestRouter(t)

	// A saved row that pins only its primary keeps the configured fallback chain.
	if err := store.UpsertModelPolicy(ctx, brain.ModelPolicy{
		Scope: "global", Role: "code", PrimaryModel: "sub/claude/sonnet-1", Fallbacks: []string{}, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertModelPolicy: %v", err)
	}
	pols, err := r.EffectivePolicies(ctx, "")
	if err != nil {
		t.Fatalf("EffectivePolicies: %v", err)
	}
	byRole := make(map[Role]PolicyView, len(pols))
	for _, p := range pols {
		byRole[p.Role] = p
	}
	code := byRole[RoleCode]
	if code.PrimaryModel != "sub/claude/sonnet-1" {
		t.Fatalf("row primary not applied: %+v", code)
	}
	if len(code.Fallbacks) != 2 || code.Fallbacks[0] != "sub/codex/coder-1" || code.Fallbacks[1] != "sub/claude/sonnet-1" {
		t.Fatalf("configured fallback chain not inherited: %+v", code.Fallbacks)
	}

	// A row that carries its own chain still replaces the configured one.
	if err := store.UpsertModelPolicy(ctx, brain.ModelPolicy{
		Scope: "global", Role: "code", PrimaryModel: "sub/claude/sonnet-1", Fallbacks: []string{"sub/codex/coder-1"}, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertModelPolicy: %v", err)
	}
	pols, err = r.EffectivePolicies(ctx, "")
	if err != nil {
		t.Fatalf("EffectivePolicies: %v", err)
	}
	for _, p := range pols {
		byRole[p.Role] = p
	}
	if got := byRole[RoleCode].Fallbacks; len(got) != 1 || got[0] != "sub/codex/coder-1" {
		t.Fatalf("row fallback chain not applied: %+v", got)
	}

	// The chat role keeps its own meaning: an empty list clears the chain.
	if err := store.UpsertModelPolicy(ctx, brain.ModelPolicy{
		Scope: "global", Role: "chat", PrimaryModel: "gemini/model-chat", Fallbacks: []string{}, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertModelPolicy: %v", err)
	}
	pols, err = r.EffectivePolicies(ctx, "")
	if err != nil {
		t.Fatalf("EffectivePolicies: %v", err)
	}
	for _, p := range pols {
		byRole[p.Role] = p
	}
	if got := byRole[RoleChat].Fallbacks; len(got) != 0 {
		t.Fatalf("chat fallback list not cleared: %+v", got)
	}
}

func TestPolicyProvenanceExposesWinningScopeAndProjectOverride(t *testing.T) {
	ctx := context.Background()
	r, store := newTestRouter(t)

	policyFor := func(projectID string, role Role) PolicyView {
		t.Helper()
		pols, err := r.EffectivePolicies(ctx, projectID)
		if err != nil {
			t.Fatalf("EffectivePolicies: %v", err)
		}
		for _, p := range pols {
			if p.Role == role {
				return p
			}
		}
		t.Fatalf("role %s missing", role)
		return PolicyView{}
	}

	// A role without any persisted row comes from config.
	if got := policyFor("", RoleFast); got.EffectiveScope != "config" || got.IsOverride {
		t.Fatalf("config policy provenance: %+v", got)
	}

	// A global row wins over config and names its own scope.
	if err := store.UpsertModelPolicy(ctx, brain.ModelPolicy{
		Scope: "global", Role: "code", PrimaryModel: "sub/claude/sonnet-1", Fallbacks: []string{}, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertModelPolicy: %v", err)
	}
	global := policyFor("", RoleCode)
	if global.PrimaryModel != "sub/claude/sonnet-1" || !global.IsOverride || global.EffectiveScope != "global" {
		t.Fatalf("global provenance: %+v", global)
	}
	if global.OverrideScope == nil || *global.OverrideScope != "global" || global.OverrideUpdatedAt == nil {
		t.Fatalf("global override details: %+v", global)
	}

	// A project row that pins a value different from the inherited parent is an override.
	if err := store.UpsertModelPolicy(ctx, brain.ModelPolicy{
		Scope: "project:demo", Role: "code", PrimaryModel: "sub/agy/pro-1", Fallbacks: []string{}, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertModelPolicy: %v", err)
	}
	project := policyFor("demo", RoleCode)
	if project.PrimaryModel != "sub/agy/pro-1" || !project.IsOverride {
		t.Fatalf("project override not reported: %+v", project)
	}
	if project.EffectiveScope != "project:demo" {
		t.Fatalf("winning scope not exposed: %+v", project)
	}
	if project.OverrideScope == nil || *project.OverrideScope != "project:demo" {
		t.Fatalf("project override scope: %+v", project)
	}

	// A project row that repeats the inherited value is not an override but still owns the scope.
	if err := store.UpsertModelPolicy(ctx, brain.ModelPolicy{
		Scope: "project:demo", Role: "code", PrimaryModel: "sub/claude/sonnet-1", Fallbacks: []string{}, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertModelPolicy: %v", err)
	}
	same := policyFor("demo", RoleCode)
	if same.IsOverride {
		t.Fatalf("row matching the inherited parent reported as override: %+v", same)
	}
	if same.EffectiveScope != "project:demo" {
		t.Fatalf("winning scope not exposed: %+v", same)
	}
}
