package tui

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
)

type forgeInspectorTab int

const (
	forgeTabAuto forgeInspectorTab = iota
	forgeTabDiff
	forgeTabSteps
	forgeTabXRay
)

type forgeChangesMsg struct {
	changes []brain.ForgeChange
	err     error
}

type forgeActionDoneMsg struct {
	action, changeID, selectID, note string
	symbolsIndexed                   int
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

type forgeTraceMsg struct {
	runID string
	spans []brain.TraceSpan
	err   error
}

type forgeExportDoneMsg struct {
	dir       string
	count     int
	patchName string
	err       error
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

type forgeTabHit struct {
	ID     string
	Row    int
	X1, X2 int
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
	tabs        []forgeTabHit
	pills       []forgeActionPill
	maxScroll   int
}

// forgeWaitingChanges returns only real open Forge changes awaiting human action (ready or gate).
func (m Model) forgeWaitingChanges() []brain.ForgeChange {
	var waiting []brain.ForgeChange
	for _, ch := range m.forgeChanges {
		if ch.Status == brain.ForgeStatusGate || ch.Status == brain.ForgeStatusReady {
			waiting = append(waiting, ch)
		}
	}
	return waiting
}

func (m Model) forgeCounts() (forging, attention int) {
	for _, ch := range m.forgeChanges {
		switch ch.Status {
		case brain.ForgeStatusForging:
			forging++
		case brain.ForgeStatusGate, brain.ForgeStatusReady:
			attention++
		}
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
				forgingTitle = forgeDisplayTitle(ch)
			}
		case brain.ForgeStatusGate, brain.ForgeStatusReady:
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

func (m Model) effectiveForgeTab(ch brain.ForgeChange) forgeInspectorTab {
	if m.forgeXRayMode || m.forgeTab == forgeTabXRay {
		return forgeTabXRay
	}
	if m.forgeTab == forgeTabSteps {
		return forgeTabSteps
	}
	if m.forgeTab == forgeTabDiff {
		return forgeTabDiff
	}
	if ch.Status == brain.ForgeStatusForging {
		return forgeTabSteps
	}
	return forgeTabDiff
}

var forgeDisplayReplacer = strings.NewReplacer(
	"—", " - ",
	"–", " - ",
	"·", " ",
	"…", "",
	"...", "",
)

func sanitizeForgeDisplayText(s string) string {
	clean := forgeDisplayReplacer.Replace(strings.TrimSpace(s))
	return strings.Join(strings.Fields(clean), " ")
}

func forgeDisplayTitle(ch brain.ForgeChange) string {
	fallback := defaultIfEmpty(strings.TrimSpace(ch.SpaceID), "Change")
	return sanitizeForgeDisplayText(forge.SanitizeChangeTitle(ch.Title, fallback))
}

func clampPlainText(s string, maxWidth int) string {
	clean := sanitizeForgeDisplayText(s)
	if maxWidth <= 0 {
		return ""
	}
	if ansi.StringWidth(clean) <= maxWidth {
		return clean
	}
	return strings.TrimSpace(ansi.Truncate(clean, maxWidth, ""))
}

// clampPaneLine strictly clamps a single rendered terminal line (including ANSI styles,
// wide CJK runes, and emojis) to display width <= width so horizontal joins never overflow.
func clampPaneLine(line string, width int) string {
	if width <= 0 {
		return ""
	}
	// Preserve Kitty Graphics APC thumbnail sequences untouched.
	if strings.Contains(line, "\x1b_G") {
		return line
	}
	s := strings.ReplaceAll(line, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", "  ")
	if ansi.StringWidth(s) <= width {
		return s
	}
	return ansi.Truncate(s, width, "")
}

// joinForgePanes strictly clamps every left and right line to its exact column width
// before joining horizontally with divider, guaranteeing zero overflow across panes.
func joinForgePanes(leftLines, rightLines []string, leftW, rightW int, divider string) string {
	n := max(len(leftLines), len(rightLines))
	if n == 0 {
		return ""
	}
	rows := make([]string, 0, n)
	for i := 0; i < n; i++ {
		rawL := ""
		if i < len(leftLines) {
			rawL = leftLines[i]
		}
		rawR := ""
		if i < len(rightLines) {
			rawR = rightLines[i]
		}
		l := clampPaneLine(rawL, leftW)
		lw := ansi.StringWidth(l)
		if strings.Contains(l, "\x1b") && !strings.HasSuffix(l, ansiReset) {
			l += ansiReset
		}
		if lw < leftW {
			l += strings.Repeat(" ", leftW-lw)
		}
		r := clampPaneLine(rawR, rightW)
		if strings.Contains(r, "\x1b") && !strings.Contains(r, "\x1b_G") && !strings.HasSuffix(r, ansiReset) {
			r += ansiReset
		}
		rows = append(rows, l+divider+r)
	}
	return strings.Join(rows, "\n")
}

func forgeStatusEdge(theme Theme, status brain.ForgeChangeStatus, frame int) string {
	switch status {
	case brain.ForgeStatusForging:
		return pick((max(0, frame)/4)%2 == 0, theme.ForgeEdgeForgingA, theme.ForgeEdgeForgingB)
	case brain.ForgeStatusReady, brain.ForgeStatusGate:
		return theme.ForgeEdgeWarn
	case brain.ForgeStatusLanded:
		return theme.ForgeEdgeOK
	case brain.ForgeStatusFrozen:
		return theme.ForgeEdgeFrozen
	case brain.ForgeStatusConflict, brain.ForgeStatusAbandoned:
		return theme.ForgeEdgeErr
	default:
		return theme.Divider.Render("▌")
	}
}

func forgeStatusStyle(theme Theme, status brain.ForgeChangeStatus, frame int) (glyph, badge string) {
	switch status {
	case brain.ForgeStatusForging:
		return theme.BadgeInfo.Render(ChevronPulse(frame)), theme.BadgeInfo.Render("FORGING")
	case brain.ForgeStatusFrozen:
		return theme.HoverBold.Render("⏸"), theme.HoverBold.Render("⏸ FROZEN")
	case brain.ForgeStatusGate:
		return theme.BadgeWarn.Render("◆"), theme.BadgeWarn.Render("GATE")
	case brain.ForgeStatusReady:
		return theme.BadgeWarn.Render("◆"), theme.BadgeWarn.Render("READY")
	case brain.ForgeStatusLanded:
		return theme.BadgeOK.Render("✓"), theme.BadgeOK.Render("LANDED")
	case brain.ForgeStatusConflict:
		return theme.BadgeErr.Render("⊘"), theme.BadgeErr.Render("CONFLICT")
	case brain.ForgeStatusAbandoned:
		return theme.BadgeErr.Render("⊘"), theme.BadgeErr.Render("ABANDONED")
	default:
		return theme.MetaText.Render("○"), theme.MetaText.Render(strings.ToUpper(defaultIfEmpty(string(status), "CHANGE")))
	}
}

func forgeBandStatusPill(theme Theme, status brain.ForgeChangeStatus, frame int) string {
	switch status {
	case brain.ForgeStatusForging:
		return theme.ForgeBandBadgeInfo.Render(ChevronPulse(frame) + " FORGING")
	case brain.ForgeStatusFrozen:
		return theme.ForgeBandBadgeIce.Render("⏸ FROZEN")
	case brain.ForgeStatusGate:
		return theme.ForgeBandBadgeWarn.Render("◆ GATE")
	case brain.ForgeStatusReady:
		return theme.ForgeBandBadgeWarn.Render("◆ READY")
	case brain.ForgeStatusLanded:
		return theme.ForgeBandBadgeOK.Render("✓ LANDED")
	case brain.ForgeStatusConflict:
		return theme.ForgeBandBadgeErr.Render("⊘ CONFLICT")
	case brain.ForgeStatusAbandoned:
		return theme.ForgeBandBadgeErr.Render("⊘ ABANDONED")
	default:
		return theme.ForgeBandMeta.Render(strings.ToUpper(defaultIfEmpty(string(status), "CHANGE")))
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

func forgeBandDiffStats(theme Theme, ch brain.ForgeChange) string {
	if ch.Additions == 0 && ch.Deletions == 0 {
		return ""
	}
	return theme.ForgeBandDiffAdd.Render(fmt.Sprintf("+%d", ch.Additions)) +
		theme.ForgeBand.Render(" ") +
		theme.ForgeBandDiffDel.Render(fmt.Sprintf("-%d", ch.Deletions))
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

func formatForgeAge(ch brain.ForgeChange, now time.Time) string {
	ts := ch.UpdatedAt
	if ts.IsZero() {
		ts = ch.CreatedAt
	}
	if ts.IsZero() {
		return ""
	}
	d := max(0, now.Sub(ts))
	switch {
	case d < time.Second:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

func forgeFileCount(ch brain.ForgeChange) int {
	if len(ch.Files) > 0 {
		return len(ch.Files)
	}
	seen := make(map[string]bool)
	for _, src := range []string{ch.DiffText, ch.DiffAST} {
		for _, ln := range strings.Split(src, "\n") {
			if rest, ok := strings.CutPrefix(ln, "+++ b/"); ok {
				if p := strings.TrimSpace(rest); p != "" {
					seen[p] = true
				}
			} else if rest, ok := strings.CutPrefix(ln, "diff --git "); ok {
				if fields := strings.Fields(rest); len(fields) >= 2 {
					seen[strings.TrimPrefix(fields[1], "b/")] = true
				}
			}
		}
		if len(seen) > 0 {
			return len(seen)
		}
	}
	return 0
}

func (m Model) forgeChangeModelSlug(ch brain.ForgeChange) string {
	runID := strings.TrimSpace(ch.RunID)
	if runID == "" {
		return ""
	}
	for _, list := range [][]brain.Run{m.workers.Runs, m.recentRuns()} {
		for _, r := range list {
			if r.ID == runID && strings.TrimSpace(r.Model) != "" {
				return shortName(r.Model)
			}
		}
	}
	if m.forgeRunStepsID == runID {
		for i := len(m.forgeRunSteps) - 1; i >= 0; i-- {
			if mdl := strings.TrimSpace(m.forgeRunSteps[i].Model); mdl != "" {
				return shortName(mdl)
			}
		}
	}
	return ""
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

func computeForgeGeo(total, cursor, topY, w, bodyH int, _ bool) forgePaneGeo {
	availH := max(4, bodyH)
	listStartY := topY
	split := w >= 96
	rowH := pick(split, 2, 1)
	if split {
		listW := min(46, max(32, (w*38)/100))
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

// buildForgeActionPills constructs the uniform bracket-free action strip on the Basalt header band.
func buildForgeActionPills(theme Theme, ch brain.ForgeChange, showRawDiff bool, hoveredTarget string) []forgeActionPill {
	makePill := func(id, keyCap, label string, lblStyle lipgloss.Style) forgeActionPill {
		hov := hoveredTarget == "forge:action:"+id || hoveredTarget == "forge:act:"+id
		kSt := theme.ForgeBandKeyCap
		lSt := lblStyle
		if hov {
			if id == "freeze" || id == "resume" {
				kSt = theme.ForgeBandHoverUL
				lSt = theme.ForgeBandHoverUL
			} else {
				kSt = theme.ForgeBandHover
				lSt = theme.ForgeBandHover
			}
		}
		r := kSt.Render(keyCap) + theme.ForgeBand.Render(" ") + lSt.Render(label)
		plain := keyCap + " " + label
		return forgeActionPill{ID: id, Label: plain, Rendered: r, Width: ansi.StringWidth(plain)}
	}

	var pills []forgeActionPill
	switch ch.Status {
	case brain.ForgeStatusForging:
		pills = append(pills,
			makePill("steer", "s", "Steer", theme.ForgeBandBadgeInfo),
			makePill("steer_now", "S", "Steer now", theme.ForgeBandBadgeWarn),
			makePill("freeze", "z", "Freeze", theme.ForgeBandBadgeIce),
			makePill("fork", "f", "Fork", theme.ForgeBandBadgeInfo),
			makePill("cancel", "x", "Cancel", theme.ForgeBandBadgeErr),
			makePill("clone", "c", "Clone", theme.ForgeBandMeta),
		)
		return pills
	case brain.ForgeStatusFrozen:
		pills = append(pills,
			makePill("resume", "z", "Resume", theme.ForgeBandBadgeIce),
			makePill("fork", "f", "Fork", theme.ForgeBandBadgeInfo),
			makePill("export", "e", "Export", theme.ForgeBandBadgeInfo),
			makePill("clone", "c", "Clone", theme.ForgeBandMeta),
			makePill("abandon", "a", "Abandon", theme.ForgeBandBadgeErr),
		)
		if strings.TrimSpace(ch.DiffAST) != "" || strings.TrimSpace(ch.DiffText) != "" {
			lbl := pick(showRawDiff || strings.TrimSpace(ch.DiffAST) == "", "AST", "Raw")
			pills = append(pills, makePill("toggle_diff", "v", lbl, theme.ForgeBandMeta))
		}
		return pills
	}

	if ch.Status == brain.ForgeStatusReady || ch.Status == brain.ForgeStatusGate {
		pills = append(pills, makePill("land", "l", "Land", theme.ForgeBandBadgeOK))
	}
	if ch.Status == brain.ForgeStatusLanded && strings.TrimSpace(ch.PreLandOpID) != "" {
		pills = append(pills, makePill("undo", "u", "Undo", theme.ForgeBandBadgeWarn))
	}
	if ch.Status == brain.ForgeStatusConflict || ch.Status == brain.ForgeStatusGate {
		pills = append(pills, makePill("resolve", "r", "Resolve", theme.ForgeBandBadgeInfo))
	}
	pills = append(pills, makePill("fork", "f", "Fork", theme.ForgeBandBadgeInfo))
	if ch.Status == brain.ForgeStatusReady || ch.Status == brain.ForgeStatusGate {
		pills = append(pills, makePill("freeze", "z", "Freeze", theme.ForgeBandBadgeIce))
	}
	pills = append(pills,
		makePill("export", "e", "Export", theme.ForgeBandBadgeInfo),
		makePill("clone", "c", "Clone", theme.ForgeBandMeta),
	)
	if strings.TrimSpace(ch.DiffAST) != "" || strings.TrimSpace(ch.DiffText) != "" {
		lbl := pick(showRawDiff || strings.TrimSpace(ch.DiffAST) == "", "AST", "Raw")
		pills = append(pills, makePill("toggle_diff", "v", lbl, theme.ForgeBandMeta))
	}
	if ch.Status != brain.ForgeStatusLanded && ch.Status != brain.ForgeStatusAbandoned {
		pills = append(pills, makePill("abandon", "a", "Abandon", theme.ForgeBandBadgeErr))
	}
	return pills
}

func layoutForgeActionPills(theme Theme, pills []forgeActionPill, startRow, xOffset, maxWidth int) (lines []string, laidOut []forgeActionPill) {
	if len(pills) == 0 {
		return nil, nil
	}
	sep := theme.ForgeBand.Render("  ")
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
			lines = append(lines, strings.Join(curParts, sep))
			curParts = nil
			curX = 0
			row++
		}
		if curX > 0 {
			curX += 2
		}
		p.Row = row
		p.X1 = xOffset + curX
		p.X2 = xOffset + curX + p.Width
		laidOut[i] = p
		curParts = append(curParts, p.Rendered)
		curX += p.Width
	}
	if len(curParts) > 0 {
		lines = append(lines, strings.Join(curParts, sep))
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
	return theme.ForgeBandBadgeIce.Render(strings.Join(parts, "  "))
}

func (m Model) forgeEffectiveHover() string {
	if strings.HasPrefix(m.hoveredTarget, "forge:") {
		return m.hoveredTarget
	}
	return m.forgeHoverTarget
}

// RenderForgeView renders the Platinum Living Change Graph and Contextual Basalt Inspector.
func RenderForgeView(theme Theme, m *Model, width, height int) (string, forgeDetailMeta) {
	kb := m.keys.Merge()
	availH := max(6, height)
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
		return padCenteredContent(emptyLines, availH), forgeDetailMeta{actionRowY: -1, previewRowY: -1, xrayRowY: -1}
	}

	m.forgeIdx = clampSlashIdx(m.forgeIdx, len(m.forgeChanges))
	g := computeForgeGeo(len(m.forgeChanges), m.forgeIdx, 0, width, height, false)
	hovered := m.forgeEffectiveHover()
	leftLines := renderForgeGraphLines(theme, m.forgeChanges, m.forgeIdx, m.animFrame, g, hovered, m.now())
	rightLines, meta := renderForgeInspectorLines(theme, m, m.forgeChanges[m.forgeIdx], g.detailW, g.detailH, hovered)

	if g.split {
		leftLines = padLinesTo(leftLines, g.detailH, "")
		rightLines = padLinesTo(rightLines, g.detailH, "")
		if len(leftLines) > g.detailH {
			leftLines = leftLines[:g.detailH]
		}
		if len(rightLines) > g.detailH {
			rightLines = rightLines[:g.detailH]
		}
		div := " " + theme.Divider.Render("│") + " "
		return joinForgePanes(leftLines, rightLines, g.listW, g.detailW, div), meta
	}

	clampedLeft := make([]string, len(leftLines))
	for i, ln := range leftLines {
		clampedLeft[i] = clampPaneLine(ln, g.listW)
	}
	clampedRight := make([]string, len(rightLines))
	for i, ln := range rightLines {
		clampedRight[i] = clampPaneLine(ln, g.detailW)
	}
	all := append(append(clampedLeft, theme.Rule(max(20, width-2))), clampedRight...)
	return strings.Join(all, "\n"), meta
}

func renderForgeGraphLines(theme Theme, changes []brain.ForgeChange, selectedIdx, frame int, g forgePaneGeo, hoveredTarget string, now time.Time) []string {
	forks := forgeForkFlags(changes)
	rows := make([]string, 0, g.vis*g.rowH)
	total := len(changes)
	for i := g.start; i < g.end; i++ {
		ch := changes[i]
		sel := i == selectedIdx
		hov := hoveredTarget == fmt.Sprintf("forge:change:%d", i)
		isLast := i == total-1
		isFork := forks[i]

		edge := forgeStatusEdge(theme, ch.Status, frame)
		if hov && !sel {
			edge = theme.HoverBold.Render("▌")
		}
		titleSt := theme.TextStyle
		if sel {
			titleSt = pick(hov, theme.HoverBold, theme.AsstLabel)
		} else if hov {
			titleSt = theme.HoverBold
		}
		branchGlyph := pick(total == 1, "│", pick(isLast, "╰", "├"))
		tree := theme.Divider.Render(branchGlyph)
		if isFork {
			forkGlyph := pick(hov, theme.HoverBold.Render("◇"), theme.BadgeInfo.Render("◇"))
			tree += forkGlyph + " "
		} else {
			tree += " "
		}
		glyph, _ := forgeStatusStyle(theme, ch.Status, frame)
		spaceTag := defaultIfEmpty(strings.TrimSpace(ch.SpaceID), "space")
		titleText := forgeDisplayTitle(ch)
		statsPlain, statsStyled := forgeDiffStats(theme, ch)
		badgePlain, badgeStyled := forgeBehaviorBadge(theme, ch)
		ageText := formatForgeAge(ch, now)

		if g.rowH == 2 {
			prefix := edge + " " + tree + glyph + " "
			availTitle := max(6, g.listW-ansi.StringWidth(prefix))
			line1 := prefix + titleSt.Render(clampPlainText(titleText, availTitle))

			contGlyph := pick(isLast && total > 1, " ", "│")
			spaceRender := pick(hov, theme.HoverStyle, pick(sel, theme.BadgeInfo, theme.MetaText)).Render(spaceTag)
			frozenSub := ""
			if ch.Status == brain.ForgeStatusFrozen {
				frozenSub = theme.HoverStyle.Render(pick(sel, "paused 0 MB RAM", "frozen"))
			}
			ageRender := pick(ageText != "", theme.MetaText.Render(ageText), "")
			subParts := appendNonEmpty(nil, spaceRender, statsStyled, frozenSub, badgeStyled, ageRender)
			line2 := edge + " " + theme.Divider.Render(contGlyph) + " " + strings.Join(subParts, "  ")
			rows = append(rows, clampPaneLine(line1, g.listW), clampPaneLine(line2, g.listW))
		} else {
			frozenPlain, frozenStyled := "", ""
			if ch.Status == brain.ForgeStatusFrozen {
				frozenPlain = pick(sel, "paused 0 MB RAM", "frozen")
				frozenStyled = theme.HoverStyle.Render(frozenPlain)
			}
			ageStyled := pick(ageText != "", theme.MetaText.Render(ageText), "")
			suffixPlain := strings.Join(appendNonEmpty(nil, frozenPlain, statsPlain, badgePlain, ageText), "  ")
			suffixStyled := strings.Join(appendNonEmpty(nil, frozenStyled, statsStyled, badgeStyled, ageStyled), "  ")
			spaceRender := pick(hov, theme.HoverStyle, theme.MetaText).Render(spaceTag)
			prefix := edge + " " + tree + glyph + " " + spaceRender + " "
			usedW := ansi.StringWidth(prefix) + ansi.StringWidth(suffixPlain) + pick(suffixPlain != "", 2, 0)
			line := prefix + titleSt.Render(clampPlainText(titleText, max(6, g.listW-usedW)))
			if suffixStyled != "" {
				line += "  " + suffixStyled
			}
			rows = append(rows, clampPaneLine(line, g.listW))
		}
	}
	return rows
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

func renderBasaltBandRow(theme Theme, content string, width int) string {
	innerW := max(1, width-2)
	clamped := clampPaneLine(content, innerW)
	padRight := max(0, innerW-ansi.StringWidth(clamped))
	return theme.ForgeBand.Render(" ") + clamped + theme.ForgeBand.Render(strings.Repeat(" ", padRight+1))
}

func renderForgeInspectorTabs(theme Theme, active forgeInspectorTab, hoveredTarget string) (rendered string, hits []forgeTabHit) {
	specs := []struct {
		id    string
		tab   forgeInspectorTab
		label string
		hovID string
	}{
		{"diff", forgeTabDiff, "Diff", "forge:tab:diff"},
		{"steps", forgeTabSteps, "Steps", "forge:tab:steps"},
		{"xray", forgeTabXRay, "X-Ray", "forge:act:xray"},
	}
	sep := theme.ForgeBand.Render("  ")
	var parts []string
	cx := 0
	for i, sp := range specs {
		hov := hoveredTarget == sp.hovID || (sp.id == "xray" && hoveredTarget == "forge:tab:xray")
		var st lipgloss.Style
		switch {
		case active == sp.tab && hov:
			st = theme.ForgeBandHoverUL
		case active == sp.tab:
			st = theme.ForgeBandTabActive
		case hov:
			st = theme.ForgeBandHover
		default:
			st = theme.ForgeBandTabIdle
		}
		r := st.Render(sp.label)
		w := ansi.StringWidth(sp.label)
		hits = append(hits, forgeTabHit{ID: sp.id, X1: cx, X2: cx + w})
		parts = append(parts, r)
		cx += w
		if i < len(specs)-1 {
			cx += 2
		}
	}
	return strings.Join(parts, sep), hits
}

func renderForgeXRayLines(theme Theme, events []brain.ForgeXRayEvent, loading bool, frame, width int) []string {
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
	lines := []string{clampPaneLine(strings.Join(hdrParts, "  "), width)}
	if loading && len(events) == 0 {
		lines = append(lines, "", clampPaneLine(theme.BadgeInfo.Render(ChevronPulse(frame)+" Loading kernel X-Ray telemetry"), width))
		return lines
	}
	if len(events) == 0 {
		lines = append(lines, "", clampPaneLine(theme.MetaText.Render("No kernel X-Ray events recorded for this change"), width))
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
		bin := sanitizeForgeDisplayText(ev.Binary)
		target := sanitizeForgeDisplayText(ev.Target)
		detail := sanitizeForgeDisplayText(ev.Detail)

		parts := appendNonEmpty(nil,
			ts,
			kindStyled,
			srcStyled,
			pick(bin != "", binStyle.Render(bin), ""),
			pick(target != "", targetStyle.Render(target), ""),
		)
		lines = append(lines, clampPaneLine(strings.Join(parts, "  "), width))
		if detail != "" {
			lines = append(lines, clampPaneLine("          "+detailStyle.Render(detail), width))
		}
	}
	return lines
}

func renderForgeTraceLines(theme Theme, spans []brain.TraceSpan, loading bool, frame, width int) []string {
	hdr := theme.ToolHeader.Render("Distributed Trace")
	if len(spans) > 0 {
		hdr += "  " + theme.MetaText.Render(pluralize(len(spans), "span", "spans"))
	}
	lines := []string{clampPaneLine(hdr, width)}
	if loading && len(spans) == 0 {
		lines = append(lines, clampPaneLine("  "+theme.BadgeInfo.Render(ChevronPulse(frame)+" Loading trace waterfall"), width))
		return lines
	}
	if len(spans) == 0 {
		lines = append(lines, clampPaneLine("  "+theme.MetaText.Render("No distributed trace spans recorded for this run"), width))
		return lines
	}
	var maxDur int64 = 1
	for _, sp := range spans {
		if sp.DurationMs > maxDur {
			maxDur = sp.DurationMs
		}
	}
	const barW = 10
	for _, sp := range spans {
		dur := max(int64(0), sp.DurationMs)
		filled := max(1, min(barW, int((dur*barW+maxDur-1)/maxDur)))
		if dur == 0 {
			filled = 1
		}
		stRaw := strings.ToLower(strings.TrimSpace(sp.Status))
		var statusStyled, barStyled string
		switch stRaw {
		case "error", "err", "failed":
			statusStyled = theme.BadgeErr.Render("ERR ")
			barStyled = theme.BadgeErr.Render(strings.Repeat("━", filled))
		case "running", "in_progress":
			statusStyled = theme.BadgeInfo.Render("RUN ")
			barStyled = theme.BadgeInfo.Render(strings.Repeat("━", filled))
		default:
			statusStyled = theme.BadgeOK.Render("OK  ")
			barStyled = theme.BadgeOK.Render(strings.Repeat("━", filled))
		}
		if filled < barW {
			barStyled += theme.Divider.Render(strings.Repeat("┄", barW-filled))
		}
		durStr := fmt.Sprintf("%6s", formatHumanDuration(dur))
		svc := defaultIfEmpty(strings.TrimSpace(sp.Service), "pantheon")
		op := defaultIfEmpty(sanitizeForgeDisplayText(sp.Op), "span")
		indent := pick(strings.TrimSpace(sp.ParentSpanID) != "", "  ", "")
		row := fmt.Sprintf("  %s %s %s  %s  %s%s",
			statusStyled,
			barStyled,
			theme.MetaText.Render(durStr),
			theme.CodeText.Render(clampPlainText(svc, 14)),
			indent,
			theme.AsstLabel.Render(clampPlainText(op, max(12, width-42))),
		)
		lines = append(lines, clampPaneLine(row, width))
	}
	return lines
}

var hunkHeaderRe = regexp.MustCompile(`^@@\s*-(\d+)(?:,\d+)?\s+\+(\d+)(?:,\d+)?\s*@@`)

// renderRichForgeDiff renders diffs with per-file headers, dim line-number gutter,
// emerald added lines, crimson removed lines, and cyan hunk headers.
func renderRichForgeDiff(theme Theme, diffText string, width int) []string {
	rawLines := strings.Split(strings.TrimRight(strings.ReplaceAll(diffText, "\r\n", "\n"), "\n"), "\n")
	if len(rawLines) == 0 || (len(rawLines) == 1 && strings.TrimSpace(rawLines[0]) == "") {
		return nil
	}

	type diffFileBlock struct {
		name  string
		adds  int
		dels  int
		lines []string
	}
	var blocks []diffFileBlock
	cur := diffFileBlock{}
	flush := func() {
		if cur.name != "" || len(cur.lines) > 0 {
			blocks = append(blocks, cur)
			cur = diffFileBlock{}
		}
	}

	for _, ln := range rawLines {
		switch {
		case strings.HasPrefix(ln, "diff --git "):
			flush()
			fields := strings.Fields(ln)
			if len(fields) >= 4 {
				cur.name = strings.TrimPrefix(fields[3], "b/")
			} else if len(fields) >= 3 {
				cur.name = strings.TrimPrefix(fields[2], "a/")
			}
		case strings.HasPrefix(ln, "--- "):
			if cur.name == "" && len(cur.lines) > 0 {
				flush()
			}
		case strings.HasPrefix(ln, "+++ "):
			p := strings.TrimSpace(strings.TrimPrefix(ln, "+++ "))
			p = strings.TrimPrefix(p, "b/")
			if p != "" && p != "/dev/null" {
				cur.name = p
			}
		case strings.HasPrefix(ln, "index ") || strings.HasPrefix(ln, "new file mode") || strings.HasPrefix(ln, "deleted file mode"):
			continue
		default:
			if strings.HasPrefix(ln, "+") && !strings.HasPrefix(ln, "+++") {
				cur.adds++
			} else if strings.HasPrefix(ln, "-") && !strings.HasPrefix(ln, "---") {
				cur.dels++
			}
			cur.lines = append(cur.lines, ln)
		}
	}
	flush()

	var out []string
	for bi, blk := range blocks {
		if bi > 0 {
			out = append(out, "")
		}
		if blk.name != "" {
			stats := theme.DiffAdd.Render(fmt.Sprintf("+%d", blk.adds)) + " " + theme.DiffDel.Render(fmt.Sprintf("-%d", blk.dels))
			hdr := theme.Divider.Render("──") + " " + theme.DiffFileHeader.Render(blk.name) + "  " + stats + " " + theme.Divider.Render("──")
			out = append(out, clampPaneLine(hdr, width))
		}
		oldNum, newNum := 1, 1
		hasLineNums := blk.name != ""
		for _, ln := range blk.lines {
			if m := hunkHeaderRe.FindStringSubmatch(ln); len(m) == 3 {
				if v, err := strconv.Atoi(m[1]); err == nil {
					oldNum = v
				}
				if v, err := strconv.Atoi(m[2]); err == nil {
					newNum = v
				}
				hasLineNums = true
				out = append(out, clampPaneLine(theme.DiffGutter.Render("     │ ")+theme.DiffHunk.Render(ln), width))
				continue
			}
			if strings.HasPrefix(ln, "@@") {
				out = append(out, clampPaneLine(theme.DiffHunk.Render(ln), width))
				continue
			}
			switch {
			case strings.HasPrefix(ln, "+"):
				gutter := pick(hasLineNums, fmt.Sprintf("%4d │ ", newNum), "     │ ")
				newNum++
				codeW := max(8, width-ansi.StringWidth(gutter))
				codeText := clampPaneLine(ln, codeW)
				out = append(out, clampPaneLine(theme.DiffGutter.Render(gutter)+theme.DiffAddTint.Render(codeText), width))
			case strings.HasPrefix(ln, "-"):
				gutter := pick(hasLineNums, fmt.Sprintf("%4d │ ", oldNum), "     │ ")
				oldNum++
				codeW := max(8, width-ansi.StringWidth(gutter))
				codeText := clampPaneLine(ln, codeW)
				out = append(out, clampPaneLine(theme.DiffGutter.Render(gutter)+theme.DiffDelTint.Render(codeText), width))
			default:
				gutter := pick(hasLineNums, fmt.Sprintf("%4d │ ", newNum), "     │ ")
				oldNum++
				newNum++
				out = append(out, clampPaneLine(theme.DiffGutter.Render(gutter)+theme.TextStyle.Render(ln), width))
			}
		}
	}
	return out
}

func renderForgeInspectorPane(theme Theme, m *Model, ch brain.ForgeChange, width, height int, hoveredTarget string) (string, forgeDetailMeta) {
	lines, meta := renderForgeInspectorLines(theme, m, ch, width, height, hoveredTarget)
	return strings.Join(lines, "\n"), meta
}

func renderForgeInspectorLines(theme Theme, m *Model, ch brain.ForgeChange, width, height int, hoveredTarget string) ([]string, forgeDetailMeta) {
	meta := forgeDetailMeta{actionRowY: -1, previewRowY: -1, xrayRowY: -1}
	activeTab := m.effectiveForgeTab(ch)
	innerW := max(16, width-2)

	// Row 1: Space tag + clean title + status pill + right-aligned view tabs (Diff  Steps  X-Ray).
	spaceLabel := defaultIfEmpty(strings.TrimSpace(ch.SpaceID), "space")
	statusPill := forgeBandStatusPill(theme, ch.Status, m.animFrame)
	tabsRendered, tabHits := renderForgeInspectorTabs(theme, activeTab, hoveredTarget)
	tabsW := ansi.StringWidth(tabsRendered)

	spacePart := theme.ForgeBandBadgeInfo.Render(spaceLabel)
	fixedLeftW := ansi.StringWidth(spaceLabel) + 2 + ansi.StringWidth(statusPill) + 2
	titleText := forgeDisplayTitle(ch)

	var headerLines []string
	var row1Content string
	if fixedLeftW+6+2+tabsW <= innerW {
		titleAvail := max(6, innerW-fixedLeftW-2-tabsW)
		leftPart := spacePart + theme.ForgeBand.Render("  ") +
			theme.ForgeBandTitle.Render(clampPlainText(titleText, titleAvail)) +
			theme.ForgeBand.Render("  ") + statusPill
		gap := max(2, innerW-ansi.StringWidth(leftPart)-tabsW)
		tabStartX := 1 + ansi.StringWidth(leftPart) + gap
		for i := range tabHits {
			tabHits[i].Row = 0
			tabHits[i].X1 += tabStartX
			tabHits[i].X2 += tabStartX
		}
		row1Content = leftPart + theme.ForgeBand.Render(strings.Repeat(" ", gap)) + tabsRendered
		headerLines = append(headerLines, renderBasaltBandRow(theme, row1Content, width))
	} else {
		titleAvail := max(6, innerW-fixedLeftW)
		leftPart := spacePart + theme.ForgeBand.Render("  ") +
			theme.ForgeBandTitle.Render(clampPlainText(titleText, titleAvail)) +
			theme.ForgeBand.Render("  ") + statusPill
		headerLines = append(headerLines, renderBasaltBandRow(theme, leftPart, width))
		for i := range tabHits {
			tabHits[i].Row = len(headerLines)
			tabHits[i].X1 += 1
			tabHits[i].X2 += 1
		}
		headerLines = append(headerLines, renderBasaltBandRow(theme, tabsRendered, width))
	}
	meta.tabs = tabHits
	for _, th := range tabHits {
		if th.ID == "xray" {
			meta.xrayRowY, meta.xrayX1, meta.xrayX2 = th.Row, th.X1, th.X2
		}
	}

	// Row 2: Compact 1-line summary + quiet metrics (+A -R, files, symbols, model, age).
	var metricParts []string
	if stats := forgeBandDiffStats(theme, ch); stats != "" {
		metricParts = append(metricParts, stats)
	}
	if fc := forgeFileCount(ch); fc > 0 {
		metricParts = append(metricParts, theme.ForgeBandMeta.Render(pluralize(fc, "file", "files")))
	}
	if m.forgeSymbolsCount != nil && m.forgeSymbolsCount[ch.ID] > 0 {
		metricParts = append(metricParts, theme.ForgeBandMeta.Render(pluralize(m.forgeSymbolsCount[ch.ID], "symbol", "symbols")))
	}
	if mdl := m.forgeChangeModelSlug(ch); mdl != "" {
		metricParts = append(metricParts, theme.ForgeBandMeta.Render(mdl))
	}
	if age := formatForgeAge(ch, m.now()); age != "" {
		metricParts = append(metricParts, theme.ForgeBandMeta.Render(age))
	}
	bandSep := theme.ForgeBand.Render("  ")
	metricsStr := strings.Join(metricParts, bandSep)
	summaryClean := sanitizeForgeDisplayText(sanitizeHumanText(ch.Summary))
	if summaryClean != "" && metricsStr != "" {
		metricsW := ansi.StringWidth(metricsStr)
		if sumAvail := innerW - metricsW - 3; sumAvail >= 12 {
			sumStyled := theme.ForgeBandMeta.Render(clampPlainText(summaryClean, sumAvail))
			gap := max(2, innerW-ansi.StringWidth(sumStyled)-metricsW)
			headerLines = append(headerLines, renderBasaltBandRow(theme, sumStyled+theme.ForgeBand.Render(strings.Repeat(" ", gap))+metricsStr, width))
		} else {
			headerLines = append(headerLines, renderBasaltBandRow(theme, metricsStr, width))
		}
	} else if summaryClean != "" {
		headerLines = append(headerLines, renderBasaltBandRow(theme, theme.ForgeBandMeta.Render(clampPlainText(summaryClean, innerW)), width))
	} else if metricsStr != "" {
		headerLines = append(headerLines, renderBasaltBandRow(theme, metricsStr, width))
	}

	if ch.Status == brain.ForgeStatusFrozen {
		pausedLine := theme.ForgeBandBadgeIce.Render("⏸ paused 0 MB RAM")
		if cp := m.latestForgeCheckpointFor(ch.ID); cp != nil {
			cpPill := renderForgeCheckpointSummary(theme, *cp)
			if ansi.StringWidth(pausedLine)+3+ansi.StringWidth(cpPill) <= innerW {
				headerLines = append(headerLines, renderBasaltBandRow(theme, pausedLine+theme.ForgeBand.Render("   ")+cpPill, width))
			} else {
				headerLines = append(headerLines, renderBasaltBandRow(theme, pausedLine, width), renderBasaltBandRow(theme, cpPill, width))
			}
		} else {
			headerLines = append(headerLines, renderBasaltBandRow(theme, pausedLine, width))
		}
	}

	// Row 3: Interactive inline prompt OR uniform bracket-free action strip on Basalt band.
	switch {
	case m.forgeExportMode:
		what := forgeExportScopeLabel(ch)
		promptLine := theme.ForgeBandBadgeInfo.Render("Export "+what+" › ") +
			theme.ForgeBandTitle.Render(m.forgeExportInput) + renderGhostCaret(theme)
		hintLine := theme.ForgeBandKeyCap.Render("Enter") + theme.ForgeBand.Render(" ") + theme.ForgeBandMeta.Render("export") +
			theme.ForgeBand.Render("   ") + theme.ForgeBandKeyCap.Render("Esc") + theme.ForgeBand.Render(" ") + theme.ForgeBandMeta.Render("cancel")
		headerLines = append(headerLines, renderBasaltBandRow(theme, promptLine, width), renderBasaltBandRow(theme, hintLine, width))
	case m.forgeSteerMode:
		prompt := pick(m.forgeSteerImmediate, "Steer now › ", "Steer › ")
		hint := pick(m.forgeSteerImmediate, "Interrupt and steer now (Enter send, Esc cancel)", "Queue guidance for next step (Enter send, Esc cancel)")
		steerLine := theme.ForgeBandBadgeInfo.Render(prompt) + theme.ForgeBandTitle.Render(m.forgeSteerInput) + renderGhostCaret(theme) +
			pick(m.forgeSteerInput == "", theme.ForgeBandMeta.Render(hint), "")
		headerLines = append(headerLines, renderBasaltBandRow(theme, steerLine, width))
	case m.forgeForkMode:
		forkPrompt := theme.ForgeBandBadgeIce.Render(fmt.Sprintf("Fork at step %d", m.forgeForkStepNum)) + theme.ForgeBand.Render("  ") +
			theme.ForgeBandMeta.Render("model (optional): ") + theme.ForgeBandTitle.Render(m.forgeForkInput) + renderGhostCaret(theme)
		forkHint := theme.ForgeBandMeta.Render("Type model or model | note  Up/Down step  Enter fork  Esc cancel")
		headerLines = append(headerLines, renderBasaltBandRow(theme, forkPrompt, width), renderBasaltBandRow(theme, forkHint, width))
	case m.forgeCancelConfirm:
		confirmLine := theme.ForgeBandBadgeErr.Render("Cancel active forging run?") + theme.ForgeBand.Render("   ") +
			theme.ForgeBandKeyCap.Render("y") + theme.ForgeBand.Render(" ") + theme.ForgeBandBadgeErr.Render("Confirm") + theme.ForgeBand.Render("   ") +
			theme.ForgeBandKeyCap.Render("Esc") + theme.ForgeBand.Render(" ") + theme.ForgeBandMeta.Render("Keep forging")
		headerLines = append(headerLines, renderBasaltBandRow(theme, confirmLine, width))
	default:
		pills := buildForgeActionPills(theme, ch, m.forgeShowRawDiff, hoveredTarget)
		meta.actionRowY = len(headerLines)
		pillLines, laidOut := layoutForgeActionPills(theme, pills, meta.actionRowY, 1, innerW)
		meta.pills = laidOut
		for _, pl := range pillLines {
			headerLines = append(headerLines, renderBasaltBandRow(theme, pl, width))
		}
	}
	headerLines = append(headerLines, "")

	// Body lines driven by active inspector tab (Diff, Steps, or X-Ray).
	var bodyLines []string
	switch activeTab {
	case forgeTabXRay:
		events := m.forgeXRayEvents
		if m.forgeXRayChangeID != "" && m.forgeXRayChangeID != ch.ID {
			events = nil
		}
		bodyLines = append(bodyLines, renderForgeXRayLines(theme, events, m.forgeXRayLoading, m.animFrame, width)...)
		if strings.TrimSpace(ch.RunID) != "" || len(m.forgeTraceSpans) > 0 {
			spans := m.forgeTraceSpans
			if m.forgeTraceRunID != "" && m.forgeTraceRunID != ch.RunID {
				spans = nil
			}
			bodyLines = append(bodyLines, "")
			bodyLines = append(bodyLines, renderForgeTraceLines(theme, spans, m.forgeTraceLoading, m.animFrame, width)...)
		}
	case forgeTabSteps:
		steps := m.forgeRunSteps
		steers := m.forgeRunSteers
		if ch.RunID != "" && m.forgeRunStepsID != ch.RunID {
			steps, steers = nil, nil
		}
		bodyLines = append(bodyLines, renderRunStepLines(theme, steps, steers, ch.Status == brain.ForgeStatusForging, m.animFrame, max(16, width-1), m.now())...)
	default:
		if ch.HasConflict || ch.Status == brain.ForgeStatusConflict {
			bodyLines = append(bodyLines, clampPaneLine(theme.BadgeErr.Render("⊘ Conflict detected   press r to resolve"), width), "")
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
			bodyLines = append(bodyLines, clampPaneLine(theme.ToolHeader.Render(diffTitle)+toggleHint, width))
			bodyLines = append(bodyLines, renderRichForgeDiff(theme, diffSource, width)...)
		} else {
			bodyLines = append(bodyLines, clampPaneLine(theme.MetaText.Render("No diff recorded for this change"), width))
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
		visibleBody = append(slices.Clone(visibleBody[:len(visibleBody)-1]), clampPaneLine(theme.MetaText.Render("  ↓ more (PgDn / wheel)"), width))
	}
	all := append(headerLines, visibleBody...)
	all = padLinesTo(all, height, "")
	if len(all) > height {
		all = all[:height]
	}
	return all, meta
}

func (m Model) forgeTargetAt(x, y, topY, w, h int) (kind string, idx int, actionID, previewURL string, g forgePaneGeo) {
	if len(m.forgeChanges) == 0 {
		return "", -1, "", "", forgePaneGeo{}
	}
	bodyH := max(1, h-topY-lipgloss.Height(m.renderPiFooter(w)))
	g = computeForgeGeo(len(m.forgeChanges), m.forgeIdx, topY, w, bodyH, false)
	listEndY := g.listStartY + g.vis*g.rowH
	if x < g.clickListW && y >= g.listStartY && y < listEndY {
		row := (y - g.listStartY) / g.rowH
		if i := g.start + row; i >= 0 && i < len(m.forgeChanges) {
			return "change", i, "", "", g
		}
	}
	if x >= g.detailX && y >= g.detailStartY {
		ch := m.forgeChanges[clampSlashIdx(m.forgeIdx, len(m.forgeChanges))]
		_, meta := renderForgeInspectorLines(m.theme, &m, ch, g.detailW, g.detailH, "")
		for _, th := range meta.tabs {
			if y == g.detailStartY+th.Row && x >= g.detailX+th.X1 && x < g.detailX+th.X2 {
				return "tab", -1, th.ID, "", g
			}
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
	case "tab":
		if actionID == "xray" {
			return "forge:act:xray"
		}
		return "forge:tab:" + actionID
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
		if !m.forgeXRayMode {
			m.forgeTab = forgeTabAuto
		}
		m.clearForgeInlineModes()
		return m, m.maybePrefetchForgeDetails()
	case "tab":
		m.haptics.TriggerClick()
		switch actionID {
		case "diff":
			return m.switchForgeInspectorTab(forgeTabDiff)
		case "steps":
			return m.switchForgeInspectorTab(forgeTabSteps)
		case "xray":
			return m.triggerForgeAction("xray")
		}
	case "action":
		m.haptics.TriggerClick()
		return m.triggerForgeAction(actionID)
	case "preview":
		m.haptics.TriggerClick()
		if previewURL != "" {
			return m, func() tea.Msg { return linkOpenedMsg{clampPlainText(previewURL, 40), openLocalTargetFn(previewURL)} }
		}
		return m, nil
	}
	if x >= g.detailX && y >= g.detailStartY {
		m.startDragSelection("forge", max(0, y-topY), x)
	}
	return m, nil
}

func (m *Model) clearForgeInlineModes() {
	m.forgeSteerMode, m.forgeSteerImmediate, m.forgeSteerInput = false, false, ""
	m.forgeCancelConfirm = false
	m.forgeForkMode, m.forgeForkInput = false, ""
	m.forgeExportMode, m.forgeExportInput = false, ""
}

func (m Model) switchForgeInspectorTab(tab forgeInspectorTab) (tea.Model, tea.Cmd) {
	sel := m.selectedForgeChange()
	m.forgeTab = tab
	m.forgeXRayMode = tab == forgeTabXRay
	m.forgeScroll = 0
	if sel == nil {
		return m, nil
	}
	switch tab {
	case forgeTabDiff:
		return m, m.setNotice("Showing Diff", 2*time.Second)
	case forgeTabSteps:
		var cmds []tea.Cmd
		if strings.TrimSpace(sel.RunID) != "" {
			cmds = append(cmds, m.cmdFetchForgeRunSteps(sel.RunID))
		}
		cmds = append(cmds, m.setNotice("Showing Steps", 2*time.Second))
		return m, batchNonNil(cmds...)
	case forgeTabXRay:
		var cmds []tea.Cmd
		if m.client != nil {
			if m.forgeXRayChangeID != sel.ID {
				m.forgeXRayEvents = nil
				m.forgeXRayChangeID = sel.ID
			}
			m.forgeXRayLoading = true
			cmds = append(cmds, m.cmdFetchForgeXRay(sel.ID))
			if runID := strings.TrimSpace(sel.RunID); runID != "" {
				if m.forgeTraceRunID != runID {
					m.forgeTraceSpans = nil
					m.forgeTraceRunID = runID
				}
				m.forgeTraceLoading = true
				cmds = append(cmds, m.cmdFetchForgeTrace(runID))
			}
			cmds = append(cmds, m.ensureAnimTick())
		}
		cmds = append(cmds, m.setNotice("Showing X-Ray", 2*time.Second))
		return m, batchNonNil(cmds...)
	}
	return m, nil
}

func (m Model) handleForgeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if m.forgeExportMode {
		switch msg.Type {
		case tea.KeyEsc:
			m.forgeExportMode, m.forgeExportInput = false, ""
			return m, m.setNotice("Export cancelled", 2*time.Second)
		case tea.KeyEnter:
			dest := strings.TrimSpace(m.forgeExportInput)
			m.forgeExportMode, m.forgeExportInput = false, ""
			if sel := m.selectedForgeChange(); sel != nil && dest != "" {
				chCopy := *sel
				if len(sel.Files) > 0 {
					chCopy.Files = maps.Clone(sel.Files)
				}
				m.forgeActionPending = "Exporting files"
				return m, batchNonNil(func() tea.Msg {
					n, resolved, patchName, err := exportForgeChangeToDir(dest, chCopy)
					return forgeExportDoneMsg{dir: resolved, count: n, patchName: patchName, err: err}
				}, m.ensureAnimTick())
			}
		default:
			editLineInput(&m.forgeExportInput, msg)
		}
		return m, nil
	}
	if m.forgeSteerMode {
		switch msg.Type {
		case tea.KeyEsc:
			m.forgeSteerMode, m.forgeSteerImmediate, m.forgeSteerInput = false, false, ""
		case tea.KeyEnter:
			note := strings.TrimSpace(m.forgeSteerInput)
			immediate := m.forgeSteerImmediate
			m.forgeSteerMode, m.forgeSteerImmediate, m.forgeSteerInput = false, false, ""
			if note != "" {
				if sel := m.selectedForgeChange(); sel != nil && sel.RunID != "" {
					m.forgeActionPending = pick(immediate, "Sending immediate steer", "Sending steering guidance")
					return m, batchNonNil(m.cmdForgeSteerRun(sel.RunID, note, immediate), m.ensureAnimTick())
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
					return m, m.setNotice("Offline: cannot fork change", 3*time.Second)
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
				return m, batchNonNil(m.cmdForgeCancelRun(sel.RunID), m.ensureAnimTick())
			}
		case "n", "N", "esc":
			m.forgeCancelConfirm = false
		}
		return m, nil
	}

	if dir := listNavDir(key); dir != 0 {
		if m.stepListCursor(&m.forgeIdx, dir, len(m.forgeChanges)) {
			m.forgeScroll = 0
			if !m.forgeXRayMode {
				m.forgeTab = forgeTabAuto
			}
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
	case "1", "d":
		return m.switchForgeInspectorTab(forgeTabDiff)
	case "2", "t":
		return m.switchForgeInspectorTab(forgeTabSteps)
	case "3":
		return m.switchForgeInspectorTab(forgeTabXRay)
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
		return m, batchNonNil(m.cmdFetchForgeChanges(), m.setNotice("Refreshing Forge", 2*time.Second))
	case "e":
		return m.triggerForgeAction("export")
	case "c":
		return m.triggerForgeAction("clone")
	case "v":
		return m.triggerForgeAction("toggle_diff")
	case "s":
		return m.triggerForgeAction("steer")
	case "S":
		return m.triggerForgeAction("steer_now")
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
		m.forgeTab = forgeTabDiff
		m.forgeShowRawDiff = !m.forgeShowRawDiff
		m.forgeScroll = 0
		return m, m.setNotice(pick(m.forgeShowRawDiff, "Showing Raw diff", "Showing AST diff"), 2500*time.Millisecond)
	case "xray":
		if m.effectiveForgeTab(*sel) == forgeTabXRay {
			m.forgeXRayMode = false
			m.forgeTab = forgeTabAuto
			m.forgeScroll = 0
			return m, m.setNotice(pick(sel.Status == brain.ForgeStatusForging, "Showing Steps", "Showing Diff"), 2*time.Second)
		}
		return m.switchForgeInspectorTab(forgeTabXRay)
	case "steer", "steer_now":
		if sel.Status != brain.ForgeStatusForging || strings.TrimSpace(sel.RunID) == "" {
			return m, m.setNotice("Only forging changes can be steered", 3*time.Second)
		}
		m.clearForgeInlineModes()
		m.forgeSteerMode = true
		m.forgeSteerImmediate = actionID == "steer_now"
		m.forgeSteerInput = ""
		return m, nil
	case "cancel":
		if sel.Status != brain.ForgeStatusForging || strings.TrimSpace(sel.RunID) == "" {
			return m, m.setNotice("Only forging changes can be cancelled", 3*time.Second)
		}
		m.clearForgeInlineModes()
		m.forgeCancelConfirm = true
		return m, nil
	case "land":
		if sel.Status != brain.ForgeStatusReady && sel.Status != brain.ForgeStatusGate {
			return m, m.setNotice("Only ready or gate changes can land", 3*time.Second)
		}
		if m.client == nil {
			return m, m.setNotice("Offline: cannot land change", 3*time.Second)
		}
		m.forgeActionPending = "Landing to main"
		return m, batchNonNil(m.cmdLandForgeChange(sel.ID), m.ensureAnimTick())
	case "undo":
		if sel.Status != brain.ForgeStatusLanded || strings.TrimSpace(sel.PreLandOpID) == "" {
			return m, m.setNotice("Undo requires a landed change snapshot", 3*time.Second)
		}
		if m.client == nil {
			return m, m.setNotice("Offline: cannot undo change", 3*time.Second)
		}
		m.forgeActionPending = "Undoing landed change"
		return m, batchNonNil(m.cmdUndoForgeChange(sel.ID), m.ensureAnimTick())
	case "abandon":
		if sel.Status == brain.ForgeStatusLanded || sel.Status == brain.ForgeStatusAbandoned {
			return m, m.setNotice("Change is already "+string(sel.Status), 3*time.Second)
		}
		if m.client == nil {
			return m, m.setNotice("Offline: cannot abandon change", 3*time.Second)
		}
		m.forgeActionPending = "Abandoning change"
		return m, batchNonNil(m.cmdAbandonForgeChange(sel.ID), m.ensureAnimTick())
	case "resolve":
		if sel.Status != brain.ForgeStatusConflict && sel.Status != brain.ForgeStatusGate {
			return m, m.setNotice("Only conflict or gate changes can be resolved", 3*time.Second)
		}
		if m.client == nil {
			return m, m.setNotice("Offline: cannot resolve change", 3*time.Second)
		}
		m.forgeActionPending = "Resolving change"
		return m, batchNonNil(m.cmdResolveForgeChange(sel.ID, ""), m.ensureAnimTick())
	case "freeze":
		if sel.Status != brain.ForgeStatusForging && sel.Status != brain.ForgeStatusReady && sel.Status != brain.ForgeStatusGate {
			return m, m.setNotice("Only forging, ready, or gate changes can be frozen", 3*time.Second)
		}
		if m.client == nil {
			return m, m.setNotice("Offline: cannot freeze change", 3*time.Second)
		}
		m.forgeActionPending = "Freezing change"
		return m, batchNonNil(m.cmdFreezeForgeChange(sel.ID), m.ensureAnimTick())
	case "resume":
		if sel.Status != brain.ForgeStatusFrozen {
			return m, m.setNotice("Only frozen changes can be resumed", 3*time.Second)
		}
		if m.client == nil {
			return m, m.setNotice("Offline: cannot resume change", 3*time.Second)
		}
		m.forgeActionPending = "Resuming change"
		return m, batchNonNil(m.cmdResumeForgeChange(sel.ID), m.ensureAnimTick())
	case "fork":
		m.clearForgeInlineModes()
		m.forgeForkMode, m.forgeForkInput = true, ""
		m.forgeForkStepNum = m.currentForgeStepNum(*sel)
		return m, nil
	case "export":
		if len(sel.Files) == 0 && strings.TrimSpace(defaultIfEmpty(sel.DiffText, sel.DiffAST)) == "" {
			return m, m.setNotice("No files or patch available to export", 3*time.Second)
		}
		m.clearForgeInlineModes()
		m.forgeExportMode = true
		m.forgeExportInput = defaultForgeExportDir(sel.SpaceID)
		return m, nil
	case "clone":
		cmdText := forgeCloneCommand(m.baseURL(), sel.SpaceID)
		m.haptics.PreviewPattern("light")
		return m, batchNonNil(CopyTextDual(m.statusReporter, cmdText), m.setNotice("✓ Copied clone command", 3500*time.Millisecond))
	}
	return m, nil
}

func forgeExportScopeLabel(ch brain.ForgeChange) string {
	if len(ch.Files) > 0 {
		return fmt.Sprintf("%s (preserving folders)", pluralize(len(ch.Files), "file", "files"))
	}
	return "change.patch"
}

func defaultForgeExportDir(spaceID string) string {
	slug := defaultIfEmpty(sanitizeSpaceSlug(spaceID), "space")
	return "~/Downloads/pantheon/" + slug + "/"
}

func forgeCloneCommand(baseURL, spaceID string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "http://localhost:8080"
	}
	slug := defaultIfEmpty(sanitizeSpaceSlug(spaceID), "space")
	return fmt.Sprintf("git clone %s/git/%s.git", base, slug)
}

func expandHomePath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", fmt.Errorf("destination directory is required")
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		if trimmed == "~" {
			return home, nil
		}
		return filepath.Join(home, trimmed[2:]), nil
	}
	return trimmed, nil
}

// safeExportPath resolves relPath inside destDir while strictly blocking path traversal and absolute paths.
func safeExportPath(destDir, relPath string) (string, error) {
	if strings.ContainsRune(relPath, 0) {
		return "", fmt.Errorf("invalid path containing NUL byte")
	}
	norm := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	if norm == "" {
		return "", fmt.Errorf("empty export file path")
	}
	if strings.HasPrefix(norm, "/") || filepath.IsAbs(norm) || (len(norm) >= 2 && norm[1] == ':') {
		return "", fmt.Errorf("absolute path blocked: %s", relPath)
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", fmt.Errorf("path traversal blocked: %s", relPath)
		}
	}
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absDest, filepath.FromSlash(norm))
	rel, err := filepath.Rel(absDest, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path traversal blocked: %s", relPath)
	}
	return target, nil
}

func exportForgeChangeToDir(destInput string, ch brain.ForgeChange) (written int, resolvedDir, patchName string, err error) {
	resolved, err := expandHomePath(destInput)
	if err != nil {
		return 0, "", "", err
	}
	resolved = filepath.Clean(resolved)
	if len(ch.Files) > 0 {
		keys := slices.Sorted(maps.Keys(ch.Files))
		targets := make([]string, len(keys))
		for i, rel := range keys {
			target, perr := safeExportPath(resolved, rel)
			if perr != nil {
				return 0, resolved, "", perr
			}
			targets[i] = target
		}
		if err := os.MkdirAll(resolved, 0o755); err != nil {
			return 0, resolved, "", err
		}
		for i, rel := range keys {
			target := targets[i]
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return i, resolved, "", err
			}
			if err := os.WriteFile(target, []byte(ch.Files[rel]), 0o644); err != nil {
				return i, resolved, "", err
			}
		}
		return len(keys), resolved, "", nil
	}
	if diff := defaultIfEmpty(ch.DiffText, ch.DiffAST); diff != "" {
		if err := os.MkdirAll(resolved, 0o755); err != nil {
			return 0, resolved, "", err
		}
		target := filepath.Join(resolved, "change.patch")
		if err := os.WriteFile(target, []byte(diff), 0o644); err != nil {
			return 0, resolved, "", err
		}
		return 1, resolved, "change.patch", nil
	}
	return 0, resolved, "", fmt.Errorf("no files or patch available to export")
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

func (m Model) cmdFetchForgeTrace(runID string) tea.Cmd {
	id := strings.TrimSpace(runID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		spans, err := client.GetRunTrace(ctx, id)
		return forgeTraceMsg{runID: id, spans: spans, err: err}
	})
}

func (m *Model) maybePrefetchForgeDetails() tea.Cmd {
	sel := m.selectedForgeChange()
	if sel == nil || m.client == nil {
		return nil
	}
	var cmds []tea.Cmd
	activeTab := m.effectiveForgeTab(*sel)
	if (sel.Status == brain.ForgeStatusForging || activeTab == forgeTabSteps) && strings.TrimSpace(sel.RunID) != "" {
		cmds = append(cmds, m.cmdFetchForgeRunSteps(sel.RunID))
	}
	if sel.Status == brain.ForgeStatusFrozen {
		cmds = append(cmds, m.cmdFetchForgeCheckpoints(sel.ID))
	}
	if activeTab == forgeTabXRay {
		if m.forgeXRayChangeID != sel.ID {
			m.forgeXRayEvents = nil
			m.forgeXRayChangeID = sel.ID
			m.forgeXRayLoading = true
		}
		cmds = append(cmds, m.cmdFetchForgeXRay(sel.ID))
		if runID := strings.TrimSpace(sel.RunID); runID != "" {
			if m.forgeTraceRunID != runID {
				m.forgeTraceSpans = nil
				m.forgeTraceRunID = runID
				m.forgeTraceLoading = true
			}
			cmds = append(cmds, m.cmdFetchForgeTrace(runID))
		}
	}
	if aid := strings.TrimSpace(sel.ScreenshotArtifactID); aid != "" && m.inlineImagesEnabled {
		w, _ := m.dims()
		detailW := max(24, w-min(46, max(32, (w*38)/100))-3)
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
		syms := 0
		if err == nil && res != nil && res.SymbolsIndexed > 0 {
			syms = res.SymbolsIndexed
			note = fmt.Sprintf("✓ Landed to main (%d symbols indexed)", res.SymbolsIndexed)
		}
		return forgeActionDoneMsg{action: "land", changeID: id, note: note, symbolsIndexed: syms, err: err}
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
			if label := forgeDisplayTitle(*forked); label != "" {
				note = "✓ Forked " + label
			}
		}
		return forgeActionDoneMsg{action: "fork", changeID: id, selectID: selectID, note: note, err: err}
	})
}

func (m Model) cmdForgeSteerRun(runID, note string, immediate bool) tea.Cmd {
	client := m.client
	if client == nil {
		return nil
	}
	okNote := pick(immediate, "✓ Steering interrupt sent", "✓ Steering note queued")
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		err := client.SteerRunImmediate(ctx, runID, note, immediate)
		return forgeActionDoneMsg{action: "steer", changeID: runID, note: okNote, err: err}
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
