package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
)

// WorkerInspectorState holds state for the Live Cluster Worker Inspector overlay.
type WorkerInspectorState struct {
	Open, SteerMode, SteerImmediate, CancelConfirm, Loading bool
	Runs                                                    []brain.Run
	Cursor, StepScroll                                      int
	SelectedRunID, SteerInput, StatusNote                   string
	Steps                                                   []brain.RunStep
	Steers                                                  []brain.RunSteer
}

func isRunActiveStatus(status string) bool {
	return slices.Contains([]string{"running", "queued", "pending", "in_progress"}, strings.ToLower(strings.TrimSpace(status)))
}

func runElapsedLabel(r brain.Run, now time.Time) string {
	if r.StartedAt.IsZero() {
		return ""
	}
	end := now
	if r.FinishedAt != nil && !r.FinishedAt.IsZero() {
		end = *r.FinishedAt
	}
	d := max(0, end.Sub(r.StartedAt))
	return pick(d < time.Minute, fmt.Sprintf("%ds", int(d.Round(time.Second).Seconds())), fmt.Sprintf("%dm%02ds", int(d/time.Minute), int((d%time.Minute)/time.Second)))
}

func runStatusStyle(theme Theme, status string, frame int) (glyph, badge string) {
	st := defaultIfEmpty(status, "unknown")
	switch strings.ToLower(st) {
	case "running", "queued", "pending", "in_progress":
		return theme.BadgeInfo.Render(ChevronPulse(frame)), theme.BadgeInfo.Render(st)
	case "succeeded", "completed", "done", "passed":
		return theme.BadgeOK.Render("✓"), theme.BadgeOK.Render(st)
	case "waiting_human", "needs_review", "review":
		return theme.BadgeWarn.Render("◆"), theme.BadgeWarn.Render("needs review")
	default:
		return theme.BadgeErr.Render("✕"), theme.BadgeErr.Render(st)
	}
}

func collectRunArtifacts(r brain.Run) []brain.Artifact {
	if r.Verdict == nil {
		return nil
	}
	return collectArtifacts(r.Verdict.OutputArtifacts, r.Verdict.ArtifactID, defaultIfEmpty(r.ProjectID, "worker"), "run-")
}

func defaultIfEmpty(s, fallback string) string {
	if t := strings.TrimSpace(s); t != "" {
		return t
	}
	return fallback
}

func formatWorkerSummaryLine(r brain.Run, step *brain.RunStep, now time.Time) string {
	stepNum, phase := r.Steps, strings.TrimSpace(r.Status)
	if step != nil {
		stepNum = max(stepNum, step.Seq)
		phase = defaultIfEmpty(step.Summary, defaultIfEmpty(strings.ReplaceAll(strings.TrimSpace(step.StepName), "_", " "), defaultIfEmpty(step.Phase, phase)))
	}
	parts := appendNonEmpty([]string{"Worker", defaultIfEmpty(r.ProjectID, "cluster")},
		pick(stepNum > 0, fmt.Sprintf("step %d", stepNum), ""),
		pick(phase != "", truncateStr(phase, 28), ""),
		runElapsedLabel(r, now))
	return strings.Join(parts, "  ")
}

// RenderStreamWorkerStrip renders the sleek 1-line Live Cluster Worker Strip above the composer hairline.
func RenderStreamWorkerStrip(theme Theme, active []brain.Run, activeSteps map[string]brain.RunStep, frame, width int, hovered bool, now time.Time) string {
	if len(active) == 0 {
		return ""
	}
	r := active[0]
	var st *brain.RunStep
	if s, ok := activeSteps[r.ID]; ok {
		st = &s
	}
	summary, chevron := formatWorkerSummaryLine(r, st, now), ChevronPulse(frame)
	hint := pick(len(active) > 1, fmt.Sprintf("[%d active │ click or /workers]", len(active)), "[click or /workers]")
	renderLeft := func(txt string) string {
		return pick(hovered, theme.HoverBold.Render(chevron+" "+txt), theme.BadgeInfo.Render(chevron)+" "+theme.AsstLabel.Render(txt))
	}
	left, right := renderLeft(summary), pick(hovered, theme.HoverBold, theme.MetaText).Render(hint)
	availW := max(24, width-2)
	if lipgloss.Width(left)+lipgloss.Width(right)+3 > availW {
		left = renderLeft(truncateStr(summary, max(14, availW-lipgloss.Width(right)-5)))
	}
	if lipgloss.Width(left)+lipgloss.Width(right)+3 > availW {
		return " " + left
	}
	return " " + spreadLine(left, right, availW, 2)
}

type workersGeometry struct {
	boxW, boxH, startX, startY, innerW, leftW, rightW, bodyH, listStartIdx, listEndIdx int
	split                                                                              bool
}

func computeWorkersGeometry(st *WorkerInspectorState, width, height int) workersGeometry {
	boxW, boxH := min(max(36, width-4), 118), min(max(14, height-4), 32)
	innerW, bodyH := max(26, boxW-6), max(4, boxH-8)
	split := innerW >= 70
	leftW, rightW, listRows := innerW, innerW, max(2, bodyH/3)
	if split {
		leftW, rightW, listRows = min(36, max(24, innerW/3)), max(24, innerW-min(36, max(24, innerW/3))-3), bodyH
	}
	st.Cursor = clampSlashIdx(st.Cursor, len(st.Runs))
	startIdx, endIdx := listWindowBounds(len(st.Runs), st.Cursor, listRows)
	return workersGeometry{boxW, boxH, max(0, (width-boxW)/2), max(0, (height-boxH)/2), innerW, leftW, rightW, bodyH, startIdx, endIdx, split}
}

func (st *WorkerInspectorState) selectedRun() *brain.Run {
	if len(st.Runs) == 0 {
		return nil
	}
	st.Cursor = clampSlashIdx(st.Cursor, len(st.Runs))
	return &st.Runs[st.Cursor]
}

// RenderWorkersBox draws the dimmed-backdrop Monolithic Basalt Worker Inspector modal box.
func RenderWorkersBox(theme Theme, st *WorkerInspectorState, frame, width, height int, hoveredTarget string, now time.Time) (string, int) {
	g := computeWorkersGeometry(st, width, height)
	activeCount := 0
	for _, r := range st.Runs {
		if isRunActiveStatus(r.Status) {
			activeCount++
		}
	}
	titleLeft := theme.BadgeInfo.Render(BrandGlyph) + " " + theme.AsstLabel.Render("Cluster Workers") +
		pick(activeCount > 0, "  "+theme.CyanPill.Render(fmt.Sprintf("%d active", activeCount)),
			pick(len(st.Runs) > 0, "  "+theme.MetaText.Render(fmt.Sprintf("%d recent", len(st.Runs))), ""))
	headerLine := spreadLine(titleLeft, theme.MetaText.Render(pick(g.innerW < 64, "↑↓   Esc", "↑↓ run   PgUp/Dn steps   Esc")), g.innerW, 2)

	leftBoxStyle := theme.TextStyle.Width(g.leftW).MaxWidth(g.leftW)
	var leftLines []string
	if len(st.Runs) == 0 {
		leftLines = pick(st.Loading,
			[]string{"  " + theme.MetaText.Render("Loading cluster runs")},
			[]string{"  " + theme.MetaText.Render("No cluster worker runs yet."), "  " + theme.MetaText.Render("Use /run <project> <brief> or ask Pantheon to build.")})
	} else {
		for i := g.listStartIdx; i < g.listEndIdx; i++ {
			r := st.Runs[i]
			glyph, _ := runStatusStyle(theme, r.Status, frame)
			el, mdl := runElapsedLabel(r, now), shortName(r.Model)
			rightMeta := pick(mdl != "" && g.leftW >= 30, truncateStr(mdl, 10)+" "+el, el)
			projLbl := truncateStr(defaultIfEmpty(r.ProjectID, "global"), max(8, g.leftW-lipgloss.Width(rightMeta)-7))
			pad := strings.Repeat(" ", max(1, g.leftW-5-lipgloss.Width(projLbl)-lipgloss.Width(rightMeta)))
			rail, nameSt, metaSt := selectableRowParts(theme, i == st.Cursor, hoveredTarget == fmt.Sprintf("workers:run:%d", i), theme.TextStyle)
			leftLines = append(leftLines, leftBoxStyle.Render(rail+glyph+" "+nameSt.Render(projLbl)+pad+metaSt.Render(rightMeta)))
		}
	}

	rightAll := buildWorkerDetailLines(theme, st, frame, g.rightW, now)
	rightAvailH := pick(g.split, g.bodyH, max(3, g.bodyH-len(leftLines)-1))
	maxStepScroll := max(0, len(rightAll)-rightAvailH)
	st.StepScroll = max(0, min(maxStepScroll, st.StepScroll))
	rightVisible := padLinesTo(slices.Clone(rightAll[min(st.StepScroll, len(rightAll)):min(len(rightAll), st.StepScroll+rightAvailH)]), rightAvailH, "")

	var bodyLines []string
	if g.split {
		leftLines = padLinesTo(leftLines, g.bodyH, strings.Repeat(" ", g.leftW))
		sep := " " + theme.Divider.Render("│") + " "
		rightBoxStyle := theme.TextStyle.Width(g.rightW).MaxWidth(g.rightW)
		for i := 0; i < g.bodyH; i++ {
			bodyLines = append(bodyLines, leftBoxStyle.Render(leftLines[i])+sep+rightBoxStyle.Render(rightVisible[i]))
		}
	} else {
		bodyLines = padLinesTo(append(append(leftLines, theme.Rule(g.innerW)), rightVisible...), g.bodyH, "")[:g.bodyH]
	}

	lines := append(append([]string{headerLine, theme.Rule(g.innerW)}, bodyLines...), theme.Rule(g.innerW), renderWorkersFooter(theme, st, g.innerW))
	return theme.OverlayFrame.Width(g.boxW).Render(strings.Join(lines, "\n")), maxStepScroll
}

func renderWorkersFooter(theme Theme, st *WorkerInspectorState, innerW int) string {
	switch {
	case st.SteerMode:
		prompt := pick(st.SteerImmediate, "Steer now › ", "Steer › ")
		hint := pick(st.SteerImmediate, "Interrupt and steer now (Enter send, Esc cancel)", "Queue steering for next step (Enter send, Esc cancel)")
		return theme.BadgeInfo.Render(prompt) + st.SteerInput + renderGhostCaret(theme) + pick(st.SteerInput == "", theme.MetaText.Render(hint), "")
	case st.CancelConfirm:
		return theme.BadgeErr.Render("Cancel this active worker run?") + "   " + theme.KeyCap.Render("y") + " " + theme.BadgeErr.Render("Confirm") + "   " + theme.KeyCap.Render("Esc") + " " + theme.MetaText.Render("Keep running")
	default:
		selRun := st.selectedRun()
		var acts []string
		capHint := func(k, lbl string) string { return theme.KeyCap.Render(k) + " " + theme.MetaText.Render(lbl) }
		if selRun != nil && isRunActiveStatus(selRun.Status) {
			acts = append(acts, capHint("s", "steer"), capHint("S", "steer now"), capHint("x", "cancel"))
		}
		if selRun != nil && len(collectRunArtifacts(*selRun)) > 0 {
			acts = append(acts, capHint("d", "pull artifact"))
		}
		leftAct := strings.Join(append(acts, capHint("f", "forge"), capHint("r", "refresh")), "   ")
		if strings.TrimSpace(st.StatusNote) != "" {
			return spreadLine(leftAct, theme.BadgeInfo.Render(clampPlainText(st.StatusNote, max(16, innerW-lipgloss.Width(leftAct)-3))), innerW, 2)
		}
		return leftAct
	}
}

// renderRunStepLines formats a Glass-Cockpit vertical Step Rail and steering notes for Workers and Forge.
func renderRunStepLines(theme Theme, steps []brain.RunStep, steers []brain.RunSteer, active bool, frame, width int, now time.Time) []string {
	out := []string{theme.ToolHeader.Render("Step Rail")}
	innerW := max(14, width-6)
	if len(steps) == 0 {
		out = append(out, "  "+pick(active, theme.BadgeInfo.Render(ChevronPulse(frame))+" "+theme.MetaText.Render("Waiting for first worker step"), theme.MetaText.Render("No step records captured for this run")))
	} else {
		for _, step := range steps {
			glyph, _ := runStatusStyle(theme, step.Status, frame)
			name := strings.ReplaceAll(defaultIfEmpty(step.StepName, step.Phase), "_", " ")
			dur := pick(step.ElapsedMs > 0, formatHumanDuration(step.ElapsedMs),
				pick(!step.StartedAt.IsZero() && step.FinishedAt == nil, fmt.Sprintf("%ds", int(max(0, int64(now.Sub(step.StartedAt).Round(time.Second).Seconds())))), ""))
			var metaParts []string
			if step.Phase != "" && !strings.EqualFold(step.Phase, name) {
				metaParts = append(metaParts, step.Phase)
			}
			if step.OutputTokens > 0 {
				metaParts = append(metaParts, fmt.Sprintf("%d tok", step.OutputTokens))
			}
			if rate := SanitizeTokPerSec(step.TokensPerSec); rate > 0 {
				metaParts = append(metaParts, fmt.Sprintf("%.1f t/s", rate))
			}
			if dur != "" {
				metaParts = append(metaParts, dur)
			}
			metaSuffix := pick(len(metaParts) > 0, "  "+theme.MetaText.Render(strings.Join(metaParts, "  ")), "")
			out = append(out, clampPaneLine(fmt.Sprintf("  %s %d. %s%s", glyph, step.Seq, theme.AsstLabel.Render(clampPlainText(name, max(12, width-18))), metaSuffix), width))

			if thinking := strings.TrimSpace(step.Thinking); thinking != "" {
				rail := "     " + theme.Divider.Render("┆") + " "
				tLines := cleanTailLines(thinking, 3)
				for _, tl := range tLines {
					out = append(out, clampPaneLine(rail+theme.FaintItalic.Render(clampPlainText(tl, max(12, innerW-2))), width))
				}
			}
			if sum := strings.TrimSpace(step.Summary); sum != "" {
				out = append(out, clampPaneLine("     "+theme.MetaText.Render(clampPlainText(firstCleanLine(sum), innerW)), width))
			}
			if len(step.FilesTouched) > 0 {
				out = append(out, clampPaneLine("     "+theme.CodeText.Render(clampPlainText(strings.Join(step.FilesTouched, ", "), innerW)), width))
			}
			if stderr := strings.TrimSpace(step.StderrTail); stderr != "" {
				for _, exLn := range cleanTailLines(stderr, 2) {
					out = append(out, clampPaneLine("     "+theme.WarnStyle.Render(clampPlainText(exLn, innerW)), width))
				}
			}
			if stdout := strings.TrimSpace(step.StdoutTail); stdout != "" {
				for _, exLn := range cleanTailLines(stdout, 2) {
					out = append(out, clampPaneLine("     "+theme.MetaText.Render(clampPlainText(exLn, innerW)), width))
				}
			}
		}
	}
	if len(steers) > 0 {
		out = append(out, "", theme.ToolHeader.Render("Steering Notes"))
		for _, sr := range steers {
			msg := clampPlainText(firstCleanLine(sr.Message), max(12, width-28))
			if sr.AppliedAt != nil {
				stepTag := pick(strings.TrimSpace(sr.AppliedStep) != "", " "+theme.MetaText.Render("("+strings.TrimSpace(sr.AppliedStep)+")"), "")
				out = append(out, clampPaneLine("  "+theme.BadgeOK.Render("✓ Applied steer:")+" "+theme.TextStyle.Render(fmt.Sprintf("%q", msg))+stepTag, width))
			} else {
				out = append(out, clampPaneLine("  "+theme.BadgeWarn.Render("Queued steer:")+" "+theme.TextStyle.Render(fmt.Sprintf("%q", msg))+" "+theme.MetaText.Render("(applies next step)"), width))
			}
		}
	}
	return out
}

func cleanTailLines(raw string, maxLines int) []string {
	var nonEmpty []string
	for _, ln := range strings.Split(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"), "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			nonEmpty = append(nonEmpty, sanitizeForgeDisplayText(t))
		}
	}
	if len(nonEmpty) > maxLines && maxLines > 0 {
		return nonEmpty[len(nonEmpty)-maxLines:]
	}
	return nonEmpty
}

func firstCleanLine(raw string) string {
	for _, ln := range strings.Split(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"), "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			return sanitizeForgeDisplayText(t)
		}
	}
	return ""
}

func buildWorkerDetailLines(theme Theme, st *WorkerInspectorState, frame, width int, now time.Time) []string {
	sel := st.selectedRun()
	if sel == nil {
		return []string{theme.MetaText.Render("Select a worker run to inspect its live Step Rail.")}
	}
	_, badge := runStatusStyle(theme, sel.Status, frame)
	el := runElapsedLabel(*sel, now)
	out := []string{theme.AsstLabel.Render(defaultIfEmpty(sel.ProjectID, "global")) + "  " + badge + pick(el != "", "  "+theme.MetaText.Render(el), "")}
	meta := appendNonEmpty(nil, shortName(sel.Model), sel.Role, sel.WorkerDriver,
		pick(sel.OutputTokens > 0 || sel.InputTokens > 0, fmt.Sprintf("%d tok", sel.InputTokens+sel.OutputTokens), ""),
		pick(sel.CostUSD > 0, fmt.Sprintf("$%.4f", sel.CostUSD), ""))
	if len(meta) > 0 {
		out = append(out, theme.MetaText.Render(truncateStr(strings.Join(meta, "  "), width)))
	}

	out = append(out, "")
	out = append(out, renderRunStepLines(theme, st.Steps, st.Steers, isRunActiveStatus(sel.Status), frame, width, now)...)

	if sel.Verdict != nil {
		out = append(out, "", theme.ToolHeader.Render("Verdict"))
		if sel.Verdict.Summary != "" {
			out = append(out, "  "+truncateStr(sanitizeHumanText(sel.Verdict.Summary), max(14, width-3)))
		}
		if sel.Verdict.Error != "" {
			out = append(out, "  "+theme.BadgeErr.Render(truncateStr(sel.Verdict.Error, max(14, width-3))))
		}
		for _, sv := range sel.Verdict.Sensors {
			out = append(out, "  "+renderSensorVerdict(theme, sv, "✕"))
		}
		if arts := collectRunArtifacts(*sel); len(arts) > 0 {
			out = append(out, "", theme.ToolHeader.Render("Artifacts (press d to pull to cwd)"))
			out = append(out, renderArtifactPullRows(theme, arts, width, "", "")...)
		}
	}
	return out
}

func (m Model) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *Model) startBootSplash() { m.bootSplashActive, m.bootSplashStart = true, m.now() }

func (m *Model) scheduleSanctuaryIdleCheck() tea.Cmd {
	idleSec := m.uiCfg.EffectiveSanctuaryIdleSeconds()
	if idleSec <= 0 {
		return nil
	}
	m.idleCheckGen++
	gen, wait := m.idleCheckGen, time.Duration(idleSec)*time.Second
	if !m.lastInputAt.IsZero() {
		if elapsed := m.now().Sub(m.lastInputAt); elapsed > 0 && elapsed < wait {
			wait -= elapsed
		}
	}
	return tea.Tick(max(time.Second, wait), func(time.Time) tea.Msg { return sanctuaryIdleCheckMsg{gen: gen} })
}

func (m Model) enterSanctuary() (tea.Model, tea.Cmd) {
	m.closeAllOverlays()
	m.sanctuaryActive = true
	return m, m.ensureAnimTick()
}

func (m Model) clearStreamCanvas() (tea.Model, tea.Cmd) {
	m.closeAllOverlays()
	m.activeTab, m.items, m.selection = TabStream, nil, TextSelection{}
	m.resetExpandedStates()
	if m.inlineImagesEnabled {
		m.statusReporter.ClearKittyImages()
	}
	m.composer.Focus()
	m.refreshViewportContent()
	return m, batchNonNil(m.ensureAnimTick(), m.setNotice("canvas cleared (history preserved)", 3*time.Second))
}

func (m Model) activeWorkerRuns() []brain.Run {
	seen := make(map[string]bool)
	var active []brain.Run
	for _, list := range [][]brain.Run{m.workers.Runs, m.recentRuns()} {
		for _, r := range list {
			if r.ID != "" && !seen[r.ID] && isRunActiveStatus(r.Status) {
				seen[r.ID], active = true, append(active, r)
			}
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
	m.workers.Runs = append(active, rest...)
	if idx := slices.IndexFunc(m.workers.Runs, func(r brain.Run) bool { return r.ID == prevSelected }); idx >= 0 {
		m.workers.Cursor = idx
	} else {
		m.workers.Cursor = clampSlashIdx(m.workers.Cursor, len(m.workers.Runs))
	}
}

func (m *Model) scheduleWorkerPoll() tea.Cmd {
	if m.realtimeConnected {
		return nil
	}
	m.workerPollGen++
	return tickSeqAfter("worker_poll", m.workerPollGen, 60*time.Second)
}

func (m Model) cmdFetchWorkerRuns() tea.Cmd {
	if m.client == nil {
		return nil
	}
	return apiKeyCmd[[]brain.Run](m.client, 15*time.Second, http.MethodGet, "/api/v1/runs", nil, "runs")
}

func (m Model) cmdFetchWorkerDetail(runID string) tea.Cmd {
	id := strings.TrimSpace(runID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		steps, steers, err := client.FetchRunSteps(ctx, id)
		return workerDetailLoadedMsg{runID: id, steps: steps, steers: steers, err: err}
	})
}

func (m Model) cmdWorkerSteer(runID, message string, immediate bool) tea.Cmd {
	if m.client == nil || strings.TrimSpace(runID) == "" {
		return nil
	}
	client := m.client
	note := pick(immediate, "✓ Steering interrupt sent", "✓ Steering note queued")
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		err := client.SteerRunImmediate(ctx, runID, message, immediate)
		return workerActionDoneMsg{note: note, err: err, refreshRuns: false, refreshSteps: true, runID: runID}
	})
}

func (m Model) cmdWorkerPost(runID, suffix string, body any, note string, refreshRuns bool) tea.Cmd {
	if m.client == nil || strings.TrimSpace(runID) == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		err := client.post(ctx, "/api/v1/runs/"+url.PathEscape(runID)+suffix, body)
		return workerActionDoneMsg{note: note, err: err, refreshRuns: refreshRuns, refreshSteps: true, runID: runID}
	})
}

func (m Model) cmdPullArtifactsToCwd(arts []brain.Artifact, target string) tea.Cmd {
	if m.client == nil || len(arts) == 0 {
		return nil
	}
	client, copied := m.client, slices.Clone(arts)
	return withTimeoutCmd(60*time.Second, func(ctx context.Context) tea.Msg {
		var savedNames []string
		for _, a := range copied {
			fname := defaultIfEmpty(a.Filename, "artifact-"+strings.TrimPrefix(strings.TrimSpace(a.ID), "artifact://"))
			savedPath, _, err := client.DownloadArtifact(ctx, a.ID, UniqueCwdDownloadDest(fname))
			if err != nil {
				return artifactPulledMsg{err: err, target: target}
			}
			savedNames = append(savedNames, filepath.Base(savedPath))
		}
		return artifactPulledMsg{filenames: savedNames, target: target}
	})
}

func (m Model) openWorkersOverlay(focusRunID string) (tea.Model, tea.Cmd) {
	m.closeAllOverlays()
	m.peek.Open, m.workers.Open = false, true
	m.workers.SteerMode, m.workers.SteerImmediate, m.workers.SteerInput, m.workers.CancelConfirm, m.workers.StepScroll, m.workers.StatusNote = false, false, "", false, 0, ""
	if len(m.workers.Runs) == 0 && len(m.recentRuns()) > 0 {
		m.mergeWorkerRuns(m.recentRuns())
	}
	if focus := strings.TrimSpace(focusRunID); focus != "" {
		m.workers.SelectedRunID = focus
		if idx := slices.IndexFunc(m.workers.Runs, func(r brain.Run) bool { return r.ID == focus }); idx >= 0 {
			m.workers.Cursor = idx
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
	return m, batchNonNil(append(cmds, m.ensureAnimTick())...)
}

func (m Model) selectWorkerCursor() (tea.Model, tea.Cmd) {
	m.workers.StepScroll, m.workers.StatusNote = 0, ""
	if sel := m.workers.selectedRun(); sel != nil {
		m.workers.SelectedRunID, m.workers.Steps, m.workers.Steers = sel.ID, nil, nil
		return m, m.cmdFetchWorkerDetail(sel.ID)
	}
	return m, nil
}

func (m Model) handleWorkersKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(msg.Runes) > 0 && isLeakedMouseSequence(msg.Runes) {
		return m, nil
	}
	key := msg.String()
	if m.workers.SteerMode {
		switch msg.Type {
		case tea.KeyEsc:
			m.workers.SteerMode, m.workers.SteerImmediate, m.workers.SteerInput = false, false, ""
		case tea.KeyEnter:
			note := strings.TrimSpace(m.workers.SteerInput)
			immediate := m.workers.SteerImmediate
			m.workers.SteerMode, m.workers.SteerImmediate, m.workers.SteerInput = false, false, ""
			if note != "" {
				if sel := m.workers.selectedRun(); sel != nil {
					m.workers.StatusNote = pick(immediate, "Sending immediate steer", "Sending steering note")
					return m, m.cmdWorkerSteer(sel.ID, note, immediate)
				}
			}
		default:
			editLineInput(&m.workers.SteerInput, msg)
		}
		return m, nil
	}
	if m.workers.CancelConfirm {
		switch key {
		case "y", "Y", "enter":
			m.workers.CancelConfirm = false
			if sel := m.workers.selectedRun(); sel != nil {
				m.workers.StatusNote = "Cancelling worker run"
				return m, m.cmdWorkerPost(sel.ID, "/cancel", map[string]any{"reason": "cancelled from TUI"}, "✓ Cancelled worker run", true)
			}
		case "n", "N", "esc":
			m.workers.CancelConfirm = false
		}
		return m, nil
	}

	w, h := m.dims()
	if dir := listNavDir(key); dir != 0 {
		if m.stepListCursor(&m.workers.Cursor, dir, len(m.workers.Runs)) {
			return m.selectWorkerCursor()
		}
		return m, nil
	}
	switch key {
	case "esc", "q":
		m.workers.Open = false
	case "pgup", "[", "pgdown", "]":
		dir := pick(key == "pgup" || key == "[", -1, 1)
		_, maxS := RenderWorkersBox(m.theme, &m.workers, m.animFrame, w, h, m.hoveredTarget, m.now())
		m.scrollOverlay(&m.workers.StepScroll, dir*6, maxS, dir)
	case "s", "S", "x":
		if sel := m.workers.selectedRun(); sel != nil && isRunActiveStatus(sel.Status) {
			m.workers.SteerMode, m.workers.SteerImmediate, m.workers.SteerInput, m.workers.CancelConfirm = key == "s" || key == "S", key == "S", "", key == "x"
		} else {
			m.workers.StatusNote = pick(key == "s" || key == "S", "Only active runs can be steered", "Selected run is not active")
		}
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
	case "f":
		if sel := m.workers.selectedRun(); sel != nil {
			if idx := slices.IndexFunc(m.forgeChanges, func(ch brain.ForgeChange) bool { return ch.RunID != "" && ch.RunID == sel.ID }); idx >= 0 {
				m.forgeIdx = idx
				m.forgeScroll = 0
			}
		}
		m.workers.Open = false
		return m.switchTab(TabForge, false)
	case "r":
		m.workers.StatusNote = "Refreshing runs"
		var det tea.Cmd
		if sel := m.workers.selectedRun(); sel != nil {
			det = m.cmdFetchWorkerDetail(sel.ID)
		}
		return m, batchNonNil(m.cmdFetchWorkerRuns(), det)
	}
	return m, nil
}

func (m Model) workerRowAt(x, y, w, h int) (idx int, insideBox bool) {
	g := computeWorkersGeometry(&m.workers, w, h)
	if x < g.startX || x >= g.startX+g.boxW || y < g.startY || y >= g.startY+g.boxH {
		return -1, false
	}
	bodyY, innerX, railW := y-(g.startY+4), x-(g.startX+3), pick(g.split, g.leftW, g.innerW)
	if innerX >= 0 && innerX < railW && bodyY >= 0 && bodyY < (g.listEndIdx-g.listStartIdx) {
		if row := g.listStartIdx + bodyY; row >= 0 && row < len(m.workers.Runs) {
			return row, true
		}
	}
	return -1, true
}
