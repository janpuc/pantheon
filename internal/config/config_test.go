package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cleanConfigEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"PANTHEON_URL", "PANTHEON_TOKEN", "PANTHEON_THEME", "PANTHEON_INTELLIGENCE_PROVIDER"} {
		t.Setenv(name, "")
	}
}

func writeConfig(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadTOMLDefaultsAndSources(t *testing.T) {
	cleanConfigEnv(t)
	dir := t.TempDir()
	writeConfig(t, dir, "server_url = 'https://app.example.test/'\n[ui]\nimages = false\n[local]\nshell = '/bin/sh'\nhard_deny = [\n  'sample command',\n]\n")
	cfg, err := LoadFromDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ConfigExists || cfg.ServerURL != "https://app.example.test" || cfg.Theme != "dark" ||
		cfg.UI.Images || !cfg.UI.BootSplash || !cfg.UI.GhostText || !cfg.UI.Haptics ||
		cfg.Local.Shell != "/bin/sh" || len(cfg.Local.HardDeny) != 1 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.Source("ui.images") != "config.toml" || cfg.Source("ui.haptics") != "default" {
		t.Fatal("wrong value source")
	}
	t.Setenv("PANTHEON_URL", "https://other.example.test")
	t.Setenv("PANTHEON_THEME", "light")
	t.Setenv("PANTHEON_INTELLIGENCE_PROVIDER", "off")
	cfg, err = LoadFromDir(dir)
	if err != nil || cfg.ServerURL != "https://other.example.test" || cfg.Theme != "light" || cfg.Provider != "off" ||
		cfg.Source("server_url") != "PANTHEON_URL" || cfg.Source("theme") != "PANTHEON_THEME" {
		t.Fatalf("env precedence: %+v, %v", cfg, err)
	}
}

func TestLoadRejectsUnknownTOMLKeyAtItsLine(t *testing.T) {
	cleanConfigEnv(t)
	for _, tc := range []struct{ body, key, line string }{
		{"theme = 'dark'\ntoken = 'removed'\n", "token", "line 2"},
		{"[ui]\nboot_splash_ms = 80\n", "ui.boot_splash_ms", "line 2"},
		{"[keys]\nold_action = []\n", "keys.old_action", "line 2"},
		{"[keys.unknown]\nin = ['ctrl+p']\n", "keys.unknown", "line 1"},
		{"ui = { images = true, inline_images = true }\n", "ui.inline_images", "line 1"},
	} {
		dir := t.TempDir()
		writeConfig(t, dir, tc.body)
		_, err := LoadFromDir(dir)
		if err == nil || !strings.Contains(err.Error(), tc.key) || !strings.Contains(err.Error(), tc.line) {
			t.Errorf("%s: got %v, want %s and %s", tc.body, err, tc.key, tc.line)
		}
	}
}

func TestInitFilesKeepsTokenSeparateAndDoesNotRewriteConfig(t *testing.T) {
	cleanConfigEnv(t)
	dir := t.TempDir()
	token := "fixture-" + "credential"
	if err := InitFiles(dir, DefaultURL, "dark", token); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "token")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("token mode %o", info.Mode().Perm())
	}
	body, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil || strings.Contains(string(body), token) {
		t.Fatalf("init put token in config: %v", err)
	}
	writeConfig(t, dir, "# keep this comment\ntheme = 'light'\n")
	if err := InitFiles(dir, DefaultURL, "dark", token); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromDir(dir)
	if err != nil || cfg.Theme != "light" || cfg.Token != token || cfg.Source("token") != "token file" {
		t.Fatalf("unexpected read or config rewrite: %v", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFromDir(dir); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("insecure token file: %v", err)
	}
	t.Setenv("PANTHEON_TOKEN", "override")
	cfg, err = LoadFromDir(dir)
	if err != nil || cfg.Token != "override" || cfg.Source("token") != "PANTHEON_TOKEN" {
		t.Fatalf("token env precedence: %v", err)
	}
}
