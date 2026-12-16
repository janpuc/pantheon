package router

import (
	"context"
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

func TestBuiltinSubscriptionTanksRegistration(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "sub.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	// 1. Verify exact built-in metadata for the two newly registered subscription tanks.
	fable, ok := BuiltinSubscriptionTank("sub/claude/claude-fable-5-2")
	if !ok {
		t.Fatal("expected sub/claude/claude-fable-5-2 to be registered in built-in subscription tanks")
	}
	if fable.Adapter != "claude-cli" || fable.CostTier != "included" || fable.Pool != "claude" || fable.Tier != TierFrontier {
		t.Fatalf("unexpected sub/claude/claude-fable-5-2 spec: %+v", fable)
	}
	if got := PoolForModel("sub/claude/claude-fable-5-2"); got != "claude" {
		t.Fatalf("expected pool claude for claude-fable-5-2, got %q", got)
	}

	sol, ok := BuiltinSubscriptionTank("sub/codex/gpt-6.2-sol")
	if !ok {
		t.Fatal("expected sub/codex/gpt-6.2-sol to be registered in built-in subscription tanks")
	}
	if sol.Adapter != "codex-cli" || sol.CostTier != "included" || sol.Pool != "chatgpt" || sol.Tier != TierWorkhorse {
		t.Fatalf("unexpected sub/codex/gpt-6.2-sol spec: %+v", sol)
	}
	if got := PoolForModel("sub/codex/gpt-6.2-sol"); got != "chatgpt" {
		t.Fatalf("expected pool chatgpt for gpt-6.2-sol, got %q", got)
	}

	// 2. Verify SeedSubscriptionTanks with empty list seeds the built-in tanks into the store.
	r := New(store, "")
	if err := r.SeedSubscriptionTanks(ctx, "http://sub-runner:9090", nil); err != nil {
		t.Fatalf("SeedSubscriptionTanks: %v", err)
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
		{"sub/claude/claude-fable-5-2", "claude-cli", "included"},
		{"sub/codex/gpt-6.2-sol", "codex-cli", "included"},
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

func TestIsFrontierModel(t *testing.T) {
	cases := []struct {
		model string
		want  bool
	}{
		{"sub/claude/claude-fable-5-2", true},
		{"anthropic/claude-fable-5-2", true},
		{"claude-fable-5-2", true},
		{"SUB/CLAUDE/CLAUDE-FABLE-5-2", true},
		{"sub/codex/gpt-6.3-astra", true},
		{"openai/gpt-6.3-astra", true},
		{"gpt-6.3-astra", true},
		{"sub/google-ai-ultra/gemini-4-carbon", true},
		{"gemini/gemini-4-carbon", true},
		{"gemini-4-carbon", true},
		{"sub/codex/gpt-6.2-sol", false},
		{"sub/agy/gemini-4-neon", false},
		{"sub/claude/claude-opus-5-5", false},
		{"sub/claude/claude-sonnet-5-5", false},
		{"sub/agy/gemini-4-hydrogen", false},
		{"opencode-go/deepseek-v4.1-flash", false},
		{"minimax/MiniMax-M3.1-Flash", false},
		{"local/qwen3-1.7b", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsFrontierModel(tc.model); got != tc.want {
			t.Errorf("IsFrontierModel(%q) = %v, want %v", tc.model, got, tc.want)
		}
	}
}

func TestNextCrossFamilyFallback(t *testing.T) {
	cases := []struct {
		name       string
		current    string
		candidates []string
		want       string
	}{
		{
			name:       "skips same openai family and picks deepseek",
			current:    "sub/codex/gpt-6.2-sol",
			candidates: []string{"sub/codex/gpt-6.3-astra", "openai/gpt-6.2-sol", "opencode-go/deepseek-v4.1-flash", "sub/agy/gemini-4-neon"},
			want:       "opencode-go/deepseek-v4.1-flash",
		},
		{
			name:       "skips same anthropic family across prefixes",
			current:    "sub/claude/claude-opus-5-5",
			candidates: []string{"sub/claude/claude-sonnet-5-5", "anthropic/claude-fable-5-2", "sub/codex/gpt-6.2-sol", "sub/agy/gemini-4-neon"},
			want:       "sub/codex/gpt-6.2-sol",
		},
		{
			name:       "skips same gemini family across agy and google-ai-ultra",
			current:    "sub/agy/gemini-4-neon",
			candidates: []string{"sub/agy/gemini-4-hydrogen", "sub/google-ai-ultra/gemini-4-carbon", "sub/claude/claude-opus-5-5"},
			want:       "sub/claude/claude-opus-5-5",
		},
		{
			name:       "returns empty when all candidates are same family",
			current:    "sub/agy/gemini-4-neon",
			candidates: []string{"sub/agy/gemini-4-hydrogen", "gemini/gemini-3.5-flash-lite"},
			want:       "",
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
			candidates: []string{"", "sub/codex/gpt-6.2-sol"},
			want:       "sub/codex/gpt-6.2-sol",
		},
	}
	for _, tc := range cases {
		if got := NextCrossFamilyFallback(tc.current, tc.candidates); got != tc.want {
			t.Errorf("%s: NextCrossFamilyFallback(%q, %v) = %q, want %q", tc.name, tc.current, tc.candidates, got, tc.want)
		}
	}
}
