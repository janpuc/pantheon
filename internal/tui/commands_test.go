package tui

import (
	"slices"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

// removedSlashCommands are the commands of the surfaces that were taken out of Pantheon.
var removedSlashCommands = []string{
	"/inbox", "/projects", "/workers", "/steps", "/policy", "/scoreboard",
	"/sanctuary", "/forge", "/spark", "/run", "/brain", "/bind", "/suggest",
	"/intelligence", "/haptics", "/detach", "/download", "/unpin",
}

// TestSlashMenuHasExactlyThirtyThreeCommands checks the size and the names of the menu.
func TestSlashMenuHasExactlyThirtyThreeCommands(t *testing.T) {
	want := []string{
		"/in", "/out", "/local", "/revert",
		"/model", "/deep", "/compare",
		"/attach", "/copy", "/retry", "/undo", "/clear", "/history", "/answer",
		"/sketch", "/promote", "/arena", "/pick", "/remix",
		"/cook", "/live", "/rule", "/rules", "/watch", "/reveal", "/dismiss",
		"/changes", "/build", "/steer", "/cancel",
		"/quotas", "/keys", "/quit",
	}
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
	want := map[string][]string{
		"Space":   {"/in", "/out", "/local", "/revert"},
		"Model":   {"/model", "/deep", "/compare"},
		"Stream":  {"/attach", "/copy", "/retry", "/undo", "/clear", "/history", "/answer"},
		"Play":    {"/sketch", "/promote", "/arena", "/pick", "/remix"},
		"Flow":    {"/cook", "/live", "/rule", "/rules", "/watch", "/reveal", "/dismiss"},
		"Changes": {"/changes", "/build", "/steer", "/cancel"},
		"App":     {"/quotas", "/keys", "/quit"},
	}
	for group, cmds := range want {
		if got := groups[group]; !slices.Equal(got, cmds) {
			t.Fatalf("group %s: expected %v, got %v", group, cmds, got)
		}
	}
}

// TestSlashMenuOrderFollowsTheGroupOrder checks the order of the menu rows.
func TestSlashMenuOrderFollowsTheGroupOrder(t *testing.T) {
	m := testModel(t, 120, 36)
	matches := m.matchingSlashCommands("/")
	var got []string
	for _, sc := range matches {
		got = append(got, sc.Cmd)
	}
	want := []string{
		"/in", "/local",
		"/model", "/deep", "/compare",
		"/attach", "/copy", "/retry", "/undo", "/clear", "/history", "/answer",
		"/sketch", "/promote", "/arena",
		"/cook", "/live", "/rule", "/rules", "/watch", "/reveal",
		"/changes", "/build",
		"/quotas", "/keys", "/quit",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("expected the menu %v, got %v", want, got)
	}
}

// TestSlashMenuHidesTheConditionalCommands checks that a command that does not apply stays
// out of the menu and shows up as soon as it applies.
func TestSlashMenuHidesTheConditionalCommands(t *testing.T) {
	m := testModel(t, 120, 36)
	always := m.matchingSlashCommands("/")
	for _, cmd := range []string{"/out", "/revert", "/pick", "/remix", "/steer", "/cancel"} {
		if slices.ContainsFunc(always, func(sc SlashCommand) bool { return sc.Cmd == cmd }) {
			t.Fatalf("expected %s to stay out of the menu while it does not apply", cmd)
		}
	}

	// /out applies in a Space.
	sp := testModel(t, 120, 36)
	sp.project = "demo"
	if !slices.ContainsFunc(sp.matchingSlashCommands("/"), func(sc SlashCommand) bool { return sc.Cmd == "/out" }) {
		t.Fatal("expected /out in the menu inside a Space")
	}

	// /pick and /remix apply while an Arena is active.
	ar := testModel(t, 120, 36)
	ar.playArena = &Arena{ID: "ar-1", Status: "open"}
	for _, cmd := range []string{"/pick", "/remix"} {
		if !slices.ContainsFunc(ar.matchingSlashCommands("/"), func(sc SlashCommand) bool { return sc.Cmd == cmd }) {
			t.Fatalf("expected %s in the menu while an Arena is open", cmd)
		}
	}

	// /steer and /cancel apply while a change runs.
	run := testModel(t, 120, 36)
	run.runs = []brain.Run{{ID: "run-1", Status: "running"}}
	for _, cmd := range []string{"/steer", "/cancel"} {
		if !slices.ContainsFunc(run.matchingSlashCommands("/"), func(sc SlashCommand) bool { return sc.Cmd == cmd }) {
			t.Fatalf("expected %s in the menu while a change runs", cmd)
		}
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
