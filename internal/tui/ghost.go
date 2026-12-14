package tui

import (
	"strings"
	"unicode"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
)

// nextWordFromSuffix splits off leading whitespace plus the next word from ghost text.
func nextWordFromSuffix(suffix string) (accepted string, rest string) {
	if suffix == "" {
		return "", ""
	}
	runes := []rune(suffix)
	i := 0
	for i < len(runes) && unicode.IsSpace(runes[i]) {
		i++
	}
	for i < len(runes) && !unicode.IsSpace(runes[i]) {
		i++
	}
	if i == 0 {
		return "", suffix
	}
	return string(runes[:i]), string(runes[i:])
}

// localGhostMatch provides 0ms Tier-0 completions from prompt history and mounted project names.
func localGhostMatch(prefix string, history []string, projects []brain.Project) string {
	if prefix == "" || strings.Contains(prefix, "\n") {
		return ""
	}
	lowerPrefix := strings.ToLower(prefix)

	// Instant /in <project> project slug match.
	if strings.HasPrefix(lowerPrefix, "/in ") {
		partial := prefix[4:]
		if partial != "" && !strings.ContainsAny(partial, " \t") {
			lowerPartial := strings.ToLower(partial)
			for _, p := range projects {
				if len(p.ID) > len(partial) && strings.HasPrefix(strings.ToLower(p.ID), lowerPartial) {
					return p.ID[len(partial):]
				}
			}
		}
		return ""
	}

	// Let slash command menu handle other slash commands.
	trimmed := strings.TrimSpace(prefix)
	if len(trimmed) < 2 || strings.HasPrefix(trimmed, "/") {
		return ""
	}

	// Scan newest-to-oldest prompt history for an instant prefix match.
	for i := len(history) - 1; i >= 0; i-- {
		h := history[i]
		if strings.Contains(h, "\n") || len(h) <= len(prefix) {
			continue
		}
		if strings.HasPrefix(strings.ToLower(h), lowerPrefix) {
			suffix := h[len(prefix):]
			if r := []rune(suffix); len(r) > 120 {
				suffix = string(r[:120])
			}
			return suffix
		}
	}
	return ""
}

// composerCursorAtEnd reports whether the textarea cursor sits at the very end of the full prompt
// (supporting both single-line and multi-line prompts).
func composerCursorAtEnd(ta textarea.Model) bool {
	val := ta.Value()
	if val == "" {
		return false
	}
	lines := strings.Split(val, "\n")
	if ta.Line() != len(lines)-1 {
		return false
	}
	lastLine := lines[len(lines)-1]
	return ta.LineInfo().CharOffset >= len([]rune(lastLine))
}

// ComposerMode identifies the active Stream composer prefix mode.
type ComposerMode int

const (
	modeNormal ComposerMode = iota
	modeQuestion
	modeCommand
)

func composerModePromptAndColor(mode ComposerMode, theme Theme) (string, lipgloss.Color) {
	switch mode {
	case modeQuestion:
		return "? ", theme.Warning
	case modeCommand:
		return "! ", theme.Command
	default:
		return "› ", theme.Accent
	}
}

const ghostCaretGlyph = "▏"

// renderGhostCaret renders a lightweight vertical beam caret in the accent color
// with zero background fill so typed and ghost characters are never obscured or inverted.
func renderGhostCaret(theme Theme) string {
	return renderColoredCaret(theme.Accent)
}

func renderColoredCaret(col lipgloss.Color) string {
	return lipgloss.NewStyle().Foreground(col).Render(ghostCaretGlyph)
}

// renderComposerWithGhost renders the composer with a sleek thin vertical beam caret
// on empty prompts, at end-of-line input, and directly before muted inline ghost text.
func renderComposerWithGhost(ta textarea.Model, theme Theme, ghost string, width int, modeOpt ...ComposerMode) string {
	if !ta.Focused() {
		return ta.View()
	}
	mode := modeNormal
	if len(modeOpt) > 0 {
		mode = modeOpt[0]
	}
	marker, markerColor := composerModePromptAndColor(mode, theme)
	promptStyle := lipgloss.NewStyle().Foreground(markerColor).Bold(true)

	val := ta.Value()
	if val == "" {
		prompt := promptStyle.Render(marker)
		ph := clipRunes(ta.Placeholder, maxInt(0, width-4))
		return prompt + renderColoredCaret(markerColor) + ta.FocusedStyle.Placeholder.Render(ph)
	}

	if !composerCursorAtEnd(ta) {
		return ta.View()
	}

	lines := strings.Split(val, "\n")
	startIdx := 0
	if len(lines) > 6 {
		startIdx = len(lines) - 6
	}
	visible := lines[startIdx:]
	lastLine := visible[len(visible)-1]

	usedW := 2 + lipgloss.Width(lastLine)
	// Reserve 1 cell for the thin beam caret and 1 margin cell so the row never soft-wraps.
	avail := width - usedW - 2
	if avail < 0 {
		return ta.View()
	}
	clipped := ""
	if ghost != "" && avail > 0 && mode == modeNormal {
		clipped = clipRunes(ghost, avail)
	}

	var rendered []string
	for i, ln := range visible {
		prefix := "  "
		if startIdx+i == 0 {
			prefix = marker
		}
		prompt := promptStyle.Render(prefix)
		typed := ta.FocusedStyle.Text.Render(ln)
		if i < len(visible)-1 {
			rendered = append(rendered, prompt+typed)
			continue
		}
		tail := renderColoredCaret(markerColor)
		if clipped != "" {
			tail += theme.MetaText.Render(clipped)
		}
		rendered = append(rendered, prompt+typed+tail)
	}
	return strings.Join(rendered, "\n")
}

func clipRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
