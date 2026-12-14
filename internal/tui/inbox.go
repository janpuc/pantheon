package tui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
)

// InboxState tracks triage cursor and optional full artifact inspector overlay.
type InboxState struct {
	Cards            []brain.Task
	Cursor           int
	PreviewBundles   map[string]*ArtifactBundle
	Inspecting       *ArtifactBundle
	InspectArtifact  string
	InspectTab       int
	InspectScroll    int
	StatusNote       string
}

// RenderInboxView renders the Unblock Queue with j/k card triage, sensor pills, and colorized Git diff preview.
func RenderInboxView(theme Theme, st *InboxState, width, height int) string {
	if st.Inspecting != nil {
		return renderArtifactInspector(theme, st, width, height)
	}

	var lines []string
	head := theme.AsstLabel.Render(fmt.Sprintf("Unblock Queue (%d)", len(st.Cards)))
	keys := theme.MetaText.Render("j/k select · a approve · i iterate · p park · u audit · Enter inspect · r reload")
	lines = append(lines, head+"   "+keys)
	if st.StatusNote != "" {
		lines = append(lines, theme.BadgeInfo.Render(st.StatusNote))
	}
	lines = append(lines, theme.Rule(maxInt(20, width-2)))

	if len(st.Cards) == 0 {
		lines = append(lines, "")
		lines = append(lines, theme.BadgeOK.Render("Inbox zero"))
		lines = append(lines, theme.MetaText.Render("No blocked decisions. Press Alt+1 to return to Stream."))
		return strings.Join(lines, "\n")
	}

	if st.Cursor >= len(st.Cards) {
		st.Cursor = len(st.Cards) - 1
	}
	if st.Cursor < 0 {
		st.Cursor = 0
	}

	if width >= 96 {
		listW := minInt(38, width/3)
		detailW := width - listW - 3
		left := renderInboxList(theme, st, listW)
		right := renderInboxCardDetail(theme, st, st.Cards[st.Cursor], detailW, height-5)
		lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, left, "  ", right))
	} else {
		lines = append(lines, renderInboxList(theme, st, width-2))
		lines = append(lines, theme.Rule(maxInt(20, width-2)))
		lines = append(lines, renderInboxCardDetail(theme, st, st.Cards[st.Cursor], width-2, maxInt(10, height/2)))
	}
	return strings.Join(lines, "\n")
}

func renderInboxList(theme Theme, st *InboxState, width int) string {
	var rows []string
	for i, c := range st.Cards {
		prefix := "  "
		if i == st.Cursor {
			prefix = "▸ "
		}
		line := fmt.Sprintf("%s[%s] %s", prefix, c.ProjectID, truncateStr(c.Title, maxInt(10, width-len(c.ProjectID)-6)))
		if i == st.Cursor {
			rows = append(rows, theme.SelectedRow.Width(width).Render(line))
		} else {
			rows = append(rows, lipgloss.NewStyle().Width(width).Render(line))
		}
	}
	return strings.Join(rows, "\n")
}

func renderInboxCardDetail(theme Theme, st *InboxState, card brain.Task, width, maxLines int) string {
	var parts []string
	parts = append(parts, theme.AsstLabel.Render(card.Title)+"  "+theme.BadgeInfo.Render(card.ProjectID))
	parts = append(parts, theme.MetaText.Render(fmt.Sprintf("%s · %s · %s", card.Kind, card.ID, card.CreatedAt.Format("15:04"))))

	if card.Card != nil {
		if card.Card.Summary != "" {
			parts = append(parts, "", card.Card.Summary)
		}
		if len(card.Card.Sensors) > 0 {
			var badges []string
			for _, s := range card.Card.Sensors {
				if s.Passed {
					badges = append(badges, theme.BadgeOK.Render(fmt.Sprintf("✓ %s (%dms)", s.Name, s.DurationMs)))
				} else {
					badges = append(badges, theme.BadgeErr.Render(fmt.Sprintf("✗ %s (exit %d)", s.Name, s.ExitCode)))
				}
			}
			parts = append(parts, "", strings.Join(badges, "   "))
		}
		if card.Card.DiffSummary != "" {
			parts = append(parts, "", theme.MetaText.Render(card.Card.DiffSummary))
		}
		if card.Card.Role != "" || card.Card.Model != "" {
			rBadge := fmt.Sprintf("%s · %s", card.Card.Role, shortName(card.Card.Model))
			if card.Card.RouteReason != "" {
				rBadge += fmt.Sprintf(" (%s)", card.Card.RouteReason)
			}
			parts = append(parts, theme.MetaText.Render("Route: "+rBadge))
		}
		if card.Card.Audit != nil {
			a := card.Card.Audit
			auditTag := theme.BadgeOK.Render("AUDIT CLEAN (0 blockers)")
			if !a.Clean {
				auditTag = theme.BadgeWarn.Render(fmt.Sprintf("AUDIT BLOCKERS (%d)", len(a.Blockers)))
			}
			parts = append(parts, "", auditTag+"  "+theme.MetaText.Render(fmt.Sprintf("%s · %s (%s)", a.Role, shortName(a.Model), a.RouteReason)))
			parts = append(parts, a.Summary)
			for _, bl := range a.Blockers {
				parts = append(parts, "  - "+bl)
			}
		}
		if card.Card.ArtifactID != "" && st.PreviewBundles != nil {
			if b, ok := st.PreviewBundles[card.Card.ArtifactID]; ok && b != nil && b.DiffPatch != "" {
				parts = append(parts, "", theme.ToolHeader.Render("Git Diff Preview"))
				parts = append(parts, colorizeDiff(theme, b.DiffPatch, 14))
			}
		} else if card.Card.Body != "" {
			parts = append(parts, "", theme.ToolBar.Width(maxInt(20, width-2)).Render(truncateStr(card.Card.Body, 450)))
		}
		if len(card.Card.Options) > 0 {
			var opts []string
			for _, o := range card.Card.Options {
				opts = append(opts, fmt.Sprintf("[%s] %s", o.Key, o.Label))
			}
			parts = append(parts, "", theme.MetaText.Render("Options: "+strings.Join(opts, "  ")))
		}
	}

	out := strings.Join(parts, "\n")
	if maxLines > 4 {
		ls := strings.Split(out, "\n")
		if len(ls) > maxLines {
			ls = append(ls[:maxLines-1], theme.MetaText.Render("... press Enter to inspect full artifact"))
			out = strings.Join(ls, "\n")
		}
	}
	return theme.ToolBar.Width(width).Render(out)
}

func renderArtifactInspector(theme Theme, st *InboxState, width, height int) string {
	b := st.Inspecting
	var tabs []string
	var contents []string
	if b.DiffPatch != "" {
		tabs = append(tabs, "git diff")
		contents = append(contents, colorizeDiff(theme, b.DiffPatch, 200))
	}
	var fnames []string
	for k := range b.Files {
		fnames = append(fnames, k)
	}
	sort.Strings(fnames)
	for _, fn := range fnames {
		tabs = append(tabs, fn)
		contents = append(contents, b.Files[fn])
	}
	if len(b.Sensors) > 0 {
		tabs = append(tabs, "sensors")
		var sl []string
		for _, s := range b.Sensors {
			mark := theme.BadgeOK.Render("PASS")
			if !s.Passed {
				mark = theme.BadgeErr.Render("FAIL")
			}
			sl = append(sl, fmt.Sprintf("%s  %s (exit %d, %dms)\n%s", mark, s.Name, s.ExitCode, s.DurationMs, s.Output))
		}
		contents = append(contents, strings.Join(sl, "\n\n"))
	}
	if len(tabs) == 0 {
		tabs = []string{"summary"}
		contents = []string{b.Summary}
	}
	if st.InspectTab >= len(tabs) {
		st.InspectTab = 0
	}
	if st.InspectTab < 0 {
		st.InspectTab = len(tabs) - 1
	}

	var tabBar []string
	for i, name := range tabs {
		if i == st.InspectTab {
			tabBar = append(tabBar, theme.TabActive.Render(name))
		} else {
			tabBar = append(tabBar, theme.TabInactive.Render(name))
		}
	}

	bodyLines := strings.Split(contents[st.InspectTab], "\n")
	maxBody := maxInt(6, height-9)
	if st.InspectScroll > maxInt(0, len(bodyLines)-maxBody) {
		st.InspectScroll = maxInt(0, len(bodyLines)-maxBody)
	}
	if st.InspectScroll < 0 {
		st.InspectScroll = 0
	}
	end := minInt(len(bodyLines), st.InspectScroll+maxBody)
	visible := strings.Join(bodyLines[st.InspectScroll:end], "\n")

	lines := []string{
		theme.AsstLabel.Render("Artifact Inspector: "+st.InspectArtifact) + "  " + theme.MetaText.Render("h/l or Tab switch file · j/k scroll · Esc back"),
		strings.Join(tabBar, " "),
		theme.Rule(maxInt(20, width-2)),
		visible,
	}
	return strings.Join(lines, "\n")
}

func colorizeDiff(theme Theme, patch string, maxLines int) string {
	rawLines := strings.Split(strings.TrimSpace(patch), "\n")
	if maxLines > 0 && len(rawLines) > maxLines {
		rawLines = append(rawLines[:maxLines], fmt.Sprintf("... (%d more diff lines)", len(rawLines)-maxLines))
	}
	out := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		switch {
		case strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++"):
			out = append(out, theme.DiffAdd.Render(l))
		case strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---"):
			out = append(out, theme.DiffDel.Render(l))
		case strings.HasPrefix(l, "@@"):
			out = append(out, theme.DiffHunk.Render(l))
		default:
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
