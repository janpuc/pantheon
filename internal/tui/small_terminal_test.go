package tui

import (
	"strings"
	"testing"
)

// TestStreamShowsTheModelAtTheRightEndOfTheRail checks the rail of a small Stream.
func TestStreamShowsTheModelAtTheRightEndOfTheRail(t *testing.T) {
	m := testModel(t, 80, 12)
	m.status = &StatusPayload{ForegroundModel: "sub/agy/gemini-4-neon"}
	if m.layout().statusH != 0 {
		t.Fatal("expected the Stream to fold its status row under 14 rows")
	}
	rail := stripOSCAndCSI(m.renderRail(80))
	idx := strings.LastIndex(rail, "gemini-4-neon")
	if idx < 0 {
		t.Fatalf("expected the model at the right end of the rail, got:\n%s", rail)
	}
	if tail := rail[idx+len("gemini-4-neon"):]; strings.ContainsAny(tail, "abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("expected the model at the right end of the rail, got:\n%s", rail)
	}
}
