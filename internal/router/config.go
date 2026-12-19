package router

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/janpuc/pantheon/internal/modelinfo"

	"github.com/janpuc/pantheon/internal/usage"
	"go.yaml.in/yaml/v3"
)

// ModelTier classifies a configured model in Pantheon's declarative 4-tier hierarchy.
type ModelTier string

const (
	TierFrontier  ModelTier = "frontier"  // Request-only (/deep, explicit override, or approved Forge gate).
	TierWorkhorse ModelTier = "workhorse" // Primary daily chat/code/review workhorses.
	TierFast      ModelTier = "fast"      // Fast/bulk sparks and flat-rate flash models.
	TierMicro     ModelTier = "micro"     // Low-cost micro-task / local models.
)

// NormalizeModelTier canonicalizes a configured tier string (or returns "" if unset/unknown).
func NormalizeModelTier(raw string) ModelTier {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "frontier", "tier0", "tier-0":
		return TierFrontier
	case "workhorse", "tier1", "tier-1":
		return TierWorkhorse
	case "fast", "bulk", "tier2", "tier-2":
		return TierFast
	case "micro", "local", "tier3", "tier-3":
		return TierMicro
	default:
		return ""
	}
}

// ModelConfig declares one model entry in config.yaml (`models:`).
// Adapter, costTier, and pool are automatically inferred from the logical model prefix when omitted.
type ModelConfig struct {
	ID              string    `yaml:"id,omitempty" json:"id,omitempty"`
	Model           string    `yaml:"logical_model,omitempty" json:"logical_model,omitempty"`
	Adapter         string    `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	CostTier        string    `yaml:"costTier,omitempty" json:"cost_tier,omitempty"`
	Pool            string    `yaml:"pool,omitempty" json:"pool,omitempty"`
	DisplayName     string    `yaml:"displayName,omitempty" json:"display_name,omitempty"`
	ContextWindow   int       `yaml:"contextWindow,omitempty" json:"context_window,omitempty"`
	ReasoningEffort string    `yaml:"reasoningEffort,omitempty" json:"reasoning_effort,omitempty"`
	MaxOutputTokens int       `yaml:"maxOutputTokens,omitempty" json:"max_output_tokens,omitempty"`
	Tier            ModelTier `yaml:"tier,omitempty" json:"tier,omitempty"`
	Priority        int       `yaml:"priority,omitempty" json:"priority,omitempty"`
	Enabled         *bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Info is what the config says about the model itself: family, wire quirks and list price.
	modelinfo.Info `yaml:",inline"`
}

// LogicalModel returns the canonical model identifier from either id or logical_model.
func (m ModelConfig) LogicalModel() string {
	if s := strings.TrimSpace(m.ID); s != "" {
		return s
	}
	return strings.TrimSpace(m.Model)
}

// IsEnabled returns true unless explicitly disabled in config.
func (m ModelConfig) IsEnabled() bool {
	return m.Enabled == nil || *m.Enabled
}

// InferModelDefaults derives default adapter, costTier, pool, and windowType purely from
// a logical model's provider/subscription prefix so any future model works with zero Go changes.
func InferModelDefaults(logicalModel string) (adapter, costTier, pool, windowType string) {
	lower := strings.ToLower(strings.TrimSpace(logicalModel))
	switch {
	case strings.HasPrefix(lower, "sub/claude/"):
		return "claude-cli", "included", "claude", "subscription"
	case strings.HasPrefix(lower, "sub/codex/"):
		return "codex-cli", "included", "chatgpt", "subscription"
	case strings.HasPrefix(lower, "sub/agy/"):
		return "acp", "included", usage.PoolForModel(lower), "subscription"
	case strings.HasPrefix(lower, "sub/google-ai-ultra/"):
		return "pi-rpc", "included", usage.PoolForModel(lower), "subscription"
	case strings.HasPrefix(lower, "sub/"):
		parts := strings.Split(lower, "/")
		p := ""
		if len(parts) >= 2 {
			p = parts[1]
		}
		return "pi-rpc", "included", p, "subscription"
	case strings.HasPrefix(lower, "local/"), strings.HasPrefix(lower, "ollama/"):
		return "api", "local", "local", "unlimited"
	case strings.HasPrefix(lower, "minimax/"):
		return "api", "flat", "minimax", "monthly"
	case strings.HasPrefix(lower, "opencode-go/"):
		return "api", "flat", "opencode-go", "monthly"
	case strings.HasPrefix(lower, "alibaba/"):
		return "api", "flat", "alibaba", "monthly"
	default:
		return "api", "metered", "", "unlimited"
	}
}

// NormalizeLegacyPool maps an explicit legacy aggregate Google pool onto the bucket that
// matches a recognized model family. Aliases without a recognized family keep the aggregate
// pool so they still receive the compatibility reading.
func NormalizeLegacyPool(pool, logicalModel string) string {
	pool = strings.TrimSpace(pool)
	if !strings.EqualFold(pool, usage.LegacyGooglePool) {
		return pool
	}
	switch bucket := usage.PoolForModel(logicalModel); bucket {
	case "google-gemini", "google-claude-gpt", "google-ai-ultra":
		return bucket
	}
	return pool
}

// SanitizeModelsConfig normalizes a declarative models catalog and infers omitted prefix metadata.
func SanitizeModelsConfig(in []ModelConfig) []ModelConfig {
	if len(in) == 0 {
		return nil
	}
	out := make([]ModelConfig, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		id := raw.LogicalModel()
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		if seen[key] {
			continue
		}
		seen[key] = true
		defAdapter, defCost, defPool, _ := InferModelDefaults(id)
		adapter := strings.TrimSpace(raw.Adapter)
		if adapter == "" {
			adapter = defAdapter
		}
		costTier := strings.TrimSpace(raw.CostTier)
		if costTier == "" {
			costTier = defCost
		}
		pool := strings.TrimSpace(raw.Pool)
		if pool == "" {
			pool = defPool
		}
		pool = NormalizeLegacyPool(pool, id)
		tier := NormalizeModelTier(string(raw.Tier))
		if tier == "" && costTier == "local" {
			tier = TierMicro
		}
		out = append(out, ModelConfig{
			ID:              id,
			Model:           id,
			Adapter:         adapter,
			CostTier:        costTier,
			Pool:            pool,
			DisplayName:     strings.TrimSpace(raw.DisplayName),
			ContextWindow:   raw.ContextWindow,
			ReasoningEffort: strings.ToLower(strings.TrimSpace(raw.ReasoningEffort)),
			MaxOutputTokens: raw.MaxOutputTokens,
			Tier:            tier,
			Priority:        raw.Priority,
			Enabled:         raw.Enabled,
			Info:            raw.Info,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// RoleConfig defines declarative routing defaults for one work role loaded from config.yaml or JSON.
type RoleConfig struct {
	Primary   string   `yaml:"primary" json:"primary"`
	Fallbacks []string `yaml:"fallbacks" json:"fallbacks"`
	Enabled   *bool    `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// RolesConfig holds the declarative 5-role routing table plus optional microTask and frontier escalation policy.
type RolesConfig struct {
	Chat               RoleConfig      `yaml:"chat" json:"chat"`
	Code               RoleConfig      `yaml:"code" json:"code"`
	Fast               RoleConfig      `yaml:"fast" json:"fast"`
	Deep               RoleConfig      `yaml:"deep" json:"deep"`
	Review             RoleConfig      `yaml:"review" json:"review"`
	MicroTask          string          `yaml:"microTask" json:"microTask"`
	MicroTaskFallback  string          `yaml:"microTaskFallback" json:"microTaskFallback"`
	EscalateToFrontier string          `yaml:"escalateToFrontier,omitempty" json:"escalateToFrontier,omitempty"` // gate (default) | never | auto
	PoolConcurrency    map[string]int  `yaml:"poolConcurrency,omitempty" json:"pool_concurrency,omitempty"`      // Optional max concurrent code runs per quota pool.
	BackgroundAllowed  map[string]bool `yaml:"backgroundAllowed,omitempty" json:"background_allowed,omitempty"`  // Optional per-pool background work policy.
}

// IsPoolBackgroundAllowed reports whether unattended background work may draw from pool.
// Explicit roles.backgroundAllowed values win. By default Alibaba Token Plan and metered
// or unpooled models are blocked while included and flat subscription pools are allowed.
func (rc RolesConfig) IsPoolBackgroundAllowed(pool string) bool {
	p := strings.ToLower(strings.TrimSpace(pool))
	if allowed, ok := rc.BackgroundAllowed[p]; ok {
		return allowed
	}
	switch p {
	case "", "alibaba", "metered":
		return false
	default:
		return true
	}
}

// EffectiveFrontierEscalation returns the normalized Frontier escalation policy ("gate", "never", or "auto").
func (rc RolesConfig) EffectiveFrontierEscalation() string {
	switch strings.ToLower(strings.TrimSpace(rc.EscalateToFrontier)) {
	case "never", "off", "false":
		return "never"
	case "auto":
		return "auto"
	default:
		return "gate"
	}
}

// ServerConfig is the top-level YAML structure mounted at /etc/pantheon/config.yaml.
type ServerConfig struct {
	Models []ModelConfig `yaml:"models,omitempty" json:"models,omitempty"`
	Roles  RolesConfig   `yaml:"roles" json:"roles"`
}

// DefaultRolesConfig returns Pantheon's minimal, model-agnostic default role policy.
// Specific models and fallback chains are supplied declaratively via config.yaml or env vars.
func DefaultRolesConfig() RolesConfig {
	reviewDisabled := false
	return RolesConfig{
		Review:             RoleConfig{Enabled: &reviewDisabled},
		EscalateToFrontier: "gate",
	}
}

// ParseRolesConfigYAML parses YAML bytes representing either {roles: {...}} or a bare RolesConfig.
func ParseRolesConfigYAML(raw []byte) (RolesConfig, error) {
	if strings.TrimSpace(string(raw)) == "" {
		return RolesConfig{}, nil
	}
	var sc ServerConfig
	if err := yaml.Unmarshal(raw, &sc); err != nil {
		return RolesConfig{}, fmt.Errorf("parse pantheon yaml config: %w", err)
	}
	return sanitizeRolesConfig(sc.Roles), nil
}

// ParseModelsConfigYAML parses YAML bytes containing a top-level `models:` catalog.
func ParseModelsConfigYAML(raw []byte) ([]ModelConfig, error) {
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var sc ServerConfig
	if err := yaml.Unmarshal(raw, &sc); err != nil {
		return nil, fmt.Errorf("parse pantheon models yaml config: %w", err)
	}
	return SanitizeModelsConfig(sc.Models), nil
}

// LoadRolesConfigJSON parses a JSON string (e.g. from PANTHEON_ROLES_JSON).
func LoadRolesConfigJSON(raw string) (RolesConfig, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return RolesConfig{}, nil
	}
	var wrapper struct {
		Roles *RolesConfig `json:"roles"`
	}
	if err := json.Unmarshal([]byte(raw), &wrapper); err == nil && wrapper.Roles != nil {
		return sanitizeRolesConfig(*wrapper.Roles), nil
	}
	var rc RolesConfig
	if err := json.Unmarshal([]byte(raw), &rc); err != nil {
		return RolesConfig{}, fmt.Errorf("parse PANTHEON_ROLES_JSON: %w", err)
	}
	return sanitizeRolesConfig(rc), nil
}

func sanitizeRolesConfig(rc RolesConfig) RolesConfig {
	for _, c := range []*RoleConfig{&rc.Chat, &rc.Code, &rc.Fast, &rc.Deep, &rc.Review} {
		c.Primary = strings.TrimSpace(c.Primary)
		var fb []string
		for _, m := range c.Fallbacks {
			if s := strings.TrimSpace(m); s != "" {
				fb = append(fb, s)
			}
		}
		c.Fallbacks = fb
	}
	rc.MicroTask = strings.TrimSpace(rc.MicroTask)
	rc.MicroTaskFallback = strings.TrimSpace(rc.MicroTaskFallback)
	rc.EscalateToFrontier = strings.ToLower(strings.TrimSpace(rc.EscalateToFrontier))
	if len(rc.PoolConcurrency) > 0 {
		clean := make(map[string]int, len(rc.PoolConcurrency))
		for k, v := range rc.PoolConcurrency {
			if p := strings.ToLower(strings.TrimSpace(k)); p != "" && v > 0 {
				clean[p] = v
			}
		}
		if len(clean) > 0 {
			rc.PoolConcurrency = clean
		} else {
			rc.PoolConcurrency = nil
		}
	}
	if len(rc.BackgroundAllowed) > 0 {
		clean := make(map[string]bool, len(rc.BackgroundAllowed))
		for k, v := range rc.BackgroundAllowed {
			if p := strings.ToLower(strings.TrimSpace(k)); p != "" {
				clean[p] = v
			}
		}
		if len(clean) > 0 {
			rc.BackgroundAllowed = clean
		} else {
			rc.BackgroundAllowed = nil
		}
	}
	return rc
}
