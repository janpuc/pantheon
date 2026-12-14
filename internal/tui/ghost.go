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
			if r := []rune(suffix); len(r) > 80 {
				suffix = string(r[:80])
			}
			return suffix
		}
	}
	return ""
}

// composerCursorAtEnd reports whether a single-line textarea cursor sits at the very end of the text.
func composerCursorAtEnd(ta textarea.Model) bool {
	val := ta.Value()
	if strings.Contains(val, "\n") {
		return false
	}
	return ta.LineInfo().CharOffset >= len([]rune(val))
}

// renderComposerWithGhost renders the composer with muted inline ghost text when single-line and cursor is at end.
func renderComposerWithGhost(ta textarea.Model, theme Theme, ghost string, width int) string {
	val := ta.Value()
	if ghost == "" || val == "" || strings.Contains(val, "\n") || !ta.Focused() || !composerCursorAtEnd(ta) {
		return ta.View()
	}
	usedW := 2 + lipgloss.Width(val)
	avail := width - usedW - 1
	if avail <= 1 {
		return ta.View()
	}
	clipped := clipRunes(ghost, avail)
	if clipped == "" {
		return ta.View()
	}
	prompt := ta.FocusedStyle.Prompt.Render("› ")
	typed := ta.FocusedStyle.Text.Render(val)
	return prompt + typed + theme.MetaText.Render(clipped)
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
