package tui

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
)

// WorkerInspectorState holds state for the Live Cluster Worker Inspector overlay.
type WorkerInspectorState struct {
	Open          bool
	Runs          []brain.Run
	Cursor        int
	SelectedRunID string
	Steps         []brain.RunStep
	Steers        []brain.RunSteer
	StepScroll    int
	SteerMode     bool
	SteerInput    string
	CancelConfirm bool
	Loading       bool
	StatusNote    string
}

func isRunActiveStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "queued", "pending", "in_progress":
		return true
	default:
		return false
	}
}

func runElapsedLabel(r brain.Run, now time.Time) string {
	if r.StartedAt.IsZero() {
		return ""
	}
	end := now
	if r.FinishedAt != nil && !r.FinishedAt.IsZero() {
		end = *r.FinishedAt
	}
	d := end.Sub(r.StartedAt)
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Round(time.Second).Seconds()))
	}
	mins := int(d / time.Minute)
	secs := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%dm%02ds", mins, secs)
}

func runStatusGlyph(theme Theme, status string, frame int) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "queued", "pending", "in_progress":
		return theme.BadgeInfo.Render(ChevronPulse(frame))
	case "succeeded", "completed", "done", "passed":
		return theme.BadgeOK.Render("✓")
	case "waiting_human", "needs_review", "review":
		return theme.BadgeWarn.Render("◆")
	default:
		return theme.BadgeErr.Render("✕")
	}
}

func runStatusBadge(theme Theme, status string) string {
	st := strings.TrimSpace(status)
	if st == "" {
		st = "unknown"
	}
	switch strings.ToLower(st) {
	case "running", "queued", "pending", "in_progress":
		return theme.BadgeInfo.Render(st)
	case "succeeded", "completed", "done", "passed":
		return theme.BadgeOK.Render(st)
	case "waiting_human", "needs_review", "review":
		return theme.BadgeWarn.Render("needs review")
	default:
		return theme.BadgeErr.Render(st)
	}
}

// collectRunArtifacts returns all downloadable artifacts associated with a worker run.
func collectRunArtifacts(r brain.Run) []brain.Artifact {
	var out []brain.Artifact
	seen := make(map[string]bool)
	if r.Verdict != nil {
		for _, a := range r.Verdict.OutputArtifacts {
			id := strings.TrimSpace(a.ID)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			if strings.TrimSpace(a.Filename) == "" {
				a.Filename = "run-" + truncateStr(strings.TrimPrefix(id, "artifact://"), 12) + ".json"
			}
			out = append(out, a)
		}
		if aid := strings.TrimSpace(r.Verdict.ArtifactID); aid != "" && !seen[aid] {
			seen[aid] = true
			out = append(out, brain.Artifact{
				ID:       aid,
				Filename: fmt.Sprintf("%s-bundle.json", defaultIfEmpty(r.ProjectID, "worker")),
			})
		}
	}
	return out
}

func defaultIfEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return strings.TrimSpace(s)
}

// formatWorkerSummaryLine builds a clean 1-line summary for an active cluster worker
// (used by both the Stream Live Cluster Worker Strip and Ambient Sanctuary).
func formatWorkerSummaryLine(r brain.Run, step *brain.RunStep, now time.Time) string {
	proj := defaultIfEmpty(r.ProjectID, "cluster")
	stepNum := r.Steps
	phase := strings.TrimSpace(r.Status)
	if step != nil {
		if step.Seq > stepNum {
			stepNum = step.Seq
		}
		if strings.TrimSpace(step.Summary) != "" {
			phase = strings.TrimSpace(step.Summary)
		} else if strings.TrimSpace(step.StepName) != "" {
			phase = strings.ReplaceAll(strings.TrimSpace(step.StepName), "_", " ")
		} else if strings.TrimSpace(step.Phase) != "" {
			phase = strings.TrimSpace(step.Phase)
		}
	}
	parts := []string{"Worker", proj}
	if stepNum > 0 {
		parts = append(parts, fmt.Sprintf("step %d", stepNum))
	}
	if phase != "" {
		parts = append(parts, truncateStr(phase, 28))
	}
	if el := runElapsedLabel(r, now); el != "" {
		parts = append(parts, el)
	}
	return strings.Join(parts, "  ")
}

// RenderStreamWorkerStrip renders the sleek 1-line Live Cluster Worker Strip right above the
// Stream composer hairline whenever 1+ cluster worker runs are active.
// Strictly uses clean double-space and │ separators (zero middle dots).
func RenderStreamWorkerStrip(theme Theme, active []brain.Run, activeSteps map[string]brain.RunStep, frame, width int, hovered bool, now time.Time) string {
	if len(active) == 0 {
		return ""
	}
	r := active[0]
	var st *brain.RunStep
	if activeSteps != nil {
		if s, ok := activeSteps[r.ID]; ok {
			st = &s
		}
	}
	summary := formatWorkerSummaryLine(r, st, now)
	chevron := ChevronPulse(frame)
	hint := "[click or /workers]"
	if len(active) > 1 {
		hint = fmt.Sprintf("[%d active │ click or /workers]", len(active))
	}

	var left, right string
	if hovered {
		hStyle := lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true)
		left = hStyle.Render(chevron + " " + summary)
		right = hStyle.Render(hint)
	} else {
		left = theme.BadgeInfo.Render(chevron) + " " + theme.AsstLabel.Render(summary)
		right = theme.MetaText.Render(hint)
	}
	availW := maxInt(24, width-2)
	if lipgloss.Width(left)+lipgloss.Width(right)+3 > availW {
		maxSummary := maxInt(14, availW-lipgloss.Width(right)-5)
		if hovered {
			left = lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true).Render(chevron + " " + truncateStr(summary, maxSummary))
		} else {
			left = theme.BadgeInfo.Render(chevron) + " " + theme.AsstLabel.Render(truncateStr(summary, maxSummary))
		}
	}
	if lipgloss.Width(left)+lipgloss.Width(right)+3 > availW {
		return " " + left
	}
	pad := maxInt(2, availW-lipgloss.Width(left)-lipgloss.Width(right))
	return " " + left + strings.Repeat(" ", pad) + right
}

type workersGeometry struct {
	boxW         int
	boxH         int
	startX       int
	startY       int
	innerW       int
	leftW        int
	rightW       int
	split        bool
	bodyH        int
	listStartIdx int
	listEndIdx   int
}

func computeWorkersGeometry(st *WorkerInspectorState, width, height int) workersGeometry {
	maxBoxW := maxInt(36, width-4)
	boxW := minInt(maxBoxW, 118)
	innerW := maxInt(26, boxW-6)

	maxBoxH := maxInt(14, height-4)
	boxH := minInt(maxBoxH, 32)
	// Fixed chrome inside OverlayFrame: border(2) + pad(2) + header(1) + rule(1) + footerRule(1) + actionFooter(1) = 8 rows.
	bodyH := maxInt(4, boxH-8)

	split := innerW >= 70
	leftW := innerW
	rightW := innerW
	listRows := maxInt(2, bodyH/3)
	if split {
		leftW = minInt(36, maxInt(24, innerW/3))
		rightW = maxInt(24, innerW-leftW-3)
		listRows = bodyH
	}

	if st.Cursor >= len(st.Runs) {
		st.Cursor = maxInt(0, len(st.Runs)-1)
	}
	if st.Cursor < 0 {
		st.Cursor = 0
	}
	startIdx, endIdx := listWindowBounds(len(st.Runs), st.Cursor, listRows)

	return workersGeometry{
		boxW:         boxW,
		boxH:         boxH,
		startX:       maxInt(0, (width-boxW)/2),
		startY:       maxInt(0, (height-boxH)/2),
		innerW:       innerW,
		leftW:        leftW,
		rightW:       rightW,
		split:        split,
		bodyH:        bodyH,
		listStartIdx: startIdx,
		listEndIdx:   endIdx,
	}
}

func (st *WorkerInspectorState) selectedRun() *brain.Run {
	if len(st.Runs) == 0 {
		return nil
	}
	if st.Cursor < 0 {
		st.Cursor = 0
	}
	if st.Cursor >= len(st.Runs) {
		st.Cursor = len(st.Runs) - 1
	}
	return &st.Runs[st.Cursor]
}

// RenderWorkersBox draws the dimmed-backdrop Monolithic Basalt Worker Inspector modal box
// ready for CompositeOverlay, returning the rendered box and maximum right-pane scroll offset.
func RenderWorkersBox(theme Theme, st *WorkerInspectorState, frame, width, height int, hoveredTarget string, now time.Time) (string, int) {
	g := computeWorkersGeometry(st, width, height)

	activeCount := 0
	for _, r := range st.Runs {
		if isRunActiveStatus(r.Status) {
			activeCount++
		}
	}
	titleLeft := theme.BadgeInfo.Render(BrandGlyph) + " " + theme.AsstLabel.Render("Cluster Workers")
	if activeCount > 0 {
		titleLeft += "  " + theme.CyanPill.Render(fmt.Sprintf("%d active", activeCount))
	} else if len(st.Runs) > 0 {
		titleLeft += "  " + theme.MetaText.Render(fmt.Sprintf("%d recent", len(st.Runs)))
	}
	titleRight := theme.MetaText.Render("↑↓ run   PgUp/Dn steps   Esc")
	if g.innerW < 64 {
		titleRight = theme.MetaText.Render("↑↓   Esc")
	}
	hdrPad := maxInt(2, g.innerW-lipgloss.Width(titleLeft)-lipgloss.Width(titleRight))
	headerLine := titleLeft + strings.Repeat(" ", hdrPad) + titleRight

	// Build left rail (runs list).
	hoverCol := theme.HoverColor()
	hoverStyle := lipgloss.NewStyle().Foreground(hoverCol).Bold(true)
	hoverRail := lipgloss.NewStyle().Foreground(hoverCol).Render("▏")
	activeRail := theme.BadgeInfo.Render("▎")

	var leftLines []string
	if len(st.Runs) == 0 {
		if st.Loading {
			leftLines = append(leftLines, "  "+theme.MetaText.Render("Loading cluster runs"))
		} else {
			leftLines = append(leftLines, "  "+theme.MetaText.Render("No cluster worker runs yet."))
			leftLines = append(leftLines, "  "+theme.MetaText.Render("Use /run <project> <brief> or ask Pantheon to build."))
		}
	} else {
		for i := g.listStartIdx; i < g.listEndIdx; i++ {
			r := st.Runs[i]
			glyph := runStatusGlyph(theme, r.Status, frame)
			el := runElapsedLabel(r, now)
			proj := defaultIfEmpty(r.ProjectID, "global")
			mdl := shortName(r.Model)
			rightMeta := el
			if mdl != "" && g.leftW >= 30 {
				rightMeta = truncateStr(mdl, 10) + " " + el
			}
			projMax := maxInt(8, g.leftW-lipgloss.Width(rightMeta)-7)
			projLbl := truncateStr(proj, projMax)
			pad := maxInt(1, g.leftW-5-lipgloss.Width(projLbl)-lipgloss.Width(rightMeta))

			isHovered := hoveredTarget == fmt.Sprintf("workers:run:%d", i)
			var row string
			if i == st.Cursor {
				lblStyle := lipgloss.NewStyle().Foreground(theme.Text).Bold(true)
				if isHovered {
					lblStyle = hoverStyle
				}
				row = activeRail + " " + glyph + " " + lblStyle.Render(projLbl) + strings.Repeat(" ", pad) + theme.MetaText.Render(rightMeta)
			} else if isHovered {
				row = hoverRail + " " + glyph + " " + hoverStyle.Render(projLbl) + strings.Repeat(" ", pad) + hoverStyle.Render(rightMeta)
			} else {
				row = "  " + glyph + " " + lipgloss.NewStyle().Foreground(theme.Text).Render(projLbl) + strings.Repeat(" ", pad) + theme.MetaText.Render(rightMeta)
			}
			leftLines = append(leftLines, lipgloss.NewStyle().Width(g.leftW).MaxWidth(g.leftW).Render(row))
		}
	}

	// Build right pane (selected run details + live Step Rail + steers + verdict + artifacts).
	rightAll := buildWorkerDetailLines(theme, st, frame, g.rightW, now)
	rightAvailH := g.bodyH
	if !g.split {
		rightAvailH = maxInt(3, g.bodyH-len(leftLines)-1)
	}
	maxStepScroll := maxInt(0, len(rightAll)-rightAvailH)
	if st.StepScroll > maxStepScroll {
		st.StepScroll = maxStepScroll
	}
	if st.StepScroll < 0 {
		st.StepScroll = 0
	}
	endStep := minInt(len(rightAll), st.StepScroll+rightAvailH)
	rightVisible := make([]string, 0, rightAvailH)
	if st.StepScroll < len(rightAll) {
		rightVisible = append(rightVisible, rightAll[st.StepScroll:endStep]...)
	}
	for len(rightVisible) < rightAvailH {
		rightVisible = append(rightVisible, "")
	}

	// Combine body rows to exact g.bodyH lines so modal height stays completely stable.
	var bodyLines []string
	if g.split {
		for len(leftLines) < g.bodyH {
			leftLines = append(leftLines, strings.Repeat(" ", g.leftW))
		}
		sep := " " + theme.Divider.Render("│") + " "
		for i := 0; i < g.bodyH; i++ {
			l := lipgloss.NewStyle().Width(g.leftW).MaxWidth(g.leftW).Render(leftLines[i])
			r := lipgloss.NewStyle().Width(g.rightW).MaxWidth(g.rightW).Render(rightVisible[i])
			bodyLines = append(bodyLines, l+sep+r)
		}
	} else {
		bodyLines = append(bodyLines, leftLines...)
		bodyLines = append(bodyLines, theme.Rule(g.innerW))
		bodyLines = append(bodyLines, rightVisible...)
		for len(bodyLines) < g.bodyH {
			bodyLines = append(bodyLines, "")
		}
		if len(bodyLines) > g.bodyH {
			bodyLines = bodyLines[:g.bodyH]
		}
	}

	// Bottom interactive bar: steer prompt, cancel confirmation, status note, or action hints.
	var footerLine string
	selRun := st.selectedRun()
	switch {
	case st.SteerMode:
		placeholder := ""
		if st.SteerInput == "" {
			placeholder = theme.MetaText.Render("Send live guidance to worker (Enter send, Esc cancel)")
		}
		footerLine = theme.BadgeInfo.Render("Steer › ") + st.SteerInput + renderGhostCaret(theme) + placeholder
	case st.CancelConfirm:
		footerLine = theme.BadgeErr.Render("Cancel this active worker run?") + "   " +
			theme.BadgeErr.Render("[y/Enter] Confirm") + "   " +
			theme.MetaText.Render("[n/Esc] Keep running")
	default:
		var acts []string
		if selRun != nil && isRunActiveStatus(selRun.Status) {
			acts = append(acts, theme.KeyCap.Render("s")+" "+theme.MetaText.Render("steer"))
			acts = append(acts, theme.KeyCap.Render("x")+" "+theme.MetaText.Render("cancel"))
		}
		if selRun != nil && len(collectRunArtifacts(*selRun)) > 0 {
			acts = append(acts, theme.KeyCap.Render("d")+" "+theme.MetaText.Render("pull artifact"))
		}
		acts = append(acts, theme.KeyCap.Render("i")+" "+theme.MetaText.Render("inbox"))
		acts = append(acts, theme.KeyCap.Render("r")+" "+theme.MetaText.Render("refresh"))
		leftAct := strings.Join(acts, "   ")
		if strings.TrimSpace(st.StatusNote) != "" {
			note := theme.BadgeInfo.Render(truncateStr(st.StatusNote, maxInt(16, g.innerW-lipgloss.Width(leftAct)-3)))
			pad := maxInt(2, g.innerW-lipgloss.Width(leftAct)-lipgloss.Width(note))
			footerLine = leftAct + strings.Repeat(" ", pad) + note
		} else {
			footerLine = leftAct
		}
	}

	lines := make([]string, 0, len(bodyLines)+4)
	lines = append(lines, headerLine)
	lines = append(lines, theme.Rule(g.innerW))
	lines = append(lines, bodyLines...)
	lines = append(lines, theme.Rule(g.innerW))
	lines = append(lines, footerLine)

	return theme.OverlayFrame.Width(g.boxW).Render(strings.Join(lines, "\n")), maxStepScroll
}

func buildWorkerDetailLines(theme Theme, st *WorkerInspectorState, frame, width int, now time.Time) []string {
	sel := st.selectedRun()
	if sel == nil {
		return []string{theme.MetaText.Render("Select a worker run to inspect its live Step Rail.")}
	}

	var out []string
	// Run header
	proj := defaultIfEmpty(sel.ProjectID, "global")
	hdr := theme.AsstLabel.Render(proj) + "  " + runStatusBadge(theme, sel.Status)
	if el := runElapsedLabel(*sel, now); el != "" {
		hdr += "  " + theme.MetaText.Render(el)
	}
	out = append(out, hdr)

	var metaParts []string
	if sel.Model != "" {
		metaParts = append(metaParts, shortName(sel.Model))
	}
	if sel.Role != "" {
		metaParts = append(metaParts, sel.Role)
	}
	if sel.WorkerDriver != "" {
		metaParts = append(metaParts, sel.WorkerDriver)
	}
	if sel.OutputTokens > 0 || sel.InputTokens > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d tok", sel.InputTokens+sel.OutputTokens))
	}
	if sel.CostUSD > 0 {
		metaParts = append(metaParts, fmt.Sprintf("$%.4f", sel.CostUSD))
	}
	if len(metaParts) > 0 {
		out = append(out, theme.MetaText.Render(truncateStr(strings.Join(metaParts, "  "), width)))
	}

	// Step Rail
	out = append(out, "", theme.ToolHeader.Render("Step Rail"))
	if len(st.Steps) == 0 {
		if isRunActiveStatus(sel.Status) {
			out = append(out, "  "+theme.BadgeInfo.Render(ChevronPulse(frame))+" "+theme.MetaText.Render("Waiting for first worker step"))
		} else {
			out = append(out, "  "+theme.MetaText.Render("No step records captured for this run."))
		}
	} else {
		for _, step := range st.Steps {
			glyph := runStatusGlyph(theme, step.Status, frame)
			name := strings.ReplaceAll(defaultIfEmpty(step.StepName, step.Phase), "_", " ")
			dur := ""
			if step.ElapsedMs > 0 {
				dur = formatHumanDuration(step.ElapsedMs)
			} else if !step.StartedAt.IsZero() && step.FinishedAt == nil {
				dur = fmt.Sprintf("%ds", int(maxInt64(0, int64(now.Sub(step.StartedAt).Round(time.Second).Seconds()))))
			}
			line := fmt.Sprintf("  %s %d. %s", glyph, step.Seq, theme.AsstLabel.Render(truncateStr(name, maxInt(12, width-16))))
			if step.Phase != "" && !strings.EqualFold(step.Phase, name) {
				line += "  " + theme.MetaText.Render(step.Phase)
			}
			if dur != "" {
				line += "  " + theme.MetaText.Render(dur)
			}
			out = append(out, line)
			if sum := strings.TrimSpace(step.Summary); sum != "" {
				out = append(out, "     "+theme.MetaText.Render(truncateStr(FirstLine(sum), maxInt(14, width-6))))
			}
			if len(step.FilesTouched) > 0 {
				out = append(out, "     "+theme.CodeText.Render(truncateStr(strings.Join(step.FilesTouched, ", "), maxInt(14, width-6))))
			}
			excerpt := strings.TrimSpace(step.StderrTail)
			if excerpt == "" {
				excerpt = strings.TrimSpace(step.StdoutTail)
			}
			if excerpt != "" {
				lines := strings.Split(excerpt, "\n")
				start := maxInt(0, len(lines)-2)
				for _, exLn := range lines[start:] {
					if trimmed := strings.TrimSpace(exLn); trimmed != "" {
						out = append(out, "     "+theme.MetaText.Render(truncateStr(trimmed, maxInt(14, width-6))))
					}
				}
			}
		}
	}

	// Steering notes
	if len(st.Steers) > 0 {
		out = append(out, "", theme.ToolHeader.Render("Steering Notes"))
		for _, sr := range st.Steers {
			stateTag := theme.BadgeWarn.Render("queued")
			if sr.AppliedAt != nil {
				stateTag = theme.BadgeOK.Render("applied")
			}
			out = append(out, "  "+stateTag+"  "+truncateStr(sr.Message, maxInt(14, width-12)))
		}
	}

	// Verdict and sensors
	if sel.Verdict != nil {
		out = append(out, "", theme.ToolHeader.Render("Verdict"))
		if sel.Verdict.Summary != "" {
			out = append(out, "  "+truncateStr(sanitizeHumanText(sel.Verdict.Summary), maxInt(14, width-3)))
		}
		if sel.Verdict.Error != "" {
			out = append(out, "  "+theme.BadgeErr.Render(truncateStr(sel.Verdict.Error, maxInt(14, width-3))))
		}
		for _, sv := range sel.Verdict.Sensors {
			dur := formatHumanDuration(sv.DurationMs)
			if sv.Passed {
				out = append(out, "  "+theme.BadgeOK.Render(fmt.Sprintf("✓ %s (%s)", sv.Name, dur)))
			} else {
				out = append(out, "  "+theme.BadgeErr.Render(fmt.Sprintf("✕ %s (exit %d)", sv.Name, sv.ExitCode)))
			}
		}
		if arts := collectRunArtifacts(*sel); len(arts) > 0 {
			out = append(out, "", theme.ToolHeader.Render("Artifacts (press d to pull to cwd)"))
			for _, a := range arts {
				sz := ""
				if a.SizeBytes > 0 {
					sz = "  " + FormatBytes(a.SizeBytes)
				}
				out = append(out, "  "+theme.BadgeInfo.Render("↓")+" "+theme.AsstLabel.Render(truncateStr(a.Filename, maxInt(14, width-14)))+theme.MetaText.Render(sz))
			}
		}
	}

	return out
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// --- Boot Arrival, Ambient Sanctuary, Clear Canvas, Worker Inspector, and Artifact Pull on Model ---

func (m Model) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *Model) startBootSplash() {
	m.bootSplashActive = true
	m.bootSplashStart = m.now()
}

func bootSplashDoneAfter(d time.Duration) tea.Cmd {
	if d <= 0 {
		return func() tea.Msg { return bootSplashDoneMsg{} }
	}
	return tea.Tick(d, func(time.Time) tea.Msg {
		return bootSplashDoneMsg{}
	})
}

func (m Model) bootSplashProgress() float64 {
	if !m.bootSplashActive {
		return 1.0
	}
	holdMs := m.uiCfg.EffectiveBootSplashMs()
	if holdMs <= 0 {
		return 1.0
	}
	elapsed := m.now().Sub(m.bootSplashStart).Seconds() * 1000.0
	p := elapsed / float64(holdMs)
	if p < 0 {
		return 0
	}
	if p > 1 {
		return 1
	}
	return p
}

func (m Model) bootSplashStatusLine() string {
	if m.status != nil {
		return "Ready"
	}
	host := "cluster"
	if m.client != nil && strings.TrimSpace(m.client.BaseURL) != "" {
		if u, err := url.Parse(m.client.BaseURL); err == nil && u.Host != "" {
			host = u.Host
		} else {
			host = m.client.BaseURL
		}
	}
	return "Connecting to " + host
}

func (m *Model) scheduleSanctuaryIdleCheck() tea.Cmd {
	idleSec := m.uiCfg.EffectiveSanctuaryIdleSeconds()
	if idleSec <= 0 {
		return nil
	}
	m.idleCheckGen++
	gen := m.idleCheckGen
	wait := time.Duration(idleSec) * time.Second
	if !m.lastInputAt.IsZero() {
		elapsed := m.now().Sub(m.lastInputAt)
		if elapsed > 0 && elapsed < wait {
			wait = wait - elapsed
		}
	}
	if wait < time.Second {
		wait = time.Second
	}
	return tea.Tick(wait, func(time.Time) tea.Msg {
		return sanctuaryIdleCheckMsg{gen: gen}
	})
}

func (m Model) canAutoEnterSanctuary() bool {
	if m.streaming || m.localCmdRunning || m.peek.Streaming {
		return false
	}
	if strings.TrimSpace(m.composer.Value()) != "" {
		return false
	}
	return true
}

func (m Model) enterSanctuary() (tea.Model, tea.Cmd) {
	m.palette.Open = false
	m.usageOpen = false
	m.shortcutsOpen = false
	m.workers.Open = false
	m.sanctuaryActive = true
	return m, m.ensureAnimTick()
}

func (m Model) clearStreamCanvas() (tea.Model, tea.Cmd) {
	m.palette.Open = false
	m.usageOpen = false
	m.shortcutsOpen = false
	m.workers.Open = false
	m.activeTab = TabStream
	m.items = nil
	m.expandedTools = nil
	m.expandedLiveTools = nil
	m.expandedThinking = nil
	m.expandedMemories = nil
	m.selection = TextSelection{}
	m.noticeSeq++
	m.notice = "canvas cleared (history preserved)"
	m.composer.Focus()
	m.refreshViewportContent()
	return m, batchNonNil(m.ensureAnimTick(), clearNoticeAfter(m.noticeSeq, 3*time.Second))
}

func (m Model) sanctuaryWorkerLine() string {
	active := m.activeWorkerRuns()
	if len(active) == 0 {
		return ""
	}
	var step *brain.RunStep
	if m.status != nil && m.status.ActiveRunSteps != nil {
		if st, ok := m.status.ActiveRunSteps[active[0].ID]; ok {
			step = &st
		}
	}
	return ChevronPulse(m.animFrame) + " " + formatWorkerSummaryLine(active[0], step, m.now())
}

func (m Model) activeWorkerRuns() []brain.Run {
	seen := make(map[string]bool)
	var active []brain.Run
	add := func(r brain.Run) {
		if r.ID == "" || seen[r.ID] || !isRunActiveStatus(r.Status) {
			return
		}
		seen[r.ID] = true
		active = append(active, r)
	}
	for _, r := range m.workers.Runs {
		add(r)
	}
	if m.status != nil {
		for _, r := range m.status.RecentRuns {
			add(r)
		}
	}
	return active
}

func (m *Model) mergeWorkerRuns(runs []brain.Run) {
	if len(runs) == 0 && len(m.workers.Runs) == 0 {
		return
	}
	prevSelected := m.workers.SelectedRunID
	if prevSelected == "" {
		if sel := m.workers.selectedRun(); sel != nil {
			prevSelected = sel.ID
		}
	}
	// Put active runs first, preserving order.
	var active, rest []brain.Run
	seen := make(map[string]bool)
	for _, r := range runs {
		if r.ID == "" || seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		if isRunActiveStatus(r.Status) {
			active = append(active, r)
		} else {
			rest = append(rest, r)
		}
	}
	merged := append(active, rest...)
	m.workers.Runs = merged
	if prevSelected != "" {
		for i, r := range merged {
			if r.ID == prevSelected {
				m.workers.Cursor = i
				return
			}
		}
	}
	if m.workers.Cursor >= len(merged) {
		m.workers.Cursor = maxInt(0, len(merged)-1)
	}
}

func (m *Model) scheduleWorkerPoll() tea.Cmd {
	m.workerPollGen++
	gen := m.workerPollGen
	return tea.Tick(4*time.Second, func(time.Time) tea.Msg {
		return workerRunsPollMsg{gen: gen}
	})
}

func (m *Model) scheduleWorkerStepsPoll(runID string) tea.Cmd {
	m.workerStepsPollGen++
	gen := m.workerStepsPollGen
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg {
		return workerStepsPollMsg{gen: gen, runID: runID}
	})
}

func (m Model) cmdFetchWorkerRuns() tea.Cmd {
	if m.client == nil {
		return nil
	}
	client := m.client
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		runs, err := client.ListRuns(ctx, "")
		return workerRunsLoadedMsg{runs: runs, err: err}
	}
}

func (m Model) cmdFetchWorkerDetail(runID string) tea.Cmd {
	if m.client == nil || strings.TrimSpace(runID) == "" {
		return nil
	}
	client := m.client
	id := strings.TrimSpace(runID)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		steps, steers, err := client.GetRunSteps(ctx, id)
		return workerDetailLoadedMsg{runID: id, steps: steps, steers: steers, err: err}
	}
}

func (m Model) cmdWorkerSteer(runID, note string) tea.Cmd {
	if m.client == nil || strings.TrimSpace(runID) == "" || strings.TrimSpace(note) == "" {
		return nil
	}
	client := m.client
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, err := client.SteerRun(ctx, runID, note)
		return workerActionDoneMsg{
			note:         "✓ Steering note queued",
			err:          err,
			refreshSteps: true,
			runID:        runID,
		}
	}
}

func (m Model) cmdWorkerCancel(runID string) tea.Cmd {
	if m.client == nil || strings.TrimSpace(runID) == "" {
		return nil
	}
	client := m.client
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := client.CancelRun(ctx, runID)
		return workerActionDoneMsg{
			note:         "✓ Cancelled worker run",
			err:          err,
			refreshRuns:  true,
			refreshSteps: true,
			runID:        runID,
		}
	}
}

func (m Model) cmdPullArtifactsToCwd(arts []brain.Artifact, target string) tea.Cmd {
	if m.client == nil || len(arts) == 0 {
		return nil
	}
	client := m.client
	copied := append([]brain.Artifact(nil), arts...)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		var savedNames []string
		for _, a := range copied {
			fname := strings.TrimSpace(a.Filename)
			if fname == "" {
				fname = "artifact-" + strings.TrimPrefix(strings.TrimSpace(a.ID), "artifact://")
			}
			dest := UniqueCwdDownloadDest(fname)
			savedPath, _, err := client.DownloadArtifact(ctx, a.ID, dest)
			if err != nil {
				return artifactPulledMsg{err: err, target: target}
			}
			savedNames = append(savedNames, filepath.Base(savedPath))
		}
		return artifactPulledMsg{filenames: savedNames, target: target}
	}
}

func (m Model) openWorkersOverlay(focusRunID string) (tea.Model, tea.Cmd) {
	m.palette.Open = false
	m.usageOpen = false
	m.shortcutsOpen = false
	m.peek.Open = false
	m.workers.Open = true
	m.workers.SteerMode = false
	m.workers.SteerInput = ""
	m.workers.CancelConfirm = false
	m.workers.StepScroll = 0
	m.workers.StatusNote = ""

	if len(m.workers.Runs) == 0 && m.status != nil && len(m.status.RecentRuns) > 0 {
		m.mergeWorkerRuns(m.status.RecentRuns)
	}
	if focus := strings.TrimSpace(focusRunID); focus != "" {
		m.workers.SelectedRunID = focus
		for i, r := range m.workers.Runs {
			if r.ID == focus {
				m.workers.Cursor = i
				break
			}
		}
	}

	var cmds []tea.Cmd
	if m.client != nil {
		m.workers.Loading = len(m.workers.Runs) == 0
		cmds = append(cmds, m.cmdFetchWorkerRuns())
		if sel := m.workers.selectedRun(); sel != nil {
			m.workers.SelectedRunID = sel.ID
			cmds = append(cmds, m.cmdFetchWorkerDetail(sel.ID))
		}
	}
	if tc := m.ensureAnimTick(); tc != nil {
		cmds = append(cmds, tc)
	}
	return m, batchNonNil(cmds...)
}

func (m Model) handleWorkersKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(msg.Runes) > 0 && isLeakedMouseSequence(msg.Runes) {
		return m, nil
	}
	key := msg.String()

	// Inline Steer prompt captures text cleanly.
	if m.workers.SteerMode {
		switch msg.Type {
		case tea.KeyEsc:
			m.workers.SteerMode = false
			m.workers.SteerInput = ""
			return m, nil
		case tea.KeyEnter:
			note := strings.TrimSpace(m.workers.SteerInput)
			m.workers.SteerMode = false
			m.workers.SteerInput = ""
			if note == "" {
				return m, nil
			}
			if sel := m.workers.selectedRun(); sel != nil {
				m.workers.StatusNote = "Sending steering note"
				return m, m.cmdWorkerSteer(sel.ID, note)
			}
			return m, nil
		case tea.KeyBackspace:
			r := []rune(m.workers.SteerInput)
			if len(r) > 0 {
				m.workers.SteerInput = string(r[:len(r)-1])
			}
			return m, nil
		default:
			if msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace {
				if !isStrayTerminalReply(string(msg.Runes)) {
					m.workers.SteerInput += msg.String()
				}
			}
			return m, nil
		}
	}

	// Inline Cancel confirmation.
	if m.workers.CancelConfirm {
		switch key {
		case "y", "Y", "enter":
			m.workers.CancelConfirm = false
			if sel := m.workers.selectedRun(); sel != nil {
				m.workers.StatusNote = "Cancelling worker run"
				return m, m.cmdWorkerCancel(sel.ID)
			}
			return m, nil
		case "n", "N", "esc":
			m.workers.CancelConfirm = false
			return m, nil
		}
		return m, nil
	}

	w, h := m.width, m.height
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}

	switch key {
	case "esc", "q":
		m.workers.Open = false
		return m, nil
	case "up", "k":
		if m.workers.Cursor > 0 {
			m.workers.Cursor--
			m.workers.StepScroll = 0
			m.workers.StatusNote = ""
			m.haptics.TriggerOverlayScroll(-1, m.workers.Cursor == 0)
			if sel := m.workers.selectedRun(); sel != nil {
				m.workers.SelectedRunID = sel.ID
				m.workers.Steps = nil
				m.workers.Steers = nil
				return m, m.cmdFetchWorkerDetail(sel.ID)
			}
		}
		return m, nil
	case "down", "j":
		if m.workers.Cursor < len(m.workers.Runs)-1 {
			m.workers.Cursor++
			m.workers.StepScroll = 0
			m.workers.StatusNote = ""
			m.haptics.TriggerOverlayScroll(1, m.workers.Cursor == len(m.workers.Runs)-1)
			if sel := m.workers.selectedRun(); sel != nil {
				m.workers.SelectedRunID = sel.ID
				m.workers.Steps = nil
				m.workers.Steers = nil
				return m, m.cmdFetchWorkerDetail(sel.ID)
			}
		}
		return m, nil
	case "pgup", "[":
		_, maxS := RenderWorkersBox(m.theme, &m.workers, m.animFrame, w, h, m.hoveredTarget, m.now())
		prev := m.workers.StepScroll
		m.workers.StepScroll = maxInt(0, m.workers.StepScroll-6)
		if m.workers.StepScroll != prev {
			m.haptics.TriggerOverlayScroll(-1, m.workers.StepScroll == 0 || m.workers.StepScroll == maxS)
		}
		return m, nil
	case "pgdown", "]":
		_, maxS := RenderWorkersBox(m.theme, &m.workers, m.animFrame, w, h, m.hoveredTarget, m.now())
		prev := m.workers.StepScroll
		m.workers.StepScroll = minInt(maxS, m.workers.StepScroll+6)
		if m.workers.StepScroll != prev {
			m.haptics.TriggerOverlayScroll(1, m.workers.StepScroll == maxS)
		}
		return m, nil
	case "s":
		if sel := m.workers.selectedRun(); sel != nil && isRunActiveStatus(sel.Status) {
			m.workers.SteerMode = true
			m.workers.SteerInput = ""
			m.workers.CancelConfirm = false
		} else {
			m.workers.StatusNote = "Only active runs can be steered"
		}
		return m, nil
	case "x":
		if sel := m.workers.selectedRun(); sel != nil && isRunActiveStatus(sel.Status) {
			m.workers.CancelConfirm = true
			m.workers.SteerMode = false
		} else {
			m.workers.StatusNote = "Selected run is not active"
		}
		return m, nil
	case "d":
		if sel := m.workers.selectedRun(); sel != nil {
			arts := collectRunArtifacts(*sel)
			if len(arts) == 0 {
				m.workers.StatusNote = "No artifacts attached to this run yet"
				return m, nil
			}
			m.workers.StatusNote = "Pulling " + arts[0].Filename
			return m, m.cmdPullArtifactsToCwd(arts, "workers")
		}
		return m, nil
	case "i":
		sel := m.workers.selectedRun()
		m.workers.Open = false
		m.activeTab = TabInbox
		if sel != nil {
			for idx, c := range m.inbox.Cards {
				if c.Card != nil && c.Card.RunID == sel.ID {
					m.inbox.Cursor = idx
					break
				}
			}
		}
		m.syncProgramStatus()
		return m, m.cmdFetchInbox()
	case "r":
		m.workers.StatusNote = "Refreshing runs"
		var cmds []tea.Cmd
		cmds = append(cmds, m.cmdFetchWorkerRuns())
		if sel := m.workers.selectedRun(); sel != nil {
			cmds = append(cmds, m.cmdFetchWorkerDetail(sel.ID))
		}
		return m, batchNonNil(cmds...)
	}
	return m, nil
}

func (m Model) handleWorkersClick(x, y, w, h int) (tea.Model, tea.Cmd) {
	g := computeWorkersGeometry(&m.workers, w, h)
	if x < g.startX || x >= g.startX+g.boxW || y < g.startY || y >= g.startY+g.boxH {
		m.workers.Open = false
		return m, nil
	}
	// Body rows start after border(1) + padTop(1) + header(1) + rule(1) = +4.
	// Inner content X starts after border(1) + padLeft(2) = +3.
	bodyY := y - (g.startY + 4)
	innerX := x - (g.startX + 3)
	inLeftRail := innerX >= 0 && innerX < g.leftW
	if !g.split {
		inLeftRail = innerX >= 0 && innerX < g.innerW
	}
	if inLeftRail && bodyY >= 0 && bodyY < (g.listEndIdx-g.listStartIdx) {
		idx := g.listStartIdx + bodyY
		if idx >= 0 && idx < len(m.workers.Runs) {
			m.workers.Cursor = idx
			m.workers.StepScroll = 0
			m.workers.StatusNote = ""
			m.haptics.TriggerClick()
			if sel := m.workers.selectedRun(); sel != nil {
				m.workers.SelectedRunID = sel.ID
				m.workers.Steps = nil
				m.workers.Steers = nil
				return m, m.cmdFetchWorkerDetail(sel.ID)
			}
		}
	}
	return m, nil
}
