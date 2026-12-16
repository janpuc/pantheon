package config

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
	return []string{"git status", "git diff", "git log", "ls", "rg", "find", "cat", "head", "tail", "wc", "pwd", "which"}
}

// LocalConfig controls local workstation bridge behavior in ~/.config/pantheon/config.toml under [local].
type LocalConfig struct {
	GuardMode         string   `json:"guard_mode,omitempty"`
	Shell             string   `json:"shell,omitempty"`
	HardDeny          []string `json:"hard_deny,omitempty"`
	AutoAllowCommands []string `json:"auto_allow_commands,omitempty"`
}

func (l LocalConfig) EffectiveGuardMode() string {
	switch strings.ToLower(strings.TrimSpace(l.GuardMode)) {
	case "prompt", "confirm":
		return "prompt"
	case "strict":
		return "strict"
	default:
		return "intent"
	}
}

func (l LocalConfig) EffectiveAutoAllow() []string {
	if l.AutoAllowCommands != nil {
		return slices.Clone(l.AutoAllowCommands)
	}
	return DefaultLocalAutoAllowCommands()
}

// IntelligenceConfig controls client-side local intelligence in ~/.config/pantheon/config.toml under [intelligence].
type IntelligenceConfig struct {
	Provider         string `json:"provider,omitempty"`
	Autocomplete     *bool  `json:"autocomplete,omitempty"`
	NextStepChip     *bool  `json:"next_step_chip,omitempty"`
	CommandRisk      *bool  `json:"command_risk,omitempty"`
	CommandTriage    *bool  `json:"command_triage,omitempty"`
	SemanticTabTitle *bool  `json:"semantic_tab_title,omitempty"`
	ScreenshotOCR    *bool  `json:"screenshot_ocr,omitempty"`
}

var intelBoolFields = []struct {
	key string
	ptr func(*IntelligenceConfig) **bool
}{
	{"autocomplete", func(ic *IntelligenceConfig) **bool { return &ic.Autocomplete }},
	{"next_step_chip", func(ic *IntelligenceConfig) **bool { return &ic.NextStepChip }},
	{"command_risk", func(ic *IntelligenceConfig) **bool { return &ic.CommandRisk }},
	{"command_triage", func(ic *IntelligenceConfig) **bool { return &ic.CommandTriage }},
	{"semantic_tab_title", func(ic *IntelligenceConfig) **bool { return &ic.SemanticTabTitle }},
	{"screenshot_ocr", func(ic *IntelligenceConfig) **bool { return &ic.ScreenshotOCR }},
}

func (ic IntelligenceConfig) EffectiveProvider() string {
	switch strings.ToLower(strings.TrimSpace(ic.Provider)) {
	case "apple", "ane", "native":
		return "apple"
	case "remote", "server":
		return "remote"
	case "off", "none", "disabled":
		return "off"
	default:
		return "auto"
	}
}

func boolOrDefault(b *bool, fallback bool) bool {
	if b == nil {
		return fallback
	}
	return *b
}

func DefaultIntelligenceConfig() IntelligenceConfig     { return IntelligenceConfig{Provider: "auto"} }
func (ic IntelligenceConfig) AutocompleteEnabled() bool { return boolOrDefault(ic.Autocomplete, true) }
func (ic IntelligenceConfig) NextStepChipEnabled() bool { return boolOrDefault(ic.NextStepChip, true) }
func (ic IntelligenceConfig) CommandRiskEnabled() bool  { return boolOrDefault(ic.CommandRisk, true) }
func (ic IntelligenceConfig) CommandTriageEnabled() bool {
	return boolOrDefault(ic.CommandTriage, true)
}
func (ic IntelligenceConfig) SemanticTabTitleEnabled() bool {
	return boolOrDefault(ic.SemanticTabTitle, true)
}
func (ic IntelligenceConfig) ScreenshotOCREnabled() bool {
	return boolOrDefault(ic.ScreenshotOCR, true)
}

// UIConfig controls TUI visual presence settings in ~/.config/pantheon/config.toml under [ui].
type UIConfig struct {
	BootSplash           *bool `json:"boot_splash,omitempty"`
	BootSplashMs         *int  `json:"boot_splash_ms,omitempty"`
	SanctuaryIdleSeconds *int  `json:"sanctuary_idle_seconds,omitempty"`
	InlineImages         *bool `json:"inline_images,omitempty"`
}

func DefaultUIConfig() UIConfig {
	return UIConfig{BootSplash: boolPtr(false), BootSplashMs: intPtr(1150), SanctuaryIdleSeconds: intPtr(300), InlineImages: boolPtr(true)}
}

func (u UIConfig) BootSplashEnabled() bool   { return boolOrDefault(u.BootSplash, false) }
func (u UIConfig) InlineImagesEnabled() bool { return boolOrDefault(u.InlineImages, true) }

func (u UIConfig) EffectiveBootSplashMs() int {
	if u.BootSplashMs == nil {
		return 1150
	}
	return min(max(*u.BootSplashMs, 0), 10000)
}

func (u UIConfig) EffectiveSanctuaryIdleSeconds() int {
	if u.SanctuaryIdleSeconds == nil {
		return 300
	}
	return max(*u.SanctuaryIdleSeconds, 0)
}

func (u UIConfig) Merge() UIConfig {
	return UIConfig{
		BootSplash:           boolPtr(u.BootSplashEnabled()),
		BootSplashMs:         intPtr(u.EffectiveBootSplashMs()),
		SanctuaryIdleSeconds: intPtr(u.EffectiveSanctuaryIdleSeconds()),
		InlineImages:         boolPtr(u.InlineImagesEnabled()),
	}
}

// Config stores Pantheon CLI and TUI user configuration loaded from XDG config.toml / config.json + env.
type Config struct {
	ServerURL      string             `json:"server_url"`
	Token          string             `json:"token"`
	Theme          string             `json:"theme"`
	Autocomplete   *bool              `json:"autocomplete,omitempty"`
	DefaultProfile string             `json:"default_profile,omitempty"`
	ActiveProfile  string             `json:"active_profile,omitempty"`
	Profiles       map[string]Profile `json:"profiles,omitempty"`
	Local          LocalConfig        `json:"local,omitempty"`
	UI             UIConfig           `json:"ui,omitempty"`
	Intelligence   IntelligenceConfig `json:"intelligence,omitempty"`
	Haptics        HapticsConfig      `json:"haptics,omitempty"`
	KeyBindings    KeyMap             `json:"keybindings"`
	ConfigExists   bool               `json:"-"`
}

func (c Config) AutocompleteEnabled() bool {
	if c.Intelligence.Autocomplete != nil {
		return *c.Intelligence.Autocomplete
	}
	return boolOrDefault(c.Autocomplete, true)
}

func ConfigDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "pantheon")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "pantheon")
}

func DefaultTOMLPath() string { return filepath.Join(ConfigDir(), "config.toml") }
func Load() Config            { return LoadProfile("") }
func LoadProfile(profileOverride string) Config {
	return LoadFromDirWithProfile(ConfigDir(), profileOverride)
}
func LoadFromDir(dir string) Config { return LoadFromDirWithProfile(dir, "") }

func applyConnFields(cfg *Config, serverURL, token, theme string) {
	if v := strings.TrimRight(strings.TrimSpace(serverURL), "/"); v != "" {
		cfg.ServerURL = v
	}
	if v := strings.TrimSpace(token); v != "" {
		cfg.Token = v
	}
	if v := strings.ToLower(strings.TrimSpace(theme)); v != "" {
		cfg.Theme = v
	}
}

// LoadFromDirWithProfile loads config from dir, resolving an optional profile override or PANTHEON_PROFILE.
func LoadFromDirWithProfile(dir, profileOverride string) Config {
	cfg := Config{Theme: "dark", Profiles: make(map[string]Profile), UI: DefaultUIConfig(), Haptics: DefaultHapticsConfig(), KeyBindings: DefaultKeyMap()}
	if b, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		cfg.ConfigExists = true
		var jc Profile
		if json.Unmarshal(b, &jc) == nil {
			applyConnFields(&cfg, jc.ServerURL, jc.Token, jc.Theme)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "config.toml")); err == nil {
		cfg.ConfigExists = true
		parseTOML(string(b), &cfg)
	}
	selected := strings.TrimSpace(profileOverride)
	if selected == "" {
		selected = strings.TrimSpace(os.Getenv("PANTHEON_PROFILE"))
	}
	if selected == "" {
		selected = strings.TrimSpace(cfg.DefaultProfile)
	}
	if prof, ok := cfg.Profiles[selected]; selected != "" && ok {
		cfg.ActiveProfile = selected
		applyConnFields(&cfg, prof.ServerURL, prof.Token, prof.Theme)
	}
	applyConnFields(&cfg, os.Getenv("PANTHEON_URL"), os.Getenv("PANTHEON_TOKEN"), os.Getenv("PANTHEON_THEME"))
	if v := strings.TrimSpace(os.Getenv("PANTHEON_INTELLIGENCE_PROVIDER")); v != "" {
		cfg.Intelligence.Provider = strings.ToLower(v)
	}
	if bv, ok := parseConfigBool(os.Getenv("PANTHEON_HAPTICS")); ok {
		cfg.Haptics.Enabled = boolPtr(bv)
	}
	if cfg.ServerURL == "" {
		cfg.ServerURL = "http://127.0.0.1:8080"
	}
	cfg.UI, cfg.Haptics, cfg.KeyBindings = cfg.UI.Merge(), cfg.Haptics.Merge(), cfg.KeyBindings.Overrides()
	return cfg
}

func formatQuotedList(items []string) string {
	quoted := make([]string, 0, len(items))
	for _, s := range items {
		if t := strings.TrimSpace(s); t != "" {
			quoted = append(quoted, fmt.Sprintf("%q", t))
		}
	}
	return strings.Join(quoted, ", ")
}

// SaveTOML writes clean XDG config.toml with 0600 permissions.
func SaveTOML(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	kb, ui, hp, theme := cfg.KeyBindings.Overrides(), cfg.UI.Merge(), cfg.Haptics.Merge(), cfg.Theme
	if theme == "" {
		theme = "dark"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Pantheon CLI and TUI configuration\nserver_url = %q\ntoken = %q\ntheme = %q\nautocomplete = %t\n",
		strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/"), strings.TrimSpace(cfg.Token), theme, cfg.AutocompleteEnabled())
	if dp := strings.TrimSpace(cfg.DefaultProfile); dp != "" {
		fmt.Fprintf(&b, "default_profile = %q\n", dp)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		if strings.TrimSpace(name) == "" {
			continue
		}
		p, pTheme := cfg.Profiles[name], cfg.Profiles[name].Theme
		if pTheme == "" {
			pTheme = "dark"
		}
		fmt.Fprintf(&b, "\n[profiles.%s]\nserver_url = %q\ntoken = %q\ntheme = %q\n",
			name, strings.TrimRight(strings.TrimSpace(p.ServerURL), "/"), strings.TrimSpace(p.Token), pTheme)
	}
	fmt.Fprintf(&b, "\n[ui]\nboot_splash = %t\nboot_splash_ms = %d\nsanctuary_idle_seconds = %d\ninline_images = %t\n",
		ui.BootSplashEnabled(), ui.EffectiveBootSplashMs(), ui.EffectiveSanctuaryIdleSeconds(), ui.InlineImagesEnabled())
	fmt.Fprintf(&b, "\n[local]\n# intent (default, zero y/n popups) | prompt | strict\nguard_mode = %q\n", cfg.Local.EffectiveGuardMode())
	if sh := strings.TrimSpace(cfg.Local.Shell); sh != "" {
		fmt.Fprintf(&b, "shell = %q\n", sh)
	}
	if len(cfg.Local.HardDeny) > 0 {
		fmt.Fprintf(&b, "hard_deny = [%s]\n", formatQuotedList(cfg.Local.HardDeny))
	}
	fmt.Fprintf(&b, "auto_allow_commands = [%s]\n", formatQuotedList(cfg.Local.EffectiveAutoAllow()))
	fmt.Fprintf(&b, "\n[intelligence]\n# auto | apple | remote | off\nprovider = %q\n", cfg.Intelligence.EffectiveProvider())
	for _, f := range intelBoolFields {
		val := boolOrDefault(*f.ptr(&cfg.Intelligence), true)
		if f.key == "autocomplete" {
			val = cfg.AutocompleteEnabled()
		}
		fmt.Fprintf(&b, "%s = %t\n", f.key, val)
	}
	fmt.Fprintf(&b, "\n[haptics]\nenabled = %t\n", hp.IsEnabled())
	for _, f := range hapticPatternFields {
		fmt.Fprintf(&b, "%s = %q\n", f.key, *f.ptr(&hp))
	}
	for _, f := range hapticIntFields {
		fmt.Fprintf(&b, "%s = %d\n", f.key, **f.ptr(&hp))
	}
	b.WriteString("\n[keybindings]\n# Only your own remaps are stored here. Every other action follows the built in key table (F1 or Ctrl+/ shows it).\n")
	for _, d := range keyDescriptors {
		if v, ok := kb[d.action]; ok {
			fmt.Fprintf(&b, "%s = %q\n", d.action, v)
		}
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

// SetField updates a dotted config key (such as "theme" or "keybindings.palette") on Config.
func (c *Config) SetField(key, value string) error {
	k, v := strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
	if section, sub, ok := strings.Cut(k, "."); ok {
		switch section {
		case "keybindings":
			return c.KeyBindings.Set(sub, v)
		case "project_dirs":
			return fmt.Errorf("project_dirs has been removed. Pantheon is remote-first and uses ephemeral /local per session")
		case "haptics":
			return c.Haptics.SetField(sub, v)
		case "ui":
			return c.setUIField(sub, v)
		case "local":
			switch sub {
			case "guard_mode":
				if lv := strings.ToLower(v); lv == "intent" || lv == "prompt" || lv == "strict" {
					c.Local.GuardMode = lv
					return nil
				}
				return fmt.Errorf("local.guard_mode must be intent, prompt, or strict")
			case "shell":
				c.Local.Shell = v
				return nil
			default:
				return fmt.Errorf("unknown local setting %q (use local.guard_mode or local.shell)", sub)
			}
		case "intelligence":
			return c.setIntelligenceField(sub, v)
		}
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
		if t := strings.ToLower(v); t == "dark" || t == "light" {
			c.Theme = t
		} else {
			return fmt.Errorf("theme must be dark or light")
		}
	case "autocomplete":
		bv, ok := parseConfigBool(v)
		if !ok {
			return fmt.Errorf("autocomplete must be true or false")
		}
		c.Autocomplete, c.Intelligence.Autocomplete = boolPtr(bv), boolPtr(bv)
	case "default_profile":
		c.DefaultProfile = v
	default:
		return fmt.Errorf("unknown config key %q (use server_url, token, theme, autocomplete, default_profile, ui.<key>, local.<key>, intelligence.<key>, haptics.<key>, or keybindings.<action>)", key)
	}
	return nil
}

func (c *Config) setUIField(sub, v string) error {
	switch sub {
	case "boot_splash":
		bv, ok := parseConfigBool(v)
		if !ok {
			return fmt.Errorf("ui.boot_splash must be true or false")
		}
		c.UI.BootSplash = boolPtr(bv)
	case "boot_splash_ms":
		iv, err := strconv.Atoi(v)
		if err != nil || iv < 0 || iv > 10000 {
			return fmt.Errorf("ui.boot_splash_ms must be an integer between 0 and 10000")
		}
		c.UI.BootSplashMs = intPtr(iv)
	case "sanctuary_idle_seconds":
		iv, err := strconv.Atoi(v)
		if err != nil || iv < 0 {
			return fmt.Errorf("ui.sanctuary_idle_seconds must be a non-negative integer (0 disables)")
		}
		c.UI.SanctuaryIdleSeconds = intPtr(iv)
	case "inline_images":
		bv, ok := parseConfigBool(v)
		if !ok {
			return fmt.Errorf("ui.inline_images must be true or false")
		}
		c.UI.InlineImages = boolPtr(bv)
	default:
		return fmt.Errorf("unknown ui setting %q (use ui.boot_splash, ui.boot_splash_ms, ui.sanctuary_idle_seconds, or ui.inline_images)", sub)
	}
	return nil
}

func (c *Config) setIntelligenceField(sub, v string) error {
	if sub == "provider" {
		if lv := strings.ToLower(v); lv == "auto" || lv == "apple" || lv == "remote" || lv == "off" {
			c.Intelligence.Provider = lv
			return nil
		}
		return fmt.Errorf("intelligence.provider must be auto, apple, remote, or off")
	}
	for _, f := range intelBoolFields {
		if f.key == sub {
			bv, ok := parseConfigBool(v)
			if !ok {
				return fmt.Errorf("intelligence.%s must be true or false", sub)
			}
			*f.ptr(&c.Intelligence) = boolPtr(bv)
			if sub == "autocomplete" {
				c.Autocomplete = boolPtr(bv)
			}
			return nil
		}
	}
	return fmt.Errorf("unknown intelligence setting %q", sub)
}

func parseConfigBool(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "on", "1", "yes":
		return true, true
	case "false", "off", "0", "no":
		return false, true
	default:
		return false, false
	}
}

func parseTOML(raw string, cfg *Config) {
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
	}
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
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		k, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, val, secLower := strings.ToLower(strings.TrimSpace(k)), strings.Trim(strings.TrimSpace(rawVal), `"'`), strings.ToLower(section)
		switch {
		case secLower == "project_dirs":
			continue
		case secLower == "local" && key == "hard_deny":
			cfg.Local.HardDeny = parseTOMLStringArray(rawVal)
		case secLower == "local" && key == "auto_allow_commands":
			if parsed := parseTOMLStringArray(rawVal); parsed != nil {
				cfg.Local.AutoAllowCommands = parsed
			}
		case secLower == "ui" && (key == "boot_splash_ms" || key == "sanctuary_idle_seconds"):
			if iv, err := strconv.Atoi(val); err == nil {
				if key == "boot_splash_ms" {
					cfg.UI.BootSplashMs = intPtr(iv)
				} else {
					cfg.UI.SanctuaryIdleSeconds = intPtr(iv)
				}
			}
		case strings.HasPrefix(secLower, "profiles."):
			if profName := strings.TrimSpace(section[len("profiles."):]); profName != "" {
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
		default:
			if val == "" && (secLower == "keybindings" || secLower == "haptics") {
				continue
			}
			if secLower == "keybindings" {
				_ = cfg.KeyBindings.LoadBinding(key, val)
				continue
			}
			fullKey := key
			if secLower != "" {
				fullKey = secLower + "." + key
			}
			_ = cfg.SetField(fullKey, val)
		}
	}
}

func parseTOMLStringArray(raw string) []string {
	rawList := strings.TrimSpace(raw)
	if !strings.HasPrefix(rawList, "[") || !strings.HasSuffix(rawList, "]") {
		return nil
	}
	parsed := make([]string, 0)
	if inner := strings.TrimSpace(rawList[1 : len(rawList)-1]); inner != "" {
		for part := range strings.SplitSeq(inner, ",") {
			if item := strings.Trim(strings.TrimSpace(part), `"'`); item != "" {
				parsed = append(parsed, item)
			}
		}
	}
	return parsed
}
