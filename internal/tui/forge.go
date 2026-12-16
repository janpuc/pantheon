package tui

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
)

type forgeChangesMsg struct {
	changes []brain.ForgeChange
	err     error
}

type forgeActionDoneMsg struct {
	action, changeID, selectID, note string
	checkpoint                       *brain.ForgeCheckpoint
	err                              error
}

type forgeCheckpointsMsg struct {
	changeID    string
	checkpoints []brain.ForgeCheckpoint
	err         error
}

type forgeRunStepsMsg struct {
	runID  string
	steps  []brain.RunStep
	steers []brain.RunSteer
	err    error
}

type forgeXRayMsg struct {
	changeID string
	events   []brain.ForgeXRayEvent
	err      error
}

type spaceCreatedMsg struct {
	project brain.Project
	err     error
}

type forgeActionPill struct {
	ID, Label, Rendered string
	Width               int
	Row, X1, X2         int
}

type forgePaneGeo struct {
	split                                               bool
	rowH                                                int
	listW, start, end, vis, listStartY                  int
	clickListW, detailX, detailStartY, detailW, detailH int
}

type forgeDetailMeta struct {
	actionRowY  int
	previewRowY int
	previewURL  string
	xrayRowY    int
	xrayX1      int
	xrayX2      int
	pills       []forgeActionPill
	maxScroll   int
}

func (m Model) forgeCounts() (forging, attention int) {
	for _, ch := range m.forgeChanges {
		switch ch.Status {
		case brain.ForgeStatusForging:
			forging++
		case brain.ForgeStatusGate, brain.ForgeStatusReady, brain.ForgeStatusConflict:
			attention++
		}
	}
	if len(m.forgeChanges) == 0 {
		attention = m.inboxWaitingCount()
	}
	return forging, attention
}

func (m Model) hasForgingChanges() bool {
	forging, _ := m.forgeCounts()
	return forging > 0
}

func (m Model) forgeSanctuaryState() (forgingTitle string, readyCount int) {
	for _, ch := range m.forgeChanges {
		switch ch.Status {
		case brain.ForgeStatusForging:
			if forgingTitle == "" {
				forgingTitle = defaultIfEmpty(ch.Title, defaultIfEmpty(ch.ChangeID, ch.SpaceID))
			}
		case brain.ForgeStatusGate, brain.ForgeStatusReady, brain.ForgeStatusConflict:
			readyCount++
		}
	}
	return forgingTitle, readyCount
}

func (m Model) selectedForgeChange() *brain.ForgeChange {
	if len(m.forgeChanges) == 0 {
		return nil
	}
	idx := clampSlashIdx(m.forgeIdx, len(m.forgeChanges))
	return &m.forgeChanges[idx]
}

func forgeStatusStyle(theme Theme, status brain.ForgeChangeStatus, frame int) (glyph, badge string) {
	switch status {
	case brain.ForgeStatusForging:
		return theme.BadgeInfo.Render(ChevronPulse(frame)), theme.BadgeInfo.Render("forging")
	case brain.ForgeStatusFrozen:
		return theme.HoverBold.Render("⏸"), theme.HoverBold.Render("⏸ frozen")
	case brain.ForgeStatusGate:
		return theme.BadgeWarn.Render("◆"), theme.BadgeWarn.Render("gate")
	case brain.ForgeStatusReady:
		return theme.BadgeWarn.Render("◆"), theme.BadgeWarn.Render("ready")
	case brain.ForgeStatusLanded:
		return theme.BadgeOK.Render("✓"), theme.BadgeOK.Render("landed")
	case brain.ForgeStatusConflict:
		return theme.BadgeErr.Render("⊘"), theme.BadgeErr.Render("conflict")
	case brain.ForgeStatusAbandoned:
		return theme.BadgeErr.Render("⊘"), theme.BadgeErr.Render("abandoned")
	default:
		return theme.MetaText.Render("○"), theme.MetaText.Render(defaultIfEmpty(string(status), "change"))
	}
}

func forgeDiffStats(theme Theme, ch brain.ForgeChange) (plain, styled string) {
	if ch.Additions == 0 && ch.Deletions == 0 {
		return "", ""
	}
	addStr := fmt.Sprintf("+%d", ch.Additions)
	delStr := fmt.Sprintf("-%d", ch.Deletions)
	return addStr + " " + delStr, theme.DiffAdd.Render(addStr) + " " + theme.DiffDel.Render(delStr)
}

func forgeBehaviorBadge(theme Theme, ch brain.ForgeChange) (plain, styled string) {
	switch {
	case ch.BehaviorChanged:
		return "AST", theme.BadgeInfo.Render("AST")
	case ch.Additions > 0 || ch.Deletions > 0:
		return "fmt-only", theme.MetaText.Render("fmt-only")
	default:
		return "", ""
	}
}

// forgeForkFlags reports which change indices participate in a fork, parallel race, or merge.
func forgeForkFlags(changes []brain.ForgeChange) []bool {
	flags := make([]bool, len(changes))
	parentCount := make(map[string]int, len(changes))
	forgingCount := 0
	for _, ch := range changes {
		if ch.Status == brain.ForgeStatusForging {
			forgingCount++
		}
		for _, pid := range ch.ParentIDs {
			if p := strings.TrimSpace(pid); p != "" {
				parentCount[p]++
			}
		}
	}
	for i, ch := range changes {
		if len(ch.ParentIDs) > 1 {
			flags[i] = true
			continue
		}
		for _, pid := range ch.ParentIDs {
			if p := strings.TrimSpace(pid); p != "" && parentCount[p] > 1 {
				flags[i] = true
				break
			}
		}
		if !flags[i] && forgingCount > 1 && ch.Status == brain.ForgeStatusForging {
			flags[i] = true
		}
	}
	return flags
}

func computeForgeGeo(total, cursor, topY, w, bodyH int, hasNote bool) forgePaneGeo {
	availH := max(4, bodyH-pick(hasNote, 1, 0))
	listStartY := topY + pick(hasNote, 1, 0)
	split := w >= 96
	rowH := pick(split, 2, 1)
	if split {
		listW := min(48, max(32, (w*40)/100))
		maxItems := max(1, availH/rowH)
		start, end := listWindowBounds(total, cursor, maxItems)
		return forgePaneGeo{
			split: true, rowH: rowH,
			listW: listW, start: start, end: end, vis: end - start, listStartY: listStartY,
			clickListW: listW, detailX: listW + 3, detailStartY: listStartY,
			detailW: max(24, w-listW-3), detailH: max(4, availH),
		}
	}
	listW := max(20, w-2)
	maxItems := max(2, availH/3)
	start, end := listWindowBounds(total, cursor, maxItems)
	vis := end - start
	listLines := vis * rowH
	return forgePaneGeo{
		split: false, rowH: rowH,
		listW: listW, start: start, end: end, vis: vis, listStartY: listStartY,
		clickListW: w, detailX: 0, detailStartY: listStartY + listLines + 1,
		detailW: listW, detailH: max(4, availH-listLines-1),
	}
}

func buildForgeActionPills(theme Theme, ch brain.ForgeChange, showRawDiff, xrayMode bool, hoveredTarget string) []forgeActionPill {
	makePill := func(id, label string, st lipgloss.Style) forgeActionPill {
		if hoveredTarget == "forge:action:"+id || hoveredTarget == "forge:act:"+id {
			if id == "freeze" || id == "resume" {
				st = theme.HoverUnderline
			} else {
				st = theme.HoverBold
			}
		}
		r := st.Render(label)
		return forgeActionPill{ID: id, Label: label, Rendered: r, Width: lipgloss.Width(r)}
	}
	makeXRayPill := func(key string) forgeActionPill {
		hov := hoveredTarget == "forge:act:xray"
		keyRender := pick(hov, theme.HoverBold.Render(key), theme.KeyCap.Render(key))
		lblStyle := pick(hov, theme.HoverBold, pick(xrayMode, theme.BadgeInfo, theme.MetaText))
		r := keyRender + " " + lblStyle.Render("X-Ray")
		return forgeActionPill{ID: "xray", Label: key + " X-Ray", Rendered: r, Width: lipgloss.Width(r)}
	}
	var pills []forgeActionPill
	if ch.Status == brain.ForgeStatusForging {
		pills = append(pills,
			makePill("steer", "[s] Steer", theme.BadgeInfo),
			makePill("freeze", "[z] Freeze", theme.HoverBold),
			makePill("fork", "[f] Fork", theme.BadgeInfo),
			makePill("cancel", "[x] Cancel", theme.BadgeErr),
			makeXRayPill("X"),
		)
		return pills
	}
	if ch.Status == brain.ForgeStatusFrozen {
		pills = append(pills,
			makePill("resume", "[z] Resume", theme.HoverBold),
			makePill("fork", "[f] Fork", theme.BadgeInfo),
			makePill("abandon", "[a] Abandon", theme.BadgeErr),
			makePill("pull", "[d] Pull to cwd", theme.BadgeInfo),
		)
		if strings.TrimSpace(ch.DiffAST) != "" || strings.TrimSpace(ch.DiffText) != "" {
			lbl := pick(showRawDiff || strings.TrimSpace(ch.DiffAST) == "", "[v] AST diff", "[v] Raw diff")
			pills = append(pills, makePill("toggle_diff", lbl, theme.MetaText))
		}
		pills = append(pills, makeXRayPill("x"))
		return pills
	}
	if ch.Status == brain.ForgeStatusReady || ch.Status == brain.ForgeStatusGate {
		pills = append(pills, makePill("land", "[l] Land to main", theme.BadgeOK))
	}
	if ch.Status == brain.ForgeStatusLanded && strings.TrimSpace(ch.PreLandOpID) != "" {
		pills = append(pills, makePill("undo", "[u] Undo", theme.BadgeWarn))
	}
	if ch.Status == brain.ForgeStatusConflict || ch.Status == brain.ForgeStatusGate {
		pills = append(pills, makePill("resolve", "[r] Resolve", theme.BadgeInfo))
	}
	if ch.Status == brain.ForgeStatusReady || ch.Status == brain.ForgeStatusGate {
		pills = append(pills, makePill("freeze", "[z] Freeze", theme.HoverBold))
	}
	pills = append(pills, makePill("fork", "[f] Fork", theme.BadgeInfo))
	if ch.Status != brain.ForgeStatusLanded && ch.Status != brain.ForgeStatusAbandoned {
		pills = append(pills, makePill("abandon", "[a] Abandon", theme.BadgeErr))
	}
	pills = append(pills, makePill("pull", "[d] Pull to cwd", theme.BadgeInfo))
	if strings.TrimSpace(ch.DiffAST) != "" || strings.TrimSpace(ch.DiffText) != "" {
		lbl := pick(showRawDiff || strings.TrimSpace(ch.DiffAST) == "", "[v] AST diff", "[v] Raw diff")
		pills = append(pills, makePill("toggle_diff", lbl, theme.MetaText))
	}
	pills = append(pills, makeXRayPill("x"))
	return pills
}

func layoutForgeActionPills(pills []forgeActionPill, startRow, maxWidth int) (lines []string, laidOut []forgeActionPill) {
	if len(pills) == 0 {
		return nil, nil
	}
	laidOut = make([]forgeActionPill, len(pills))
	var curParts []string
	curX := 0
	row := startRow
	for i, p := range pills {
		need := p.Width
		if curX > 0 {
			need += 2
		}
		if curX > 0 && maxWidth > 0 && curX+need > maxWidth {
			lines = append(lines, strings.Join(curParts, "  "))
			curParts = nil
			curX = 0
			row++
		}
		if curX > 0 {
			curX += 2
		}
		p.Row = row
		p.X1 = curX
		p.X2 = curX + p.Width
		laidOut[i] = p
		curParts = append(curParts, p.Rendered)
		curX += p.Width
	}
	if len(curParts) > 0 {
		lines = append(lines, strings.Join(curParts, "  "))
	}
	return lines, laidOut
}

func latestForgeCheckpoint(cps []brain.ForgeCheckpoint) *brain.ForgeCheckpoint {
	if len(cps) == 0 {
		return nil
	}
	best := cps[0]
	for _, cp := range cps[1:] {
		if cp.CreatedAt.After(best.CreatedAt) || (cp.CreatedAt.Equal(best.CreatedAt) && cp.StepNum > best.StepNum) {
			best = cp
		}
	}
	return &best
}

func (m Model) latestForgeCheckpointFor(changeID string) *brain.ForgeCheckpoint {
	if len(m.forgeCheckpoints) == 0 {
		return nil
	}
	return latestForgeCheckpoint(m.forgeCheckpoints[strings.TrimSpace(changeID)])
}

func (m *Model) recordForgeCheckpoint(changeID string, cp brain.ForgeCheckpoint) {
	id := strings.TrimSpace(changeID)
	if id == "" {
		return
	}
	if m.forgeCheckpoints == nil {
		m.forgeCheckpoints = make(map[string][]brain.ForgeCheckpoint)
	}
	existing := m.forgeCheckpoints[id]
	if idx := slices.IndexFunc(existing, func(cur brain.ForgeCheckpoint) bool { return cur.ID != "" && cur.ID == cp.ID }); idx >= 0 {
		existing[idx] = cp
		m.forgeCheckpoints[id] = existing
		return
	}
	m.forgeCheckpoints[id] = append([]brain.ForgeCheckpoint{cp}, existing...)
}

func (m Model) currentForgeStepNum(ch brain.ForgeChange) int {
	if cp := m.latestForgeCheckpointFor(ch.ID); cp != nil && cp.StepNum > 0 {
		return cp.StepNum
	}
	if ch.RunID != "" && m.forgeRunStepsID == ch.RunID && len(m.forgeRunSteps) > 0 {
		maxSeq := 0
		for _, st := range m.forgeRunSteps {
			if st.Seq > maxSeq {
				maxSeq = st.Seq
			}
		}
		if maxSeq > 0 {
			return maxSeq
		}
		return len(m.forgeRunSteps)
	}
	return 0
}

func parseForgeForkInput(raw string) (model, note string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	if left, right, ok := strings.Cut(s, "|"); ok {
		return strings.TrimSpace(left), strings.TrimSpace(right)
	}
	return s, ""
}

func renderForgeCheckpointSummary(theme Theme, cp brain.ForgeCheckpoint) string {
	kind := defaultIfEmpty(strings.TrimSpace(cp.Kind), "workspace")
	parts := []string{"checkpoint " + kind}
	if h := strings.TrimSpace(cp.Blake3Hash); h != "" {
		if len(h) > 8 {
			h = h[:8]
		}
		parts = append(parts, "blake3:"+h)
	}
	if cp.StepNum > 0 {
		parts = append(parts, fmt.Sprintf("step %d", cp.StepNum))
	}
	return theme.HoverStyle.Render(strings.Join(parts, "  "))
}

func (m Model) forgeEffectiveHover() string {
	if strings.HasPrefix(m.hoveredTarget, "forge:") {
		return m.hoveredTarget
	}
	return m.forgeHoverTarget
}

func (m Model) forgeStatusHeader() string {
	if strings.TrimSpace(m.forgeActionPending) != "" {
		return m.theme.BadgeInfo.Render(ChevronPulse(m.animFrame) + " " + m.forgeActionPending)
	}
	if strings.TrimSpace(m.forgeStatusNote) != "" {
		return m.theme.BadgeInfo.Render(m.forgeStatusNote)
	}
	return ""
}

// RenderForgeView renders the Pillar 3 Living Change Graph and Contextual Living Inspector.
func RenderForgeView(theme Theme, m *Model, width, height int) (string, forgeDetailMeta) {
	kb := m.keys.Merge()
	var prefix []string
	if hdr := m.forgeStatusHeader(); hdr != "" {
		prefix = append(prefix, hdr)
	}
	availH := max(6, height-len(prefix))
	if len(m.forgeChanges) == 0 {
		availW := max(20, width)
		var emptyLines []string
		if availW >= 44 && availH >= 15 {
			for _, ln := range RenderCompactEmblem(theme.Light, float64(m.animFrame)*0.1, false, false) {
				emptyLines = append(emptyLines, centerLineSpaces(ln, availW))
			}
			emptyLines = append(emptyLines, "")
		} else {
			emptyLines = append(emptyLines, centerLineSpaces(theme.LuminousBold.Render(BrandGlyph), availW), "")
		}
		emptyLines = append(emptyLines,
			centerLineSpaces(theme.AsstLabel.Render("Forge quiet"), availW),
			centerLineSpaces(theme.MetaText.Render("No changes in flight"), availW),
			"",
			centerLineSpaces(theme.KeyCap.Render(compactKeyCap(kb.NextTab))+" "+theme.MetaText.Render("to Stream"), availW),
		)
		return strings.Join(append(prefix, padCenteredContent(emptyLines, availH)), "\n"), forgeDetailMeta{actionRowY: -1, previewRowY: -1, xrayRowY: -1}
	}

	m.forgeIdx = clampSlashIdx(m.forgeIdx, len(m.forgeChanges))
	g := computeForgeGeo(len(m.forgeChanges), m.forgeIdx, 0, width, height, len(prefix) > 0)
	hovered := m.forgeEffectiveHover()
	left := renderForgeGraphPane(theme, m.forgeChanges, m.forgeIdx, m.animFrame, g, hovered)
	right, meta := renderForgeInspectorPane(theme, m, m.forgeChanges[m.forgeIdx], g.detailW, g.detailH, hovered)

	if g.split {
		leftLines := padLinesTo(strings.Split(left, "\n"), g.detailH, strings.Repeat(" ", g.listW))
		rightLines := padLinesTo(strings.Split(right, "\n"), g.detailH, "")
		div := " " + theme.Divider.Render("│") + " "
		leftStyle := theme.TextStyle.Width(g.listW).MaxWidth(g.listW)
		rightStyle := theme.TextStyle.Width(g.detailW).MaxWidth(g.detailW)
		rows := make([]string, 0, g.detailH)
		for i := 0; i < g.detailH; i++ {
			rows = append(rows, leftStyle.Render(leftLines[i])+div+rightStyle.Render(rightLines[i]))
		}
		return strings.Join(append(prefix, rows...), "\n"), meta
	}
	return strings.Join(append(prefix, left, theme.Rule(max(20, width-2)), right), "\n"), meta
}

func renderForgeGraphPane(theme Theme, changes []brain.ForgeChange, selectedIdx, frame int, g forgePaneGeo, hoveredTarget string) string {
	forks := forgeForkFlags(changes)
	rowStyle := theme.TextStyle.Width(g.listW).MaxWidth(g.listW)
	rows := make([]string, 0, g.vis*g.rowH)
	total := len(changes)
	for i := g.start; i < g.end; i++ {
		ch := changes[i]
		sel := i == selectedIdx
		hov := hoveredTarget == fmt.Sprintf("forge:change:%d", i)
		isLast := i == total-1
		isFork := forks[i]

		rail, titleSt, metaSt := selectableRowParts(theme, sel, hov, theme.TextStyle)
		branchGlyph := pick(total == 1, "│", pick(isLast, "╰", "├"))
		tree := theme.Divider.Render(branchGlyph)
		if isFork {
			forkGlyph := pick(hov, theme.HoverBold.Render("◇"), theme.BadgeInfo.Render("◇"))
			tree += forkGlyph + " "
		} else {
			tree += " "
		}
		glyph, _ := forgeStatusStyle(theme, ch.Status, frame)
		spaceTag := defaultIfEmpty(ch.SpaceID, "space")
		statsPlain, statsStyled := forgeDiffStats(theme, ch)
		badgePlain, badgeStyled := forgeBehaviorBadge(theme, ch)

		if g.rowH == 2 {
			spaceRender := pick(hov, theme.HoverStyle, theme.MetaText).Render("[" + spaceTag + "]")
			prefixW := 2 + pick(isFork, 3, 2) + 2 + len(spaceTag) + 3
			title := truncateStr(defaultIfEmpty(ch.Title, ch.ChangeID), max(8, g.listW-prefixW))
			line1 := rail + tree + glyph + " " + spaceRender + " " + titleSt.Render(title)

			contGlyph := pick(isLast && total > 1, " ", "│")
			cid := truncateStr(defaultIfEmpty(ch.ChangeID, ch.ID), 10)
			frozenSub := ""
			if ch.Status == brain.ForgeStatusFrozen {
				frozenSub = theme.HoverStyle.Render(pick(sel, "paused 0 MB RAM", "frozen"))
			}
			subParts := appendNonEmpty(nil, metaSt.Render(cid), frozenSub, statsStyled, badgeStyled)
			line2 := "  " + theme.Divider.Render(contGlyph) + "   " + strings.Join(subParts, "  ")
			rows = append(rows, rowStyle.Render(line1), rowStyle.Render(line2))
		} else {
			frozenPlain, frozenStyled := "", ""
			if ch.Status == brain.ForgeStatusFrozen {
				frozenPlain = pick(sel, "paused 0 MB RAM", "frozen")
				frozenStyled = theme.HoverStyle.Render(frozenPlain)
			}
			suffixPlain := strings.Join(appendNonEmpty(nil, frozenPlain, statsPlain, badgePlain), "  ")
			suffixStyled := strings.Join(appendNonEmpty(nil, frozenStyled, statsStyled, badgeStyled), "  ")
			spaceRender := pick(hov, theme.HoverStyle, theme.MetaText).Render("[" + spaceTag + "]")
			usedW := 2 + pick(isFork, 3, 2) + 2 + len(spaceTag) + 3 + lipgloss.Width(suffixPlain) + pick(suffixPlain != "", 2, 0)
			title := truncateStr(defaultIfEmpty(ch.Title, ch.ChangeID), max(8, g.listW-usedW))
			line := rail + tree + glyph + " " + spaceRender + " " + titleSt.Render(title)
			if suffixStyled != "" {
				line += "  " + suffixStyled
			}
			rows = append(rows, rowStyle.Render(line))
		}
	}
	return strings.Join(rows, "\n")
}

func resolveForgePreviewURL(baseURL, previewURL string) string {
	p := strings.TrimSpace(previewURL)
	if p == "" {
		return ""
	}
	if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return p
	}
	if b := strings.TrimRight(strings.TrimSpace(baseURL), "/"); b != "" {
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		return b + p
	}
	return p
}

func renderForgeInspectorModeToggle(theme Theme, forging, xrayMode bool, hoveredTarget string) string {
	primaryLabel := pick(forging, "Steps", "Diff")
	primarySt := pick(!xrayMode, theme.BadgeInfo, theme.MetaText)
	xraySt := pick(xrayMode, theme.BadgeInfo, theme.MetaText)
	if hoveredTarget == "forge:act:xray" {
		if xrayMode {
			primarySt = theme.HoverBold
		} else {
			xraySt = theme.HoverBold
		}
	}
	return primarySt.Render(primaryLabel) + " " + theme.Divider.Render("│") + " " + xraySt.Render("X-Ray")
}

func renderForgeXRayLines(theme Theme, events []brain.ForgeXRayEvent, loading bool, frame int) []string {
	blockedCount := 0
	for _, ev := range events {
		if strings.EqualFold(strings.TrimSpace(ev.Kind), "blocked") {
			blockedCount++
		}
	}
	hdrParts := []string{theme.ToolHeader.Render("Kernel X-Ray")}
	if len(events) > 0 {
		hdrParts = append(hdrParts, theme.MetaText.Render(pluralize(len(events), "event", "events")))
	}
	if blockedCount > 0 {
		hdrParts = append(hdrParts, theme.BadgeErr.Render(fmt.Sprintf("⊘ %d blocked", blockedCount)))
	}
	lines := []string{strings.Join(hdrParts, "  ")}
	if loading && len(events) == 0 {
		lines = append(lines, "", theme.BadgeInfo.Render(ChevronPulse(frame)+" Loading kernel X-Ray telemetry"))
		return lines
	}
	if len(events) == 0 {
		lines = append(lines, "", theme.MetaText.Render("No kernel X-Ray events recorded for this change"))
		return lines
	}
	lines = append(lines, "")
	for _, ev := range events {
		kind := strings.ToLower(strings.TrimSpace(ev.Kind))
		ts := ""
		if !ev.CreatedAt.IsZero() {
			ts = theme.MetaText.Render(ev.CreatedAt.Format("15:04:05"))
		}
		var kindStyled string
		var binStyle, targetStyle, detailStyle lipgloss.Style
		switch kind {
		case "exec":
			kindStyled = theme.BadgeInfo.Render("EXEC     ")
			binStyle, targetStyle, detailStyle = theme.AsstLabel, theme.CodeText, theme.MetaText
		case "file":
			kindStyled = theme.MetaText.Render("FILE     ")
			binStyle, targetStyle, detailStyle = theme.AsstLabel, theme.TextStyle, theme.MetaText
		case "net":
			kindStyled = theme.BadgeWarn.Render("NET      ")
			binStyle, targetStyle, detailStyle = theme.AsstLabel, theme.WarnStyle, theme.MetaText
		case "blocked":
			kindStyled = theme.BadgeErr.Render("⊘ BLOCKED")
			binStyle, targetStyle, detailStyle = theme.BadgeErr, theme.BadgeErr, theme.BadgeErr
		default:
			label := strings.ToUpper(defaultIfEmpty(kind, "EVENT"))
			kindStyled = theme.MetaText.Render(fmt.Sprintf("%-9s", label))
			binStyle, targetStyle, detailStyle = theme.AsstLabel, theme.TextStyle, theme.MetaText
		}
		src := defaultIfEmpty(strings.TrimSpace(ev.Source), "kernel")
		srcStyled := theme.MetaText.Render("[" + src + "]")
		bin := strings.Join(strings.Fields(ev.Binary), " ")
		target := strings.Join(strings.Fields(ev.Target), " ")
		detail := strings.Join(strings.Fields(ev.Detail), " ")

		parts := appendNonEmpty(nil,
			ts,
			kindStyled,
			srcStyled,
			pick(bin != "", binStyle.Render(bin), ""),
			pick(target != "", targetStyle.Render(target), ""),
		)
		lines = append(lines, strings.Join(parts, "  "))
		if detail != "" {
			lines = append(lines, "          "+detailStyle.Render(detail))
		}
	}
	return lines
}

func renderForgeInspectorPane(theme Theme, m *Model, ch brain.ForgeChange, width, height int, hoveredTarget string) (string, forgeDetailMeta) {
	meta := forgeDetailMeta{actionRowY: -1, previewRowY: -1, xrayRowY: -1}
	_, statusBadge := forgeStatusStyle(theme, ch.Status, m.animFrame)
	_, statsStyled := forgeDiffStats(theme, ch)
	_, behaviorStyled := forgeBehaviorBadge(theme, ch)

	spaceLabel := defaultIfEmpty(ch.SpaceID, "space")
	changeID := defaultIfEmpty(ch.ChangeID, ch.ID)
	headerMeta := appendNonEmpty(nil,
		theme.BadgeInfo.Render(spaceLabel),
		theme.MetaText.Render(changeID),
		statusBadge,
		statsStyled,
		behaviorStyled,
	)

	var headerLines []string
	metaLeft := strings.Join(headerMeta, "  ")
	modeToggle := renderForgeInspectorModeToggle(theme, ch.Status == brain.ForgeStatusForging, m.forgeXRayMode, hoveredTarget)
	toggleW := lipgloss.Width(modeToggle)
	leftW := lipgloss.Width(metaLeft)
	if leftW+2+toggleW <= width {
		gap := max(2, width-leftW-toggleW)
		meta.xrayRowY = 0
		meta.xrayX1 = leftW + gap
		meta.xrayX2 = meta.xrayX1 + toggleW
		headerLines = append(headerLines, metaLeft+strings.Repeat(" ", gap)+modeToggle)
	} else {
		headerLines = append(headerLines, metaLeft)
		meta.xrayRowY = len(headerLines)
		meta.xrayX1 = 0
		meta.xrayX2 = toggleW
		headerLines = append(headerLines, modeToggle)
	}
	headerLines = append(headerLines,
		theme.AsstLabel.Render(truncateStr(defaultIfEmpty(ch.Title, changeID), max(16, width-2))),
	)
	if sum := strings.TrimSpace(ch.Summary); sum != "" {
		headerLines = append(headerLines, theme.MetaText.Render(truncateStr(sanitizeHumanText(sum), max(16, width-2))))
	}
	if ch.Status == brain.ForgeStatusFrozen {
		pausedLine := theme.HoverBold.Render("⏸ paused 0 MB RAM")
		if cp := m.latestForgeCheckpointFor(ch.ID); cp != nil {
			cpPill := renderForgeCheckpointSummary(theme, *cp)
			if lipgloss.Width(pausedLine)+3+lipgloss.Width(cpPill) <= max(16, width) {
				headerLines = append(headerLines, pausedLine+"   "+cpPill)
			} else {
				headerLines = append(headerLines, pausedLine, cpPill)
			}
		} else {
			headerLines = append(headerLines, pausedLine)
		}
	}

	// Interactive prompt or clickable action bar.
	switch {
	case m.forgeSteerMode:
		steerLine := theme.BadgeInfo.Render("Steer › ") + m.forgeSteerInput + renderGhostCaret(theme) +
			pick(m.forgeSteerInput == "", theme.MetaText.Render("Send live guidance (Enter send, Esc cancel)"), "")
		headerLines = append(headerLines, steerLine)
	case m.forgeForkMode:
		forkPrompt := theme.HoverBold.Render(fmt.Sprintf("Fork at step %d", m.forgeForkStepNum)) + "  " +
			theme.MetaText.Render("model (optional): ") + m.forgeForkInput + renderGhostCaret(theme)
		forkHint := theme.MetaText.Render("Type model or model | note  Up/Down step  Enter fork  Esc cancel")
		headerLines = append(headerLines, forkPrompt, forkHint)
	case m.forgeCancelConfirm:
		headerLines = append(headerLines,
			theme.BadgeErr.Render("Cancel active forging run?")+"   "+
				theme.BadgeErr.Render("[y/Enter] Confirm")+"   "+
				theme.MetaText.Render("[n/Esc] Keep forging"),
		)
	default:
		pills := buildForgeActionPills(theme, ch, m.forgeShowRawDiff, m.forgeXRayMode, hoveredTarget)
		meta.actionRowY = len(headerLines)
		pillLines, laidOut := layoutForgeActionPills(pills, meta.actionRowY, max(20, width))
		meta.pills = laidOut
		headerLines = append(headerLines, pillLines...)
	}
	headerLines = append(headerLines, theme.Rule(max(16, width-1)))

	var bodyLines []string
	if m.forgeXRayMode {
		events := m.forgeXRayEvents
		if m.forgeXRayChangeID != "" && m.forgeXRayChangeID != ch.ID {
			events = nil
		}
		bodyLines = append(bodyLines, renderForgeXRayLines(theme, events, m.forgeXRayLoading, m.animFrame)...)
	} else if ch.Status == brain.ForgeStatusForging {
		steps := m.forgeRunSteps
		steers := m.forgeRunSteers
		if ch.RunID != "" && m.forgeRunStepsID != ch.RunID {
			steps, steers = nil, nil
		}
		bodyLines = append(bodyLines, renderRunStepLines(theme, steps, steers, true, m.animFrame, max(16, width-1), m.now())...)
	} else {
		if ch.HasConflict || ch.Status == brain.ForgeStatusConflict {
			bodyLines = append(bodyLines, theme.BadgeErr.Render("⊘ Conflict detected   press r to resolve"), "")
		}
		if pURL := strings.TrimSpace(ch.PreviewURL); pURL != "" {
			fullURL := resolveForgePreviewURL(m.baseURL(), pURL)
			meta.previewURL = fullURL
			meta.previewRowY = len(headerLines) + len(bodyLines)
			linkStyle := pick(hoveredTarget == "forge:preview", theme.HoverUnderline, theme.BadgeInfo)
			bodyLines = append(bodyLines, theme.MetaText.Render("Preview  ")+linkStyle.Render(FormatOSC8Link(fullURL, pURL)), "")
		}
		if aid := strings.TrimSpace(ch.ScreenshotArtifactID); aid != "" && m.inlineImagesEnabled && m.kittyCache != nil {
			maxCols := inlineImageMaxCols(width)
			if ent, ok := m.kittyCache.Get(kittyImgCacheKey{artifactID: aid, maxCols: maxCols}); ok {
				bodyLines = append(bodyLines, strings.Split(RenderInlineImageBlock(theme, ent), "\n")...)
				bodyLines = append(bodyLines, "")
			}
		}
		hasAST := strings.TrimSpace(ch.DiffAST) != ""
		showingAST := !m.forgeShowRawDiff && hasAST
		diffTitle := pick(showingAST, "AST diff", "Raw diff")
		diffSource := pick(showingAST, ch.DiffAST, defaultIfEmpty(ch.DiffText, ch.DiffAST))
		if strings.TrimSpace(diffSource) != "" {
			toggleHint := pick(hasAST, "  "+theme.MetaText.Render("v toggle AST / Raw"), "")
			bodyLines = append(bodyLines, theme.ToolHeader.Render(diffTitle)+toggleHint)
			colored := colorizeDiff(theme, diffSource, 0)
			bodyLines = append(bodyLines, strings.Split(colored, "\n")...)
		} else {
			bodyLines = append(bodyLines, theme.MetaText.Render("No diff recorded for this change."))
		}
	}

	bodyAvailH := max(2, height-len(headerLines))
	maxScroll := max(0, len(bodyLines)-bodyAvailH)
	meta.maxScroll = maxScroll
	scroll := max(0, min(maxScroll, m.forgeScroll))
	if meta.previewRowY >= len(headerLines) {
		rel := (meta.previewRowY - len(headerLines)) - scroll
		if rel < 0 || rel >= bodyAvailH {
			meta.previewRowY = -1
		} else {
			meta.previewRowY = len(headerLines) + rel
		}
	}
	visibleBody := bodyLines[min(scroll, len(bodyLines)):min(len(bodyLines), scroll+bodyAvailH)]
	if scroll+bodyAvailH < len(bodyLines) && len(visibleBody) > 0 {
		visibleBody = append(slices.Clone(visibleBody[:len(visibleBody)-1]), theme.MetaText.Render("  ↓ more (PgDn / wheel)"))
	}
	all := append(headerLines, visibleBody...)
	all = padLinesTo(all, height, "")
	if len(all) > height {
		all = all[:height]
	}
	return strings.Join(all, "\n"), meta
}

func (m Model) forgeTargetAt(x, y, topY, w, h int) (kind string, idx int, actionID, previewURL string, g forgePaneGeo) {
	if len(m.forgeChanges) == 0 {
		return "", -1, "", "", forgePaneGeo{}
	}
	bodyH := max(1, h-topY-lipgloss.Height(m.renderPiFooter(w)))
	hasNote := m.forgeStatusHeader() != ""
	g = computeForgeGeo(len(m.forgeChanges), m.forgeIdx, topY, w, bodyH, hasNote)
	listEndY := g.listStartY + g.vis*g.rowH
	if x < g.clickListW && y >= g.listStartY && y < listEndY {
		row := (y - g.listStartY) / g.rowH
		if i := g.start + row; i >= 0 && i < len(m.forgeChanges) {
			return "change", i, "", "", g
		}
	}
	if x >= g.detailX && y >= g.detailStartY {
		ch := m.forgeChanges[clampSlashIdx(m.forgeIdx, len(m.forgeChanges))]
		_, meta := renderForgeInspectorPane(m.theme, &m, ch, g.detailW, g.detailH, "")
		if meta.xrayRowY >= 0 && y == g.detailStartY+meta.xrayRowY && x >= g.detailX+meta.xrayX1 && x < g.detailX+meta.xrayX2 {
			return "action", -1, "xray", "", g
		}
		if meta.actionRowY >= 0 {
			for _, p := range meta.pills {
				if p.Row >= 0 && y == g.detailStartY+p.Row && x >= g.detailX+p.X1 && x < g.detailX+p.X2 {
					return "action", -1, p.ID, "", g
				}
			}
		}
		if meta.previewRowY >= 0 && y == g.detailStartY+meta.previewRowY && meta.previewURL != "" {
			return "preview", -1, "", meta.previewURL, g
		}
	}
	return "", -1, "", "", g
}

func (m Model) forgeHoverAt(x, y, topY, w, h int) string {
	kind, idx, actionID, _, _ := m.forgeTargetAt(x, y, topY, w, h)
	switch kind {
	case "change":
		return fmt.Sprintf("forge:change:%d", idx)
	case "action":
		switch actionID {
		case "xray", "freeze", "resume", "fork":
			return "forge:act:" + actionID
		}
		return "forge:action:" + actionID
	case "preview":
		return "forge:preview"
	default:
		return ""
	}
}

func (m Model) handleForgeClick(x, y, topY, w, h int) (tea.Model, tea.Cmd) {
	if len(m.forgeChanges) == 0 {
		return m, nil
	}
	kind, idx, actionID, previewURL, g := m.forgeTargetAt(x, y, topY, w, h)
	switch kind {
	case "change":
		m.haptics.TriggerClick()
		m.forgeIdx = idx
		m.forgeScroll = 0
		m.forgeSteerMode, m.forgeCancelConfirm, m.forgeForkMode, m.forgeForkInput = false, false, false, ""
		return m, m.maybePrefetchForgeDetails()
	case "action":
		m.haptics.TriggerClick()
		return m.triggerForgeAction(actionID)
	case "preview":
		m.haptics.TriggerClick()
		if previewURL != "" {
			return m, func() tea.Msg { return linkOpenedMsg{truncateStr(previewURL, 40), openLocalTargetFn(previewURL)} }
		}
		return m, nil
	}
	if x >= g.detailX && y >= g.detailStartY {
		m.startDragSelection("forge", max(0, y-topY), x)
	}
	return m, nil
}

func (m Model) handleForgeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.forgeSteerMode {
		switch msg.Type {
		case tea.KeyEsc:
			m.forgeSteerMode, m.forgeSteerInput = false, ""
		case tea.KeyEnter:
			note := strings.TrimSpace(m.forgeSteerInput)
			m.forgeSteerMode, m.forgeSteerInput = false, ""
			if note != "" {
				if sel := m.selectedForgeChange(); sel != nil && sel.RunID != "" {
					m.forgeActionPending = "Sending steering guidance"
					return m, m.cmdForgeSteerRun(sel.RunID, note)
				}
			}
		default:
			editLineInput(&m.forgeSteerInput, msg)
		}
		return m, nil
	}
	if m.forgeForkMode {
		switch msg.Type {
		case tea.KeyEsc:
			m.forgeForkMode, m.forgeForkInput = false, ""
		case tea.KeyUp:
			m.forgeForkStepNum++
		case tea.KeyDown:
			if m.forgeForkStepNum > 0 {
				m.forgeForkStepNum--
			}
		case tea.KeyEnter:
			modelName, promptNote := parseForgeForkInput(m.forgeForkInput)
			stepNum := m.forgeForkStepNum
			m.forgeForkMode, m.forgeForkInput = false, ""
			if sel := m.selectedForgeChange(); sel != nil {
				if m.client == nil {
					m.forgeStatusNote = "Offline: cannot fork change"
					return m, nil
				}
				m.forgeActionPending = "Forking change"
				req := ForgeForkRequest{StepNum: stepNum, Model: modelName, PromptNote: promptNote}
				return m, batchNonNil(m.cmdForkForgeChange(sel.ID, req), m.ensureAnimTick())
			}
		default:
			editLineInput(&m.forgeForkInput, msg)
		}
		return m, nil
	}
	if m.forgeCancelConfirm {
		switch key {
		case "y", "Y", "enter":
			m.forgeCancelConfirm = false
			if sel := m.selectedForgeChange(); sel != nil && sel.RunID != "" {
				m.forgeActionPending = "Cancelling forging run"
				return m, m.cmdForgeCancelRun(sel.RunID)
			}
		case "n", "N", "esc":
			m.forgeCancelConfirm = false
		}
		return m, nil
	}

	if dir := listNavDir(key); dir != 0 {
		if m.stepListCursor(&m.forgeIdx, dir, len(m.forgeChanges)) {
			m.forgeScroll = 0
			return m, m.maybePrefetchForgeDetails()
		}
		return m, nil
	}
	w, h := m.dims()
	switch key {
	case "pgup", "[", "pgdown", "]":
		dir := pick(key == "pgup" || key == "[", -1, 1)
		bodyH := max(1, h-m.bodyTopY()-lipgloss.Height(m.renderPiFooter(w)))
		_, meta := RenderForgeView(m.theme, &m, w, bodyH)
		m.scrollOverlay(&m.forgeScroll, dir*6, meta.maxScroll, dir)
		return m, nil
	case "l", "enter":
		return m.triggerForgeAction("land")
	case "u":
		return m.triggerForgeAction("undo")
	case "a":
		return m.triggerForgeAction("abandon")
	case "r":
		if sel := m.selectedForgeChange(); sel != nil && (sel.Status == brain.ForgeStatusConflict || sel.Status == brain.ForgeStatusGate) {
			return m.triggerForgeAction("resolve")
		}
		m.forgeStatusNote = "Refreshing Forge"
		return m, m.cmdFetchForgeChanges()
	case "d":
		return m.triggerForgeAction("pull")
	case "v":
		return m.triggerForgeAction("toggle_diff")
	case "s":
		return m.triggerForgeAction("steer")
	case "z":
		if sel := m.selectedForgeChange(); sel != nil && sel.Status == brain.ForgeStatusFrozen {
			return m.triggerForgeAction("resume")
		}
		return m.triggerForgeAction("freeze")
	case "f":
		return m.triggerForgeAction("fork")
	case "x":
		if sel := m.selectedForgeChange(); sel != nil && sel.Status == brain.ForgeStatusForging {
			return m.triggerForgeAction("cancel")
		}
		return m.triggerForgeAction("xray")
	case "X":
		return m.triggerForgeAction("xray")
	}
	return m, nil
}

func (m Model) triggerForgeAction(actionID string) (tea.Model, tea.Cmd) {
	sel := m.selectedForgeChange()
	if sel == nil {
		return m, nil
	}
	switch actionID {
	case "toggle_diff":
		m.forgeXRayMode = false
		m.forgeShowRawDiff = !m.forgeShowRawDiff
		m.forgeScroll = 0
		m.forgeStatusNote = pick(m.forgeShowRawDiff, "Showing Raw diff", "Showing AST diff")
		return m, nil
	case "xray":
		m.forgeXRayMode = !m.forgeXRayMode
		m.forgeScroll = 0
		if m.forgeXRayMode {
			m.forgeStatusNote = "Showing kernel X-Ray"
			if m.client != nil {
				if m.forgeXRayChangeID != sel.ID {
					m.forgeXRayEvents = nil
					m.forgeXRayChangeID = sel.ID
				}
				m.forgeXRayLoading = true
				return m, batchNonNil(m.cmdFetchForgeXRay(sel.ID), m.ensureAnimTick())
			}
			return m, nil
		}
		m.forgeStatusNote = pick(sel.Status == brain.ForgeStatusForging, "Showing live steps", "Showing diff")
		return m, nil
	case "steer":
		if sel.Status != brain.ForgeStatusForging || strings.TrimSpace(sel.RunID) == "" {
			m.forgeStatusNote = "Only forging changes can be steered"
			return m, nil
		}
		m.forgeSteerMode, m.forgeSteerInput = true, ""
		return m, nil
	case "cancel":
		if sel.Status != brain.ForgeStatusForging || strings.TrimSpace(sel.RunID) == "" {
			m.forgeStatusNote = "Only forging changes can be cancelled"
			return m, nil
		}
		m.forgeCancelConfirm = true
		return m, nil
	case "land":
		if sel.Status != brain.ForgeStatusReady && sel.Status != brain.ForgeStatusGate {
			m.forgeStatusNote = "Only ready or gate changes can land to main"
			return m, nil
		}
		if m.client == nil {
			m.forgeStatusNote = "Offline: cannot land change"
			return m, nil
		}
		m.forgeActionPending = "Landing to main"
		return m, batchNonNil(m.cmdLandForgeChange(sel.ID), m.ensureAnimTick())
	case "undo":
		if sel.Status != brain.ForgeStatusLanded || strings.TrimSpace(sel.PreLandOpID) == "" {
			m.forgeStatusNote = "Undo requires a landed change with an operation snapshot"
			return m, nil
		}
		if m.client == nil {
			m.forgeStatusNote = "Offline: cannot undo change"
			return m, nil
		}
		m.forgeActionPending = "Undoing landed change"
		return m, batchNonNil(m.cmdUndoForgeChange(sel.ID), m.ensureAnimTick())
	case "abandon":
		if sel.Status == brain.ForgeStatusLanded || sel.Status == brain.ForgeStatusAbandoned {
			m.forgeStatusNote = "Change is already " + string(sel.Status)
			return m, nil
		}
		if m.client == nil {
			m.forgeStatusNote = "Offline: cannot abandon change"
			return m, nil
		}
		m.forgeActionPending = "Abandoning change"
		return m, batchNonNil(m.cmdAbandonForgeChange(sel.ID), m.ensureAnimTick())
	case "resolve":
		if sel.Status != brain.ForgeStatusConflict && sel.Status != brain.ForgeStatusGate {
			m.forgeStatusNote = "Only conflict or gate changes can be resolved"
			return m, nil
		}
		if m.client == nil {
			m.forgeStatusNote = "Offline: cannot resolve change"
			return m, nil
		}
		m.forgeActionPending = "Resolving change"
		return m, batchNonNil(m.cmdResolveForgeChange(sel.ID, ""), m.ensureAnimTick())
	case "freeze":
		if sel.Status != brain.ForgeStatusForging && sel.Status != brain.ForgeStatusReady && sel.Status != brain.ForgeStatusGate {
			m.forgeStatusNote = "Only forging, ready, or gate changes can be frozen"
			return m, nil
		}
		if m.client == nil {
			m.forgeStatusNote = "Offline: cannot freeze change"
			return m, nil
		}
		m.forgeActionPending = "Freezing change"
		return m, batchNonNil(m.cmdFreezeForgeChange(sel.ID), m.ensureAnimTick())
	case "resume":
		if sel.Status != brain.ForgeStatusFrozen {
			m.forgeStatusNote = "Only frozen changes can be resumed"
			return m, nil
		}
		if m.client == nil {
			m.forgeStatusNote = "Offline: cannot resume change"
			return m, nil
		}
		m.forgeActionPending = "Resuming change"
		return m, batchNonNil(m.cmdResumeForgeChange(sel.ID), m.ensureAnimTick())
	case "fork":
		m.forgeSteerMode, m.forgeCancelConfirm = false, false
		m.forgeForkMode, m.forgeForkInput = true, ""
		m.forgeForkStepNum = m.currentForgeStepNum(*sel)
		return m, nil
	case "pull":
		return m.pullForgeChange(*sel)
	}
	return m, nil
}

func (m Model) pullForgeChange(ch brain.ForgeChange) (tea.Model, tea.Cmd) {
	if len(ch.Files) > 0 {
		filesCopy := maps.Clone(ch.Files)
		m.forgeStatusNote = fmt.Sprintf("Pulling %s to cwd", pluralize(len(filesCopy), "file", "files"))
		return m, func() tea.Msg {
			var saved []string
			for _, name := range slices.Sorted(maps.Keys(filesCopy)) {
				dest := UniqueCwdDownloadDest(filepath.Base(name))
				if err := os.WriteFile(dest, []byte(filesCopy[name]), 0o644); err != nil {
					return artifactPulledMsg{err: err, target: "forge"}
				}
				saved = append(saved, filepath.Base(dest))
			}
			return artifactPulledMsg{filenames: saved, target: "forge"}
		}
	}
	if aid := strings.TrimSpace(ch.ScreenshotArtifactID); aid != "" && m.client != nil {
		fname := fmt.Sprintf("%s-preview.png", defaultIfEmpty(ch.ChangeID, defaultIfEmpty(ch.ID, "forge")))
		m.forgeStatusNote = "Pulling " + fname
		return m, m.cmdPullArtifactsToCwd([]brain.Artifact{{ID: aid, Filename: fname}}, "forge")
	}
	if ch.RunID != "" {
		for _, c := range m.inbox.Cards {
			if c.Card != nil && c.Card.RunID == ch.RunID {
				if arts := inboxCardArtifacts(c.Card, c.ProjectID); len(arts) > 0 && m.client != nil {
					m.forgeStatusNote = "Pulling " + arts[0].Filename
					return m, m.cmdPullArtifactsToCwd(arts, "forge")
				}
			}
		}
	}
	if diff := defaultIfEmpty(ch.DiffText, ch.DiffAST); diff != "" {
		fname := fmt.Sprintf("%s.patch", defaultIfEmpty(ch.ChangeID, defaultIfEmpty(ch.ID, "change")))
		m.forgeStatusNote = "Pulling " + fname
		return m, func() tea.Msg {
			dest := UniqueCwdDownloadDest(fname)
			if err := os.WriteFile(dest, []byte(diff), 0o644); err != nil {
				return artifactPulledMsg{err: err, target: "forge"}
			}
			return artifactPulledMsg{filenames: []string{filepath.Base(dest)}, target: "forge"}
		}
	}
	m.forgeStatusNote = "No files or artifacts available to pull"
	return m, nil
}

func (m Model) cmdFetchForgeChanges() tea.Cmd {
	if m.client == nil {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		changes, err := client.ListForgeChanges(ctx, "", "")
		return forgeChangesMsg{changes: changes, err: err}
	})
}

func (m Model) cmdFetchForgeRunSteps(runID string) tea.Cmd {
	id := strings.TrimSpace(runID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		steps, steers, err := client.FetchRunSteps(ctx, id)
		return forgeRunStepsMsg{runID: id, steps: steps, steers: steers, err: err}
	})
}

func (m Model) cmdFetchForgeXRay(changeID string) tea.Cmd {
	id := strings.TrimSpace(changeID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		events, err := client.ListForgeXRay(ctx, id)
		return forgeXRayMsg{changeID: id, events: events, err: err}
	})
}

func (m *Model) maybePrefetchForgeDetails() tea.Cmd {
	sel := m.selectedForgeChange()
	if sel == nil || m.client == nil {
		return nil
	}
	var cmds []tea.Cmd
	if sel.Status == brain.ForgeStatusForging && strings.TrimSpace(sel.RunID) != "" {
		cmds = append(cmds, m.cmdFetchForgeRunSteps(sel.RunID))
	}
	if sel.Status == brain.ForgeStatusFrozen {
		cmds = append(cmds, m.cmdFetchForgeCheckpoints(sel.ID))
	}
	if m.forgeXRayMode {
		if m.forgeXRayChangeID != sel.ID {
			m.forgeXRayEvents = nil
			m.forgeXRayChangeID = sel.ID
			m.forgeXRayLoading = true
		}
		cmds = append(cmds, m.cmdFetchForgeXRay(sel.ID))
	}
	if aid := strings.TrimSpace(sel.ScreenshotArtifactID); aid != "" && m.inlineImagesEnabled {
		w, _ := m.dims()
		detailW := max(24, w-min(48, max(32, (w*40)/100))-3)
		if w < 96 {
			detailW = max(20, w-2)
		}
		art := brain.Artifact{ID: aid, Filename: "preview.png", MimeType: "image/png"}
		cmds = append(cmds, m.cmdFetchInlineImage(art, inlineImageMaxCols(detailW)))
	}
	return batchNonNil(cmds...)
}

func (m Model) cmdLandForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		res, err := client.LandForgeChange(ctx, id)
		note := "✓ Landed to main"
		if err == nil && res != nil && res.SymbolsIndexed > 0 {
			note = fmt.Sprintf("✓ Landed to main (%d symbols indexed)", res.SymbolsIndexed)
		}
		return forgeActionDoneMsg{action: "land", changeID: id, note: note, err: err}
	})
}

func (m Model) cmdUndoForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		_, err := client.UndoForgeChange(ctx, id)
		return forgeActionDoneMsg{action: "undo", changeID: id, note: "✓ Undid landed change", err: err}
	})
}

func (m Model) cmdAbandonForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(20*time.Second, func(ctx context.Context) tea.Msg {
		_, err := client.AbandonForgeChange(ctx, id)
		return forgeActionDoneMsg{action: "abandon", changeID: id, note: "✓ Change abandoned", err: err}
	})
}

func (m Model) cmdResolveForgeChange(id, notes string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(20*time.Second, func(ctx context.Context) tea.Msg {
		_, err := client.ResolveForgeChange(ctx, id, notes)
		return forgeActionDoneMsg{action: "resolve", changeID: id, note: "✓ Change resolved", err: err}
	})
}

func (m Model) cmdFreezeForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		res, err := client.FreezeForgeChange(ctx, id)
		note := "⏸ Frozen (0 MB RAM)"
		var cp *brain.ForgeCheckpoint
		if err == nil && res != nil && res.Checkpoint != nil {
			cp = res.Checkpoint
			kind := defaultIfEmpty(strings.TrimSpace(cp.Kind), "workspace")
			note = fmt.Sprintf("⏸ Frozen (%s checkpoint, 0 MB RAM)", kind)
		}
		return forgeActionDoneMsg{action: "freeze", changeID: id, note: note, checkpoint: cp, err: err}
	})
}

func (m Model) cmdResumeForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		res, err := client.ResumeForgeChange(ctx, id)
		var cp *brain.ForgeCheckpoint
		if err == nil && res != nil && res.Checkpoint != nil {
			cp = res.Checkpoint
		}
		return forgeActionDoneMsg{action: "resume", changeID: id, note: "✓ Resumed change", checkpoint: cp, err: err}
	})
}

func (m Model) cmdFetchForgeCheckpoints(changeID string) tea.Cmd {
	id := strings.TrimSpace(changeID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		cps, err := client.ListForgeCheckpoints(ctx, id)
		return forgeCheckpointsMsg{changeID: id, checkpoints: cps, err: err}
	})
}

func (m Model) cmdForkForgeChange(id string, req ForgeForkRequest) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		forked, err := client.ForkForgeChange(ctx, id, req)
		selectID := ""
		note := fmt.Sprintf("✓ Forked at step %d", req.StepNum)
		if err == nil && forked != nil {
			selectID = strings.TrimSpace(forked.ID)
			if label := defaultIfEmpty(strings.TrimSpace(forked.Title), strings.TrimSpace(forked.ChangeID)); label != "" {
				note = "✓ Forked " + label
			}
		}
		return forgeActionDoneMsg{action: "fork", changeID: id, selectID: selectID, note: note, err: err}
	})
}

func (m Model) cmdForgeSteerRun(runID, note string) tea.Cmd {
	client := m.client
	if client == nil {
		return nil
	}
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		err := client.post(ctx, "/api/v1/runs/"+url.PathEscape(runID)+"/steer", map[string]any{"message": note})
		return forgeActionDoneMsg{action: "steer", changeID: runID, note: "✓ Steering note queued", err: err}
	})
}

func (m Model) cmdForgeCancelRun(runID string) tea.Cmd {
	client := m.client
	if client == nil {
		return nil
	}
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		err := client.post(ctx, "/api/v1/runs/"+url.PathEscape(runID)+"/cancel", map[string]any{"reason": "cancelled from Forge"})
		return forgeActionDoneMsg{action: "cancel", changeID: runID, note: "✓ Forging run cancelled", err: err}
	})
}

func (m Model) cmdCreateSpace(spaceID string) tea.Cmd {
	id := strings.TrimSpace(spaceID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		p, err := client.CreateProject(ctx, brain.Project{
			ID:            id,
			Name:          id,
			Stage:         brain.StageBuilding,
			DefaultBranch: "main",
		})
		if err != nil {
			return spaceCreatedMsg{err: err}
		}
		if p == nil {
			return spaceCreatedMsg{project: brain.Project{ID: id, Name: id, Stage: brain.StageBuilding, DefaultBranch: "main"}}
		}
		return spaceCreatedMsg{project: *p}
	})
}

func sanitizeSpaceSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.':
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == ' ':
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-.")
}
