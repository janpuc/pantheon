package tui

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// TextSelection tracks an active mouse drag selection over a scrollable TUI content pane.
type TextSelection struct {
	Active    bool
	Dragging  bool
	Flash     bool
	View      string // "stream" | "peek" | "inbox" | "projects"
	AnchorRow int
	AnchorCol int
	EndRow    int
	EndCol    int
	FlashSeq  int
}

// Normalized returns selection bounds ordered so (startRow, startCol) <= (endRow, endCol).
func (s TextSelection) Normalized() (startRow, startCol, endRow, endCol int) {
	if s.AnchorRow < s.EndRow || (s.AnchorRow == s.EndRow && s.AnchorCol <= s.EndCol) {
		return s.AnchorRow, s.AnchorCol, s.EndRow, s.EndCol
	}
	return s.EndRow, s.EndCol, s.AnchorRow, s.AnchorCol
}

// IsNonEmpty reports whether the selection spans at least 1 cell from anchor to end.
func (s TextSelection) IsNonEmpty() bool {
	return s.Active && (s.AnchorRow != s.EndRow || s.AnchorCol != s.EndCol)
}

type selectionFlashClearMsg struct {
	seq int
}

type noticeClearMsg struct {
	seq int
}

func clearSelectionFlashAfter(seq int, d time.Duration) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg {
		return selectionFlashClearMsg{seq: seq}
	})
}

func clearNoticeAfter(seq int, d time.Duration) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg {
		return noticeClearMsg{seq: seq}
	})
}

// ApplySelectionHighlight overlays a crisp selection background (#1e3a5f dark / #bae6fd light)
// strictly across the selected rune slice of each visible line in viewContent.
func ApplySelectionHighlight(viewContent string, scrollOffset int, sel TextSelection, light bool) string {
	if !sel.IsNonEmpty() {
		return viewContent
	}
	startRow, startCol, endRow, endCol := sel.Normalized()
	selBg := lipgloss.Color("#1e3a5f")
	selFg := lipgloss.Color("#f8fafc")
	if light {
		selBg = lipgloss.Color("#bae6fd")
		selFg = lipgloss.Color("#0f172a")
	}
	selStyle := lipgloss.NewStyle().Background(selBg).Foreground(selFg)

	lines := strings.Split(viewContent, "\n")
	for i, line := range lines {
		docRow := scrollOffset + i
		if docRow < startRow || docRow > endRow {
			continue
		}
		lineW := ansi.StringWidth(line)
		if lineW <= 0 {
			continue
		}
		c1 := 0
		c2 := lineW
		if docRow == startRow {
			c1 = maxInt(0, minInt(startCol, lineW))
		}
		if docRow == endRow {
			c2 = maxInt(c1, minInt(endCol+1, lineW))
		}
		if c2 <= c1 {
			continue
		}
		prefix := ansi.Cut(line, 0, c1)
		mid := ansi.Strip(ansi.Cut(line, c1, c2))
		suffix := ansi.Cut(line, c2, lineW)
		lines[i] = prefix + selStyle.Render(mid) + suffix
	}
	return strings.Join(lines, "\n")
}

// ExtractSelectionText extracts clean plain text from rendered content lines for clipboard copy:
// strips ANSI CSI/OSC sequences, strips decorative left gutters (▌, ▎, ┆, uniform 2-space markdown
// indent), and trims trailing right-padding whitespace on every line.
func ExtractSelectionText(renderedLines []string, sel TextSelection) string {
	if !sel.IsNonEmpty() || len(renderedLines) == 0 {
		return ""
	}
	startRow, startCol, endRow, endCol := sel.Normalized()
	if startRow < 0 {
		startRow = 0
	}
	if endRow >= len(renderedLines) {
		endRow = len(renderedLines) - 1
	}
	if startRow > endRow {
		return ""
	}

	raw := make([]string, 0, endRow-startRow+1)
	for r := startRow; r <= endRow; r++ {
		line := renderedLines[r]
		lineW := ansi.StringWidth(line)
		var slice string
		switch {
		case startRow == endRow:
			c1 := maxInt(0, minInt(startCol, lineW))
			c2 := maxInt(c1, minInt(endCol+1, lineW))
			slice = ansi.Strip(ansi.Cut(line, c1, c2))
		case r == startRow:
			c1 := maxInt(0, minInt(startCol, lineW))
			slice = ansi.Strip(ansi.Cut(line, c1, lineW))
		case r == endRow:
			c2 := maxInt(0, minInt(endCol+1, lineW))
			slice = ansi.Strip(ansi.Cut(line, 0, c2))
		default:
			slice = ansi.Strip(line)
		}
		slice = stripDecorativeGutter(slice)
		slice = strings.TrimRight(slice, " \t")
		raw = append(raw, slice)
	}

	// Trim uniform leading 2-space markdown indent when every non-empty selected line carries it.
	if len(raw) > 0 {
		allTwoSpace := true
		hasNonEmpty := false
		for _, ln := range raw {
			if ln == "" {
				continue
			}
			hasNonEmpty = true
			if !strings.HasPrefix(ln, "  ") {
				allTwoSpace = false
				break
			}
		}
		if hasNonEmpty && allTwoSpace {
			for i, ln := range raw {
				if strings.HasPrefix(ln, "  ") {
					raw[i] = ln[2:]
				}
			}
		}
	}

	// Trim leading/trailing empty blank rows produced by band padding.
	for len(raw) > 0 && raw[0] == "" {
		raw = raw[1:]
	}
	for len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}
	return strings.Join(raw, "\n")
}

func stripDecorativeGutter(s string) string {
	for _, pref := range []string{
		"▌  ", "▌ ", "▌",
		"  ▎ ", "▎ ", "▎",
		"  ┆ ", "┆ ", "  ┆", "┆",
		"  ▏ ", "▏ ",
	} {
		if strings.HasPrefix(s, pref) {
			return strings.TrimPrefix(s, pref)
		}
	}
	return s
}

// FormatOSC52CopyBEL encodes text using OSC 52 terminated with BEL (\x07) for maximum compatibility
// across Ghostty, iTerm2, Rex, tmux, and SSH sessions.
func FormatOSC52CopyBEL(text string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
}

// copyToSystemClipboardFn is a package hook allowing tests to intercept local OS clipboard writes.
var copyToSystemClipboardFn = copyToSystemClipboard

func copyToSystemClipboard(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		cmd := exec.CommandContext(ctx, "pbcopy")
		cmd.Stdin = strings.NewReader(text)
		return cmd.Run()
	default:
		if path, err := exec.LookPath("wl-copy"); err == nil && os.Getenv("WAYLAND_DISPLAY") != "" {
			cmd := exec.CommandContext(ctx, path)
			cmd.Stdin = strings.NewReader(text)
			return cmd.Run()
		}
		if path, err := exec.LookPath("xclip"); err == nil && os.Getenv("DISPLAY") != "" {
			cmd := exec.CommandContext(ctx, path, "-selection", "clipboard")
			cmd.Stdin = strings.NewReader(text)
			return cmd.Run()
		}
		if path, err := exec.LookPath("xsel"); err == nil && os.Getenv("DISPLAY") != "" {
			cmd := exec.CommandContext(ctx, path, "--clipboard", "--input")
			cmd.Stdin = strings.NewReader(text)
			return cmd.Run()
		}
		return nil
	}
}

// CopyTextDual writes text to BOTH OSC 52 (for SSH/remote terminals) AND local OS clipboard asynchronously.
func CopyTextDual(reporter *StatusReporter, text string) tea.Cmd {
	if text == "" {
		return nil
	}
	if reporter != nil {
		reporter.CopyClipboard(text)
	} else if stdoutIsTTY() {
		_, _ = io.WriteString(os.Stdout, FormatOSC52CopyBEL(text))
	}
	return func() tea.Msg {
		_ = copyToSystemClipboardFn(text)
		return nil
	}
}

func formatCopiedNotice(text string) string {
	lines := strings.Split(text, "\n")
	if len(lines) > 1 {
		return fmt.Sprintf("✓ Copied %d lines", len(lines))
	}
	if n := len([]rune(text)); n > 0 {
		return fmt.Sprintf("✓ Copied %d chars", n)
	}
	return "✓ Copied"
}
