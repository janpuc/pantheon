package config

import (
	"path/filepath"
	"testing"
)

func TestConfigTOMLSaveLoadAndEnvPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")

	kb := DefaultKeyMap()
	kb.Palette = "ctrl+p"
	kb.Usage = "ctrl+g"
	kb.Shortcuts = "f2"
	kb.Approve = "y"
	kb.ViewInbox = "alt+i"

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
	if loaded.KeyBindings.Palette != "ctrl+p" || loaded.KeyBindings.Usage != "ctrl+g" || loaded.KeyBindings.Shortcuts != "f2" || loaded.KeyBindings.Approve != "y" || loaded.KeyBindings.ViewInbox != "alt+i" {
		t.Fatalf("unexpected keybindings: %+v", loaded.KeyBindings)
	}
	if !loaded.KeyBindings.IsCustomized("palette") || !loaded.KeyBindings.IsCustomized("approve") || loaded.KeyBindings.IsCustomized("park") {
		t.Fatalf("expected palette and approve customized, park default")
	}

	if err := loaded.SetField("keybindings.cancel_run", "x"); err != nil {
		t.Fatalf("SetField keybindings.cancel_run: %v", err)
	}
	if loaded.KeyBindings.CancelRun != "x" {
		t.Fatalf("expected cancel_run=x, got %q", loaded.KeyBindings.CancelRun)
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
