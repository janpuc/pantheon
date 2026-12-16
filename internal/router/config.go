package router

import (
	"encoding/json"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

// RoleConfig defines declarative routing defaults for one work role loaded from config.yaml or JSON.
type RoleConfig struct {
	Primary   string   `yaml:"primary" json:"primary"`
	Fallbacks []string `yaml:"fallbacks" json:"fallbacks"`
	Enabled   *bool    `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// RolesConfig holds the declarative 5-role routing table plus optional microTask and microTaskFallback models.
type RolesConfig struct {
	Chat              RoleConfig `yaml:"chat" json:"chat"`
	Code              RoleConfig `yaml:"code" json:"code"`
	Fast              RoleConfig `yaml:"fast" json:"fast"`
	Deep              RoleConfig `yaml:"deep" json:"deep"`
	Review            RoleConfig `yaml:"review" json:"review"`
	MicroTask         string     `yaml:"microTask" json:"microTask"`
	MicroTaskFallback string     `yaml:"microTaskFallback" json:"microTaskFallback"`
}

// ServerConfig is the top-level YAML structure mounted at /etc/pantheon/config.yaml.
type ServerConfig struct {
	Roles RolesConfig `yaml:"roles" json:"roles"`
}

// DefaultRolesConfig returns Pantheon's built-in 4-tier efficiency-first default role template.
// Tier 0 Frontier models (claude-fable-5-2, gpt-6.3-astra, gemini-4-carbon) are strictly
// request-only in RoleDeep and are never placed in default chat, code, fast, or review roles.
func DefaultRolesConfig() RolesConfig {
	reviewDisabled := false
	return RolesConfig{
		Chat: RoleConfig{
			Primary:   "sub/agy/gemini-4-neon",
			Fallbacks: []string{},
		},
		Code: RoleConfig{
			Primary: "sub/codex/gpt-6.2-sol",
			Fallbacks: []string{
				"opencode-go/deepseek-v4.1-flash",
				"sub/agy/gemini-4-neon",
				"sub/claude/claude-opus-5-5",
				"sub/agy/gemini-4-hydrogen",
				"sub/claude/claude-sonnet-5-5",
			},
		},
		Deep: RoleConfig{
			Primary: "sub/claude/claude-fable-5-2",
			Fallbacks: []string{
				"sub/codex/gpt-6.3-astra",
				"sub/google-ai-ultra/gemini-4-carbon",
				"sub/claude/claude-opus-5-5",
			},
		},
		Review: RoleConfig{
			Enabled: &reviewDisabled,
			Primary: "sub/claude/claude-opus-5-5",
			Fallbacks: []string{
				"sub/codex/gpt-6.2-sol",
				"sub/agy/gemini-4-neon",
			},
		},
		Fast: RoleConfig{
			Primary: "opencode-go/deepseek-v4.1-flash",
			Fallbacks: []string{
				"minimax/MiniMax-M3.1-Flash",
				"sub/agy/gemini-4-hydrogen",
				"sub/google-ai-ultra/gemini-3.5-flash-lite",
				"gemini/gemini-3.5-flash-lite",
			},
		},
		MicroTask: "local/qwen3-1.7b",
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
	return rc
}
