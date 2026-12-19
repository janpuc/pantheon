package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"time"
)

// forgeServer is a test server that records every request path.
type forgeServer struct {
	*httptest.Server
	mu    sync.Mutex
	paths []string
}

func newForgeServer(t *testing.T) *forgeServer {
	t.Helper()
	fs := &forgeServer{}
	fs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs.mu.Lock()
		fs.paths = append(fs.paths, r.Method+" "+r.URL.Path)
		fs.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{})
	}))
	t.Cleanup(fs.Close)
	return fs
}

func (fs *forgeServer) seen() []string {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return append([]string(nil), fs.paths...)
}

func (fs *forgeServer) sawPath(method, path string) bool {
	for _, p := range fs.seen() {
		if p == method+" "+path {
			return true
		}
	}
	return false
}

// forgeModel builds a model on the Forge surface with the given changes.
func forgeModel(t *testing.T, changes []brain.ForgeChange) Model {
	t.Helper()
	m := testModel(t, 120, 36)
	m.activeTab = TabChanges
	m.forgeChanges = changes
	m.forgeLoadedOnce = true
	return m
}

// TestForgeRowsAreGroupedByNeed checks the groups of the change graph.
func TestForgeRowsAreGroupedByNeed(t *testing.T) {
	m := testModel(t, 120, 36)
	m.applyForgeRows(testForgeRows())
	rows := m.forgeRows()
	var headers []string
	fold := ""
	for _, r := range rows {
		switch r.kind {
		case fgHeader:
			headers = append(headers, r.label)
		case fgFold:
			fold = r.label
		}
	}
	want := []string{"Needs you", "Running", "Landed today"}
	if len(headers) != len(want) {
		t.Fatalf("expected the headers %v, got %v", want, headers)
	}
	for i, h := range want {
		if headers[i] != h {
			t.Fatalf("expected the headers %v, got %v", want, headers)
		}
	}
	if !strings.Contains(fold, "2 abandoned and failed") {
		t.Fatalf("expected the abandoned and failed changes to be folded into one row, got %q", fold)
	}
	for _, r := range rows {
		if r.kind == fgChange && (r.id == "ch-failed" || r.id == "ch-abandoned") {
			t.Fatalf("expected %s to stay folded, got a row", r.id)
		}
	}
}

// TestForgeDotShowsTheFoldedChanges checks that the fold opens with one key.
func TestForgeDotShowsTheFoldedChanges(t *testing.T) {
	m := testModel(t, 120, 36)
	m.activeTab = TabChanges
	m.forgeChanges = testForgeChanges()
	m.forgeSel = "ch-failed"
	next, _ := m.handleKeyMsgCore(keyMsg("."))
	m = next.(Model)
	if !m.forgeShowAbandoned {
		t.Fatal("expected the fold to open on the dot key")
	}
	found := false
	for _, r := range m.forgeRows() {
		if r.kind == fgChange && r.id == "ch-failed" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected the failed change to have a row after the fold opened")
	}
}

// TestForgeLandOnAGateChangeDoesNotLand checks that Land needs a ready change.
func TestForgeLandOnAGateChangeDoesNotLand(t *testing.T) {
	srv := newForgeServer(t)
	gate := testGateChange()
	m := forgeModel(t, []brain.ForgeChange{gate})
	m.client = NewClient(srv.URL, "tok")
	m.forgeSel = gate.ID

	next, _ := m.runForgeAction("forge_land", "L")
	m = next.(Model)
	if !strings.Contains(m.notice, "needs a decision") {
		t.Fatalf("expected the notice to explain why the change can not land, got %q", m.notice)
	}
	if m.forgeActionPending != "" {
		t.Fatalf("expected no land to be started, got %q", m.forgeActionPending)
	}
}

// TestForgeAbandonThenUndoRestoresTheChange checks the abandon and the restore paths.
func TestForgeAbandonThenUndoRestoresTheChange(t *testing.T) {
	srv := newForgeServer(t)
	ch := brain.ForgeChange{ID: "ch-abc", SpaceID: "demo", Title: "A change", Status: brain.ForgeStatusReady, ShortID: "abc"}
	m := forgeModel(t, []brain.ForgeChange{ch})
	m.client = NewClient(srv.URL, "tok")
	m.forgeSel = ch.ID

	next, cmd := m.runForgeAction("forge_abandon", "A")
	m = next.(Model)
	msgs := runCmd(cmd)
	if len(msgs) == 0 {
		t.Fatal("expected the abandon command to run")
	}
	if !srv.sawPath(http.MethodPost, "/api/v1/forge/changes/ch-abc/abandon") {
		t.Fatalf("expected the abandon request, got %v", srv.seen())
	}

	for _, msg := range msgs {
		if done, ok := msg.(forgeActionDoneMsg); ok {
			next, _ = m.handleForgeActionDone(done)
			m = next.(Model)
		}
	}
	if m.undo == nil {
		t.Fatal("expected an undo offer after the abandon")
	}
	if !strings.Contains(m.notice, "u undo") {
		t.Fatalf("expected the notice to offer the undo, got %q", m.notice)
	}

	next, cmd = m.runForgeAction("forge_undo", "u")
	m = next.(Model)
	runCmd(cmd)
	if !srv.sawPath(http.MethodPost, "/api/v1/forge/changes/ch-abc/restore") {
		t.Fatalf("expected the restore request, got %v", srv.seen())
	}
}

// TestForgeCancelPostsTheRunCancel checks that X stops the running change.
func TestForgeCancelPostsTheRunCancel(t *testing.T) {
	srv := newForgeServer(t)
	ch := brain.ForgeChange{ID: "ch-run", SpaceID: "demo", Title: "A change", Status: brain.ForgeStatusForging, RunID: "run-42", ShortID: "run"}
	m := forgeModel(t, []brain.ForgeChange{ch})
	m.client = NewClient(srv.URL, "tok")
	m.forgeSel = ch.ID

	next, cmd := m.runForgeAction("forge_cancel", "X")
	m = next.(Model)
	runCmd(cmd)
	if !srv.sawPath(http.MethodPost, "/api/v1/runs/run-42/cancel") {
		t.Fatalf("expected the cancel request, got %v", srv.seen())
	}
}

// TestForgeLowerCaseCancelOnlyPrintsAHint checks that the guarded keys need Shift.
func TestForgeLowerCaseCancelOnlyPrintsAHint(t *testing.T) {
	srv := newForgeServer(t)
	ch := brain.ForgeChange{ID: "ch-run", SpaceID: "demo", Title: "A change", Status: brain.ForgeStatusForging, RunID: "run-42", ShortID: "run"}
	m := forgeModel(t, []brain.ForgeChange{ch})
	m.client = NewClient(srv.URL, "tok")
	m.forgeSel = ch.ID

	next, _ := m.handleKeyMsgCore(runeKey('x'))
	m = next.(Model)
	for _, p := range srv.seen() {
		if strings.HasSuffix(p, "/cancel") {
			t.Fatalf("expected no cancel request from the lower case key, got %s", p)
		}
	}
	if !strings.Contains(m.notice, "Shift") {
		t.Fatalf("expected a hint that the key needs Shift, got %q", m.notice)
	}
}

// TestForgeDecisionCardRendersTheQuestionCausesAndAnswers checks the card of a gate.
func TestForgeDecisionCardRendersTheQuestionCausesAndAnswers(t *testing.T) {
	gate := testGateChange()
	m := forgeModel(t, []brain.ForgeChange{gate})
	m.forgeSel = gate.ID
	rendered, _ := RenderForgeView(m.theme, &m, 120, 30)
	out := ansi.Strip(rendered)
	for _, want := range []string{
		"Should the change land on main?",
		"claude",
		"the diff touches the router",
		"gpt",
		"the tests fail",
		"Approve",
		"Retry",
		"Decline, keep parked",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected the decision card to carry %q, got:\n%s", want, out)
		}
	}
}

// TestForgeGateHintRowNeverOffersLand checks the hint row of a change that needs a decision.
func TestForgeGateHintRowNeverOffersLand(t *testing.T) {
	gate := testGateChange()
	m := forgeModel(t, []brain.ForgeChange{gate})
	m.forgeSel = gate.ID
	m.refreshViewportContent()
	lines := strippedLines(m)
	hint := lines[len(lines)-1]
	if strings.Contains(strings.ToLower(hint), "land") {
		t.Fatalf("expected no Land in the hint row of a gate change, got %q", hint)
	}
	if !strings.Contains(hint, "Approve") {
		t.Fatalf("expected the Approve hint on a gate change, got %q", hint)
	}
}

// TestForgeDefaultTabPerState checks the tab a change opens on.
func TestForgeDefaultTabPerState(t *testing.T) {
	cases := []struct {
		status brain.ForgeChangeStatus
		want   forgeInspectorTab
	}{
		{brain.ForgeStatusForging, forgeTabSteps},
		{brain.ForgeStatusFailed, forgeTabSteps},
		{brain.ForgeStatusAbandoned, forgeTabSteps},
		{brain.ForgeStatusGate, forgeTabSteps},
		{brain.ForgeStatusReady, forgeTabDiff},
		{brain.ForgeStatusLanded, forgeTabDiff},
	}
	for _, tc := range cases {
		ch := brain.ForgeChange{ID: "ch-x", Status: tc.status, RunID: "run-1"}
		m := forgeModel(t, []brain.ForgeChange{ch})
		m.forgeSel = ch.ID
		if got := m.effectiveForgeTab(ch); got != tc.want {
			t.Fatalf("status %s: expected tab %d, got %d", tc.status, tc.want, got)
		}
	}
}

// TestForgeUnifiedDiffShowsSignsFileBandsAndClipsLongLines checks the diff renderer.
func TestForgeUnifiedDiffShowsSignsFileBandsAndClipsLongLines(t *testing.T) {
	diff := "diff --git a/one.go b/one.go\n" +
		"index 111..222 100644\n" +
		"--- a/one.go\n" +
		"+++ b/one.go\n" +
		"@@ -1,2 +1,2 @@\n" +
		"-old line\n" +
		"+new line\n" +
		" keep\n" +
		"diff --git a/two.go b/two.go\n" +
		"new file mode 100644\n" +
		"--- /dev/null\n" +
		"+++ b/two.go\n" +
		"@@ -0,0 +1,1 @@\n" +
		"+added\n" +
		"+a very long line that has to be clipped because it does not fit in the pane at all\n"
	ch := brain.ForgeChange{ID: "ch-diff", Status: brain.ForgeStatusReady, DiffText: diff}
	m := forgeModel(t, []brain.ForgeChange{ch})
	lines, _ := m.renderForgeDiff(ch, 80)
	out := ansi.Strip(strings.Join(lines, "\n"))
	if !strings.Contains(out, "new line") || !strings.Contains(out, "old line") || !strings.Contains(out, "added") {
		t.Fatalf("expected the diff to show the changed lines, got:\n%s", out)
	}
	if !diffHasSignedLine(lines, "+", "new line") || !diffHasSignedLine(lines, "-", "old line") {
		t.Fatalf("expected the diff to show the signs of the changed lines, got:\n%s", out)
	}
	band := regexp.MustCompile(`^\s\w+\.go\s{3}\+\d+ -\d+`)
	bands := 0
	for _, ln := range lines {
		if band.MatchString(ansi.Strip(ln)) {
			bands++
		}
	}
	if bands != 2 {
		t.Fatalf("expected one file band per file, got %d bands in:\n%s", bands, out)
	}
	if !strings.Contains(out, "→") {
		t.Fatalf("expected a long line to be clipped with the clip marker, got:\n%s", out)
	}
}

func TestForgeHeaderlessDiffFileJumps(t *testing.T) {
	ch := brain.ForgeChange{ID: "diff", Status: brain.ForgeStatusLanded, DiffText: "--- /dev/null\n+++ b/go.mod\n@@ -1,0 +1,2 @@\n+module sample\n+go 1.24\n" +
		"--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n--- old text\n+++ new text\n" +
		"--- /dev/null\n+++ b/main_test.go\n@@ -1,0 +1 @@\n+package sample"}
	m := forgeModel(t, []brain.ForgeChange{ch})
	m.forgeSel = ch.ID
	lines, _, offsets := m.renderForgeDiffLines(ch, 80)
	headings := []string{"go.mod   +2 -0   new file", "main.go   +1 -1", "main_test.go   +1 -0   new file"}
	if len(offsets) != len(headings) {
		t.Fatalf("expected three file headings, got %v in %s", offsets, ansi.Strip(strings.Join(lines, "\n")))
	}
	for i, want := range headings {
		if got := strings.TrimSpace(ansi.Strip(lines[offsets[i]])); got != want {
			t.Errorf("heading %d: got %q, want %q", i, got, want)
		}
	}
	for _, key := range "][" {
		updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{key}})
		m = updated.(Model)
		want := offsets[pick(key == ']', 1, 0)]
		if m.forgeScroll != want {
			t.Errorf("%c scrolled to %d, want heading at %d", key, m.forgeScroll, want)
		}
	}
}

func TestForgeStepsUseRunSequenceAndHumanFailures(t *testing.T) {
	ch := brain.ForgeChange{ID: "failed", RunID: "run", Status: brain.ForgeStatusFailed, StatusReason: "Verification stopped.", Summary: "Approve escalation?"}
	m := forgeModel(t, []brain.ForgeChange{ch})
	m.forgeRunStepsID = ch.RunID
	m.forgeStepPlan = []PlannedStep{{Phase: "sandbox", Name: "Sandbox"}, {Phase: "verify", Name: "Verify"}}
	m.forgeRunSteps = []brain.RunStep{
		{Phase: "sandbox", Seq: 2, Status: "done"},
		{Phase: "verify", Seq: 5, Status: "failed"},
		{Phase: "verify", Seq: 7, Status: "failed", StderrTail: `{"Action":"fail","Test":"TestWidget"}`},
	}
	view := ansi.Strip(strings.Join(m.renderForgeInspector(&ch, 100, 25, &forgeViewMeta{}, 0, 0), "\n"))
	for _, want := range []string{"✓ 2  Sandbox", "✕ 5  Verify", "TestWidget failed", "Verification stopped."} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q in %s", want, view)
		}
	}
	if strings.Contains(view, `{"Action"`) || strings.Contains(view, "Approve escalation?") {
		t.Errorf("unexpected failure details in %s", view)
	}
	ch.Status, ch.StatusReason = brain.ForgeStatusAbandoned, ""
	view = ansi.Strip(strings.Join(m.renderForgeInspector(&ch, 100, 25, &forgeViewMeta{}, 0, 0), "\n"))
	if strings.Contains(view, "Approve escalation?") || !strings.Contains(view, "No status reason was recorded.") {
		t.Errorf("unexpected abandoned details in %s", view)
	}
}

func TestForgeEmptyFilterClearsInspector(t *testing.T) {
	m := forgeModel(t, []brain.ForgeChange{{ID: "ch-ready", Status: brain.ForgeStatusReady, Title: "Existing change"}})
	m.forgeSel = "ch-ready"
	m.forgePrompt = forgePrompt{kind: "filter", input: "not present"}
	next, _ := m.submitForgePrompt()
	m = next.(Model)
	if m.selectedForgeChange() != nil {
		t.Error("an invisible change is still actionable")
	}
	view := ansi.Strip(m.View())
	for _, want := range []string{"Filter: not present", "Nothing matches not present"} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q in %s", want, view)
		}
	}
	if strings.Contains(view, "◇ Ready") {
		t.Error("old inspector is still present")
	}
}

func TestNarrowForgeDrillDownHasOneTitleAndBackHint(t *testing.T) {
	ch := brain.ForgeChange{ID: "test-slug", Title: "Create a small module named sample with a full test suite", Status: brain.ForgeStatusLanded, Additions: 30, Files: map[string]string{"a.go": "package a"}}
	m := forgeModel(t, []brain.ForgeChange{ch})
	m.width, m.height = 50, 15
	m.forgeSel, m.forgeZoomed = ch.ID, true
	m.forgeMeta = map[string]forgeRowMeta{ch.ID: {Model: "a model name long enough to compete", Tier: "workhorse", FileCount: 123}}
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "Esc back") || !strings.Contains(view, "→") || strings.Contains(view, "\n               with") || strings.Contains(view, "123 fi") && !strings.Contains(view, "123 files") {
		t.Errorf("unexpected narrow inspector: %s", view)
	}
}

func TestForgeWheelScrollsPaneWithoutSelecting(t *testing.T) {
	var changes []brain.ForgeChange
	for i := range 60 {
		changes = append(changes, brain.ForgeChange{ID: fmt.Sprintf("change-%02d", i), Status: brain.ForgeStatusLanded,
			Title: fmt.Sprintf("Change number %02d", i), Files: map[string]string{"sample.go": strings.Repeat("sample\n", 80)}})
	}
	m := forgeModel(t, changes)
	m.forgeSel = changes[0].ID
	w, h := m.dims()
	before := m.View()
	_, beforeMeta := RenderForgeView(m.theme, &m, w, m.layout().bodyH)
	for _, x := range []int{15, 70} {
		next, _ := m.handleWheelScroll(tea.MouseMsg{X: x, Y: 7}, 1, w, h)
		m = next.(Model)
		if m.forgeSel != changes[0].ID {
			t.Fatalf("wheel selected %s", m.forgeSel)
		}
		if x == 15 {
			if m.View() == before || m.forgeScroll != 0 {
				t.Error("graph wheel did not scroll just the graph")
			}
		} else if m.forgeScroll != min(3, beforeMeta.maxScroll) {
			t.Errorf("inspector wheel scrolled %d", m.forgeScroll)
		}
	}
}

func TestStackedForgeReservesCounterAndDescribesFoldState(t *testing.T) {
	var changes []brain.ForgeChange
	for i := range 3 {
		changes = append(changes, brain.ForgeChange{ID: fmt.Sprintf("change-%02d", i), Status: brain.ForgeStatusLanded,
			SpaceID: fmt.Sprintf("sample-space-%d", i), Number: 1, Title: strings.Repeat("sample title words ", 8)})
	}
	m := forgeModel(t, changes)
	m.width, m.height, m.forgeSel = 80, 24, changes[0].ID
	view := ansi.Strip(strings.Join(m.renderForgeGraph(m.forgeRows(), 80, 1, 1, &forgeViewMeta{}, 0), "\n"))
	if !regexp.MustCompile(`→ {2,}\+2 more, Tab shows all $`).MatchString(view) {
		t.Errorf("counter is not separated from the clipped title: %q", view)
	}
	m.forgeSel = "fold"
	for _, open := range []bool{false, true} {
		m.forgeShowAbandoned = open
		view = ansi.Strip(strings.Join(m.renderForgeInspector(nil, 80, 20, &forgeViewMeta{}, 0, 0), "\n"))
		if !strings.Contains(view, pick(open, "are visible", "are folded")) {
			t.Errorf("open=%v: stale fold description %q", open, view)
		}
	}
}

// diffHasSignedLine reports whether a rendered diff line carries the sign and the text.
func diffHasSignedLine(lines []string, sign, text string) bool {
	for _, ln := range lines {
		plain := ansi.Strip(ln)
		if strings.Contains(plain, sign) && strings.Contains(plain, text) {
			return true
		}
	}
	return false
}

// TestForgeApplyRowsKeepsTheSelection checks the list update path.
func TestForgeApplyRowsKeepsTheSelection(t *testing.T) {
	m := testModel(t, 120, 36)
	m.forgeSel = "ch-ready"
	m.applyForgeRows(testForgeRows())
	if m.forgeSel != "ch-ready" {
		t.Fatalf("expected the selection to stay on the same change, got %q", m.forgeSel)
	}
	if len(m.forgeChanges) != len(testForgeChanges()) {
		t.Fatalf("expected %d changes, got %d", len(testForgeChanges()), len(m.forgeChanges))
	}
	if m.forgeMeta["ch-ready"].StepTotal != 4 {
		t.Fatalf("expected the row meta to be stored, got %+v", m.forgeMeta["ch-ready"])
	}
}

// TestForgeKeysReachTheSurface checks that the Forge handles its own keys.
func TestForgeKeysReachTheSurface(t *testing.T) {
	m := testModel(t, 120, 36)
	m.activeTab = TabChanges
	m.forgeChanges = testForgeChanges()
	m.forgeSel = "ch-gate"
	next, _ := m.handleKeyMsgCore(runeKey('j'))
	m = next.(Model)
	if m.forgeSel == "ch-gate" {
		t.Fatal("expected the j key to move the selection")
	}
}

// TestForgeLandOnAReadyChangePostsTheLandPath checks the landing of a ready change.
func TestForgeLandOnAReadyChangePostsTheLandPath(t *testing.T) {
	srv := newForgeServer(t)
	ch := brain.ForgeChange{ID: "ch-ready", SpaceID: "demo", Title: "A change", Status: brain.ForgeStatusReady, ShortID: "ead"}
	m := forgeModel(t, []brain.ForgeChange{ch})
	m.client = NewClient(srv.URL, "tok")
	m.forgeSel = ch.ID

	next, cmd := m.runForgeAction("forge_land", "L")
	m = next.(Model)
	if m.forgeActionPending == "" {
		t.Fatal("expected the land to be announced")
	}
	runCmd(cmd)
	if !srv.sawPath(http.MethodPost, "/api/v1/forge/changes/ch-ready/land") {
		t.Fatalf("expected the land request, got %v", srv.seen())
	}
}

// TestForgeFreezeResumeAndForkChecks the freeze, resume and fork paths of a change.
func TestForgeFreezeResumeAndFork(t *testing.T) {
	srv := newForgeServer(t)
	ch := brain.ForgeChange{ID: "ch-frozen", SpaceID: "demo", Title: "A change", Status: brain.ForgeStatusFrozen, RunID: "run-1", ShortID: "frz"}
	m := forgeModel(t, []brain.ForgeChange{ch})
	m.client = NewClient(srv.URL, "tok")
	m.forgeSel = ch.ID

	// A frozen change resumes with the freeze key.
	next, cmd := m.runForgeAction("forge_freeze", "z")
	m = next.(Model)
	runCmd(cmd)
	if !srv.sawPath(http.MethodPost, "/api/v1/forge/changes/ch-frozen/resume") {
		t.Fatalf("expected the resume request, got %v", srv.seen())
	}

	// The fork opens the inline prompt with the current step.
	next, _ = m.runForgeAction("forge_fork", "f")
	m = next.(Model)
	if m.forgePrompt.kind != "fork" {
		t.Fatalf("expected the fork prompt to open, got %q", m.forgePrompt.kind)
	}
	if m.forgePrompt.stepNum < 0 {
		t.Fatalf("expected the fork prompt to carry a step, got %d", m.forgePrompt.stepNum)
	}
}

// TestForgeChangeGraphShowsEveryChangeAndTheInspectorTabs checks the graph of the Forge.
func TestForgeChangeGraphShowsEveryChangeAndTheInspectorTabs(t *testing.T) {
	m := testModel(t, 120, 34)
	m.activeTab = TabChanges
	m.forgeLoadedOnce = true

	empty := ansi.Strip(m.View())
	if !strings.Contains(empty, "No changes yet") {
		t.Fatalf("expected the empty Forge to say so, got:\n%s", empty)
	}

	m.forgeChanges = testForgeChanges()
	m.applyForgeRows(testForgeRows())
	m.forgeSel = "ch-ready"
	wide := ansi.Strip(m.View())
	for _, want := range []string{"Needs you", "Running", "Landed", "Add the router guard", "Diff", "Steps", "X-Ray"} {
		if !strings.Contains(wide, want) {
			t.Fatalf("expected the Forge to show %q, got:\n%s", want, wide)
		}
	}
	if len(strings.Split(m.View(), "\n")) != 34 {
		t.Fatalf("expected exact height 34 in the wide Forge view, got %d", len(strings.Split(m.View(), "\n")))
	}

	// The narrow layout keeps the exact terminal height and still names the change.
	m.width, m.height = 80, 26
	m.resizeLayout()
	narrow := ansi.Strip(m.View())
	if len(strings.Split(m.View(), "\n")) != 26 {
		t.Fatalf("expected exact height 26 in the narrow Forge view, got %d", len(strings.Split(m.View(), "\n")))
	}
	if !strings.Contains(narrow, "Land the new sensor") {
		t.Fatalf("expected the narrow Forge view to name the change, got:\n%s", narrow)
	}
}

// TestForgeViewNeverOverflowsItsPane checks that the Forge stays inside the terminal.
func TestForgeViewNeverOverflowsItsPane(t *testing.T) {
	m := testModel(t, 96, 30)
	m.activeTab = TabChanges
	m.forgeChanges = testForgeChanges()
	m.applyForgeRows(testForgeRows())
	m.forgeSel = "ch-gate"
	for _, line := range viewLines(m) {
		if w := ansi.StringWidth(line); w > 96 {
			t.Fatalf("expected every Forge line to fit 96 cells, got %d", w)
		}
	}
}

// TestSanctuaryReflectsLiveForgeState checks that the idle screens follow the Forge.
func TestSanctuaryReflectsLiveForgeState(t *testing.T) {
	m := testModel(t, 120, 34)
	m.items = nil
	m.forgeLoadedOnce = true

	updated, _ := m.Update(forgeChangesMsg{rows: []ForgeRow{
		{ForgeChange: brain.ForgeChange{ID: "c1", SpaceID: "pantheon", Title: "Build Forge Graph", Status: brain.ForgeStatusForging}},
		{ForgeChange: brain.ForgeChange{ID: "c2", SpaceID: "pantheon", Title: "Pending gate", Status: brain.ForgeStatusReady}},
	}})
	m = updated.(Model)
	stream := ansi.Strip(m.View())
	if !strings.Contains(stream, "Running: Build Forge Graph") {
		t.Fatalf("expected the empty Stream canvas to name the running change, got:\n%s", stream)
	}

	m.sanctuaryActive = true
	sanc := ansi.Strip(m.View())
	if !strings.Contains(sanc, "change running") {
		t.Fatalf("expected the sanctuary to report the running change, got:\n%s", sanc)
	}
	m.sanctuaryActive = false

	updated, _ = m.Update(forgeChangesMsg{rows: []ForgeRow{
		{ForgeChange: brain.ForgeChange{ID: "c2", SpaceID: "pantheon", Title: "Pending gate", Status: brain.ForgeStatusReady}},
	}})
	m = updated.(Model)
	ready := ansi.Strip(m.View())
	if !strings.Contains(ready, "1 change waits for you") {
		t.Fatalf("expected one ready change to be reported, got:\n%s", ready)
	}

	updated, _ = m.Update(forgeChangesMsg{rows: []ForgeRow{
		{ForgeChange: brain.ForgeChange{ID: "c2", SpaceID: "pantheon", Title: "Gate review", Status: brain.ForgeStatusGate}},
		{ForgeChange: brain.ForgeChange{ID: "c3", SpaceID: "api", Title: "Ready fix", Status: brain.ForgeStatusReady}},
	}})
	m = updated.(Model)
	two := ansi.Strip(m.View())
	if !strings.Contains(two, "2 changes wait for you") {
		t.Fatalf("expected two changes to be reported, got:\n%s", two)
	}
}

// TestForgeEmptyViewKeepsAnimating checks that the empty Forge keeps its tick.
func TestForgeEmptyViewKeepsAnimating(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)
	m.activeTab = TabChanges
	_, tickCmd := m.Update(tickMsg{gen: m.tickGen, at: time.Now()})
	if tickCmd == nil {
		t.Fatal("expected the empty Forge view to keep the animation tick alive")
	}
}

// TestAccurateOutputTokPerSecHelper checks the token rate helpers.
func TestAccurateOutputTokPerSecHelper(t *testing.T) {
	if got := SanitizeTokPerSec(2206.5); got != 0 {
		t.Fatalf("expected 2206.5 t/s to be rejected, got %v", got)
	}
	if got := SanitizeTokPerSec(-5); got != 0 {
		t.Fatalf("expected a negative rate to be rejected, got %v", got)
	}
	if got := ComputeTurnTokPerSec(0, 12000, 10000, 1000, 200, 2206.5); got != 0 {
		t.Fatalf("expected 0 output tokens to yield 0 t/s, got %v", got)
	}
	if got := ComputeOutputTokPerSec(10, 40, 0); got != 0 {
		t.Fatalf("expected a short generation window to yield 0 t/s, got %v", got)
	}
	if got := ComputeOutputTokPerSec(500, 200, 0); got != 0 {
		t.Fatalf("expected a 2500 t/s spike to yield 0 t/s, got %v", got)
	}
	got := ComputeOutputTokPerSec(120, 2000, 500)
	if got < 79.9 || got > 80.1 {
		t.Fatalf("expected 120 tok in 1.5s to be 80.0 t/s, got %v", got)
	}
}

func TestForgeFailureLinesPrefersSensorDigestHeadings(t *testing.T) {
	digest := "2 of 9 tests failed, 1 did not finish.\nFailed: TestA, TestB (did not finish)\nFAIL fx/a TestA\n  a_test.go:6: want 3 got 4\n  FAIL retry 2\n  --- FAIL: TestA (0.00s)\nDID NOT FINISH fx/b TestB\n  panic: test timed out after 3s\n  goroutine 1 [chan receive]:\nStderr:\nexit status 1"
	got := forgeFailureLines(digest, 3)
	want := []string{"fx/a TestA failed", "fx/b TestB did not finish"}
	if !slices.Equal(got, want) {
		t.Fatalf("forgeFailureLines = %q, want %q", got, want)
	}
}
