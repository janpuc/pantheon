package config

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestKeyDefaultsRoundTripAndRespectContexts(t *testing.T) {
	cleanConfigEnv(t)
	dir := t.TempDir()
	defaults := KeyMap{}
	raw := defaults.TOML()
	if strings.Contains(raw, "alt+") || strings.Contains(raw, "\"f1\"") {
		t.Fatal(raw)
	}
	writeConfig(t, dir, raw)
	got, err := LoadFromDir(dir)
	if err != nil || len(got.KeyNotices) != 0 {
		t.Fatalf("default bindings invalid: %v %v", err, got.KeyNotices)
	}
	for _, b := range defaults.Bindings() {
		for _, chord := range b.Chords {
			if got.Keys.Resolve(b.Context, chord) != b.Action {
				t.Errorf("%s %s does not resolve to %s", b.Context.Section(), chord, b.Action)
			}
		}
	}
	if got.Keys.Resolve(Composer, "u") != "" || got.Keys.Resolve(Agent, "u") != "undo" ||
		got.Keys.Resolve(List, "tab") != "complete" || got.Keys.Resolve(Composer, "tab") != "next" {
		t.Fatal("context ownership")
	}
}

func TestKeyOverridesConflictFallbackAndFixedKeys(t *testing.T) {
	keys, notices := resolveKeys(map[string][]string{
		"keys.in": {"ctrl+g"}, "keys.quit": {"ctrl+g"}, "keys.next": {}, "keys.back": {"ctrl+b"},
		"keys.stop": {}, "keys.composer.accept": {"q"}, "keys.question.up": {"1"},
		"keys.list.choose": {"ctrl+i"}, "keys.agent.open": {"ctrl+enter"},
	})
	for _, want := range []string{"in conflicts with quit", "intercept text", "question option", "ctrl+i is Tab", "keys.stop is fixed"} {
		if !slices.ContainsFunc(notices, func(s string) bool { return strings.Contains(s, want) }) {
			t.Errorf("%q missing from %v", want, notices)
		}
	}
	if keys.Resolve(Composer, "ctrl+p") != "in" || keys.Resolve(Composer, "ctrl+d") != "quit" ||
		keys.Resolve(Composer, "tab") != "" || keys.Resolve(List, "esc") != "back" ||
		keys.Resolve(Agent, "ctrl+b") != "back" || keys.Resolve(Agent, "ctrl+c") != "stop" ||
		keys.Resolve(Agent, "ctrl+enter") != "open" {
		t.Fatal("effective map is incorrect")
	}
}

func TestShiftLetterChordsNormalizeAndConflict(t *testing.T) {
	if got := normalizeChord("shift+g"); got != "G" {
		t.Fatalf("shift+g must normalize to G, got %q", got)
	}
	for _, chord := range []string{"shift+tab", "shift+enter", "shift+up", "ctrl+g", "g"} {
		if got := normalizeChord(chord); got != chord {
			t.Errorf("%q must stay unchanged, got %q", chord, got)
		}
	}

	keys, notices := resolveKeys(map[string][]string{"keys.question.write": {"shift+g"}})
	if len(notices) != 0 {
		t.Fatalf("a lone shift+g override must be valid, got %v", notices)
	}
	if keys.Resolve(Question, "shift+g") != "write" || keys.Resolve(Question, "G") != "write" {
		t.Fatal("shift+g and G must both dispatch to write")
	}

	keys, notices = resolveKeys(map[string][]string{"keys.agent.top": {"shift+g"}, "keys.agent.follow": {"G"}})
	if !slices.ContainsFunc(notices, func(s string) bool { return strings.Contains(s, "conflicts with") && strings.Contains(s, "G") }) {
		t.Fatalf("shift+g and G must conflict, got %v", notices)
	}
	if keys.Resolve(Agent, "G") != "follow" || keys.Resolve(Agent, "shift+g") != "follow" {
		t.Fatal("a conflicting override must fall back to the defaults")
	}
}

func TestConfigurationDocumentsDefaultKeyMap(t *testing.T) {
	docs, err := os.ReadFile("../../docs/configuration.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(docs), "\x60\x60\x60toml\n"+(KeyMap{}).TOML()+"\x60\x60\x60") {
		t.Fatal("documented defaults must match pantheon keys --toml")
	}
}
