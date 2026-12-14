package config

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Profile stores connection and theme settings for one named Pantheon server profile.
type Profile struct {
	ServerURL string `json:"server_url"`
	Token     string `json:"token"`
	Theme     string `json:"theme"`
}

// DefaultLocalAutoAllowCommands returns the safe read-only command prefixes auto-allowed for local.exec.
func DefaultLocalAutoAllowCommands() []string {
	return []string{
		"git status",
		"git diff",
		"git log",
		"ls",
		"rg",
		"find",
		"cat",
		"head",
		"tail",
		"wc",
		"pwd",
		"which",
	}
}

// LocalConfig controls local workstation bridge behavior in ~/.config/pantheon/config.toml under [local].
type LocalConfig struct {
	AutoAllowCommands []string `json:"auto_allow_commands,omitempty"`
}

// EffectiveAutoAllow returns the configured auto_allow_commands or DefaultLocalAutoAllowCommands if unset.
func (l LocalConfig) EffectiveAutoAllow() []string {
	if l.AutoAllowCommands != nil {
		out := make([]string, len(l.AutoAllowCommands))
		copy(out, l.AutoAllowCommands)
		return out
	}
	return DefaultLocalAutoAllowCommands()
}

// Config stores Pantheon CLI and TUI user configuration loaded from XDG config.toml / config.json + env.
type Config struct {
	ServerURL      string             `json:"server_url"`
	Token          string             `json:"token"`
	Theme          string             `json:"theme"` // dark | light
	Autocomplete   *bool              `json:"autocomplete,omitempty"`
	DefaultProfile string             `json:"default_profile,omitempty"`
	ActiveProfile  string             `json:"active_profile,omitempty"`
	Profiles       map[string]Profile `json:"profiles,omitempty"`
	ProjectDirs    map[string]string  `json:"project_dirs,omitempty"`
	Local          LocalConfig        `json:"local,omitempty"`
	KeyBindings    KeyMap             `json:"keybindings"`
	ConfigExists   bool               `json:"-"`
}

// AutocompleteEnabled reports whether inline ghost-text autocomplete is enabled (defaults to true).
func (c Config) AutocompleteEnabled() bool {
	return c.Autocomplete == nil || *c.Autocomplete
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

// Load resolves configuration with precedence: env vars > active profile > config.toml > config.json > defaults.
func Load() Config {
	return LoadProfile("")
}

// LoadProfile loads configuration from ConfigDir with an optional --profile override.
func LoadProfile(profileOverride string) Config {
	return LoadFromDirWithProfile(ConfigDir(), profileOverride)
}

// LoadFromDir loads config from a specific directory (useful for tests).
func LoadFromDir(dir string) Config {
	return LoadFromDirWithProfile(dir, "")
}

// LoadFromDirWithProfile loads config from dir, resolving an optional profile override or PANTHEON_PROFILE.
func LoadFromDirWithProfile(dir, profileOverride string) Config {
	cfg := Config{
		Theme:       "dark",
		Profiles:    make(map[string]Profile),
		ProjectDirs: make(map[string]string),
		KeyBindings: DefaultKeyMap(),
	}

	// 1. Legacy config.json fallback.
	if b, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		cfg.ConfigExists = true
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
		cfg.ConfigExists = true
		parseTOML(string(b), &cfg)
	}

	// 3. Apply selected profile (--profile > PANTHEON_PROFILE > default_profile).
	selected := strings.TrimSpace(profileOverride)
	if selected == "" {
		selected = strings.TrimSpace(os.Getenv("PANTHEON_PROFILE"))
	}
	if selected == "" {
		selected = strings.TrimSpace(cfg.DefaultProfile)
	}
	if selected != "" {
		if prof, ok := cfg.Profiles[selected]; ok {
			cfg.ActiveProfile = selected
			if prof.ServerURL != "" {
				cfg.ServerURL = strings.TrimRight(strings.TrimSpace(prof.ServerURL), "/")
			}
			if prof.Token != "" {
				cfg.Token = strings.TrimSpace(prof.Token)
			}
			if prof.Theme != "" {
				cfg.Theme = strings.ToLower(strings.TrimSpace(prof.Theme))
			}
		}
	}

	// 4. Environment overrides everything.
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

// SaveTOML writes clean XDG config.toml with 0600 permissions, preserving flat keys, [profiles.*], and [keybindings].
func SaveTOML(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	kb := cfg.KeyBindings.Merge()
	theme := cfg.Theme
	if theme == "" {
		theme = "dark"
	}

	var b strings.Builder
	b.WriteString("# Pantheon CLI and TUI configuration\n")
	fmt.Fprintf(&b, "server_url = %q\n", strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/"))
	fmt.Fprintf(&b, "token = %q\n", strings.TrimSpace(cfg.Token))
	fmt.Fprintf(&b, "theme = %q\n", theme)
	fmt.Fprintf(&b, "autocomplete = %t\n", cfg.AutocompleteEnabled())
	if strings.TrimSpace(cfg.DefaultProfile) != "" {
		fmt.Fprintf(&b, "default_profile = %q\n", strings.TrimSpace(cfg.DefaultProfile))
	}

	if len(cfg.Profiles) > 0 {
		names := make([]string, 0, len(cfg.Profiles))
		for name := range cfg.Profiles {
			if strings.TrimSpace(name) != "" {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			p := cfg.Profiles[name]
			b.WriteString("\n")
			fmt.Fprintf(&b, "[profiles.%s]\n", name)
			fmt.Fprintf(&b, "server_url = %q\n", strings.TrimRight(strings.TrimSpace(p.ServerURL), "/"))
			fmt.Fprintf(&b, "token = %q\n", strings.TrimSpace(p.Token))
			pTheme := p.Theme
			if pTheme == "" {
				pTheme = "dark"
			}
			fmt.Fprintf(&b, "theme = %q\n", pTheme)
		}
	}

	if len(cfg.ProjectDirs) > 0 {
		pnames := make([]string, 0, len(cfg.ProjectDirs))
		for name, dirPath := range cfg.ProjectDirs {
			if strings.TrimSpace(name) != "" && strings.TrimSpace(dirPath) != "" {
				pnames = append(pnames, name)
			}
		}
		sort.Strings(pnames)
		if len(pnames) > 0 {
			b.WriteString("\n[project_dirs]\n")
			for _, name := range pnames {
				fmt.Fprintf(&b, "%s = %q\n", name, strings.TrimSpace(cfg.ProjectDirs[name]))
			}
		}
	}

	allowCmds := cfg.Local.EffectiveAutoAllow()
	quotedCmds := make([]string, 0, len(allowCmds))
	for _, cmd := range allowCmds {
		if s := strings.TrimSpace(cmd); s != "" {
			quotedCmds = append(quotedCmds, fmt.Sprintf("%q", s))
		}
	}
	fmt.Fprintf(&b, "\n[local]\nauto_allow_commands = [%s]\n", strings.Join(quotedCmds, ", "))

	fmt.Fprintf(&b, `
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
undo = %q
retry = %q
copy_reply = %q
approve = %q
iterate = %q
park = %q
audit = %q
cancel_run = %q
`,
		kb.Palette, kb.Shortcuts, kb.Usage, kb.ToggleOut, kb.ForkMode,
		kb.ViewStream, kb.ViewInbox, kb.ViewProjects, kb.NextTab, kb.PrevTab,
		kb.ScrollTop, kb.ScrollBottom, kb.Undo, kb.Retry, kb.CopyReply,
		kb.Approve, kb.Iterate, kb.Park, kb.Audit, kb.CancelRun)

	return os.WriteFile(path, []byte(b.String()), 0o600)
}

// SetField updates a dotted config key (such as "theme" or "keybindings.palette") on Config.
func (c *Config) SetField(key, value string) error {
	k := strings.ToLower(strings.TrimSpace(key))
	v := strings.TrimSpace(value)
	if strings.HasPrefix(k, "keybindings.") {
		action := strings.TrimPrefix(k, "keybindings.")
		return c.KeyBindings.Set(action, v)
	}
	if strings.HasPrefix(k, "project_dirs.") {
		proj := strings.TrimSpace(key[len("project_dirs."):])
		if proj == "" {
			return fmt.Errorf("project_dirs key requires a project name")
		}
		if c.ProjectDirs == nil {
			c.ProjectDirs = make(map[string]string)
		}
		if v == "" {
			delete(c.ProjectDirs, proj)
		} else {
			c.ProjectDirs[proj] = v
		}
		return nil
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
	case "autocomplete":
		switch strings.ToLower(v) {
		case "true", "on", "1", "yes":
			b := true
			c.Autocomplete = &b
		case "false", "off", "0", "no":
			b := false
			c.Autocomplete = &b
		default:
			return fmt.Errorf("autocomplete must be true or false")
		}
	case "default_profile":
		c.DefaultProfile = v
	default:
		return fmt.Errorf("unknown config key %q (use server_url, token, theme, autocomplete, default_profile, or keybindings.<action>)", key)
	}
	return nil
}

func parseTOML(raw string, cfg *Config) {
	section := ""
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
	if cfg.ProjectDirs == nil {
		cfg.ProjectDirs = make(map[string]string)
	}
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
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		val = strings.Trim(val, `"'`)

		secLower := strings.ToLower(section)
		switch {
		case secLower == "":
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
			case "autocomplete":
				switch strings.ToLower(val) {
				case "true", "on", "1":
					b := true
					cfg.Autocomplete = &b
				case "false", "off", "0":
					b := false
					cfg.Autocomplete = &b
				}
			case "default_profile":
				cfg.DefaultProfile = val
			}
		case secLower == "keybindings":
			if val == "" {
				continue
			}
			_ = cfg.KeyBindings.Set(key, val)
		case secLower == "project_dirs":
			rawKey := strings.TrimSpace(k)
			if rawKey == "" || val == "" {
				continue
			}
			cfg.ProjectDirs[rawKey] = val
		case secLower == "local":
			if key == "auto_allow_commands" {
				rawList := strings.TrimSpace(v)
				if strings.HasPrefix(rawList, "[") && strings.HasSuffix(rawList, "]") {
					inner := strings.TrimSpace(rawList[1 : len(rawList)-1])
					parsed := make([]string, 0)
					if inner != "" {
						for _, part := range strings.Split(inner, ",") {
							item := strings.TrimSpace(part)
							item = strings.Trim(item, `"'`)
							if item != "" {
								parsed = append(parsed, item)
							}
						}
					}
					cfg.Local.AutoAllowCommands = parsed
				}
			}
		case strings.HasPrefix(secLower, "profiles."):
			profName := strings.TrimSpace(section[len("profiles."):])
			if profName == "" {
				continue
			}
			p := cfg.Profiles[profName]
			switch key {
			case "server_url", "url":
				if val != "" {
					p.ServerURL = strings.TrimRight(val, "/")
				}
			case "token":
				p.Token = val
			case "theme":
				if val != "" {
					p.Theme = strings.ToLower(val)
				}
			}
			cfg.Profiles[profName] = p
		}
	}
}
