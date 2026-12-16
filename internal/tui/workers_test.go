package tui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
)

func TestLiveWorkerStripClickAndInspectorOverlay(t *testing.T) {
	var steerCalls int32
	var cancelCalls int32
	var lastSteerMsg string
	var lastSteerImmediate bool

	now := time.Date(2026, 12, 15, 19, 10, 0, 0, time.UTC)
	runs := []brain.Run{
		{
			ID:           "run-active-1",
			ProjectID:    "todo-go",
			Status:       "running",
			Role:         "code",
			Model:        "sub/agy/gemini-4-neon",
			WorkerDriver: "k8s-job",
			Steps:        3,
			StartedAt:    now.Add(-24 * time.Second),
		},
		{
			ID:           "run-done-2",
			ProjectID:    "payments-api",
			Status:       "succeeded",
			Role:         "code",
			Model:        "sub/codex/gpt-6.3-astra",
			WorkerDriver: "k8s-job",
			Steps:        5,
			StartedAt:    now.Add(-5 * time.Minute),
			Verdict: &brain.RunVerdict{
				Success:    true,
				Summary:    "All unit tests green",
				ArtifactID: "artifact://art-todo-zip",
				OutputArtifacts: []brain.Artifact{
					{ID: "artifact://art-todo-zip", Filename: "todo-go-patch.diff", SizeBytes: 42},
				},
			},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/runs":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"runs": runs})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/steps"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"steps": []brain.RunStep{
					{ID: "s1", RunID: "run-active-1", Seq: 1, StepName: "clone_repo", Phase: "sandbox", Status: "done", ElapsedMs: 1200},
					{ID: "s2", RunID: "run-active-1", Seq: 2, StepName: "write_code", Phase: "code", Status: "done", ElapsedMs: 8400, FilesTouched: []string{"main.go", "store.go"}},
					{ID: "s3", RunID: "run-active-1", Seq: 3, StepName: "running tests", Phase: "verify", Status: "running", Summary: "go test -race ./..."},
				},
				"steers": []brain.RunSteer{
					{ID: "st1", RunID: "run-active-1", Message: "keep CLI flags POSIX"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/runs/run-active-1/steer":
			atomic.AddInt32(&steerCalls, 1)
			var body struct {
				Message   string `json:"message"`
				Immediate bool   `json:"immediate"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastSteerMsg = body.Message
			lastSteerImmediate = body.Immediate
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"steer": brain.RunSteer{ID: "st2", RunID: "run-active-1", Message: body.Message}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/runs/run-active-1/cancel":
			atomic.AddInt32(&cancelCalls, 1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "run-active-1", "status": "cancelled"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/artifacts/art-todo-zip/download":
			w.Header().Set("Content-Disposition", `attachment; filename="todo-go-patch.diff"`)
			_, _ = w.Write([]byte("diff --git a/main.go b/main.go\n+ok\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	m := NewModel(NewClient(srv.URL, "test-tok"), "")
	m.nowFn = func() time.Time { return now }
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 118, Height: 34})
	m = updated.(Model)
	m.status = &StatusPayload{
		ActiveRuns: 2,
		RecentRuns: []brain.Run{
			runs[0],
			{ID: "run-active-2", ProjectID: "docs-gen", Status: "queued", StartedAt: now.Add(-5 * time.Second)},
			runs[1],
		},
		ActiveRunSteps: map[string]brain.RunStep{
			"run-active-1": {RunID: "run-active-1", Seq: 3, StepName: "running tests", Status: "running"},
		},
	}

	// 1. Live Cluster Worker Strip renders above composer hairline with zero middle dots.
	dockStr, hit := m.streamBottomDockLayout(118)
	plainDock := stripOSCAndCSI(dockStr)
	if hit.workerLine < 0 {
		t.Fatalf("expected hit.workerLine >= 0 when active runs exist")
	}
	for _, want := range []string{"Worker", "todo-go", "step 3", "running tests", "24s", "2 active │ click or /workers"} {
		if !strings.Contains(plainDock, want) {
			t.Fatalf("expected Live Worker Strip to contain %q, got:\n%s", want, plainDock)
		}
	}
	if strings.Contains(plainDock, "·") {
		t.Fatalf("forbidden middle dot found in Live Worker Strip:\n%s", plainDock)
	}

	// Top bar includes clickable "2 active" pill.
	_, rightBar, zones := m.topBarLayout(118)
	if !strings.Contains(stripOSCAndCSI(rightBar), "2 active") {
		t.Fatalf("expected top bar to show '2 active' pill, got %q", stripOSCAndCSI(rightBar))
	}
	foundWorkersZone := false
	for _, z := range zones {
		if z.ID == "util:workers" {
			foundWorkersZone = true
		}
	}
	if !foundWorkersZone {
		t.Fatalf("expected util:workers clickable HitZone in top bar")
	}

	// 2. Clicking the Live Cluster Worker Strip opens the Worker Inspector directly on run-active-1.
	topY := m.bodyTopY()
	footerH := lipglossHeight(m.renderPiFooter(118))
	bodyH := 34 - topY - footerH
	vpHeight := max(3, bodyH-lipglossHeight(dockStr))
	clickY := topY + vpHeight + hit.workerLine
	updated, openCmd := m.handleStreamClick(10, clickY, topY)
	m = updated.(Model)
	if !m.workers.Open {
		t.Fatalf("expected clicking Live Worker Strip to open Worker Inspector overlay")
	}
	if m.workers.SelectedRunID != "run-active-1" {
		t.Fatalf("expected Worker Inspector focused on run-active-1, got %q", m.workers.SelectedRunID)
	}
	if openCmd == nil {
		t.Fatalf("expected openWorkersOverlay to dispatch run/step fetch cmds")
	}

	// Load runs + steps cleanly into overlay.
	m.mergeWorkerRuns(runs)
	updated, _ = m.Update(workerDetailLoadedMsg{
		runID: "run-active-1",
		steps: []brain.RunStep{
			{Seq: 1, StepName: "clone_repo", Phase: "sandbox", Status: "done", ElapsedMs: 1200},
			{Seq: 2, StepName: "write_code", Phase: "code", Status: "done", ElapsedMs: 8400, FilesTouched: []string{"main.go"}},
			{Seq: 3, StepName: "running tests", Phase: "verify", Status: "running", Summary: "go test -race ./..."},
		},
		steers: []brain.RunSteer{{ID: "st1", Message: "keep CLI flags POSIX"}},
	})
	m = updated.(Model)

	overlayView := stripOSCAndCSI(m.View())
	for _, want := range []string{"Cluster Workers", "todo-go", "payments-api", "Step Rail", "clone repo", "write code", "running tests", "Queued steer:", "keep CLI flags POSIX", "f forge"} {
		if !strings.Contains(overlayView, want) {
			t.Fatalf("expected Worker Inspector overlay to render %q, got:\n%s", want, overlayView)
		}
	}
	if strings.Contains(overlayView, "i inbox") {
		t.Fatalf("Worker Inspector footer must replace 'i inbox' with 'f forge', got:\n%s", overlayView)
	}

	// 3. Inline steer ('s' + text + Enter) dispatches POST /api/v1/runs/{id}/steer (queued).
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	m = updated.(Model)
	if !m.workers.SteerMode || m.workers.SteerImmediate {
		t.Fatalf("expected 's' to enter queued Steer mode")
	}
	for _, r := range "add table tests" {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(Model)
	}
	updated, steerCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if steerCmd == nil {
		t.Fatalf("expected Enter in Steer mode to return steer tea.Cmd")
	}
	resMsg := steerCmd()
	if act, ok := resMsg.(workerActionDoneMsg); !ok || act.err != nil {
		t.Fatalf("unexpected steer result: %#v", resMsg)
	}
	if atomic.LoadInt32(&steerCalls) != 1 || lastSteerMsg != "add table tests" || lastSteerImmediate {
		t.Fatalf("expected queued steer API call with 'add table tests', got calls=%d msg=%q imm=%v", steerCalls, lastSteerMsg, lastSteerImmediate)
	}

	// 3b. Immediate steer ('S' + text + Enter) dispatches POST /api/v1/runs/{id}/steer with immediate:true.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'S'}})
	m = updated.(Model)
	if !m.workers.SteerMode || !m.workers.SteerImmediate {
		t.Fatalf("expected 'S' to enter immediate Steer mode")
	}
	for _, r := range "stop and fix race" {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(Model)
	}
	updated, immSteerCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if immSteerCmd == nil {
		t.Fatalf("expected Enter in immediate Steer mode to return steer tea.Cmd")
	}
	if act, ok := immSteerCmd().(workerActionDoneMsg); !ok || act.err != nil {
		t.Fatalf("unexpected immediate steer result: %#v", act)
	}
	if atomic.LoadInt32(&steerCalls) != 2 || lastSteerMsg != "stop and fix race" || !lastSteerImmediate {
		t.Fatalf("expected immediate steer API call, got calls=%d msg=%q imm=%v", steerCalls, lastSteerMsg, lastSteerImmediate)
	}

	// 4. Cancel ('x' -> confirm 'y') dispatches POST /api/v1/runs/{id}/cancel.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m = updated.(Model)
	if !m.workers.CancelConfirm {
		t.Fatalf("expected 'x' to show inline cancel confirmation")
	}
	updated, cancelCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = updated.(Model)
	if cancelCmd == nil {
		t.Fatalf("expected 'y' cancel confirmation to return cancel tea.Cmd")
	}
	if act, ok := cancelCmd().(workerActionDoneMsg); !ok || act.err != nil {
		t.Fatalf("unexpected cancel result: %#v", act)
	}
	if atomic.LoadInt32(&cancelCalls) != 1 {
		t.Fatalf("expected 1 cancel API call, got %d", cancelCalls)
	}

	// 5. Arrow Down switches to run-done-2 and 'd' pulls artifact straight into cwd.
	tmpCwd := t.TempDir()
	origCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpCwd); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origCwd) }()

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.workers.Cursor != 1 || m.workers.SelectedRunID != "run-done-2" {
		t.Fatalf("expected cursor=1 run-done-2 after Down, got cursor=%d id=%q", m.workers.Cursor, m.workers.SelectedRunID)
	}
	updated, pullCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	m = updated.(Model)
	if pullCmd == nil {
		t.Fatalf("expected 'd' on run with artifact to return pull tea.Cmd")
	}
	pulled := pullCmd().(artifactPulledMsg)
	if pulled.err != nil || len(pulled.filenames) != 1 || pulled.filenames[0] != "todo-go-patch.diff" {
		t.Fatalf("unexpected worker artifact pull result: %+v", pulled)
	}
	data, err := os.ReadFile(filepath.Join(tmpCwd, "todo-go-patch.diff"))
	if err != nil || !strings.Contains(string(data), "diff --git") {
		t.Fatalf("expected pulled file in cwd, err=%v data=%q", err, string(data))
	}

	// 6. 'f' closes Worker Inspector and opens Forge cleanly.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	m = updated.(Model)
	if m.workers.Open || m.activeTab != TabForge {
		t.Fatalf("expected 'f' to close Worker Inspector and switch to TabForge, open=%v tab=%v", m.workers.Open, m.activeTab)
	}

	// 7. Reopen and verify Esc closes overlay cleanly.
	m.workers.Open = true
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.workers.Open {
		t.Fatalf("expected Esc to close Worker Inspector overlay")
	}
}

func lipglossHeight(s string) int {
	return strings.Count(s, "\n") + 1
}
