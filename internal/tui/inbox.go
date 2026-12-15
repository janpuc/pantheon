package tui

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
)

type InboxState struct {
	Cards                                        []brain.Task
	Cursor, InspectTab, InspectScroll, AnimFrame int
	PreviewBundles                               map[string]*ArtifactBundle
	Inspecting                                   *ArtifactBundle
	InspectArtifact, StatusNote                  string
	KittyCache                                   *kittyImgCache
	InlineImagesEnabled                          bool
}

type inboxActionPill struct {
	ID, Label, Rendered string
	Width               int
}

type inboxDetailMeta struct {
	artifactRowStart int
	artifacts        []brain.Artifact
}

func inboxCardArtifacts(card *brain.InboxCard, projectID string) []brain.Artifact {
	if card == nil {
		return nil
	}
	proj := defaultIfEmpty(projectID, "pantheon")
	return collectArtifacts(card.Artifacts, card.ArtifactID, proj, proj+"-artifact-")
}

func buildInboxActionPills(theme Theme, kb config.KeyMap, card brain.Task, hoveredTarget ...string) []inboxActionPill {
	hovered := ""
	if len(hoveredTarget) > 0 {
		hovered = hoveredTarget[0]
	}
	k := kb.Merge()
	makePill := func(id, label string, st lipgloss.Style) inboxActionPill {
		if hovered == "inbox:pill:"+id {
			st = theme.HoverBold
		}
		r := st.Render(label)
		return inboxActionPill{id, label, r, lipgloss.Width(r)}
	}
	pills := []inboxActionPill{
		makePill("approve", fmt.Sprintf("[%s] Approve", displayKey(k.Approve)), theme.BadgeOK),
		makePill("iterate", fmt.Sprintf("[%s] Iterate", displayKey(k.Iterate)), theme.BadgeInfo),
		makePill("park", fmt.Sprintf("[%s] Park", displayKey(k.Park)), theme.BadgeWarn),
		makePill("audit", fmt.Sprintf("[%s] Audit", displayKey(k.Audit)), theme.BadgeSub),
	}
	hasBundle := card.Card != nil && card.Card.ArtifactID != ""
	hasRun := card.Card != nil && card.Card.RunID != ""
	if len(inboxCardArtifacts(card.Card, card.ProjectID)) > 0 {
		pills = append(pills, makePill("pull", "[d] Pull", theme.BadgeInfo))
	}
	if hasRun {
		pills = append(pills, makePill("worker", "[w] Worker", theme.MetaText))
	}
	if hasRun || hasBundle {
		pills = append(pills, makePill("preview", "[Preview]", theme.MetaText))
	}
	if hasBundle {
		pills = append(pills, makePill("inspect", "[Enter] Inspect", theme.AsstLabel))
	}
	return pills
}

func inboxListWindow(st *InboxState, width, bodyHeight int) (listW, start, end int) {
	return splitPaneListWindow(len(st.Cards), st.Cursor, width, bodyHeight, st.StatusNote != "", 96, 0, 38)
}

func RenderInboxView(theme Theme, st *InboxState, width, height int, kbOpt ...config.KeyMap) string {
	return RenderInboxViewWithHover(theme, st, width, height, "", kbOpt...)
}

func RenderInboxViewWithHover(theme Theme, st *InboxState, width, height int, hoveredTarget string, kbOpt ...config.KeyMap) string {
	kb := config.DefaultKeyMap()
	if len(kbOpt) > 0 {
		kb = kbOpt[0].Merge()
	}
	if st.Inspecting != nil {
		return renderArtifactInspector(theme, st, width, height)
	}
	var lines []string
	if st.StatusNote != "" {
		lines = append(lines, theme.BadgeInfo.Render(st.StatusNote))
	}
	if len(st.Cards) == 0 {
		availW, availH := max(20, width), max(6, height-len(lines))
		var emptyLines []string
		if availW >= 44 && availH >= 15 {
			for _, ln := range RenderCompactBasilica(theme.Light, float64(st.AnimFrame)*0.1, false, false) {
				emptyLines = append(emptyLines, centerLineSpaces(ln, availW))
			}
			emptyLines = append(emptyLines, "")
		} else {
			emptyLines = append(emptyLines, centerLineSpaces(theme.LuminousBold.Render(BrandGlyph), availW), "")
		}
		emptyLines = append(emptyLines,
			centerLineSpaces(theme.AsstLabel.Render("Inbox clear"), availW),
			centerLineSpaces(theme.MetaText.Render("No decisions waiting"), availW), "",
			centerLineSpaces(theme.KeyCap.Render(compactKeyCap(kb.NextTab))+" "+theme.MetaText.Render("to Stream"), availW),
		)
		return strings.Join(append(lines, padCenteredContent(emptyLines, availH)), "\n")
	}
	st.Cursor = clampSlashIdx(st.Cursor, len(st.Cards))
	listW, start, end := inboxListWindow(st, width, height)
	left := renderInboxListWindow(theme, st, listW, start, end, hoveredTarget)
	return renderSplitOrStacked(theme, lines, left, width, max(4, height-len(lines)), 96, listW, end-start, false, func(dw, dh int) string {
		r, _ := renderInboxCardDetailWithMeta(theme, st, kb, st.Cards[st.Cursor], dw, dh, hoveredTarget)
		return r
	})
}

func renderSplitOrStacked(theme Theme, prefix []string, left string, width, availH, breakW, listW, listRows int, withVertRule bool, rightFn func(dw, dh int) string) string {
	if width >= breakW {
		right := rightFn(max(24, width-listW-3), availH)
		if withVertRule {
			div := strings.Join(padLinesTo(nil, max(lipgloss.Height(left), lipgloss.Height(right)), theme.Divider.Render("│")), "\n")
			return strings.Join(append(prefix, lipgloss.JoinHorizontal(lipgloss.Top, left, " ", div, " ", right)), "\n")
		}
		return strings.Join(append(prefix, lipgloss.JoinHorizontal(lipgloss.Top, left, "  ", right)), "\n")
	}
	return strings.Join(append(prefix, left, theme.Rule(max(20, width-2)), rightFn(width-2, max(4, availH-listRows-1))), "\n")
}

func renderInboxListWindow(theme Theme, st *InboxState, width, start, end int, hoveredTarget string) string {
	rowStyle, rows := theme.TextStyle.Width(width), make([]string, 0, end-start)
	for i := start; i < end; i++ {
		c := st.Cards[i]
		active := c.Status == "running" || c.Status == "queued"
		beam := theme.RenderMicroBeam(st.AnimFrame, pick(active, theme.Accent, theme.Warning), active)
		title, hov := truncateStr(c.Title, max(10, width-len(c.ProjectID)-11)), hoveredTarget == fmt.Sprintf("inbox:card:%d", i)
		switch {
		case i == st.Cursor:
			rows = append(rows, rowStyle.Render(theme.BadgeInfo.Render("▸ ")+beam+" "+theme.MetaText.Render("["+c.ProjectID+"] ")+pick(hov, theme.HoverBold, theme.AsstLabel).Render(title)))
		case hov:
			rows = append(rows, rowStyle.Render(theme.HoverRail+" "+beam+" "+theme.HoverBold.Render("["+c.ProjectID+"] "+title)))
		default:
			rows = append(rows, rowStyle.Render("  "+beam+" "+theme.MetaText.Render("["+c.ProjectID+"] "+title)))
		}
	}
	return strings.Join(rows, "\n")
}

func extractInboxCardFiles(card *brain.InboxCard) []string {
	if card == nil {
		return nil
	}
	if len(card.FilesCreated) > 0 {
		return card.FilesCreated
	}
	for _, line := range strings.Split(card.Body, "\n") {
		if rest, ok := strings.CutPrefix(line, "Files:"); ok {
			var out []string
			for _, f := range strings.Split(strings.TrimSpace(rest), ",") {
				if f = strings.TrimSpace(f); f != "" {
					out = append(out, f)
				}
			}
			return out
		}
	}
	return nil
}

func renderInboxCardDetailWithMeta(theme Theme, st *InboxState, kb config.KeyMap, card brain.Task, width, maxLines int, hoveredTarget string) (string, inboxDetailMeta) {
	meta := inboxDetailMeta{artifactRowStart: -1}
	var metaItems []string
	if rel := formatRelativeTime(card.CreatedAt); rel != "" {
		metaItems = append(metaItems, rel)
	}
	if card.Card != nil && (card.Card.Role != "" || card.Card.Model != "") {
		rBadge := fmt.Sprintf("%s / %s", card.Card.Role, shortName(card.Card.Model))
		if card.Card.RouteReason != "" {
			rBadge += fmt.Sprintf(" (%s)", card.Card.RouteReason)
		}
		metaItems = append(metaItems, rBadge)
	}
	pills := buildInboxActionPills(theme, kb, card, hoveredTarget)
	pillStrs := make([]string, len(pills))
	for i, p := range pills {
		pillStrs[i] = p.Rendered
	}
	parts := []string{
		theme.AsstLabel.Render(card.Title) + "  " + theme.BadgeInfo.Render(card.ProjectID),
		theme.MetaText.Render(strings.Join(metaItems, "  ")),
		strings.Join(pillStrs, "  "),
	}
	if c := card.Card; c != nil {
		if c.Summary != "" {
			parts = append(parts, "", sanitizeHumanText(c.Summary))
		}
		if len(c.Sensors) > 0 {
			badges := make([]string, len(c.Sensors))
			for i, s := range c.Sensors {
				badges[i] = renderSensorVerdict(theme, s, "✗")
			}
			parts = append(parts, "", strings.Join(badges, "   "))
		}
		if arts := inboxCardArtifacts(c, card.ProjectID); len(arts) > 0 {
			parts = append(parts, "", theme.ToolHeader.Render("Artifacts (click or press d to pull to cwd)"))
			meta.artifactRowStart, meta.artifacts = strings.Count(strings.Join(parts, "\n"), "\n")+1, arts
			parts = append(parts, renderArtifactPullRows(theme, arts, width, "inbox:artifact:", hoveredTarget)...)
			if imgBlk := renderAttachmentImages(theme, arts, width, st.InlineImagesEnabled, st.KittyCache); imgBlk != "" {
				parts = append(parts, "", imgBlk)
			}
		}
		if files := extractInboxCardFiles(c); len(files) > 0 {
			chips := make([]string, len(files))
			for i, f := range files {
				chips[i] = theme.CodeText.Render(f)
			}
			parts = append(parts, "", theme.MetaText.Render("Files: ")+strings.Join(chips, "  "))
		}
		if c.DiffSummary != "" && !strings.Contains(c.DiffSummary, "isolated ") {
			parts = append(parts, theme.MetaText.Render(c.DiffSummary))
		}
		if a := c.Audit; a != nil {
			auditTag := pick(a.Clean, theme.BadgeOK.Render("AUDIT CLEAN (0 blockers)"), theme.BadgeWarn.Render(fmt.Sprintf("AUDIT BLOCKERS (%d)", len(a.Blockers))))
			parts = append(parts, "", auditTag+"  "+theme.MetaText.Render(fmt.Sprintf("%s / %s (%s)", a.Role, shortName(a.Model), a.RouteReason)), a.Summary)
			for _, bl := range a.Blockers {
				parts = append(parts, "  - "+bl)
			}
		}
		if c.ArtifactID != "" && st.PreviewBundles != nil {
			if b := st.PreviewBundles[c.ArtifactID]; b != nil && b.DiffPatch != "" {
				parts = append(parts, "", theme.ToolHeader.Render("Git Diff Preview"), colorizeDiff(theme, b.DiffPatch, 10))
			}
		} else if c.Body != "" && !strings.Contains(c.Body, "Artifact:") {
			parts = append(parts, "", theme.ToolBar.Width(max(20, width-2)).Render(truncateStr(sanitizeHumanText(c.Body), 360)))
		}
	}
	out := clampDocLines(strings.Join(parts, "\n"), maxLines, theme.MetaText.Render("press Enter or click Inspect for full bundle"))
	return theme.ToolBar.Width(width).Render(out), meta
}

func inspectorTabs(b *ArtifactBundle) (tabs, contents []string) {
	if b.DiffPatch != "" {
		tabs, contents = append(tabs, "git diff"), append(contents, b.DiffPatch)
	}
	for _, fn := range slices.Sorted(maps.Keys(b.Files)) {
		tabs, contents = append(tabs, fn), append(contents, b.Files[fn])
	}
	if len(b.Sensors) > 0 {
		tabs, contents = append(tabs, "sensors"), append(contents, "__sensors__")
	}
	if len(tabs) == 0 {
		return []string{"summary"}, []string{b.Summary}
	}
	return tabs, contents
}

func renderArtifactInspector(theme Theme, st *InboxState, width, height int) string {
	b := st.Inspecting
	tabs, rawContents := inspectorTabs(b)
	st.InspectTab = ((st.InspectTab % len(tabs)) + len(tabs)) % len(tabs)
	curContent := rawContents[st.InspectTab]
	switch {
	case tabs[st.InspectTab] == "git diff":
		curContent = colorizeDiff(theme, curContent, 200)
	case curContent == "__sensors__":
		sl := make([]string, 0, len(b.Sensors))
		for _, s := range b.Sensors {
			mark := pick(s.Passed, theme.BadgeOK.Render("PASS"), theme.BadgeErr.Render("FAIL"))
			sl = append(sl, fmt.Sprintf("%s  %s (exit %d, %s)\n%s", mark, s.Name, s.ExitCode, formatHumanDuration(s.DurationMs), s.Output))
		}
		curContent = strings.Join(sl, "\n\n")
	}
	tabBar := make([]string, len(tabs))
	for i, name := range tabs {
		tabBar[i] = pick(i == st.InspectTab, theme.TabActive, theme.TabInactive).Render(name)
	}
	bodyLines, maxBody := strings.Split(curContent, "\n"), max(4, height-4)
	st.InspectScroll = max(0, min(max(0, len(bodyLines)-maxBody), st.InspectScroll))
	title := "Verified Bundle" + pick(b.ProjectID != "", " / "+b.ProjectID, "")
	return strings.Join([]string{
		theme.AsstLabel.Render(title) + "  " + theme.MetaText.Render("h/l or click tab   j/k scroll   d pull   Esc back"),
		strings.Join(tabBar, " "),
		theme.Rule(max(20, width-2)),
		strings.Join(bodyLines[st.InspectScroll:min(len(bodyLines), st.InspectScroll+maxBody)], "\n"),
	}, "\n")
}

func colorizeDiff(theme Theme, patch string, maxLines int) string {
	rawLines := strings.Split(strings.TrimSpace(patch), "\n")
	if maxLines > 0 && len(rawLines) > maxLines {
		rawLines = append(rawLines[:maxLines], fmt.Sprintf("(%d more diff lines)", len(rawLines)-maxLines))
	}
	out := make([]string, len(rawLines))
	for i, l := range rawLines {
		switch {
		case strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++"):
			out[i] = theme.DiffAdd.Render(l)
		case strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---"):
			out[i] = theme.DiffDel.Render(l)
		case strings.HasPrefix(l, "@@"):
			out[i] = theme.DiffHunk.Render(l)
		default:
			out[i] = l
		}
	}
	return strings.Join(out, "\n")
}

type ProjectsState struct {
	Projects                  []brain.Project
	Cursor, AnimFrame         int
	SelectedRunID, StatusNote string
	Detail                    *ProjectDetail
	StepRail                  []brain.RunStep
	Claims                    []brain.Claim
}

var (
	rawArtifactURIRe = regexp.MustCompile(`artifact://[0-9A-Za-z_-]{8,}`)
	rawULIDRe        = regexp.MustCompile(`\b01[0-9A-HJKMNP-TV-Z]{24}\b`)
)

func sanitizeHumanText(s string) string {
	if s = strings.TrimSpace(s); s == "" {
		return ""
	}
	s = rawULIDRe.ReplaceAllString(rawArtifactURIRe.ReplaceAllString(s, "verified bundle"), "latest run")
	s = strings.ReplaceAll(strings.ReplaceAll(s, "Run latest run", "Latest run"), "produced artifact verified bundle", "produced a verified bundle")
	return strings.TrimSpace(s)
}

func formatRelativeTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := max(0, time.Since(t))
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

func formatHumanDuration(ms int64) string {
	return pick(ms < 1000, fmt.Sprintf("%dms", ms), fmt.Sprintf("%.1fs", float64(ms)/1000.0))
}

func listWindowBounds(total, cursor, maxRows int) (start, end int) {
	if total <= 0 {
		return 0, 0
	}
	if maxRows <= 0 || total <= maxRows {
		return 0, total
	}
	if cur := clampSlashIdx(cursor, total); cur >= maxRows {
		start = cur - maxRows + 1
	}
	return start, min(total, start+maxRows)
}

func projectListWindow(st *ProjectsState, width, bodyHeight int) (listW, start, end int) {
	return splitPaneListWindow(len(st.Projects), st.Cursor, width, bodyHeight, st.StatusNote != "", 76, 20, 32)
}

func RenderProjectsView(theme Theme, st *ProjectsState, recentRuns []brain.Run, width, height int, _ ...config.KeyMap) string {
	var lines []string
	if st.StatusNote != "" {
		lines = append(lines, theme.BadgeInfo.Render(st.StatusNote))
	}
	if len(st.Projects) == 0 {
		empty := strings.Join([]string{theme.LuminousBold.Render(BrandGlyph), "", theme.AsstLabel.Render("No projects yet"), theme.MetaText.Render("Use /spark <idea> in Stream to create one")}, "\n")
		return strings.Join(append(lines, lipgloss.Place(max(20, width), max(6, height-len(lines)), lipgloss.Center, lipgloss.Center, empty)), "\n")
	}
	st.Cursor = clampSlashIdx(st.Cursor, len(st.Projects))
	listW, start, end := projectListWindow(st, width, height)
	rowStyle, rows := theme.TextStyle.Width(listW), make([]string, 0, end-start)
	for i := start; i < end; i++ {
		p := st.Projects[i]
		stage := string(p.Stage)
		name := truncateStr(p.Name, max(10, listW-len(stage)-5))
		rows = append(rows, rowStyle.Render(pick(i == st.Cursor,
			theme.BadgeInfo.Render("▸ ")+theme.AsstLabel.Render(name)+"  "+theme.MetaText.Render(stage),
			"  "+theme.MetaText.Render(name)+"  "+theme.Divider.Render(stage))))
	}
	return renderSplitOrStacked(theme, lines, strings.Join(rows, "\n"), width, max(4, height-len(lines)), 76, listW, end-start, true, func(dw, dh int) string {
		r, _ := renderProjectDetail(theme, st, recentRuns, dw, dh)
		return r
	})
}

type projectRunMeta struct {
	runsStartRow int
	visibleRuns  []brain.Run
}

func projectDetailRuns(st *ProjectsState, recentRuns []brain.Run) []brain.Run {
	if len(st.Projects) == 0 {
		return nil
	}
	proj := st.Projects[clampSlashIdx(st.Cursor, len(st.Projects))]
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
	headLeft := theme.AsstLabel.Render(proj.Name) + "  " + theme.BadgeInfo.Render(string(proj.Stage))
	mountHint := theme.KeyCap.Render("↵") + " " + theme.MetaText.Render("Mount in Stream")
	head := headLeft
	if lipgloss.Width(headLeft)+lipgloss.Width(mountHint)+2 <= width {
		head = spreadLine(headLeft, mountHint, width, 2)
	}
	parts := []string{head, theme.MetaText.Render("branch: " + proj.DefaultBranch)}

	hasDetail := st.Detail != nil && st.Detail.Project.ID == proj.ID
	resume := proj.Resume
	if hasDetail && st.Detail.Project.Resume != nil {
		resume = st.Detail.Project.Resume
	}
	if resume != nil {
		parts = append(parts, "", theme.AsstLabel.Render("Summary"),
			"  • Current:  "+truncateStr(sanitizeHumanText(resume.CurrentState), max(20, width-14)),
			"  • Verified: "+pick(strings.TrimSpace(resume.LastVerifiedArtifact) != "", "Verified bundle ready", "none yet"),
			"  • Next:     "+truncateStr(sanitizeHumanText(resume.NextSuggestedAction), max(20, width-14)))
	}

	runs := projectDetailRuns(st, recentRuns)
	parts = append(parts, "", theme.AsstLabel.Render("Runs"))
	meta := projectRunMeta{runsStartRow: len(parts)}
	if len(runs) == 0 {
		parts = append(parts, theme.MetaText.Render("  no runs recorded"))
	} else {
		meta.visibleRuns = runs[:min(4, len(runs))]
		for _, r := range meta.visibleRuns {
			badge := theme.MetaText.Render(r.Status)
			switch r.Status {
			case "succeeded":
				badge = theme.BadgeOK.Render("succeeded")
			case "running", "queued":
				badge = theme.RenderMicroBeam(st.AnimFrame, theme.Accent, true) + " " + theme.BadgeInfo.Render(fmt.Sprintf("%s %s", r.Status, time.Since(r.StartedAt).Round(time.Second)))
			case "failed", "timed_out":
				badge = theme.BadgeErr.Render(r.Status)
			}
			info := strings.Join(appendNonEmpty(nil, formatRelativeTime(r.StartedAt), pick(r.Model != "", truncateStr(shortName(r.Model), 22), ""), pluralize(r.Steps, "step", "steps")), "  ")
			sel := st.SelectedRunID != "" && r.ID == st.SelectedRunID
			parts = append(parts, pick(sel, theme.BadgeInfo.Render("▸ "), "  ")+badge+"  "+pick(sel, theme.AsstLabel, theme.MetaText).Render(info))
		}
	}

	if len(st.StepRail) > 0 {
		parts = append(parts, "", theme.ToolHeader.Render("Step Rail"))
		for _, step := range st.StepRail[:min(5, len(st.StepRail))] {
			statusMark := pick(step.Status == "done", theme.BadgeOK.Render("✓"), pick(step.Status == "failed", theme.BadgeErr.Render("✗"), theme.RenderMicroBeam(st.AnimFrame, theme.Accent, true)))
			metaTxt := fmt.Sprintf("%s  %s", step.Phase, formatHumanDuration(step.ElapsedMs)) + pick(step.Model != "", "  "+shortName(step.Model), "")
			parts = append(parts, fmt.Sprintf("  %s %-16s %s", statusMark, truncateStr(step.StepName, 16), theme.MetaText.Render(metaTxt)))
		}
	}

	claims := st.Claims
	if hasDetail && len(st.Detail.Claims) > 0 {
		claims = st.Detail.Claims
	}
	parts = append(parts, "", theme.AsstLabel.Render(fmt.Sprintf("Memory (%d)", len(claims))))
	if len(claims) == 0 {
		parts = append(parts, theme.MetaText.Render("  no active memories"))
	} else {
		for _, c := range claims[:min(5, len(claims))] {
			parts = append(parts, fmt.Sprintf("  %s  %s", theme.BadgeSub.Render(string(c.Layer)), truncateStr(sanitizeHumanText(c.Statement), max(16, width-16))))
		}
	}
	if hasDetail && st.Detail.CompiledContext != nil {
		cc := st.Detail.CompiledContext
		parts = append(parts, "", theme.AsstLabel.Render(fmt.Sprintf("Project context (%d tokens)", cc.TokenCount)), theme.MetaText.Render(truncateStr(sanitizeHumanText(cc.PacketMarkdown), 240)))
	}
	return theme.TextStyle.Width(width).Render(clampDocLines(strings.Join(parts, "\n"), maxLines, "")), meta
}
