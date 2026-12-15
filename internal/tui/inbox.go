package tui

import (
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
)

// InboxState tracks triage cursor and optional full artifact inspector overlay.
type InboxState struct {
	Cards           []brain.Task
	Cursor          int
	PreviewBundles  map[string]*ArtifactBundle
	Inspecting      *ArtifactBundle
	InspectArtifact string
	InspectTab      int
	InspectScroll   int
	StatusNote      string
	AnimFrame       int
}

type inboxActionPill struct {
	ID       string // approve | iterate | park | audit | pull | worker | preview | inspect
	Label    string
	Rendered string
	Width    int
}

type inboxDetailMeta struct {
	artifactRowStart int // -1 if no artifact rows rendered
	artifacts        []brain.Artifact
}

// inboxCardArtifacts returns all downloadable artifacts on an Inbox card in display order.
func inboxCardArtifacts(card *brain.InboxCard, projectID string) []brain.Artifact {
	if card == nil {
		return nil
	}
	var out []brain.Artifact
	seen := make(map[string]bool)
	for _, a := range card.Artifacts {
		id := strings.TrimSpace(a.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if strings.TrimSpace(a.Filename) == "" {
			a.Filename = fmt.Sprintf("%s-artifact-%s", defaultIfEmpty(projectID, "pantheon"), truncateStr(strings.TrimPrefix(id, "artifact://"), 8))
		}
		out = append(out, a)
	}
	if aid := strings.TrimSpace(card.ArtifactID); aid != "" && !seen[aid] {
		seen[aid] = true
		out = append(out, brain.Artifact{
			ID:       aid,
			Filename: fmt.Sprintf("%s-bundle.json", defaultIfEmpty(projectID, "pantheon")),
		})
	}
	return out
}

func buildInboxActionPills(theme Theme, kb config.KeyMap, card brain.Task, hoveredTarget ...string) []inboxActionPill {
	hovered := ""
	if len(hoveredTarget) > 0 {
		hovered = hoveredTarget[0]
	}
	hoverStyle := lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true)
	k := kb.Merge()
	makePill := func(id, label string, style lipgloss.Style) inboxActionPill {
		if hovered == "inbox:pill:"+id {
			style = hoverStyle
		}
		r := style.Render(label)
		return inboxActionPill{ID: id, Label: label, Rendered: r, Width: lipgloss.Width(r)}
	}
	pills := []inboxActionPill{
		makePill("approve", fmt.Sprintf("[%s] Approve", displayKey(k.Approve)), theme.BadgeOK),
		makePill("iterate", fmt.Sprintf("[%s] Iterate", displayKey(k.Iterate)), theme.BadgeInfo),
		makePill("park", fmt.Sprintf("[%s] Park", displayKey(k.Park)), theme.BadgeWarn),
		makePill("audit", fmt.Sprintf("[%s] Audit", displayKey(k.Audit)), theme.BadgeSub),
	}
	arts := inboxCardArtifacts(card.Card, card.ProjectID)
	hasArtifact := len(arts) > 0
	hasPrimaryBundle := card.Card != nil && card.Card.ArtifactID != ""
	hasRun := card.Card != nil && card.Card.RunID != ""
	if hasArtifact {
		pills = append(pills, makePill("pull", "[d] Pull", theme.BadgeInfo))
	}
	if hasRun {
		pills = append(pills, makePill("worker", "[w] Worker", theme.MetaText))
	}
	if hasRun || hasPrimaryBundle {
		pills = append(pills, makePill("preview", "[Preview]", theme.MetaText))
	}
	if hasPrimaryBundle {
		pills = append(pills, makePill("inspect", "[Enter] Inspect", theme.AsstLabel))
	}
	return pills
}

func renderInboxActionBar(theme Theme, kb config.KeyMap, card brain.Task, hoveredTarget string) string {
	pills := buildInboxActionPills(theme, kb, card, hoveredTarget)
	parts := make([]string, 0, len(pills))
	for _, p := range pills {
		parts = append(parts, p.Rendered)
	}
	return strings.Join(parts, "  ")
}

func inboxListWindow(st *InboxState, width, bodyHeight int) (listW, start, end int) {
	availH := maxInt(4, bodyHeight)
	if st.StatusNote != "" {
		availH = maxInt(4, bodyHeight-1)
	}
	maxListH := availH
	if width >= 96 {
		listW = minInt(38, width/3)
	} else {
		listW = maxInt(20, width-2)
		maxListH = maxInt(2, availH/3)
	}
	start, end = listWindowBounds(len(st.Cards), st.Cursor, maxListH)
	return listW, start, end
}

// RenderInboxView renders the Inbox triage queue cleanly clamped to height with zero raw ULIDs.
func RenderInboxView(theme Theme, st *InboxState, width, height int, kbOpt ...config.KeyMap) string {
	return RenderInboxViewWithHover(theme, st, width, height, "", kbOpt...)
}

// RenderInboxViewWithHover renders the Inbox triage queue with paired Oculus ice hover highlights.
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
		availW := maxInt(20, width)
		availH := maxInt(6, height-len(lines))
		nextKey := compactKeyCap(kb.NextTab)
		var emptyLines []string
		if availW >= 44 && availH >= 15 {
			t := float64(st.AnimFrame) * 0.1
			for _, ln := range RenderCompactBasilica(theme.Light, t, false, false) {
				emptyLines = append(emptyLines, centerLineSpaces(ln, availW))
			}
			emptyLines = append(emptyLines, "")
		} else {
			phiCol := lipgloss.Color("#38bdf8")
			if theme.Light {
				phiCol = lipgloss.Color("#0284c7")
			}
			emptyLines = append(emptyLines, centerLineSpaces(lipgloss.NewStyle().Foreground(phiCol).Bold(true).Render(BrandGlyph), availW), "")
		}
		emptyLines = append(emptyLines,
			centerLineSpaces(theme.AsstLabel.Render("Inbox clear"), availW),
			centerLineSpaces(theme.MetaText.Render("No decisions waiting"), availW),
			"",
			centerLineSpaces(theme.KeyCap.Render(nextKey)+" "+theme.MetaText.Render("to Stream"), availW),
		)
		if availH > len(emptyLines) {
			topPad := (availH - len(emptyLines)) / 2
			padded := make([]string, 0, topPad+len(emptyLines))
			for i := 0; i < topPad; i++ {
				padded = append(padded, "")
			}
			emptyLines = append(padded, emptyLines...)
		}
		centered := strings.Join(emptyLines, "\n")
		if len(lines) > 0 {
			return strings.Join(lines, "\n") + "\n" + centered
		}
		return centered
	}

	if st.Cursor >= len(st.Cards) {
		st.Cursor = len(st.Cards) - 1
	}
	if st.Cursor < 0 {
		st.Cursor = 0
	}

	availH := maxInt(4, height-len(lines))
	listW, start, end := inboxListWindow(st, width, height)
	if width >= 96 {
		detailW := maxInt(24, width-listW-3)
		left := renderInboxListWindow(theme, st, listW, start, end, hoveredTarget)
		right, _ := renderInboxCardDetailWithMeta(theme, st, kb, st.Cards[st.Cursor], detailW, availH, hoveredTarget)
		lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, left, "  ", right))
	} else {
		listRows := end - start
		lines = append(lines, renderInboxListWindow(theme, st, listW, start, end, hoveredTarget))
		lines = append(lines, theme.Rule(maxInt(20, width-2)))
		right, _ := renderInboxCardDetailWithMeta(theme, st, kb, st.Cards[st.Cursor], width-2, maxInt(4, availH-listRows-1), hoveredTarget)
		lines = append(lines, right)
	}
	return strings.Join(lines, "\n")
}

func renderInboxListWindow(theme Theme, st *InboxState, width, start, end int, hoveredTarget string) string {
	hoverCol := theme.HoverColor()
	hoverStyle := lipgloss.NewStyle().Foreground(hoverCol).Bold(true)
	var rows []string
	for i := start; i < end; i++ {
		c := st.Cards[i]
		isRunning := c.Status == "running" || c.Status == "queued"
		beam := theme.RenderMicroBeam(st.AnimFrame, theme.Warning, false)
		if isRunning {
			beam = theme.RenderMicroBeam(st.AnimFrame, theme.Accent, true)
		}
		title := truncateStr(c.Title, maxInt(10, width-len(c.ProjectID)-11))
		isHovered := hoveredTarget == fmt.Sprintf("inbox:card:%d", i)
		if i == st.Cursor {
			titleStyle := theme.AsstLabel
			if isHovered {
				titleStyle = hoverStyle
			}
			row := theme.BadgeInfo.Render("▸ ") + beam + " " + theme.MetaText.Render("["+c.ProjectID+"] ") + titleStyle.Render(title)
			rows = append(rows, lipgloss.NewStyle().Width(width).Render(row))
		} else if isHovered {
			row := lipgloss.NewStyle().Foreground(hoverCol).Render("▏ ") + beam + " " + hoverStyle.Render("["+c.ProjectID+"] "+title)
			rows = append(rows, lipgloss.NewStyle().Width(width).Render(row))
		} else {
			row := "  " + beam + " " + theme.MetaText.Render("["+c.ProjectID+"] "+title)
			rows = append(rows, lipgloss.NewStyle().Width(width).Render(row))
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
		if strings.HasPrefix(line, "Files:") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "Files:"))
			var out []string
			for _, f := range strings.Split(rest, ",") {
				if f = strings.TrimSpace(f); f != "" {
					out = append(out, f)
				}
			}
			return out
		}
	}
	return nil
}

func renderInboxCardDetail(theme Theme, st *InboxState, kb config.KeyMap, card brain.Task, width, maxLines int) string {
	out, _ := renderInboxCardDetailWithMeta(theme, st, kb, card, width, maxLines, "")
	return out
}

func renderInboxCardDetailWithMeta(theme Theme, st *InboxState, kb config.KeyMap, card brain.Task, width, maxLines int, hoveredTarget string) (string, inboxDetailMeta) {
	meta := inboxDetailMeta{artifactRowStart: -1}
	hoverStyle := lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true)
	var parts []string
	// Row 0: title + project badge
	parts = append(parts, theme.AsstLabel.Render(card.Title)+"  "+theme.BadgeInfo.Render(card.ProjectID))
	// Row 1: human metadata (relative time + route; zero raw ULIDs or HUMAN GATE labels)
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
	parts = append(parts, theme.MetaText.Render(strings.Join(metaItems, "  ")))
	// Row 2: clickable inline action pills (deterministic fixed row offset = 2 inside detail pane)
	parts = append(parts, renderInboxActionBar(theme, kb, card, hoveredTarget))

	if card.Card != nil {
		if card.Card.Summary != "" {
			parts = append(parts, "", sanitizeHumanText(card.Card.Summary))
		}
		if len(card.Card.Sensors) > 0 {
			var badges []string
			for _, s := range card.Card.Sensors {
				dur := formatHumanDuration(s.DurationMs)
				if s.Passed {
					badges = append(badges, theme.BadgeOK.Render(fmt.Sprintf("✓ %s (%s)", s.Name, dur)))
				} else {
					badges = append(badges, theme.BadgeErr.Render(fmt.Sprintf("✗ %s (exit %d)", s.Name, s.ExitCode)))
				}
			}
			parts = append(parts, "", strings.Join(badges, "   "))
		}
		if arts := inboxCardArtifacts(card.Card, card.ProjectID); len(arts) > 0 {
			parts = append(parts, "", theme.ToolHeader.Render("Artifacts (click or press d to pull to cwd)"))
			// Count exact line offset before first artifact row.
			meta.artifactRowStart = strings.Count(strings.Join(parts, "\n"), "\n") + 1
			meta.artifacts = arts
			for i, a := range arts {
				sz := ""
				if a.SizeBytes > 0 {
					sz = "  " + FormatBytes(a.SizeBytes)
				}
				label := truncateStr(a.Filename, maxInt(16, width-18))
				if hoveredTarget == fmt.Sprintf("inbox:artifact:%d", i) {
					parts = append(parts, "  "+hoverStyle.Render("↓ "+label+sz+"   [pull]"))
				} else {
					parts = append(parts, "  "+theme.BadgeInfo.Render("↓")+" "+theme.AsstLabel.Render(label)+theme.MetaText.Render(sz))
				}
			}
		}
		if files := extractInboxCardFiles(card.Card); len(files) > 0 {
			chips := make([]string, 0, len(files))
			for _, f := range files {
				chips = append(chips, theme.CodeText.Render(f))
			}
			parts = append(parts, "", theme.MetaText.Render("Files: ")+strings.Join(chips, "  "))
		}
		if card.Card.DiffSummary != "" && !strings.Contains(card.Card.DiffSummary, "isolated ") {
			parts = append(parts, theme.MetaText.Render(card.Card.DiffSummary))
		}
		if card.Card.Audit != nil {
			a := card.Card.Audit
			auditTag := theme.BadgeOK.Render("AUDIT CLEAN (0 blockers)")
			if !a.Clean {
				auditTag = theme.BadgeWarn.Render(fmt.Sprintf("AUDIT BLOCKERS (%d)", len(a.Blockers)))
			}
			parts = append(parts, "", auditTag+"  "+theme.MetaText.Render(fmt.Sprintf("%s / %s (%s)", a.Role, shortName(a.Model), a.RouteReason)))
			parts = append(parts, a.Summary)
			for _, bl := range a.Blockers {
				parts = append(parts, "  - "+bl)
			}
		}
		if card.Card.ArtifactID != "" && st.PreviewBundles != nil {
			if b, ok := st.PreviewBundles[card.Card.ArtifactID]; ok && b != nil && b.DiffPatch != "" {
				parts = append(parts, "", theme.ToolHeader.Render("Git Diff Preview"))
				parts = append(parts, colorizeDiff(theme, b.DiffPatch, 10))
			}
		} else if card.Card.Body != "" && !strings.Contains(card.Card.Body, "Artifact:") {
			parts = append(parts, "", theme.ToolBar.Width(maxInt(20, width-2)).Render(truncateStr(sanitizeHumanText(card.Card.Body), 360)))
		}
	}

	out := strings.Join(parts, "\n")
	if maxLines > 0 {
		ls := strings.Split(out, "\n")
		if len(ls) > maxLines {
			ls = append(ls[:maxInt(1, maxLines-1)], theme.MetaText.Render("press Enter or click Inspect for full bundle"))
			out = strings.Join(ls, "\n")
		}
	}
	return theme.ToolBar.Width(width).Render(out), meta
}

func inspectorTabs(b *ArtifactBundle) ([]string, []string) {
	var tabs []string
	var contents []string
	if b.DiffPatch != "" {
		tabs = append(tabs, "git diff")
		contents = append(contents, b.DiffPatch)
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
		contents = append(contents, "__sensors__")
	}
	if len(tabs) == 0 {
		tabs = []string{"summary"}
		contents = append(contents, b.Summary)
	}
	return tabs, contents
}

func renderArtifactInspector(theme Theme, st *InboxState, width, height int) string {
	b := st.Inspecting
	tabs, rawContents := inspectorTabs(b)
	contents := make([]string, len(rawContents))
	for i, c := range rawContents {
		switch {
		case tabs[i] == "git diff":
			contents[i] = colorizeDiff(theme, c, 200)
		case c == "__sensors__":
			var sl []string
			for _, s := range b.Sensors {
				mark := theme.BadgeOK.Render("PASS")
				if !s.Passed {
					mark = theme.BadgeErr.Render("FAIL")
				}
				sl = append(sl, fmt.Sprintf("%s  %s (exit %d, %s)\n%s", mark, s.Name, s.ExitCode, formatHumanDuration(s.DurationMs), s.Output))
			}
			contents[i] = strings.Join(sl, "\n\n")
		default:
			contents[i] = c
		}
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
	maxBody := maxInt(4, height-4)
	if st.InspectScroll > maxInt(0, len(bodyLines)-maxBody) {
		st.InspectScroll = maxInt(0, len(bodyLines)-maxBody)
	}
	if st.InspectScroll < 0 {
		st.InspectScroll = 0
	}
	end := minInt(len(bodyLines), st.InspectScroll+maxBody)
	visible := strings.Join(bodyLines[st.InspectScroll:end], "\n")

	title := "Verified Bundle"
	if b.ProjectID != "" {
		title = "Verified Bundle / " + b.ProjectID
	}
	lines := []string{
		theme.AsstLabel.Render(title) + "  " + theme.MetaText.Render("h/l or click tab   j/k scroll   d pull   Esc back"),
		strings.Join(tabBar, " "),
		theme.Rule(maxInt(20, width-2)),
		visible,
	}
	return strings.Join(lines, "\n")
}

func colorizeDiff(theme Theme, patch string, maxLines int) string {
	rawLines := strings.Split(strings.TrimSpace(patch), "\n")
	if maxLines > 0 && len(rawLines) > maxLines {
		rawLines = append(rawLines[:maxLines], fmt.Sprintf("(%d more diff lines)", len(rawLines)-maxLines))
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
