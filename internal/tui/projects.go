package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
)

// ProjectsState tracks selected project, detail packet, runs, and Brain claims.
type ProjectsState struct {
	Projects   []brain.Project
	Cursor     int
	Detail     *ProjectDetail
	Claims     []brain.Claim
	StatusNote string
}

// RenderProjectsView renders the Projects, live Runs, and Brain Context Packet view.
func RenderProjectsView(theme Theme, st *ProjectsState, recentRuns []brain.Run, width, height int) string {
	var lines []string
	head := theme.AsstLabel.Render(fmt.Sprintf("Projects and Brain (%d)", len(st.Projects)))
	keys := theme.MetaText.Render("j/k select · Enter mount /in project · c cancel active run · r reload")
	lines = append(lines, head+"   "+keys)
	if st.StatusNote != "" {
		lines = append(lines, theme.BadgeInfo.Render(st.StatusNote))
	}
	lines = append(lines, theme.Rule(maxInt(20, width-2)))

	if len(st.Projects) == 0 {
		lines = append(lines, "", theme.MetaText.Render("No projects yet. Use /spark <idea> in Stream to create one."))
		return strings.Join(lines, "\n")
	}
	if st.Cursor >= len(st.Projects) {
		st.Cursor = len(st.Projects) - 1
	}
	if st.Cursor < 0 {
		st.Cursor = 0
	}

	if width >= 96 {
		leftW := minInt(36, width/3)
		rightW := width - leftW - 3
		left := renderProjectList(theme, st, leftW)
		right := renderProjectDetail(theme, st, recentRuns, rightW, height-5)
		lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, left, "  ", right))
	} else {
		lines = append(lines, renderProjectList(theme, st, width-2))
		lines = append(lines, theme.Rule(maxInt(20, width-2)))
		lines = append(lines, renderProjectDetail(theme, st, recentRuns, width-2, maxInt(10, height/2)))
	}
	return strings.Join(lines, "\n")
}

func renderProjectList(theme Theme, st *ProjectsState, width int) string {
	var rows []string
	for i, p := range st.Projects {
		prefix := "  "
		if i == st.Cursor {
			prefix = "▸ "
		}
		stage := string(p.Stage)
		row := fmt.Sprintf("%s%-14s [%s]", prefix, truncateStr(p.Name, maxInt(10, width-len(stage)-6)), stage)
		if i == st.Cursor {
			rows = append(rows, theme.SelectedRow.Width(width).Render(row))
		} else {
			rows = append(rows, lipgloss.NewStyle().Width(width).Render(row))
		}
	}
	return strings.Join(rows, "\n")
}

func renderProjectDetail(theme Theme, st *ProjectsState, recentRuns []brain.Run, width, maxLines int) string {
	proj := st.Projects[st.Cursor]
	var parts []string
	parts = append(parts, theme.AsstLabel.Render(proj.Name)+"  "+theme.BadgeInfo.Render(string(proj.Stage)))
	parts = append(parts, theme.MetaText.Render("id: "+proj.ID+" · branch: "+proj.DefaultBranch))

	// Show runs for this project (falling back to global recent runs).
	runs := recentRuns
	if st.Detail != nil && st.Detail.Project.ID == proj.ID && len(st.Detail.Runs) > 0 {
		runs = st.Detail.Runs
	}
	parts = append(parts, "", theme.ToolHeader.Render("Runs"))
	if len(runs) == 0 {
		parts = append(parts, theme.MetaText.Render("  no runs recorded"))
	} else {
		limit := minInt(4, len(runs))
		for _, r := range runs[:limit] {
			badge := theme.MetaText.Render(r.Status)
			switch r.Status {
			case "succeeded":
				badge = theme.BadgeOK.Render("succeeded")
			case "running", "queued":
				elapsed := time.Since(r.StartedAt).Round(time.Second)
				badge = theme.BadgeInfo.Render(fmt.Sprintf("%s %s", r.Status, elapsed))
			case "failed", "timed_out":
				badge = theme.BadgeErr.Render(r.Status)
			}
			parts = append(parts, fmt.Sprintf("  %s  %s · %s · steps=%d", badge, truncateStr(r.ID, 12), truncateStr(r.Model, 24), r.Steps))
		}
	}

	// Brain Claims
	claims := st.Claims
	if st.Detail != nil && st.Detail.Project.ID == proj.ID && len(st.Detail.Claims) > 0 {
		claims = st.Detail.Claims
	}
	parts = append(parts, "", theme.ToolHeader.Render(fmt.Sprintf("Brain Claims (%d)", len(claims))))
	if len(claims) == 0 {
		parts = append(parts, theme.MetaText.Render("  no active claims"))
	} else {
		for _, c := range claims[:minInt(5, len(claims))] {
			parts = append(parts, fmt.Sprintf("  %s %s", theme.BadgeSub.Render("["+string(c.Layer)+"]"), truncateStr(c.Statement, maxInt(16, width-16))))
		}
	}

	// Compiled Context Packet preview
	if st.Detail != nil && st.Detail.Project.ID == proj.ID && st.Detail.CompiledContext != nil {
		cc := st.Detail.CompiledContext
		parts = append(parts, "", theme.ToolHeader.Render(fmt.Sprintf("Compiled Context Packet (v%d · %d tok)", cc.Version, cc.TokenCount)))
		parts = append(parts, theme.MetaText.Render(truncateStr(cc.PacketMarkdown, 420)))
	}

	out := strings.Join(parts, "\n")
	if maxLines > 4 {
		ls := strings.Split(out, "\n")
		if len(ls) > maxLines {
			ls = ls[:maxLines]
			out = strings.Join(ls, "\n")
		}
	}
	return theme.ToolBar.Width(width).Render(out)
}
