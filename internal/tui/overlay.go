package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/usage"
)

// CompositeOverlay stamps modalBox centered over a dimmed, recessed copy of baseView so the
// underlying workspace stays visibly grounded behind the modal while preserving terminal transparency.
func CompositeOverlay(baseView, modalBox string, width, height int, light bool) string {
	width, height = pick(width > 0, width, 80), pick(height > 0, height, 24)
	dimStyle, baseRaw := NewTheme(light).DimBackdrop, strings.Split(baseView, "\n")
	baseLines := make([]string, height)
	for i := 0; i < height; i++ {
		plain := ""
		if i < len(baseRaw) {
			plain = ansi.Strip(baseRaw[i])
		}
		if ansi.StringWidth(plain) > width {
			plain = ansi.Truncate(plain, width, "")
		}
		baseLines[i] = dimStyle.Render(plain + strings.Repeat(" ", max(0, width-ansi.StringWidth(plain))))
	}

	modalRaw := strings.Split(strings.TrimRight(modalBox, "\n"), "\n")
	modalRaw = modalRaw[:min(len(modalRaw), height)]
	modalW := 0
	for _, ml := range modalRaw {
		modalW = max(modalW, ansi.StringWidth(ml))
	}
	modalW = min(modalW, width)
	startY, startX := max(0, (height-len(modalRaw))/2), max(0, (width-modalW)/2)

	for i, ml := range modalRaw {
		row := startY + i
		if row < 0 || row >= height {
			continue
		}
		mLine := ml
		if ansi.StringWidth(mLine) > width-startX {
			mLine = ansi.Truncate(mLine, width-startX, "")
		}
		mW := ansi.StringWidth(mLine)
		right := pick(startX+mW < width, ansi.Cut(baseLines[row], startX+mW, width), "")
		baseLines[row] = ansi.Cut(baseLines[row], 0, startX) + mLine + right
	}
	return strings.Join(baseLines, "\n")
}

// renderScrollableModalBox frames header, vertically scrollable body, and footer inside OverlayFrame
// clamped strictly within height-4 with a "↓ more" indicator when content overflows.
func renderScrollableModalBox(theme Theme, boxW, height int, headerLines, bodyLines, footerLines []string, scroll int) (string, int) {
	maxBody := max(2, max(4, max(10, height-4)-4)-len(headerLines)-len(footerLines))
	maxScroll := max(0, len(bodyLines)-maxBody)
	scroll, visibleBody := max(0, min(maxScroll, scroll)), bodyLines
	if len(bodyLines) > maxBody {
		end := min(len(bodyLines), scroll+maxBody)
		if end < len(bodyLines) && maxBody > 1 {
			visibleBody = append(slices.Clone(bodyLines[scroll:end-1]), theme.MetaText.Render("  ↓ more"))
		} else {
			visibleBody = bodyLines[scroll:end]
		}
	}
	lines := append(append(slices.Clone(headerLines), visibleBody...), footerLines...)
	return theme.OverlayFrame.Width(boxW).Render(strings.Join(lines, "\n")), maxScroll
}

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

func modalHeader(theme Theme, title, right string, innerW, minGap int) string {
	return spreadLine(theme.BadgeInfo.Render(BrandGlyph)+" "+theme.AsstLabel.Render(title), right, innerW, minGap)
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
				a.Filename = fallbackPrefix + truncateStr(strings.TrimPrefix(id, "artifact://"), 10)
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
		sz, label := pick(a.SizeBytes > 0, "  "+FormatBytes(a.SizeBytes), ""), truncateStr(a.Filename, max(14, width-16))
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

// RenderUsageBox renders the framed Monolithic Basalt Quotas modal box strictly clamped within
// (width-4) x (height-4) with vertical scrolling and quiet status cues, returning the box and maxScroll.
func RenderUsageBox(theme Theme, quotas []usage.PlanQuota, ledger []TankUsageLedger, refreshing bool, width, height, scroll int) (string, int) {
	boxW := min(max(32, width-4), 84)
	innerW := max(22, boxW-6)
	hint := pick(refreshing, theme.BadgeInfo.Render("probing providers"), theme.MetaText.Render("r refresh   Esc"))
	headerLines := []string{modalHeader(theme, "Quotas", hint, innerW, 1), theme.Rule(innerW)}

	active := slices.DeleteFunc(slices.Clone(quotas), func(q usage.PlanQuota) bool { return q.Status == usage.StatusUnconfigured })

	var bodyLines []string
	if len(active) == 0 {
		bodyLines = []string{"", theme.MetaText.Render("No quota pools probed yet. Press r to refresh.")}
	} else {
		barW, nameW := pick(innerW < 44, 6, pick(innerW < 58, 10, 18)), pick(innerW < 52, 12, 18)
		for _, q := range active {
			planTag := pick(q.Plan != "", "  "+theme.MetaText.Render(q.Plan), "")
			badge := theme.MetaText.Render("ok")
			switch {
			case q.Status == usage.StatusParseError:
				badge = theme.BadgeErr.Render(pick(q.Stale, "parse_error (stale)", "parse_error"))
			case q.Stale || q.Status == usage.StatusStale:
				badge = theme.BadgeWarn.Render("stale")
			}
			bodyLines = append(bodyLines, spreadLine(theme.AsstLabel.Render(q.Label)+planTag, badge, innerW, 1))
			if q.LimitedUntil != nil {
				bodyLines = append(bodyLines, theme.BadgeErr.Render("  rate-limited, resets in "+FormatCountdown(q.LimitedUntil)))
			}
			if len(q.Windows) == 0 && q.Error != "" {
				bodyLines = append(bodyLines, theme.MetaText.Render("  "+truncateStr(q.Error, max(12, innerW-2))))
			}
			for _, w := range q.Windows {
				winName := w.Label + pick(w.ModelScope != "", " ("+w.ModelScope+")", "")
				reset := FormatCountdown(w.ResetAt)
				bodyLines = append(bodyLines, fmt.Sprintf("  %-*s %s  %5.1f%%%s", nameW, truncateStr(winName, nameW), theme.RenderQuotaBar(w.RemainingPct, barW), w.RemainingPct, pick(reset != "", "  "+reset, "")))
			}
			bodyLines = append(bodyLines, "")
		}
		if len(bodyLines) > 0 && bodyLines[len(bodyLines)-1] == "" {
			bodyLines = bodyLines[:len(bodyLines)-1]
		}
	}

	var footerLines []string
	if len(ledger) > 0 {
		var metered, saved float64
		for _, u := range ledger {
			metered, saved = metered+u.CostUSD, saved+u.SavedUSD
		}
		footerLines = []string{
			theme.Rule(innerW),
			fmt.Sprintf("%s %s   %s %s",
				theme.MetaText.Render("Included saved:"), theme.BadgeOK.Render(fmt.Sprintf("$%.4f", saved)),
				theme.MetaText.Render("Metered:"), theme.AsstLabel.Render(fmt.Sprintf("$%.4f", metered)),
			),
		}
	}
	return renderScrollableModalBox(theme, boxW, height, headerLines, bodyLines, footerLines, scroll)
}

// PaletteItem is one selectable entry in the fuzzy Command & Model Picker.
type PaletteItem struct {
	Group, Label, Detail, Kind, Payload string
}

// PaletteState holds interactive filter and cursor state for the Command Picker.
type PaletteState struct {
	Open   bool
	Query  string
	Cursor int
	Items  []PaletteItem
}

// BuildPaletteItemsWithContext builds palette items including mounted-project actions, views, actions, and models.
func BuildPaletteItemsWithContext(status *StatusPayload, autocomplete bool, mountedProject string, projects []brain.Project, kb ...config.KeyMap) []PaletteItem {
	keys := config.DefaultKeyMap()
	if len(kb) > 0 {
		keys = kb[0].Merge()
	}
	mounted := strings.TrimSpace(mountedProject)
	var items []PaletteItem
	if mounted != "" {
		items = append(items, PaletteItem{Group: "Space", Label: "Return to global stream (/out)", Detail: "leave /in " + mounted, Kind: "leave_project"})
	}
	for _, p := range projects {
		if p.ID == "" || p.ID == mounted {
			continue
		}
		detail := pick(p.Name != "" && p.Name != p.ID, p.Name+" ("+string(p.Stage)+")", string(p.Stage))
		items = append(items, PaletteItem{Group: "Space", Label: "Space: " + p.ID, Detail: detail, Kind: "mount_project", Payload: p.ID})
	}
	items = append(items,
		PaletteItem{"View", "Stream", displayKey(keys.ViewStream), "view", "stream"},
		PaletteItem{"View", "Forge", displayKey(keys.NextTab), "view", "forge"},
		PaletteItem{"View", "Inbox", displayKey(keys.ViewInbox), "view", "inbox"},
		PaletteItem{"View", "Projects and Brain", displayKey(keys.ViewProjects), "view", "projects"},
		PaletteItem{"View", "Inspect Cluster Workers", "/workers", "workers", ""},
		PaletteItem{"View", "Ambient Sanctuary", "/sanctuary", "sanctuary", ""},
		PaletteItem{"Stream", "Clear Stream Canvas", "/clear", "clear_canvas", ""},
		PaletteItem{"Action", "Keyboard Shortcuts", displayKey(keys.Shortcuts), "shortcuts", ""},
		PaletteItem{"Action", "Open /usage Quotas", displayKey(keys.Usage), "usage", ""},
		PaletteItem{"Action", "Refresh Live Quotas", "Refresh quota gauges", "refresh_quotas", ""},
		PaletteItem{"Action", "Toggle Tool Block Details", displayKey(keys.ToggleOut), "toggle_tools", ""},
		PaletteItem{"Action", "Quick Ask (?)", displayKey(keys.ForkMode), "fork", ""},
		PaletteItem{"Action", fmt.Sprintf("Toggle Autocomplete (%s)", pick(autocomplete, "on", "off")), "/suggest", "toggle_autocomplete", ""},
	)
	if status != nil {
		seen := make(map[string]bool)
		for _, t := range status.Tanks {
			if !t.Enabled || seen[t.LogicalModel] {
				continue
			}
			seen[t.LogicalModel] = true
			parts := []string{t.CostTier}
			if t.Pool != "" {
				parts = append(parts, fmt.Sprintf("%.0f%%", t.RemainingPct))
			}
			if rate := SanitizeTokPerSec(t.AvgTokPerSec); rate > 0 {
				parts = append(parts, fmt.Sprintf("%.1f tok/s", rate))
			}
			if t.LogicalModel == status.ForegroundModel {
				parts = append(parts, "active")
			}
			items = append(items, PaletteItem{"Model", t.LogicalModel, strings.Join(parts, "  "), "select_model", t.LogicalModel})
		}
	}
	return items
}

// Filtered returns items matching the current fuzzy substring query, offering new Space creation when appropriate.
func (p *PaletteState) Filtered() []PaletteItem {
	q := strings.ToLower(strings.TrimSpace(p.Query))
	if q == "" {
		return p.Items
	}
	terms := strings.Fields(q)
	filtered := slices.DeleteFunc(slices.Clone(p.Items), func(it PaletteItem) bool {
		hay := strings.ToLower(it.Group + " " + it.Label + " " + it.Detail)
		return slices.ContainsFunc(terms, func(term string) bool { return !strings.Contains(hay, term) })
	})
	if !strings.HasPrefix(q, "/") {
		explicitSpace := strings.HasPrefix(q, "space:") || strings.HasPrefix(q, "space ") || strings.HasPrefix(q, "new ")
		if explicitSpace || len(filtered) == 0 {
			rawName := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(q, "space:"), "space "), "new "))
			if slug := sanitizeSpaceSlug(rawName); slug != "" {
				exists := slices.ContainsFunc(p.Items, func(it PaletteItem) bool {
					return it.Kind == "mount_project" && strings.EqualFold(it.Payload, slug)
				})
				if !exists {
					filtered = append(filtered, PaletteItem{
						Group:   "Space",
						Label:   "Create Space: " + slug,
						Detail:  "mount /in " + slug,
						Kind:    "create_space",
						Payload: slug,
					})
				}
			}
		}
	}
	return filtered
}

func paletteLayout(p *PaletteState, width, height int) (boxW, boxH, startX, startY, startIdx, endIdx int) {
	boxW, filtered := min(max(28, width-4), 88), p.Filtered()
	p.Cursor = clampSlashIdx(p.Cursor, len(filtered))
	maxBoxH := max(11, height-4)
	maxRows := min(14, max(3, maxBoxH-8))
	startIdx, endIdx = listWindowBounds(len(filtered), p.Cursor, maxRows)
	boxH = min(maxBoxH, 8+maxRows)
	return boxW, boxH, max(0, (width-boxW)/2), max(0, (height-boxH)/2), startIdx, endIdx
}

// RenderPaletteBox draws the framed Monolithic Basalt Command & Model Picker box ready for CompositeOverlay.
func RenderPaletteBox(theme Theme, p *PaletteState, width, height int, hoveredTarget string) string {
	boxW, boxH, _, _, start, end := paletteLayout(p, width, height)
	innerW, maxRows, filtered := max(20, boxW-6), max(3, boxH-8), p.Filtered()

	titleLeft := theme.BadgeInfo.Render(BrandGlyph) + " " + theme.AsstLabel.Render("Picker") +
		pick(strings.TrimSpace(p.Query) != "", "  "+theme.MetaText.Render(fmt.Sprintf("%d of %d", len(filtered), len(p.Items))), "")
	titleRight := theme.MetaText.Render(pick(innerW >= 54, "↑↓ move   ↵ select   Esc", "↑↓  ↵  Esc"))
	lines := []string{
		spreadLine(titleLeft, titleRight, innerW, 2),
		theme.BadgeInfo.Render("› ") + p.Query + renderGhostCaret(theme) + pick(p.Query == "", theme.MetaText.Render("Filter models, projects, or actions"), ""),
		theme.Rule(innerW),
	}

	if len(filtered) == 0 {
		lines = append(lines, "  "+theme.MetaText.Render("No matching commands or models."))
	} else {
		for i := start; i < end; i++ {
			it := filtered[i]
			groupTag, rawDetail := fmt.Sprintf("%-6s", it.Group), it.Detail
			isActiveModel := it.Kind == "select_model" && strings.Contains(rawDetail, "active")
			if isActiveModel {
				rawDetail = strings.TrimSpace(strings.ReplaceAll(rawDetail, "active", ""))
			}
			rightPlain := truncateStr(rawDetail, min(32, max(10, innerW/2-4)))
			if isActiveModel {
				rightPlain = "● " + defaultIfEmpty(rightPlain, "active")
			}
			lbl := truncateStr(it.Label, max(10, innerW-len(groupTag)-lipgloss.Width(rightPlain)-7))
			pad := max(2, innerW-(2+len(groupTag)+2+lipgloss.Width(lbl))-lipgloss.Width(rightPlain))
			rightStyled := pick(isActiveModel, theme.BadgeInfo.Render("●")+" "+theme.MetaText.Render(strings.TrimPrefix(rightPlain, "● ")), pick(rightPlain != "", theme.MetaText.Render(rightPlain), ""))
			sel, hov := i == p.Cursor, hoveredTarget == fmt.Sprintf("palette:%d", i)
			rail, lblSt, _ := selectableRowParts(theme, sel, hov, theme.TextStyle)
			grpSt := pick(hov, theme.HoverStyle, pick(sel, theme.BadgeInfo, theme.MetaText))
			lines = append(lines, rail+grpSt.Render(groupTag)+"  "+lblSt.Render(lbl)+strings.Repeat(" ", pad)+rightStyled)
		}
	}
	lines = padLinesTo(lines, 3+maxRows, "")

	var scrollCue []string
	if start > 0 {
		scrollCue = append(scrollCue, fmt.Sprintf("↑ %d above", start))
	}
	if end < len(filtered) {
		scrollCue = append(scrollCue, fmt.Sprintf("↓ %d below", len(filtered)-end))
	}
	lines = append(lines, pick(len(scrollCue) > 0, "  "+theme.MetaText.Render(strings.Join(scrollCue, "   ")), ""))
	return theme.OverlayFrame.Width(boxW).Render(strings.Join(lines, "\n"))
}

// PeekTurn holds one ephemeral Q&A turn inside the Side-Peek '?' bottom sheet.
type PeekTurn struct {
	Question, Answer, Model, WorkRole string
	Streaming                         bool
}

// PeekState tracks the dedicated Ephemeral Side-Peek '?' docked bottom sheet.
type PeekState struct {
	Open, Streaming bool
	Turns           []PeekTurn
	Input           string
	Scroll          int
	StartedAt       time.Time
	Cancel          context.CancelFunc
}

func (p *PeekState) HasCompletedTurn() bool {
	return slices.ContainsFunc(p.Turns, func(t PeekTurn) bool { return strings.TrimSpace(t.Answer) != "" && !t.Streaming })
}

func (p *PeekState) LatestAnswer() (question, answer string) {
	for i := len(p.Turns) - 1; i >= 0; i-- {
		if strings.TrimSpace(p.Turns[i].Answer) != "" {
			return p.Turns[i].Question, p.Turns[i].Answer
		}
	}
	return "", ""
}

func (p *PeekState) Reset() {
	cancelAndClear(&p.Cancel)
	*p = PeekState{}
}

func renderPeekTopRule(theme Theme, st *PeekState, project string, width, frame int) string {
	ruleW := max(20, width-1)
	if st.Streaming {
		return theme.OculusStatusRule(ruleW, frame, "Side-Peek", pick(st.StartedAt.IsZero(), "", FormatCompactElapsed(time.Since(st.StartedAt))), theme.Warning, true)
	}
	amberRule := theme.WarnStyle
	left := amberRule.Render("──") + " " + strings.Join(appendNonEmpty([]string{theme.BadgeWarn.Render("? Side-Peek")}, pick(strings.TrimSpace(project) != "", theme.MetaText.Render(strings.TrimSpace(project)), "")), "  ") + " "
	var rightParts []string
	if st.HasCompletedTurn() {
		rightParts = append(rightParts, theme.KeyCap.Render("p")+" "+theme.MetaText.Render("promote"), theme.KeyCap.Render("s")+" "+theme.MetaText.Render("save"))
	}
	right := " " + strings.Join(append(rightParts, theme.KeyCap.Render("Esc")), "  ") + " " + amberRule.Render("──")
	midW := ruleW - lipgloss.Width(left) - lipgloss.Width(right)
	if midW < 1 {
		right = " " + theme.KeyCap.Render("Esc") + " " + amberRule.Render("──")
		midW = max(0, ruleW-lipgloss.Width(left)-lipgloss.Width(right))
	}
	return left + amberRule.Render(strings.Repeat("─", midW)) + right
}

// RenderPeekDockedSheet renders the full-width amber-railed docked bottom sheet (~38% height).
func RenderPeekDockedSheet(theme Theme, st *PeekState, project string, width, sheetH, frame int) string {
	width, sheetH = pick(width > 0, width, 80), max(6, sheetH)
	topRule, maxBodyH, innerW := renderPeekTopRule(theme, st, project, width, frame), max(2, sheetH-2), max(24, width-2)
	bandW := max(16, innerW-2)

	var bodyBlocks []string
	for _, t := range st.Turns {
		var rows []string
		for i, wl := range wrapPlainLines(strings.TrimSpace(t.Question), max(10, max(12, bandW-4)-2)) {
			rows = append(rows, pick(i == 0, theme.PeekPrefix.Render("? ")+theme.PeekText.Render(wl), theme.PeekText.Render("  "+wl)))
		}
		qBand := prefixLines(theme.PeekCard.Width(bandW).Render(strings.Join(rows, "\n")), theme.UserEdgeWarn)
		if strings.TrimSpace(t.Answer) != "" {
			if t.Streaming {
				qBand += "\n" + indentBlock(strings.TrimRight(t.Answer, "\n")+theme.WarnStyle.Render(ghostCaretGlyph), "  ")
			} else {
				qBand += "\n" + indentBlock(RenderMarkdown(t.Answer, max(24, innerW-4)), "  ")
			}
		}
		bodyBlocks = append(bodyBlocks, qBand)
	}

	var visibleLines []string
	if rawBody := strings.Join(bodyBlocks, "\n\n"); strings.TrimSpace(rawBody) != "" {
		allLines := strings.Split(rawBody, "\n")
		if len(allLines) > maxBodyH {
			maxScroll := len(allLines) - maxBodyH
			if st.Streaming {
				st.Scroll = maxScroll
			}
			st.Scroll = max(0, min(maxScroll, st.Scroll))
			visibleLines = allLines[st.Scroll : st.Scroll+maxBodyH]
		} else {
			st.Scroll, visibleLines = 0, allLines
		}
	}
	visibleLines = padLinesTo(visibleLines, maxBodyH, "")

	inputLine := theme.BadgeWarn.Render("? ") + pick(st.Input == "",
		renderGhostFirstRune(pick(len(st.Turns) > 0, "Follow-up", "Ask"), theme.WarnStyle.Underline(true), theme.MetaText),
		theme.TextStyle.Render(st.Input)+theme.WarnStyle.Render(ghostCaretGlyph))
	return theme.TextStyle.Width(width).Height(sheetH).MaxHeight(sheetH).Render(strings.Join([]string{topRule, strings.Join(visibleLines, "\n"), inputLine}, "\n"))
}

func (m Model) peekTopY(h int) int {
	w, dh := m.dims()
	topBarH := m.bodyTopY()
	bodyH := max(1, pick(h > 0, h, dh)-topBarH-lipgloss.Height(m.renderPiFooter(w)))
	return topBarH + max(3, bodyH-peekSheetHeight(bodyH)-1) + 1
}

func (m Model) handlePeekKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(msg.Runes) > 0 && isLeakedMouseSequence(msg.Runes) {
		return m, nil
	}
	canAct := m.peek.HasCompletedTurn() && !m.peek.Streaming
	switch k := msg.String(); k {
	case "esc":
		m.peek.Reset()
	case "up", "pgup":
		m.peek.Scroll = max(0, m.peek.Scroll-pick(k == "up", 1, 6))
	case "down", "pgdown":
		m.peek.Scroll += pick(k == "down", 1, 6)
	case "ctrl+p", "p":
		if canAct && (k == "ctrl+p" || m.peek.Input == "") {
			return m.promotePeekToStream()
		}
		if k == "p" {
			m.peek.Input += "p"
		}
	case "ctrl+s", "s":
		if canAct && (k == "ctrl+s" || m.peek.Input == "") {
			return m.savePeekToBrain()
		}
		if k == "s" {
			m.peek.Input += "s"
		}
	case "enter":
		if q := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m.peek.Input), "? ")); q != "" && !m.peek.Streaming {
			m.peek.Input = ""
			return m.askInPeek(q)
		}
	default:
		editLineInput(&m.peek.Input, msg)
	}
	return m, nil
}

func (m Model) askInPeek(question string) (tea.Model, tea.Cmd) {
	cleanQ := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(question), "? "))
	if cleanQ == "" {
		return m, nil
	}
	promptToSend := cleanQ
	if len(m.peek.Turns) > 0 {
		var prior []string
		for _, t := range m.peek.Turns {
			if strings.TrimSpace(t.Question) != "" && strings.TrimSpace(t.Answer) != "" {
				prior = append(prior, "User: "+t.Question+"\nAssistant: "+truncateStr(t.Answer, 600))
			}
		}
		if len(prior) > 0 {
			promptToSend = "Ephemeral side-question context:\n" + strings.Join(prior, "\n\n") + "\n\nFollow-up question: " + cleanQ
		}
	}
	modelName := m.foregroundModel()
	m.peek.Open = true
	m.peek.Turns = append(m.peek.Turns, PeekTurn{Question: cleanQ, Model: modelName, WorkRole: "chat", Streaming: m.client != nil})
	if m.client == nil {
		return m, nil
	}
	cancelAndClear(&m.peek.Cancel)
	ctx, cancel := context.WithCancel(context.Background())
	m.peek.Cancel, m.peek.Streaming, m.peek.StartedAt = cancel, true, time.Now()
	ch := m.client.StreamChatWithContext(ctx, m.project, promptToSend, modelName, true, nil, m.bridgeLocalContext(nil))
	return m, batchNonNil(readNextStreamChunk(ch, true), m.ensureAnimTick())
}

func (m Model) handlePeekChunk(msg streamChunkMsg) (tea.Model, tea.Cmd) {
	if !m.peek.Open || len(m.peek.Turns) == 0 {
		return m, nil
	}
	cur, ch := &m.peek.Turns[len(m.peek.Turns)-1], msg.chunk
	stopPeek := func() { m.peek.Streaming, m.peek.Cancel, cur.Streaming = false, nil, false }
	if ch.Event == "" && ch.Err == nil && ch.Final == nil {
		stopPeek()
		return m, nil
	}
	switch ch.Event {
	case "start":
		cur.Model, cur.WorkRole = defaultIfEmpty(ch.Model, cur.Model), defaultIfEmpty(ch.WorkRole, cur.WorkRole)
	case "delta":
		cur.Answer += ch.Text
	case "done":
		stopPeek()
		if ch.Final != nil {
			cur.Answer, cur.Model, cur.WorkRole = defaultIfEmpty(ch.Final.Text, cur.Answer), defaultIfEmpty(ch.Final.Model, cur.Model), defaultIfEmpty(ch.Final.Role, cur.WorkRole)
		}
		return m, nil
	case "error":
		stopPeek()
		if ch.Err != nil {
			cur.Answer = "Error: " + FormatUserErrorSummary(ch.Err)
		}
		return m, nil
	}
	if msg.ch != nil {
		return m, readNextStreamChunk(msg.ch, true)
	}
	return m, nil
}

func (m Model) postPeekNote(path string, body any, note string) (tea.Model, tea.Cmd) {
	m.notice = note
	if m.client == nil {
		return m, nil
	}
	client := m.client
	return m, withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		return actionNoteMsg{note: note, err: client.post(ctx, path, body)}
	})
}

func (m Model) promotePeekToStream() (tea.Model, tea.Cmd) {
	turns := slices.Clone(m.peek.Turns)
	m.peek.Reset()
	payload := make([]map[string]any, 0, len(turns))
	for _, t := range turns {
		if strings.TrimSpace(t.Question) != "" {
			m.items = append(m.items, ChatItem{Role: "user", Text: t.Question, ProjectID: m.project})
		}
		if strings.TrimSpace(t.Answer) != "" {
			m.items = append(m.items, ChatItem{Role: "assistant", WorkRole: t.WorkRole, Model: t.Model, Text: t.Answer, ProjectID: m.project})
		}
		payload = append(payload, map[string]any{"question": t.Question, "answer": t.Answer, "model": t.Model, "role": t.WorkRole})
	}
	m.autoScroll = true
	m.refreshViewportContent()
	return m.postPeekNote("/api/v1/stream/promote", map[string]any{"session_id": "default", "project_id": m.project, "turns": payload}, "promoted to stream")
}

func (m Model) savePeekToBrain() (tea.Model, tea.Cmd) {
	q, ans := m.peek.LatestAnswer()
	m.peek.Reset()
	if strings.TrimSpace(ans) == "" {
		return m, nil
	}
	proj := strings.TrimSpace(m.project)
	statement := pick(strings.TrimSpace(q) != "", q+" -> ", "") + strings.TrimSpace(ans)
	return m.postPeekNote("/api/v1/brain/retain", map[string]any{"scope": pick(proj != "", "project:"+proj, "global"), "statement": statement, "confidence": 0.9, "source": "side-peek"}, "saved to brain")
}
