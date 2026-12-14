package config

import (
	"path/filepath"
	"testing"
)

func TestConfigTOMLSaveLoadAndEnvPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")

	in := Config{
		ServerURL: "https://pantheon.example.com/",
		Token:     "tok-123",
		Theme:     "dark",
		KeyBindings: KeyBindings{
			Palette:   "ctrl+p",
			Usage:     "ctrl+g",
			Shortcuts: "ctrl+_",
			NextTab:   "tab",
			PrevTab:   "shift+tab",
			ToggleOut: "ctrl+o",
			ForkMode:  "alt+f",
		},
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
	if loaded.KeyBindings.Palette != "ctrl+p" || loaded.KeyBindings.Usage != "ctrl+g" {
		t.Fatalf("unexpected keybindings: %+v", loaded.KeyBindings)
	}

	t.Setenv("PANTHEON_URL", "https://override.example.com/")
	over := LoadFromDir(dir)
	if over.ServerURL != "https://override.example.com" {
		t.Fatalf("expected env override, got %q", over.ServerURL)
	}
}
