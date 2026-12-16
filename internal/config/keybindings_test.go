package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeyTableHasOneIntentPerKeyAndSurface(t *testing.T) {
	seenAction := map[string]bool{}
	seenKey := map[string]string{}
	for _, d := range keyDescriptors {
		if seenAction[d.action] {
			t.Fatalf("duplicate action id %q", d.action)
		}
		seenAction[d.action] = true
		if d.label == "" || d.hint == "" || d.defaultKey == "" {
			t.Fatalf("action %q needs a label, a hint and a default key", d.action)
		}
		if strings.ContainsAny(d.label+d.hint, ";…") || strings.Contains(d.label, "...") {
			t.Fatalf("action %q breaks the copy law: %q", d.action, d.label)
		}
		if d.fixed {
			continue
		}
		for _, key := range strings.Split(d.defaultKey, ",") {
			id := d.surface + " " + NormalizeKey(key)
			if prev, dup := seenKey[id]; dup {
				t.Fatalf("key %q is bound twice on surface %q: %s and %s", key, d.surface, prev, d.action)
			}
			seenKey[id] = d.action
		}
	}
}

func TestKeyTableReadlineSafeDefaults(t *testing.T) {
	kb := DefaultKeyMap()
	for _, readline := range []string{"ctrl+k", "ctrl+u", "ctrl+a", "ctrl+e", "ctrl+w", "ctrl+y", "alt+b", "alt+f", "home", "end"} {
		if act := kb.ActionFor(readline, SurfaceGlobal, SurfaceStream); act != "" && act != "line_edit" && act != "word_jump" {
			t.Fatalf("readline chord %s is taken by app action %q", readline, act)
		}
	}
	want := map[string]string{
		"ctrl+p": "palette", "alt+u": "usage", "ctrl+g": "usage", "f1": "help", "ctrl+/": "help", "ctrl+_": "help",
		"alt+/": "side_peek", "shift+tab": "next_tab", "alt+1": "view_stream", "alt+2": "view_forge",
	}
	for key, action := range want {
		if got := kb.ActionFor(key, SurfaceGlobal); got != action {
			t.Fatalf("%s resolves to %q, want %q", key, got, action)
		}
	}
	// Every Alt chord of the global and Stream surfaces has a path that does not need Option as Meta.
	nonOption := map[string][]string{
		"usage": {"ctrl+g"}, "help": {"f1"}, "view_stream": {"shift+tab"}, "view_forge": {"shift+tab"},
		"send_now": {"ctrl+enter"}, "focus_blocks": {"tab"},
	}
	for action, keys := range nonOption {
		for _, key := range keys {
			if action == "view_stream" || action == "view_forge" {
				if !kb.Is(key, "next_tab") {
					t.Fatalf("surface switch needs %s", key)
				}
				continue
			}
			if !kb.Is(key, action) {
				t.Fatalf("%s needs the non Option key %s", action, key)
			}
		}
	}
}

// altChordExceptions are the two documented exceptions to the rule that every Alt chord
// carries a second key that does not need the Option key of a Mac keyboard: the
// Side-Peek also opens from an empty composer with ?, and the surfaces also switch with
// Shift+Tab.
var altChordExceptions = map[string]bool{
	"side_peek": true, "view_stream": true, "view_forge": true,
}

// TestKeyTableGivesEveryAltChordANonAltPath checks that no action can only be reached
// through a chord that needs Option as Meta.
func TestKeyTableGivesEveryAltChordANonAltPath(t *testing.T) {
	for _, spec := range DefaultKeyMap().AllActions() {
		hasAlt, hasPlain := false, false
		for _, key := range strings.Split(spec.Key, ",") {
			key = NormalizeKey(key)
			if key == "" {
				continue
			}
			if strings.HasPrefix(key, "alt+") {
				hasAlt = true
				continue
			}
			hasPlain = true
		}
		if !hasAlt || hasPlain || altChordExceptions[spec.Action] {
			continue
		}
		t.Errorf("action %q is only bound to %q, it needs a second key that does not need Option", spec.Action, spec.Key)
	}
}

// TestDocsKeyTablesMatchTheKeyTable checks that the guide lists every action of the key
// table with the same keys and the same words, so the guide can not drift from the
// handlers.
func TestDocsKeyTablesMatchTheKeyTable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "cli-tui.md"))
	if err != nil {
		t.Fatal(err)
	}
	type docRow struct {
		keys  []string
		label string
	}
	rows := map[string]docRow{}
	kb := DefaultKeyMap()
	canon := map[string]string{"Shift+Tab": "shift+tab", "Enter": "enter", "Shift+Enter": "shift+enter"}
	lower := map[string]string{}
	for _, spec := range kb.AllActions() {
		for _, k := range strings.Split(kb.Key(spec.Action), ",") {
			disp := FormatKeyDisplay(k)
			if _, taken := canon[disp]; !taken {
				canon[disp] = k
			}
			if len([]rune(k)) > 1 {
				lower[strings.ToLower(disp)] = k
			}
		}
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) < 3 {
			continue
		}
		action := strings.Trim(strings.TrimSpace(cells[1]), "`")
		if _, ok := findKeyDesc(action); !ok {
			continue
		}
		var keys []string
		for _, part := range strings.Split(cells[0], " or ") {
			for _, k := range strings.Split(part, ",") {
				k = strings.Trim(strings.TrimSpace(k), "`")
				if k == "" {
					continue
				}
				internal, ok := canon[k]
				if !ok {
					internal, ok = lower[strings.ToLower(k)]
				}
				if !ok {
					internal = strings.ToLower(k)
				}
				keys = append(keys, internal)
			}
		}
		rows[action] = docRow{keys: keys, label: strings.TrimSpace(strings.ReplaceAll(cells[2], "`", ""))}
	}
	for _, spec := range kb.AllActions() {
		row, ok := rows[spec.Action]
		if !ok {
			t.Errorf("the guide does not list %s", spec.Action)
			continue
		}
		want := strings.Split(kb.Key(spec.Action), ",")
		if strings.Join(row.keys, ",") != strings.Join(want, ",") {
			t.Errorf("the guide lists %s as %v, the key table has %v", spec.Action, row.keys, want)
		}
		if row.label != spec.Label {
			t.Errorf("the guide describes %s as %q, the key table says %q", spec.Action, row.label, spec.Label)
		}
	}
}

func TestKeyTableCapitalsGuardDestructiveForgeActions(t *testing.T) {
	kb := DefaultKeyMap()
	for key, action := range map[string]string{"L": "forge_land", "A": "forge_abandon", "X": "forge_cancel"} {
		if got := kb.ActionFor(key, SurfaceForge); got != action {
			t.Fatalf("%s resolves to %q, want %q", key, got, action)
		}
		spec, _ := kb.Spec(action)
		if !spec.Guarded {
			t.Fatalf("%s must be guarded", action)
		}
	}
	if got := kb.ActionFor("l", SurfaceForge); got != "forge_open" {
		t.Fatalf("l must inspect, got %q", got)
	}
	if got := kb.ActionFor("enter", SurfaceForge); got != "forge_open" {
		t.Fatalf("Enter must inspect, got %q", got)
	}
	for _, lower := range []string{"a", "x"} {
		if got := kb.ActionFor(lower, SurfaceForge); got != "" {
			t.Fatalf("%s must not act, got %q", lower, got)
		}
		if _, ok := kb.GuardedHint(lower, SurfaceForge); !ok {
			t.Fatalf("%s must hint at the guarded capital", lower)
		}
	}
}

func TestKeyMapLoadsLegacyConfigCleanly(t *testing.T) {
	dir := t.TempDir()
	legacy := "theme = \"dark\"\n\n[keybindings]\npalette = \"ctrl+k\"\nusage = \"ctrl+u\"\nhelp = \"ctrl+/\"\nfork_mode = \"alt+f\"\n" +
		"view_inbox = \"alt+9\"\nview_projects = \"alt+3\"\napprove = \"a\"\ncancel_run = \"c\"\nscroll_top = \"home\"\nundo = \"alt+x\"\nnot_an_action = \"q\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	kb := LoadFromDir(dir).KeyBindings
	for action, want := range map[string]string{"palette": "ctrl+p", "usage": "alt+u,ctrl+g", "help": "f1,ctrl+/", "side_peek": "alt+/", "scroll_top": "ctrl+home", "undo": "alt+x"} {
		if got := kb.Key(action); got != want {
			t.Fatalf("%s = %q, want %q", action, got, want)
		}
	}
	if len(kb.Overrides()) != 1 || !kb.IsCustomized("undo") {
		t.Fatalf("only the real user remap must survive, got %+v", kb.Overrides())
	}
	if err := kb.Set("send", "ctrl+s"); err == nil {
		t.Fatalf("fixed actions must not be remappable")
	}
	if err := kb.Set("palette", "ctrl+t, f5"); err != nil || !kb.Is("f5", "palette") || !kb.Is("ctrl+t", "palette") || kb.Is("ctrl+p", "palette") {
		t.Fatalf("multi key remap failed: %v %q", err, kb.Key("palette"))
	}
	if FormatKeyDisplay("f1,ctrl+/") != "F1 Ctrl+/" || FormatKeyDisplay("L") != "L" || FormatKeyDisplay("shift+tab") != "⇧Tab" {
		t.Fatalf("display: %q %q %q", FormatKeyDisplay("f1,ctrl+/"), FormatKeyDisplay("L"), FormatKeyDisplay("shift+tab"))
	}
}
