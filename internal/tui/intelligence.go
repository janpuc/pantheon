package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/localai"
)

// Async Bubble Tea messages for the Local Intelligence layer.

type ghostStreamDeltaMsg struct {
	seq    int
	scope  string
	mode   ComposerMode
	prefix string
	delta  string
	done   bool
	full   string
	ch     <-chan ghostStreamChunk
}

type ghostStreamChunk struct {
	delta string
	done  bool
	full  string
}

type nextStepChipMsg struct {
	seq   int
	scope string
	chip  string
}

type cmdRiskDebounceMsg struct {
	seq int
	cmd string
}

type cmdRiskResultMsg struct {
	seq  int
	cmd  string
	risk localai.CommandRisk
}

type approvalRiskMsg struct {
	command string
	risk    localai.CommandRisk
}

type cmdTriageMsg struct {
	itemIdx int
	summary string
}

type semanticTitleMsg struct {
	scope string
	title string
}

type appleRecoveryTickMsg struct{}

const appleRecoveryProbeInterval = 2 * time.Minute

type attachmentScanDoneMsg struct {
	uploaded  []brain.Artifact
	ocrText   string
	flagged   *pendingSecretAttachment
	err       error
	processed int
}

type pendingSecretAttachment struct {
	Path      string
	Filename  string
	Kinds     []string
	OCRText   string
	Remaining []string
}

const (
	ghostDebounceApple  = 60 * time.Millisecond
	ghostDebounceRemote = 300 * time.Millisecond
	cmdRiskDebounce     = 250 * time.Millisecond
)

func (m *Model) initLocalAI(cfg config.IntelligenceConfig) {
	m.intelCfg = cfg
	var remote localai.RemoteClient
	if m.client != nil {
		remote = m.client
	}
	m.localAI = localai.NewProvider(cfg.EffectiveProvider(), remote)
}

func (m Model) effectiveLocalAI() localai.Provider {
	if m.localAI != nil {
		return m.localAI
	}
	var remote localai.RemoteClient
	if m.client != nil {
		remote = m.client
	}
	return localai.NewProvider(m.intelCfg.EffectiveProvider(), remote)
}

// shouldScheduleAppleRecoveryProbe reports whether the 2-minute silent Apple ANE recovery tick should run.
// Strictly zero ticks on Linux/Windows/Intel (NativeCompiled == false) or when provider is "remote" or "off".
func (m Model) shouldScheduleAppleRecoveryProbe() bool {
	req := localai.NormalizeProviderMode(m.intelCfg.EffectiveProvider())
	if req != "auto" && req != "apple" {
		return false
	}
	prov := m.effectiveLocalAI()
	if prov == nil {
		return false
	}
	st := prov.Status()
	return st.NativeCompiled && st.Active != "apple"
}

func (m *Model) maybeArmAppleRecoveryProbe() tea.Cmd {
	if m.appleRecoveryArmed || !m.shouldScheduleAppleRecoveryProbe() {
		return nil
	}
	m.appleRecoveryArmed = true
	return tea.Tick(appleRecoveryProbeInterval, func(time.Time) tea.Msg {
		return appleRecoveryTickMsg{}
	})
}

func (m Model) handleAppleRecoveryTick() (tea.Model, tea.Cmd) {
	m.appleRecoveryArmed = false
	if !m.shouldScheduleAppleRecoveryProbe() {
		return m, nil
	}
	reqMode := m.intelCfg.EffectiveProvider()
	st := localai.InspectStatus(reqMode)
	if st.Active == "apple" && st.AppleAvailable {
		var remote localai.RemoteClient
		if m.client != nil {
			remote = m.client
		}
		promoted := localai.NewProvider(reqMode, remote)
		m.localAI = promoted
		if m.bridge != nil && promoted != nil && promoted.Name() != "off" {
			m.bridge.SetCommandClassifier(func(ctx context.Context, command, cwd string) localai.CommandRisk {
				risk, _ := promoted.ClassifyCommand(ctx, localai.ClassifyCommandRequest{Command: command, Cwd: cwd})
				return risk
			})
		}
		m.notice = "Apple Neural Engine ready"
		prewarmReq := m.buildPrewarmRequest(m.latestAssistantReplySnippet())
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			promoted.Prewarm(ctx, prewarmReq)
			return nil
		}
	}
	return m, m.maybeArmAppleRecoveryProbe()
}

func (m Model) ghostTypingDebounce() time.Duration {
	if p := m.effectiveLocalAI(); p != nil && p.Name() == "apple" {
		return ghostDebounceApple
	}
	return ghostDebounceRemote
}

func (m Model) latestAssistantReplySnippet() string {
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].Role == "assistant" && strings.TrimSpace(m.items[i].Text) != "" {
			txt := strings.TrimSpace(m.items[i].Text)
			if len(txt) > 500 {
				txt = txt[:500]
			}
			return txt
		}
	}
	return ""
}

func (m Model) buildCompleteRequest(prefix string) localai.CompleteRequest {
	req := localai.CompleteRequest{
		ProjectID:    m.project,
		Prefix:       prefix,
		Mode:         composerModeString(m.composerMode),
		LastReply:    m.latestAssistantReplySnippet(),
		LastLocalCmd: m.lastLocalCmdSummary,
		OCRContext:   m.attachmentOCR,
	}
	if m.pinnedDir != "" {
		req.LocalDir = ShortenLocalPath(m.pinnedDir)
		req.GitBranch = DetectLocalGitBranch(m.pinnedDir)
	}
	if len(m.recentLocalFiles) > 0 {
		req.RecentFiles = append([]string(nil), m.recentLocalFiles...)
	}
	return req
}

func (m Model) buildPrewarmRequest(lastReply string) localai.PrewarmRequest {
	if len(lastReply) > 500 {
		lastReply = lastReply[:500]
	}
	req := localai.PrewarmRequest{
		ProjectID:    m.project,
		LastReply:    lastReply,
		LastLocalCmd: m.lastLocalCmdSummary,
		OCRContext:   m.attachmentOCR,
	}
	if m.pinnedDir != "" {
		req.LocalDir = ShortenLocalPath(m.pinnedDir)
		req.GitBranch = DetectLocalGitBranch(m.pinnedDir)
	}
	if len(m.recentLocalFiles) > 0 {
		req.RecentFiles = append([]string(nil), m.recentLocalFiles...)
	}
	return req
}

func readNextGhostStreamDelta(seq int, scope string, mode ComposerMode, prefix string, ch <-chan ghostStreamChunk) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return ghostStreamDeltaMsg{seq: seq, scope: scope, mode: mode, prefix: prefix, done: true}
		}
		return ghostStreamDeltaMsg{
			seq:    seq,
			scope:  scope,
			mode:   mode,
			prefix: prefix,
			delta:  ev.delta,
			done:   ev.done,
			full:   ev.full,
			ch:     ch,
		}
	}
}

// cmdStreamGhostLocalAI streams completion tokens from the active local intelligence provider
// into the TUI ghost caret, cancelling immediately when ctx is cancelled by the next keystroke.
func (m Model) cmdStreamGhostLocalAI(ctx context.Context, seq int, scope string, mode ComposerMode, req localai.CompleteRequest) tea.Cmd {
	prov := m.effectiveLocalAI()
	if prov == nil || prov.Name() == "off" {
		return nil
	}
	ch := make(chan ghostStreamChunk, 32)
	go func() {
		defer close(ch)
		full, _ := prov.StreamComplete(ctx, req, func(delta string) {
			if delta == "" || ctx.Err() != nil {
				return
			}
			select {
			case ch <- ghostStreamChunk{delta: delta}:
			case <-ctx.Done():
			}
		})
		if ctx.Err() != nil {
			return
		}
		select {
		case ch <- ghostStreamChunk{done: true, full: full}:
		case <-ctx.Done():
		}
	}()
	return readNextGhostStreamDelta(seq, scope, mode, req.Prefix, ch)
}

// cmdPostTurnIntelligence runs after an assistant reply finishes:
// 1. Prewarm local model KV cache with the fresh turn context.
// 2. Generate a 2-5 word empty-composer next-step follow-up chip.
// 3. Update the live semantic OSC 0 terminal tab title.
func (m *Model) cmdPostTurnIntelligence(prompt, reply string) tea.Cmd {
	prov := m.effectiveLocalAI()
	if prov == nil || prov.Name() == "off" {
		return nil
	}
	var cmds []tea.Cmd

	// 1. Prewarm in background.
	if m.autocompleteEnabled && (m.intelCfg.AutocompleteEnabled() || m.intelCfg.NextStepChipEnabled()) {
		prewarmReq := m.buildPrewarmRequest(reply)
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			prov.Prewarm(ctx, prewarmReq)
			return nil
		})
	}

	// 2. Empty-composer next-step chip.
	if m.autocompleteEnabled && m.intelCfg.NextStepChipEnabled() && m.composerMode == modeNormal && strings.TrimSpace(m.composer.Value()) == "" {
		m.nextStepSeq++
		seq := m.nextStepSeq
		scope := m.project
		req := localai.NextStepRequest{
			ProjectID:    m.project,
			LastPrompt:   prompt,
			LastReply:    reply,
			LastLocalCmd: m.lastLocalCmdSummary,
		}
		if m.pinnedDir != "" {
			req.LocalDir = ShortenLocalPath(m.pinnedDir)
			req.GitBranch = DetectLocalGitBranch(m.pinnedDir)
		}
		if len(m.recentLocalFiles) > 0 {
			req.RecentFiles = append([]string(nil), m.recentLocalFiles...)
		}
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
			defer cancel()
			chip, err := prov.NextStep(ctx, req)
			if err != nil {
				return nil
			}
			chip = localai.SanitizeNextStep(chip)
			if chip == "" {
				return nil
			}
			return nextStepChipMsg{seq: seq, scope: scope, chip: chip}
		})
	}

	// 3. Live semantic terminal tab title (OSC 0).
	if m.intelCfg.SemanticTabTitleEnabled() && strings.TrimSpace(prompt) != "" {
		scope := m.project
		replySnip := strings.TrimSpace(reply)
		if len(replySnip) > 280 {
			replySnip = replySnip[:280]
		}
		req := localai.TabTitleRequest{
			Prompt:       prompt,
			ReplySnippet: replySnip,
			Project:      m.project,
		}
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
			defer cancel()
			title, err := prov.SummarizeTitle(ctx, req)
			if err != nil {
				return nil
			}
			title = localai.SanitizeTabTitle(title)
			if title == "" {
				return nil
			}
			return semanticTitleMsg{scope: scope, title: title}
		})
	}

	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// scheduleCommandRiskCheck computes a 0ms fast-path risk classification for ! Command Mode
// and schedules an async provider refinement after a 250ms typing pause when not authoritative.
func (m *Model) scheduleCommandRiskCheck(cmdStr string) tea.Cmd {
	trimmed := strings.TrimSpace(cmdStr)
	m.cmdRiskSeq++
	if m.composerMode != modeCommand || !m.intelCfg.CommandRiskEnabled() || trimmed == "" {
		m.cmdRiskPreview = nil
		m.cmdRiskCmd = ""
		return nil
	}
	fast, ok := localai.ClassifyCommandFast(trimmed)
	if ok {
		m.cmdRiskPreview = &fast
	} else {
		m.cmdRiskPreview = nil
	}
	m.cmdRiskCmd = trimmed
	if ok && fast.Authoritative {
		return nil
	}
	prov := m.effectiveLocalAI()
	if prov == nil || prov.Name() == "off" {
		return nil
	}
	seq := m.cmdRiskSeq
	return tea.Tick(cmdRiskDebounce, func(time.Time) tea.Msg {
		return cmdRiskDebounceMsg{seq: seq, cmd: trimmed}
	})
}

func (m Model) cmdRefineCommandRisk(seq int, cmdStr string) tea.Cmd {
	prov := m.effectiveLocalAI()
	if prov == nil || prov.Name() == "off" {
		return nil
	}
	cwd := m.pinnedDir
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		r, err := prov.ClassifyCommand(ctx, localai.ClassifyCommandRequest{
			Command: cmdStr,
			Cwd:     cwd,
		})
		if err != nil || r.Risk == "" {
			return nil
		}
		return cmdRiskResultMsg{seq: seq, cmd: cmdStr, risk: r}
	}
}

func (m *Model) startApprovalRiskCheck(ap *LocalApprovalRequest) tea.Cmd {
	if ap == nil || ap.Kind != "exec" || !m.intelCfg.CommandRiskEnabled() {
		m.approvalRisk = nil
		return nil
	}
	cmdStr := strings.TrimSpace(ap.Command)
	if cmdStr == "" {
		m.approvalRisk = nil
		return nil
	}
	fast, ok := localai.ClassifyCommandFast(cmdStr)
	if ok {
		m.approvalRisk = &fast
	} else {
		m.approvalRisk = nil
	}
	if ok && fast.Authoritative {
		return nil
	}
	prov := m.effectiveLocalAI()
	if prov == nil || prov.Name() == "off" {
		return nil
	}
	cwd := ap.Cwd
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 1800*time.Millisecond)
		defer cancel()
		r, err := prov.ClassifyCommand(ctx, localai.ClassifyCommandRequest{
			Command: cmdStr,
			Cwd:     cwd,
		})
		if err != nil || r.Risk == "" {
			return nil
		}
		return approvalRiskMsg{command: cmdStr, risk: r}
	}
}

func (m Model) cmdTriageFailedLocalCmd(itemIdx int, res LocalShellResult) tea.Cmd {
	if res.ExitCode == 0 || !m.intelCfg.CommandTriageEnabled() {
		return nil
	}
	prov := m.effectiveLocalAI()
	if prov == nil || prov.Name() == "off" {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		defer cancel()
		summary, err := prov.TriageOutput(ctx, localai.TriageOutputRequest{
			Command:  res.Command,
			ExitCode: res.ExitCode,
			Output:   res.Combined,
		})
		if err != nil {
			return nil
		}
		summary = localai.SanitizeTriageSummary(summary)
		if summary == "" {
			return nil
		}
		return cmdTriageMsg{itemIdx: itemIdx, summary: summary}
	}
}

// cmdScanAndUploadFiles scans local files before uploading (OCR on images + high-precision secret guard).
// Clean files upload immediately; any file with secret findings pauses and surfaces the amber confirmation bar.
func (m Model) cmdScanAndUploadFiles(paths []string) tea.Cmd {
	return m.cmdScanAndUploadFilesCtx(context.Background(), paths)
}

func (m Model) cmdScanAndUploadFilesCtx(parent context.Context, paths []string) tea.Cmd {
	if len(paths) == 0 {
		return nil
	}
	prov := m.effectiveLocalAI()
	ocrEnabled := m.intelCfg.ScreenshotOCREnabled()
	client := m.client
	projID := m.project

	return func() tea.Msg {
		if parent == nil {
			parent = context.Background()
		}
		ctx, cancel := context.WithTimeout(parent, 60*time.Second)
		defer cancel()
		var uploaded []brain.Artifact
		var ocrSnippets []string
		processed := 0

		for i, p := range paths {
			if ctx.Err() != nil {
				return attachmentScanDoneMsg{
					uploaded:  uploaded,
					ocrText:   strings.Join(ocrSnippets, " "),
					err:       ctx.Err(),
					processed: len(paths),
				}
			}
			scan := localai.ScanAttachment(ctx, prov, p, ocrEnabled)
			if len(scan.Findings) > 0 {
				kinds := make([]string, 0, len(scan.Findings))
				for _, f := range scan.Findings {
					kinds = append(kinds, f.Kind)
				}
				rem := append([]string(nil), paths[i+1:]...)
				return attachmentScanDoneMsg{
					uploaded: uploaded,
					ocrText:  strings.Join(ocrSnippets, " "),
					flagged: &pendingSecretAttachment{
						Path:      p,
						Filename:  filepath.Base(p),
						Kinds:     kinds,
						OCRText:   scan.OCRText,
						Remaining: rem,
					},
					processed: processed + 1,
				}
			}
			if scan.OCRText != "" {
				ocrSnippets = append(ocrSnippets, scan.OCRText)
			}
			processed++
			if client == nil {
				continue
			}
			art, err := client.UploadArtifact(ctx, p, projID)
			if err != nil {
				return attachmentScanDoneMsg{
					uploaded:  uploaded,
					ocrText:   strings.Join(ocrSnippets, " "),
					err:       err,
					processed: len(paths),
				}
			}
			if art != nil {
				uploaded = append(uploaded, *art)
			}
		}
		return attachmentScanDoneMsg{
			uploaded:  uploaded,
			ocrText:   strings.Join(ocrSnippets, " "),
			processed: processed,
		}
	}
}

func (m *Model) appendOCRContext(snippet string) {
	s := strings.TrimSpace(snippet)
	if s == "" {
		return
	}
	if m.attachmentOCR != "" {
		s = m.attachmentOCR + " " + s
	}
	if len(s) > 480 {
		s = s[len(s)-480:]
	}
	m.attachmentOCR = strings.TrimSpace(s)
}

func renderRiskBadge(theme Theme, r *localai.CommandRisk) string {
	if r == nil || r.Risk == "" {
		return ""
	}
	var pill string
	switch r.Risk {
	case localai.RiskDestructive:
		pill = theme.BadgeErr.Render("destructive")
	case localai.RiskMutating:
		pill = theme.BadgeWarn.Render("mutating")
	default:
		pill = theme.MetaText.Render("read-only")
	}
	if gloss := strings.TrimSpace(r.Gloss); gloss != "" {
		return pill + "  " + theme.MetaText.Render(gloss)
	}
	return pill
}

func renderSecretGuardBar(theme Theme, p *pendingSecretAttachment, width int) string {
	if p == nil {
		return ""
	}
	kinds := strings.Join(p.Kinds, ", ")
	if kinds == "" {
		kinds = "secret"
	}
	fileLbl := truncateStr(p.Filename, maxInt(14, width-56))
	msg := fmt.Sprintf("  %s %s (%s)   %s  %s",
		theme.BadgeWarn.Render("Possible secret in"),
		lipgloss.NewStyle().Foreground(theme.Text).Bold(true).Render(fileLbl),
		kinds,
		theme.BadgeWarn.Render("[Attach anyway (y)]"),
		theme.BadgeOK.Render("[Drop (n)]"),
	)
	return theme.RuleColored(maxInt(20, width-1), theme.Warning) + "\n" + msg
}

func (m Model) handleIntelligenceCommand(rest string) (tea.Model, tea.Cmd) {
	fields := strings.Fields(rest)
	path := m.configPath
	if path == "" {
		path = config.DefaultTOMLPath()
	}
	if len(fields) == 0 {
		prov := m.effectiveLocalAI()
		st := prov.Status()
		lines := []string{
			fmt.Sprintf("Local intelligence: active=%s requested=%s", st.Active, st.Requested),
			fmt.Sprintf("  apple_ane=%v  vision=%v", st.AppleAvailable, st.VisionAvailable),
		}
		if st.FallbackReason != "" {
			lines = append(lines, "  note: "+st.FallbackReason)
		}
		lines = append(lines,
			fmt.Sprintf("  autocomplete=%v  next_step_chip=%v  command_risk=%v",
				m.intelCfg.AutocompleteEnabled(), m.intelCfg.NextStepChipEnabled(), m.intelCfg.CommandRiskEnabled()),
			fmt.Sprintf("  command_triage=%v  semantic_tab_title=%v  screenshot_ocr=%v",
				m.intelCfg.CommandTriageEnabled(), m.intelCfg.SemanticTabTitleEnabled(), m.intelCfg.ScreenshotOCREnabled()),
			"Usage: /intelligence provider <auto|apple|remote|off> | /intelligence <feature> <on|off>",
		)
		m.items = append(m.items, ChatItem{Role: "system", Text: strings.Join(lines, "\n")})
		m.refreshViewportContent()
		return m, nil
	}

	key := strings.ToLower(strings.TrimSpace(fields[0]))
	if len(fields) == 1 && (key == "auto" || key == "apple" || key == "remote" || key == "off") {
		fields = []string{"provider", key}
		key = "provider"
	}
	if len(fields) < 2 {
		m.items = append(m.items, ChatItem{
			Role: "system",
			Text: "Usage: /intelligence provider <auto|apple|remote|off> or /intelligence <autocomplete|next_step_chip|command_risk|command_triage|semantic_tab_title|screenshot_ocr> <on|off>",
		})
		m.refreshViewportContent()
		return m, nil
	}
	val := strings.TrimSpace(fields[1])
	cfg := config.LoadFromDir(filepath.Dir(path))
	cfg.Intelligence = m.intelCfg
	if err := cfg.SetField("intelligence."+key, val); err != nil {
		m.items = append(m.items, ChatItem{Role: "error", Text: err.Error()})
		m.refreshViewportContent()
		return m, nil
	}
	m.intelCfg = cfg.Intelligence
	m.autocompleteEnabled = cfg.AutocompleteEnabled()
	m.initLocalAI(m.intelCfg)
	if !m.autocompleteEnabled {
		m.clearGhost()
	}
	if !m.intelCfg.SemanticTabTitleEnabled() {
		m.semanticTitle = ""
		m.syncProgramStatus()
	}
	if !m.intelCfg.CommandRiskEnabled() {
		m.cmdRiskPreview = nil
		m.approvalRisk = nil
	}
	saveNote := "saved"
	if err := config.SaveTOML(path, cfg); err != nil {
		saveNote = "save error: " + err.Error()
	}
	st := m.effectiveLocalAI().Status()
	m.notice = fmt.Sprintf("intelligence.%s = %s (active=%s)", key, val, st.Active)
	m.items = append(m.items, ChatItem{
		Role: "system",
		Text: fmt.Sprintf("Updated intelligence.%s = %s (active=%s, %s)", key, val, st.Active, saveNote),
	})
	m.refreshPaletteItems()
	m.refreshViewportContent()
	return m, nil
}
