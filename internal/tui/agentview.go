package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
)

// The agent view is a read only transcript of one agent in the chat renderer. It has no
// composer: words typed in the Stream already reach the work. Tool calls are one line each,
// a failure keeps one diagnostic line, evidence sits under the line it belongs to, and
// helper agents are one line that Enter opens nested.

type agentFrame struct {
	id   string
	yoff int
}

// agentStepWords names a tool in one short word. The tool itself keeps its own name when
// it has no word here.
var agentStepWords = map[string]string{
	"write_file": "write", "edit_file": "edit", "read_file": "read", "search": "search", "list_files": "list",
	"find_files": "find", "spot": "spot", "read_output": "read", "git_diff": "diff", "tools": "tools",
	"shell": "run", "run": "run", "bash": "run", "exec": "run", "run_sensors": "check", "publish_preview": "page", "preview": "page",
	"ask_advisor": "advise", "ask_user": "ask", "fork_agent": "helper", "code": "code", "finish": "finish",
}

// agentTool is the tool of a step and the rest of its summary. A tool step of an agent is
// named by turn and position, so the tool is the first word of its summary.
func agentTool(st brain.RunStep) (tool, rest string) {
	if strings.HasPrefix(st.StepName, "agent_tools") {
		first, rest, _ := strings.Cut(strings.TrimSpace(st.Summary), " ")
		return strings.ToLower(first), strings.TrimSpace(rest)
	}
	return strings.ToLower(strings.TrimSpace(st.StepName)), strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(st.Summary), st.StepName))
}

func agentStepWord(st brain.RunStep) string {
	switch st.Phase {
	case "verify":
		return "check"
	case "finish":
		return "done"
	case "sandbox":
		return "setup"
	case "deploy":
		return "deploy"
	}
	name, _ := agentTool(st)
	if w, ok := agentStepWords[name]; ok {
		return w
	}
	return clipText(defaultIfEmpty(name, defaultIfEmpty(st.Phase, "step")), 7)
}

// agentStepCarriesSummary reports whether a phase renders as a step line labeled by its
// Summary instead of by a tool name. Verify, finish, sandbox and deploy are work steps.
func agentStepCarriesSummary(phase string) bool {
	switch phase {
	case "verify", "finish", "sandbox", "deploy":
		return true
	}
	return false
}

func formatTokens(n int) string {
	switch {
	case n <= 0:
		return ""
	case n < 1000:
		return fmt.Sprintf("%d tokens", n)
	default:
		return fmt.Sprintf("%.1fk tokens", float64(n)/1000)
	}
}

// agentStateWord is the one word for the state of an agent.
func agentStateWord(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "queued", "claimed", "pending", "active", "":
		return "working"
	case "waiting", "waiting_human":
		return "waiting"
	case "succeeded", "done", "completed", "ready":
		return "done"
	case "failed", "error", "timed_out":
		return "failed"
	case "cancelled":
		return "stopped"
	}
	return status
}

func (m Model) agentStatus() string {
	if m.focusedAgentDetail != nil && m.focusedAgentDetail.Agent.Status != "" {
		return m.focusedAgentDetail.Agent.Status
	}
	if m.focusedAgent != nil {
		return m.focusedAgent.Status
	}
	return ""
}

func (m Model) agentTimer() string {
	ag := m.focusedAgent
	if ag == nil || ag.StartedAt.IsZero() {
		return ""
	}
	end := m.now()
	if ag.FinishedAt != nil {
		end = *ag.FinishedAt
	}
	return formatLiveTimer(end.Sub(ag.StartedAt))
}

func (m Model) agentTokens() int {
	if d := m.focusedAgentDetail; d != nil && d.Result != nil && d.Result.InputTokens+d.Result.OutputTokens > 0 {
		return d.Result.InputTokens + d.Result.OutputTokens
	}
	if ch := m.forgeChangeForRun(m.focusedAgentID); ch != nil {
		if row, ok := m.forgeMeta[ch.ID]; ok && row.Tokens > 0 {
			return row.Tokens
		}
	}
	total := 0
	if d := m.focusedAgentDetail; d != nil {
		for _, st := range d.Steps {
			total += st.OutputTokens
		}
	}
	return total
}

// agentHeaderLines are the pinned top rows: where it belongs and its state, then who works
// on it with the model and tokens. One row when the pane is short.
func (m Model) agentHeaderLines(width int, rows int) []string {
	theme := m.theme
	title, id := "", ""
	if ch := m.forgeChangeForRun(m.focusedAgentID); ch != nil {
		id, title = ch.QualifiedDisplayID(), forgeDisplayTitle(*ch)
	}
	name := m.focusedAgentName
	if name == "" {
		name = "agent"
	}
	back := theme.CyanPill.Render("‹") + " "
	state := agentStateWord(m.agentStatus())
	stateSt := pick(state == "waiting", theme.AmberPill, pick(state == "failed", theme.BadgeErr, pick(state == "working", theme.CyanPill, theme.MetaText)))
	right := stateSt.Render(strings.TrimSpace(state + " " + m.agentTimer()))
	left := strings.Join(appendNonEmpty(nil, id, pick(rows > 1, title, "")), " · ")
	if left == "" || rows == 1 {
		left, name = strings.Join(appendNonEmpty(nil, left, name), " · "), ""
	}
	row1 := rowWithRight(" "+back+theme.AsstLabel.Render(clipText(left, max(10, width-lipglossWidth(right)-6))), right+" ", width)
	if rows < 2 {
		return []string{row1}
	}
	model := shortName(m.agentModel())
	meta := strings.Join(appendNonEmpty(nil, model, formatTokens(m.agentTokens())), " · ")
	row2 := rowWithRight("   "+theme.MetaText.Render(clipText(name, max(8, width-lipglossWidth(meta)-8))), theme.MetaText.Render(meta)+" ", width)
	return []string{row1, row2}
}

func lipglossWidth(s string) int { return ansi.StringWidth(s) }

func (m Model) agentModel() string {
	if m.focusedAgentDetail != nil && m.focusedAgentDetail.Agent.Model != "" {
		return m.focusedAgentDetail.Agent.Model
	}
	if m.focusedAgent != nil {
		return m.focusedAgent.Model
	}
	return ""
}

// agentHelpers are the helper agents of the agent in view, oldest first.
func (m Model) agentHelpers() []V2Agent {
	var out []V2Agent
	for _, ag := range m.agents {
		if ag.ParentID != "" && strings.EqualFold(ag.ParentID, m.focusedAgentID) {
			out = append(out, ag)
		}
	}
	slices.SortStableFunc(out, func(a, b V2Agent) int { return a.StartedAt.Compare(b.StartedAt) })
	return out
}

func (m Model) agentStepCount() int {
	if m.focusedAgentDetail == nil {
		return 0
	}
	return len(m.focusedAgentDetail.Steps) + len(m.agentHelpers())
}

// agentNewSteps counts steps that arrived while the view was paused above the end.
func (m Model) agentNewSteps() int {
	if m.viewport.AtBottom() {
		return 0
	}
	return max(0, m.agentStepCount()-m.agentSeen)
}

type agentEntry struct {
	at    time.Time
	lines []string
}

// stripUntrustedFences drops <<UNTRUSTED_OUTPUT ...>> and <<END_UNTRUSTED_OUTPUT ...>>
// lines so diagnostics and expanded tool outputs show the real message instead of a nonce.
func stripUntrustedFences(s string) string {
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "<<UNTRUSTED_OUTPUT") || strings.HasPrefix(t, "<<END_UNTRUSTED_OUTPUT") {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// stepSensorFailed detects when a run_sensors tool call succeeded at the transport layer
// but reported one or more failing sensors ("All sensors passed: false"). The verdict is
// the first non-empty line of the output, so a later mention of the phrase never counts.
func stepSensorFailed(st brain.RunStep) bool {
	if agentStepWord(st) != "check" {
		return false
	}
	return firstNonEmptyLine(stripUntrustedFences(st.StdoutTail)) == "All sensors passed: false"
}

// firstNonEmptyLine is the first line with content after trimming each line.
func firstNonEmptyLine(s string) string {
	for line := range strings.SplitSeq(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

// stepDiagnostic extracts up to maxLines meaningful diagnostic lines from a failed step.
func stepDiagnostic(st brain.RunStep, maxLines int) []string {
	raw := firstNonEmptyString(stripUntrustedFences(st.StderrTail), stripUntrustedFences(st.StdoutTail), strings.TrimSpace(st.Detail))
	if raw == "" {
		return nil
	}
	var all []string
	for line := range strings.SplitSeq(raw, "\n") {
		t := strings.TrimSpace(line)
		if t == "" || t == "All sensors passed: false" {
			continue
		}
		all = append(all, t)
	}
	if len(all) == 0 {
		return nil
	}
	// Prefer failing sensor lines or explicit error lines first.
	var picked []string
	for _, l := range all {
		low := strings.ToLower(l)
		if strings.Contains(low, "failed") || strings.Contains(low, "error") || strings.Contains(low, "panic") || strings.Contains(low, "timeout") || strings.Contains(low, "deadline") {
			picked = append(picked, l)
			if len(picked) >= maxLines {
				return picked
			}
		}
	}
	if len(picked) > 0 {
		return picked
	}
	if len(all) > maxLines {
		return all[len(all)-maxLines:]
	}
	return all
}

// agentStepLines renders one tool call, with cleaned failure diagnostics underneath and full
// output when the user toggles Ctrl+O (details).
func (m Model) agentStepLines(st brain.RunStep, width int) []string {
	theme := m.theme
	failed := strings.EqualFold(st.Status, "failed") || strings.EqualFold(st.Status, "error") || stepSensorFailed(st)
	running := slices.Contains([]string{"running", "pending", ""}, strings.ToLower(strings.TrimSpace(st.Status)))
	glyph := pick(failed, theme.BadgeErr.Render("×"), pick(running, theme.CyanPill.Render("○"), theme.BadgeOK.Render("✓")))
	word := agentStepWord(st)
	_, label := agentTool(st)
	if agentStepCarriesSummary(st.Phase) {
		label = strings.TrimSpace(st.Summary)
	}
	if label == "" && len(st.FilesTouched) > 0 {
		label = st.FilesTouched[0]
	}
	right := ""
	switch {
	case running:
		right = ""
	case st.ElapsedMs > 0:
		right = formatDurationMs(st.ElapsedMs)
	}
	left := fmt.Sprintf("   %s %s %s", glyph, theme.MetaText.Render(fmt.Sprintf("%-6s", word)), theme.TextStyle.Render(clipText(singleLine(label, 200), max(10, width-lipglossWidth(right)-16))))
	lines := []string{rowWithRight(left, theme.MetaText.Render(right)+" ", width)}
	if m.toolsExpanded {
		body := firstNonEmptyString(stripUntrustedFences(st.StdoutTail), stripUntrustedFences(st.StderrTail), strings.TrimSpace(st.Detail))
		if body != "" {
			bodyLines := strings.Split(body, "\n")
			capLines := min(len(bodyLines), 24)
			for _, bl := range bodyLines[:capLines] {
				lines = append(lines, "     "+theme.MetaText.Render(clipText(bl, max(10, width-8))))
			}
			if len(bodyLines) > capLines {
				lines = append(lines, "     "+theme.MetaText.Render(fmt.Sprintf("+%d more lines", len(bodyLines)-capLines)))
			}
		}
		return lines
	}
	if failed {
		for _, diag := range stepDiagnostic(st, 3) {
			lines = append(lines, "     "+theme.MetaText.Render(clipText(singleLine(diag, 200), max(10, width-8))))
		}
	}
	return lines
}

// wrapHard splits a long unbroken token such as a URL into chunks of at most maxW cells so
// terminals without OSC 8 still show every character without clipping.
func wrapHard(s string, maxW int) []string {
	if maxW <= 0 || ansi.StringWidth(s) <= maxW {
		return []string{s}
	}
	var out []string
	var cur strings.Builder
	curW := 0
	for _, r := range s {
		rw := ansi.StringWidth(string(r))
		if curW > 0 && curW+rw > maxW {
			out = append(out, cur.String())
			cur.Reset()
			curW = 0
		}
		cur.WriteRune(r)
		curW += rw
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// helperLines are the one line of a helper agent, with its latest step under it.
func (m Model) agentHelperLines(ag V2Agent, selected bool, width int) []string {
	theme := m.theme
	state := agentStateWord(ag.Status)
	timer := ""
	if !ag.StartedAt.IsZero() {
		end := m.now()
		if ag.FinishedAt != nil {
			end = *ag.FinishedAt
		}
		timer = formatLiveTimer(end.Sub(ag.StartedAt))
	}
	right := pick(state == "working", theme.CyanPill, theme.MetaText).Render(strings.TrimSpace(state + " " + timer))
	gutter := pick(selected, theme.CyanPill.Render(">"), " ")
	head := agentDisplayName(ag) + pick(ag.Model != "", " · "+shortName(ag.Model), "")
	lines := []string{rowWithRight(gutter+" "+theme.TextStyle.Render("↳ "+clipText(head, max(10, width-lipglossWidth(right)-8))), right+" ", width)}
	if s := strings.TrimSpace(ag.LatestStepSummary); s != "" {
		lines = append(lines, "   "+theme.MetaText.Render("○ "+clipText(singleLine(s, 120), max(10, width-8))))
	}
	return lines
}

// focusedAgentDocument is the transcript: the request, the steps in order with their
// narration, evidence under the step it belongs to, and the helpers where they started.
func (m Model) focusedAgentDocument(width int) string {
	theme := m.theme
	var lines []string
	if ag := m.focusedAgent; ag != nil {
		if intent := strings.TrimSpace(firstNonEmptyString(ag.Intent, ag.Purpose)); intent != "" {
			for _, wl := range wrapPlainLines(intent, max(20, width-6)) {
				lines = append(lines, " "+theme.UserEdgeAccent+" "+theme.AsstLabel.Render(wl))
			}
			lines = append(lines, "")
		}
	}
	detail := m.focusedAgentDetail
	if detail == nil {
		return strings.Join(append(lines, " "+theme.MetaText.Render("Opening the transcript")), "\n")
	}
	var entries []agentEntry
	steps := slices.Clone(detail.Steps)
	slices.SortStableFunc(steps, func(a, b brain.RunStep) int { return a.Seq - b.Seq })
	evidenceAt := -1
	for i, st := range steps {
		if st.Phase == "generate" {
			narration := strings.TrimSpace(st.StdoutTail)
			if narration == "" && strings.TrimSpace(st.Summary) != "" && !strings.HasPrefix(st.Summary, "Agent turn complete") && st.Summary != "Reasoning on implementation" && st.Summary != "Running agent model turn" {
				narration = strings.TrimSpace(st.Summary)
			}
			if narration != "" {
				narrStyle := lipgloss.NewStyle().Foreground(theme.MetaText.GetForeground()).Italic(true)
				wrapped := wrapPlainLines(narration, max(20, width-6))
				if !m.toolsExpanded && len(wrapped) > 4 {
					wrapped = wrapped[:4]
				}
				var nl []string
				for _, wl := range wrapped {
					nl = append(nl, "   "+narrStyle.Render(wl))
				}
				entries = append(entries, agentEntry{st.StartedAt, append(nl, "")})
			}
			continue
		}
		if st.Phase != "tool" && st.Phase != "" && !agentStepCarriesSummary(st.Phase) {
			continue
		}
		entries = append(entries, agentEntry{st.StartedAt, m.agentStepLines(st, width)})
		if w := agentStepWord(st); w == "check" || w == "page" || strings.EqualFold(st.Status, "failed") || stepSensorFailed(st) {
			evidenceAt = len(entries) - 1
		}
		_ = i
	}
	for _, ev := range detail.Events {
		if ev.Kind == brain.EventAgentSteered {
			fields := v2EventFields(V2Event{Data: ev.Data})
			msg := firstNonEmptyString(decodeStringField(fields, "message"), decodeStringField(fields, "steer"))
			if msg != "" {
				entries = append(entries, agentEntry{ev.CreatedAt, []string{"", " " + theme.UserEdgeAccent + " " + theme.AsstLabel.Render(clipText(singleLine(msg, 200), max(12, width-6))), ""}})
			}
		}
	}
	if ev := m.agentEvidenceLines(width); len(ev) > 0 {
		if evidenceAt >= 0 && evidenceAt < len(entries) {
			entries[evidenceAt].lines = append(entries[evidenceAt].lines, ev...)
		} else {
			entries = append(entries, agentEntry{time.Now(), ev})
		}
	}
	for _, q := range m.questionsOf(m.focusedAgentID) {
		qLines := []string{"", "   " + theme.AmberPill.Render("◆ "+clipText(q.Title, max(12, width-8)))}
		if q.Default != "" {
			qLines = append(qLines, "     "+theme.MetaText.Render(clipText("continuing with "+q.Default+" · return to Stream to answer", max(12, width-8))))
		}
		entries = append(entries, agentEntry{q.OpenedAt, qLines})
	}
	helpers := m.agentHelpers()
	for i, h := range helpers {
		entries = append(entries, agentEntry{h.StartedAt, append([]string{""}, m.agentHelperLines(h, i == m.agentHelperIdx, width)...)})
	}
	slices.SortStableFunc(entries, func(a, b agentEntry) int {
		if a.at.IsZero() || b.at.IsZero() {
			return 0
		}
		return a.at.Compare(b.at)
	})
	for _, e := range entries {
		lines = append(lines, e.lines...)
	}
	if r := detail.Result; r != nil && !isAgentActiveStatus(r.Status) && r.Error != "" {
		lines = append(lines, "", "   "+theme.BadgeErr.Render("× ")+theme.TextStyle.Render(clipText(singleLine(r.Error, 240), max(12, width-8))))
	}
	if len(entries) == 0 {
		lines = append(lines, " "+theme.MetaText.Render("Waiting for the first step"))
	}
	return strings.Join(lines, "\n")
}

// agentEvidenceLines are the preview link and its screenshot. Without OSC 8 the full URL
// wraps and is never clipped.
func (m Model) agentEvidenceLines(width int) []string {
	var lines []string
	for _, p := range m.focusedAgentPreviews() {
		display := defaultIfEmpty(strings.TrimSpace(p.URL), pick(p.AgentID != "", "/preview/"+p.AgentID+"/", ""))
		if display == "" {
			continue
		}
		resolved := resolvePreviewURL(m.baseURL(), display)
		for _, part := range wrapHard(resolved, max(20, width-7)) {
			lines = append(lines, "     "+FormatOSC8Link(resolved, part))
		}
		if artID := strings.TrimSpace(firstNonEmptyString(p.ArtifactID, m.focusedScreenshotArtifactID())); artID != "" {
			art := previewImage(artID)
			if img := renderAttachmentImages(m.theme, []brain.Artifact{art}, width, m.inlineImagesEnabled, m.kittyCache); img != "" {
				lines = append(lines, indentBlock(img, "     "))
			}
		}
	}
	return lines
}

func (m Model) agentURL() string {
	for _, p := range m.focusedAgentPreviews() {
		if u := resolvePreviewURL(m.baseURL(), p.URL); u != "" {
			return u
		}
	}
	if idx := m.runCardItemIdx(m.focusedAgentID); idx >= 0 {
		v := m.resolveRunCard(*m.items[idx].RunCard)
		return defaultIfEmpty(v.PreviewURL, m.liveURL(v.SpaceID))
	}
	if m.focusedAgent != nil {
		return m.liveURL(m.focusedAgent.SpaceID)
	}
	return ""
}

func (m Model) handleAgentAction(action string) (tea.Model, tea.Cmd) {
	helpers := m.agentHelpers()
	switch action {
	case "follow", "latest":
		m.viewport.GotoBottom()
		m.agentSeen = m.agentStepCount()
	case "top":
		m.viewport.GotoTop()
	case "line_up":
		m.viewport.LineUp(1)
	case "line_down":
		m.viewport.LineDown(1)
	case "scroll_up":
		m.viewport.HalfViewUp()
	case "page_down", "scroll_down":
		m.viewport.HalfViewDown()
	case "next", "prev":
		if len(helpers) > 0 {
			m.agentHelperIdx = (m.agentHelperIdx + pick(action == "next", 1, -1) + len(helpers)) % len(helpers)
			m.refreshViewportContent()
		}
	case "open":
		if len(helpers) > 0 {
			return m.diveAgent(helpers[min(m.agentHelperIdx, len(helpers)-1)])
		}
	case "open_url":
		if u := m.agentURL(); u != "" {
			return m.openClickedLink(LinkHit{Target: u, Kind: "url"})
		}
	case "details":
		m.toggleAllToolsExpanded()
		m.refreshViewportContent()
	case "undo", "land":
		return m.runCardAction(m.focusedAgentID, action)
	}
	if m.viewport.AtBottom() {
		m.agentSeen = m.agentStepCount()
	}
	return m, nil
}
