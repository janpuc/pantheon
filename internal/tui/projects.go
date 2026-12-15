package tui

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
)

// ProjectsState tracks selected project, detail packet, runs, Step Rail, and Brain claims.
type ProjectsState struct {
	Projects      []brain.Project
	Cursor        int
	SelectedRunID string
	Detail        *ProjectDetail
	StepRail      []brain.RunStep
	Claims        []brain.Claim
	StatusNote    string
	AnimFrame     int
}

var (
	rawArtifactURIRe = regexp.MustCompile(`artifact://[0-9A-Za-z_-]{8,}`)
	rawULIDRe        = regexp.MustCompile(`\b01[0-9A-HJKMNP-TV-Z]{24}\b`)
)

// sanitizeHumanText removes raw ULIDs and artifact:// URIs from human-facing display strings.
func sanitizeHumanText(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = rawArtifactURIRe.ReplaceAllString(s, "verified bundle")
	s = rawULIDRe.ReplaceAllString(s, "latest run")
	s = strings.ReplaceAll(s, "Run latest run", "Latest run")
	s = strings.ReplaceAll(s, "produced artifact verified bundle", "produced a verified bundle")
	return strings.TrimSpace(s)
}

// formatRelativeTime returns a compact human relative timestamp ("just now", "5m ago", "2h ago", "3d ago").
func formatRelativeTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// formatHumanDuration formats milliseconds cleanly ("320ms" under 1s, "41.4s" for >= 1s).
func formatHumanDuration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
}

func listWindowBounds(total, cursor, maxRows int) (start, end int) {
	if total <= 0 {
		return 0, 0
	}
	if maxRows <= 0 || total <= maxRows {
		return 0, total
	}
	cur := minInt(maxInt(0, cursor), total-1)
	if cur >= maxRows {
		start = cur - maxRows + 1
	}
	end = minInt(total, start+maxRows)
	return start, end
}

func projectListWindow(st *ProjectsState, width, bodyHeight int) (listW, start, end int) {
	availH := maxInt(4, bodyHeight)
	if st.StatusNote != "" {
		availH = maxInt(4, bodyHeight-1)
	}
	maxListH := availH
	if width >= 76 {
		listW = minInt(32, maxInt(20, width/3))
	} else {
		listW = maxInt(20, width-2)
		maxListH = maxInt(2, availH/3)
	}
	start, end = listWindowBounds(len(st.Projects), st.Cursor, maxListH)
	return listW, start, end
}

// RenderProjectsView renders the Projects, live Runs, and Brain Context Packet view cleanly clamped to height.
func RenderProjectsView(theme Theme, st *ProjectsState, recentRuns []brain.Run, width, height int, kbOpt ...config.KeyMap) string {
	_ = kbOpt
	var lines []string
	if st.StatusNote != "" {
		lines = append(lines, theme.BadgeInfo.Render(st.StatusNote))
	}

	if len(st.Projects) == 0 {
		phiCol := lipgloss.Color("#38bdf8")
		if theme.Light {
			phiCol = lipgloss.Color("#0284c7")
		}
		empty := strings.Join([]string{
			lipgloss.NewStyle().Foreground(phiCol).Bold(true).Render(BrandGlyph),
			"",
			theme.AsstLabel.Render("No projects yet"),
			theme.MetaText.Render("Use /spark <idea> in Stream to create one"),
		}, "\n")
		centered := lipgloss.Place(maxInt(20, width), maxInt(6, height-len(lines)), lipgloss.Center, lipgloss.Center, empty)
		if len(lines) > 0 {
			return strings.Join(lines, "\n") + "\n" + centered
		}
		return centered
	}
	if st.Cursor >= len(st.Projects) {
		st.Cursor = len(st.Projects) - 1
	}
	if st.Cursor < 0 {
		st.Cursor = 0
	}

	availH := maxInt(4, height-len(lines))
	listW, start, end := projectListWindow(st, width, height)
	if width >= 76 {
		rightW := maxInt(24, width-listW-3)
		left := renderProjectListWindow(theme, st, listW, start, end)
		right, _ := renderProjectDetail(theme, st, recentRuns, rightW, availH)
		divLines := make([]string, maxInt(lipgloss.Height(left), lipgloss.Height(right)))
		faintPipe := theme.Divider.Render("│")
		for i := range divLines {
			divLines[i] = faintPipe
		}
		divider := strings.Join(divLines, "\n")
		lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, left, " ", divider, " ", right))
	} else {
		listRows := end - start
		lines = append(lines, renderProjectListWindow(theme, st, listW, start, end))
		lines = append(lines, theme.Rule(maxInt(20, width-2)))
		right, _ := renderProjectDetail(theme, st, recentRuns, width-2, maxInt(4, availH-listRows-1))
		lines = append(lines, right)
	}
	return strings.Join(lines, "\n")
}

func renderProjectListWindow(theme Theme, st *ProjectsState, width, start, end int) string {
	var rows []string
	for i := start; i < end; i++ {
		p := st.Projects[i]
		stage := string(p.Stage)
		name := truncateStr(p.Name, maxInt(10, width-len(stage)-5))
		if i == st.Cursor {
			row := theme.BadgeInfo.Render("▸ ") + theme.AsstLabel.Render(name) + "  " + theme.MetaText.Render(stage)
			rows = append(rows, lipgloss.NewStyle().Width(width).Render(row))
		} else {
			row := "  " + theme.MetaText.Render(name) + "  " + theme.Divider.Render(stage)
			rows = append(rows, lipgloss.NewStyle().Width(width).Render(row))
		}
	}
	return strings.Join(rows, "\n")
}

type projectRunMeta struct {
	runsStartRow int
	visibleRuns  []brain.Run
}

func projectDetailRuns(st *ProjectsState, recentRuns []brain.Run) []brain.Run {
	if len(st.Projects) == 0 {
		return nil
	}
	idx := minInt(maxInt(0, st.Cursor), len(st.Projects)-1)
	proj := st.Projects[idx]
	if st.Detail != nil && st.Detail.Project.ID == proj.ID {
		return st.Detail.Runs
	}
	var filtered []brain.Run
	for _, r := range recentRuns {
		if r.ProjectID == proj.ID {
			filtered = append(filtered, r)
		}
	}
	return filtered
}

func renderProjectDetail(theme Theme, st *ProjectsState, recentRuns []brain.Run, width, maxLines int) (string, projectRunMeta) {
	proj := st.Projects[st.Cursor]
	sectionTitle := lipgloss.NewStyle().Foreground(theme.Text).Bold(true)
	var parts []string
	headLeft := theme.AsstLabel.Render(proj.Name) + "  " + theme.BadgeInfo.Render(string(proj.Stage))
	mountHint := theme.KeyCap.Render("↵") + " " + theme.MetaText.Render("Mount in Stream")
	if lipgloss.Width(headLeft)+lipgloss.Width(mountHint)+2 <= width {
		gap := maxInt(2, width-lipgloss.Width(headLeft)-lipgloss.Width(mountHint))
		parts = append(parts, headLeft+strings.Repeat(" ", gap)+mountHint)
	} else {
		parts = append(parts, headLeft)
	}
	parts = append(parts, theme.MetaText.Render("branch: "+proj.DefaultBranch))

	// 30-Second Summary Header (zero raw artifact URIs)
	resume := proj.Resume
	if st.Detail != nil && st.Detail.Project.ID == proj.ID && st.Detail.Project.Resume != nil {
		resume = st.Detail.Project.Resume
	}
	if resume != nil {
		parts = append(parts, "", sectionTitle.Render("Summary"))
		parts = append(parts, "  • Current:  "+truncateStr(sanitizeHumanText(resume.CurrentState), maxInt(20, width-14)))
		verifiedLabel := "none yet"
		if strings.TrimSpace(resume.LastVerifiedArtifact) != "" {
			verifiedLabel = "Verified bundle ready"
		}
		parts = append(parts, "  • Verified: "+verifiedLabel)
		parts = append(parts, "  • Next:     "+truncateStr(sanitizeHumanText(resume.NextSuggestedAction), maxInt(20, width-14)))
	}

	// Runs for this project (human-readable status, relative time, model, steps; zero raw ULIDs)
	runs := projectDetailRuns(st, recentRuns)
	parts = append(parts, "", sectionTitle.Render("Runs"))
	meta := projectRunMeta{runsStartRow: len(parts)}
	if len(runs) == 0 {
		parts = append(parts, theme.MetaText.Render("  no runs recorded"))
	} else {
		limit := minInt(4, len(runs))
		meta.visibleRuns = runs[:limit]
		for _, r := range runs[:limit] {
			badge := theme.MetaText.Render(r.Status)
			switch r.Status {
			case "succeeded":
				badge = theme.BadgeOK.Render("succeeded")
			case "running", "queued":
				elapsed := time.Since(r.StartedAt).Round(time.Second)
				badge = theme.RenderMicroBeam(st.AnimFrame, theme.Accent, true) + " " + theme.BadgeInfo.Render(fmt.Sprintf("%s %s", r.Status, elapsed))
			case "failed", "timed_out":
				badge = theme.BadgeErr.Render(r.Status)
			}
			rel := formatRelativeTime(r.StartedAt)
			stepWord := "steps"
			if r.Steps == 1 {
				stepWord = "step"
			}
			infoParts := []string{}
			if rel != "" {
				infoParts = append(infoParts, rel)
			}
			if r.Model != "" {
				infoParts = append(infoParts, truncateStr(shortName(r.Model), 22))
			}
			infoParts = append(infoParts, fmt.Sprintf("%d %s", r.Steps, stepWord))
			info := strings.Join(infoParts, "  ")

			selected := st.SelectedRunID != "" && r.ID == st.SelectedRunID
			if selected {
				parts = append(parts, theme.BadgeInfo.Render("▸ ")+badge+"  "+theme.AsstLabel.Render(info))
			} else {
				parts = append(parts, "  "+badge+"  "+theme.MetaText.Render(info))
			}
		}
	}

	// Vertical Step Rail for selected or latest run (no raw ULID in heading)
	if len(st.StepRail) > 0 {
		parts = append(parts, "", theme.ToolHeader.Render("Step Rail"))
		for _, step := range st.StepRail[:minInt(5, len(st.StepRail))] {
			var statusMark string
			switch step.Status {
			case "done":
				statusMark = theme.BadgeOK.Render("✓")
			case "failed":
				statusMark = theme.BadgeErr.Render("✗")
			default:
				statusMark = theme.RenderMicroBeam(st.AnimFrame, theme.Accent, true)
			}
			metaTxt := fmt.Sprintf("%s  %s", step.Phase, formatHumanDuration(step.ElapsedMs))
			if step.Model != "" {
				metaTxt += "  " + shortName(step.Model)
			}
			parts = append(parts, fmt.Sprintf("  %s %-16s %s", statusMark, truncateStr(step.StepName, 16), theme.MetaText.Render(metaTxt)))
		}
	}

	// Memory claims (human prose, zero square brackets or raw ULIDs)
	claims := st.Claims
	if st.Detail != nil && st.Detail.Project.ID == proj.ID && len(st.Detail.Claims) > 0 {
		claims = st.Detail.Claims
	}
	parts = append(parts, "", sectionTitle.Render(fmt.Sprintf("Memory (%d)", len(claims))))
	if len(claims) == 0 {
		parts = append(parts, theme.MetaText.Render("  no active memories"))
	} else {
		for _, c := range claims[:minInt(5, len(claims))] {
			cleanStmt := sanitizeHumanText(c.Statement)
			parts = append(parts, fmt.Sprintf("  %s  %s", theme.BadgeSub.Render(string(c.Layer)), truncateStr(cleanStmt, maxInt(16, width-16))))
		}
	}

	// Compiled Context Packet preview (only if space allows)
	if st.Detail != nil && st.Detail.Project.ID == proj.ID && st.Detail.CompiledContext != nil {
		cc := st.Detail.CompiledContext
		parts = append(parts, "", sectionTitle.Render(fmt.Sprintf("Project context (%d tokens)", cc.TokenCount)))
		parts = append(parts, theme.MetaText.Render(truncateStr(sanitizeHumanText(cc.PacketMarkdown), 240)))
	}

	out := strings.Join(parts, "\n")
	if maxLines > 0 {
		ls := strings.Split(out, "\n")
		if len(ls) > maxLines {
			ls = ls[:maxLines]
			out = strings.Join(ls, "\n")
		}
	}
	return lipgloss.NewStyle().Width(width).Render(out), meta
}
