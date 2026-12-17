package tui

import (
	"context"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
)

// escInterruptGuard is how long Esc is ignored for interrupting a turn after it closed a layer.
const escInterruptGuard = 400 * time.Millisecond

func (m *Model) armExit(hint string) tea.Cmd {
	m.exitArmed, m.exitHint = true, hint
	m.exitSeq++
	seq := m.exitSeq
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return ctrlCResetMsg{seq} })
}

// anyOverlayOpen reports whether a modal layer owns the keyboard.
func (m Model) anyOverlayOpen() bool {
	return m.palette.Open || m.usageOpen || m.shortcutsOpen
}

// handleInterruptKey is Ctrl+C: stop what runs, else clear the draft, else arm quit.
func (m Model) handleInterruptKey() (tea.Model, tea.Cmd) {
	if m.localCmdRunning && m.localCmdCancel != nil {
		cancelAndClear(&m.localCmdCancel)
		m.localCmdRunning = false
		m.syncProgramStatus()
		m.refreshViewportContent()
		return m, m.setNotice("Stopped the local command", noticeTTL)
	}
	if m.streaming && m.streamCancel != nil {
		return m, m.interruptTurn()
	}
	if strings.TrimSpace(m.composer.Value()) != "" && (m.activeTab == TabStream || m.forgeComposerFocused()) {
		m.resetComposerDraft()
		return m, m.armExit("Draft cleared, Ctrl+C again quits")
	}
	if m.exitArmed {
		return m, tea.Quit
	}
	return m, m.armExit("Ctrl+C again quits Pantheon")
}

// interruptTurn stops the running Mouth turn, leaves a clean cancelled marker in Stream and
// returns queued text to the composer so nothing typed is lost.
func (m *Model) interruptTurn() tea.Cmd {
	elapsed := time.Duration(0)
	if !m.streamStart.IsZero() {
		elapsed = m.now().Sub(m.streamStart)
	}
	cancelAndClear(&m.streamCancel)
	m.streaming, m.exitArmed, m.exitHint = false, false, ""
	m.streamStatusMessage, m.streamStatusPhase = "", ""
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].Role == "assistant" {
			m.items[i].Streaming, m.items[i].Cancelled, m.items[i].CancelledAfter = false, true, elapsed
			finalizePendingToolTraces(&m.items[i])
			break
		}
	}
	m.restoreQueueToComposer()
	m.lastOutcome, m.lastOutcomeMsg = ProgramStateIdle, ""
	m.syncProgramStatus()
	m.refreshViewportContent()
	return m.setNotice("Interrupted at "+formatLiveTimer(elapsed), noticeTTL)
}

func (m *Model) cancelActiveStream() { _ = m.interruptTurn() }

// restoreQueueToComposer puts queued messages back in front of the current draft.
func (m *Model) restoreQueueToComposer() {
	if len(m.queued) == 0 {
		return
	}
	draft := strings.TrimSpace(m.composer.Value())
	text := strings.Join(m.queued, "\n")
	if draft != "" {
		text += "\n" + draft
	}
	m.queued = nil
	m.setComposerValue(text)
	m.composer.CursorEnd()
	m.syncComposerHeight()
	m.resizeLayout()
}

// drainQueue sends the oldest queued message once the running turn has ended well.
func (m Model) drainQueue() (tea.Model, tea.Cmd) {
	if len(m.queued) == 0 || m.streaming {
		return m, nil
	}
	next := m.queued[0]
	m.queued = m.queued[1:]
	m.resizeLayout()
	return m.submitComposerText(next)
}

// closeInnermostLayer closes exactly one layer, innermost first, and reports whether it did.
func (m *Model) closeInnermostLayer() bool {
	switch {
	case m.activeTab == TabStream && m.reveal != nil:
		m.dismissReveal()
	case m.activeTab == TabChanges && m.forgeInlinePromptActive():
		m.clearForgeInlineModes()
	case m.activeTab == TabChanges && m.forgeComposerFocused():
		m.blurForgeComposer()
	case m.activeTab == TabChanges && m.forgeFilterText != "":
		m.forgeFilterText = ""
	case m.activeTab == TabChanges && m.forgeZoomed:
		m.forgeZoomed = false
	case m.activeTab == TabStream && m.slashMenuOpen():
		m.slashDismissed = m.composer.Value()
	case m.activeTab == TabStream && m.hasActiveAtPicker():
		_, _, q, _ := m.activeAtMatches()
		m.atDismissedToken, m.atIdx = "@"+q, 0
	case m.activeTab == TabStream && m.ghostSuffix != "":
		m.clearGhost()
	case m.activeTab == TabStream && m.composerMode != modeNormal:
		m.setComposerMode(modeNormal)
	case m.activeTab == TabStream && m.focusedAgentID != "":
		m.clearAgentFocus()
		m.refreshViewportContent()
	case m.activeTab == TabStream && m.transcriptFocus:
		m.setTranscriptFocus(false)
	case m.uploadingFiles > 0:
		cancelAndClear(&m.uploadCancel)
		m.pendingSubmit = false
		m.abortUpload("", "Upload cancelled", nil)
	case m.activeTab == TabStream && m.composer.Value() == "" && len(m.pendingAttachments) > 0:
		m.removePendingAttachment(len(m.pendingAttachments) - 1)
	case m.activeTab == TabChanges:
		m.closeChangeHistory()
	default:
		return false
	}
	return true
}

// handleEscape walks the Esc ladder: innermost layer first, the live turn last.
func (m Model) handleEscape() (tea.Model, tea.Cmd) {
	if m.closeInnermostLayer() {
		m.escClosedAt = m.now()
		m.resizeLayout()
		return m, nil
	}
	if m.activeTab == TabStream && m.streaming && m.streamCancel != nil {
		if !m.escClosedAt.IsZero() && m.now().Sub(m.escClosedAt) < escInterruptGuard {
			return m, nil
		}
		return m, m.interruptTurn()
	}
	return m, nil
}

func (m Model) toggleOverlay(kind string) Model {
	open := map[string]bool{"picker": m.palette.Open && m.palette.Scope == pickerScopeAll, "models": m.palette.Open && m.palette.Scope == pickerScopeModels, "usage": m.usageOpen, "keys": m.shortcutsOpen}[kind]
	m.closeAllOverlays()
	if !open {
		if kind == "models" {
			return m.openPickerScoped(pickerScopeModels)
		}
		m.openOverlay(kind)
	}
	return m
}

func (m Model) togglePeek() (tea.Model, tea.Cmd) {
	m.closeAllOverlays()
	if m.peek.Open {
		return m.discardPeek()
	}
	m.peek.Open, m.peek.Input = true, ""
	m.peek.ChangeID = ""
	if sel := m.selectedForgeChange(); m.activeTab == TabChanges && sel != nil {
		m.peek.ChangeID = sel.ID
	}
	return m, nil
}

func (m Model) handleKeyMsgCore(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(msg.Runes) > 0 && isLeakedMouseSequence(msg.Runes) {
		return m, nil
	}
	key := msg.String()
	if key != "backspace" {
		m.armedDeleteAttID = 0
	}
	if key == "ctrl+c" {
		return m.handleInterruptKey()
	}
	if m.exitArmed {
		m.exitArmed, m.exitHint = false, ""
	}
	kb := m.keys

	if m.pendingApproval != nil && slices.Contains([]string{"y", "Y", "enter", "n", "N", "esc"}, key) {
		allow, ap := key == "y" || key == "Y" || key == "enter", m.pendingApproval
		m.pendingApproval, m.approvalRisk = nil, nil
		m.resizeLayout()
		select {
		case ap.Decision <- allow:
		default:
		}
		return m, m.setNotice(pick(allow, "Allowed the local action", "Denied the local action"), noticeTTL)
	}
	if m.pendingSecret != nil {
		switch key {
		case "y", "Y":
			p := m.pendingSecret
			m.pendingSecret = nil
			m.appendOCRContext(p.OCRText)
			m.beginUploadBatch(append([]string{p.Filename}, p.Remaining...), "Attaching "+p.Filename)
			proj, client := m.project, m.client
			uploadOne := withTimeoutCmd(90*time.Second, func(ctx context.Context) tea.Msg {
				art, err := client.UploadArtifact(ctx, p.Path, proj)
				if err != nil {
					return filesUploadedMsg{err: err}
				}
				return filesUploadedMsg{artifacts: []brain.Artifact{*art}}
			})
			return m, batchNonNil(uploadOne, m.ensureAnimTick(), m.launchUploadScan(p.Remaining))
		case "n", "N", "esc":
			p := m.pendingSecret
			m.pendingSecret = nil
			m.resizeLayout()
			return m, batchNonNil(m.startFileUpload(p.Remaining), m.setNotice("Dropped "+p.Filename, noticeTTL))
		}
	}

	global := kb.ActionFor(key, config.SurfaceGlobal)
	switch global {
	case "palette":
		return m.toggleOverlay("picker"), nil
	case "models":
		return m.toggleOverlay("models"), nil
	case "usage":
		return m.toggleOverlay("usage"), nil
	case "help":
		return m.toggleOverlay("keys"), nil
	case "side_peek":
		return m.togglePeek()
	case "toggle_tools":
		if !m.anyOverlayOpen() {
			m.toggleAllToolsExpanded()
			m.refreshViewportContent()
			return m, nil
		}
	case "quit":
		textFocused := m.peek.Open || m.palette.Open || (m.activeTab == TabStream && m.composer.Value() != "") || (m.forgeComposerFocused() && m.composer.Value() != "")
		if !textFocused && !m.streaming && !m.shortcutsOpen && !m.usageOpen {
			return m, tea.Quit
		}
	}

	switch {
	case m.palette.Open:
		return m.handlePaletteKey(msg)
	case m.shortcutsOpen:
		return m.handleShortcutsKey(msg)
	case m.usageOpen:
		return m.handleCockpitKey(msg)
	case m.peek.Open:
		return m.handlePeekKey(msg)
	}

	if key == "esc" {
		return m.handleEscape()
	}
	if m.activeTab == TabChanges {
		return m.handleForgeKey(msg)
	}
	return m.handleStreamKey(msg)
}

// slashMenuOpen reports whether the grouped slash menu is showing for the current draft.
func (m Model) slashMenuOpen() bool {
	val := m.composer.Value()
	return m.composerMode == modeNormal && m.slashDismissed != val && len(m.matchingSlashCommands(val)) > 0
}

func (m Model) slashMatches() []SlashCommand {
	if !m.slashMenuOpen() {
		return nil
	}
	return m.matchingSlashCommands(m.composer.Value())
}

// localShellAllowed is Law 1: the ! shell touches this machine only after /local.
func (m Model) localShellAllowed() bool { return !m.isSSH && strings.TrimSpace(m.pinnedDir) != "" }

func (m Model) localShellNotice() string {
	if m.isSSH {
		return "The ! shell is off in SSH sessions"
	}
	return "The ! shell runs on this machine, turn it on with /local first"
}

// composerKill runs a readline kill through the composer and remembers the killed text for Ctrl+Y.
func (m *Model) composerKill(msg tea.KeyMsg) tea.Cmd {
	before := m.composer.Value()
	var cmd tea.Cmd
	m.composer, cmd = m.composer.Update(msg)
	if after := m.composer.Value(); len(after) < len(before) {
		m.killRing = diffRemoved(before, after)
	}
	return cmd
}

// diffRemoved returns the contiguous text that was removed from before to produce after.
func diffRemoved(before, after string) string {
	b, a := []rune(before), []rune(after)
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	s := 0
	for s < len(a)-p && s < len(b)-p && a[len(a)-1-s] == b[len(b)-1-s] {
		s++
	}
	return string(b[p : len(b)-s])
}

func (m Model) handleStreamKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(msg.Runes) > 0 && (isLeakedMouseSequence(msg.Runes) || isStrayTerminalReply(string(msg.Runes))) {
		return m, nil
	}
	if msg.Paste && len(msg.Runes) > 0 {
		rawPaste := string(msg.Runes)
		if paths := ExtractDroppedFilePaths(rawPaste); len(paths) > 0 {
			return m, m.startFileUpload(paths)
		}
		if norm := strings.ReplaceAll(strings.ReplaceAll(rawPaste, "\r\n", "\n"), "\r", "\n"); norm != rawPaste {
			msg.Runes = []rune(norm)
		}
	}
	if m.transcriptFocus && !msg.Paste {
		return m.handleTranscriptKey(msg)
	}
	if m.focusedAgentID != "" && m.composerMode == modeNormal && m.composer.Value() == "" && !msg.Paste && len(msg.Runes) == 1 && !msg.Alt && msg.Runes[0] == 'x' {
		m.focusedTraceOpen = !m.focusedTraceOpen
		m.refreshViewportContent()
		return m, nil
	}
	if m.composerMode == modeNormal && m.composer.Value() == "" && !msg.Paste && len(msg.Runes) == 1 && !msg.Alt {
		switch msg.Runes[0] {
		case '?':
			m.setComposerMode(modeQuestion)
			m.clearGhost()
			return m, nil
		case '!':
			if !m.localShellAllowed() {
				return m, m.setNotice(m.localShellNotice(), 2*noticeTTL)
			}
			m.setComposerMode(modeCommand)
			m.clearGhost()
			return m, nil
		}
	}
	key, kb := msg.String(), m.keys
	switch kb.ActionFor(key, config.SurfaceStream) {
	case "scroll_top":
		m.viewport.GotoTop()
		m.autoScroll = m.viewport.AtBottom()
		return m, nil
	case "scroll_bottom":
		m.viewport.GotoBottom()
		m.autoScroll = true
		return m, nil
	case "undo":
		return m.triggerUndoOrRetry(false)
	case "retry":
		return m.triggerUndoOrRetry(true)
	case "copy_reply":
		return m.copyLatestReply()
	case "newline":
		m.clearGhost()
		m.composer.InsertString("\n")
		m.syncComposerHeight()
		return m, m.scheduleGhostDebounce(m.composer.Value(), m.ghostTypingDebounce())
	case "send_now":
		return m.sendNow()
	case "queue_edit":
		if len(m.queued) > 0 {
			last := m.queued[len(m.queued)-1]
			m.queued = m.queued[:len(m.queued)-1]
			draft := m.composer.Value()
			m.setComposerValue(last + pick(strings.TrimSpace(draft) != "", "\n"+draft, ""))
			m.composer.CursorEnd()
			m.syncComposerHeight()
			m.resizeLayout()
			return m, nil
		}
	case "focus_blocks":
		if key != "tab" || (m.composer.Value() == "" && m.ghostSuffix == "" && m.composerMode == modeNormal && !m.hasActiveAtPicker()) {
			if len(m.focusableItems()) > 0 {
				m.setTranscriptFocus(true)
				return m, nil
			}
			if key != "tab" {
				return m, nil
			}
		}
	}
	switch key {
	case "end":
		if m.composer.Value() == "" {
			m.viewport.GotoBottom()
			m.autoScroll = true
			return m, nil
		}
	case "pgup", "pgdown":
		if key == "pgup" {
			m.viewport.HalfViewUp()
		} else {
			m.viewport.HalfViewDown()
		}
		m.autoScroll = m.viewport.AtBottom()
		return m, nil
	case "ctrl+k", "ctrl+u", "ctrl+w", "alt+backspace", "alt+d", "alt+delete":
		prevVal := m.composer.Value()
		cmd := m.composerKill(msg)
		m.syncComposerHeight()
		return m, batchNonNil(cmd, m.afterComposerEdit(prevVal))
	case "ctrl+y":
		if m.killRing != "" {
			prevVal := m.composer.Value()
			m.composer.InsertString(m.killRing)
			m.syncComposerHeight()
			return m, m.afterComposerEdit(prevVal)
		}
		return m, nil
	case "tab", "left", "right":
		val := m.composer.Value()
		if key == "tab" {
			if start, end, _, matches := m.activeAtMatches(); len(matches) > 0 {
				m.applyAtSelection(start, end, matches)
				m.haptics.TriggerTabAccept()
				return m, nil
			}
			if matches := m.slashMatches(); len(matches) > 0 {
				m.selectSlashCommand(matches[clampSlashIdx(m.slashIdx, len(matches))].Cmd)
				m.haptics.TriggerTabAccept()
				return m, nil
			}
		}
		if key != "left" && m.ghostSuffix != "" && ((val == "" && m.composerMode == modeNormal) || composerCursorAtEnd(m.composer)) {
			if key == "right" {
				nextVal := val + m.ghostSuffix
				m.setComposerValue(nextVal)
				m.clearGhost()
				if val != "" {
					return m, m.scheduleGhostDebounce(nextVal, ghostDebounceChain)
				}
				return m, nil
			}
			if accepted, rest := nextWordFromSuffix(pick(val == "", strings.TrimLeft(m.ghostSuffix, " "), m.ghostSuffix)); accepted != "" {
				m.haptics.TriggerTabAccept()
				nextVal := val + accepted
				m.setComposerValue(nextVal)
				m.ghostSuffix = rest
				if val != "" {
					return m, m.advanceGhostTail(nextVal)
				}
				return m, nil
			}
		}
		if key == "tab" {
			return m, nil
		}
		if len(m.composerAttachments) > 0 && !strings.Contains(val, "\n") {
			cur := m.composer.LineInfo().CharOffset
			for _, sp := range findInlineTokenRuneBounds(val, m.composerAttachments) {
				if key == "left" && cur > sp[0] && cur <= sp[1] {
					m.composer.SetCursor(sp[0])
					return m, nil
				}
				if key == "right" && cur >= sp[0] && cur < sp[1] {
					m.composer.SetCursor(sp[1])
					return m, nil
				}
			}
		}
	case "backspace":
		if m.composer.Value() == "" && m.composerMode != modeNormal {
			m.setComposerMode(modeNormal)
			return m, nil
		}
		if composerCursorAtEnd(m.composer) {
			if att, _, ok := trailingInlineAttachmentAtEnd(m.composer.Value(), m.composerAttachments); ok {
				if m.armedDeleteAttID == att.ID {
					m.setComposerValue(removeInlineToken(m.composer.Value(), att.Token()))
					m.removeComposerAttachmentByID(att.ID)
					m.armedDeleteAttID = 0
					m.haptics.TriggerClick()
					m.resizeLayout()
					return m, m.setNotice("Removed "+att.Filename, noticeTTL)
				}
				m.armedDeleteAttID = att.ID
				return m, m.setNotice("Backspace again removes "+att.Filename, noticeTTL)
			}
		}
		if m.composer.Value() == "" && len(m.pendingAttachments) > 0 {
			m.removePendingAttachment(len(m.pendingAttachments) - 1)
			return m, nil
		}
	case "up", "down":
		delta := pick(key == "down", 1, -1)
		if m.focusedAgentID == "" && m.composer.Value() == "" && len(m.liveAgents()) > 0 {
			m.moveAgentSelection(delta)
			m.refreshViewportContent()
			return m, nil
		}
		if _, _, _, matches := m.activeAtMatches(); len(matches) > 0 {
			m.atIdx = (clampSlashIdx(m.atIdx, len(matches)) + delta + len(matches)) % len(matches)
			return m, nil
		}
		if matches := m.slashMatches(); len(matches) > 0 {
			m.slashIdx = (clampSlashIdx(m.slashIdx, len(matches)) + delta + len(matches)) % len(matches)
			return m, nil
		}
		if key == "up" && m.composer.Line() == 0 && len(m.history) > 0 {
			m.historyIdx = pick(m.historyIdx == -1, len(m.history)-1, max(0, m.historyIdx-1))
			m.applyHistoryEntry(m.history[m.historyIdx])
		} else if key == "down" && m.historyIdx >= 0 && m.composer.Line() >= m.composer.LineCount()-1 {
			if m.historyIdx < len(m.history)-1 {
				m.historyIdx++
				m.applyHistoryEntry(m.history[m.historyIdx])
			} else {
				m.historyIdx = -1
				m.setComposerMode(modeNormal)
				m.composer.SetValue("")
			}
		} else {
			break
		}
		m.clearGhost()
		m.composer.CursorEnd()
		m.syncComposerHeight()
		return m, nil
	case "enter":
		return m.handleComposerEnter()
	}

	prevVal := m.composer.Value()
	var cmd tea.Cmd
	m.composer, cmd = m.composer.Update(msg)
	m.syncComposerHeight()
	return m, batchNonNil(cmd, m.afterComposerEdit(prevVal))
}

// afterComposerEdit runs the bookkeeping that follows any change of the draft.
func (m *Model) afterComposerEdit(prevVal string) tea.Cmd {
	newVal := m.composer.Value()
	if m.composerMode == modeNormal && prevVal == "" && !strings.Contains(newVal, "\n") && strings.HasPrefix(newVal, "!") && len(strings.TrimSpace(newVal[1:])) > 0 && m.localShellAllowed() {
		newVal = strings.TrimLeft(newVal[1:], " ")
		m.setComposerMode(modeCommand)
		m.setComposerValue(newVal)
	}
	if newVal == prevVal {
		if !composerCursorAtEnd(m.composer) && m.ghostSuffix != "" {
			m.clearGhost()
		}
		return nil
	}
	m.slashIdx, m.atIdx = 0, 0
	if strings.TrimSpace(newVal) != "" && m.whereWeAre != nil {
		m.whereWeAre = nil
	}
	if m.slashDismissed != "" && !strings.HasPrefix(newVal, "/") {
		m.slashDismissed = ""
	}
	if m.atDismissedToken != "" {
		if _, _, q, ok := ExtractActiveAtToken(newVal, m.composerCursorByte()); !ok || "@"+q != m.atDismissedToken {
			m.atDismissedToken = ""
		}
	}
	var riskCmd tea.Cmd
	if m.composerMode == modeCommand {
		riskCmd = m.scheduleCommandRiskCheck(newVal)
	}
	m.resizeLayout()
	return batchNonNil(m.onComposerTextChanged(prevVal, newVal), riskCmd)
}

// handleComposerEnter sends the draft, or queues it while a turn runs. The composer is always live.
func (m Model) handleComposerEnter() (tea.Model, tea.Cmd) {
	if start, end, _, matches := m.activeAtMatches(); len(matches) > 0 {
		m.applyAtSelection(start, end, matches)
		return m, nil
	}
	rawVal := m.composer.Value()
	text := strings.TrimSpace(rawVal)
	if m.composerMode == modeQuestion {
		m.setComposerMode(modeNormal)
		m.resetComposerDraft()
		if text == "" {
			return m, nil
		}
		m.peek.Open, m.peek.Input, m.peek.ChangeID = true, "", ""
		return m.askInPeek(text)
	}
	if m.composerMode == modeCommand || (strings.HasPrefix(text, "!") && len(strings.TrimSpace(text[1:])) > 0) {
		cmdText := pick(m.composerMode == modeCommand, text, strings.TrimSpace(strings.TrimPrefix(text, "!")))
		if !m.localShellAllowed() {
			return m, m.setNotice(m.localShellNotice(), 2*noticeTTL)
		}
		m.setComposerMode(modeNormal)
		m.resetComposerDraft()
		if cmdText == "" || m.localCmdRunning {
			return m, nil
		}
		m.history, m.historyIdx = append(m.history, "!"+cmdText), -1
		return m.startLocalCommand(cmdText)
	}
	if m.focusedAgentID != "" && m.composerMode == modeNormal && text != "" && !strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "?") {
		m.resetComposerDraft()
		m.history, m.historyIdx = append(m.history, text), -1
		return m, m.cmdSteerAgent(m.focusedAgentID, text)
	}
	if text == "" {
		if m.focusedAgentID == "" && m.composerMode == modeNormal && len(m.liveAgents()) > 0 {
			if ag := m.selectedLiveAgent(); ag != nil {
				return m.diveAgent(*ag)
			}
		}
		return m, nil
	}
	if m.uploadingFiles > 0 {
		m.pendingSubmit = true
		return m, m.setNotice("Sends once the upload finishes", noticeTTL)
	}
	if matches := m.slashMatches(); len(matches) > 0 {
		chosen := matches[clampSlashIdx(m.slashIdx, len(matches))].Cmd
		if d := lookupSlashCommand(strings.ToLower(chosen)); d != nil && text != chosen {
			if d.zeroArg {
				text = chosen
			} else {
				m.selectSlashCommand(chosen)
				return m, nil
			}
		}
	}
	isAppCommand := false
	if strings.HasPrefix(text, "/") {
		if d := lookupSlashCommand(strings.ToLower(strings.Fields(text)[0])); d != nil && d.run != nil {
			isAppCommand = true
		}
	}
	if m.streaming && !isAppCommand {
		m.queued = append(m.queued, text)
		m.resetComposerDraft()
		m.history, m.historyIdx = append(m.history, text), -1
		m.resizeLayout()
		return m, m.setNotice("Queued, it sends when this turn ends", noticeTTL)
	}
	m.resetComposerDraft()
	m.history, m.historyIdx = append(m.history, text), -1
	return m.submitComposerText(text)
}

// sendNow interrupts the running turn and sends the draft, or the oldest queued message, at once.
func (m Model) sendNow() (tea.Model, tea.Cmd) {
	if !m.streaming {
		return m.handleComposerEnter()
	}
	text := strings.TrimSpace(m.composer.Value())
	queued := slices.Clone(m.queued)
	m.queued = nil
	if text == "" && len(queued) > 0 {
		text, queued = queued[0], queued[1:]
	}
	if text == "" {
		m.queued = queued
		return m, m.setNotice("Type a message first, Esc interrupts the turn", noticeTTL)
	}
	interruptCmd := m.interruptTurn()
	m.resetComposerDraft()
	m.queued = queued
	m.history, m.historyIdx = append(m.history, text), -1
	next, cmd := m.submitComposerText(text)
	return next, batchNonNil(interruptCmd, cmd)
}
