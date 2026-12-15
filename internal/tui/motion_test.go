package tui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/engine"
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
	if !strings.Contains(plain0, "Uploading dolomiti.webp") || !strings.Contains(plain0, "Esc") {
		t.Fatalf("expected Oculus hairline upload notch with filename and Esc, got:\n%s", plain0)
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
	footerGlobal := ansi.Strip(m.renderPiFooter(110))
	if strings.Contains(footerGlobal, "global") {
		t.Fatalf("footer must hide 'global' when no project is mounted, got:\n%s", footerGlobal)
	}
	if !strings.Contains(footerGlobal, "/tmp/my-repo") {
		t.Fatalf("footer should start directly with workspace path when unmounted, got:\n%s", footerGlobal)
	}
	m.project = "pantheon-core"
	footerMounted := m.renderPiFooter(110)
	if !strings.Contains(ansi.Strip(footerMounted), "pantheon-core") {
		t.Fatalf("mounted footer must render project name, got:\n%s", ansi.Strip(footerMounted))
	}
	if m.theme.ScopePillMounted.GetBackground() != (lipgloss.NoColor{}) {
		t.Fatalf("ScopePillMounted must have zero background color")
	}

	// 2. Zero-jump empty-composer ghost/placeholder sits at exact column 2 (after "› ").
	m.composer.Reset()
	m.ghostSuffix = "Run tests"
	emptyLine := ansi.Strip(renderComposerWithGhostAndAttachments(m.composer, m.theme, m.ghostSuffix, 80, modeNormal, nil, 0, 0))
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
	if !strings.Contains(viewWithPeek, "? Side-Peek") || !strings.Contains(viewWithPeek, "▌") {
		t.Fatalf("docked Side-Peek must render amber header and ▌ question band, got:\n%s", viewWithPeek)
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
	expanded := ansi.Strip(renderToolTracesWithHover(DefaultTheme(), traces, 100, true, false, config.DefaultKeyMap()))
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
	m.keys.Palette = "ctrl+p"
	topL, topR, zones := m.topBarLayout(110)
	if strings.Contains(ansi.Strip(topL), "⇧Tab") {
		t.Fatalf("top bar must omit ⇧Tab hint, got %q", ansi.Strip(topL))
	}
	if !strings.Contains(ansi.Strip(topR), "^P Picker") {
		t.Fatalf("top bar trigger caps should dynamically reflect remapped [keybindings], got %q", ansi.Strip(topR))
	}
	if len(zones) != 6 {
		t.Fatalf("expected 6 exact top bar hitzones, got %d", len(zones))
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
