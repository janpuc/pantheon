//go:build e2e

package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/usage"
)

func TestOverlayCoversWholeRowsAndCockpitStartsAtBorder(t *testing.T) {
	m := testModel(t, 160, 48)
	base := strings.TrimSuffix(strings.Repeat("left"+strings.Repeat(" ", 151)+"right\n", 48), "\n")
	modal, _ := m.renderCockpit(160, 44)
	modalRows := strings.Split(ansi.Strip(modal), "\n")
	if !strings.Contains(strings.Join(modalRows[:3], "\n"), "Quotas") {
		t.Errorf("the title is missing near the top: %q", modalRows[:3])
	}
	view := strings.Split(ansi.Strip(compositeOverlayIn(base, modal, 160, 48, 2, 46, m.theme)), "\n")
	for _, line := range view {
		if strings.ContainsAny(line, "│┌└") && (strings.Contains(line, "left") || strings.Contains(line, "right")) {
			t.Errorf("base content protrudes from overlay: %q", line)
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
