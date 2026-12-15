package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/localai"
)

const (
	ghostLRUMaxEntries         = 32
	ghostLRUTTL                = 60 * time.Second
	ghostCaretGlyph            = "▏"
	defaultComposerPlaceholder = "Message Pantheon"
)

type ghostCacheEntry struct {
	key, suffix string
	expiresAt   time.Time
}

type ghostLRU struct{ entries []ghostCacheEntry }

func ghostCacheKey(scope string, mode ComposerMode, prefix string) string {
	return scope + "\x00" + composerModeString(mode) + "\x00" + prefix
}

func (c *ghostLRU) Get(key string, now time.Time) (string, bool) {
	for i := len(c.entries) - 1; i >= 0; i-- {
		if c.entries[i].key != key {
			continue
		}
		ent := c.entries[i]
		if !now.Before(ent.expiresAt) {
			c.entries = append(c.entries[:i], c.entries[i+1:]...)
			return "", false
		}
		if i < len(c.entries)-1 {
			copy(c.entries[i:], c.entries[i+1:])
			c.entries[len(c.entries)-1] = ent
		}
		return ent.suffix, true
	}
	return "", false
}

func (c *ghostLRU) Put(key, suffix string, now time.Time) {
	if key == "" || suffix == "" {
		return
	}
	c.entries = slices.DeleteFunc(c.entries, func(e ghostCacheEntry) bool { return e.key == key })
	c.entries = append(c.entries, ghostCacheEntry{key, suffix, now.Add(ghostLRUTTL)})
	if len(c.entries) > ghostLRUMaxEntries {
		c.entries = c.entries[len(c.entries)-ghostLRUMaxEntries:]
	}
}

func nextWordFromSuffix(suffix string) (accepted, rest string) {
	runes, i := []rune(suffix), 0
	for i < len(runes) && unicode.IsSpace(runes[i]) {
		i++
	}
	for i < len(runes) && !unicode.IsSpace(runes[i]) {
		i++
	}
	if i == 0 {
		return "", suffix
	}
	return string(runes[:i]), string(runes[i:])
}

func localGhostMatch(prefix string, history []string, projects []brain.Project) string {
	if prefix == "" || strings.Contains(prefix, "\n") {
		return ""
	}
	lowerPrefix := strings.ToLower(prefix)
	if strings.HasPrefix(lowerPrefix, "/in ") {
		if partial := prefix[4:]; partial != "" && !strings.ContainsAny(partial, " \t") {
			lp := strings.ToLower(partial)
			for _, p := range projects {
				if len(p.ID) > len(partial) && strings.HasPrefix(strings.ToLower(p.ID), lp) {
					return p.ID[len(partial):]
				}
			}
		}
		return ""
	}
	if trimmed := strings.TrimSpace(prefix); len(trimmed) < 2 || strings.HasPrefix(trimmed, "/") {
		return ""
	}
	for i := len(history) - 1; i >= 0; i-- {
		if h := history[i]; !strings.Contains(h, "\n") && len(h) > len(prefix) && strings.HasPrefix(strings.ToLower(h), lowerPrefix) {
			suffix := h[len(prefix):]
			if r := []rune(suffix); len(r) > 120 {
				return string(r[:120])
			}
			return suffix
		}
	}
	return ""
}

func composerContentWidth(width int) int { return max(10, pick(width > 0, width, 80)-3) }

func wrapComposerLines(val string, contentW int) []string {
	if contentW < 1 {
		contentW = 10
	}
	if val == "" {
		return []string{""}
	}
	var out []string
	for p := range strings.SplitSeq(val, "\n") {
		if p == "" || lipgloss.Width(p) <= contentW {
			out = append(out, p)
			continue
		}
		runes := []rune(p)
		var cur []rune
		curW, lastSpace, trailingBreak := 0, -1, false
		for i, r := range runes {
			rw := lipgloss.Width(string(r))
			if curW+rw > contentW && len(cur) > 0 {
				if r == ' ' {
					out, cur, curW, lastSpace, trailingBreak = append(out, string(cur)), nil, 0, -1, i == len(runes)-1
					continue
				}
				if lastSpace > 0 {
					out = append(out, string(cur[:lastSpace]))
					cur = append(slices.Clone(cur[lastSpace+1:]), r)
					curW, lastSpace = lipgloss.Width(string(cur)), strings.LastIndex(string(cur), " ")
					if lastSpace >= 0 {
						lastSpace = len([]rune(string(cur)[:lastSpace]))
					}
					if curW > contentW && len(cur) > 1 {
						out, cur, curW, lastSpace = append(out, string(cur[:len(cur)-1])), []rune{r}, rw, -1
					}
				} else {
					out, cur, curW, lastSpace = append(out, string(cur)), []rune{r}, rw, -1
				}
				trailingBreak = false
				continue
			}
			if r == ' ' {
				lastSpace = len(cur)
			}
			cur, curW, trailingBreak = append(cur, r), curW+rw, false
		}
		if len(cur) > 0 || trailingBreak {
			out = append(out, string(cur))
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

func clipToWidth(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if s == "" || lipgloss.Width(s) <= maxW {
		return s
	}
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if w+rw > maxW {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	return b.String()
}

func splitGhostForLines(ghost string, firstAvail, contW int) (firstLine, secondLine string) {
	if ghost == "" {
		return "", ""
	}
	if firstAvail <= 0 {
		return "", clipToWidth(strings.TrimLeft(ghost, " "), contW)
	}
	if lipgloss.Width(ghost) <= firstAvail {
		return ghost, ""
	}
	runes, w, cut, lastSpace := []rune(ghost), 0, 0, -1
	for i, r := range runes {
		rw := lipgloss.Width(string(r))
		if w+rw > firstAvail {
			break
		}
		if r == ' ' && i > 0 {
			lastSpace = i
		}
		w, cut = w+rw, i+1
	}
	if lastSpace > 0 {
		return string(runes[:lastSpace]), clipToWidth(strings.TrimLeft(string(runes[lastSpace+1:]), " "), contW)
	}
	return string(runes[:cut]), clipToWidth(strings.TrimLeft(string(runes[cut:]), " "), contW)
}

func composerCursorAtEnd(ta textarea.Model) bool {
	val := ta.Value()
	if val == "" {
		return false
	}
	lines := strings.Split(val, "\n")
	if ta.Line() != len(lines)-1 {
		return false
	}
	li := ta.LineInfo()
	return li.StartColumn+li.ColumnOffset >= len([]rune(lines[len(lines)-1]))
}

type ComposerMode int

const (
	modeNormal ComposerMode = iota
	modeQuestion
	modeCommand
)

func composerModeString(mode ComposerMode) string {
	return pick(mode == modeQuestion, "question", pick(mode == modeCommand, "command", "normal"))
}

func composerModePromptAndColor(mode ComposerMode, theme Theme) (string, lipgloss.Color) {
	switch mode {
	case modeQuestion:
		return "? ", theme.Warning
	case modeCommand:
		return "! ", theme.Command
	default:
		return "› ", theme.Accent
	}
}

func renderGhostCaret(theme Theme) string { return theme.DiffHunk.Render(ghostCaretGlyph) }

func renderGhostFirstRune(s string, ulStyle, restStyle lipgloss.Style) string {
	if r := []rune(s); len(r) > 0 {
		return ulStyle.Render(string(r[0])) + pick(len(r) > 1, restStyle.Render(string(r[1:])), "")
	}
	return ""
}

func renderComposerWithGhostAndAttachments(ta textarea.Model, theme Theme, ghost string, width int, mode ComposerMode, atts []ComposerAttachment, armedDeleteID, frame int) string {
	if !ta.Focused() {
		return ta.View()
	}
	marker, markerColor := composerModePromptAndColor(mode, theme)
	promptStyle, caret := theme.boldStyleForColor(markerColor), theme.fgStyleForColor(markerColor).Render(ghostCaretGlyph)
	ulStyle, contentW := theme.fgStyleForColor(markerColor).Underline(true), composerContentWidth(width)

	val := ta.Value()
	if val == "" {
		prompt := promptStyle.Render(marker)
		useGhost := ghost != "" && mode == modeNormal
		hint, hintStyle := pick(useGhost, ghost, ta.Placeholder), pick(useGhost, theme.MetaText, ta.FocusedStyle.Placeholder)
		if clipped := clipToWidth(strings.TrimLeft(hint, " "), contentW); clipped != "" {
			return prompt + renderGhostFirstRune(clipped, ulStyle, hintStyle)
		}
		return prompt + caret
	}
	if !composerCursorAtEnd(ta) {
		return ta.View()
	}
	wrapped := wrapComposerLines(val, contentW)
	startIdx := max(0, len(wrapped)-6)
	visible := wrapped[startIdx:]
	avail := max(0, contentW-lipgloss.Width(visible[len(visible)-1]))
	rendered := make([]string, 0, len(visible)+1)
	for i, ln := range visible {
		prompt := promptStyle.Render(pick(startIdx+i == 0, marker, "  "))
		typed := styleComposerLineWithAttachments(ln, ta.FocusedStyle.Text, theme, atts, armedDeleteID, frame)
		if i < len(visible)-1 {
			rendered = append(rendered, prompt+typed)
			continue
		}
		if ghost == "" {
			rendered = append(rendered, prompt+typed+caret)
			continue
		}
		leadSpace := strings.HasPrefix(ghost, " ")
		firstPart, contPart := splitGhostForLines(pick(leadSpace, ghost[1:], ghost), avail, contentW)
		switch {
		case leadSpace:
			rendered = append(rendered, prompt+typed+caret+pick(firstPart != "", theme.MetaText.Render(firstPart), ""))
		case firstPart != "":
			rendered = append(rendered, prompt+typed+renderGhostFirstRune(firstPart, ulStyle, theme.MetaText))
		default:
			rendered = append(rendered, prompt+typed+caret)
		}
		if contPart != "" {
			contRendered := pick(!leadSpace && firstPart == "", renderGhostFirstRune(contPart, ulStyle, theme.MetaText), theme.MetaText.Render(contPart))
			rendered = append(rendered, promptStyle.Render("  ")+contRendered)
		}
	}
	return strings.Join(rendered, "\n")
}

func (m *Model) setComposerValue(val string) {
	m.composer.SetValue(val)
	m.composer.CursorEnd()
	m.syncComposerHeight()
}

func (m *Model) syncComposerHeight() {
	lines := min(6, max(1, len(wrapComposerLines(m.composer.Value(), composerContentWidth(m.width)))))
	if m.composer.Height() != lines {
		m.composer.SetHeight(lines)
		m.resizeLayout()
	}
}

func (m *Model) setComposerMode(mode ComposerMode) {
	if m.composerMode != mode {
		m.clearGhost()
		if mode != modeCommand {
			m.cmdRiskPreview, m.cmdRiskCmd = nil, ""
		}
		m.haptics.TriggerModeSwitch()
	}
	m.composerMode = mode
	marker, col := composerModePromptAndColor(mode, m.theme)
	m.composer.FocusedStyle.Prompt = m.theme.boldStyleForColor(col)
	m.composer.SetPromptFunc(2, func(lineIdx int) string { return pick(lineIdx == 0, marker, "  ") })
	m.composer.Placeholder = map[ComposerMode]string{modeNormal: defaultComposerPlaceholder, modeQuestion: "Quick question", modeCommand: "Run local command"}[mode]
	m.resizeLayout()
}

func (m *Model) applyHistoryEntry(entry string) {
	if trimmed := strings.TrimSpace(entry); strings.HasPrefix(trimmed, "!") && len(strings.TrimSpace(trimmed[1:])) > 0 {
		cmdText := strings.TrimSpace(trimmed[1:])
		m.setComposerMode(modeCommand)
		m.composer.SetValue(cmdText)
		m.scheduleCommandRiskCheck(cmdText)
		return
	}
	m.setComposerMode(modeNormal)
	m.composer.SetValue(entry)
}

func (m Model) composerCursorByte() int {
	val := m.composer.Value()
	if val == "" {
		return 0
	}
	lines, curLine := strings.Split(val, "\n"), max(0, m.composer.Line())
	if curLine >= len(lines) {
		return len(val)
	}
	offset := 0
	for i := 0; i < curLine; i++ {
		offset += len(lines[i]) + 1
	}
	lineRunes := []rune(lines[curLine])
	return offset + len(string(lineRunes[:max(0, min(len(lineRunes), m.composer.LineInfo().CharOffset))]))
}

func (m Model) hasActiveAtPicker() bool {
	_, _, _, matches := m.activeAtMatches()
	return len(matches) > 0
}

func (m Model) activeAtMatches() (start, end int, query string, matches []string) {
	val := m.composer.Value()
	if strings.HasPrefix(strings.TrimSpace(val), "/") {
		return 0, 0, "", nil
	}
	start, end, query, ok := ExtractActiveAtToken(val, m.composerCursorByte())
	if !ok || (m.atDismissedToken != "" && m.atDismissedToken == "@"+query) {
		return 0, 0, "", nil
	}
	if IsBeyondPinnedQuery(query) {
		return start, end, query, ListBeyondPinnedDir(query, m.pinnedDir, 6)
	}
	if m.pinnedDir == "" {
		return 0, 0, "", nil
	}
	entries := m.localFiles
	if m.localFilesRoot != m.pinnedDir {
		entries = ScanWorkspaceFiles(m.pinnedDir, 4000)
	}
	return start, end, query, RankWorkspaceMatches(entries, query, 6)
}

func (m *Model) applyAtSelection(start, end int, matches []string) {
	chosen, val := matches[clampSlashIdx(m.atIdx, len(matches))], m.composer.Value()
	if start < 0 || end > len(val) || start > end {
		return
	}
	isDir := strings.HasSuffix(chosen, "/")
	insert := pick(strings.ContainsAny(chosen, " \t"), `@"`+chosen+pick(isDir, "", `" `), "@"+chosen+pick(isDir, "", " "))
	if !isDir {
		m.recordRecentLocalFile(chosen)
	}
	m.setComposerValue(val[:start] + insert + val[end:])
	m.atIdx, m.atDismissedToken = 0, ""
	m.clearGhost()
}

func (m *Model) clearGhost() {
	cancelAndClear(&m.ghostCancel)
	cancelAndClear(&m.ghostPrefetchCancel)
	m.ghostPrefetchKey, m.ghostSuffix = "", ""
	m.ghostSeq++
}

func (m Model) matchesGhostContext(seq int, scope string, mode ComposerMode, prefix string) bool {
	return m.autocompleteEnabled && seq == m.ghostSeq && m.activeTab == TabStream && !m.streaming &&
		scope == m.project && mode == m.composerMode && m.composer.Value() == prefix && composerCursorAtEnd(m.composer)
}

func (m *Model) recordRecentLocalFile(path string) {
	if p := strings.TrimSpace(path); p != "" {
		out := []string{p}
		for _, existing := range m.recentLocalFiles {
			if existing != p && len(out) < 6 {
				out = append(out, existing)
			}
		}
		m.recentLocalFiles = out
	}
}

func (m *Model) setAutocomplete(enabled bool) {
	m.autocompleteEnabled, m.intelCfg.Autocomplete, m.notice = enabled, &enabled, pick(enabled, "Autocomplete on", "Autocomplete off")
	if !enabled {
		m.clearGhost()
	}
	_, _, _ = m.updateConfig(func(cfg *config.Config) error {
		cfg.Autocomplete, cfg.Intelligence.Autocomplete = &enabled, &enabled
		return nil
	})
	m.refreshPaletteItems()
}

func (m *Model) scheduleGhostDebounce(prefix string, delay time.Duration) tea.Cmd {
	trimmed, prov := strings.TrimSpace(prefix), m.activeLocalAI()
	if !m.autocompleteEnabled || prov == nil || m.streaming || len(trimmed) < 1 || strings.HasPrefix(trimmed, "/") || m.hasActiveAtPicker() || (prov.Name() == "remote" && m.client == nil) {
		return nil
	}
	if delay <= 0 {
		delay = m.ghostTypingDebounce()
	}
	m.ghostSeq++
	seq, scope, mode := m.ghostSeq, m.project, m.composerMode
	return tea.Tick(delay, func(time.Time) tea.Msg { return ghostDebounceMsg{seq, scope, prefix, mode} })
}

func (m *Model) maybePrefetchGhostTail(target string) tea.Cmd {
	if trimmed := strings.TrimSpace(target); !m.autocompleteEnabled || m.streaming || len(trimmed) < 1 || strings.HasPrefix(trimmed, "/") {
		return nil
	}
	key := ghostCacheKey(m.project, m.composerMode, target)
	if cached, ok := m.ghostCache.Get(key, time.Now()); ok {
		if m.composer.Value()+m.ghostSuffix == target {
			m.ghostSuffix += cached
		}
		return nil
	}
	if m.client == nil || m.ghostPrefetchKey == key {
		return nil
	}
	cancelAndClear(&m.ghostPrefetchCancel)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	m.ghostPrefetchCancel, m.ghostPrefetchKey = cancel, key
	client, scope, mode, req := m.client, m.project, m.composerMode, m.buildCompleteRequest(target)
	return func() tea.Msg {
		suffix, _ := client.SuggestText(ctx, req)
		return ghostPrefetchMsg{scope, target, suffix, mode}
	}
}

func (m *Model) advanceGhostTail(val string) tea.Cmd {
	if m.ghostSuffix == "" {
		if cached, ok := m.ghostCache.Get(ghostCacheKey(m.project, m.composerMode, val), time.Now()); ok {
			m.ghostSuffix = cached
		} else {
			return m.scheduleGhostDebounce(val, ghostDebounceChain)
		}
	}
	if len(strings.Fields(m.ghostSuffix)) <= 2 {
		return m.maybePrefetchGhostTail(val + m.ghostSuffix)
	}
	return nil
}

func (m *Model) onComposerTextChanged(prevVal, newVal string) tea.Cmd {
	cancelAndClear(&m.ghostCancel)
	m.ghostSeq++
	if !m.autocompleteEnabled || newVal == "" || !composerCursorAtEnd(m.composer) {
		m.ghostSuffix = ""
		return nil
	}
	if m.ghostSuffix != "" && strings.HasPrefix(newVal, prevVal) {
		if added := newVal[len(prevVal):]; added != "" && strings.HasPrefix(m.ghostSuffix, added) {
			m.ghostSuffix = m.ghostSuffix[len(added):]
			return m.advanceGhostTail(newVal)
		}
	}
	if cached, ok := m.ghostCache.Get(ghostCacheKey(m.project, m.composerMode, newVal), time.Now()); ok {
		m.ghostSuffix = cached
		return nil
	}
	if m.composerMode == modeNormal {
		if local := localGhostMatch(newVal, m.history, m.projects.Projects); local != "" {
			m.ghostSuffix = local
			return nil
		}
	}
	m.ghostSuffix = ""
	return m.scheduleGhostDebounce(newVal, m.ghostTypingDebounce())
}

type (
	ghostStreamDeltaMsg struct {
		seq                        int
		scope, prefix, full, delta string
		mode                       ComposerMode
		done                       bool
		ch                         <-chan ghostStreamChunk
	}
	ghostStreamChunk struct {
		delta, full string
		done        bool
	}
	nextStepChipMsg struct {
		seq         int
		scope, chip string
	}
	cmdRiskMsg struct {
		seq      int
		cmd      string
		risk     localai.CommandRisk
		approval bool
	}
	cmdTriageMsg struct {
		itemIdx int
		summary string
	}
	semanticTitleMsg        struct{ scope, title string }
	pendingSecretAttachment struct {
		Path, Filename, OCRText string
		Kinds, Remaining        []string
	}
	attachmentScanDoneMsg struct {
		uploaded  []brain.Artifact
		ocrText   string
		flagged   *pendingSecretAttachment
		err       error
		processed int
	}
)

const (
	appleRecoveryProbeInterval = 2 * time.Minute
	ghostDebounceApple         = 60 * time.Millisecond
	ghostDebounceRemote        = 300 * time.Millisecond
	cmdRiskDebounce            = 250 * time.Millisecond
)

func (m *Model) initLocalAI(cfg config.IntelligenceConfig) {
	m.intelCfg, m.localAI = cfg, nil
	m.localAI = m.effectiveLocalAI()
}

func (m Model) effectiveLocalAI() localai.Provider {
	if m.localAI != nil {
		return m.localAI
	}
	var rc localai.RemoteClient
	if m.client != nil {
		rc = m.client
	}
	return localai.NewProvider(m.intelCfg.EffectiveProvider(), rc)
}

func (m Model) activeLocalAI() localai.Provider {
	if p := m.effectiveLocalAI(); p != nil && p.Name() != "off" {
		return p
	}
	return nil
}

func bindBridgeClassifier(br *LocalBridgeClient, prov localai.Provider) {
	if br != nil && prov != nil && prov.Name() != "off" {
		br.SetCommandClassifier(func(ctx context.Context, command, cwd string) localai.CommandRisk {
			risk, _ := prov.ClassifyCommand(ctx, localai.ClassifyCommandRequest{Command: command, Cwd: cwd})
			return risk
		})
	}
}

func (m Model) shouldScheduleAppleRecoveryProbe() bool {
	req := localai.NormalizeProviderMode(m.intelCfg.EffectiveProvider())
	if req != "auto" && req != "apple" {
		return false
	}
	if prov := m.effectiveLocalAI(); prov != nil {
		st := prov.Status()
		return st.NativeCompiled && st.Active != "apple"
	}
	return false
}

func (m *Model) maybeArmAppleRecoveryProbe() tea.Cmd {
	if m.appleRecoveryArmed || !m.shouldScheduleAppleRecoveryProbe() {
		return nil
	}
	m.appleRecoveryArmed = true
	return tickSeqAfter("apple_recovery", 0, appleRecoveryProbeInterval)
}

func (m Model) handleAppleRecoveryTick() (tea.Model, tea.Cmd) {
	m.appleRecoveryArmed = false
	if !m.shouldScheduleAppleRecoveryProbe() {
		return m, nil
	}
	if st := localai.InspectStatus(m.intelCfg.EffectiveProvider()); st.Active == "apple" && st.AppleAvailable {
		m.initLocalAI(m.intelCfg)
		promoted := m.localAI
		bindBridgeClassifier(m.bridge, promoted)
		m.notice = "Apple Neural Engine ready"
		prewarmReq := m.buildPrewarmRequest(m.latestAssistantReplySnippet())
		return m, withTimeoutCmd(2*time.Second, func(ctx context.Context) tea.Msg { promoted.Prewarm(ctx, prewarmReq); return nil })
	}
	return m, m.maybeArmAppleRecoveryProbe()
}

func (m Model) ghostTypingDebounce() time.Duration {
	p := m.effectiveLocalAI()
	return pick(p != nil && p.Name() == "apple", ghostDebounceApple, ghostDebounceRemote)
}

func (m Model) latestAssistantReplySnippet() string {
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].Role == "assistant" {
			if txt := strings.TrimSpace(m.items[i].Text); txt != "" {
				return txt[:min(len(txt), 500)]
			}
		}
	}
	return ""
}

func (m Model) localWorkspaceMeta() (dir, branch string, recent []string) {
	if m.pinnedDir != "" {
		dir, branch = ShortenLocalPath(m.pinnedDir), DetectLocalGitBranch(m.pinnedDir)
	}
	return dir, branch, slices.Clone(m.recentLocalFiles)
}

func (m Model) buildCompleteRequest(prefix string) localai.CompleteRequest {
	dir, branch, recent := m.localWorkspaceMeta()
	return localai.CompleteRequest{
		ProjectID: m.project, Prefix: prefix, Mode: composerModeString(m.composerMode),
		LastReply: m.latestAssistantReplySnippet(), LastLocalCmd: m.lastLocalCmdSummary,
		OCRContext: m.attachmentOCR, LocalDir: dir, GitBranch: branch, RecentFiles: recent,
	}
}

func (m Model) buildPrewarmRequest(lastReply string) localai.PrewarmRequest {
	dir, branch, recent := m.localWorkspaceMeta()
	return localai.PrewarmRequest{
		ProjectID: m.project, LastReply: lastReply[:min(len(lastReply), 500)],
		LastLocalCmd: m.lastLocalCmdSummary, OCRContext: m.attachmentOCR,
		LocalDir: dir, GitBranch: branch, RecentFiles: recent,
	}
}

func readNextGhostStreamDelta(seq int, scope string, mode ComposerMode, prefix string, ch <-chan ghostStreamChunk) tea.Cmd {
	return func() tea.Msg {
		if ev, ok := <-ch; ok {
			return ghostStreamDeltaMsg{seq: seq, scope: scope, mode: mode, prefix: prefix, delta: ev.delta, done: ev.done, full: ev.full, ch: ch}
		}
		return ghostStreamDeltaMsg{seq: seq, scope: scope, mode: mode, prefix: prefix, done: true}
	}
}

func (m Model) cmdStreamGhostLocalAI(ctx context.Context, seq int, scope string, mode ComposerMode, req localai.CompleteRequest) tea.Cmd {
	prov := m.activeLocalAI()
	if prov == nil {
		return nil
	}
	ch := make(chan ghostStreamChunk, 32)
	send := func(ev ghostStreamChunk) {
		select {
		case ch <- ev:
		case <-ctx.Done():
		}
	}
	go func() {
		defer close(ch)
		full, _ := prov.StreamComplete(ctx, req, func(delta string) {
			if delta != "" && ctx.Err() == nil {
				send(ghostStreamChunk{delta: delta})
			}
		})
		if ctx.Err() == nil {
			send(ghostStreamChunk{done: true, full: full})
		}
	}()
	return readNextGhostStreamDelta(seq, scope, mode, req.Prefix, ch)
}

func (m Model) localAICmd(d time.Duration, fn func(context.Context, localai.Provider) tea.Msg) tea.Cmd {
	prov := m.activeLocalAI()
	if prov == nil {
		return nil
	}
	return withTimeoutCmd(d, func(ctx context.Context) tea.Msg { return fn(ctx, prov) })
}

func (m Model) localAITextCmd(d time.Duration, fetch func(context.Context, localai.Provider) (string, error), sanitize func(string) string, wrap func(string) tea.Msg) tea.Cmd {
	return m.localAICmd(d, func(ctx context.Context, p localai.Provider) tea.Msg {
		if raw, err := fetch(ctx, p); err == nil {
			if clean := sanitize(raw); clean != "" {
				return wrap(clean)
			}
		}
		return nil
	})
}

func (m *Model) cmdPostTurnIntelligence(prompt, reply string) tea.Cmd {
	if m.activeLocalAI() == nil {
		return nil
	}
	var cmds []tea.Cmd
	if m.autocompleteEnabled && (m.intelCfg.AutocompleteEnabled() || m.intelCfg.NextStepChipEnabled()) {
		prewarmReq := m.buildPrewarmRequest(reply)
		cmds = append(cmds, m.localAICmd(2*time.Second, func(ctx context.Context, p localai.Provider) tea.Msg { p.Prewarm(ctx, prewarmReq); return nil }))
	}
	if m.autocompleteEnabled && m.intelCfg.NextStepChipEnabled() && m.composerMode == modeNormal && strings.TrimSpace(m.composer.Value()) == "" {
		m.nextStepSeq++
		seq, scope := m.nextStepSeq, m.project
		dir, branch, recent := m.localWorkspaceMeta()
		req := localai.NextStepRequest{ProjectID: m.project, LastPrompt: prompt, LastReply: reply, LastLocalCmd: m.lastLocalCmdSummary, LocalDir: dir, GitBranch: branch, RecentFiles: recent}
		cmds = append(cmds, m.localAITextCmd(2500*time.Millisecond,
			func(ctx context.Context, p localai.Provider) (string, error) { return p.NextStep(ctx, req) },
			localai.SanitizeNextStep, func(s string) tea.Msg { return nextStepChipMsg{seq, scope, s} }))
	}
	if m.intelCfg.SemanticTabTitleEnabled() && strings.TrimSpace(prompt) != "" {
		scope, replySnip := m.project, strings.TrimSpace(reply)
		req := localai.TabTitleRequest{Prompt: prompt, ReplySnippet: replySnip[:min(len(replySnip), 280)], Project: m.project}
		cmds = append(cmds, m.localAITextCmd(2500*time.Millisecond,
			func(ctx context.Context, p localai.Provider) (string, error) { return p.SummarizeTitle(ctx, req) },
			localai.SanitizeTabTitle, func(s string) tea.Msg { return semanticTitleMsg{scope, s} }))
	}
	return batchNonNil(cmds...)
}

func (m Model) classifyCommandAsync(cmdStr, cwd string, d time.Duration, seq int, approval bool) tea.Cmd {
	return m.localAICmd(d, func(ctx context.Context, p localai.Provider) tea.Msg {
		if r, err := p.ClassifyCommand(ctx, localai.ClassifyCommandRequest{Command: cmdStr, Cwd: cwd}); err == nil && r.Risk != "" {
			return cmdRiskMsg{seq, cmdStr, r, approval}
		}
		return nil
	})
}

func fastClassifyRisk(cmdStr string, out **localai.CommandRisk) bool {
	if fast, ok := localai.ClassifyCommandFast(cmdStr); ok {
		*out = &fast
		return fast.Authoritative
	}
	return false
}

func (m *Model) scheduleCommandRiskCheck(cmdStr string) tea.Cmd {
	trimmed := strings.TrimSpace(cmdStr)
	m.cmdRiskSeq++
	m.cmdRiskPreview = nil
	if m.composerMode != modeCommand || !m.intelCfg.CommandRiskEnabled() || trimmed == "" {
		m.cmdRiskCmd = ""
		return nil
	}
	m.cmdRiskCmd = trimmed
	if fastClassifyRisk(trimmed, &m.cmdRiskPreview) || m.activeLocalAI() == nil {
		return nil
	}
	return tickSeqIDAfter("cmd_risk", trimmed, m.cmdRiskSeq, cmdRiskDebounce)
}

func (m *Model) startApprovalRiskCheck(ap *LocalApprovalRequest) tea.Cmd {
	m.approvalRisk = nil
	if ap == nil || ap.Kind != "exec" || !m.intelCfg.CommandRiskEnabled() {
		return nil
	}
	if cmdStr := strings.TrimSpace(ap.Command); cmdStr != "" && !fastClassifyRisk(cmdStr, &m.approvalRisk) {
		return m.classifyCommandAsync(cmdStr, ap.Cwd, 1800*time.Millisecond, 0, true)
	}
	return nil
}

func (m Model) cmdTriageFailedLocalCmd(itemIdx int, res LocalShellResult) tea.Cmd {
	if res.ExitCode == 0 || !m.intelCfg.CommandTriageEnabled() {
		return nil
	}
	return m.localAITextCmd(2500*time.Millisecond,
		func(ctx context.Context, p localai.Provider) (string, error) {
			return p.TriageOutput(ctx, localai.TriageOutputRequest{Command: res.Command, ExitCode: res.ExitCode, Output: res.Combined})
		}, localai.SanitizeTriageSummary, func(s string) tea.Msg { return cmdTriageMsg{itemIdx, s} })
}

func (m Model) cmdScanAndUploadFilesCtx(parent context.Context, paths []string) tea.Cmd {
	if len(paths) == 0 {
		return nil
	}
	prov, ocrEnabled, client, projID := m.effectiveLocalAI(), m.intelCfg.ScreenshotOCREnabled(), m.client, m.project
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(pick(parent != nil, parent, context.Background()), 60*time.Second)
		defer cancel()
		var uploaded []brain.Artifact
		var ocrSnippets []string
		processed := 0
		for i, p := range paths {
			if ctx.Err() != nil {
				return attachmentScanDoneMsg{uploaded, strings.Join(ocrSnippets, " "), nil, ctx.Err(), len(paths)}
			}
			scan := localai.ScanAttachment(ctx, prov, p, ocrEnabled)
			if len(scan.Findings) > 0 {
				kinds := make([]string, len(scan.Findings))
				for fi, f := range scan.Findings {
					kinds[fi] = f.Kind
				}
				return attachmentScanDoneMsg{uploaded, strings.Join(ocrSnippets, " "), &pendingSecretAttachment{p, filepath.Base(p), scan.OCRText, kinds, slices.Clone(paths[i+1:])}, nil, processed + 1}
			}
			ocrSnippets = appendNonEmpty(ocrSnippets, scan.OCRText)
			processed++
			if client == nil {
				continue
			}
			art, err := client.UploadArtifact(ctx, p, projID)
			if err != nil {
				return attachmentScanDoneMsg{uploaded, strings.Join(ocrSnippets, " "), nil, err, len(paths)}
			}
			if art != nil {
				uploaded = append(uploaded, *art)
			}
		}
		return attachmentScanDoneMsg{uploaded, strings.Join(ocrSnippets, " "), nil, nil, processed}
	}
}

func (m *Model) appendOCRContext(snippet string) {
	if s := strings.TrimSpace(snippet); s != "" {
		if m.attachmentOCR != "" {
			s = m.attachmentOCR + " " + s
		}
		if len(s) > 480 {
			s = s[len(s)-480:]
		}
		m.attachmentOCR = strings.TrimSpace(s)
	}
}

func renderRiskBadge(theme Theme, r *localai.CommandRisk) string {
	if r == nil || r.Risk == "" {
		return ""
	}
	pill := pick(r.Risk == localai.RiskDestructive, theme.BadgeErr.Render("destructive"),
		pick(r.Risk == localai.RiskMutating, theme.BadgeWarn.Render("mutating"), theme.MetaText.Render("read-only")))
	gloss := strings.TrimSpace(r.Gloss)
	return pill + pick(gloss != "", "  "+theme.MetaText.Render(gloss), "")
}

func (m Model) handleIntelligenceCommand(rest string) (tea.Model, tea.Cmd) {
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		st := m.effectiveLocalAI().Status()
		lines := appendNonEmpty([]string{
			fmt.Sprintf("Local intelligence: active=%s requested=%s", st.Active, st.Requested),
			fmt.Sprintf("  apple_ane=%v  vision=%v", st.AppleAvailable, st.VisionAvailable),
		}, pick(st.FallbackReason != "", "  note: "+st.FallbackReason, ""))
		return m.usageErr(strings.Join(append(lines,
			fmt.Sprintf("  autocomplete=%v  next_step_chip=%v  command_risk=%v", m.intelCfg.AutocompleteEnabled(), m.intelCfg.NextStepChipEnabled(), m.intelCfg.CommandRiskEnabled()),
			fmt.Sprintf("  command_triage=%v  semantic_tab_title=%v  screenshot_ocr=%v", m.intelCfg.CommandTriageEnabled(), m.intelCfg.SemanticTabTitleEnabled(), m.intelCfg.ScreenshotOCREnabled()),
			"Usage: /intelligence provider <auto|apple|remote|off> | /intelligence <feature> <on|off>",
		), "\n"))
	}
	key := strings.ToLower(strings.TrimSpace(fields[0]))
	if len(fields) == 1 && slices.Contains([]string{"auto", "apple", "remote", "off"}, key) {
		fields, key = []string{"provider", key}, "provider"
	}
	if len(fields) < 2 {
		return m.usageErr("Usage: /intelligence provider <auto|apple|remote|off> or /intelligence <autocomplete|next_step_chip|command_risk|command_triage|semantic_tab_title|screenshot_ocr> <on|off>")
	}
	val := strings.TrimSpace(fields[1])
	var updatedCfg config.Config
	_, saveNote, err := m.updateConfig(func(cfg *config.Config) error {
		cfg.Intelligence = m.intelCfg
		if err := cfg.SetField("intelligence."+key, val); err != nil {
			return err
		}
		updatedCfg = *cfg
		return nil
	})
	if err != nil {
		m.appendError(err.Error())
		return m, nil
	}
	m.intelCfg, m.autocompleteEnabled = updatedCfg.Intelligence, updatedCfg.AutocompleteEnabled()
	m.initLocalAI(m.intelCfg)
	if !m.autocompleteEnabled {
		m.clearGhost()
	}
	if !m.intelCfg.SemanticTabTitleEnabled() {
		m.semanticTitle = ""
		m.syncProgramStatus()
	}
	if !m.intelCfg.CommandRiskEnabled() {
		m.cmdRiskPreview, m.approvalRisk = nil, nil
	}
	st := m.effectiveLocalAI().Status()
	m.notice = fmt.Sprintf("intelligence.%s = %s (active=%s)", key, val, st.Active)
	m.refreshPaletteItems()
	return m.usageErr(fmt.Sprintf("Updated intelligence.%s = %s (active=%s, %s)", key, val, st.Active, saveNote))
}
