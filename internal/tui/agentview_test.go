package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/janpuc/pantheon/internal/brain"
)

func agentViewModel(t *testing.T, w, h int, extraSteps int) Model {
	t.Helper()
	m := testModel(t, w, h)
	m.project = "clock"
	started := testClock.Add(-72 * time.Second)
	parent := V2Agent{Agent: brain.Agent{ID: "run-1", SpaceID: "clock", Name: "fix-preview", Intent: "A one-page web app showing the current time in Kraków, New York and Tokyo", Status: "running", Model: "test/worker-model", StartedAt: started}}
	helper := V2Agent{Agent: brain.Agent{ID: "run-1-h", ParentID: "run-1", SpaceID: "clock", Name: "preview-review", Status: "running", Model: "test/helper-model", StartedAt: testClock.Add(-9 * time.Second)}, LatestStepSummary: "capture localhost:8080"}
	m.agents = []V2Agent{parent, helper}
	m.forgeChanges = []brain.ForgeChange{{ID: "ch-1", RunID: "run-1", SpaceID: "clock", Number: 1, Title: "Go world clock web app", Status: brain.ForgeStatusForging}}
	steps := []brain.RunStep{
		{Seq: 1, Phase: "generate", StepName: "generate", Status: "done", Summary: "The app works on its own server. The preview serves the template as a file.", StartedAt: started.Add(time.Second)},
		{Seq: 2, Phase: "tool", StepName: "write_file", Status: "done", Summary: "write_file main.go", ElapsedMs: 300, StartedAt: started.Add(2 * time.Second)},
		{Seq: 3, Phase: "tool", StepName: "shell", Status: "done", Summary: "shell go test ./...", ElapsedMs: 400, StartedAt: started.Add(3 * time.Second)},
		{Seq: 4, Phase: "tool", StepName: "run_sensors", Status: "failed", Summary: "run_sensors preview shows template text", StderrTail: "preview shows template text instead of city names\n3 of 4 passed", StartedAt: started.Add(4 * time.Second)},
	}
	for i := 0; i < extraSteps; i++ {
		steps = append(steps, brain.RunStep{Seq: 10 + i, Phase: "tool", StepName: "shell", Status: "done", Summary: fmt.Sprintf("shell echo %d", i), ElapsedMs: 100, StartedAt: started.Add(time.Duration(10+i) * time.Second)})
	}
	m.focusedAgentID, m.focusedAgentName = "run-1", "fix-preview"
	m.focusedAgent = &parent
	m.focusedAgentDetail = &V2AgentDetail{Agent: parent, Steps: steps, Previews: []brain.Preview{{ID: "p", AgentID: "run-1", URL: "https://pantheon.example.com/preview/chg-1/", Status: "ready"}}}
	m.agentFresh = true
	m.resizeLayout()
	m.refreshViewportContent()
	return m
}

// The agent view reads like the design: header, request, narration, one line per tool call,
// the failure with its diagnostic, the evidence under it, and the helper as one line.
func TestAgentViewIsAReadOnlyTranscript(t *testing.T) {
	m := agentViewModel(t, 90, 30, 0)
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{"‹ clock #1 · Go world clock web app", "working 1:12", "fix-preview", "worker-model",
		"The app works on its own server", "✓ write  main.go", "✓ run    go test ./...", "× check  preview shows template text",
		"3 of 4 passed", "https://pantheon.example.com/preview/chg-1/", "↳ preview-review · helper-model"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "Message Pantheon") {
		t.Fatalf("the agent view has no composer:\n%s", plain)
	}
	if strings.Contains(plain, "open site") || strings.Contains(plain, "Esc back") {
		t.Fatalf("the agent view carries no key hints:\n%s", plain)
	}
}

// Esc goes back one level. A helper opens nested and Esc returns to the same spot.
func TestHelperOpensNestedAndEscReturnsToTheSameSpot(t *testing.T) {
	m := agentViewModel(t, 90, 30, 40)
	m.viewport.SetYOffset(7)
	before := m.viewport.YOffset
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if m.focusedAgentID != "run-1-h" || len(m.agentStack) != 1 {
		t.Fatalf("expected the helper opened nested, focus=%q stack=%v", m.focusedAgentID, m.agentStack)
	}
	next, _ = m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.focusedAgentID != "run-1" || len(m.agentStack) != 0 {
		t.Fatalf("expected Esc to return to the parent, focus=%q", m.focusedAgentID)
	}
	if m.agentRestoreY != before {
		t.Fatalf("expected the spot %d to be restored, got %d", before, m.agentRestoreY)
	}
	next, _ = m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.focusedAgentID != "" {
		t.Fatalf("expected the second Esc to leave the agent view, got %q", m.focusedAgentID)
	}
}

// Scrolling up pauses following and counts what arrives without moving the view. End follows.
func TestScrollingUpPausesFollowingAndGResumes(t *testing.T) {
	m := agentViewModel(t, 90, 24, 40)
	if !m.viewport.AtBottom() {
		t.Fatal("a fresh view follows the end")
	}
	next, _ := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyPgUp})
	m = next.(Model)
	if m.viewport.AtBottom() {
		t.Fatal("PgUp must pause following")
	}
	off := m.viewport.YOffset
	d := *m.focusedAgentDetail
	d.Steps = append(slicesClone(d.Steps), brain.RunStep{Seq: 99, Phase: "tool", StepName: "shell", Status: "done", Summary: "shell new", StartedAt: testClock}, brain.RunStep{Seq: 100, Phase: "tool", StepName: "shell", Status: "done", Summary: "shell newer", StartedAt: testClock})
	m.focusedAgentDetail = &d
	m.refreshViewportContent()
	if m.viewport.YOffset != off {
		t.Fatalf("new steps must not move a paused view, %d -> %d", off, m.viewport.YOffset)
	}
	if unseen := m.agentStepCount() - m.agentSeen; unseen != 2 {
		t.Fatalf("expected two new steps, got %d", unseen)
	}
	next, _ = m.handleKeyMsgCore(runeKey('G'))
	m = next.(Model)
	if !m.viewport.AtBottom() || strings.Contains(stripOSCAndCSI(m.View()), "new step") {
		t.Fatal("G must follow again and clear the count")
	}
}

// Read only repository tools keep one short word per step line, whether the step names the
// tool directly or the tool leads an agent turn summary.
func TestAgentStepWordsNameReadOnlyRepoTools(t *testing.T) {
	want := map[string]string{"find_files": "find", "spot": "spot", "read_output": "read", "git_diff": "diff", "tools": "tools"}
	for tool, word := range want {
		named := agentStepWord(brain.RunStep{Phase: "tool", StepName: tool, Summary: tool + " query"})
		if named != word {
			t.Fatalf("%s must read %q, got %q", tool, word, named)
		}
		turn := agentStepWord(brain.RunStep{Phase: "tool", StepName: "agent_tools_1_1_1", Summary: tool + " query"})
		if turn != word {
			t.Fatalf("%s in an agent turn must read %q, got %q", tool, word, turn)
		}
	}
}

func slicesClone(s []brain.RunStep) []brain.RunStep { return append([]brain.RunStep(nil), s...) }

// A deploy step is a work step: it appears in the focused transcript with its summary, like
// verify, finish and sandbox.
func TestAgentViewShowsDeployStepsWithTheirSummary(t *testing.T) {
	m := agentViewModel(t, 100, 30, 0)
	m.focusedAgentDetail.Steps = []brain.RunStep{
		{Seq: 1, Phase: "verify", StepName: "verify", Status: "done", Summary: "go test ./... passed", StartedAt: testClock.Add(-6 * time.Second)},
		{Seq: 2, Phase: "deploy", StepName: "spark_to_live", Status: "done", Summary: "Deploying the landed build", StartedAt: testClock.Add(-4 * time.Second)},
		{Seq: 3, Phase: "finish", StepName: "finish", Status: "done", Summary: "Run finished", StartedAt: testClock.Add(-2 * time.Second)},
	}
	doc := stripOSCAndCSI(m.focusedAgentDocument(100))
	for _, want := range []string{"Deploying the landed build", "go test ./... passed", "Run finished"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("expected %q in the agent document:\n%s", want, doc)
		}
	}
	if w := agentStepWord(brain.RunStep{Phase: "deploy", StepName: "spark_to_live"}); w != "deploy" {
		t.Fatalf("a deploy step must read %q, got %q", "deploy", w)
	}
}

// The failing sensor verdict is the first non-empty line of the output, so fences and blank
// lines before it are ignored and a later mention of the phrase never counts.
func TestStepSensorFailedReadsTheFirstNonEmptyLine(t *testing.T) {
	step := func(stdout string) brain.RunStep {
		return brain.RunStep{Phase: "tool", StepName: "run_sensors", Status: "done", StdoutTail: stdout}
	}
	failed := []string{
		"All sensors passed: false\ngo-test: failed (exit 1)",
		"\n\n   All sensors passed: false  \ngo-test: failed (exit 1)",
		"<<UNTRUSTED_OUTPUT nonce=abc>>\n\nAll sensors passed: false\ngo-test: failed (exit 1)\n<<END_UNTRUSTED_OUTPUT nonce=abc>>",
	}
	for _, out := range failed {
		if !stepSensorFailed(step(out)) {
			t.Fatalf("expected a failed sensor verdict for %q", out)
		}
	}
	passed := []string{
		"All sensors passed: true\nall good",
		"go-fmt: passed (exit 0)\nAll sensors passed: false",
		"All sensors passed: false and more text after it",
		"",
	}
	for _, out := range passed {
		if stepSensorFailed(step(out)) {
			t.Fatalf("expected no failed sensor verdict for %q", out)
		}
	}
	other := step("All sensors passed: false")
	other.StepName, other.Summary = "shell", "shell make"
	if stepSensorFailed(other) {
		t.Fatal("only a sensor run step reports a sensor verdict")
	}
}

// Typing in the agent view does nothing, and 60 columns still reads.
func TestAgentViewTakesNoTypingAndFitsNarrow(t *testing.T) {
	m := agentViewModel(t, 60, 24, 0)
	next, cmd := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	m = next.(Model)
	if cmd != nil || m.composer.Value() != "" {
		t.Fatal("typing must do nothing in the agent view")
	}
	assertFrameFits(t, m, 60, 24)
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{"‹ clock #1 · fix-preview", "× check", "↳ preview-review"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q at 60 columns:\n%s", want, plain)
		}
	}
}

// Long preview URLs wrap without clipping so terminals without OSC 8 keep every character,
// and open questions plus local access marks stay visible in the agent view.
func TestAgentViewWrapsLongURLAndShowsQuestionsAndLocalMark(t *testing.T) {
	m := agentViewModel(t, 60, 26, 0)
	longURL := "https://pantheon.example.com/preview/chg-01MA6W2B9999999999999/index.html"
	m.focusedAgentDetail.Previews = []brain.Preview{{ID: "p", AgentID: "run-1", URL: longURL, Status: "ready"}}
	m.blocked = []brain.BlockedItem{{ID: "q1", SpaceID: "clock", AgentID: "run-1", Kind: brain.KindQuestion, Title: "Keep 24h clock?", Options: []string{"Yes", "No"}, Default: "Yes", OpenedAt: testClock}}
	m.localOn = true
	m.herePath = "/tmp/clock"
	m.refreshViewportContent()
	plain := stripOSCAndCSI(m.View())
	joined := strings.ReplaceAll(strings.ReplaceAll(plain, "\n", ""), " ", "")
	if !strings.Contains(joined, longURL) {
		t.Fatalf("preview URL was clipped instead of wrapped at 60 cols:\n%s", plain)
	}
	if !strings.Contains(plain, "Keep 24h clock?") {
		t.Fatalf("agent view must show its open question:\n%s", plain)
	}
	if !strings.Contains(plain, "⇄ local read/write") {
		t.Fatalf("local access mark must stay visible in agent view:\n%s", plain)
	}
}

func TestAgentViewTransparencyFencesFailedSensorsNarrationAndExpand(t *testing.T) {
	m := agentViewModel(t, 100, 34, 0)
	m.focusedAgentDetail.Steps = []brain.RunStep{
		{Seq: 1, Phase: "generate", StepName: "agent_turn_1_1", Status: "done", Summary: "Agent turn complete (100 input, 20 output tokens)", StdoutTail: "Checking pirpc.go for error handling."},
		{Seq: 2, Phase: "tool", StepName: "agent_tools_1_1_1", Status: "failed", Summary: "code repo.read_file, repo.search", StdoutTail: "<<UNTRUSTED_OUTPUT nonce=abc123>>\nexecute_code failed: TypeError: not a function\n<<END_UNTRUSTED_OUTPUT nonce=abc123>>"},
		{Seq: 3, Phase: "tool", StepName: "agent_tools_1_2_1", Status: "done", Summary: "run_sensors", StdoutTail: "All sensors passed: false\ngo-fmt: passed (exit 0)\ngo-test: failed (exit 1)\nFAIL TestFoo"},
	}
	m.refreshViewportContent()
	plain := stripOSCAndCSI(m.View())
	if strings.Contains(plain, "UNTRUSTED_OUTPUT") {
		t.Fatalf("untrusted output nonce leaked into agent view:\n%s", plain)
	}
	for _, want := range []string{"Checking pirpc.go for error handling.", "repo.read_file, repo.search", "TypeError: not a function", "× check", "go-test: failed (exit 1)"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in agent view:\n%s", want, plain)
		}
	}
	// Ctrl+O expands full step output inside Agent View.
	next, _ := m.handleAgentAction("details")
	m = next.(Model)
	expanded := stripOSCAndCSI(m.View())
	if !strings.Contains(expanded, "go-fmt: passed (exit 0)") {
		t.Fatalf("expected Ctrl+O to expand step output in agent view:\n%s", expanded)
	}
}
