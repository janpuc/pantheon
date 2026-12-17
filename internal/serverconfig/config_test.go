package serverconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerModeConfig(t *testing.T) {
	for _, raw := range []string{"", "worker: {}", "worker: {mode: auto}", "worker: {mode: agent}", "worker: {mode: bundle}"} {
		cfg, err := ParseYAML([]byte(raw))
		if err != nil || !cfg.Worker.Mode.Valid() {
			t.Fatalf("could not load worker mode from %q: %+v %v", raw, cfg.Worker, err)
		}
	}
	if cfg, err := ParseYAML(nil); err != nil || cfg.Worker.Mode != WorkerModeAuto {
		t.Fatalf("default worker mode was not auto: %+v %v", cfg.Worker, err)
	}
	if _, err := ParseYAML([]byte("worker: {mode: invalid}")); err == nil {
		t.Fatal("invalid worker mode was accepted")
	}
}

func TestWorkerBudgetConfig(t *testing.T) {
	cfg, err := ParseYAML([]byte(`worker:
  budget: {maxSteps: 5, maxWallSec: 800, maxTokens: 140000, maxInputTokens: 2000000, maxCostUSD: 1.5}
  agentBudget: {maxSteps: 45, maxWallSec: 1800, maxTokens: 190000, maxInputTokens: 4000000, maxCostUSD: 2.5}
`))
	if err != nil {
		t.Fatal(err)
	}
	if want := (WorkerBudget{MaxSteps: 5, MaxWallSec: 800, MaxTokens: 140000, MaxInputTokens: 2000000, MaxCostUSD: 1.5}); cfg.Worker.Budget != want {
		t.Fatalf("worker.budget = %+v, want %+v", cfg.Worker.Budget, want)
	}
	if want := (WorkerBudget{MaxSteps: 45, MaxWallSec: 1800, MaxTokens: 190000, MaxInputTokens: 4000000, MaxCostUSD: 2.5}); cfg.Worker.AgentBudget != want {
		t.Fatalf("worker.agentBudget = %+v, want %+v", cfg.Worker.AgentBudget, want)
	}
}

func TestWorkerMaxInputTokensConfig(t *testing.T) {
	cfg, err := ParseYAML([]byte("worker: {maxInputTokens: 1234}"))
	if err != nil || cfg.Worker.MaxInputTokens != 1234 {
		t.Fatalf("invalid input budget config: %+v %v", cfg.Worker, err)
	}
	cfg = ApplyEnv(cfg, func(k string) string {
		if k == "PANTHEON_WORKER_MAX_INPUT_TOKENS" {
			return "5678"
		}
		return ""
	})
	if cfg.Worker.MaxInputTokens != 5678 {
		t.Fatalf("env did not override the input budget: %+v", cfg.Worker)
	}
}

func TestLoadBrainAndRolesConfigWithEnvOverride(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `roles:
  chat:
    primary: sub/provider/model-a
  microTask: local/small-model
brain:
  embedUrl: http://embed.local:8080/v1/
  embedModel: my-embed-v1
  rerankUrl: http://rerank.local:8080/v1/
  rerankModel: my-rerank-v1
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Roles.Chat.Primary != "sub/provider/model-a" || cfg.Roles.MicroTask != "local/small-model" {
		t.Fatalf("unexpected roles: %+v", cfg.Roles)
	}
	if cfg.Brain.EmbedURL != "http://embed.local:8080/v1" || cfg.Brain.EmbedModel != "my-embed-v1" {
		t.Fatalf("unexpected embed config: %+v", cfg.Brain)
	}
	if cfg.Brain.RerankURL != "http://rerank.local:8080/v1" || cfg.Brain.RerankModel != "my-rerank-v1" {
		t.Fatalf("unexpected rerank config: %+v", cfg.Brain)
	}

	overridden := ApplyEnv(cfg, func(k string) string {
		switch k {
		case "PANTHEON_EMBED_MODEL":
			return "override-embed"
		case "PANTHEON_RERANK_MODEL":
			return "override-rerank"
		default:
			return ""
		}
	})
	if overridden.Brain.EmbedModel != "override-embed" || overridden.Brain.RerankModel != "override-rerank" {
		t.Fatalf("env override failed: %+v", overridden.Brain)
	}
}

func TestLoadProvidersBrainExtrasFallbackAndGitConfig(t *testing.T) {
	raw := []byte(`roles:
  microTask: local/qwen3-1.7b
  microTaskFallback: gemini/gemini-3.5-flash-lite
brain:
  embedUrl: https://api.openai.com/v1/
  embedModel: text-embedding-3-small
  embedQueryPrefix: "q: "
  embedDocumentPrefix: "d: "
  embedDimensions: 512
  rerankUrl: http://rerank.local:8080/
  rerankModel: bge-reranker
providers:
  openai:
    baseUrl: https://api.openai.com/v1/
    apiKeyEnv: OPENAI_API_KEY
  openrouter:
    baseUrl: https://openrouter.ai/api/v1
    stripPrefix: false
git:
  provider: forgejo
  host: git.example.com
  apiBase: https://git.example.com/api/v1/
`)
	cfg, err := ParseYAML(raw)
	if err != nil {
		t.Fatalf("ParseYAML: %v", err)
	}
	cfg = ApplyEnv(cfg, func(k string) string {
		switch k {
		case "OPENAI_API_KEY":
			return "sk-oa"
		case "PANTHEON_PROVIDER_OPENROUTER_API_KEY":
			return "sk-or"
		case "PANTHEON_EMBED_API_KEY":
			return "emb-key"
		case "PANTHEON_RERANK_API_KEY":
			return "rr-key"
		default:
			return ""
		}
	})
	if cfg.Roles.MicroTaskFallback != "gemini/gemini-3.5-flash-lite" {
		t.Fatalf("unexpected microTaskFallback: %+v", cfg.Roles)
	}
	if cfg.Brain.EmbedAPIKey != "emb-key" || cfg.Brain.RerankAPIKey != "rr-key" || cfg.Brain.EmbedDimensions != 512 || cfg.Brain.EmbedQueryPrefix != "q: " {
		t.Fatalf("unexpected brain extras: %+v", cfg.Brain)
	}
	if cfg.Providers["openai"].APIKey != "sk-oa" || cfg.Providers["openrouter"].APIKey != "sk-or" || cfg.Providers["openrouter"].StripPrefix == nil || *cfg.Providers["openrouter"].StripPrefix {
		t.Fatalf("unexpected providers: %+v", cfg.Providers)
	}
	if cfg.Git.Provider != "forgejo" || cfg.Git.Host != "git.example.com" || cfg.Git.APIBase != "https://git.example.com/api/v1" {
		t.Fatalf("unexpected git config: %+v", cfg.Git)
	}
}

func TestLoadDeclarativeModelsCatalogAndFrontierEscalation(t *testing.T) {
	raw := []byte(`models:
  - id: sub/claude/custom-frontier-x
    tier: frontier
  - id: sub/codex/custom-worker-y
    tier: workhorse
  - id: local/custom-micro-m
    tier: micro
roles:
  code:
    primary: sub/codex/custom-worker-y
  deep:
    primary: sub/claude/custom-frontier-x
  escalateToFrontier: gate
`)
	cfg, err := ParseYAML(raw)
	if err != nil {
		t.Fatalf("ParseYAML: %v", err)
	}
	if len(cfg.Models) != 3 {
		t.Fatalf("expected 3 models, got %d", len(cfg.Models))
	}
	if cfg.Models[0].Adapter != "claude-cli" || cfg.Models[0].Pool != "claude" || cfg.Models[0].Tier != "frontier" {
		t.Fatalf("unexpected model[0] inference: %+v", cfg.Models[0])
	}
	if cfg.Models[1].Adapter != "codex-cli" || cfg.Models[1].Pool != "chatgpt" || cfg.Models[1].Tier != "workhorse" {
		t.Fatalf("unexpected model[1] inference: %+v", cfg.Models[1])
	}
	if cfg.Models[2].Adapter != "api" || cfg.Models[2].CostTier != "local" || cfg.Models[2].Tier != "micro" {
		t.Fatalf("unexpected model[2] inference: %+v", cfg.Models[2])
	}
	if cfg.Roles.EffectiveFrontierEscalation() != "gate" {
		t.Fatalf("expected escalateToFrontier=gate, got %q", cfg.Roles.EffectiveFrontierEscalation())
	}
}

func TestDefaultTimezoneEnvValidation(t *testing.T) {
	for raw, want := range map[string]string{
		"": "UTC", "invalid/zone": "UTC", "Local": "UTC", " Europe/Paris ": "Europe/Paris",
	} {
		cfg := ApplyEnv(Config{}, func(key string) string {
			if key == "PANTHEON_DEFAULT_TIMEZONE" {
				return raw
			}
			return ""
		})
		if cfg.DefaultTimezone != want {
			t.Errorf("timezone %q became %q, want %q", raw, cfg.DefaultTimezone, want)
		}
	}
}
