package serverconfig

import (
	"fmt"
	"os"
	"strings"

	"github.com/janpuc/pantheon/internal/router"
	"go.yaml.in/yaml/v3"
)

// BrainConfig configures optional semantic embedding and reranking endpoints and model names.
type BrainConfig struct {
	EmbedURL    string `yaml:"embedUrl" json:"embedUrl"`
	EmbedModel  string `yaml:"embedModel" json:"embedModel"`
	RerankURL   string `yaml:"rerankUrl" json:"rerankUrl"`
	RerankModel string `yaml:"rerankModel" json:"rerankModel"`
}

// Config is the declarative server configuration loaded from /etc/pantheon/config.yaml
// and optionally overridden by environment variables.
type Config struct {
	Roles router.RolesConfig `yaml:"roles" json:"roles"`
	Brain BrainConfig        `yaml:"brain" json:"brain"`
}

// Load reads Config from path (if non-empty) and overlays environment variable overrides
// (PANTHEON_EMBED_URL, PANTHEON_EMBED_MODEL, PANTHEON_RERANK_URL, PANTHEON_RERANK_MODEL).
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
		return Config{}, nil
	}
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse pantheon server config yaml: %w", err)
	}
	roles, err := router.ParseRolesConfigYAML(raw)
	if err != nil {
		return Config{}, err
	}
	cfg.Roles = roles
	cfg.Brain = sanitizeBrain(cfg.Brain)
	return cfg, nil
}

// ApplyEnv overlays PANTHEON_EMBED_URL, PANTHEON_EMBED_MODEL, PANTHEON_RERANK_URL,
// and PANTHEON_RERANK_MODEL onto cfg when non-empty.
func ApplyEnv(cfg Config, getenv func(string) string) Config {
	if getenv == nil {
		return cfg
	}
	if v := strings.TrimSpace(getenv("PANTHEON_EMBED_URL")); v != "" {
		cfg.Brain.EmbedURL = v
	}
	if v := strings.TrimSpace(getenv("PANTHEON_EMBED_MODEL")); v != "" {
		cfg.Brain.EmbedModel = v
	}
	if v := strings.TrimSpace(getenv("PANTHEON_RERANK_URL")); v != "" {
		cfg.Brain.RerankURL = v
	}
	if v := strings.TrimSpace(getenv("PANTHEON_RERANK_MODEL")); v != "" {
		cfg.Brain.RerankModel = v
	}
	cfg.Brain = sanitizeBrain(cfg.Brain)
	return cfg
}

func sanitizeBrain(b BrainConfig) BrainConfig {
	b.EmbedURL = strings.TrimRight(strings.TrimSpace(b.EmbedURL), "/")
	b.EmbedModel = strings.TrimSpace(b.EmbedModel)
	b.RerankURL = strings.TrimRight(strings.TrimSpace(b.RerankURL), "/")
	b.RerankModel = strings.TrimSpace(b.RerankModel)
	return b
}
