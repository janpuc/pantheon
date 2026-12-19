package tui

import "slices"

// focusableItems lists work cards from newest to oldest.
func (m Model) focusableItems() []int {
	var out []int
	for i := len(m.items) - 1; i >= 0; i-- {
		if card := m.items[i].RunCard; card != nil && card.RunID != "" && card.State != "live" {
			out = append(out, i)
		}
	}
	return out
}

func (m *Model) selectCard(index int) {
	m.cardSelected, m.cardIdx = index >= 0, index
	m.refreshViewportContent()
	m.scrollCardIntoView()
}

func (m *Model) scrollCardIntoView() {
	if !m.cardSelected || m.cardIdx < 0 || m.cardIdx >= len(m.streamTurnStarts) {
		return
	}
	line := m.streamTurnStarts[m.cardIdx]
	if line < m.viewport.YOffset || line >= m.viewport.YOffset+m.viewport.Height {
		m.viewport.SetYOffset(max(0, line-1))
		m.autoScroll = m.viewport.AtBottom()
	}
}

func (m *Model) moveCard(delta int, wrap bool) {
	items := m.focusableItems()
	pos := slices.Index(items, m.cardIdx)
	if !m.cardSelected {
		pos = -1
	}
	if pos < 0 && delta < 0 {
		pos = len(items)
	}
	pos += delta
	if pos >= 0 && pos < len(items) {
		m.selectCard(items[pos])
		return
	}
	if wrap {
		m.selectCard(-1)
	}
}

func (m Model) focusedRunCard() *RunCardView {
	if !m.cardSelected || m.cardIdx < 0 || m.cardIdx >= len(m.items) {
		return nil
	}
	return m.items[m.cardIdx].RunCard
}

func (m *Model) stepQuestionOrCard(delta int) {
	if m.composerMode != modeNormal || m.q.textMode {
		return
	}
	if m.cardSelected {
		m.moveCard(delta, true)
		return
	}
	questions := m.openQuestions()
	if m.q.focus != "" {
		pos := slices.IndexFunc(questions, func(q dockQuestion) bool { return q.ID == m.q.focus })
		if pos += delta; pos >= 0 && pos < len(questions) {
			m.focusQuestion(pos)
			return
		}
		m.leaveQuestion()
		if delta > 0 {
			m.moveCard(1, true)
		}
		return
	}
	if delta > 0 && len(questions) > 0 {
		m.focusQuestion(0)
		return
	}
	m.moveCard(delta, true)
}
