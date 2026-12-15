package config

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
	GuardMode         string   `json:"guard_mode,omitempty"` // intent (default) | prompt | strict
	Shell             string   `json:"shell,omitempty"`      // optional shell binary override (defaults to $SHELL)
	HardDeny          []string `json:"hard_deny,omitempty"`  // extra command substrings/patterns always blocked
	AutoAllowCommands []string `json:"auto_allow_commands,omitempty"`
}

// EffectiveGuardMode returns the normalized local command guard mode ("intent", "prompt", or "strict").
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

// EffectiveAutoAllow returns the configured auto_allow_commands or DefaultLocalAutoAllowCommands if unset.
func (l LocalConfig) EffectiveAutoAllow() []string {
	if l.AutoAllowCommands != nil {
		out := make([]string, len(l.AutoAllowCommands))
		copy(out, l.AutoAllowCommands)
		return out
	}
	return DefaultLocalAutoAllowCommands()
}

// IntelligenceConfig controls client-side local intelligence (Apple Neural Engine or remote microTask)
// in ~/.config/pantheon/config.toml under [intelligence].
type IntelligenceConfig struct {
	Provider         string `json:"provider,omitempty"` // auto | apple | remote | off
	Autocomplete     *bool  `json:"autocomplete,omitempty"`
	NextStepChip     *bool  `json:"next_step_chip,omitempty"`
	CommandRisk      *bool  `json:"command_risk,omitempty"`
	CommandTriage    *bool  `json:"command_triage,omitempty"`
	SemanticTabTitle *bool  `json:"semantic_tab_title,omitempty"`
	ScreenshotOCR    *bool  `json:"screenshot_ocr,omitempty"`
}

// EffectiveProvider returns normalized provider mode (auto, apple, remote, or off).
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

// DefaultIntelligenceConfig returns the default [intelligence] configuration.
func DefaultIntelligenceConfig() IntelligenceConfig {
	return IntelligenceConfig{Provider: "auto"}
}

func (ic IntelligenceConfig) AutocompleteEnabled() bool     { return boolOrDefault(ic.Autocomplete, true) }
func (ic IntelligenceConfig) NextStepChipEnabled() bool     { return boolOrDefault(ic.NextStepChip, true) }
func (ic IntelligenceConfig) CommandRiskEnabled() bool      { return boolOrDefault(ic.CommandRisk, true) }
func (ic IntelligenceConfig) CommandTriageEnabled() bool    { return boolOrDefault(ic.CommandTriage, true) }
func (ic IntelligenceConfig) SemanticTabTitleEnabled() bool { return boolOrDefault(ic.SemanticTabTitle, true) }
func (ic IntelligenceConfig) ScreenshotOCREnabled() bool    { return boolOrDefault(ic.ScreenshotOCR, true) }

// UIConfig controls TUI visual presence settings in ~/.config/pantheon/config.toml under [ui].
type UIConfig struct {
	BootSplash           *bool `json:"boot_splash,omitempty"`
	BootSplashMs         *int  `json:"boot_splash_ms,omitempty"`
	SanctuaryIdleSeconds *int  `json:"sanctuary_idle_seconds,omitempty"`
}

// DefaultUIConfig returns the calibrated defaults for [ui].
func DefaultUIConfig() UIConfig {
	bs := true
	ms := 1150
	idle := 300
	return UIConfig{
		BootSplash:           &bs,
		BootSplashMs:         &ms,
		SanctuaryIdleSeconds: &idle,
	}
}

// BootSplashEnabled reports whether the Sovereign Basilica boot arrival is shown on launch (default true).
func (u UIConfig) BootSplashEnabled() bool {
	return boolOrDefault(u.BootSplash, true)
}

// EffectiveBootSplashMs returns the minimum hold duration in milliseconds for the boot splash (default 1150).
func (u UIConfig) EffectiveBootSplashMs() int {
	if u.BootSplashMs == nil {
		return 1150
	}
	v := *u.BootSplashMs
	if v < 0 {
		return 0
	}
	if v > 10000 {
		return 10000
	}
	return v
}

// EffectiveSanctuaryIdleSeconds returns idle timeout seconds before entering Ambient Sanctuary (default 300, 0 disables).
func (u UIConfig) EffectiveSanctuaryIdleSeconds() int {
	if u.SanctuaryIdleSeconds == nil {
		return 300
	}
	if *u.SanctuaryIdleSeconds <= 0 {
		return 0
	}
	return *u.SanctuaryIdleSeconds
}

// Merge returns a UIConfig with unset fields filled from calibrated defaults.
func (u UIConfig) Merge() UIConfig {
	bs := u.BootSplashEnabled()
	ms := u.EffectiveBootSplashMs()
	idle := u.EffectiveSanctuaryIdleSeconds()
	return UIConfig{
		BootSplash:           &bs,
		BootSplashMs:         &ms,
		SanctuaryIdleSeconds: &idle,
	}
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
	Local          LocalConfig        `json:"local,omitempty"`
	UI             UIConfig           `json:"ui,omitempty"`
	Intelligence   IntelligenceConfig `json:"intelligence,omitempty"`
	Haptics        HapticsConfig      `json:"haptics,omitempty"`
	KeyBindings    KeyMap             `json:"keybindings"`
	ConfigExists   bool               `json:"-"`
}

// AutocompleteEnabled reports whether inline ghost-text autocomplete is enabled (defaults to true).
// Preserves backward compatibility with legacy top-level autocomplete = true|false.
func (c Config) AutocompleteEnabled() bool {
	if c.Intelligence.Autocomplete != nil {
		return *c.Intelligence.Autocomplete
	}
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
		UI:          DefaultUIConfig(),
		Haptics:     DefaultHapticsConfig(),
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
	if v := strings.TrimSpace(os.Getenv("PANTHEON_INTELLIGENCE_PROVIDER")); v != "" {
		cfg.Intelligence.Provider = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("PANTHEON_HAPTICS")); v != "" {
		if bv, ok := parseConfigBool(v); ok {
			cfg.Haptics.Enabled = boolPtr(bv)
		}
	}
	if cfg.ServerURL == "" {
		cfg.ServerURL = "http://127.0.0.1:8080"
	}
	cfg.UI = cfg.UI.Merge()
	cfg.Haptics = cfg.Haptics.Merge()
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

	ui := cfg.UI.Merge()
	fmt.Fprintf(&b, `
[ui]
boot_splash = %t
boot_splash_ms = %d
sanctuary_idle_seconds = %d
`,
		ui.BootSplashEnabled(),
		ui.EffectiveBootSplashMs(),
		ui.EffectiveSanctuaryIdleSeconds(),
	)

	allowCmds := cfg.Local.EffectiveAutoAllow()
	quotedCmds := make([]string, 0, len(allowCmds))
	for _, cmd := range allowCmds {
		if s := strings.TrimSpace(cmd); s != "" {
			quotedCmds = append(quotedCmds, fmt.Sprintf("%q", s))
		}
	}
	fmt.Fprintf(&b, "\n[local]\n# intent (default, zero y/n popups) | prompt | strict\nguard_mode = %q\n", cfg.Local.EffectiveGuardMode())
	if sh := strings.TrimSpace(cfg.Local.Shell); sh != "" {
		fmt.Fprintf(&b, "shell = %q\n", sh)
	}
	if len(cfg.Local.HardDeny) > 0 {
		quotedDeny := make([]string, 0, len(cfg.Local.HardDeny))
		for _, pat := range cfg.Local.HardDeny {
			if s := strings.TrimSpace(pat); s != "" {
				quotedDeny = append(quotedDeny, fmt.Sprintf("%q", s))
			}
		}
		fmt.Fprintf(&b, "hard_deny = [%s]\n", strings.Join(quotedDeny, ", "))
	}
	fmt.Fprintf(&b, "auto_allow_commands = [%s]\n", strings.Join(quotedCmds, ", "))

	fmt.Fprintf(&b, `
[intelligence]
# auto | apple | remote | off
provider = %q
autocomplete = %t
next_step_chip = %t
command_risk = %t
command_triage = %t
semantic_tab_title = %t
screenshot_ocr = %t
`,
		cfg.Intelligence.EffectiveProvider(),
		cfg.AutocompleteEnabled(),
		cfg.Intelligence.NextStepChipEnabled(),
		cfg.Intelligence.CommandRiskEnabled(),
		cfg.Intelligence.CommandTriageEnabled(),
		cfg.Intelligence.SemanticTabTitleEnabled(),
		cfg.Intelligence.ScreenshotOCREnabled(),
	)

	hp := cfg.Haptics.Merge()
	fmt.Fprintf(&b, `
[haptics]
enabled = %t

# Per-event physical pattern: "off" | "light" (.alignment) | "medium" (.levelChange) | "strong" (.generic)
hover = %q
click = %q
scroll_wheel = %q
scroll_boundary = %q
scroll_edge = %q
tab_accept = %q
mode_switch = %q
alert = %q

# Cadence and cooldown tuning
scroll_every_steps = %d
hover_cooldown_ms = %d
scroll_cooldown_ms = %d
edge_cooldown_ms = %d
`,
		hp.IsEnabled(),
		hp.Hover,
		hp.Click,
		hp.ScrollWheel,
		hp.ScrollBoundary,
		hp.ScrollEdge,
		hp.TabAccept,
		hp.ModeSwitch,
		hp.Alert,
		hp.EffectiveScrollEverySteps(),
		hp.EffectiveHoverCooldownMs(),
		hp.EffectiveScrollCooldownMs(),
		hp.EffectiveEdgeCooldownMs(),
	)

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
		return fmt.Errorf("project_dirs has been removed; Pantheon is remote-first and uses ephemeral /local per session")
	}
	if strings.HasPrefix(k, "ui.") {
		sub := strings.TrimPrefix(k, "ui.")
		switch sub {
		case "boot_splash":
			bv, ok := parseConfigBool(v)
			if !ok {
				return fmt.Errorf("ui.boot_splash must be true or false")
			}
			c.UI.BootSplash = &bv
			return nil
		case "boot_splash_ms":
			iv, err := strconv.Atoi(v)
			if err != nil || iv < 0 || iv > 10000 {
				return fmt.Errorf("ui.boot_splash_ms must be an integer between 0 and 10000")
			}
			c.UI.BootSplashMs = &iv
			return nil
		case "sanctuary_idle_seconds":
			iv, err := strconv.Atoi(v)
			if err != nil || iv < 0 {
				return fmt.Errorf("ui.sanctuary_idle_seconds must be a non-negative integer (0 disables)")
			}
			c.UI.SanctuaryIdleSeconds = &iv
			return nil
		default:
			return fmt.Errorf("unknown ui setting %q (use ui.boot_splash, ui.boot_splash_ms, or ui.sanctuary_idle_seconds)", sub)
		}
	}
	if strings.HasPrefix(k, "local.") {
		sub := strings.TrimPrefix(k, "local.")
		switch sub {
		case "guard_mode":
			lv := strings.ToLower(v)
			if lv != "intent" && lv != "prompt" && lv != "strict" {
				return fmt.Errorf("local.guard_mode must be intent, prompt, or strict")
			}
			c.Local.GuardMode = lv
			return nil
		case "shell":
			c.Local.Shell = v
			return nil
		default:
			return fmt.Errorf("unknown local setting %q (use local.guard_mode or local.shell)", sub)
		}
	}
	if strings.HasPrefix(k, "haptics.") {
		sub := strings.TrimPrefix(k, "haptics.")
		return c.Haptics.SetField(sub, v)
	}
	if strings.HasPrefix(k, "intelligence.") {
		sub := strings.TrimPrefix(k, "intelligence.")
		if sub == "provider" {
			lv := strings.ToLower(v)
			if lv != "auto" && lv != "apple" && lv != "remote" && lv != "off" {
				return fmt.Errorf("intelligence.provider must be auto, apple, remote, or off")
			}
			c.Intelligence.Provider = lv
			return nil
		}
		bv, ok := parseConfigBool(v)
		if !ok {
			return fmt.Errorf("intelligence.%s must be true or false", sub)
		}
		switch sub {
		case "autocomplete":
			c.Intelligence.Autocomplete = &bv
			c.Autocomplete = &bv
		case "next_step_chip":
			c.Intelligence.NextStepChip = &bv
		case "command_risk":
			c.Intelligence.CommandRisk = &bv
		case "command_triage":
			c.Intelligence.CommandTriage = &bv
		case "semantic_tab_title":
			c.Intelligence.SemanticTabTitle = &bv
		case "screenshot_ocr":
			c.Intelligence.ScreenshotOCR = &bv
		default:
			return fmt.Errorf("unknown intelligence setting %q", sub)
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
		bv, ok := parseConfigBool(v)
		if !ok {
			return fmt.Errorf("autocomplete must be true or false")
		}
		c.Autocomplete = &bv
		c.Intelligence.Autocomplete = &bv
	case "default_profile":
		c.DefaultProfile = v
	default:
		return fmt.Errorf("unknown config key %q (use server_url, token, theme, autocomplete, default_profile, ui.<key>, local.<key>, intelligence.<key>, haptics.<key>, or keybindings.<action>)", key)
	}
	return nil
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
	section := ""
	if cfg.Profiles == nil {
		cfg.Profiles = make(map[string]Profile)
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
			// Gracefully ignore legacy [project_dirs] entries; Pantheon is pure remote-first.
			continue
		case secLower == "ui":
			switch key {
			case "boot_splash":
				if bv, ok := parseConfigBool(val); ok {
					cfg.UI.BootSplash = &bv
				}
			case "boot_splash_ms":
				if iv, err := strconv.Atoi(val); err == nil {
					cfg.UI.BootSplashMs = &iv
				}
			case "sanctuary_idle_seconds":
				if iv, err := strconv.Atoi(val); err == nil {
					cfg.UI.SanctuaryIdleSeconds = &iv
				}
			}
		case secLower == "local":
			switch key {
			case "guard_mode":
				if val != "" {
					cfg.Local.GuardMode = strings.ToLower(val)
				}
			case "shell":
				cfg.Local.Shell = val
			case "hard_deny":
				cfg.Local.HardDeny = parseTOMLStringArray(v)
			case "auto_allow_commands":
				if parsed := parseTOMLStringArray(v); parsed != nil {
					cfg.Local.AutoAllowCommands = parsed
				}
			}
		case secLower == "haptics":
			if val == "" {
				continue
			}
			_ = cfg.Haptics.SetField(key, val)
		case secLower == "intelligence":
			switch key {
			case "provider":
				if val != "" {
					cfg.Intelligence.Provider = strings.ToLower(val)
				}
			case "autocomplete":
				if bv, ok := parseConfigBool(val); ok {
					cfg.Intelligence.Autocomplete = &bv
				}
			case "next_step_chip":
				if bv, ok := parseConfigBool(val); ok {
					cfg.Intelligence.NextStepChip = &bv
				}
			case "command_risk":
				if bv, ok := parseConfigBool(val); ok {
					cfg.Intelligence.CommandRisk = &bv
				}
			case "command_triage":
				if bv, ok := parseConfigBool(val); ok {
					cfg.Intelligence.CommandTriage = &bv
				}
			case "semantic_tab_title":
				if bv, ok := parseConfigBool(val); ok {
					cfg.Intelligence.SemanticTabTitle = &bv
				}
			case "screenshot_ocr":
				if bv, ok := parseConfigBool(val); ok {
					cfg.Intelligence.ScreenshotOCR = &bv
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

func parseTOMLStringArray(raw string) []string {
	rawList := strings.TrimSpace(raw)
	if !strings.HasPrefix(rawList, "[") || !strings.HasSuffix(rawList, "]") {
		return nil
	}
	inner := strings.TrimSpace(rawList[1 : len(rawList)-1])
	parsed := make([]string, 0)
	if inner == "" {
		return parsed
	}
	for _, part := range strings.Split(inner, ",") {
		item := strings.TrimSpace(part)
		item = strings.Trim(item, `"'`)
		if item != "" {
			parsed = append(parsed, item)
		}
	}
	return parsed
}
