package tui

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
)

// ComposerAttachment represents one inline atomic file attachment token inside the Stream composer.
type ComposerAttachment struct {
	ID        int
	LocalPath string
	Filename  string
	SizeBytes int64
	Artifact  *brain.Artifact
	Uploading bool
}

// Token returns the canonical inline composer token "[#1 dolomiti.webp]".
func (a ComposerAttachment) Token() string {
	name := strings.TrimSpace(a.Filename)
	if name == "" {
		name = filepath.Base(a.LocalPath)
	}
	if name == "" {
		name = "file"
	}
	return fmt.Sprintf("[#%d %s]", a.ID, name)
}

var inlineAttachTokenRe = regexp.MustCompile(`\[#(\d+)\s+([^\]]+)\]`)

// styleComposerLineWithAttachments renders a single visual composer line, turning any known inline
// "[#N filename]" tokens into styled Oculus cyan atomic chips (pulsing "[#N › filename]" <-> "[#N » filename]"
// while uploading, or crimson "[#N filename ×]" when armed for 2-step Backspace deletion).
func styleComposerLineWithAttachments(
	line string,
	baseStyle lipgloss.Style,
	theme Theme,
	atts []ComposerAttachment,
	armedID int,
	frame int,
) string {
	if len(atts) == 0 || !strings.Contains(line, "[#") {
		return baseStyle.Render(line)
	}
	byID := make(map[int]ComposerAttachment, len(atts))
	for _, a := range atts {
		byID[a.ID] = a
	}

	locs := inlineAttachTokenRe.FindAllStringSubmatchIndex(line, -1)
	if len(locs) == 0 {
		return baseStyle.Render(line)
	}

	accentCol := lipgloss.Color("#38bdf8")
	if theme.Light {
		accentCol = lipgloss.Color("#0284c7")
	}
	chipStyle := lipgloss.NewStyle().Foreground(accentCol).Bold(true)
	armedStyle := lipgloss.NewStyle().Foreground(theme.Danger).Bold(true)

	var b strings.Builder
	pos := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		idStr := line[loc[2]:loc[3]]
		id, err := strconv.Atoi(idStr)
		att, ok := byID[id]
		if err != nil || !ok {
			continue
		}
		if start > pos {
			b.WriteString(baseStyle.Render(line[pos:start]))
		}
		switch {
		case att.ID == armedID:
			b.WriteString(armedStyle.Render(fmt.Sprintf("[#%d %s ×]", att.ID, att.Filename)))
		case att.Uploading:
			b.WriteString(theme.RenderUploadingToken(att.ID, att.Filename, frame))
		default:
			b.WriteString(chipStyle.Render(att.Token()))
		}
		pos = end
	}
	if pos < len(line) {
		b.WriteString(baseStyle.Render(line[pos:]))
	}
	return b.String()
}

// trailingInlineAttachmentAtEnd checks whether composer text ends immediately with a known inline
// attachment token (allowing at most one trailing space) and returns that attachment and its start byte index.
func trailingInlineAttachmentAtEnd(val string, atts []ComposerAttachment) (ComposerAttachment, int, bool) {
	if val == "" || len(atts) == 0 {
		return ComposerAttachment{}, -1, false
	}
	trimmed := strings.TrimRight(val, " ")
	if len(val)-len(trimmed) > 1 {
		return ComposerAttachment{}, -1, false
	}
	for _, a := range atts {
		tok := a.Token()
		if strings.HasSuffix(trimmed, tok) {
			start := len(trimmed) - len(tok)
			return a, start, true
		}
	}
	return ComposerAttachment{}, -1, false
}

// removeInlineToken cleanly removes tok (and collapses a double space left behind) from val.
func removeInlineToken(val, tok string) string {
	if tok == "" || !strings.Contains(val, tok) {
		return val
	}
	idx := strings.Index(val, tok)
	before := val[:idx]
	after := val[idx+len(tok):]
	if strings.HasSuffix(before, " ") && strings.HasPrefix(after, " ") {
		after = after[1:]
	} else if before == "" && strings.HasPrefix(after, " ") {
		after = after[1:]
	} else if after == "" && strings.HasSuffix(before, " ") {
		before = before[:len(before)-1]
	}
	return before + after
}

// expandInlineComposerAttachments expands positional "[#N filename]" tokens in rawText into explicit
// LLM-readable attachment references in exact textual position and returns:
//   - llmPrompt: text with positional attachment references expanded for the model
//   - displayPrompt: clean user-visible prompt text (with token chips intact and zero stray glyphs)
//   - attached: ordered list of uploaded brain.Artifact items referenced (or remaining pending)
func expandInlineComposerAttachments(rawText string, atts []ComposerAttachment, pending []brain.Artifact) (llmPrompt string, displayPrompt string, attached []brain.Artifact) {
	byID := make(map[int]ComposerAttachment, len(atts))
	for _, a := range atts {
		byID[a.ID] = a
	}
	seenArtifact := make(map[string]bool)
	addArt := func(a brain.Artifact) {
		if a.ID != "" && seenArtifact[a.ID] {
			return
		}
		if a.ID != "" {
			seenArtifact[a.ID] = true
		}
		attached = append(attached, a)
	}

	llmPrompt = inlineAttachTokenRe.ReplaceAllStringFunc(rawText, func(match string) string {
		sub := inlineAttachTokenRe.FindStringSubmatch(match)
		if len(sub) < 3 {
			return match
		}
		id, err := strconv.Atoi(sub[1])
		if err != nil {
			return match
		}
		att, ok := byID[id]
		if !ok {
			return match
		}
		if att.Artifact != nil {
			addArt(*att.Artifact)
			ref := att.Artifact.ID
			if ref != "" && !strings.HasPrefix(ref, "artifact://") {
				ref = "artifact://" + ref
			}
			if ref != "" {
				return fmt.Sprintf("[Attachment #%d: %s (%s)]", att.ID, att.Filename, ref)
			}
		}
		return fmt.Sprintf("[Attachment #%d: %s]", att.ID, att.Filename)
	})

	// Preserve any non-token pending attachments (e.g. from legacy /attach calls or pre-populated state).
	for _, p := range pending {
		addArt(p)
	}
	displayPrompt = strings.TrimSpace(rawText)
	llmPrompt = strings.TrimSpace(llmPrompt)
	return llmPrompt, displayPrompt, attached
}

// findInlineTokenRuneBounds returns sorted [startRune, endRune) spans for all known inline
// attachment tokens inside val so Left/Right cursor navigation jumps across tokens atomically.
func findInlineTokenRuneBounds(val string, atts []ComposerAttachment) [][2]int {
	if val == "" || len(atts) == 0 || !strings.Contains(val, "[#") {
		return nil
	}
	byID := make(map[int]bool, len(atts))
	for _, a := range atts {
		byID[a.ID] = true
	}
	locs := inlineAttachTokenRe.FindAllStringSubmatchIndex(val, -1)
	if len(locs) == 0 {
		return nil
	}
	var out [][2]int
	for _, loc := range locs {
		id, err := strconv.Atoi(val[loc[2]:loc[3]])
		if err != nil || !byID[id] {
			continue
		}
		startRune := len([]rune(val[:loc[0]]))
		endRune := len([]rune(val[:loc[1]]))
		out = append(out, [2]int{startRune, endRune})
	}
	return out
}

var expandedInlineAttachRe = regexp.MustCompile(`\[Attachment #\d+:\s*([^\(\]]+?)(?:\s*\((artifact://[A-Za-z0-9_-]{8,})\))?\]`)

// renderUserBandPromptWithAttachmentPills replaces expanded "[Attachment #N: file (artifact://id)]"
// tokens inside a rendered user prompt line with clean clickable OSC 8 Oculus cyan filename pills
// (zero raw ULIDs) while styling surrounding prose with textStyle.
func renderUserBandPromptWithAttachmentPills(line, baseURL string, textStyle, chipStyle lipgloss.Style) string {
	if !strings.Contains(line, "[Attachment #") {
		return textStyle.Render(line)
	}
	locs := expandedInlineAttachRe.FindAllStringSubmatchIndex(line, -1)
	if len(locs) == 0 {
		return textStyle.Render(line)
	}
	var b strings.Builder
	pos := 0
	for _, loc := range locs {
		if loc[0] > pos {
			b.WriteString(textStyle.Render(line[pos:loc[0]]))
		}
		fname := strings.TrimSpace(line[loc[2]:loc[3]])
		if fname == "" {
			fname = "attachment"
		}
		pill := chipStyle.Render(fname)
		if loc[4] >= 0 && loc[5] > loc[4] {
			artRef := line[loc[4]:loc[5]]
			if dlURL := ArtifactDownloadURL(baseURL, artRef); dlURL != "" {
				pill = FormatOSC8Link(dlURL, pill)
			}
		}
		b.WriteString(pill)
		pos = loc[1]
	}
	if pos < len(line) {
		b.WriteString(textStyle.Render(line[pos:]))
	}
	return b.String()
}
