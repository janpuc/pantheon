package serverconfig

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/router"
	"go.yaml.in/yaml/v3"
)

// BrainConfig configures optional semantic embedding and reranking endpoints, keys, prefixes, and model names.
type BrainConfig struct {
	EmbedURL            string `yaml:"embedUrl" json:"embedUrl"`
	EmbedModel          string `yaml:"embedModel" json:"embedModel"`
	EmbedAPIKey         string `yaml:"embedApiKey,omitempty" json:"-"`
	EmbedQueryPrefix    string `yaml:"embedQueryPrefix,omitempty" json:"embedQueryPrefix,omitempty"`
	EmbedDocumentPrefix string `yaml:"embedDocumentPrefix,omitempty" json:"embedDocumentPrefix,omitempty"`
	EmbedDimensions     int    `yaml:"embedDimensions,omitempty" json:"embedDimensions,omitempty"`
	RerankURL           string `yaml:"rerankUrl" json:"rerankUrl"`
	RerankModel         string `yaml:"rerankModel" json:"rerankModel"`
	RerankAPIKey        string `yaml:"rerankApiKey,omitempty" json:"-"`
}

// ProviderConfig defines one optional direct upstream LLM provider (e.g. openai, openrouter, anthropic, ollama).
type ProviderConfig struct {
	BaseURL       string `yaml:"baseUrl" json:"baseUrl"`
	APIKey        string `yaml:"apiKey,omitempty" json:"-"`
	APIKeyEnv     string `yaml:"apiKeyEnv,omitempty" json:"apiKeyEnv,omitempty"`
	StripPrefix   *bool  `yaml:"stripPrefix,omitempty" json:"stripPrefix,omitempty"`
	SessionHeader string `yaml:"sessionHeader,omitempty" json:"sessionHeader,omitempty"`
}

// GitConfig configures PR shipping forge provider, host, API base URL, and default commit identity.
type GitConfig struct {
	Provider       string `yaml:"provider,omitempty" json:"provider,omitempty"`
	Host           string `yaml:"host,omitempty" json:"host,omitempty"`
	APIBase        string `yaml:"apiBase,omitempty" json:"apiBase,omitempty"`
	AuthorName     string `yaml:"authorName,omitempty" json:"authorName,omitempty"`
	AuthorEmail    string `yaml:"authorEmail,omitempty" json:"authorEmail,omitempty"`
	CommitterName  string `yaml:"committerName,omitempty" json:"committerName,omitempty"`
	CommitterEmail string `yaml:"committerEmail,omitempty" json:"committerEmail,omitempty"`
}

type WorkerMode string

const (
	WorkerModeAuto   WorkerMode = "auto"
	WorkerModeAgent  WorkerMode = "agent"
	WorkerModeBundle WorkerMode = "bundle"
)

func (m WorkerMode) Valid() bool {
	return m == WorkerModeAuto || m == WorkerModeAgent || m == WorkerModeBundle
}

type WorkerConfig struct {
	Mode           WorkerMode   `yaml:"mode" json:"mode"`
	Budget         WorkerBudget `yaml:"budget,omitempty" json:"budget,omitempty"`
	AgentBudget    WorkerBudget `yaml:"agentBudget,omitempty" json:"agentBudget,omitempty"`
	MaxInputTokens int          `yaml:"maxInputTokens,omitempty" json:"maxInputTokens,omitempty"`
}

type WorkerBudget struct {
	MaxSteps       int     `yaml:"maxSteps,omitempty" json:"maxSteps,omitempty"`
	MaxWallSec     int     `yaml:"maxWallSec,omitempty" json:"maxWallSec,omitempty"`
	MaxTokens      int     `yaml:"maxTokens,omitempty" json:"maxTokens,omitempty"`
	MaxInputTokens int     `yaml:"maxInputTokens,omitempty" json:"maxInputTokens,omitempty"`
	MaxCostUSD     float64 `yaml:"maxCostUSD,omitempty" json:"maxCostUSD,omitempty"`
}

// SpotlightConfig configures optional Spotlight attention-model scoring for tool-output
// shaping, semantic file search and verbatim cold-resume compaction.
type SpotlightConfig struct {
	Enabled   *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	URL       string `yaml:"url,omitempty" json:"url,omitempty"`
	Token     string `yaml:"token,omitempty" json:"-"`
	Thinking  string `yaml:"thinking,omitempty" json:"thinking,omitempty"`
	TimeoutMs int    `yaml:"timeoutMs,omitempty" json:"timeoutMs,omitempty"`
}

func (s SpotlightConfig) IsEnabled() bool {
	return s.Enabled != nil && *s.Enabled
}

// Config is the declarative server configuration loaded from /etc/pantheon/config.yaml
// and optionally overridden by environment variables.
type Config struct {
	Worker          WorkerConfig              `yaml:"worker" json:"worker"`
	DefaultTimezone string                    `yaml:"defaultTimezone,omitempty" json:"defaultTimezone,omitempty"`
	Models          []router.ModelConfig      `yaml:"models,omitempty" json:"models,omitempty"`
	Roles           router.RolesConfig        `yaml:"roles" json:"roles"`
	Brain           BrainConfig               `yaml:"brain" json:"brain"`
	Spotlight       SpotlightConfig           `yaml:"spotlight,omitempty" json:"spotlight,omitempty"`
	Providers       map[string]ProviderConfig `yaml:"providers,omitempty" json:"providers,omitempty"`
	Git             GitConfig                 `yaml:"git,omitempty" json:"git,omitempty"`
}

// Load reads Config from path (if non-empty) and overlays environment variable overrides.
func Load(path string) (Config, error) {
	var cfg Config
	path = strings.TrimSpace(path)
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("read pantheon server config %s: %w", path, err)
		}
		parsed, err := ParseYAML(raw)
		if err != nil {
			return Config{}, err
		}
		cfg = parsed
	}
	cfg = ApplyEnv(cfg, os.Getenv)
	return cfg, nil
}

// ParseYAML parses /etc/pantheon/config.yaml bytes into a sanitized Config.
func ParseYAML(raw []byte) (Config, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return sanitizeConfig(Config{}), nil
	}
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse pantheon server config yaml: %w", err)
	}
	roles, err := router.ParseRolesConfigYAML(raw)
	if err != nil {
		return Config{}, err
	}
	if cfg.Worker.Mode != "" && !cfg.Worker.Mode.Valid() {
		return Config{}, fmt.Errorf("worker.mode must be auto, agent or bundle")
	}
	cfg.Roles = roles
	cfg.Models = router.SanitizeModelsConfig(cfg.Models)
	return sanitizeConfig(cfg), nil
}

// ApplyEnv overlays PANTHEON_* environment variables onto cfg when non-empty.
func ApplyEnv(cfg Config, getenv func(string) string) Config {
	if getenv == nil {
		return cfg
	}
	for _, ov := range []struct {
		env  string
		dst  *string
		trim bool
	}{
		{"PANTHEON_DEFAULT_TIMEZONE", &cfg.DefaultTimezone, true},
		{"PANTHEON_EMBED_URL", &cfg.Brain.EmbedURL, true},
		{"PANTHEON_EMBED_MODEL", &cfg.Brain.EmbedModel, true},
		{"PANTHEON_EMBED_API_KEY", &cfg.Brain.EmbedAPIKey, true},
		{"PANTHEON_EMBED_QUERY_PREFIX", &cfg.Brain.EmbedQueryPrefix, false},
		{"PANTHEON_EMBED_DOCUMENT_PREFIX", &cfg.Brain.EmbedDocumentPrefix, false},
		{"PANTHEON_RERANK_URL", &cfg.Brain.RerankURL, true},
		{"PANTHEON_RERANK_MODEL", &cfg.Brain.RerankModel, true},
		{"PANTHEON_RERANK_API_KEY", &cfg.Brain.RerankAPIKey, true},
		{"PANTHEON_GIT_PROVIDER", &cfg.Git.Provider, true},
		{"PANTHEON_GIT_HOST", &cfg.Git.Host, true},
		{"PANTHEON_GIT_API_BASE", &cfg.Git.APIBase, true},
		{"PANTHEON_GIT_AUTHOR_NAME", &cfg.Git.AuthorName, true},
		{"PANTHEON_GIT_AUTHOR_EMAIL", &cfg.Git.AuthorEmail, true},
		{"PANTHEON_GIT_COMMITTER_NAME", &cfg.Git.CommitterName, true},
		{"PANTHEON_GIT_COMMITTER_EMAIL", &cfg.Git.CommitterEmail, true},
		{"PANTHEON_SPOTLIGHT_URL", &cfg.Spotlight.URL, true},
		{"PANTHEON_SPOTLIGHT_TOKEN", &cfg.Spotlight.Token, true},
		{"PANTHEON_SPOTLIGHT_THINKING", &cfg.Spotlight.Thinking, true},
	} {
		v := getenv(ov.env)
		if ov.trim {
			v = strings.TrimSpace(v)
		}
		if v != "" {
			*ov.dst = v
		}
	}
	if v := strings.TrimSpace(getenv("PANTHEON_SPOTLIGHT_ENABLED")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.Spotlight.Enabled = &b
		}
	}
	if v := strings.TrimSpace(getenv("PANTHEON_SPOTLIGHT_TIMEOUT_MS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Spotlight.TimeoutMs = n
		}
	}
	if v := strings.TrimSpace(getenv("PANTHEON_EMBED_DIMENSIONS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Brain.EmbedDimensions = n
		}
	}

	if n, err := strconv.Atoi(strings.TrimSpace(getenv("PANTHEON_WORKER_MAX_INPUT_TOKENS"))); err == nil && n > 0 {
		cfg.Worker.MaxInputTokens = n
	}

	// Resolve provider API keys from configured apiKeyEnv or PANTHEON_PROVIDER_<NAME>_API_KEY.
	for name, p := range cfg.Providers {
		if p.APIKey == "" {
			envKey := "PANTHEON_PROVIDER_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_API_KEY"
			for _, candidate := range []string{p.APIKeyEnv, envKey} {
				if candidate == "" {
					continue
				}
				if k := strings.TrimSpace(getenv(candidate)); k != "" {
					p.APIKey = k
					break
				}
			}
		}
		cfg.Providers[name] = p
	}

	return sanitizeConfig(cfg)
}

func sanitizeConfig(cfg Config) Config {
	if cfg.Worker.Mode == "" {
		cfg.Worker.Mode = WorkerModeAuto
	}
	cfg.DefaultTimezone = strings.TrimSpace(cfg.DefaultTimezone)
	if _, err := time.LoadLocation(cfg.DefaultTimezone); err != nil || cfg.DefaultTimezone == "" || cfg.DefaultTimezone == "Local" {
		cfg.DefaultTimezone = "UTC"
	}
	cfg.Models = router.SanitizeModelsConfig(cfg.Models)
	cfg.Brain = sanitizeBrain(cfg.Brain)
	cfg.Spotlight = sanitizeSpotlight(cfg.Spotlight)
	cfg.Providers = sanitizeProviders(cfg.Providers)
	cfg.Git = sanitizeGit(cfg.Git)
	return cfg
}

func trimURL(s string) string { return strings.TrimRight(strings.TrimSpace(s), "/") }

func sanitizeBrain(b BrainConfig) BrainConfig {
	b.EmbedURL = trimURL(b.EmbedURL)
	b.EmbedModel = strings.TrimSpace(b.EmbedModel)
	b.EmbedAPIKey = strings.TrimSpace(b.EmbedAPIKey)
	if b.EmbedDimensions < 0 {
		b.EmbedDimensions = 0
	}
	b.RerankURL = trimURL(b.RerankURL)
	b.RerankModel = strings.TrimSpace(b.RerankModel)
	b.RerankAPIKey = strings.TrimSpace(b.RerankAPIKey)
	return b
}

func sanitizeSpotlight(s SpotlightConfig) SpotlightConfig {
	s.URL = trimURL(s.URL)
	s.Token = strings.TrimSpace(s.Token)
	s.Thinking = strings.TrimSpace(s.Thinking)
	if s.TimeoutMs < 0 {
		s.TimeoutMs = 0
	}
	return s
}

func sanitizeProviders(in map[string]ProviderConfig) map[string]ProviderConfig {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]ProviderConfig, len(in))
	for k, v := range in {
		name := strings.ToLower(strings.TrimSpace(k))
		v.BaseURL = trimURL(v.BaseURL)
		if name == "" || v.BaseURL == "" {
			continue
		}
		v.APIKey = strings.TrimSpace(v.APIKey)
		v.APIKeyEnv = strings.TrimSpace(v.APIKeyEnv)
		v.SessionHeader = strings.TrimSpace(v.SessionHeader)
		out[name] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeGit(g GitConfig) GitConfig {
	g.Provider = strings.ToLower(strings.TrimSpace(g.Provider))
	g.Host = strings.TrimSpace(g.Host)
	g.APIBase = trimURL(g.APIBase)
	return g
}
