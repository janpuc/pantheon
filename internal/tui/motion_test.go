package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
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

	// 3. Stream bottom dock renders BOTH the inline chevron token and the full-width Oculus hairline
	//    with "Uploading dolomiti.webp" + elapsed + "Esc", and Esc cancels cleanly.
	m := NewModel(nil, "")
	m.width = 100
	m.height = 30
	m.uploadingFiles = 1
	m.uploadingNames = []string{"dolomiti.webp"}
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
		t.Fatalf("expected inline chevron uploading token in dock, got:\n%s", plain0)
	}
	if !strings.Contains(plain0, "Uploading dolomiti.webp") || !strings.Contains(plain0, "Esc") {
		t.Fatalf("expected Oculus hairline upload notch with filename and Esc, got:\n%s", plain0)
	}

	m.animFrame = 4
	dock4, _ := m.streamBottomDockLayout(100)
	plain4 := ansi.Strip(dock4)
	if !strings.Contains(plain4, "[#1 » dolomiti.webp]") {
		t.Fatalf("expected phase-1 inline chevron uploading token in dock, got:\n%s", plain4)
	}

	// Active upload prefixes OSC 0 terminal title with calm chevron pulse.
	title4 := m.terminalTitleContext()
	if title4 != "» Pantheon" {
		t.Fatalf("expected chevron-prefixed terminal title while uploading, got %q", title4)
	}
	if wire := FormatTerminalTitle(title4); wire != "\x1b]0;» Pantheon\x1b\\" {
		t.Fatalf("FormatTerminalTitle mangled chevron-prefixed title: %q", wire)
	}

	// Pressing Esc cancels active upload and restores calm idle title.
	updated, _ := m.handleKeyMsg(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if !cancelled || ctx.Err() == nil || m.uploadingFiles != 0 || len(m.uploadingNames) != 0 {
		t.Fatalf("expected Esc to cancel active upload cleanly")
	}
	if idleTitle := m.terminalTitleContext(); idleTitle != "Pantheon" {
		t.Fatalf("expected idle title after upload cancel, got %q", idleTitle)
	}
}
