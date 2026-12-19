package tui

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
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
	m.items, m.selection = nil, TextSelection{}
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
