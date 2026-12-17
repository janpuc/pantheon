package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/config"
)

// TestFixedHeightPickerAndOverlayDiscreteScrollHaptics checks that the Picker keeps its
// height while the cursor moves and that the overlay scroll haptics stay discrete.
func TestFixedHeightPickerAndOverlayDiscreteScrollHaptics(t *testing.T) {
	m := testModel(t, 110, 34)
	var items []PaletteItem
	for i := 0; i < 24; i++ {
		items = append(items, PaletteItem{
			Section: "Models for the Mouth",
			Label:   "model-item-" + string(rune('a'+i)),
			Detail:  "included",
			Kind:    "select_model",
			Payload: "model-" + string(rune('a'+i)),
		})
	}
	m.palette = PaletteState{Open: true, Items: items, Cursor: 0}
	h0 := lipgloss.Height(m.renderPicker(110, 30))
	for _, cursor := range []int{0, 5, 14, 20, 23} {
		m.palette.Cursor = cursor
		if rh := lipgloss.Height(m.renderPicker(110, 30)); rh != h0 {
			t.Fatalf("the Picker height jumped at cursor=%d: got %d, want %d", cursor, rh, h0)
		}
	}
	m.palette.Cursor = 0
	if !strings.Contains(stripOSCAndCSI(m.renderPicker(110, 30)), "Models for the Mouth") {
		t.Fatal("expected the Picker to name the section of the rows")
	}

	// The haptics of an overlay scroll are discrete: one light pulse per move, one
	// strong pulse at the edge and silence while the cursor stays at the edge.
	now := time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
	var fired []int
	he := NewHapticsEngine(config.DefaultHapticsConfig())
	he.nowFn = func() time.Time { return now }
	he.performFn = func(pattern int) bool {
		fired = append(fired, pattern)
		return true
	}
	m.haptics = he
	m.palette = PaletteState{Open: true, Items: items[:4], Cursor: 0}

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if len(fired) != 1 || fired[0] != config.HapticPatternLight {
		t.Fatalf("expected one light pulse moving the Picker down, got %v", fired)
	}
	now = now.Add(20 * time.Millisecond)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if len(fired) != 1 {
		t.Fatalf("expected a move inside the cooldown to stay silent, got %v", fired)
	}
	now = now.Add(200 * time.Millisecond)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if len(fired) != 2 {
		t.Fatalf("expected a pulse for every move that changes the cursor, got %v", fired)
	}
	if fired[len(fired)-1] != config.HapticPatternStrong {
		t.Fatalf("expected a strong pulse at the bottom edge, got %v", fired)
	}
	now = now.Add(500 * time.Millisecond)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if len(fired) != 2 {
		t.Fatalf("expected silence while the cursor stays at the edge, got %v", fired)
	}
}

// TestShortcutsOverlayScrollIsDiscrete checks the cursor of the Shortcuts overlay.
func TestShortcutsOverlayScrollIsDiscrete(t *testing.T) {
	m := testModel(t, 100, 22)
	m.openOverlay("keys")
	before := m.keysCursor
	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.keysCursor != before+1 {
		t.Fatalf("expected the Shortcuts cursor to move down, got %d", m.keysCursor)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m = updated.(Model)
	if m.keysCursor != before {
		t.Fatalf("expected the Shortcuts cursor to move back up, got %d", m.keysCursor)
	}
}

// TestPickerShowsTheScopeAndTheActiveModel checks the rows of the Picker.
func TestPickerEmptyModelScope(t *testing.T) {
	m := testModel(t, 120, 36)
	m.openOverlay("palette")
	m.palette.Scope, m.palette.Query = pickerScopeModels, "no model here"
	view := m.renderPicker(120, 30)
	if !strings.Contains(view, "No models match") || strings.Contains(view, "create a Space") {
		t.Errorf("unexpected Models empty state: %s", view)
	}
}

func TestPickerShowsTheScopeAndTheActiveModel(t *testing.T) {
	m := testModel(t, 110, 32)
	m.status = &StatusPayload{
		ForegroundModel: "sub/agy/gemini-4-neon",
		Tanks: []EnrichedTank{{
			LogicalModel: "sub/agy/gemini-4-neon", CostTier: "included", Enabled: true, RemainingPct: 88,
		}},
	}
	m.openOverlay("picker")
	rendered := stripOSCAndCSI(m.renderPicker(110, 30))
	for _, want := range []string{"Models for the Mouth", "gemini-4-neon", "the Mouth now"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("expected the Picker to carry %q, got:\n%s", want, rendered)
		}
	}
	if !strings.Contains(rendered, "●") {
		t.Fatalf("expected the Picker to mark the active model, got:\n%s", rendered)
	}
}

func TestNarrowPickerKeepsLabelsAndEscape(t *testing.T) {
	for _, size := range [][2]int{{60, 18}, {50, 15}, {40, 10}} {
		m := testModel(t, size[0], size[1])
		m.palette = PaletteState{Open: true, Scope: pickerScopeModels, Items: []PaletteItem{{
			Label: "Full model name", Section: "Models for the Mouth", Detail: "Fast   A very long pool name with multiple windows and a long reset time", Kind: "select_model",
		}}}
		view := stripOSCAndCSI(m.renderPicker(size[0], size[1]-2))
		for _, want := range []string{"Models", "Tab scope", "Esc", "Full model name"} {
			if !strings.Contains(view, want) {
				t.Errorf("%v: missing %q in %s", size, want, view)
			}
		}
		if strings.Contains(view, "A very long pool") {
			t.Errorf("%v: overflowing detail was not hidden: %s", size, view)
		}
	}
}

func TestNarrowSlashDescriptionsClipAtWordBoundaries(t *testing.T) {
	m := testModel(t, 40, 10)
	m.setComposerValue("/")
	lines, _, _ := m.renderSlashMenu([]SlashCommand{{Cmd: "/in", Group: "Space", Arg: "<space>", Hint: "mount or create a Space with a long descriptive label", Key: "ctrl+p"}}, 40)
	plain := stripOSCAndCSI(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "Esc") || !strings.Contains(plain, "create a→") {
		t.Errorf("word boundary and Esc not visible in %s", plain)
	}
}

// TestSlashMenuDockShowsTheCommands checks the inline slash panel of the composer.
func TestSlashMenuDockShowsTheCommands(t *testing.T) {
	m := testModel(t, 100, 30)
	m.setComposerValue("/mod")
	dock, _ := m.streamBottomDockLayout(100)
	plain := stripOSCAndCSI(dock)
	if !strings.Contains(plain, "1 of 1") || !strings.Contains(plain, "/model") {
		t.Fatalf("expected the inline slash panel to show the matching command, got:\n%s", plain)
	}
}
