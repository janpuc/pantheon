package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/config"
)

// focusableItems lists the transcript items the block cursor can stop on.
func (m Model) focusableItems() []int {
	var out []int
	for i, it := range m.items {
		switch it.Role {
		case "assistant", "user", "local_cmd", "error", "compare", "run_card":
			out = append(out, i)
		}
	}
	return out
}

// setTranscriptFocus moves keyboard focus between the composer and the transcript blocks.
// The composer keeps its draft. Focus on a block is a second, visible selection.
func (m *Model) setTranscriptFocus(on bool) {
	if on == m.transcriptFocus {
		return
	}
	m.transcriptFocus = on
	if on {
		items := m.focusableItems()
		if len(items) == 0 {
			m.transcriptFocus = false
			return
		}
		m.blockIdx = items[len(items)-1]
		m.composer.Blur()
	} else {
		m.composer.Focus()
	}
	m.refreshViewportContent()
	m.scrollBlockIntoView()
}

// scrollBlockIntoView keeps the focused block inside the viewport.
func (m *Model) scrollBlockIntoView() {
	if !m.transcriptFocus || m.blockIdx < 0 || m.blockIdx >= len(m.streamTurnStarts) {
		return
	}
	line := m.streamTurnStarts[m.blockIdx]
	if line < m.viewport.YOffset || line >= m.viewport.YOffset+m.viewport.Height {
		m.viewport.SetYOffset(max(0, line-1))
		m.autoScroll = m.viewport.AtBottom()
	}
}

// blockCopyText returns the clean text of a transcript block: no rails, no indent, no chrome.
func (m Model) blockCopyText(idx int) string {
	if idx < 0 || idx >= len(m.items) {
		return ""
	}
	it := m.items[idx]
	switch it.Role {
	case "local_cmd":
		return strings.TrimSpace(it.Command)
	case "error":
		return strings.TrimSpace(strings.Join(appendNonEmpty(nil, it.Text, it.ErrDetail), "\n"))
	case "run_card":
		if it.RunCard == nil {
			return ""
		}
		v := m.resolveRunCard(*it.RunCard, false, 0)
		return strings.TrimSpace(v.Title + "\n" + defaultIfEmpty(v.Now, runCardEndLine(v)))
	default:
		return strings.TrimSpace(it.Text)
	}
}

func (m Model) handleTranscriptKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	items := m.focusableItems()
	pos := 0
	for i, idx := range items {
		if idx == m.blockIdx {
			pos = i
		}
	}
	switch key {
	case "j", "down", "alt+j":
		if pos < len(items)-1 {
			m.blockIdx = items[pos+1]
		} else {
			m.setTranscriptFocus(false)
			return m, nil
		}
	case "k", "up", "alt+k":
		if pos > 0 {
			m.blockIdx = items[pos-1]
		}
	case "g", "home":
		if len(items) > 0 {
			m.blockIdx = items[0]
		}
	case "G", "end":
		if len(items) > 0 {
			m.blockIdx = items[len(items)-1]
		}
	case "pgup":
		m.viewport.HalfViewUp()
		m.autoScroll = m.viewport.AtBottom()
		return m, nil
	case "pgdown":
		m.viewport.HalfViewDown()
		m.autoScroll = m.viewport.AtBottom()
		return m, nil
	default:
		action := m.keys.ActionFor(key, config.SurfaceTranscript)
		switch action {
		case "block_copy":
			text := m.blockCopyText(m.blockIdx)
			if code := m.focusedCodeBlock(); code != "" {
				text = code
			}
			if text == "" {
				return m, m.setNotice("Nothing to copy in this block", noticeTTL)
			}
			m.haptics.PreviewPattern("light")
			return m, batchNonNil(CopyTextDual(m.statusReporter, text), m.setNotice(formatCopiedNotice(text), noticeTTL))
		case "block_fold":
			if card := m.focusedRunCard(); card != nil {
				cmd := m.toggleRunCard(card.RunID)
				m.scrollBlockIntoView()
				return m, cmd
			}
			m.toggleItemExpanded(m.blockIdx)
			toggleMapBool(&m.expandedThinking, m.blockIdx, m.isItemThinkingExpanded(m.blockIdx))
		case "block_open":
			if card := m.focusedRunCard(); card != nil {
				return m.openForgeOnChange(defaultIfEmpty(card.ChangeID, card.RunID))
			}
			if ref := m.dispatchRefOfItem(m.blockIdx); ref != "" {
				return m.openForgeOnChange(ref)
			}
			return m, m.setNotice("This block has no change", noticeTTL)
		case "block_undo", "block_deliver":
			if card := m.focusedRunCard(); card != nil {
				return m.runCardAction(card.RunID, strings.TrimPrefix(action, "block_"))
			}
			if len(msg.Runes) > 0 && !msg.Alt {
				m.setTranscriptFocus(false)
				return m.handleStreamKey(msg)
			}
			return m, nil
		case "block_back":
			m.setTranscriptFocus(false)
			return m, nil
		default:
			if len(msg.Runes) > 0 && !msg.Alt {
				m.setTranscriptFocus(false)
				return m.handleStreamKey(msg)
			}
			return m, nil
		}
	}
	m.refreshViewportContent()
	m.scrollBlockIntoView()
	return m, nil
}

// focusedCodeBlock returns the code of the focused block when it holds exactly one fenced
// block, so y copies a command without its prose.
func (m Model) focusedCodeBlock() string {
	if m.blockIdx < 0 || m.blockIdx >= len(m.items) {
		return ""
	}
	blocks := extractFencedBlocks(m.items[m.blockIdx].Text)
	if len(blocks) == 1 {
		return blocks[0]
	}
	return ""
}

// extractFencedBlocks returns the bodies of the fenced code blocks in a markdown text.
func extractFencedBlocks(md string) []string {
	var out []string
	var cur []string
	in := false
	for _, ln := range strings.Split(md, "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), "```") {
			if in {
				out, cur = append(out, strings.Join(cur, "\n")), nil
			}
			in = !in
			continue
		}
		if in {
			cur = append(cur, ln)
		}
	}
	return out
}

// focusedRunCard is the run card under the block cursor, if any.
func (m Model) focusedRunCard() *RunCardView {
	if !m.transcriptFocus || m.blockIdx < 0 || m.blockIdx >= len(m.items) {
		return nil
	}
	return m.items[m.blockIdx].RunCard
}

// dispatchRefOfItem returns the Forge change a transcript item sent to the Forge, if any.
func (m Model) dispatchRefOfItem(idx int) string {
	if idx < 0 || idx >= len(m.items) {
		return ""
	}
	for _, d := range itemDispatches(m.items[idx]) {
		if d.ChangeID != "" {
			return d.ChangeID
		}
		if ch := m.forgeChangeForRun(d.RunID); ch != nil {
			return ch.ID
		}
	}
	return ""
}
