package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func appendNonEmpty(dst []string, vals ...string) []string {
	for _, v := range vals {
		if v != "" {
			dst = append(dst, v)
		}
	}
	return dst
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}

func spreadLine(left, right string, width, minGap int) string {
	return left + strings.Repeat(" ", max(minGap, width-lipgloss.Width(left)-lipgloss.Width(right))) + right
}

func padLinesTo(lines []string, n int, fill string) []string {
	for len(lines) < n {
		lines = append(lines, fill)
	}
	return lines
}

func selectableRowParts(theme Theme, selected, hovered bool, baseText lipgloss.Style) (rail string, primary, secondary lipgloss.Style) {
	switch {
	case selected:
		return theme.BadgeInfo.Render("▎") + " ", pick(hovered, theme.HoverBold, theme.AsstLabel), theme.MetaText
	case hovered:
		return theme.HoverRail + " ", theme.HoverBold, theme.HoverBold
	default:
		return "  ", baseText, theme.MetaText
	}
}

type splitPaneGeo struct {
	listW, start, end, vis, listStartY                  int
	clickListW, detailX, detailStartY, detailW, detailH int
}

func editLineInput(buf *string, msg tea.KeyMsg) bool {
	switch msg.Type {
	case tea.KeyBackspace:
		if r := []rune(*buf); len(r) > 0 {
			*buf = string(r[:len(r)-1])
		}
		return true
	default:
		if (msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace) && !isStrayTerminalReply(string(msg.Runes)) {
			*buf += msg.String()
			return true
		}
	}
	return false
}

func pluralize(n int, singular, plural string) string {
	return fmt.Sprintf("%d %s", n, pick(n == 1, singular, plural))
}

func formatDurTag(ms int64) string { return pick(ms <= 0, "", "  "+formatHumanDuration(ms)) }
