package tui

import (
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

// TestPickerNeverCutsThePoolTextOfAModel checks that the pool of a model is never cut
// and that the note of the active model only shows when the row has room for it.
func TestPickerNeverCutsThePoolTextOfAModel(t *testing.T) {
	m := testModel(t, 110, 32)
	m.spaces = []brain.Project{{ID: "todo"}}
	m.status = &StatusPayload{
		ForegroundModel: "sub/agy/gemini-4-neon",
		Tanks: []EnrichedTank{{
			LogicalModel: "sub/agy/gemini-4-neon", DisplayName: "Gemini 4 Neon", Pool: "Claude Subscription",
			CostTier: "included", Tier: "workhorse", Enabled: true, RemainingPct: 88,
		}},
	}
	m.openOverlay("picker")
	rendered := stripOSCAndCSI(m.renderPicker(110, 30))
	if !strings.Contains(rendered, "Claude Subscription") || !strings.Contains(rendered, "88% left") {
		t.Fatalf("expected the pool of the model in full, got:\n%s", rendered)
	}
	if strings.Contains(rendered, "in use") {
		t.Fatalf("expected no note of the active model in a narrow row, got:\n%s", rendered)
	}
	if !strings.Contains(rendered, "●") {
		t.Fatalf("expected the Picker to mark the active model, got:\n%s", rendered)
	}
}

// TestPickerShowsTheNoteOfTheActiveModelWhenTheRowHasRoom checks that the note of the
// active model appears when the row is wide enough.
func TestPickerShowsTheNoteOfTheActiveModelWhenTheRowHasRoom(t *testing.T) {
	m := testModel(t, 160, 32)
	m.status = &StatusPayload{
		ForegroundModel: "sub/agy/gemini-4-neon",
		Tanks: []EnrichedTank{{
			LogicalModel: "sub/agy/gemini-4-neon", DisplayName: "Gemini 4 Neon", Pool: "Claude",
			CostTier: "included", Enabled: true, RemainingPct: 88,
		}},
	}
	m.openOverlay("picker")
	rendered := stripOSCAndCSI(m.renderPicker(160, 30))
	if !strings.Contains(rendered, "in use") {
		t.Fatalf("expected the note of the active model, got:\n%s", rendered)
	}
	if !strings.Contains(rendered, "●") {
		t.Fatalf("expected the Picker to mark the active model, got:\n%s", rendered)
	}
}
