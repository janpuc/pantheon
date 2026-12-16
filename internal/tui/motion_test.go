package tui

import (
	"context"
	"encoding/json"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"strings"
	"testing"
	"time"
)

func TestUnifiedMotionChevronPulseAndInlineUploadTokens(t *testing.T) {
	// 1. Calm 1.25Hz chevron alternation ("›" <-> "»") on 10Hz tick.
	if ChevronPulse(0) != "›" || ChevronPulse(3) != "›" {
		t.Fatalf("expected frames 0..3 to render single chevron ›, got %q / %q", ChevronPulse(0), ChevronPulse(3))
	}
	if ChevronPulse(4) != "»" || ChevronPulse(7) != "»" {
		t.Fatalf("expected frames 4..7 to render double chevron », got %q / %q", ChevronPulse(4), ChevronPulse(7))
	}
	if ChevronPulse(8) != "›" {
		t.Fatalf("expected frame 8 to cycle back to ›, got %q", ChevronPulse(8))
	}

	// 2. Inline uploading token format: "[#1 › dolomiti.webp]" <-> "[#1 » dolomiti.webp]".
	theme := DefaultTheme()
	tokA := ansi.Strip(theme.RenderUploadingToken(1, "dolomiti.webp", 0))
	tokB := ansi.Strip(theme.RenderUploadingToken(1, "dolomiti.webp", 4))
	if tokA != "[#1 › dolomiti.webp]" {
		t.Fatalf("unexpected phase-0 uploading token: %q", tokA)
	}
	if tokB != "[#1 » dolomiti.webp]" {
		t.Fatalf("unexpected phase-1 uploading token: %q", tokB)
	}

	// 3. Stream bottom dock renders BOTH the inline chevron token inside composer AND the full-width
	//    Oculus hairline with "Uploading dolomiti.webp" + elapsed + "Esc", and Esc cancels cleanly.
	m := NewModel(nil, "")
	m.width = 100
	m.height = 30
	m.uploadingFiles = 1
	m.uploadingNames = []string{"dolomiti.webp"}
	m.composerAttachments = []ComposerAttachment{{ID: 1, Filename: "dolomiti.webp", Uploading: true}}
	m.composer.SetValue("Check [#1 dolomiti.webp] ")
	m.composer.CursorEnd()
	m.uploadStart = time.Now().Add(-1200 * time.Millisecond)
	cancelled := false
	ctx, cancel := context.WithCancel(context.Background())
	m.uploadCancel = func() {
		cancelled = true
		cancel()
	}
	defer cancel()

	m.animFrame = 0
	dock0, _ := m.streamBottomDockLayout(100)
	plain0 := ansi.Strip(dock0)
	if !strings.Contains(plain0, "[#1 › dolomiti.webp]") {
		t.Fatalf("expected inline chevron uploading token inside composer, got:\n%s", plain0)
	}
	if !strings.Contains(plain0, "Uploading dolomiti.webp") {
		t.Fatalf("expected the rail to name the uploading file, got:\n%s", plain0)
	}

	m.animFrame = 5
	dock5, _ := m.streamBottomDockLayout(100)
	plain5 := ansi.Strip(dock5)
	if !strings.Contains(plain5, "[#1 » dolomiti.webp]") {
		t.Fatalf("expected phase-1 inline chevron uploading token inside composer, got:\n%s", plain5)
	}

	// Active upload pulses Φ Pantheon › <-> Φ Pantheon » without replacing Pantheon.
	m.project = "photos"
	m.animFrame = 0
	if got := m.terminalTitleContext(); got != "Φ Pantheon › photos" {
		t.Fatalf("expected Φ Pantheon › photos on phase 0, got %q", got)
	}
	m.animFrame = 5
	if got := m.terminalTitleContext(); got != "Φ Pantheon » photos" {
		t.Fatalf("expected Φ Pantheon » photos on phase 1, got %q", got)
	}
	if wire := FormatTerminalTitle("Φ Pantheon » photos"); wire != "\x1b]0;Φ Pantheon » photos\x1b\\" {
		t.Fatalf("FormatTerminalTitle mangled Φ Pantheon » title: %q", wire)
	}

	// Pressing Esc cancels active upload, removes uploading token cleanly, and keeps typed text!
	updated, _ := m.handleKeyMsg(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if !cancelled || ctx.Err() == nil || m.uploadingFiles != 0 || len(m.composerAttachments) != 0 {
		t.Fatalf("expected Esc to cancel active upload cleanly")
	}
	if strings.TrimSpace(m.composer.Value()) != "Check" {
		t.Fatalf("expected Esc upload cancel to leave typed text intact, got %q", m.composer.Value())
	}
}

func TestV125SevenPolishItems(t *testing.T) {
	// 1. Hide "global" in footer; mounted project has zero background color.
	m := NewModel(nil, "")
	m.width = 110
	m.height = 30
	m.pinnedDir = "/tmp/my-repo"
	headerGlobal, _ := m.headerLayout(110)
	headerGlobal = ansi.Strip(headerGlobal)
	if !strings.Contains(headerGlobal, "global") {
		t.Fatalf("header must name the global scope when no Space is mounted, got:\n%s", headerGlobal)
	}
	m.project = "pantheon-core"
	headerMounted, _ := m.headerLayout(110)
	headerMounted = ansi.Strip(headerMounted)
	if !strings.Contains(headerMounted, "pantheon-core") {
		t.Fatalf("mounted header must render the Space name, got:\n%s", headerMounted)
	}
	if m.theme.ScopePillMounted.GetBackground() != (lipgloss.NoColor{}) {
		t.Fatalf("ScopePillMounted must have zero background color")
	}

	// 2. Zero-jump empty-composer ghost/placeholder sits at exact column 2 (after "› ").
	m.composer.Reset()
	m.ghostSuffix = "Run tests"
	emptyLine := ansi.Strip(renderComposerWithGhostAndAttachments(m.composer, m.theme, m.ghostSuffix, 80, modeNormal, nil, 0, 0, 0))
	if emptyLine != "› Run tests" {
		t.Fatalf("expected zero-jump empty composer ghost '› Run tests' with no extra space, got %q", emptyLine)
	}

	// 3. Docked bottom-sheet ? Side-Peek keeps Stream visible above, zero pitch-black void.
	m.items = []ChatItem{{Role: "user", Text: "Keep me visible above Side-Peek"}}
	m.refreshViewportContent()
	m.peek.Open = true
	m.peek.Turns = []PeekTurn{{Question: "What is 2+2?", Answer: "4"}}
	viewWithPeek := ansi.Strip(m.View())
	if !strings.Contains(viewWithPeek, "Keep me visible above Side-Peek") {
		t.Fatalf("docked Side-Peek must keep main Stream visible above, got:\n%s", viewWithPeek)
	}
	if !strings.Contains(viewWithPeek, "? Side-Peek") {
		t.Fatalf("docked Side-Peek must render its header, got:\n%s", viewWithPeek)
	}
	if strings.Contains(viewWithPeek, "ephemeral, not saved to stream") {
		t.Fatalf("docked Side-Peek must omit wordy subtitles, got:\n%s", viewWithPeek)
	}
	m.peek.Open = false

	// 4. Clean unwrapped expanded tools: drop [1], unwrap ACP {"Arguments":...,"ServerName":...}, unescape \n, use ↳.
	wrappedArgs := json.RawMessage(`{"Arguments":{"code":"const a = 1;\nconst b = 2;\nreturn a + b;"},"ServerName":"pantheon-codemode","ToolName":"execute_code"}`)
	traces := []engine.ToolTrace{
		{
			Name:       "mcp__pantheon-codemode__execute_code",
			Arguments:  wrappedArgs,
			Output:     `{"content":[{"type":"text","text":"{\"result\":3}"}]}`,
			DurationMs: 42,
		},
	}
	expanded := ansi.Strip(renderToolTraceCards(DefaultTheme(), traces, 100))
	if strings.Contains(expanded, "[1]") || strings.Contains(expanded, "ServerName") || strings.Contains(expanded, "->") {
		t.Fatalf("expanded tool block leaked raw wrapper or [1]/-> formatting:\n%s", expanded)
	}
	if !strings.Contains(expanded, "✓ execute_code") || !strings.Contains(expanded, "const b = 2;") || !strings.Contains(expanded, "↳ 3") {
		t.Fatalf("expanded tool block should unwrap code and result cleanly, got:\n%s", expanded)
	}

	// 5. Compact key-cap formatting + top-bar next-tab trigger dynamically reflects [keybindings].
	if got := compactKeyCapForOS("alt+1", "darwin"); got != "⌥1" {
		t.Fatalf("expected ⌥1 on darwin, got %q", got)
	}
	if got := compactKeyCapForOS("alt+1", "linux"); got != "Alt+1" {
		t.Fatalf("expected Alt+1 on linux, got %q", got)
	}
	if got := compactKeyCapForOS("shift+tab", "linux"); got != "⇧Tab" {
		t.Fatalf("expected ⇧Tab for shift+tab, got %q", got)
	}
	if err := m.keys.Set("palette", "ctrl+b"); err != nil {
		t.Fatalf("expected the palette to be remappable, got %v", err)
	}
	header, zones := m.headerLayout(110)
	if strings.Contains(ansi.Strip(header), "⇧Tab") {
		t.Fatalf("the header must omit the ⇧Tab hint, got %q", ansi.Strip(header))
	}
	if len(zones) < 2 {
		t.Fatalf("expected the header to carry hitzones, got %d", len(zones))
	}
	m.width, m.height = 110, 30
	m.ghostSuffix = ""
	m.composer.Reset()
	m.resizeLayout()
	statusRow := ansi.Strip(m.renderStatusRow(110))
	if !strings.Contains(statusRow, "^B") {
		t.Fatalf("the status row must reflect the remapped key, got %q", statusRow)
	}

	// 6. Inline atomic attachment 2-step double-Backspace delete + positional LLM expansion.
	m2 := NewModel(nil, "")
	m2.width = 100
	m2.height = 30
	art := brain.Artifact{ID: "01ABC1234567", Filename: "dolomiti.webp", SizeBytes: 4096}
	m2.composerAttachments = []ComposerAttachment{{ID: 1, Filename: "dolomiti.webp", Artifact: &art, Uploading: false}}
	m2.pendingAttachments = []brain.Artifact{art}
	m2.composer.SetValue("Compare [#1 dolomiti.webp] ")
	m2.composer.CursorEnd()

	// Positional LLM expansion preserves exact position.
	llmPrompt, displayPrompt, attached := expandInlineComposerAttachments(m2.composer.Value(), m2.composerAttachments, m2.pendingAttachments)
	if !strings.Contains(llmPrompt, "[Attachment #1: dolomiti.webp (artifact://01ABC1234567)]") || len(attached) != 1 {
		t.Fatalf("unexpected positional expansion: llm=%q attached=%+v", llmPrompt, attached)
	}
	if strings.Contains(displayPrompt, "∏") {
		t.Fatalf("display prompt must never contain stray ∏ glyph: %q", displayPrompt)
	}

	// 1st Backspace arms deletion without deleting characters from the token.
	u1, _ := m2.handleStreamKey(tea.KeyMsg{Type: tea.KeyBackspace})
	m2 = u1.(Model)
	if m2.armedDeleteAttID != 1 || !strings.Contains(m2.composer.Value(), "[#1 dolomiti.webp]") {
		t.Fatalf("1st Backspace should arm delete without altering token, armed=%d val=%q", m2.armedDeleteAttID, m2.composer.Value())
	}

	// 2nd Backspace atomically deletes the entire token and attachment.
	u2, _ := m2.handleStreamKey(tea.KeyMsg{Type: tea.KeyBackspace})
	m2 = u2.(Model)
	if m2.armedDeleteAttID != 0 || len(m2.composerAttachments) != 0 || strings.Contains(m2.composer.Value(), "dolomiti.webp") {
		t.Fatalf("2nd Backspace should delete token atomically, armed=%d atts=%d val=%q", m2.armedDeleteAttID, len(m2.composerAttachments), m2.composer.Value())
	}
	if strings.TrimSpace(m2.composer.Value()) != "Compare" {
		t.Fatalf("surrounding prompt text should remain intact after atomic delete, got %q", m2.composer.Value())
	}
}

func TestAnimTickDeduplicationStaleGenCalmBeamAndPickerDamper(t *testing.T) {
	m := NewModel(nil, "")
	m.streaming = true

	// 1. ensureAnimTick deduplicates 12 concurrent callers into strictly 1 active tick loop.
	firstCmd := m.ensureAnimTick()
	if firstCmd == nil || !m.tickActive || m.tickGen != 1 {
		t.Fatalf("first ensureAnimTick must start gen=1 tick loop, got cmd=%v active=%v gen=%d", firstCmd != nil, m.tickActive, m.tickGen)
	}
	for i := 0; i < 11; i++ {
		if dup := m.ensureAnimTick(); dup != nil {
			t.Fatalf("call #%d to ensureAnimTick while tickActive=true must return nil, got non-nil cmd", i+2)
		}
	}

	// 2. Stale tickMsg (gen != m.tickGen) is discarded with zero frame advance.
	updated, staleCmd := m.Update(tickMsg{gen: 0, at: time.Now()})
	m = updated.(Model)
	if staleCmd != nil || m.animFrame != 0 {
		t.Fatalf("stale tickMsg must be ignored: cmd=%v animFrame=%d", staleCmd != nil, m.animFrame)
	}

	// 3. Matching tickMsg advances animFrame by 1 and continues ticking while streaming.
	updated, nextCmd := m.Update(tickMsg{gen: m.tickGen, at: time.Now()})
	m = updated.(Model)
	if nextCmd == nil || m.animFrame != 1 {
		t.Fatalf("active tickMsg must advance animFrame to 1 and return next tick, got cmd=%v frame=%d", nextCmd != nil, m.animFrame)
	}

	// 4. Stopping all activity cleanly stops ticking (tickActive=false, cmd=nil).
	m.streaming = false
	m.items = []ChatItem{{Role: "user", Text: "done"}}
	updated, idleCmd := m.Update(tickMsg{gen: m.tickGen, at: time.Now()})
	m = updated.(Model)
	if idleCmd != nil || m.tickActive {
		t.Fatalf("idle tickMsg must stop ticking: cmd=%v tickActive=%v", idleCmd != nil, m.tickActive)
	}

	// 5. Calm beam advances 1 column (rune) per frame (not 2).
	th := DefaultTheme()
	s1 := []rune(stripOSCAndCSI(th.renderShimmerSpan(40, 12, th.Accent)))
	s2 := []rune(stripOSCAndCSI(th.renderShimmerSpan(40, 13, th.Accent)))
	runeIdx := func(rs []rune, target rune) int {
		for i, r := range rs {
			if r == target {
				return i
			}
		}
		return -1
	}
	idx1 := runeIdx(s1, '━')
	idx2 := runeIdx(s2, '━')
	if idx1 < 0 || idx2 < 0 || idx2-idx1 != 1 {
		t.Fatalf("expected calm shimmer beam to advance 1 col per frame, got idx1=%d idx2=%d", idx1, idx2)
	}

	// 6. Picker wheel damper drops <45ms bursts on Ctrl+K Picker and inline / picker.
	now := time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)
	m.nowFn = func() time.Time { return now }
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)
	m.palette = PaletteState{
		Open: true,
		Items: []PaletteItem{
			{Section: "Models for the Mouth", Label: "m1"},
			{Section: "Models for the Mouth", Label: "m2"},
			{Section: "Models for the Mouth", Label: "m3"},
			{Section: "Models for the Mouth", Label: "m4"},
		},
	}
	updated, _ = m.Update(tea.MouseMsg{X: 40, Y: 10, Button: tea.MouseButtonWheelDown})
	m = updated.(Model)
	if m.palette.Cursor != 1 {
		t.Fatalf("expected first wheel down to move cursor to 1, got %d", m.palette.Cursor)
	}
	// Rapid 10ms inertial burst must be damped.
	now = now.Add(10 * time.Millisecond)
	updated, _ = m.Update(tea.MouseMsg{X: 40, Y: 10, Button: tea.MouseButtonWheelDown})
	m = updated.(Model)
	if m.palette.Cursor != 1 {
		t.Fatalf("expected 10ms wheel burst to be damped at cursor 1, got %d", m.palette.Cursor)
	}
	// After 50ms (>=45ms), next step succeeds.
	now = now.Add(50 * time.Millisecond)
	updated, _ = m.Update(tea.MouseMsg{X: 40, Y: 10, Button: tea.MouseButtonWheelDown})
	m = updated.(Model)
	if m.palette.Cursor != 2 {
		t.Fatalf("expected >=45ms wheel step to advance cursor to 2, got %d", m.palette.Cursor)
	}
}
