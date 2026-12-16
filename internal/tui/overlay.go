package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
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

func computeSplitPane(total, cursor, topY, w, bodyH int, hasNote bool, breakW, minW, maxW, detailGap int) splitPaneGeo {
	listW, start, end := splitPaneListWindow(total, cursor, w, bodyH, hasNote, breakW, minW, maxW)
	listStartY, vis := topY+pick(hasNote, 1, 0), end-start
	if w >= breakW {
		return splitPaneGeo{listW, start, end, vis, listStartY, listW, listW + detailGap, listStartY, max(24, w-listW-3), max(4, bodyH)}
	}
	return splitPaneGeo{listW, start, end, vis, listStartY, w, 0, listStartY + vis + 1, w - 2, max(4, bodyH-vis-1)}
}

func splitPaneListWindow(total, cursor, width, bodyH int, hasNote bool, breakW, minW, maxW int) (listW, start, end int) {
	availH := max(4, bodyH-pick(hasNote, 1, 0))
	maxListH := availH
	if width >= breakW {
		listW = min(maxW, max(minW, width/3))
	} else {
		listW, maxListH = max(20, width-2), max(2, availH/3)
	}
	start, end = listWindowBounds(total, cursor, maxListH)
	return listW, start, end
}

func collectArtifacts(list []brain.Artifact, bundleID, projectID, fallbackPrefix string) []brain.Artifact {
	var out []brain.Artifact
	seen := make(map[string]bool)
	for _, a := range list {
		if id := strings.TrimSpace(a.ID); id != "" && !seen[id] {
			seen[id] = true
			if strings.TrimSpace(a.Filename) == "" {
				a.Filename = fallbackPrefix + clipText(strings.TrimPrefix(id, "artifact://"), 10)
			}
			out = append(out, a)
		}
	}
	if aid := strings.TrimSpace(bundleID); aid != "" && !seen[aid] {
		out = append(out, brain.Artifact{ID: aid, Filename: fmt.Sprintf("%s-bundle.json", defaultIfEmpty(projectID, "worker"))})
	}
	return out
}

func renderSensorVerdict(theme Theme, sv brain.SensorVerdict, failGlyph string) string {
	if sv.Passed {
		return theme.BadgeOK.Render(fmt.Sprintf("✓ %s (%s)", sv.Name, formatHumanDuration(sv.DurationMs)))
	}
	return theme.BadgeErr.Render(fmt.Sprintf("%s %s (exit %d)", failGlyph, sv.Name, sv.ExitCode))
}

func renderArtifactPullRows(theme Theme, arts []brain.Artifact, width int, hoverPrefix, hoveredTarget string) []string {
	rows := make([]string, 0, len(arts))
	for i, a := range arts {
		sz, label := pick(a.SizeBytes > 0, "  "+FormatBytes(a.SizeBytes), ""), clipText(a.Filename, max(14, width-16))
		hov := hoverPrefix != "" && hoveredTarget == fmt.Sprintf("%s%d", hoverPrefix, i)
		rows = append(rows, "  "+pick(hov, theme.HoverBold.Render("↓ "+label+sz+"   [pull]"), theme.BadgeInfo.Render("↓")+" "+theme.AsstLabel.Render(label)+theme.MetaText.Render(sz)))
	}
	return rows
}

func clampDocLines(out string, maxLines int, overflowFooter string) string {
	if maxLines <= 0 {
		return out
	}
	ls := strings.Split(out, "\n")
	if len(ls) <= maxLines {
		return out
	}
	if overflowFooter != "" {
		return strings.Join(append(ls[:max(1, maxLines-1)], overflowFooter), "\n")
	}
	return strings.Join(ls[:maxLines], "\n")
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

func prefixLines(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n")
}

func pluralize(n int, singular, plural string) string {
	return fmt.Sprintf("%d %s", n, pick(n == 1, singular, plural))
}

func formatDurTag(ms int64) string { return pick(ms <= 0, "", "  "+formatHumanDuration(ms)) }
