package router

import (
	"encoding/json"
	"fmt"
	"os"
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

// LoadRolesConfig reads roles configuration from a YAML file (such as /etc/pantheon/config.yaml).
// Returns an empty RolesConfig without error when path is empty.
func LoadRolesConfig(path string) (RolesConfig, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return RolesConfig{}, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return RolesConfig{}, fmt.Errorf("read pantheon config %s: %w", path, err)
	}
	return ParseRolesConfigYAML(raw)
}

// ParseRolesConfigYAML parses YAML bytes representing either {roles: {...}} or a bare RolesConfig.
func ParseRolesConfigYAML(raw []byte) (RolesConfig, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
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
	// Accept either {"roles": {...}} or bare RolesConfig JSON.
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
	clean := func(c RoleConfig) RoleConfig {
		c.Primary = strings.TrimSpace(c.Primary)
		var fb []string
		for _, m := range c.Fallbacks {
			if s := strings.TrimSpace(m); s != "" {
				fb = append(fb, s)
			}
		}
		c.Fallbacks = fb
		return c
	}
	rc.Chat = clean(rc.Chat)
	rc.Code = clean(rc.Code)
	rc.Fast = clean(rc.Fast)
	rc.Deep = clean(rc.Deep)
	rc.Review = clean(rc.Review)
	rc.MicroTask = strings.TrimSpace(rc.MicroTask)
	rc.MicroTaskFallback = strings.TrimSpace(rc.MicroTaskFallback)
	return rc
}
