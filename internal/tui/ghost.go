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

var ghostCursorStyle = lipgloss.NewStyle().Reverse(true)

// renderGhostCursorCell styles the first rune of ghost text as a crisp reverse-video cursor cell
// (Fish-shell style) so the cursor never vanishes when ghost text appears or clears.
func renderGhostCursorCell(r rune) string {
	return ghostCursorStyle.Render(string(r))
}

// renderComposerWithGhost renders the composer with a steady cursor on the first rune of inline
// muted ghost text on the active last line (both single-line and multi-line prompts).
func renderComposerWithGhost(ta textarea.Model, theme Theme, ghost string, width int) string {
	val := ta.Value()
	if ghost == "" || val == "" || !ta.Focused() || !composerCursorAtEnd(ta) {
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
	avail := width - usedW - 1
	if avail <= 0 {
		return ta.View()
	}
	clipped := clipRunes(ghost, avail)
	runes := []rune(clipped)
	if len(runes) == 0 {
		return ta.View()
	}

	var rendered []string
	for i, ln := range visible {
		prefix := "  "
		if startIdx+i == 0 {
			prefix = "› "
		}
		prompt := ta.FocusedStyle.Prompt.Render(prefix)
		typed := ta.FocusedStyle.Text.Render(ln)
		if i < len(visible)-1 {
			rendered = append(rendered, prompt+typed)
			continue
		}
		// Render cursor cell directly on runes[0], followed by muted runes[1:].
		curCell := renderGhostCursorCell(runes[0])
		rest := ""
		if len(runes) > 1 {
			rest = theme.MetaText.Render(string(runes[1:]))
		}
		rendered = append(rendered, prompt+typed+curCell+rest)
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
