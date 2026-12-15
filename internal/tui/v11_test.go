package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
)

func TestV11MouseClicksRemappableKeybindingsAndShortcutsOverlay(t *testing.T) {
	m := NewModel(nil, "")
	m.width = 100
	m.height = 30
	m.keys = config.KeyBindings{
		Palette:   "ctrl+p",
		Usage:     "ctrl+u",
		Shortcuts: "ctrl+_",
		NextTab:   "tab",
		PrevTab:   "shift+tab",
		ToggleOut: "ctrl+o",
		ForkMode:  "alt+f",
	}

	// 1. Remapped palette shortcut (ctrl+p) opens Command & Model Picker.
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlP})
	m = next.(Model)
	if !m.palette.Open {
		t.Fatalf("expected remapped ctrl+p to open palette")
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)

	// 2. Ctrl+/ (ctrl+_) toggles Shortcuts overlay displaying remapped ctrl+p.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlUnderscore})
	m = next.(Model)
	if !m.shortcutsOpen {
		t.Fatalf("expected ctrl+_ (Ctrl+/) to open shortcuts overlay")
	}
	view := m.View()
	if !strings.Contains(view, "Φ Shortcuts") || !strings.Contains(view, "Ctrl+P") {
		t.Fatalf("expected shortcuts overlay to include remapped Ctrl+P, got:\n%s", view)
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.shortcutsOpen {
		t.Fatalf("expected Esc to close shortcuts overlay")
	}

	// 3. Mouse click on topbar switches from Stream to Forge, and legacy Inbox row click still works.
	m.inbox.Cards = []brain.Task{
		{ID: "t1", ProjectID: "p1", Title: "Card One"},
		{ID: "t2", ProjectID: "p2", Title: "Card Two"},
	}
	_, _, topZones := m.topBarLayout(m.width)
	forgeX := 16
	for _, z := range topZones {
		if z.ID == "tab:forge" {
			forgeX = z.X1 + 1
			break
		}
	}
	next, _ = m.Update(tea.MouseMsg{X: forgeX, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = next.(Model)
	if m.activeTab != TabForge {
		t.Fatalf("expected topbar click at X=%d to switch to TabForge, got %v", forgeX, m.activeTab)
	}
	m.activeTab = TabInbox
	next, _ = m.Update(tea.MouseMsg{X: 10, Y: 3, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = next.(Model)
	if m.inbox.Cursor != 1 {
		t.Fatalf("expected Inbox row click at Y=3 to select cursor=1, got %d", m.inbox.Cursor)
	}
}
