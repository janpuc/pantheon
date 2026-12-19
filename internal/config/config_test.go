package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigTOMLSaveLoadAndEnvPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")

	kb := DefaultKeyMap()
	for action, key := range map[string]string{"palette": "ctrl+t", "usage": "ctrl+g", "help": "ctrl+h", "block_deliver": "M"} {
		if err := kb.Set(action, key); err != nil {
			t.Fatalf("Set %s: %v", action, err)
		}
	}

	in := Config{
		ServerURL:   "https://pantheon.example.com/",
		Token:       "tok-123",
		Theme:       "dark",
		KeyBindings: kb,
	}
	if err := SaveTOML(path, in); err != nil {
		t.Fatalf("SaveTOML: %v", err)
	}

	t.Setenv("PANTHEON_URL", "")
	t.Setenv("PANTHEON_TOKEN", "")
	loaded := LoadFromDir(dir)
	if loaded.ServerURL != "https://pantheon.example.com" || loaded.Token != "tok-123" {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}
	if loaded.KeyBindings.Key("palette") != "ctrl+t" || loaded.KeyBindings.Key("usage") != "ctrl+g" || loaded.KeyBindings.Key("help") != "ctrl+h" || loaded.KeyBindings.Key("block_deliver") != "M" {
		t.Fatalf("unexpected keybindings: %+v", loaded.KeyBindings)
	}
	if !loaded.KeyBindings.IsCustomized("palette") || !loaded.KeyBindings.IsCustomized("block_deliver") || loaded.KeyBindings.IsCustomized("block_undo") {
		t.Fatalf("expected palette and block_deliver customized, block_undo default")
	}

	if err := loaded.SetField("keybindings.block_undo", "K"); err != nil {
		t.Fatalf("SetField keybindings.block_undo: %v", err)
	}
	if loaded.KeyBindings.Key("block_undo") != "K" {
		t.Fatalf("expected block_undo=K, got %q", loaded.KeyBindings.Key("block_undo"))
	}
	if !loaded.AutocompleteEnabled() {
		t.Fatalf("expected autocomplete to default to true")
	}
	if err := loaded.SetField("autocomplete", "false"); err != nil {
		t.Fatalf("SetField autocomplete: %v", err)
	}
	if loaded.AutocompleteEnabled() {
		t.Fatalf("expected autocomplete=false after SetField")
	}
	if err := SaveTOML(path, loaded); err != nil {
		t.Fatalf("SaveTOML after autocomplete=false: %v", err)
	}
	reloaded := LoadFromDir(dir)
	if reloaded.AutocompleteEnabled() {
		t.Fatalf("expected autocomplete=false to persist across TOML save/load")
	}
	if err := loaded.SetField("keybindings.unknown_action", "z"); err == nil {
		t.Fatalf("expected error for unknown keybinding action")
	}

	t.Setenv("PANTHEON_URL", "https://override.example.com/")
	over := LoadFromDir(dir)
	if over.ServerURL != "https://override.example.com" {
		t.Fatalf("expected env override, got %q", over.ServerURL)
	}
}

func TestConfigMultiProfileSelectionAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")

	in := Config{
		ServerURL:      "https://flat.example.com",
		Token:          "flat-tok",
		Theme:          "dark",
		DefaultProfile: "dev",
		Profiles: map[string]Profile{
			"dev":  {ServerURL: "https://dev.example.com", Token: "dev-tok", Theme: "light"},
			"prod": {ServerURL: "https://prod.example.com", Token: "prod-tok", Theme: "dark"},
		},
		KeyBindings: DefaultKeyMap(),
	}
	if err := SaveTOML(path, in); err != nil {
		t.Fatalf("SaveTOML: %v", err)
	}

	t.Setenv("PANTHEON_URL", "")
	t.Setenv("PANTHEON_TOKEN", "")
	t.Setenv("PANTHEON_THEME", "")
	t.Setenv("PANTHEON_PROFILE", "")

	// Default profile resolves dev.
	c1 := LoadFromDir(dir)
	if !c1.ConfigExists || c1.ActiveProfile != "dev" || c1.ServerURL != "https://dev.example.com" || c1.Theme != "light" {
		t.Fatalf("expected default_profile=dev, got %+v", c1)
	}

	// Explicit --profile override resolves prod.
	c2 := LoadFromDirWithProfile(dir, "prod")
	if c2.ActiveProfile != "prod" || c2.ServerURL != "https://prod.example.com" || c2.Token != "prod-tok" {
		t.Fatalf("expected --profile prod, got %+v", c2)
	}

	// PANTHEON_PROFILE env var resolves prod when flag is empty.
	t.Setenv("PANTHEON_PROFILE", "prod")
	c3 := LoadFromDir(dir)
	if c3.ActiveProfile != "prod" || c3.ServerURL != "https://prod.example.com" {
		t.Fatalf("expected PANTHEON_PROFILE=prod, got %+v", c3)
	}
}

func TestConfigLegacyProjectDirsIgnoredAndUIRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")

	// Legacy [project_dirs] parses cleanly without error and is omitted on save.
	legacyTOML := `server_url = "https://pantheon.example.com"
theme = "dark"

[project_dirs]
payments-api = "~/Dev/payments-api"
pantheon = "/workspace/pantheon"

[ui]
boot_splash = false
boot_splash_ms = 900
sanctuary_idle_seconds = 180
`
	if err := os.WriteFile(path, []byte(legacyTOML), 0o600); err != nil {
		t.Fatalf("write legacy toml: %v", err)
	}
	loaded := LoadFromDir(dir)
	if loaded.ServerURL != "https://pantheon.example.com" {
		t.Fatalf("expected server_url preserved, got %q", loaded.ServerURL)
	}
	if loaded.UI.BootSplashEnabled() {
		t.Fatalf("expected ui.boot_splash=false")
	}
	if loaded.UI.EffectiveBootSplashMs() != 900 {
		t.Fatalf("expected ui.boot_splash_ms=900, got %d", loaded.UI.EffectiveBootSplashMs())
	}
	if loaded.UI.EffectiveSanctuaryIdleSeconds() != 180 {
		t.Fatalf("expected ui.sanctuary_idle_seconds=180, got %d", loaded.UI.EffectiveSanctuaryIdleSeconds())
	}
	if err := loaded.SetField("project_dirs.web-app", "~/Dev/web-app"); err == nil {
		t.Fatalf("expected SetField project_dirs.* to be rejected")
	}
	if err := loaded.SetField("ui.boot_splash", "true"); err != nil {
		t.Fatalf("SetField ui.boot_splash: %v", err)
	}
	if err := loaded.SetField("ui.boot_splash_ms", "1200"); err != nil {
		t.Fatalf("SetField ui.boot_splash_ms: %v", err)
	}
	if err := loaded.SetField("ui.sanctuary_idle_seconds", "0"); err != nil {
		t.Fatalf("SetField ui.sanctuary_idle_seconds: %v", err)
	}
	if err := SaveTOML(path, loaded); err != nil {
		t.Fatalf("SaveTOML: %v", err)
	}
	rawSaved, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(rawSaved), "[project_dirs]") || strings.Contains(string(rawSaved), "payments-api") {
		t.Fatalf("expected legacy [project_dirs] omitted on save, got:\n%s", string(rawSaved))
	}
	reloaded := LoadFromDir(dir)
	if !reloaded.UI.BootSplashEnabled() || reloaded.UI.EffectiveBootSplashMs() != 1200 || reloaded.UI.EffectiveSanctuaryIdleSeconds() != 0 {
		t.Fatalf("unexpected [ui] roundtrip: %+v", reloaded.UI)
	}
}

func TestConfigLocalAutoAllowCommandsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")

	// Default allowlist when unset.
	defCfg := LoadFromDir(dir)
	defAllow := defCfg.Local.EffectiveAutoAllow()
	if len(defAllow) < 10 || defAllow[0] != "git status" {
		t.Fatalf("unexpected default local auto_allow_commands: %v", defAllow)
	}

	// Custom [local] allowlist persists across TOML save/load.
	in := Config{
		ServerURL:   "https://pantheon.example.com",
		Theme:       "dark",
		Local:       LocalConfig{AutoAllowCommands: []string{"git status", "git diff", "go test"}},
		KeyBindings: DefaultKeyMap(),
	}
	if err := SaveTOML(path, in); err != nil {
		t.Fatalf("SaveTOML: %v", err)
	}
	loaded := LoadFromDir(dir)
	got := loaded.Local.EffectiveAutoAllow()
	if len(got) != 3 || got[0] != "git status" || got[2] != "go test" {
		t.Fatalf("unexpected reloaded auto_allow_commands: %v", got)
	}
}

func TestHapticsConfigDefaultsParseMergeSaveAndBooleans(t *testing.T) {
	// 1. Default values loaded automatically when [haptics] is omitted.
	dir := t.TempDir()
	loadedEmpty := LoadFromDir(dir)
	hp := loadedEmpty.Haptics.Merge()
	if !hp.IsEnabled() || hp.Hover != "light" || hp.Click != "medium" ||
		hp.ScrollWheel != "off" || hp.ScrollBoundary != "light" || hp.ScrollEdge != "strong" ||
		hp.TabAccept != "off" || hp.ModeSwitch != "off" || hp.Alert != "medium" {
		t.Fatalf("unexpected default [haptics] patterns: %+v", hp)
	}
	if hp.EffectiveScrollEverySteps() != 6 || hp.EffectiveHoverCooldownMs() != 80 ||
		hp.EffectiveScrollCooldownMs() != 90 || hp.EffectiveEdgeCooldownMs() != 160 {
		t.Fatalf("unexpected default [haptics] cadence/cooldowns: %+v", hp)
	}

	// 2. Pattern code mapping.
	if HapticPatternCode("light") != 0 || HapticPatternCode("medium") != 1 ||
		HapticPatternCode("strong") != 2 || HapticPatternCode("off") != -1 {
		t.Fatalf("unexpected HapticPatternCode mappings")
	}

	// 3. Partial [haptics] TOML with backward-compatible booleans merges cleanly with defaults.
	rawTOML := `
server_url = "https://pantheon.example"
theme = "dark"

[haptics]
enabled = true
hover = false
tab_accept = true
scroll_edge = "strong"
scroll_every_steps = 2
hover_cooldown_ms = 60
`
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(rawTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded := LoadFromDir(dir)
	got := loaded.Haptics
	if !got.IsEnabled() || got.Hover != "off" || got.TabAccept != "light" || got.ScrollEdge != "strong" {
		t.Fatalf("unexpected parsed [haptics] overrides: %+v", got)
	}
	if got.Click != "medium" || got.ScrollWheel != "off" || got.Alert != "medium" {
		t.Fatalf("expected omitted keys to inherit calibrated defaults, got: %+v", got)
	}
	if got.EffectiveScrollEverySteps() != 2 || got.EffectiveHoverCooldownMs() != 60 || got.EffectiveScrollCooldownMs() != 90 {
		t.Fatalf("unexpected cadence/cooldown merge: %+v", got)
	}

	// 4. Dotted SetField + SaveTOML roundtrip.
	if err := loaded.SetField("haptics.mode_switch", "medium"); err != nil {
		t.Fatalf("SetField haptics.mode_switch: %v", err)
	}
	if err := loaded.SetField("haptics.edge_cooldown_ms", "200"); err != nil {
		t.Fatalf("SetField haptics.edge_cooldown_ms: %v", err)
	}
	if err := loaded.SetField("haptics.scroll_every_steps", "0"); err == nil {
		t.Fatalf("expected validation error for scroll_every_steps=0")
	}
	if err := SaveTOML(path, loaded); err != nil {
		t.Fatalf("SaveTOML: %v", err)
	}
	reloaded := LoadFromDir(dir)
	if reloaded.Haptics.ModeSwitch != "medium" || reloaded.Haptics.EffectiveEdgeCooldownMs() != 200 ||
		reloaded.Haptics.Hover != "off" || reloaded.Haptics.ScrollEdge != "strong" {
		t.Fatalf("unexpected reloaded [haptics] after SaveTOML: %+v", reloaded.Haptics)
	}
}
