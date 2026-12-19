package tui

import (
	"slices"
	"testing"
)

// removedSlashCommands are the commands of the surfaces that were taken out of Pantheon.
var removedSlashCommands = []string{
	"/inbox", "/projects", "/workers", "/steps", "/policy", "/scoreboard",
	"/sanctuary", "/forge", "/spark", "/run", "/brain", "/bind", "/suggest",
	"/intelligence", "/haptics", "/detach", "/download", "/unpin",
	"/local", "/revert", "/deep", "/compare", "/attach", "/copy", "/retry", "/undo", "/clear",
	"/history", "/answer", "/sketch", "/promote", "/arena", "/pick", "/remix", "/cook", "/live",
	"/rule", "/rules", "/watch", "/reveal", "/dismiss", "/changes", "/build", "/steer", "/cancel",
}

// TestSlashMenuHasExactlySixCommands checks the size and the names of the menu. Everything
// else is said in plain words and the chat acts on it.
func TestSlashMenuHasExactlySixCommands(t *testing.T) {
	want := []string{"/in", "/out", "/model", "/quotas", "/keys", "/quit"}
	if len(slashCommandRegistry) != len(want) {
		t.Fatalf("expected %d slash commands, got %d", len(want), len(slashCommandRegistry))
	}
	for i, cmd := range want {
		if slashCommandRegistry[i].cmd != cmd {
			t.Fatalf("expected command %d to be %s, got %s", i, cmd, slashCommandRegistry[i].cmd)
		}
	}
}

// TestSlashMenuGroupsTheCommands checks that every command carries a known group.
func TestSlashMenuGroupsTheCommands(t *testing.T) {
	groups := map[string][]string{}
	for _, def := range slashCommandRegistry {
		if !slices.Contains(slashGroups, def.group) {
			t.Fatalf("command %s carries the unknown group %q", def.cmd, def.group)
		}
		groups[def.group] = append(groups[def.group], def.cmd)
	}
	want := map[string][]string{"Go": {"/in", "/out"}, "App": {"/model", "/quotas", "/keys", "/quit"}}
	for group, cmds := range want {
		if got := groups[group]; !slices.Equal(got, cmds) {
			t.Fatalf("group %s: expected %v, got %v", group, cmds, got)
		}
	}
}

// TestSlashMenuHidesOutOutsideASpace checks that /out shows only where it applies.
func TestSlashMenuHidesOutOutsideASpace(t *testing.T) {
	m := testModel(t, 120, 36)
	names := func(m Model) (out []string) {
		for _, sc := range m.matchingSlashCommands("/") {
			out = append(out, sc.Cmd)
		}
		return out
	}
	if got := names(m); !slices.Equal(got, []string{"/in", "/model", "/quotas", "/keys", "/quit"}) {
		t.Fatalf("expected the global menu without /out, got %v", got)
	}
	m.project = "demo"
	if got := names(m); !slices.Equal(got, []string{"/in", "/out", "/model", "/quotas", "/keys", "/quit"}) {
		t.Fatalf("expected /out inside a Space, got %v", got)
	}
}

// TestSlashMenuFuzzyMatching checks that a short query finds the right commands.
func TestSlashMenuFuzzyMatching(t *testing.T) {
	m := testModel(t, 120, 36)
	var got []string
	for _, sc := range m.matchingSlashCommands("/qt") {
		got = append(got, sc.Cmd)
	}
	if !slices.Equal(got, []string{"/quotas", "/quit"}) {
		t.Fatalf("expected /quotas and /quit for /qt, got %v", got)
	}
}

// TestSlashMenuHasNoRemovedCommand checks that no command of a removed surface is left.
func TestSlashMenuHasNoRemovedCommand(t *testing.T) {
	m := testModel(t, 120, 36)
	all := m.matchingSlashCommands("/")
	for _, sc := range all {
		for _, gone := range removedSlashCommands {
			if sc.Cmd == gone {
				t.Fatalf("expected the removed command %s to be gone", gone)
			}
		}
	}
	for _, def := range slashCommandRegistry {
		for _, gone := range removedSlashCommands {
			if def.cmd == gone {
				t.Fatalf("expected the removed command %s to be gone", gone)
			}
		}
	}
}
