package tui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

// TestForgeXRayRendersTheExitAndTheLengthOfACall checks the right hand column of an
// X-Ray row.
func TestForgeXRayLoadsLiveEnvelopeAndOffersRetry(t *testing.T) {
	fail := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/forge/changes/change/xray" || fail {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"events":[{"kind":"file","target":"main.go","created_at":"2026-01-01T12:00:00Z"}],"summary":{"landlock":"on","observed_by":"worker"}}`)
	}))
	defer srv.Close()
	ch := brain.ForgeChange{ID: "change", Status: brain.ForgeStatusLanded}
	m := forgeModel(t, []brain.ForgeChange{ch})
	m.client = NewClient(srv.URL, "")
	m.forgeSel, m.forgeXRayChangeID = ch.ID, ch.ID
	loaded, _ := m.Update(m.cmdFetchForgeXRay(ch.ID)())
	m = loaded.(Model)
	errView := strings.Join(m.renderForgeXRay(ch, 60), "\n")
	if !strings.Contains(errView, "Press 3 to retry") || strings.Contains(errView, "0 events") {
		t.Errorf("unexpected failure state: %s", errView)
	}
	fail = false
	loaded, _ = m.Update(m.cmdFetchForgeXRay(ch.ID)())
	m = loaded.(Model)
	view := strings.Join(m.renderForgeXRay(ch, 120), "\n")
	for _, want := range []string{"1 event", "Landlock on", "main.go"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q in %s", want, view)
		}
	}
}

func TestForgeXRayRendersTheExitAndTheLengthOfACall(t *testing.T) {
	m := testModel(t, 120, 36)
	m.activeTab = TabChanges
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
	m.activeTab = TabChanges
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
