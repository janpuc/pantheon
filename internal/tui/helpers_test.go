package tui

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/localai"
)

// stripOSCAndCSI removes the escape sequences of a rendered line.
func stripOSCAndCSI(s string) string { return ansi.Strip(s) }

// runBatchCmds runs a command and every command it batches and returns the messages.
func runBatchCmds(cmds ...tea.Cmd) []tea.Msg {
	var out []tea.Msg
	for _, cmd := range cmds {
		out = append(out, runCmd(cmd)...)
	}
	return out
}

// makeTestPNG builds a small PNG for the image tests.
func makeTestPNG(t *testing.T, w, h int, noisy bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	var seed uint32 = 0x12345678
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if noisy {
				seed ^= seed << 13
				seed ^= seed >> 17
				seed ^= seed << 5
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8(seed),
					G: uint8(seed >> 8),
					B: uint8(seed >> 16),
					A: 255,
				})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 256), G: uint8(y % 256), B: 180, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// stubLocalAIProvider is a local intelligence provider that returns fixed answers.
type stubLocalAIProvider struct {
	name      string
	deltas    []string
	nextStep  string
	risk      localai.CommandRisk
	triage    string
	tabTitle  string
	ocrText   string
	prewarmed bool
}

func (s *stubLocalAIProvider) Name() string {
	if s.name == "" {
		return "apple"
	}
	return s.name
}

func (s *stubLocalAIProvider) Status() localai.ProviderStatus {
	return localai.ProviderStatus{
		Requested:       "auto",
		Active:          s.Name(),
		Available:       true,
		NativeCompiled:  s.Name() == "apple",
		AppleAvailable:  s.Name() == "apple",
		VisionAvailable: s.Name() == "apple",
	}
}

func (s *stubLocalAIProvider) Prewarm(_ context.Context, _ localai.PrewarmRequest) {
	s.prewarmed = true
}

func (s *stubLocalAIProvider) StreamComplete(_ context.Context, _ localai.CompleteRequest, onDelta func(string)) (string, error) {
	var b strings.Builder
	for _, d := range s.deltas {
		b.WriteString(d)
		if onDelta != nil {
			onDelta(d)
		}
	}
	return b.String(), nil
}

func (s *stubLocalAIProvider) NextStep(_ context.Context, _ localai.NextStepRequest) (string, error) {
	return s.nextStep, nil
}

func (s *stubLocalAIProvider) ClassifyCommand(_ context.Context, _ localai.ClassifyCommandRequest) (localai.CommandRisk, error) {
	return s.risk, nil
}

func (s *stubLocalAIProvider) TriageOutput(_ context.Context, _ localai.TriageOutputRequest) (string, error) {
	return s.triage, nil
}

func (s *stubLocalAIProvider) SummarizeTitle(_ context.Context, _ localai.TabTitleRequest) (string, error) {
	return s.tabTitle, nil
}

func (s *stubLocalAIProvider) OCRImage(_ context.Context, _ string) (string, error) {
	return s.ocrText, nil
}

// testClock is the frozen instant every deterministic test renders at.
var testClock = time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)

// testModel builds a model with a fixed size and a frozen clock. The animation tick is
// marked active so no test ever sleeps.
func testModel(t *testing.T, w, h int) Model {
	t.Helper()
	m := NewModel(nil, "")
	m.width, m.height = w, h
	m.ready = true
	m.focused = true
	m.nowFn = func() time.Time { return testClock }
	m.tickActive = true
	m.configPath = t.TempDir() + "/config.toml"
	m.syncComposerHeight()
	m.resizeLayout()
	m.refreshViewportContent()
	return m
}

// testClockModel builds a model whose clock the test can move.
func testClockModel(t *testing.T, w, h int) (Model, func(time.Duration)) {
	t.Helper()
	m := testModel(t, w, h)
	now := testClock
	m.nowFn = func() time.Time { return now }
	return m, func(d time.Duration) { now = now.Add(d) }
}

// viewLines renders the model and splits the frame into lines.
func viewLines(m Model) []string {
	return strings.Split(m.View(), "\n")
}

// strippedLines renders the model and strips the ANSI styling of every line.
func strippedLines(m Model) []string {
	lines := viewLines(m)
	out := make([]string, len(lines))
	for i, ln := range lines {
		out[i] = ansi.Strip(ln)
	}
	return out
}

// runCmd executes a Bubble Tea command and every command it batches, and returns the
// messages. It keeps the test deterministic because nothing sleeps.
func runCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	switch v := msg.(type) {
	case nil:
		return nil
	case tea.BatchMsg:
		var out []tea.Msg
		for _, c := range v {
			out = append(out, runCmd(c)...)
		}
		return out
	default:
		return []tea.Msg{msg}
	}
}

// keyMsg builds a key message for a key table binding.
func keyMsg(key string) tea.KeyMsg {
	named := map[string]tea.KeyType{
		"enter": tea.KeyEnter, "esc": tea.KeyEsc, "tab": tea.KeyTab, "shift+tab": tea.KeyShiftTab, "up": tea.KeyUp, "down": tea.KeyDown,
		"left": tea.KeyLeft, "right": tea.KeyRight, "home": tea.KeyHome, "end": tea.KeyEnd, "pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown,
		"ctrl+k": tea.KeyCtrlK, "ctrl+u": tea.KeyCtrlU, "ctrl+w": tea.KeyCtrlW, "ctrl+y": tea.KeyCtrlY, "ctrl+c": tea.KeyCtrlC, "ctrl+b": tea.KeyCtrlB, "ctrl+n": tea.KeyCtrlN, "ctrl+t": tea.KeyCtrlT, "ctrl+x": tea.KeyCtrlX, "ctrl+r": tea.KeyCtrlR, "ctrl+f": tea.KeyCtrlF, "ctrl+s": tea.KeyCtrlS,
		"ctrl+p": tea.KeyCtrlP, "ctrl+l": tea.KeyCtrlL, "ctrl+g": tea.KeyCtrlG, "ctrl+o": tea.KeyCtrlO, "ctrl+d": tea.KeyCtrlD,
		"ctrl+/": tea.KeyCtrlUnderscore, "ctrl+home": tea.KeyCtrlHome, "ctrl+end": tea.KeyCtrlEnd, "ctrl+j": tea.KeyCtrlJ,
	}
	if t, ok := named[key]; ok {
		return tea.KeyMsg{Type: t}
	}
	if rest, ok := strings.CutPrefix(key, "alt+"); ok {
		inner := keyMsg(rest)
		inner.Alt = true
		return inner
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
}

// runeKey builds a key message for one rune.
func runeKey(r rune) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
}

// testForgeChanges returns one change in every Forge state.
func testForgeChanges() []brain.ForgeChange {
	now := testClock
	var number int64
	mk := func(id string, status brain.ForgeChangeStatus, title string) brain.ForgeChange {
		number++
		return brain.ForgeChange{
			ID: id, SpaceID: "demo", ChangeID: id, Number: number, DisplayID: brain.ForgeDisplayID(number), Title: title,
			Status: status, RunID: "run-" + id, CreatedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
		}
	}
	return []brain.ForgeChange{
		mk("ch-gate", brain.ForgeStatusGate, "Add the router guard"),
		mk("ch-conflict", brain.ForgeStatusConflict, "Merge the session store"),
		mk("ch-ready", brain.ForgeStatusReady, "Land the new sensor"),
		mk("ch-run", brain.ForgeStatusForging, "Write the migration"),
		mk("ch-frozen", brain.ForgeStatusFrozen, "Freeze the worker"),
		mk("ch-landed", brain.ForgeStatusLanded, "Ship the first cut"),
		mk("ch-failed", brain.ForgeStatusFailed, "Break the build"),
		mk("ch-abandoned", brain.ForgeStatusAbandoned, "Give up on the port"),
	}
}

// testForgeRows returns the same changes as the summary rows the Forge list carries.
func testForgeRows() []ForgeRow {
	rows := make([]ForgeRow, 0, len(testForgeChanges()))
	for _, ch := range testForgeChanges() {
		rows = append(rows, ForgeRow{ForgeChange: ch, FileCount: 1, Model: "test/model", StepTotal: 4, StepDone: 1})
	}
	return rows
}
