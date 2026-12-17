package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/config"
)

// TestEveryKeyLabelStaysShort keeps the key table readable in the Shortcuts overlay.
func TestShortcutsPageAndBoundaryKeysScroll(t *testing.T) {
	m := testModel(t, 80, 24)
	m.openOverlay("keys")
	w, _ := m.dims()
	top, bottom := m.overlayRegion()
	start, _ := m.renderShortcuts(w, bottom-top)
	for _, key := range []tea.KeyType{tea.KeyPgDown, tea.KeyEnd, tea.KeyPgUp, tea.KeyHome} {
		before := m.keysCursor
		next, _ := m.Update(tea.KeyMsg{Type: key})
		m = next.(Model)
		view, _ := m.renderShortcuts(w, bottom-top)
		switch key {
		case tea.KeyPgDown:
			if m.keysCursor <= before || strings.Contains(view, "This screen") {
				t.Errorf("PgDn did not scroll the first page: %s", view)
			}
		case tea.KeyEnd:
			if m.keysCursor != len(m.shortcutsSelectable(m.shortcutRows()))-1 || !strings.Contains(view, "Refresh the quotas") || strings.Contains(view, " more") {
				t.Errorf("End did not reach the bottom: %s", view)
			}
		case tea.KeyPgUp:
			if m.keysCursor >= before {
				t.Error("PgUp did not move up")
			}
		case tea.KeyHome:
			if m.keysCursor != 0 || view != start {
				t.Error("Home did not restore the first page")
			}
		}
	}
}

func TestEveryKeyLabelStaysShort(t *testing.T) {
	for _, spec := range config.DefaultKeyMap().AllActions() {
		if n := len([]rune(spec.Label)); n > 34 {
			t.Errorf("the label of %s is %d characters: %q", spec.Action, n, spec.Label)
		}
	}
}

// TestShortcutKeyColumnFollowsTheLongestKey checks that the key column takes the room
// the keys need and no more.
func TestShortcutKeyColumnFollowsTheLongestKey(t *testing.T) {
	m := testModel(t, 120, 36)
	rows := m.shortcutRows()
	innerW := m.shortcutInnerWidth(120, m.overlaysFullScreen())
	_, _, keyW := shortcutColumns(rows, innerW, true)
	longest := 0
	for _, r := range rows {
		if r.header != "" {
			continue
		}
		longest = max(longest, lipgloss.Width(displayKey(r.spec.Key)))
	}
	if want := min(18, longest); keyW != want {
		t.Fatalf("expected the key column to be %d wide, got %d", want, keyW)
	}
}

// TestShortcutLabelsFitTheTwoColumnLayout checks that no label of the Stream, the
// Everywhere and the Forge section is clipped at 120 columns.
func TestShortcutLabelsFitTheTwoColumnLayout(t *testing.T) {
	m := testModel(t, 120, 36)
	rows := m.shortcutRows()
	innerW := m.shortcutInnerWidth(120, m.overlaysFullScreen())
	cols, colW, keyW := shortcutColumns(rows, innerW, innerW >= 96)
	if cols != 2 {
		t.Fatalf("expected two columns at 120 columns, got %d", cols)
	}
	labelW := colW - keyW - 4
	for _, r := range rows {
		if r.header != "" {
			continue
		}
		switch r.spec.Surface {
		case config.SurfaceGlobal, config.SurfaceStream, config.SurfaceForge:
			if n := lipgloss.Width(r.spec.Label); n > labelW {
				t.Errorf("the label %q of %s needs %d cells, the column has %d", r.spec.Label, r.spec.Action, n, labelW)
			}
		}
	}
}

// TestShortcutOverlayShowsTheLabelsWhole checks the rendered overlay.
func TestShortcutOverlayShowsTheLabelsWhole(t *testing.T) {
	m := testModel(t, 120, 36)
	m.openOverlay("keys")
	frame, _ := m.renderShortcuts(120, 33)
	plain := stripOSCAndCSI(frame)
	for _, r := range m.shortcutRows() {
		if r.header != "" || r.spec.Surface != config.SurfaceGlobal {
			continue
		}
		if !strings.Contains(plain, r.spec.Label) {
			t.Errorf("expected the label %q of %s in the overlay, got:\n%s", r.spec.Label, r.spec.Action, plain)
		}
	}
}

// TestShortcutSectionHeadersLineUpWithTheirRows checks the indent of the headers.
func TestShortcutSectionHeadersLineUpWithTheirRows(t *testing.T) {
	m := testModel(t, 120, 36)
	m.openOverlay("keys")
	frame, _ := m.renderShortcuts(120, 33)
	lines := strings.Split(stripOSCAndCSI(frame), "\n")
	find := func(text string) int {
		for i, ln := range lines {
			if strings.Contains(ln, text) {
				return i
			}
		}
		return -1
	}
	header, row := find("Everywhere"), find("Open the Picker")
	if header < 0 || row < 0 {
		t.Fatalf("expected the Everywhere section in the overlay, got:\n%s", stripOSCAndCSI(frame))
	}
	headerCol := strings.Index(lines[header], "Everywhere")
	rowCol := strings.Index(lines[row], "Ctrl+P")
	if headerCol != rowCol {
		t.Fatalf("expected the header at column %d like its rows, got %d", rowCol, headerCol)
	}
}
