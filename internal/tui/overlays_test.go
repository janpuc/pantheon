package tui

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/usage"
)

func TestNarrowScoreboardHidesWholeColumns(t *testing.T) {
	m := testModel(t, 40, 10)
	m.usageOpen, m.cockpitTab = true, 2
	m.scoreboard = []brain.ScoreboardRow{{Role: "code", Model: "sample", Runs: 123, PassRate: 42, ActualSpendUSD: 7.5, SavingsUSD: 2.88}}
	wide := stripOSCAndCSI(strings.Join(m.cockpitScoreboardLines(94), "\n"))
	if !strings.Contains(wide, "saved") || !strings.Contains(wide, "$2.88") {
		t.Errorf("wide scoreboard missing savings: %s", wide)
	}
	for _, size := range [][2]int{{80, 24}, {60, 18}, {40, 10}} {
		m.width, m.height = size[0], size[1]
		body, _ := m.renderCockpit(size[0], size[1]-2)
		body = stripOSCAndCSI(body)
		if !strings.Contains(body, "Esc") || !strings.Contains(body, "123") || strings.Contains(body, "$2.8") || strings.Contains(body, "save") {
			t.Errorf("%v: unexpected scoreboard %s", size, body)
		}
	}
}

func TestOverlayCoversWholeRowsAndCockpitStartsAtBorder(t *testing.T) {
	m := testModel(t, 160, 48)
	base := strings.TrimSuffix(strings.Repeat("left"+strings.Repeat(" ", 151)+"right\n", 48), "\n")
	for _, tab := range []int{1, 2} {
		m.cockpitTab = tab
		modal, _ := m.renderCockpit(160, 44)
		modalRows := strings.Split(ansi.Strip(modal), "\n")
		if !strings.Contains(modalRows[1], cockpitTabs[tab]) {
			t.Errorf("the title should directly follow the top border: %q", modalRows[1])
		}
		view := strings.Split(ansi.Strip(compositeOverlayIn(base, modal, 160, 48, 2, 46, m.theme)), "\n")
		for _, line := range view {
			if strings.ContainsAny(line, "│┌└") && (strings.Contains(line, "left") || strings.Contains(line, "right")) {
				t.Errorf("base content protrudes from overlay: %q", line)
			}
		}
	}
}

// shortcutsFrame renders the Shortcuts overlay of a model.
func shortcutsFrame(m Model) string {
	out, _ := m.renderShortcuts(120, 30)
	return out
}

// pickerFrame renders the Picker overlay of a model.
func pickerFrame(m Model) string {
	return m.renderPicker(120, 30)
}

// cockpitFrame renders the cockpit overlay of a model.
func cockpitFrame(m Model) string {
	out, _ := m.renderCockpit(120, 30)
	return out
}

// legacyOverlayWords are the names of the surfaces that were taken out of Pantheon.
var legacyOverlayWords = []string{"Inbox", "Projects", "Workers"}

// TestShortcutsOverlayListsEveryActionOfTheKeyTable checks that the Shortcuts overlay is
// generated from the key table and covers every action of it: each action shows on the
// screen it works on, and the change history keys stay off the Stream list.
func TestShortcutsOverlayListsEveryActionOfTheKeyTable(t *testing.T) {
	m := testModel(t, 120, 36)
	listed := map[string]bool{}
	collect := func(rows []shortcutRow) map[string]bool {
		here := map[string]bool{}
		for _, r := range rows {
			if r.header == "" {
				listed[r.spec.Action], here[r.spec.Action] = true, true
			}
		}
		return here
	}
	onStream := collect(m.shortcutRows())
	if onStream["forge_move"] {
		t.Fatalf("expected the change history keys to stay off the Stream list")
	}
	m.activeTab = TabChanges
	collect(m.shortcutRows())
	for _, spec := range m.keys.AllActions() {
		if !listed[spec.Action] {
			t.Fatalf("expected the action %s to be listed in the Shortcuts overlay", spec.Action)
		}
	}
	m.activeTab = TabStream
	m.keysFilter = "diff"
	if !collect(m.shortcutRows())["forge_diff_mode"] && !slices.ContainsFunc(m.shortcutRows(), func(r shortcutRow) bool { return r.spec.Surface == "forge" }) {
		t.Fatalf("expected a filter to search the keys of every screen")
	}
}

// TestShortcutsOverlayStartsWithThisScreen checks the first row of the overlay.
func TestShortcutsOverlayStartsWithThisScreen(t *testing.T) {
	m := testModel(t, 120, 36)
	m.openOverlay("keys")
	out := ansi.Strip(shortcutsFrame(m))
	if !strings.Contains(out, "This screen") {
		t.Fatalf("expected the overlay to start with This screen, got:\n%s", out)
	}
}

// TestShortcutsOverlayHasNoLegacyWord checks that no removed surface is named.
func TestShortcutsOverlayHasNoLegacyWord(t *testing.T) {
	m := testModel(t, 120, 36)
	m.openOverlay("keys")
	out := ansi.Strip(shortcutsFrame(m))
	for _, word := range legacyOverlayWords {
		if strings.Contains(out, word) {
			t.Fatalf("expected no %q in the Shortcuts overlay, got:\n%s", word, out)
		}
	}
}

// TestShortcutsRemapChangesTheKeyAndSurvives checks that a remap sticks.
func TestShortcutsRemapChangesTheKeyAndSurvives(t *testing.T) {
	m := testModel(t, 120, 36)
	m.openOverlay("keys")
	rows := m.shortcutRows()
	sel := m.shortcutsSelectable(rows)
	target := -1
	for i, idx := range sel {
		if rows[idx].spec.Action == "palette" {
			target = i
		}
	}
	if target < 0 {
		t.Fatal("expected the palette action to be selectable in the Shortcuts overlay")
	}
	m.keysCursor = target

	next, _ := m.handleShortcutsKey(keyMsg("ctrl+r"))
	m = next.(Model)
	if !m.keysRemapping {
		t.Fatal("expected the remap to start")
	}
	next, _ = m.handleShortcutsKey(keyMsg("ctrl+b"))
	m = next.(Model)
	if m.keysRemapping {
		t.Fatal("expected the remap to end")
	}
	if got := m.keys.Key("palette"); got != "ctrl+b" {
		t.Fatalf("expected the palette to be bound to ctrl+b, got %q", got)
	}
	if got := m.keys.Overrides()["palette"]; got != "ctrl+b" {
		t.Fatalf("expected the override to survive, got %q", got)
	}
	if !strings.Contains(strings.ToLower(m.notice), "ctrl+b") {
		t.Fatalf("expected the notice to name the new key, got %q", m.notice)
	}
}

// TestPickerHasEveryScope checks the scopes of the Picker.
func TestPickerHasEveryScope(t *testing.T) {
	want := []string{"All", "Spaces", "Models", "Actions"}
	if !slices.Equal(pickerScopeNames, want) {
		t.Fatalf("expected the scopes %v, got %v", want, pickerScopeNames)
	}
	m := testModel(t, 120, 36)
	m.openOverlay("picker")
	out := ansi.Strip(pickerFrame(m))
	for _, name := range want {
		if !strings.Contains(out, name) {
			t.Fatalf("expected the Picker to offer the scope %q, got:\n%s", name, out)
		}
	}
}

// TestPickerOffersNewSpaceForAnUnknownName checks the row that creates a Space.
func TestPickerOffersNewSpaceForAnUnknownName(t *testing.T) {
	m := testModel(t, 120, 36)
	m.openOverlay("picker")
	m.palette.Query = "brand new space"
	m.palette.Cursor = 0
	filtered := m.palette.Filtered()
	found := false
	for _, it := range filtered {
		if it.Kind == "create_space" && strings.Contains(it.Label, "+ New Space") {
			found = true
			if it.Payload != "brand-new-space" {
				t.Fatalf("expected the slug brand-new-space, got %q", it.Payload)
			}
		}
	}
	if !found {
		t.Fatalf("expected a + New Space row, got %+v", filtered)
	}
	out := ansi.Strip(pickerFrame(m))
	if !strings.Contains(out, "+ New Space") {
		t.Fatalf("expected the Picker to show the new Space row, got:\n%s", out)
	}
}

// TestPickerScopesFilterTheRows checks that a scope only shows its own rows.
func TestPickerScopesFilterTheRows(t *testing.T) {
	m := testModel(t, 120, 36)
	m.spaces = nil
	m.status = nil
	m.openOverlay("picker")
	m.palette.Scope = pickerScopeActions
	for _, it := range m.palette.Filtered() {
		if it.Section != "Actions" {
			t.Fatalf("expected only the Actions scope, got %q", it.Section)
		}
	}
	m.palette.Scope = pickerScopeSpaces
	for _, it := range m.palette.Filtered() {
		if it.Section != "Spaces" {
			t.Fatalf("expected only the Spaces scope, got %q", it.Section)
		}
	}
}

// TestCockpitHasThreeTabs checks the tabs of the cockpit.
func TestCockpitHasThreeTabs(t *testing.T) {
	want := []string{"Quotas", "Routing", "Scoreboard"}
	if !slices.Equal(cockpitTabs, want) {
		t.Fatalf("expected the tabs %v, got %v", want, cockpitTabs)
	}
	m := testModel(t, 120, 36)
	m.openOverlay("usage")
	out := ansi.Strip(cockpitFrame(m))
	for _, name := range want {
		if !strings.Contains(out, name) {
			t.Fatalf("expected the cockpit to show the tab %q, got:\n%s", name, out)
		}
	}
}

// TestCockpitPrintsPercentLeft checks that the quota rows name what is left.
func TestCockpitPrintsPercentLeft(t *testing.T) {
	m := testModel(t, 120, 36)
	m.status = &StatusPayload{
		ForegroundModel: "test/model",
		Quotas: []usage.PlanQuota{{
			Pool: "claude", Label: "Claude", Status: usage.StatusOK, Active: true,
			Roles: []string{"chat"},
			Windows: []usage.QuotaWindow{{
				Label: "5 hours", DisplayLabel: "5 hours", RemainingPct: 42,
			}},
		}},
	}
	m.openOverlay("usage")
	out := ansi.Strip(cockpitFrame(m))
	if !strings.Contains(out, "% left") {
		t.Fatalf("expected the cockpit to print the share that is left, got:\n%s", out)
	}
	if !strings.Contains(out, "42% left") {
		t.Fatalf("expected the cockpit to print 42%% left, got:\n%s", out)
	}
}

// TestShortcutsOverlayHasASettingsTab checks that the settings live in the overlay.
func TestShortcutsOverlayHasASettingsTab(t *testing.T) {
	m := testModel(t, 120, 36)
	m.openOverlay("keys")
	out := ansi.Strip(shortcutsFrame(m))
	if !strings.Contains(out, "Settings") {
		t.Fatalf("expected the Shortcuts overlay to carry a Settings tab, got:\n%s", out)
	}
}

// TestMouseClicksRemappableKeybindingsAndShortcutsOverlay checks the click targets of the
// header and that a remapped key shows up in the Shortcuts overlay.
func TestMouseClicksRemappableKeybindingsAndShortcutsOverlay(t *testing.T) {
	m := testModel(t, 100, 30)
	m.keys = config.KeyMap{"palette": "ctrl+b"}

	next, _ := m.handleKeyMsgCore(keyMsg("ctrl+b"))
	m = next.(Model)
	if !m.palette.Open {
		t.Fatal("expected the remapped ctrl+b to open the Picker")
	}
	next, _ = m.handleKeyMsgCore(keyMsg("esc"))
	m = next.(Model)
	if m.palette.Open {
		t.Fatal("expected Esc to close the Picker")
	}

	next, _ = m.handleKeyMsgCore(keyMsg("ctrl+/"))
	m = next.(Model)
	if !m.shortcutsOpen {
		t.Fatal("expected ctrl+/ to open the Shortcuts overlay")
	}
	if !strings.Contains(ansi.Strip(shortcutsFrame(m)), "Ctrl+B") {
		t.Fatalf("expected the Shortcuts overlay to show the remapped Ctrl+B, got:\n%s", ansi.Strip(shortcutsFrame(m)))
	}
	next, _ = m.handleKeyMsgCore(keyMsg("esc"))
	m = next.(Model)
	if m.shortcutsOpen {
		t.Fatal("expected Esc to close the Shortcuts overlay")
	}

	// A click on the Forge tab of the header switches the surface.
	_, zones := m.headerLayout(m.width)
	for _, z := range zones {
		if z.ID != "tab:forge" {
			continue
		}
		next, _ = m.handleMouseMsg(tea.MouseMsg{X: z.X1 + 1, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		m = next.(Model)
		if m.activeTab != TabChanges {
			t.Fatalf("expected the click on tab:forge to switch to the Forge, got %v", m.activeTab)
		}
	}
}
