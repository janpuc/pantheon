package config

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// KeyBindings allows users to remap primary Pantheon TUI shortcuts via [keybindings] in config.toml.
type KeyBindings struct {
	Palette   string `json:"palette"`
	Usage     string `json:"usage"`
	Shortcuts string `json:"shortcuts"`
	NextTab   string `json:"next_tab"`
	PrevTab   string `json:"prev_tab"`
	ToggleOut string `json:"toggle_tools"`
	ForkMode  string `json:"fork_mode"`
}

// DefaultKeyBindings returns the standard Pi-inspired Pantheon TUI bindings.
func DefaultKeyBindings() KeyBindings {
	return KeyBindings{
		Palette:   "ctrl+k",
		Usage:     "ctrl+u",
		Shortcuts: "ctrl+_", // Ctrl+/ reports as ctrl+_ in most terminals
		NextTab:   "tab",
		PrevTab:   "shift+tab",
		ToggleOut: "ctrl+o",
		ForkMode:  "alt+f",
	}
}

// Config stores Pantheon CLI and TUI user configuration loaded from XDG config.toml / config.json + env.
type Config struct {
	ServerURL   string      `json:"server_url"`
	Token       string      `json:"token"`
	Theme       string      `json:"theme"` // dark | light
	KeyBindings KeyBindings `json:"keybindings"`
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
		KeyBindings: DefaultKeyBindings(),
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
	return cfg
}

// SaveTOML writes clean XDG config.toml with 0600 permissions.
func SaveTOML(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	kb := cfg.KeyBindings
	def := DefaultKeyBindings()
	if kb.Palette == "" {
		kb.Palette = def.Palette
	}
	if kb.Usage == "" {
		kb.Usage = def.Usage
	}
	if kb.Shortcuts == "" {
		kb.Shortcuts = def.Shortcuts
	}
	if kb.NextTab == "" {
		kb.NextTab = def.NextTab
	}
	if kb.PrevTab == "" {
		kb.PrevTab = def.PrevTab
	}
	if kb.ToggleOut == "" {
		kb.ToggleOut = def.ToggleOut
	}
	if kb.ForkMode == "" {
		kb.ForkMode = def.ForkMode
	}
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
usage = %q
shortcuts = %q
next_tab = %q
prev_tab = %q
toggle_tools = %q
fork_mode = %q
`, strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/"), strings.TrimSpace(cfg.Token), theme,
		kb.Palette, kb.Usage, kb.Shortcuts, kb.NextTab, kb.PrevTab, kb.ToggleOut, kb.ForkMode)
	return os.WriteFile(path, []byte(content), 0o600)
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
			switch key {
			case "palette":
				cfg.KeyBindings.Palette = val
			case "usage":
				cfg.KeyBindings.Usage = val
			case "shortcuts":
				cfg.KeyBindings.Shortcuts = val
			case "next_tab":
				cfg.KeyBindings.NextTab = val
			case "prev_tab":
				cfg.KeyBindings.PrevTab = val
			case "toggle_tools":
				cfg.KeyBindings.ToggleOut = val
			case "fork_mode":
				cfg.KeyBindings.ForkMode = val
			}
		}
	}
}
