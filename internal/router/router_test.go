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
