package config

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config stores Pantheon CLI and TUI user configuration loaded from XDG config.toml / config.json + env.
type Config struct {
	ServerURL   string `json:"server_url"`
	Token       string `json:"token"`
	Theme       string `json:"theme"` // dark | light
	KeyBindings KeyMap `json:"keybindings"`
}

// ConfigDir resolves $XDG_CONFIG_HOME/pantheon or ~/.config/pantheon.
func ConfigDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "pantheon")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "pantheon")
}

// DefaultTOMLPath returns the canonical XDG TOML config path.
func DefaultTOMLPath() string {
	return filepath.Join(ConfigDir(), "config.toml")
}

// Load resolves configuration with precedence: env vars > config.toml > config.json > defaults.
func Load() Config {
	return LoadFromDir(ConfigDir())
}

// LoadFromDir loads config from a specific directory (useful for tests).
func LoadFromDir(dir string) Config {
	cfg := Config{
		Theme:       "dark",
		KeyBindings: DefaultKeyMap(),
	}

	// 1. Legacy config.json fallback.
	if b, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		var jc struct {
			ServerURL string `json:"server_url"`
			Token     string `json:"token"`
			Theme     string `json:"theme"`
		}
		if json.Unmarshal(b, &jc) == nil {
			if jc.ServerURL != "" {
				cfg.ServerURL = strings.TrimRight(strings.TrimSpace(jc.ServerURL), "/")
			}
			if jc.Token != "" {
				cfg.Token = strings.TrimSpace(jc.Token)
			}
			if jc.Theme != "" {
				cfg.Theme = strings.TrimSpace(jc.Theme)
			}
		}
	}

	// 2. Canonical config.toml overrides config.json.
	if b, err := os.ReadFile(filepath.Join(dir, "config.toml")); err == nil {
		parseTOML(string(b), &cfg)
	}

	// 3. Environment overrides everything.
	if v := strings.TrimSpace(os.Getenv("PANTHEON_URL")); v != "" {
		cfg.ServerURL = strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(os.Getenv("PANTHEON_TOKEN")); v != "" {
		cfg.Token = v
	}
	if v := strings.TrimSpace(os.Getenv("PANTHEON_THEME")); v != "" {
		cfg.Theme = strings.ToLower(v)
	}
	if cfg.ServerURL == "" {
		cfg.ServerURL = "http://127.0.0.1:8080"
	}
	cfg.KeyBindings = cfg.KeyBindings.Merge()
	return cfg
}

// SaveTOML writes clean XDG config.toml with 0600 permissions.
func SaveTOML(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	kb := cfg.KeyBindings.Merge()
	theme := cfg.Theme
	if theme == "" {
		theme = "dark"
	}
	content := fmt.Sprintf(`# Pantheon CLI and TUI configuration
server_url = %q
token = %q
theme = %q

[keybindings]
palette = %q
help = %q
usage = %q
toggle_tools = %q
fork_mode = %q
view_stream = %q
view_inbox = %q
view_projects = %q
next_tab = %q
prev_tab = %q
scroll_top = %q
scroll_bottom = %q
approve = %q
iterate = %q
park = %q
audit = %q
cancel_run = %q
`, strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/"), strings.TrimSpace(cfg.Token), theme,
		kb.Palette, kb.Shortcuts, kb.Usage, kb.ToggleOut, kb.ForkMode,
		kb.ViewStream, kb.ViewInbox, kb.ViewProjects, kb.NextTab, kb.PrevTab,
		kb.ScrollTop, kb.ScrollBottom,
		kb.Approve, kb.Iterate, kb.Park, kb.Audit, kb.CancelRun)
	return os.WriteFile(path, []byte(content), 0o600)
}

// SetField updates a dotted config key (such as "theme" or "keybindings.palette") on Config.
func (c *Config) SetField(key, value string) error {
	k := strings.ToLower(strings.TrimSpace(key))
	v := strings.TrimSpace(value)
	if strings.HasPrefix(k, "keybindings.") {
		action := strings.TrimPrefix(k, "keybindings.")
		return c.KeyBindings.Set(action, v)
	}
	switch k {
	case "server_url", "url":
		if v == "" {
			return fmt.Errorf("server_url cannot be empty")
		}
		c.ServerURL = strings.TrimRight(v, "/")
	case "token":
		c.Token = v
	case "theme":
		t := strings.ToLower(v)
		if t != "dark" && t != "light" {
			return fmt.Errorf("theme must be dark or light")
		}
		c.Theme = t
	default:
		return fmt.Errorf("unknown config key %q (use server_url, token, theme, or keybindings.<action>)", key)
	}
	return nil
}

func parseTOML(raw string, cfg *Config) {
	section := ""
	sc := bufio.NewScanner(strings.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.Index(line, " #"); idx > 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		val = strings.Trim(val, `"'`)

		switch section {
		case "":
			switch key {
			case "server_url", "url":
				if val != "" {
					cfg.ServerURL = strings.TrimRight(val, "/")
				}
			case "token":
				cfg.Token = val
			case "theme":
				if val != "" {
					cfg.Theme = strings.ToLower(val)
				}
			}
		case "keybindings":
			if val == "" {
				continue
			}
			_ = cfg.KeyBindings.Set(key, val)
		}
	}
}
