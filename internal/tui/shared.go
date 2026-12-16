package tui

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
)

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

func defaultIfEmpty(s, fallback string) string {
	if t := strings.TrimSpace(s); t != "" {
		return t
	}
	return fallback
}

// sentenceCase starts a notice with a capital letter, so every notice reads as one
// sentence.
func sentenceCase(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return strings.ToUpper(string(r[0])) + string(r[1:])
}

func formatWorkerSummaryLine(r brain.Run, step *brain.RunStep, now time.Time) string {
	stepNum, phase := r.Steps, strings.TrimSpace(r.Status)
	if step != nil {
		stepNum = max(stepNum, step.Seq)
		phase = defaultIfEmpty(step.Summary, defaultIfEmpty(strings.ReplaceAll(strings.TrimSpace(step.StepName), "_", " "), defaultIfEmpty(step.Phase, phase)))
	}
	parts := appendNonEmpty([]string{"Worker", defaultIfEmpty(r.ProjectID, "cluster")},
		pick(stepNum > 0, fmt.Sprintf("step %d", stepNum), ""),
		pick(phase != "", clipText(phase, 28), ""),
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
	hint := pick(len(active) > 1, fmt.Sprintf("%d running  ⇧Tab open", len(active)), "⇧Tab open")
	renderLeft := func(txt string) string {
		return pick(hovered, theme.HoverBold.Render(chevron+" "+txt), theme.BadgeInfo.Render(chevron)+" "+theme.AsstLabel.Render(txt))
	}
	left, right := renderLeft(summary), pick(hovered, theme.HoverBold, theme.MetaText).Render(hint)
	availW := max(24, width-2)
	if lipgloss.Width(left)+lipgloss.Width(right)+3 > availW {
		left = renderLeft(clipText(summary, max(14, availW-lipgloss.Width(right)-5)))
	}
	if lipgloss.Width(left)+lipgloss.Width(right)+3 > availW {
		return " " + left
	}
	return " " + spreadLine(left, right, availW, 2)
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

func (m Model) clearStreamCanvas() (tea.Model, tea.Cmd) {
	m.closeAllOverlays()
	m.activeTab, m.items, m.selection = TabStream, nil, TextSelection{}
	m.resetExpandedStates()
	if m.inlineImagesEnabled {
		m.statusReporter.ClearKittyImages()
	}
	m.composer.Focus()
	m.refreshViewportContent()
	return m, batchNonNil(m.ensureAnimTick(), m.setNotice("Canvas cleared, history preserved", 3*time.Second))
}

func (m Model) activeWorkerRuns() []brain.Run {
	seen := make(map[string]bool)
	var active []brain.Run
	for _, list := range [][]brain.Run{m.runs, m.recentRuns()} {
		for _, r := range list {
			if r.ID != "" && !seen[r.ID] && isRunActiveStatus(r.Status) {
				seen[r.ID], active = true, append(active, r)
			}
		}
	}
	return active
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

// openForgeOnRun switches to the Forge and selects the change produced by runID when it is known.
func (m Model) openForgeOnRun(runID string) (tea.Model, tea.Cmd) { return m.openForgeOnChange(runID) }
