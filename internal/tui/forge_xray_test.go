package tui

import (
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

// TestForgeXRayRendersTheExitAndTheLengthOfACall checks the right hand column of an
// X-Ray row.
func TestForgeXRayRendersTheExitAndTheLengthOfACall(t *testing.T) {
	m := testModel(t, 120, 36)
	m.activeTab = TabForge
	ch := testForgeChanges()[0]
	m.forgeXRayChangeID = ch.ID
	m.forgeXRayEvents = []brain.ForgeXRayEvent{
		{ID: "e1", ChangeID: ch.ID, Source: "worker", Kind: "exec", Binary: "pytest", Target: "tests", Detail: "exit=0 11196ms", CreatedAt: testClock},
	}
	rows := m.renderForgeXRay(ch, 120)
	plain := stripOSCAndCSI(strings.Join(rows, "\n"))
	if !strings.Contains(plain, "exit 0  11s") {
		t.Fatalf("expected the exit code and the length of the call, got:\n%s", plain)
	}
	if strings.Contains(plain, "11196ms") {
		t.Fatalf("expected no raw duration in the row, got:\n%s", plain)
	}
}

// TestForgeXRayMarksAFailedCall checks that a call that failed shows in the error style.
func TestForgeXRayMarksAFailedCall(t *testing.T) {
	m := testModel(t, 120, 36)
	m.activeTab = TabForge
	ch := testForgeChanges()[0]
	m.forgeXRayChangeID = ch.ID
	m.forgeXRayEvents = []brain.ForgeXRayEvent{
		{ID: "e1", ChangeID: ch.ID, Source: "worker", Kind: "exec", Binary: "pytest", Target: "tests", Detail: "exit=1 11196ms", CreatedAt: testClock},
	}
	rows := m.renderForgeXRay(ch, 120)
	plain := stripOSCAndCSI(strings.Join(rows, "\n"))
	if !strings.Contains(plain, "exit 1  11s") {
		t.Fatalf("expected the exit code of the failed call, got:\n%s", plain)
	}
	if !strings.Contains(strings.Join(rows, "\n"), m.theme.BadgeErr.Render("exit 1  11s")) {
		t.Fatalf("expected the failed call in the error style, got:\n%s", plain)
	}
}

// TestForgeXRayResultReadsTheSensorDetail checks the detail of a sensor record.
func TestForgeXRayResultReadsTheSensorDetail(t *testing.T) {
	text, failed := forgeXRayResult("pytest exit=0 duration_ms=11196")
	if text != "exit 0  11s" || failed {
		t.Fatalf("expected the exit code and the length, got %q failed=%v", text, failed)
	}
	text, failed = forgeXRayResult("pytest exit=2 duration_ms=900")
	if text != "exit 2  0.9s" || !failed {
		t.Fatalf("expected the failed call, got %q failed=%v", text, failed)
	}
	text, failed = forgeXRayResult("permission denied")
	if text != "permission denied" || failed {
		t.Fatalf("expected the plain detail, got %q failed=%v", text, failed)
	}
	if _, failed := forgeXRayResult("exit=0 11196ms"); failed {
		t.Fatal("expected a call that succeeded not to fail")
	}
}
