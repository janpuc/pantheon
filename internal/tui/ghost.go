package tui

import (
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
)

const (
	ghostLRUMaxEntries = 32
	ghostLRUTTL        = 60 * time.Second
)

type ghostCacheEntry struct {
	key       string
	suffix    string
	expiresAt time.Time
}

// ghostLRU is a compact 32-entry 60s-TTL client LRU cache for 0ms backspace/retype
// and lookahead Tab-chaining hits.
type ghostLRU struct {
	entries []ghostCacheEntry
}

func ghostCacheKey(scope string, mode ComposerMode, prefix string) string {
	return scope + "\x00" + composerModeString(mode) + "\x00" + prefix
}

func (c *ghostLRU) Get(key string, now time.Time) (string, bool) {
	for i := len(c.entries) - 1; i >= 0; i-- {
		if c.entries[i].key != key {
			continue
		}
		ent := c.entries[i]
		if !now.Before(ent.expiresAt) {
			c.entries = append(c.entries[:i], c.entries[i+1:]...)
			return "", false
		}
		// Promote to most-recently-used tail.
		if i < len(c.entries)-1 {
			copy(c.entries[i:], c.entries[i+1:])
			c.entries[len(c.entries)-1] = ent
		}
		return ent.suffix, true
	}
	return "", false
}

func (c *ghostLRU) Put(key, suffix string, now time.Time) {
	if key == "" || suffix == "" {
		return
	}
	ent := ghostCacheEntry{
		key:       key,
		suffix:    suffix,
		expiresAt: now.Add(ghostLRUTTL),
	}
	for i := range c.entries {
		if c.entries[i].key == key {
			c.entries = append(c.entries[:i], c.entries[i+1:]...)
			break
		}
	}
	c.entries = append(c.entries, ent)
	if len(c.entries) > ghostLRUMaxEntries {
		c.entries = c.entries[len(c.entries)-ghostLRUMaxEntries:]
	}
}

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

// countGhostWords returns the number of whitespace-delimited words remaining in a ghost suffix.
func countGhostWords(suffix string) int {
	return len(strings.Fields(suffix))
}

// composerContentWidth returns the usable text width inside the Stream composer
// after reserving 2 columns for the prompt marker ("› " / "? " / "! " / "  ") and 1 column for the caret.
func composerContentWidth(width int) int {
	if width <= 0 {
		width = 80
	}
	return maxInt(10, width-3)
}

// wrapComposerLines soft-wraps val into visual lines that each fit within contentW display columns,
// breaking on spaces when possible, hard-breaking only on single tokens wider than contentW,
// and preserving explicit newline breaks.
func wrapComposerLines(val string, contentW int) []string {
	if contentW < 1 {
		contentW = 10
	}
	if val == "" {
		return []string{""}
	}
	paras := strings.Split(val, "\n")
	out := make([]string, 0, len(paras))
	for _, p := range paras {
		if p == "" {
			out = append(out, "")
			continue
		}
		if lipgloss.Width(p) <= contentW {
			out = append(out, p)
			continue
		}
		runes := []rune(p)
		var cur []rune
		curW := 0
		lastSpaceIdx := -1
		trailingBreak := false
		for i, r := range runes {
			rw := lipgloss.Width(string(r))
			if curW+rw > contentW && len(cur) > 0 {
				if r == ' ' {
					out = append(out, string(cur))
					cur = nil
					curW = 0
					lastSpaceIdx = -1
					trailingBreak = i == len(runes)-1
					continue
				}
				if lastSpaceIdx > 0 {
					out = append(out, string(cur[:lastSpaceIdx]))
					tail := append([]rune(nil), cur[lastSpaceIdx+1:]...)
					tail = append(tail, r)
					cur = tail
					curW = lipgloss.Width(string(cur))
					lastSpaceIdx = -1
					for idx, tr := range cur {
						if tr == ' ' {
							lastSpaceIdx = idx
						}
					}
					if curW > contentW && len(cur) > 1 {
						out = append(out, string(cur[:len(cur)-1]))
						cur = []rune{r}
						curW = rw
						lastSpaceIdx = -1
					}
					trailingBreak = false
					continue
				}
				out = append(out, string(cur))
				cur = []rune{r}
				curW = rw
				lastSpaceIdx = -1
				trailingBreak = false
				continue
			}
			if r == ' ' {
				lastSpaceIdx = len(cur)
			}
			cur = append(cur, r)
			curW += rw
			trailingBreak = false
		}
		if len(cur) > 0 || trailingBreak {
			out = append(out, string(cur))
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

// clipToWidth clips s so its display width never exceeds maxW columns.
func clipToWidth(s string, maxW int) string {
	if maxW <= 0 || s == "" {
		return ""
	}
	if lipgloss.Width(s) <= maxW {
		return s
	}
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if w+rw > maxW {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	return b.String()
}

// splitGhostForLines splits ghost text across the remaining width on the current line (firstAvail)
// and at most one soft-wrapped continuation line (contW), breaking cleanly on word boundaries when possible.
func splitGhostForLines(ghost string, firstAvail, contW int) (firstLine, secondLine string) {
	if ghost == "" {
		return "", ""
	}
	if firstAvail <= 0 {
		return "", clipToWidth(strings.TrimLeft(ghost, " "), contW)
	}
	if lipgloss.Width(ghost) <= firstAvail {
		return ghost, ""
	}
	runes := []rune(ghost)
	w := 0
	cut := 0
	lastSpace := -1
	for i, r := range runes {
		rw := lipgloss.Width(string(r))
		if w+rw > firstAvail {
			break
		}
		if r == ' ' && i > 0 {
			lastSpace = i
		}
		w += rw
		cut = i + 1
	}
	if lastSpace > 0 {
		firstLine = string(runes[:lastSpace])
		rem := strings.TrimLeft(string(runes[lastSpace+1:]), " ")
		secondLine = clipToWidth(rem, contW)
		return firstLine, secondLine
	}
	if cut == 0 {
		return "", clipToWidth(strings.TrimLeft(ghost, " "), contW)
	}
	firstLine = string(runes[:cut])
	rem := strings.TrimLeft(string(runes[cut:]), " ")
	secondLine = clipToWidth(rem, contW)
	return firstLine, secondLine
}

// composerCursorAtEnd reports whether the textarea cursor sits at the very end of the full prompt
// (supporting single-line, multi-line, and soft-wrapped prompts).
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
	li := ta.LineInfo()
	return li.StartColumn+li.ColumnOffset >= len([]rune(lastLine))
}

// ComposerMode identifies the active Stream composer prefix mode.
type ComposerMode int

const (
	modeNormal ComposerMode = iota
	modeQuestion
	modeCommand
)

func composerModeString(mode ComposerMode) string {
	switch mode {
	case modeQuestion:
		return "question"
	case modeCommand:
		return "command"
	default:
		return "normal"
	}
}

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

func renderUnderlinedGhostRune(r rune, col lipgloss.Color) string {
	return lipgloss.NewStyle().Foreground(col).Underline(true).Render(string(r))
}

// renderComposerWithGhost renders all visible soft-wrapped composer lines with a sleek thin
// vertical beam caret and zero-shift inline ghost text, never falling back to a block cursor
// when the cursor is at the end of a long or wrapped prompt.
func renderComposerWithGhost(ta textarea.Model, theme Theme, ghost string, width int, modeOpt ...ComposerMode) string {
	mode := modeNormal
	if len(modeOpt) > 0 {
		mode = modeOpt[0]
	}
	return renderComposerWithGhostAndAttachments(ta, theme, ghost, width, mode, nil, 0, 0)
}

// renderComposerWithGhostAndAttachments renders the composer with zero-jump empty-composer ghost/placeholder,
// thin beam caret, and inline atomic attachment chips ([ #1 dolomiti.webp ] / pulsing chevron while uploading /
// crimson armed-delete highlight on first Backspace).
func renderComposerWithGhostAndAttachments(
	ta textarea.Model,
	theme Theme,
	ghost string,
	width int,
	mode ComposerMode,
	atts []ComposerAttachment,
	armedDeleteID int,
	frame int,
) string {
	if !ta.Focused() {
		return ta.View()
	}
	marker, markerColor := composerModePromptAndColor(mode, theme)
	promptStyle := lipgloss.NewStyle().Foreground(markerColor).Bold(true)
	contentW := composerContentWidth(width)

	val := ta.Value()
	if val == "" {
		prompt := promptStyle.Render(marker)
		if ghost != "" && mode == modeNormal {
			chip := clipToWidth(strings.TrimLeft(ghost, " "), maxInt(0, contentW))
			if chipRunes := []rune(chip); len(chipRunes) > 0 {
				return prompt + renderUnderlinedGhostRune(chipRunes[0], markerColor) + theme.MetaText.Render(string(chipRunes[1:]))
			}
			return prompt + renderColoredCaret(markerColor)
		}
		ph := clipToWidth(strings.TrimLeft(ta.Placeholder, " "), maxInt(0, contentW))
		if phRunes := []rune(ph); len(phRunes) > 0 {
			return prompt + renderUnderlinedGhostRune(phRunes[0], markerColor) + ta.FocusedStyle.Placeholder.Render(string(phRunes[1:]))
		}
		return prompt + renderColoredCaret(markerColor)
	}

	if !composerCursorAtEnd(ta) {
		return ta.View()
	}

	wrapped := wrapComposerLines(val, contentW)
	startIdx := 0
	if len(wrapped) > 6 {
		startIdx = len(wrapped) - 6
	}
	visible := wrapped[startIdx:]
	lastLine := visible[len(visible)-1]
	lastW := lipgloss.Width(lastLine)
	avail := maxInt(0, contentW-lastW)

	rendered := make([]string, 0, len(visible)+1)
	for i, ln := range visible {
		prefix := "  "
		if startIdx+i == 0 {
			prefix = marker
		}
		prompt := promptStyle.Render(prefix)
		typed := styleComposerLineWithAttachments(ln, ta.FocusedStyle.Text, theme, atts, armedDeleteID, frame)
		if i < len(visible)-1 {
			rendered = append(rendered, prompt+typed)
			continue
		}

		// No ghost text: place the thin vertical beam caret directly after typed text.
		if ghost == "" {
			rendered = append(rendered, prompt+typed+renderColoredCaret(markerColor))
			continue
		}

		// Leading-space ghost text (e.g. " of all"): ▏ absorbs the single leading space cell
		// so there is an exact 1-cell visual gap and zero horizontal shift when pressing Tab.
		if strings.HasPrefix(ghost, " ") {
			afterSpace := ghost[1:]
			firstPart, contPart := splitGhostForLines(afterSpace, avail, contentW)
			tail := renderColoredCaret(markerColor)
			if firstPart != "" {
				tail += theme.MetaText.Render(firstPart)
			}
			rendered = append(rendered, prompt+typed+tail)
			if contPart != "" {
				rendered = append(rendered, promptStyle.Render("  ")+theme.MetaText.Render(contPart))
			}
			continue
		}

		// Mid-word or post-space ghost text (e.g. "ux" or "kustomization"): highlight the first
		// rune with a subtle mode-colored underline so zero extra column is inserted (0px shift).
		firstPart, contPart := splitGhostForLines(ghost, avail, contentW)
		if firstPart != "" {
			fr := []rune(firstPart)
			tail := renderUnderlinedGhostRune(fr[0], markerColor)
			if len(fr) > 1 {
				tail += theme.MetaText.Render(string(fr[1:]))
			}
			rendered = append(rendered, prompt+typed+tail)
			if contPart != "" {
				rendered = append(rendered, promptStyle.Render("  ")+theme.MetaText.Render(contPart))
			}
			continue
		}

		// Last line reached contentW exactly: place beam caret at end and start ghost on next line.
		rendered = append(rendered, prompt+typed+renderColoredCaret(markerColor))
		if contPart != "" {
			cr := []rune(contPart)
			contTail := renderUnderlinedGhostRune(cr[0], markerColor)
			if len(cr) > 1 {
				contTail += theme.MetaText.Render(string(cr[1:]))
			}
			rendered = append(rendered, promptStyle.Render("  ")+contTail)
		}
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
