package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/config"
)

// handleMouseMsg supports direct left-clicks on topbar tabs, Inbox rows, and Projects rows,
// plus mouse wheel scrolling inside Stream.
func (m Model) handleMouseMsg(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
		// Dismiss overlays on click outside.
		if m.shortcutsOpen {
			m.shortcutsOpen = false
			return m, nil
		}
		if m.usageOpen {
			m.usageOpen = false
			return m, nil
		}
		if m.palette.Open {
			return m, nil
		}

		// Row 0: Topbar tabs ("1 Stream", "2 Inbox (N)", "3 Projects & Brain").
		if msg.Y == 0 {
			inboxN := len(m.inbox.Cards)
			if m.status != nil && m.status.InboxOpenCount > inboxN {
				inboxN = m.status.InboxOpenCount
			}
			labels := []struct {
				tab   ViewTab
				label string
			}{
				{TabStream, "1 Stream"},
				{TabInbox, fmt.Sprintf("2 Inbox (%d)", inboxN)},
				{TabProjects, "3 Projects & Brain"},
			}
			cursorX := 0
			for _, tb := range labels {
				var rendered string
				if m.activeTab == tb.tab {
					rendered = m.theme.TabActive.Render(tb.label)
				} else {
					rendered = m.theme.TabInactive.Render(tb.label)
				}
				w := lipgloss.Width(rendered)
				if msg.X >= cursorX && msg.X < cursorX+w {
					m.activeTab = tb.tab
					switch tb.tab {
					case TabStream:
						m.composer.Focus()
						return m, nil
					case TabInbox:
						return m, m.cmdFetchInbox()
					case TabProjects:
						return m, m.cmdFetchProjects()
					}
				}
				cursorX += w + 1
			}
			// Clicking right side of topbar opens Command & Model Picker.
			if m.width > 0 && msg.X >= m.width-26 {
				m.palette.Open = true
				m.palette.Query = ""
				m.palette.Cursor = 0
				m.palette.Items = BuildPaletteItems(m.status)
				return m, nil
			}
			return m, nil
		}

		// Left-list click selection in Inbox or Projects (rows start below topbar + header).
		topOffset := 4
		if m.status != nil && m.status.ActiveRuns > 0 {
			topOffset++
		}
		if m.activeTab == TabInbox && m.inbox.Inspecting == nil && len(m.inbox.Cards) > 0 && msg.X < maxInt(28, m.width/2) {
			idx := (msg.Y - topOffset) / 2
			if idx >= 0 && idx < len(m.inbox.Cards) {
				m.inbox.Cursor = idx
				return m, m.maybePrefetchInboxArtifact()
			}
		}
		if m.activeTab == TabProjects && len(m.projects.Projects) > 0 && msg.X < maxInt(28, m.width/2) {
			idx := (msg.Y - topOffset) / 2
			if idx >= 0 && idx < len(m.projects.Projects) {
				m.projects.Cursor = idx
				return m, m.cmdFetchProjectDetail(m.projects.Projects[idx].ID)
			}
		}
		return m, nil
	}

	if m.activeTab == TabStream && !m.palette.Open && !m.usageOpen && !m.shortcutsOpen {
		var cmd tea.Cmd
		m.viewport, cmd = m.viewport.Update(msg)
		m.autoScroll = m.viewport.AtBottom()
		return m, cmd
	}
	return m, nil
}

// RenderShortcutsOverlay renders the Ctrl+/ Keyboard Shortcuts help overlay using active [keybindings].
func RenderShortcutsOverlay(theme Theme, kb config.KeyBindings, width, height int) string {
	boxW := minInt(maxInt(54, width-10), 76)
	rows := []struct {
		key  string
		desc string
	}{
		{displayKey(kb.Palette), "Open Command & Model Picker"},
		{displayKey(kb.Usage), "Open live Quota & Usage overlay"},
		{displayKey(kb.Shortcuts), "Toggle this Shortcuts overlay"},
		{displayKey(kb.ToggleOut), "Expand or collapse Code Mode tool blocks"},
		{displayKey(kb.ForkMode), "Toggle disposable ? side-fork mode"},
		{"Alt+1 / Alt+2 / Alt+3", "Switch Stream / Inbox / Projects (or click topbar)"},
		{"Ctrl+Tab", "Cycle to next top-level view"},
		{"Enter / Shift+Enter", "Send message / insert newline in Stream"},
		{"Esc", "Cancel active stream or close overlay"},
		{"Ctrl+C (twice)", "Clear input or exit Pantheon cleanly"},
		{"Inbox: j/k Enter a i p u", "Navigate, inspect bundle, approve, iterate, park, audit"},
		{"Projects: j/k Enter c", "Navigate, mount /in project, cancel active run"},
	}

	var b strings.Builder
	b.WriteString(theme.AsstLabel.Render("Pantheon Keyboard Shortcuts"))
	b.WriteString("\n")
	b.WriteString(theme.MetaText.Render("Remap bindings under [keybindings] in ~/.config/pantheon/config.toml"))
	b.WriteString("\n")
	b.WriteString(theme.Rule(maxInt(20, boxW-4)))
	b.WriteString("\n")
	textStyle := lipgloss.NewStyle().Foreground(theme.Text)
	for _, r := range rows {
		left := theme.BadgeInfo.Render(fmt.Sprintf("%-24s", r.key))
		b.WriteString(left + " " + textStyle.Render(r.desc) + "\n")
	}
	b.WriteString("\n")
	b.WriteString(theme.MetaText.Render("Press Esc, q, or " + displayKey(kb.Shortcuts) + " to close"))

	box := theme.OverlayFrame.Width(boxW).Render(b.String())
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}

func displayKey(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "ctrl+_", "ctrl+/":
		return "Ctrl+/"
	case "":
		return "-"
	default:
		return k
	}
}
