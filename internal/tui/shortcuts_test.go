package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/config"
)

// TestEveryKeyLabelStaysShort keeps the key table readable in the Shortcuts overlay.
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
	header, row := find("Everywhere"), find("⇧Tab")
	if header < 0 || row < 0 {
		t.Fatalf("expected the Everywhere section in the overlay, got:\n%s", stripOSCAndCSI(frame))
	}
	headerCol := strings.Index(lines[header], "Everywhere")
	rowCol := strings.Index(lines[row], "⇧Tab")
	if headerCol != rowCol {
		t.Fatalf("expected the header at column %d like its rows, got %d", rowCol, headerCol)
	}
}
