package router

import (
	"context"
	"github.com/janpuc/pantheon/internal/modelinfo"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestTankPoolingAndGuard(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "r.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	soon := time.Now().UTC().Add(2 * time.Hour)
	later := time.Now().UTC().Add(24 * time.Hour)
	_ = store.UpsertTank(ctx, &brain.Tank{
		ID: "neon-api", LogicalModel: "gemini/gemini-4-neon", EngineAdapter: "api",
		CostTier: "metered", RemainingPct: 100, Priority: 20, Enabled: true,
	})
	_ = store.UpsertTank(ctx, &brain.Tank{
		ID: "neon-sub-5h", LogicalModel: "gemini/gemini-4-neon", EngineAdapter: "pi-rpc",
		CostTier: "sub", WindowType: "5h", RemainingPct: 60, ResetAt: &soon, Priority: 10, Enabled: true,
	})
	_ = store.UpsertTank(ctx, &brain.Tank{
		ID: "neon-sub-week", LogicalModel: "gemini/gemini-4-neon", EngineAdapter: "acp",
		CostTier: "sub", WindowType: "weekly", RemainingPct: 90, ResetAt: &later, Priority: 10, Enabled: true,
	})
	_ = store.UpsertTank(ctx, &brain.Tank{
		ID: "sonnet-api", LogicalModel: "anthropic/claude-sonnet-5-5", EngineAdapter: "api",
		CostTier: "metered", RemainingPct: 100, Priority: 20, Enabled: true,
	})

	r := New(store, "gemini/gemini-4-neon")
	chosen, err := r.SelectTank(ctx, "gemini/gemini-4-neon")
	if err != nil || chosen.ID != "neon-sub-5h" {
		t.Fatalf("expected expiring 5h sub tank first, got %+v err=%v", chosen, err)
	}

	// Adversarial reviewer must pick cross-family from gemini builder.
	rev, err := r.SelectForRole(ctx, RoleAdversarialReviewer, "", "gemini/gemini-4-neon")
	if err != nil || !strings.Contains(rev.LogicalModel, "claude") {
		t.Fatalf("expected cross-family reviewer, got %+v err=%v", rev, err)
	}

	// Hard-deny policy checks.
	if err := CheckCommand("git push --force origin main"); err == nil {
		t.Fatalf("expected force push main to be denied")
	}
	if err := CheckCommand("kubectl delete pvc data-0"); err == nil {
		t.Fatalf("expected kubectl delete pvc to be denied")
	}
	if err := CheckCommand("go test -race ./..."); err != nil {
		t.Fatalf("expected safe command allowed, got %v", err)
	}

	redacted := RedactSecrets("Authorization: Bearer supersecretvalue1234567890")
	if strings.Contains(redacted, "supersecretvalue") {
		t.Fatalf("secret was not redacted: %s", redacted)
	}
}

func TestOllamaLocalTierAndZeroCostParity(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "ollama.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	r := New(store, "")
	if err := r.SeedDefaultTanks(ctx, "http://localhost:11434/v1", []string{"ollama/qwen3:8b", "local/qwen3-1.7b"}); err != nil {
		t.Fatalf("SeedDefaultTanks: %v", err)
	}
	tanks, err := store.ListTanks(ctx)
	if err != nil {
		t.Fatalf("ListTanks: %v", err)
	}
	var foundOllama bool
	for _, tk := range tanks {
		if tk.LogicalModel == "ollama/qwen3:8b" {
			foundOllama = true
			if tk.CostTier != "local" {
				t.Fatalf("expected ollama model cost tier 'local', got %q", tk.CostTier)
			}
		}
	}
	if !foundOllama {
		t.Fatalf("expected ollama/qwen3:8b tank to be seeded")
	}
	if c := EstimateCostUSD("ollama/qwen3:8b", 100000, 0, 50000); c != 0 {
		t.Fatalf("expected $0 EstimateCostUSD for ollama/, got %f", c)
	}
	if c := EstimateListCostUSD("ollama/qwen3:8b", 100000, 0, 50000); c != 0 {
		t.Fatalf("expected $0 EstimateListCostUSD for ollama/, got %f", c)
	}
}

func TestDeclarativeModelsCatalogAndPrefixInference(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "sub.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	rawYAML := []byte(`
models:
  - id: sub/claude/custom-frontier-x
    tier: frontier
  - id: sub/codex/custom-worker-y
    tier: workhorse
  - id: sub/agy/custom-fast-z
    tier: fast
  - id: sub/google-ai-ultra/custom-ultra-u
    tier: frontier
  - id: local/custom-micro-m
    tier: micro
  - id: acme/custom-api-a
    tier: workhorse
`)
	models, err := ParseModelsConfigYAML(rawYAML)
	if err != nil {
		t.Fatalf("ParseModelsConfigYAML: %v", err)
	}
	r := New(store, "")
	if err := r.SeedConfiguredModels(ctx, "http://gw/v1", "http://sub-runner:9090", models); err != nil {
		t.Fatalf("SeedConfiguredModels: %v", err)
	}

	// Verify prefix-based inference and declarative tier lookup.
	if !r.IsFrontier("sub/claude/custom-frontier-x") || !r.IsFrontier("sub/google-ai-ultra/custom-ultra-u") {
		t.Fatal("expected configured tier: frontier models to report IsFrontier=true")
	}
	if r.IsFrontier("sub/codex/custom-worker-y") || r.IsFrontier("sub/agy/custom-fast-z") || r.IsFrontier("local/custom-micro-m") || r.IsFrontier("unknown/model") {
		t.Fatal("expected non-frontier or unconfigured models to report IsFrontier=false")
	}
	if got := r.PoolForModel("sub/claude/custom-frontier-x"); got != "claude" {
		t.Fatalf("expected inferred pool claude, got %q", got)
	}
	if got := r.PoolForModel("sub/codex/custom-worker-y"); got != "chatgpt" {
		t.Fatalf("expected inferred pool chatgpt, got %q", got)
	}
	if got := r.PoolForModel("sub/agy/custom-fast-z"); got != "google" {
		t.Fatalf("expected inferred pool google, got %q", got)
	}

	tanks, err := store.ListTanks(ctx)
	if err != nil {
		t.Fatalf("ListTanks: %v", err)
	}
	byModel := make(map[string]brain.Tank, len(tanks))
	for _, tk := range tanks {
		byModel[tk.LogicalModel] = tk
	}
	for _, want := range []struct {
		model   string
		adapter string
		cost    string
	}{
		{"sub/claude/custom-frontier-x", "claude-cli", "included"},
		{"sub/codex/custom-worker-y", "codex-cli", "included"},
		{"sub/agy/custom-fast-z", "acp", "included"},
		{"sub/google-ai-ultra/custom-ultra-u", "pi-rpc", "included"},
		{"local/custom-micro-m", "api", "local"},
		{"acme/custom-api-a", "api", "metered"},
	} {
		tk, exists := byModel[want.model]
		if !exists {
			t.Fatalf("expected seeded tank for %s", want.model)
		}
		if tk.EngineAdapter != want.adapter || tk.CostTier != want.cost || !tk.Enabled {
			t.Fatalf("unexpected seeded tank for %s: %+v", want.model, tk)
		}
	}
}

func TestNextCrossFamilyFallback(t *testing.T) {
	t.Cleanup(func() { modelinfo.Load(nil) })
	modelinfo.Load(map[string]modelinfo.Info{
		"sub/codex/worker-a": {Family: "fam-o"}, "sub/codex/worker-b": {Family: "fam-o"}, "openai/worker-c": {Family: "fam-o"},
		"sub/claude/worker-a": {Family: "fam-a"}, "sub/claude/worker-b": {Family: "fam-a"}, "anthropic/claude-c": {Family: "fam-a"},
		"sub/codex/worker-x": {Family: "fam-o"},
	})
	cases := []struct {
		name       string
		current    string
		candidates []string
		want       string
	}{
		{
			name:       "skips same openai family and picks custom provider",
			current:    "sub/codex/worker-a",
			candidates: []string{"sub/codex/worker-b", "openai/worker-c", "acme/model-fast", "sub/agy/model-g"},
			want:       "acme/model-fast",
		},
		{
			name:       "skips same anthropic family across prefixes",
			current:    "sub/claude/worker-a",
			candidates: []string{"sub/claude/worker-b", "anthropic/claude-c", "sub/codex/worker-x"},
			want:       "sub/codex/worker-x",
		},
		{
			name:       "handles custom unknown provider prefixes",
			current:    "acme/model-a",
			candidates: []string{"acme/model-b", "zephyr/model-z"},
			want:       "zephyr/model-z",
		},
		{
			name:       "empty current returns first non-empty candidate",
			current:    "",
			candidates: []string{"", "sub/codex/custom-worker-y"},
			want:       "sub/codex/custom-worker-y",
		},
	}
	for _, tc := range cases {
		if got := NextCrossFamilyFallback(tc.current, tc.candidates, nil); got != tc.want {
			t.Errorf("%s: NextCrossFamilyFallback(%q, %v) = %q, want %q", tc.name, tc.current, tc.candidates, got, tc.want)
		}
	}
}

func TestCodeRoleRespectsFlatOrderAndPoolConcurrency(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "flat.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()
	r := New(store, "sub/agy/claude-work-a")
	catalog := []ModelConfig{
		{ID: "alibaba/flat-a", DisplayName: "flat-a", Tier: TierWorkhorse},
		{ID: "minimax/flat-b", DisplayName: "flat-b", Tier: TierWorkhorse},
		{ID: "sub/codex/sub-a", DisplayName: "sub-a", Tier: TierWorkhorse},
		{ID: "anthropic/metered-a", DisplayName: "metered-a", Tier: TierWorkhorse},
	}
	if err := r.SeedConfiguredModels(ctx, "http://gw/v1", "http://sub:9090", catalog); err != nil {
		t.Fatalf("SeedConfiguredModels: %v", err)
	}
	r.SetRolesConfig(RolesConfig{
		Code: RoleConfig{
			Primary:   "alibaba/flat-a",
			Fallbacks: []string{"minimax/flat-b", "sub/codex/sub-a", "anthropic/metered-a"},
		},
		PoolConcurrency: map[string]int{"alibaba": 3, "chatgpt": 1},
	})

	// 1. Flat primary comes before included sub/* when configured first.
	dec := r.ResolveRole(ctx, RoleCode, "demo", "", "")
	if dec.Model != "alibaba/flat-a" {
		t.Fatalf("expected flat primary alibaba/flat-a before sub/*, got %+v", dec)
	}

	// 2. When alibaba hits concurrency cap 3/3, router skips to minimax/flat-b with clear reason.
	r.SetActivePoolCounter(func(_ context.Context, pool string) int {
		if pool == "alibaba" {
			return 3
		}
		return 0
	})
	dec = r.ResolveRole(ctx, RoleCode, "demo", "", "")
	if dec.Model != "minimax/flat-b" || !strings.Contains(dec.Reason, "concurrency cap 3/3") {
		t.Fatalf("expected failover to minimax/flat-b with concurrency cap reason, got %+v", dec)
	}
}
