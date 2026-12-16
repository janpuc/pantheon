package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/localai"
	"github.com/janpuc/pantheon/internal/usage"
)

type ViewTab int

const (
	TabStream ViewTab = iota
	TabForge
	TabInbox
	TabProjects
)

const (
	animTickInterval       = 120 * time.Millisecond
	pickerWheelMinInterval = 45 * time.Millisecond
	ghostDebounceChain     = 80 * time.Millisecond
)

type apiMsg[T any] struct {
	val T
	err error
}

type (
	statusMsg struct {
		status *StatusPayload
		err    error
	}
	inboxMsg struct {
		cards []brain.Task
		err   error
	}
	artifactMsg struct {
		id      string
		bundle  *ArtifactBundle
		inspect bool
		err     error
	}
	projectsMsg struct {
		projects []brain.Project
		claims   []brain.Claim
		err      error
	}
	projectDetailMsg struct {
		detail   *ProjectDetail
		stepRail []brain.RunStep
		err      error
	}
	runStepsMsg struct {
		runID string
		steps []brain.RunStep
		err   error
	}
	actionNoteMsg struct {
		note    string
		err     error
		refresh bool
	}
	filesUploadedMsg struct {
		artifacts []brain.Artifact
		err       error
	}
	streamChunkMsg struct {
		chunk SSEChunk
		ch    <-chan SSEChunk
		peek  bool
	}
	tickMsg struct {
		gen int
		at  time.Time
	}
	ctrlCResetMsg struct{ seq int }
	linkOpenedMsg struct {
		label string
		err   error
	}
	ghostDebounceMsg struct {
		seq           int
		scope, prefix string
		mode          ComposerMode
	}
	ghostPrefetchMsg struct {
		scope, target, suffix string
		mode                  ComposerMode
	}
	undoDoneMsg struct {
		prompt string
		retry  bool
		err    error
	}
	localCmdDoneMsg struct {
		itemIdx int
		res     LocalShellResult
		err     error
	}
	bridgeEventMsg        struct{ ev LocalBridgeEvent }
	bootSplashDoneMsg     struct{}
	sanctuaryIdleCheckMsg struct{ gen int }
	workerDetailLoadedMsg struct {
		runID  string
		steps  []brain.RunStep
		steers []brain.RunSteer
		err    error
	}
	workerActionDoneMsg struct {
		note, runID               string
		err                       error
		refreshRuns, refreshSteps bool
	}
	artifactPulledMsg struct {
		filenames []string
		err       error
		target    string
	}
	localRefsUploadedMsg struct {
		prompt, projectID, modelName string
		fork                         bool
		attached                     []brain.Artifact
		attachIDs                    []string
		ctxFiles                     []LocalContextFile
		cacheAdds                    map[string]brain.Artifact
		uploadCount                  int
		err                          error
	}
	realtimeStartedMsg struct {
		ch     <-chan RealtimePulse
		cancel context.CancelFunc
	}
	realtimePulseMsg struct {
		pulse  RealtimePulse
		ch     <-chan RealtimePulse
		closed bool
	}
	inlineImageLoadedMsg struct {
		artifactID string
		maxCols    int
		entry      kittyImgEntry
		err        error
	}
)

// Model is the top-level Bubble Tea model for the Pantheon TUI.
type Model struct {
	client                                              *Client
	theme                                               Theme
	width, height                                       int
	ready, autoScroll, toolsExpanded, streaming         bool
	autocompleteEnabled, tickActive, localCmdRunning    bool
	bridgeConnected, bootSplashActive, sanctuaryActive  bool
	appleRecoveryArmed, usageOpen, shortcutsOpen        bool
	refreshingQ, pendingSubmit, exitArmed, hadActiveRun bool
	focused, inlineImagesEnabled, isSSH                 bool
	realtimeConnected, inboxLoadedOnce                  bool
	activeTab                                           ViewTab
	project, ghostSuffix, ghostPrefetchKey              string
	lastLocalCmdSummary, streamStatusPhase              string
	streamStatusMessage, pinnedDir, localFilesRoot      string
	atDismissedToken, cmdRiskCmd, semanticTitle         string
	attachmentOCR, configPath, hoveredTarget            string
	exitHint, notice, lastOutcomeMsg                    string
	lastOutcome                                         ProgramState
	composerMode                                        ComposerMode
	status                                              *StatusPayload
	items                                               []ChatItem
	viewport                                            viewport.Model
	composer                                            textarea.Model
	expandedTools, expandedThinking, expandedMemories   map[int]bool
	expandedLiveTools                                   map[string]bool
	streamCache                                         *streamItemCache
	history, recentLocalFiles, localAutoAllow           []string
	localFiles, streamDocLines, uploadingNames          []string
	historyIdx, ghostSeq, streamApproxTk                int
	animFrame, tickGen, atIdx, idleCheckGen             int
	workerPollGen, workerStepsPollGen                   int
	realtimeFallbackGen, progressErrClearSeq            int
	nextStepSeq, cmdRiskSeq, slashIdx, noticeSeq        int
	usageScroll, shortcutsScroll, bgFetching            int
	uploadingFiles, nextAttachID, armedDeleteAttID      int
	sgrState, sgrSeq, exitSeq                           int
	streamTTFTMs, lastTTFTMs                            int64
	streamTokSec, lastTokSec                            float64
	ghostCancel, ghostPrefetchCancel, streamCancel      context.CancelFunc
	localCmdCancel, uploadCancel                        context.CancelFunc
	realtimeCancel                                      context.CancelFunc
	realtimeCtx                                         context.Context
	realtimeCh                                          <-chan RealtimePulse
	ghostCache                                          ghostLRU
	streamStart, pickerWheelLast, bootSplashStart       time.Time
	lastInputAt, uploadStart, sgrStartedAt              time.Time
	nowFn                                               func() time.Time
	localCfg                                            config.LocalConfig
	uiCfg                                               config.UIConfig
	intelCfg                                            config.IntelligenceConfig
	keys                                                config.KeyMap
	uploadedFileCache                                   map[string]brain.Artifact
	bridge                                              *LocalBridgeClient
	pendingApproval                                     *LocalApprovalRequest
	workers                                             WorkerInspectorState
	localAI                                             localai.Provider
	haptics                                             *HapticsEngine
	cmdRiskPreview, approvalRisk                        *localai.CommandRisk
	pendingSecret                                       *pendingSecretAttachment
	inbox                                               InboxState
	projects                                            ProjectsState
	palette                                             PaletteState
	peek                                                PeekState
	streamToolLines                                     []LineRange
	streamTurnLines                                     []int
	streamLinks                                         []LinkHit
	selection                                           TextSelection
	pendingAttachments                                  []brain.Artifact
	composerAttachments                                 []ComposerAttachment
	statusReporter                                      *StatusReporter
	progressReporter                                    *ProgressReporter
	kittyCache                                          *kittyImgCache
	kittyFetching                                       map[string]bool
	knownInboxIDs                                       map[string]bool
	knownForgeWaitingIDs                                map[string]brain.ForgeChangeStatus
	forgeLoadedOnce                                     bool
	forgeChanges                                        []brain.ForgeChange
	forgeIdx                                            int
	forgeTab                                            forgeInspectorTab
	forgeShowRawDiff                                    bool
	forgeScroll                                         int
	forgeActionPending                                  string
	forgeHoverTarget                                    string
	forgeRunSteps                                       []brain.RunStep
	forgeRunSteers                                      []brain.RunSteer
	forgeRunStepsID                                     string
	forgeSteerMode                                      bool
	forgeSteerImmediate                                 bool
	forgeSteerInput                                     string
	forgeCancelConfirm                                  bool
	forgeExportMode                                     bool
	forgeExportInput                                    string
	forgeStatusNote                                     string
	forgeXRayMode                                       bool
	forgeXRayEvents                                     []brain.ForgeXRayEvent
	forgeXRayChangeID                                   string
	forgeXRayLoading                                    bool
	forgeTraceSpans                                     []brain.TraceSpan
	forgeTraceRunID                                     string
	forgeTraceLoading                                   bool
	forgeForkMode                                       bool
	forgeForkInput                                      string
	forgeForkStepNum                                    int
	forgePendingSelectID                                string
	forgeCheckpoints                                    map[string][]brain.ForgeCheckpoint
	forgeSymbolsCount                                   map[string]int
}

// RunOptions configures interactive Pantheon TUI launch.
type RunOptions struct {
	BaseURL, Token, InitialProject, PinnedDir, Theme string
	Local                                            config.LocalConfig
	LocalAutoAllow                                   []string
	UI                                               config.UIConfig
	KeyBindings                                      config.KeyBindings
	Autocomplete                                     bool
	Intelligence                                     config.IntelligenceConfig
	Haptics                                          config.HapticsConfig
}

func NewModel(client *Client, initialProject string) Model {
	return NewModelWithTheme(client, initialProject, "dark")
}

func applyComposerTheme(ta *textarea.Model, theme Theme) {
	ta.FocusedStyle.Base, ta.FocusedStyle.CursorLine = lipgloss.Style{}, lipgloss.Style{}
	ta.FocusedStyle.Prompt, ta.FocusedStyle.Placeholder, ta.FocusedStyle.Text = theme.BadgeInfo, theme.MetaText, theme.TextStyle
	ta.BlurredStyle.Base, ta.BlurredStyle.CursorLine, ta.BlurredStyle.Prompt = lipgloss.Style{}, lipgloss.Style{}, theme.MetaText
	ta.Cursor.Style, ta.Cursor.TextStyle = theme.DiffHunk, theme.TextStyle
}

func NewModelWithTheme(client *Client, initialProject, themeName string) Model {
	theme, ta := ThemeByName(themeName), textarea.New()
	ta.Placeholder, ta.ShowLineNumbers, ta.CharLimit = defaultComposerPlaceholder, false, 16000
	ta.SetWidth(76)
	ta.SetHeight(1)
	ta.SetPromptFunc(2, func(lineIdx int) string { return pick(lineIdx == 0, "› ", "  ") })
	applyComposerTheme(&ta, theme)
	ta.Cursor.SetMode(cursor.CursorStatic)
	ta.Focus()

	kCache := newKittyImgCache(kittyImgCacheMax)
	m := Model{
		client: client, theme: theme, activeTab: TabStream, project: initialProject,
		viewport: viewport.New(80, 20), composer: ta, keys: config.DefaultKeyMap(),
		configPath: config.DefaultTOMLPath(), autoScroll: true, focused: true, streamCache: newStreamItemCache(),
		autocompleteEnabled: true, historyIdx: -1, localAutoAllow: config.DefaultLocalAutoAllowCommands(),
		uploadedFileCache: make(map[string]brain.Artifact), uiCfg: config.DefaultUIConfig(),
		lastInputAt: time.Now(), intelCfg: config.DefaultIntelligenceConfig(),
		haptics:       NewHapticsEngine(config.DefaultHapticsConfig()),
		kittyCache:    kCache,
		kittyFetching: make(map[string]bool),
		knownInboxIDs: make(map[string]bool),
		inbox:         InboxState{PreviewBundles: make(map[string]*ArtifactBundle), KittyCache: kCache},
	}
	m.initLocalAI(m.intelCfg)
	return m
}

// NewSSHModel constructs a pure remote-first TUI Model bound to a per-session lipgloss.Renderer for SSH serving.
func NewSSHModel(opts RunOptions, renderer *lipgloss.Renderer) Model {
	m := NewModelWithTheme(NewClient(opts.BaseURL, opts.Token), opts.InitialProject, opts.Theme)
	if renderer != nil {
		m.theme = ThemeByNameWithRenderer(opts.Theme, renderer)
		applyComposerTheme(&m.composer, m.theme)
	}
	m.keys = opts.KeyBindings.Merge()
	intelCfg := opts.Intelligence
	if intelCfg == (config.IntelligenceConfig{}) {
		intelCfg = config.DefaultIntelligenceConfig()
	}
	m.initLocalAI(intelCfg)
	disabled := false
	m.haptics = NewHapticsEngine(config.HapticsConfig{Enabled: &disabled})
	m.autocompleteEnabled = opts.Autocomplete && m.intelCfg.AutocompleteEnabled()
	m.uiCfg = opts.UI.Merge()
	if m.uiCfg.BootSplashEnabled() && m.uiCfg.EffectiveBootSplashMs() > 0 {
		m.startBootSplash()
	}
	m.pinnedDir, m.bridge, m.localFiles, m.localFilesRoot = "", nil, nil, ""
	m.isSSH = true
	m.inlineImagesEnabled = false
	m.inbox.InlineImagesEnabled = false
	m.statusReporter = NewStatusReporter(nil, false)
	m.progressReporter = NewProgressReporter(nil, false)
	return m
}

// RunWithConfig starts the Pantheon TUI with full workspace, keybinding, theme, and autocomplete options.
func RunWithConfig(opts RunOptions) (retErr error) {
	isTTY := stdoutIsTTY()
	reporter := NewDefaultStatusReporter()
	defer reporter.Reset()
	progReporter := NewDefaultProgressReporter()
	defer progReporter.Reset()

	rtCtx, rtCancel := context.WithCancel(context.Background())
	defer rtCancel()

	m := NewModelWithTheme(NewClient(opts.BaseURL, opts.Token), opts.InitialProject, opts.Theme)
	m.keys = opts.KeyBindings.Merge()
	intelCfg := opts.Intelligence
	if intelCfg == (config.IntelligenceConfig{}) {
		intelCfg = config.DefaultIntelligenceConfig()
	}
	m.initLocalAI(intelCfg)
	m.haptics = NewHapticsEngine(opts.Haptics)
	m.autocompleteEnabled = opts.Autocomplete && m.intelCfg.AutocompleteEnabled()
	m.uiCfg = opts.UI.Merge()
	m.inlineImagesEnabled = SupportsKittyGraphics(isTTY, m.uiCfg.InlineImagesEnabled(), false, os.Getenv)
	m.inbox.InlineImagesEnabled = m.inlineImagesEnabled
	if m.inlineImagesEnabled {
		defer reporter.ClearKittyImages()
	}
	if m.uiCfg.BootSplashEnabled() && m.uiCfg.EffectiveBootSplashMs() > 0 {
		m.startBootSplash()
	}
	m.localCfg = opts.Local
	if opts.LocalAutoAllow != nil {
		m.localAutoAllow = slices.Clone(opts.LocalAutoAllow)
		if m.localCfg.AutoAllowCommands == nil {
			m.localCfg.AutoAllowCommands = slices.Clone(opts.LocalAutoAllow)
		}
	}
	if strings.TrimSpace(opts.PinnedDir) != "" {
		m.setPinnedDir(opts.PinnedDir)
		if m.ensureBridgeStarted() != nil {
			defer m.stopBridge()
		}
	}
	m.statusReporter = reporter
	m.progressReporter = progReporter
	m.realtimeCtx = rtCtx
	reporter.SetTitle(m.terminalTitleContext())
	reporter.Report(ProgramStatus{State: ProgramStateIdle, App: defaultProgramStatusApp})
	defer func() {
		if r := recover(); r != nil {
			retErr = fmt.Errorf("terminal UI recovered from an unexpected error: %v", r)
		}
	}()
	progOpts := []tea.ProgramOption{tea.WithAltScreen(), tea.WithMouseAllMotion(), tea.WithReportFocus()}
	if SupportsSyncOutput(isTTY, os.Getenv) {
		progOpts = append(progOpts, tea.WithOutput(NewSyncOutputWriter(os.Stdout)))
	}
	_, err := tea.NewProgram(m, progOpts...).Run()
	return err
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink, tickAnimAfter(m.tickGen), m.cmdFetchStatus(), m.cmdFetchEvents(), m.cmdFetchInbox(), m.cmdFetchProjects(), m.cmdFetchForgeChanges()}
	if m.client != nil && strings.TrimSpace(m.client.BaseURL) != "" {
		cmds = append(cmds, m.cmdStartRealtime())
	}
	if m.bootSplashActive {
		d := time.Duration(m.uiCfg.EffectiveBootSplashMs()) * time.Millisecond
		if d <= 0 {
			cmds = append(cmds, func() tea.Msg { return bootSplashDoneMsg{} })
		} else {
			cmds = append(cmds, tea.Tick(d, func(time.Time) tea.Msg { return bootSplashDoneMsg{} }))
		}
	}
	if m.bridge != nil {
		cmds = append(cmds, waitBridgeEvent(m.bridge.Events))
	}
	return batchNonNil(append(cmds, m.scheduleSanctuaryIdleCheck(), m.maybeArmAppleRecoveryProbe())...)
}

func cancelAndClear(fn *context.CancelFunc) {
	if *fn != nil {
		(*fn)()
		*fn = nil
	}
}

func (m *Model) setNotice(msg string, d time.Duration) tea.Cmd {
	m.noticeSeq++
	m.notice = msg
	return tickSeqAfter("notice", m.noticeSeq, d)
}

func (m *Model) setErrNotice(prefix string, err error) {
	clean := FormatUserErrorSummary(err)
	m.notice, m.lastOutcome, m.lastOutcomeMsg = prefix+clean, ProgramStateError, FirstLine(clean)
}

func (m *Model) resetExpandedStates() {
	m.expandedTools, m.expandedLiveTools, m.expandedThinking, m.expandedMemories = nil, nil, nil, nil
}
func (m *Model) resetComposerDraft() {
	m.clearGhost()
	m.slashIdx = 0
	m.composer.Reset()
	m.syncComposerHeight()
}

func (m Model) baseURL() string {
	if m.client != nil {
		return m.client.BaseURL
	}
	return ""
}
func (m Model) foregroundModel() string {
	if m.status != nil {
		return m.status.ForegroundModel
	}
	return ""
}
func (m Model) recentRuns() []brain.Run {
	if m.status != nil {
		return m.status.RecentRuns
	}
	return nil
}
func (m Model) renderUsageBox(w, h int) (string, int) {
	var quotas []usage.PlanQuota
	var ledger []TankUsageLedger
	if m.status != nil {
		quotas, ledger = m.status.Quotas, m.status.Usage
	}
	return RenderUsageBox(m.theme, quotas, ledger, m.refreshingQ, w, h, m.usageScroll)
}

func (m *Model) pushItem(it ChatItem) {
	m.items = append(m.items, it)
	m.refreshViewportContent()
}

func (m *Model) selectSlashCommand(cmd string) {
	m.setComposerValue(cmd + " ")
	m.slashIdx = 0
	m.clearGhost()
}

func findActiveRun(runs []brain.Run) *brain.Run {
	if i := slices.IndexFunc(runs, func(r brain.Run) bool { return r.Status == "running" || r.Status == "queued" }); i >= 0 {
		return &runs[i]
	}
	return nil
}
func (m Model) firstActiveRun() *brain.Run { return findActiveRun(m.recentRuns()) }

func (m Model) activeRunStep(r *brain.Run) (phase, model string) {
	phase, model = r.Status, shortName(r.Model)
	if m.status != nil {
		if st, ok := m.status.ActiveRunSteps[r.ID]; ok {
			return defaultIfEmpty(st.Phase, phase), pick(st.Model != "", shortName(st.Model), model)
		}
	}
	return phase, model
}

func (m Model) needsViewportTickRebuild() bool {
	if m.bootSplashActive || m.sanctuaryActive || m.activeTab != TabStream {
		return false
	}
	if m.emptyCanvasVisible() || m.localCmdRunning {
		return true
	}
	cur := m.activeStreamingAssistantItem()
	if !m.streaming || cur == nil {
		return false
	}
	if strings.TrimSpace(cur.Thinking) != "" && strings.TrimSpace(cur.Text) == "" && len(cur.ToolTraces) == 0 {
		return true
	}
	return slices.ContainsFunc(cur.ToolTraces, func(tr engine.ToolTrace) bool {
		return !isInternalHousekeepingTool(tr.Name) && strings.TrimSpace(tr.Output) == "" && tr.DurationMs == 0
	})
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height, m.ready = msg.Width, msg.Height, true
		m.syncComposerHeight()
		m.resizeLayout()
		m.refreshViewportContent()
	case tea.FocusMsg:
		m.focused = true
	case tea.BlurMsg:
		m.focused = false
	case realtimeStartedMsg:
		m.realtimeCh, m.realtimeCancel = msg.ch, msg.cancel
		return m, waitRealtimePulse(msg.ch)
	case realtimePulseMsg:
		return m.handleRealtimePulse(msg)
	case inlineImageLoadedMsg:
		if m.kittyFetching != nil {
			delete(m.kittyFetching, fmt.Sprintf("%s:%d", msg.artifactID, msg.maxCols))
		}
		if msg.err == nil && msg.entry.seq != "" && m.kittyCache != nil {
			m.kittyCache.Put(kittyImgCacheKey{artifactID: msg.artifactID, maxCols: msg.maxCols}, msg.entry)
			if m.activeTab == TabStream {
				m.refreshViewportContent()
			}
		}
	case tickMsg:
		if msg.gen != m.tickGen {
			return m, nil
		}
		if m.bootSplashActive || m.sanctuaryActive || m.workers.Open || m.streaming || m.localCmdRunning || m.peek.Streaming ||
			m.bgFetching > 0 || m.refreshingQ || m.uploadingFiles > 0 || len(m.uploadingNames) > 0 || m.hasActiveRuns() ||
			m.hasForgingChanges() || m.forgeActionPending != "" || m.forgeXRayLoading || m.forgeTraceLoading ||
			m.emptyCanvasVisible() || (m.activeTab == TabForge && len(m.forgeChanges) == 0) || (m.activeTab == TabInbox && len(m.inbox.Cards) == 0) {
			m.tickActive = true
			m.animFrame = (m.animFrame + 1) % 100000
			m.inbox.AnimFrame, m.projects.AnimFrame = m.animFrame, m.animFrame
			if m.needsViewportTickRebuild() {
				m.refreshViewportContent()
			}
			if (m.streaming || m.localCmdRunning || m.uploadingFiles > 0) && m.animFrame%4 == 0 {
				m.syncProgramStatus()
			}
			return m, tickAnimAfter(m.tickGen)
		}
		m.tickActive = false
	case bootSplashDoneMsg:
		if m.bootSplashActive {
			m.dismissSplashOrSanctuary()
		}
	case sanctuaryIdleCheckMsg:
		idleSec := m.uiCfg.EffectiveSanctuaryIdleSeconds()
		if msg.gen != m.idleCheckGen || idleSec <= 0 || m.sanctuaryActive || m.bootSplashActive {
			return m, nil
		}
		if !m.streaming && !m.localCmdRunning && !m.peek.Streaming && strings.TrimSpace(m.composer.Value()) == "" &&
			m.now().Sub(m.lastInputAt) >= time.Duration(idleSec)*time.Second {
			m.sanctuaryActive = true
			return m, m.ensureAnimTick()
		}
		return m, m.scheduleSanctuaryIdleCheck()
	case seqMsg:
		switch msg.kind {
		case "worker_poll":
			if !m.realtimeConnected && msg.seq == m.workerPollGen && (m.workers.Open || m.hasActiveRuns()) {
				return m, m.cmdFetchWorkerRuns()
			}
		case "worker_steps":
			if !m.realtimeConnected && msg.seq == m.workerStepsPollGen && m.workers.Open {
				if sel := m.workers.selectedRun(); sel != nil && sel.ID == msg.id && isRunActiveStatus(sel.Status) {
					return m, m.cmdFetchWorkerDetail(sel.ID)
				}
			}
		case "realtime_fallback":
			if !m.realtimeConnected && msg.seq == m.realtimeFallbackGen && m.client != nil && m.client.BaseURL != "" {
				cmds := []tea.Cmd{m.cmdFetchStatus(), m.cmdFetchInbox(), m.cmdFetchForgeChanges(), m.scheduleRealtimeFallbackPoll()}
				if m.workers.Open || m.hasActiveRuns() {
					cmds = append(cmds, m.cmdFetchWorkerRuns())
				}
				return m, batchNonNil(cmds...)
			}
		case "progress_err_clear":
			if msg.seq == m.progressErrClearSeq && m.lastOutcome == ProgramStateError {
				m.lastOutcome, m.lastOutcomeMsg = "", ""
				m.syncProgramStatus()
			}
		case "cmd_risk":
			if msg.seq == m.cmdRiskSeq && m.composerMode == modeCommand && strings.TrimSpace(m.composer.Value()) == msg.id {
				return m, m.classifyCommandAsync(msg.id, m.pinnedDir, 2*time.Second, msg.seq, false)
			}
		case "sgr_flush":
			if m.sgrState == 1 && msg.seq == m.sgrSeq {
				m.sgrState = 0
				return m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'['}})
			}
		case "sel_flash":
			if msg.seq == m.selection.FlashSeq && !m.selection.Dragging {
				m.selection = TextSelection{}
			}
		case "notice":
			if msg.seq == m.noticeSeq {
				m.notice = ""
			}
		case "apple_recovery":
			return m.handleAppleRecoveryTick()
		}
	case apiMsg[[]brain.Run]:
		m.workers.Loading = false
		if msg.err != nil {
			if m.workers.Open {
				m.workers.StatusNote = FormatUserErrorSummary(msg.err)
			}
			return m, nil
		}
		m.mergeWorkerRuns(msg.val)
		var cmds []tea.Cmd
		if sel := m.workers.selectedRun(); m.workers.Open && sel != nil && sel.ID != m.workers.SelectedRunID {
			m.workers.SelectedRunID = sel.ID
			cmds = append(cmds, m.cmdFetchWorkerDetail(sel.ID))
		}
		if m.hasActiveRuns() || m.workers.Open {
			cmds = append(cmds, m.scheduleWorkerPoll(), m.ensureAnimTick())
		}
		return m, batchNonNil(cmds...)
	case workerDetailLoadedMsg:
		if msg.err != nil {
			if m.workers.Open {
				m.workers.StatusNote = FormatUserErrorSummary(msg.err)
			}
		} else if sel := m.workers.selectedRun(); sel != nil && sel.ID == msg.runID {
			m.workers.Steps, m.workers.Steers = msg.steps, msg.steers
			if !m.realtimeConnected && m.workers.Open && isRunActiveStatus(sel.Status) {
				m.workerStepsPollGen++
				return m, tickSeqIDAfter("worker_steps", sel.ID, m.workerStepsPollGen, 60*time.Second)
			}
		}
	case workerActionDoneMsg:
		if msg.err != nil {
			clean := "error: " + FormatUserErrorSummary(msg.err)
			m.workers.StatusNote, m.notice = clean, clean
			return m, nil
		}
		m.workers.StatusNote, m.notice = msg.note, msg.note
		var cmds []tea.Cmd
		if msg.refreshRuns {
			cmds = append(cmds, m.cmdFetchWorkerRuns(), m.cmdFetchStatus())
		}
		if msg.refreshSteps && msg.runID != "" {
			cmds = append(cmds, m.cmdFetchWorkerDetail(msg.runID))
		}
		return m, batchNonNil(cmds...)
	case forgeChangesMsg:
		m.bgFetching = max(0, m.bgFetching-1)
		if msg.err != nil {
			if m.activeTab == TabForge {
				clean := "forge error: " + FormatUserErrorSummary(msg.err)
				m.forgeStatusNote = clean
				return m, m.setNotice(clean, 4*time.Second)
			}
			return m, nil
		}
		if m.knownForgeWaitingIDs == nil {
			m.knownForgeWaitingIDs = make(map[string]brain.ForgeChangeStatus, len(msg.changes))
		}
		if m.forgeLoadedOnce && (!m.focused || m.sanctuaryActive) && m.statusReporter != nil {
			for _, ch := range msg.changes {
				if ch.ID == "" || (ch.Status != brain.ForgeStatusReady && ch.Status != brain.ForgeStatusGate) {
					continue
				}
				if prevSt, seen := m.knownForgeWaitingIDs[ch.ID]; !seen || prevSt != ch.Status {
					space := defaultIfEmpty(strings.TrimSpace(ch.SpaceID), "Forge")
					title := forgeDisplayTitle(ch)
					var body string
					var acts []NotifyAction
					if ch.Status == brain.ForgeStatusGate {
						body = fmt.Sprintf("%s needs decision: %s", space, title)
						acts = []NotifyAction{{ID: "inspect", Label: "Inspect"}, {ID: "land", Label: "Land"}}
					} else {
						body = fmt.Sprintf("%s ready to land in Forge", space)
						acts = []NotifyAction{{ID: "land", Label: "Land"}, {ID: "inspect", Label: "Inspect"}}
					}
					m.statusReporter.Notify("forge-"+ch.ID, "Pantheon Forge", body, acts)
				}
			}
		}
		clear(m.knownForgeWaitingIDs)
		for _, ch := range msg.changes {
			if ch.ID != "" && (ch.Status == brain.ForgeStatusReady || ch.Status == brain.ForgeStatusGate) {
				m.knownForgeWaitingIDs[ch.ID] = ch.Status
			}
		}
		m.forgeLoadedOnce = true

		var prevSelectedID string
		selectingNew := false
		if m.forgePendingSelectID != "" {
			prevSelectedID = m.forgePendingSelectID
			m.forgePendingSelectID = ""
			selectingNew = true
		} else if sel := m.selectedForgeChange(); sel != nil {
			prevSelectedID = sel.ID
		}
		m.forgeChanges = msg.changes
		if prevSelectedID != "" {
			if idx := slices.IndexFunc(m.forgeChanges, func(ch brain.ForgeChange) bool { return ch.ID == prevSelectedID }); idx >= 0 {
				m.forgeIdx = idx
				if selectingNew {
					m.forgeScroll = 0
				}
			} else {
				m.forgeIdx = clampSlashIdx(m.forgeIdx, len(m.forgeChanges))
			}
		} else {
			m.forgeIdx = clampSlashIdx(m.forgeIdx, len(m.forgeChanges))
		}
		if m.emptyCanvasVisible() {
			m.refreshViewportContent()
		}
		m.syncProgramStatus()
		var cmds []tea.Cmd
		if m.activeTab == TabForge {
			cmds = append(cmds, m.maybePrefetchForgeDetails())
		}
		if m.hasForgingChanges() || m.emptyCanvasVisible() || (m.activeTab == TabForge && len(m.forgeChanges) == 0) {
			cmds = append(cmds, m.ensureAnimTick())
		}
		return m, batchNonNil(cmds...)
	case forgeActionDoneMsg:
		m.forgeActionPending = ""
		if msg.err != nil {
			clean := "error: " + FormatUserErrorSummary(msg.err)
			m.forgeStatusNote = clean
			return m, m.setNotice(clean, 4*time.Second)
		}
		m.forgeStatusNote = msg.note
		m.haptics.PreviewPattern("light")
		if msg.symbolsIndexed > 0 && msg.changeID != "" {
			if m.forgeSymbolsCount == nil {
				m.forgeSymbolsCount = make(map[string]int)
			}
			m.forgeSymbolsCount[msg.changeID] = msg.symbolsIndexed
		}
		if msg.selectID != "" {
			m.forgePendingSelectID = msg.selectID
		}
		if msg.checkpoint != nil && msg.changeID != "" {
			m.recordForgeCheckpoint(msg.changeID, *msg.checkpoint)
		}
		var cmds []tea.Cmd
		cmds = append(cmds, m.setNotice(msg.note, 4*time.Second), m.cmdFetchForgeChanges(), m.cmdFetchStatus())
		if msg.action == "steer" && msg.changeID != "" {
			cmds = append(cmds, m.cmdFetchForgeRunSteps(msg.changeID))
		}
		if msg.action == "freeze" && msg.changeID != "" {
			cmds = append(cmds, m.cmdFetchForgeCheckpoints(msg.changeID))
		}
		return m, batchNonNil(cmds...)
	case forgeCheckpointsMsg:
		if msg.err == nil && msg.changeID != "" {
			if m.forgeCheckpoints == nil {
				m.forgeCheckpoints = make(map[string][]brain.ForgeCheckpoint)
			}
			m.forgeCheckpoints[msg.changeID] = msg.checkpoints
		}
	case forgeRunStepsMsg:
		if msg.err == nil {
			m.forgeRunStepsID, m.forgeRunSteps, m.forgeRunSteers = msg.runID, msg.steps, msg.steers
		}
	case forgeXRayMsg:
		m.forgeXRayLoading = false
		if msg.err != nil {
			if m.activeTab == TabForge && m.forgeXRayMode {
				clean := "xray error: " + FormatUserErrorSummary(msg.err)
				m.forgeStatusNote = clean
				return m, m.setNotice(clean, 4*time.Second)
			}
			return m, nil
		}
		if sel := m.selectedForgeChange(); sel == nil || sel.ID == msg.changeID {
			m.forgeXRayChangeID = msg.changeID
			m.forgeXRayEvents = msg.events
		}
	case forgeTraceMsg:
		m.forgeTraceLoading = false
		if msg.err == nil {
			if sel := m.selectedForgeChange(); sel == nil || sel.RunID == msg.runID {
				m.forgeTraceRunID = msg.runID
				m.forgeTraceSpans = msg.spans
			}
		}
	case forgeExportDoneMsg:
		m.forgeActionPending = ""
		if msg.err != nil {
			clean := "export error: " + FormatUserErrorSummary(msg.err)
			m.forgeStatusNote = clean
			return m, m.setNotice(clean, 4*time.Second)
		}
		m.haptics.PreviewPattern("light")
		shortDir := defaultIfEmpty(ShortenLocalPath(msg.dir), msg.dir)
		note := fmt.Sprintf("✓ Exported %s to %s", pluralize(msg.count, "file", "files"), shortDir)
		if msg.patchName != "" {
			note = fmt.Sprintf("✓ Exported %s to %s", msg.patchName, shortDir)
		}
		m.forgeStatusNote = note
		return m, m.setNotice(note, 4*time.Second)
	case spaceCreatedMsg:
		if msg.err != nil {
			m.notice = "space sync: " + FormatUserErrorSummary(msg.err)
			return m, nil
		}
		if msg.project.ID != "" {
			if idx := slices.IndexFunc(m.projects.Projects, func(p brain.Project) bool { return p.ID == msg.project.ID }); idx >= 0 {
				m.projects.Projects[idx] = msg.project
			} else {
				m.projects.Projects = append(m.projects.Projects, msg.project)
			}
			m.refreshPaletteItems()
		}
	case artifactPulledMsg:
		note := pick(len(msg.filenames) == 1, "✓ Saved "+strings.Join(msg.filenames, ""), fmt.Sprintf("✓ Saved %d files (%s)", len(msg.filenames), strings.Join(msg.filenames, ", ")))
		if msg.err != nil {
			note = "pull error: " + FormatUserErrorSummary(msg.err)
		} else {
			m.haptics.PreviewPattern("light")
		}
		switch msg.target {
		case "inbox":
			m.inbox.StatusNote = note
		case "workers":
			m.workers.StatusNote = note
		case "forge":
			m.forgeStatusNote = note
		}
		return m, m.setNotice(note, 4*time.Second)
	case bridgeEventMsg:
		return m.handleBridgeEvent(msg.ev)
	case localCmdDoneMsg:
		return m.handleLocalCmdDone(msg)
	case ctrlCResetMsg:
		if msg.seq == m.exitSeq {
			m.exitArmed, m.exitHint = false, ""
		}
	case linkOpenedMsg:
		return m, m.setNotice(pick(msg.err != nil, "open failed: "+FormatUserErrorSummary(msg.err), "Opened "+msg.label), 2500*time.Millisecond)
	case ghostDebounceMsg:
		if prov := m.activeLocalAI(); prov != nil && (prov.Name() != "remote" || m.client != nil) && m.matchesGhostContext(msg.seq, msg.scope, msg.mode, msg.prefix) {
			cancelAndClear(&m.ghostCancel)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			m.ghostCancel = cancel
			return m, m.cmdStreamGhostLocalAI(ctx, msg.seq, msg.scope, msg.mode, m.buildCompleteRequest(msg.prefix))
		}
	case ghostStreamDeltaMsg:
		matchesCtx := m.matchesGhostContext(msg.seq, msg.scope, msg.mode, msg.prefix)
		if msg.done {
			if msg.full != "" {
				m.ghostCache.Put(ghostCacheKey(msg.scope, msg.mode, msg.prefix), msg.full, time.Now())
			}
			if matchesCtx {
				m.ghostSuffix = msg.full
			}
			return m, m.maybeArmAppleRecoveryProbe()
		}
		if matchesCtx {
			m.ghostSuffix += msg.delta
			if msg.ch != nil {
				return m, readNextGhostStreamDelta(msg.seq, msg.scope, msg.mode, msg.prefix, msg.ch)
			}
		}
	case nextStepChipMsg:
		if m.autocompleteEnabled && m.intelCfg.NextStepChipEnabled() && msg.seq == m.nextStepSeq &&
			m.activeTab == TabStream && !m.streaming && m.composerMode == modeNormal && msg.scope == m.project && m.composer.Value() == "" && msg.chip != "" {
			m.ghostSuffix = msg.chip
		}
	case cmdRiskMsg:
		r := msg.risk
		if msg.approval && m.pendingApproval != nil && m.pendingApproval.Kind == "exec" && strings.TrimSpace(m.pendingApproval.Command) == msg.cmd {
			m.approvalRisk = &r
			m.resizeLayout()
		} else if !msg.approval && msg.seq == m.cmdRiskSeq && m.composerMode == modeCommand && strings.TrimSpace(m.composer.Value()) == msg.cmd {
			m.cmdRiskPreview = &r
		}
	case cmdTriageMsg:
		if msg.itemIdx >= 0 && msg.itemIdx < len(m.items) && m.items[msg.itemIdx].Role == "local_cmd" && msg.summary != "" {
			m.items[msg.itemIdx].TriageSummary = msg.summary
			m.refreshViewportContent()
		}
	case semanticTitleMsg:
		if m.intelCfg.SemanticTabTitleEnabled() && msg.scope == m.project && msg.title != "" {
			m.semanticTitle = msg.title
			m.syncProgramStatus()
		}
	case attachmentScanDoneMsg:
		return m.handleAttachmentScanDone(msg)
	case ghostPrefetchMsg:
		key := ghostCacheKey(msg.scope, msg.mode, msg.target)
		if m.ghostPrefetchKey == key {
			m.ghostPrefetchKey, m.ghostPrefetchCancel = "", nil
		}
		if msg.suffix != "" {
			m.ghostCache.Put(key, msg.suffix, time.Now())
			if m.autocompleteEnabled && m.activeTab == TabStream && !m.streaming &&
				msg.scope == m.project && msg.mode == m.composerMode && composerCursorAtEnd(m.composer) && m.composer.Value()+m.ghostSuffix == msg.target {
				m.ghostSuffix += msg.suffix
			}
		}
	case undoDoneMsg:
		if msg.err != nil && !(msg.retry && len(m.items) > 0 && m.items[len(m.items)-1].Role == "error") {
			m.notice = "undo failed: " + FormatUserErrorSummary(msg.err)
			return m, nil
		}
		return m.applyUndoResult(msg.prompt, msg.retry, false)
	case statusMsg:
		return m.handleStatusMsg(msg)
	case apiMsg[[]StreamEventPayload]:
		if msg.err == nil && !m.streaming {
			m.items = mapEventsToChatItems(msg.val)
			m.resetExpandedStates()
			if len(m.history) == 0 {
				for _, it := range m.items {
					if it.Role == "user" && strings.TrimSpace(it.Text) != "" {
						m.history = append(m.history, it.Text)
					}
				}
			}
			if len(m.items) > 0 {
				last := m.items[len(m.items)-1]
				if rate := ComputeTurnTokPerSec(last.OutputTokens, last.InputTokens, last.CachedTokens, last.DurationMs, last.TTFTMs, last.TokensPerSec); rate > 0 {
					m.lastTokSec, m.lastTTFTMs = rate, last.TTFTMs
				}
			}
			m.refreshViewportContent()
			var cmds []tea.Cmd
			if imgCmd := m.cmdFetchInlineImagesForItems(m.items); imgCmd != nil {
				cmds = append(cmds, imgCmd)
			}
			if m.emptyCanvasVisible() {
				cmds = append(cmds, m.ensureAnimTick())
			}
			return m, batchNonNil(cmds...)
		}
	case inboxMsg:
		m.bgFetching = max(0, m.bgFetching-1)
		if msg.err == nil {
			if m.knownInboxIDs == nil {
				m.knownInboxIDs = make(map[string]bool, len(msg.cards))
			}
			clear(m.knownInboxIDs)
			for _, card := range msg.cards {
				if card.ID != "" {
					m.knownInboxIDs[card.ID] = true
				}
			}
			m.inboxLoadedOnce = true
			m.inbox.Cards = msg.cards
			m.syncProgramStatus()
			return m, batchNonNil(m.maybePrefetchInboxArtifact(), m.maybePrefetchInboxImages())
		}
	case artifactMsg:
		if msg.err != nil {
			m.inbox.StatusNote = "artifact error: " + FormatUserErrorSummary(msg.err)
		} else {
			if m.inbox.PreviewBundles == nil {
				m.inbox.PreviewBundles = make(map[string]*ArtifactBundle)
			}
			m.inbox.PreviewBundles[msg.id] = msg.bundle
			if msg.inspect {
				m.inbox.Inspecting, m.inbox.InspectArtifact, m.inbox.InspectTab, m.inbox.InspectScroll = msg.bundle, msg.id, 0, 0
			}
		}
	case projectsMsg:
		m.bgFetching = max(0, m.bgFetching-1)
		if msg.err == nil {
			m.projects.Projects, m.projects.Claims = msg.projects, msg.claims
			m.refreshPaletteItems()
			if len(msg.projects) > 0 {
				return m, m.trackBgFetch(m.cmdFetchProjectDetail(msg.projects[min(m.projects.Cursor, len(msg.projects)-1)].ID))
			}
		}
	case projectDetailMsg:
		m.bgFetching = max(0, m.bgFetching-1)
		if msg.err == nil {
			m.projects.Detail, m.projects.StepRail = msg.detail, msg.stepRail
			if msg.detail != nil && len(msg.detail.Runs) > 0 && m.projects.SelectedRunID == "" {
				m.projects.SelectedRunID = msg.detail.Runs[0].ID
			}
		}
	case runStepsMsg:
		m.bgFetching = max(0, m.bgFetching-1)
		if msg.err != nil {
			m.projects.StatusNote = "steps error: " + FormatUserErrorSummary(msg.err)
		} else {
			m.projects.SelectedRunID, m.projects.StepRail, m.projects.StatusNote = msg.runID, msg.steps, ""
		}
	case apiMsg[string]:
		m.bgFetching = max(0, m.bgFetching-1)
		if msg.err != nil {
			m.appendFormattedErr(msg.err)
		} else if msg.val != "" {
			m.appendSystem(msg.val)
		}
	case localRefsUploadedMsg:
		m.uploadingFiles = max(0, m.uploadingFiles-msg.uploadCount)
		if m.uploadedFileCache == nil {
			m.uploadedFileCache = make(map[string]brain.Artifact)
		}
		maps.Copy(m.uploadedFileCache, msg.cacheAdds)
		if msg.err != nil {
			m.notice = "upload warning: " + FormatUserErrorSummary(msg.err)
		}
		return m.launchStreamTurn(msg.prompt, msg.projectID, msg.modelName, msg.fork, msg.attached, msg.attachIDs, msg.ctxFiles)
	case apiMsg[[]usage.PlanQuota]:
		m.refreshingQ = false
		if msg.err != nil {
			m.notice = "quota refresh failed: " + FormatUserErrorSummary(msg.err)
		} else if m.status != nil {
			m.status.Quotas, m.notice = msg.val, "quotas refreshed"
		}
		return m, m.cmdFetchStatus()
	case apiMsg[*CompareResult]:
		m.streaming = false
		if msg.err != nil {
			m.lastOutcome, m.lastOutcomeMsg = ProgramStateError, FirstLine(m.appendFormattedErr(msg.err))
		} else if msg.val != nil {
			m.lastOutcome, m.lastOutcomeMsg = ProgramStateDone, "model compare complete"
			m.pushItem(ChatItem{Role: "compare", Compare: msg.val})
		}
		m.syncProgramStatus()
		return m, m.cmdFetchStatus()
	case actionNoteMsg:
		if msg.err != nil {
			if msg.refresh {
				m.setErrNotice("error: ", msg.err)
			} else {
				m.notice = "error: " + FormatUserErrorSummary(msg.err)
			}
		} else {
			m.notice = msg.note
			if msg.refresh && m.lastOutcome == ProgramStateError {
				m.lastOutcome, m.lastOutcomeMsg = "", ""
			}
		}
		if msg.refresh {
			m.syncProgramStatus()
			return m, tea.Batch(m.cmdFetchStatus(), m.cmdFetchInbox(), m.cmdFetchProjects(), m.cmdFetchForgeChanges())
		}
	case filesUploadedMsg:
		if msg.err != nil {
			m.abortUpload("", "", msg.err)
			return m, nil
		}
		m.clearUploadState()
		return m.finishUploadedArtifacts(msg.artifacts)
	case streamChunkMsg:
		if msg.peek {
			return m.handlePeekChunk(msg)
		}
		return m.handleStreamChunk(msg)
	case tea.MouseMsg:
		m.lastInputAt = m.now()
		if m.bootSplashActive || m.sanctuaryActive {
			if msg.Action == tea.MouseActionPress {
				return m, m.dismissSplashOrSanctuary()
			}
			return m, nil
		}
		return m.handleMouseMsg(msg)
	case tea.KeyMsg:
		if len(msg.Runes) > 0 {
			if id, action, ok := ParseOSC99Response(string(msg.Runes)); ok {
				return m.handleOSC99Activation(id, action)
			}
		}
		m.lastInputAt = m.now()
		if m.bootSplashActive {
			m.dismissSplashOrSanctuary()
			if slices.Contains([]string{"esc", "enter", " ", "space"}, msg.String()) {
				return m, nil
			}
		}
		if m.sanctuaryActive {
			if len(msg.Runes) > 0 && (isLeakedMouseSequence(msg.Runes) || isStrayTerminalReply(string(msg.Runes))) {
				return m, nil
			}
			return m, m.dismissSplashOrSanctuary()
		}
		return m.handleKeyMsg(msg)
	default:
		if m.activeTab == TabStream && !m.palette.Open && !m.usageOpen && !m.workers.Open && !m.bootSplashActive && !m.sanctuaryActive {
			var cmd tea.Cmd
			m.composer, cmd = m.composer.Update(msg)
			return m, cmd
		}
	}
	return m, nil
}

func (m *Model) appendFormattedErr(err error) string {
	summary, detail, retryable := FormatUserError(err)
	m.pushItem(ChatItem{Role: "error", Text: summary, ErrDetail: detail, ErrRetryable: retryable})
	return summary
}

func (m Model) handleBridgeEvent(ev LocalBridgeEvent) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	if ev.Connected != nil {
		m.bridgeConnected = *ev.Connected
	}
	if ev.WriteNotice != "" {
		cmds = append(cmds, m.setNotice(ev.WriteNotice, 4*time.Second))
		if len(ev.WrittenFiles) > 0 {
			for _, wf := range ev.WrittenFiles {
				m.recordRecentLocalFile(wf.Path)
			}
			if cur := m.activeStreamingAssistantItem(); cur != nil {
				cur.LocalWrites = append(cur.LocalWrites, ev.WrittenFiles...)
			}
		} else if f := strings.TrimSpace(strings.TrimPrefix(ev.WriteNotice, "Updated ")); f != "" {
			if before, _, ok := strings.Cut(f, " ("); ok {
				f = before
			}
			m.recordRecentLocalFile(f)
		}
		if m.pinnedDir != "" {
			m.localFiles, m.localFilesRoot = ScanWorkspaceFiles(m.pinnedDir, 4000), m.pinnedDir
		}
		m.refreshViewportContent()
	}
	if ev.BlockedNotice != "" {
		m.haptics.TriggerAlert()
		m.pushItem(ChatItem{Role: "error", Text: ev.BlockedNotice, ErrCode: "safety_guard"})
	}
	if ev.Approval != nil {
		m.pendingApproval = ev.Approval
		m.haptics.TriggerAlert()
		cmds = append(cmds, m.startApprovalRiskCheck(ev.Approval))
		m.resizeLayout()
	}
	if m.bridge != nil {
		cmds = append(cmds, waitBridgeEvent(m.bridge.Events))
	}
	return m, batchNonNil(cmds...)
}

func (m Model) handleLocalCmdDone(msg localCmdDoneMsg) (tea.Model, tea.Cmd) {
	m.localCmdRunning, m.localCmdCancel = false, nil
	if msg.itemIdx >= 0 && msg.itemIdx < len(m.items) {
		it := &m.items[msg.itemIdx]
		it.Streaming, it.ExitCode, it.DurationMs, it.Truncated, it.Text = false, msg.res.ExitCode, msg.res.DurationMs, msg.res.Truncated, msg.res.Combined
		if msg.err != nil && it.Text == "" {
			it.Text = msg.err.Error()
		}
	}
	m.syncProgramStatus()
	m.refreshViewportContent()
	if cmdTxt := strings.TrimSpace(msg.res.Command); cmdTxt != "" {
		snippet := strings.Join(strings.Fields(msg.res.Combined), " ")
		if r := []rune(snippet); len(r) > 120 {
			snippet = string(r[:120])
		}
		m.lastLocalCmdSummary = fmt.Sprintf("%s (exit %d)%s", cmdTxt, msg.res.ExitCode, pick(snippet != "", ": "+snippet, ""))
	}
	var cmds []tea.Cmd
	if m.client != nil && strings.TrimSpace(msg.res.Command) != "" {
		client, proj, res := m.client, m.project, msg.res
		cmds = append(cmds, withTimeoutCmd(10*time.Second, func(ctx context.Context) tea.Msg {
			_ = client.post(ctx, "/api/v1/stream/local-cmd", map[string]any{
				"session_id": "default", "project_id": proj, "command": res.Command, "cwd": res.Cwd,
				"exit_code": res.ExitCode, "duration_ms": res.DurationMs, "output": res.Combined, "truncated": res.Truncated,
			})
			return nil
		}))
	}
	if msg.res.ExitCode != 0 {
		cmds = append(cmds, m.cmdTriageFailedLocalCmd(msg.itemIdx, msg.res))
	}
	return m, batchNonNil(cmds...)
}

func (m *Model) dismissSplashOrSanctuary() tea.Cmd {
	wasSanctuary := m.sanctuaryActive
	m.bootSplashActive, m.sanctuaryActive = false, false
	m.refreshViewportContent()
	if wasSanctuary {
		return m.scheduleSanctuaryIdleCheck()
	}
	return nil
}

func (m *Model) abortUpload(onlyFilename, notice string, err error) {
	m.removeUploadingInlineTokens(onlyFilename)
	m.clearUploadState()
	if err != nil && !errors.Is(err, context.Canceled) {
		m.setErrNotice("upload error: ", err)
	} else if notice != "" {
		m.notice = notice
	}
	m.resizeLayout()
	m.syncProgramStatus()
}

func (m Model) handleAttachmentScanDone(msg attachmentScanDoneMsg) (tea.Model, tea.Cmd) {
	m.uploadingFiles = max(0, m.uploadingFiles-msg.processed)
	if msg.ocrText != "" {
		m.appendOCRContext(msg.ocrText)
	}
	if msg.flagged != nil || msg.err != nil {
		if len(msg.uploaded) > 0 {
			m.pendingAttachments = append(m.pendingAttachments, msg.uploaded...)
			m.attachArtifactsToInlineTokens(msg.uploaded)
		}
		if msg.flagged != nil {
			m.pendingSecret = msg.flagged
			m.haptics.TriggerAlert()
			m.abortUpload(msg.flagged.Filename, "possible secret in "+msg.flagged.Filename, nil)
		} else {
			m.abortUpload("", "", msg.err)
		}
		return m, nil
	}
	m.clearUploadState()
	return m.finishUploadedArtifacts(msg.uploaded)
}

func (m Model) finishUploadedArtifacts(arts []brain.Artifact) (tea.Model, tea.Cmd) {
	if len(arts) > 0 {
		m.pendingAttachments = append(m.pendingAttachments, arts...)
		m.attachArtifactsToInlineTokens(arts)
		m.notice = pick(len(arts) == 1, fmt.Sprintf("attached %s (%s)", arts[0].Filename, FormatBytes(arts[0].SizeBytes)), fmt.Sprintf("attached %d files", len(arts)))
	}
	m.resizeLayout()
	m.syncProgramStatus()
	if m.uploadingFiles == 0 && m.pendingSubmit {
		m.pendingSubmit = false
		if text := strings.TrimSpace(m.composer.Value()); text != "" {
			m.resetComposerDraft()
			m.history, m.historyIdx = append(m.history, text), -1
			return m.submitComposerText(text)
		}
	}
	return m, nil
}

func (m Model) handleStatusMsg(msg statusMsg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	if msg.err != nil {
		m.setErrNotice("offline: ", msg.err)
	} else {
		wasRunning := m.hadActiveRun
		m.status, m.notice = msg.status, ""
		m.refreshPaletteItems()
		if msg.status != nil && len(msg.status.RecentRuns) > 0 {
			m.mergeWorkerRuns(msg.status.RecentRuns)
		}
		if msg.status != nil && msg.status.ActiveRuns > 0 {
			m.hadActiveRun, m.lastOutcome, m.lastOutcomeMsg = true, "", ""
			cmds = append(cmds, m.scheduleWorkerPoll(), m.ensureAnimTick())
		} else if wasRunning && msg.status != nil && msg.status.ActiveRuns == 0 {
			m.hadActiveRun, m.lastOutcome, m.lastOutcomeMsg = false, ProgramStateDone, "worker run finished"
			var notifyID, notifyTitle, notifyBody string
			if len(msg.status.RecentRuns) > 0 {
				r := msg.status.RecentRuns[0]
				failed := r.Status == "failed" || r.Status == "timed_out"
				m.lastOutcome = pick(failed, ProgramStateError, ProgramStateDone)
				m.lastOutcomeMsg = FirstLine(r.ProjectID + " run " + pick(failed, r.Status, "succeeded"))
				notifyID = "run-" + r.ID
				notifyTitle = pick(failed, "Pantheon Worker Failed", "Pantheon Worker Done")
				notifyBody = m.lastOutcomeMsg
			} else {
				notifyID, notifyTitle, notifyBody = "run-done", "Pantheon Worker Done", m.lastOutcomeMsg
			}
			if (!m.focused || m.sanctuaryActive) && m.statusReporter != nil {
				m.statusReporter.Notify(notifyID, notifyTitle, notifyBody, []NotifyAction{{ID: "inspect", Label: "Inspect"}})
			}
			if m.lastOutcome == ProgramStateError {
				cmds = append(cmds, m.scheduleProgressErrClear())
			}
		}
	}
	m.syncProgramStatus()
	return m, batchNonNil(cmds...)
}

func (m Model) activeStreamingAssistantItem() *ChatItem {
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].Role == "assistant" && m.items[i].Streaming {
			return &m.items[i]
		}
	}
	return nil
}

func finalizePendingToolTraces(it *ChatItem) {
	if it == nil {
		return
	}
	now := time.Now()
	for i := range it.ToolTraces {
		if strings.TrimSpace(it.ToolTraces[i].Output) == "" && it.ToolTraces[i].DurationMs == 0 {
			it.ToolTraces[i].Output, it.ToolTraces[i].DurationMs = "done", 1
			if i < len(it.ToolStarts) && !it.ToolStarts[i].IsZero() {
				it.ToolTraces[i].DurationMs = max(int64(1), now.Sub(it.ToolStarts[i]).Milliseconds())
			}
		}
	}
}

func findToolTraceIndex(traces []engine.ToolTrace, tcID, name string, matchByName bool) int {
	if tcID != "" {
		if i := slices.IndexFunc(traces, func(t engine.ToolTrace) bool { return t.ToolCallID == tcID }); i >= 0 {
			for j := len(traces) - 1; j >= i; j-- {
				if traces[j].ToolCallID == tcID {
					return j
				}
			}
		}
	}
	if !matchByName {
		return -1
	}
	cleanIn := strings.ToLower(cleanToolDisplayName(name))
	for i := len(traces) - 1; i >= 0; i-- {
		if traces[i].Output == "" && (traces[i].Name == name || strings.ToLower(cleanToolDisplayName(traces[i].Name)) == cleanIn) {
			return i
		}
	}
	if tcID == "" {
		return slices.IndexFunc(traces, func(t engine.ToolTrace) bool { return t.Output == "" && t.DurationMs == 0 })
	}
	return -1
}

func (m *Model) resetStreamState() {
	m.streaming, m.streamCancel, m.streamStatusPhase, m.streamStatusMessage = false, nil, "", ""
}

func (m Model) handleStreamChunk(msg streamChunkMsg) (tea.Model, tea.Cmd) {
	ch := msg.chunk
	if ch.Event == "" && ch.Err == nil && ch.Final == nil {
		m.resetStreamState()
		target := m.activeStreamingAssistantItem()
		if target == nil && len(m.items) > 0 {
			target = &m.items[len(m.items)-1]
		}
		if target != nil {
			target.Streaming = false
			finalizePendingToolTraces(target)
		}
		m.refreshViewportContent()
		return m, m.cmdFetchStatus()
	}
	cur := m.activeStreamingAssistantItem()
	if cur == nil {
		if len(m.items) == 0 || m.items[len(m.items)-1].Role != "assistant" {
			m.items = append(m.items, ChatItem{Role: "assistant", Streaming: true})
		}
		cur = &m.items[len(m.items)-1]
	}
	finishThinkDur := func() {
		if cur.Thinking != "" && cur.ThinkDurationMs == 0 && !cur.StartedAt.IsZero() {
			cur.ThinkDurationMs = max(int64(1), time.Since(cur.StartedAt).Milliseconds())
		}
	}

	var extraCmds []tea.Cmd
	ended := false
	switch ch.Event {
	case "start":
		cur.WorkRole, cur.Model = defaultIfEmpty(ch.WorkRole, cur.WorkRole), defaultIfEmpty(ch.Model, cur.Model)
		cur.RouteReason, cur.QuotaWarning, cur.Engine = defaultIfEmpty(ch.RouteReason, cur.RouteReason), defaultIfEmpty(ch.QuotaWarning, cur.QuotaWarning), defaultIfEmpty(ch.Engine, cur.Engine)
		if len(ch.RecalledClaims) > 0 {
			cur.RecalledClaims = ch.RecalledClaims
		}
	case "status":
		m.streamStatusPhase, m.streamStatusMessage, cur.Model = ch.StatusPhase, ch.StatusMessage, defaultIfEmpty(ch.Model, cur.Model)
	case "thought":
		m.streamStatusPhase, m.streamStatusMessage = "", ""
		if ch.Text != "" {
			if cur.StartedAt.IsZero() {
				cur.StartedAt = time.Now()
			}
			cur.Thinking += ch.Text
		}
	case "delta":
		m.streamStatusPhase, m.streamStatusMessage = "", ""
		finishThinkDur()
		cur.Text += ch.Text
		m.streamTTFTMs = pick(ch.TTFTMs > 0, ch.TTFTMs, m.streamTTFTMs)
		if saneRate := SanitizeTokPerSec(ch.TokPerSec); saneRate > 0 {
			m.streamTokSec = saneRate
		}
		m.streamApproxTk = pick(ch.ApproxTokens > 0, ch.ApproxTokens, m.streamApproxTk)
	case "tool_start":
		if isInternalHousekeepingTool(ch.ToolName) {
			break
		}
		m.streamStatusPhase, m.streamStatusMessage = "", ""
		finishThinkDur()
		tcID := strings.TrimSpace(ch.ToolCallID)
		if idx := findToolTraceIndex(cur.ToolTraces, tcID, ch.ToolName, false); idx >= 0 {
			cur.ToolTraces[idx].Name = defaultIfEmpty(ch.ToolName, cur.ToolTraces[idx].Name)
			if strings.TrimSpace(ch.ToolArgs) != "" {
				cur.ToolTraces[idx].Arguments = json.RawMessage(ch.ToolArgs)
			}
		} else {
			cur.ToolTraces = append(cur.ToolTraces, engine.ToolTrace{ToolCallID: tcID, Name: ch.ToolName, Arguments: json.RawMessage(ch.ToolArgs)})
			cur.ToolStarts = append(cur.ToolStarts, time.Now())
		}
	case "tool_result":
		if !isInternalHousekeepingTool(ch.ToolName) {
			if idx := findToolTraceIndex(cur.ToolTraces, strings.TrimSpace(ch.ToolCallID), ch.ToolName, true); idx >= 0 {
				cur.ToolTraces[idx].Output = defaultIfEmpty(ch.ToolResult, "done")
				if idx < len(cur.ToolStarts) && !cur.ToolStarts[idx].IsZero() {
					cur.ToolTraces[idx].DurationMs = max(int64(1), time.Since(cur.ToolStarts[idx]).Milliseconds())
				}
			}
		}
	case "done":
		ended = true
		if f := ch.Final; f != nil {
			cur.Text, cur.Thinking = defaultIfEmpty(f.Text, cur.Text), defaultIfEmpty(f.Thinking, cur.Thinking)
			if len(f.RecalledClaims) > 0 {
				cur.RecalledClaims = f.RecalledClaims
			}
			if cur.Thinking != "" && cur.ThinkDurationMs == 0 {
				switch {
				case f.TTFTMs > 0:
					cur.ThinkDurationMs = f.TTFTMs
				case !cur.StartedAt.IsZero() && time.Since(cur.StartedAt).Milliseconds() > 0:
					cur.ThinkDurationMs = time.Since(cur.StartedAt).Milliseconds()
				case f.DurationMs > 0:
					cur.ThinkDurationMs = f.DurationMs
				}
			}
			cur.WorkRole, cur.Model, cur.RouteReason, cur.QuotaWarning, cur.Engine = f.Role, f.Model, f.RouteReason, f.QuotaWarning, f.Engine
			cur.InputTokens, cur.CachedTokens, cur.OutputTokens, cur.CostUSD = f.InputTokens, f.CachedTokens, f.OutputTokens, f.CostUSD
			rate := ComputeTurnTokPerSec(f.OutputTokens, f.InputTokens, f.CachedTokens, f.DurationMs, f.TTFTMs, f.TokensPerSec)
			cur.TTFTMs, cur.DurationMs, cur.TokensPerSec = f.TTFTMs, f.DurationMs, rate
			if len(f.ToolTraces) > 0 {
				cur.ToolTraces = filterVisibleToolTraces(f.ToolTraces)
			}
			finalizePendingToolTraces(cur)
			m.lastTokSec, m.lastTTFTMs = rate, cur.TTFTMs
		}
		m.lastOutcome = ProgramStateDone
		m.lastOutcomeMsg = defaultIfEmpty(FirstLine(cur.Text), pick(cur.Model != "", "replied via "+shortName(cur.Model), ""))
		if len(cur.ToolTraces) > 0 {
			extraCmds = append(extraCmds, m.cmdFetchWorkerRuns())
		}
		extraCmds = append(extraCmds, m.cmdPostTurnIntelligence(m.lastUserPrompt(), cur.Text))
	case "error":
		ended = true
		if n := len(m.items); n > 0 && m.items[n-1].Role == "assistant" && strings.TrimSpace(m.items[n-1].Text) == "" && strings.TrimSpace(m.items[n-1].Thinking) == "" && len(m.items[n-1].ToolTraces) == 0 {
			m.items = m.items[:n-1]
		}
		if ch.Err != nil {
			summary, code, detail, retryable := strings.TrimSpace(ch.Err.Error()), ch.ErrCode, ch.ErrDetail, ch.ErrRetryable
			if code == "" {
				ee := engine.ClassifyError(ch.Err, 0)
				summary, code, retryable, detail = ee.Summary, ee.Code, retryable || ee.Retryable, defaultIfEmpty(detail, ee.Detail)
			}
			m.items = append(m.items, ChatItem{Role: "error", Text: summary, ErrCode: code, ErrDetail: detail, ErrRetryable: retryable})
			m.lastOutcome, m.lastOutcomeMsg = ProgramStateError, FirstLine(summary)
			extraCmds = append(extraCmds, m.scheduleProgressErrClear())
		}
	}
	if ended {
		m.resetStreamState()
		cur.Streaming = false
		m.syncProgramStatus()
		m.refreshViewportContent()
		return m, batchNonNil(append([]tea.Cmd{m.cmdFetchStatus()}, extraCmds...)...)
	}
	m.syncProgramStatus()
	m.refreshViewportContent()
	return m, pick(msg.ch != nil, readNextStreamChunk(msg.ch, false), nil)
}

func (m Model) handleKeyMsg(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(msg.Runes) > 0 && isLeakedMouseSequence(msg.Runes) {
		m.sgrState = 0
		return m, nil
	}
	if ((m.activeTab == TabStream && !m.usageOpen && !m.shortcutsOpen) || m.palette.Open || m.peek.Open) && !msg.Paste {
		switch m.sgrState {
		case 2:
			if msg.Type == tea.KeyRunes && len(msg.Runes) == 1 && time.Since(m.sgrStartedAt) < 120*time.Millisecond {
				if r := msg.Runes[0]; (r >= '0' && r <= '9') || r == ';' || r == 'M' || r == 'm' {
					m.sgrState = pick(r == 'M' || r == 'm', 0, 2)
					return m, nil
				}
			}
			m.sgrState = 0
		case 1:
			if msg.Type == tea.KeyRunes && len(msg.Runes) > 0 && msg.Runes[0] == '<' && time.Since(m.sgrStartedAt) < 35*time.Millisecond {
				s := string(msg.Runes)
				m.sgrState = pick(strings.HasSuffix(s, "M") || strings.HasSuffix(s, "m"), 0, 2)
				return m, nil
			}
			m.sgrState = 0
			flushedModel, cmd1 := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'['}})
			if nextM, ok := flushedModel.(Model); ok {
				finalModel, cmd2 := nextM.handleKeyMsgCore(msg)
				return finalModel, batchNonNil(cmd1, cmd2)
			}
			return flushedModel, cmd1
		default:
			if msg.Type == tea.KeyRunes && len(msg.Runes) == 1 && msg.Runes[0] == '[' {
				m.sgrState, m.sgrStartedAt = 1, time.Now()
				m.sgrSeq++
				return m, tickSeqAfter("sgr_flush", m.sgrSeq, 25*time.Millisecond)
			}
		}
	}
	return m.handleKeyMsgCore(msg)
}

func (m *Model) cancelActiveStream() {
	cancelAndClear(&m.streamCancel)
	m.streaming, m.exitArmed, m.exitHint, m.notice = false, false, "", "stream cancelled"
	if len(m.items) > 0 {
		m.items[len(m.items)-1].Streaming = false
	}
	m.syncProgramStatus()
	m.refreshViewportContent()
}

func (m Model) switchTab(tab ViewTab, tracked bool) (tea.Model, tea.Cmd) {
	prevTab := m.activeTab
	if m.inlineImagesEnabled && prevTab != tab && (prevTab == TabStream || prevTab == TabInbox || prevTab == TabForge) {
		m.statusReporter.ClearKittyImages()
	}
	m.activeTab = tab
	m.syncProgramStatus()
	switch tab {
	case TabStream:
		m.composer.Focus()
		if m.emptyCanvasVisible() {
			m.refreshViewportContent()
			return m, m.ensureAnimTick()
		}
		return m, nil
	case TabForge:
		cmd := m.cmdFetchForgeChanges()
		if tracked {
			cmd = m.trackBgFetch(cmd)
		}
		var extra tea.Cmd
		if len(m.forgeChanges) == 0 || m.hasForgingChanges() {
			extra = m.ensureAnimTick()
		}
		return m, batchNonNil(cmd, m.maybePrefetchForgeDetails(), extra)
	default:
		cmd := pick(tab == TabInbox, m.cmdFetchInbox(), m.cmdFetchProjects())
		if tracked {
			cmd = m.trackBgFetch(cmd)
		}
		if tab == TabInbox {
			return m, batchNonNil(cmd, m.maybePrefetchInboxImages())
		}
		return m, cmd
	}
}

func (m *Model) handleScrollableOverlayKey(key string, open *bool, scroll *int, maxS int, extra func(string) tea.Cmd) tea.Cmd {
	switch key {
	case "esc", "q":
		*open = false
	case "up", "k":
		m.scrollOverlay(scroll, -1, maxS, -1)
	case "down", "j":
		m.scrollOverlay(scroll, 1, maxS, 1)
	case "pgup":
		m.scrollOverlay(scroll, -6, maxS, -1)
	case "pgdown":
		m.scrollOverlay(scroll, 6, maxS, 1)
	default:
		if extra != nil {
			return extra(key)
		}
	}
	return nil
}

func (m *Model) armExit(hint string) tea.Cmd {
	m.exitArmed, m.exitHint = true, hint
	m.exitSeq++
	seq := m.exitSeq
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return ctrlCResetMsg{seq} })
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
		if m.localCmdRunning && m.localCmdCancel != nil {
			cancelAndClear(&m.localCmdCancel)
			m.localCmdRunning, m.notice = false, "local command cancelled"
			m.syncProgramStatus()
			m.refreshViewportContent()
			return m, nil
		}
		if m.streaming && m.streamCancel != nil {
			m.cancelActiveStream()
			return m, nil
		}
		if m.activeTab == TabStream && strings.TrimSpace(m.composer.Value()) != "" {
			m.resetComposerDraft()
			return m, m.armExit("Cleared input. Press Ctrl+C again to exit")
		}
		if m.exitArmed {
			return m, tea.Quit
		}
		return m, m.armExit("Press Ctrl+C again to exit Pantheon")
	}
	if m.exitArmed {
		m.exitArmed, m.exitHint = false, ""
	}
	kb := m.keys.Merge()

	if m.pendingApproval != nil && slices.Contains([]string{"y", "Y", "enter", "n", "N", "esc"}, key) {
		allow, ap := key == "y" || key == "Y" || key == "enter", m.pendingApproval
		m.pendingApproval, m.approvalRisk = nil, nil
		m.resizeLayout()
		select {
		case ap.Decision <- allow:
		default:
		}
		m.notice = pick(allow, "approved local action", "denied local action")
		return m, nil
	}
	if m.pendingSecret != nil {
		switch key {
		case "y", "Y":
			p := m.pendingSecret
			m.pendingSecret = nil
			m.appendOCRContext(p.OCRText)
			m.beginUploadBatch(append([]string{p.Filename}, p.Remaining...), "attaching "+p.Filename)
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
			m.pendingSecret, m.notice = nil, "dropped "+p.Filename
			m.resizeLayout()
			return m, m.startFileUpload(p.Remaining)
		}
	}

	for _, ov := range []struct {
		bind string
		open bool
		kind string
	}{{kb.Palette, m.palette.Open, "picker"}, {kb.Usage, m.usageOpen, "usage"}, {kb.Shortcuts, m.shortcutsOpen, "keys"}} {
		if config.MatchesKey(key, ov.bind) {
			m.closeAllOverlays()
			if !ov.open {
				m.openOverlay(ov.kind)
			}
			return m, nil
		}
	}
	switch {
	case config.MatchesKey(key, kb.ToggleOut):
		m.toggleAllToolsExpanded()
		m.refreshViewportContent()
		return m, nil
	case config.MatchesKey(key, kb.ForkMode):
		m.closeAllOverlays()
		if m.peek.Open {
			m.peek.Reset()
		} else {
			m.peek.Open, m.peek.Input = true, ""
		}
		return m, nil
	case config.MatchesKey(key, kb.CopyReply):
		return m.copyLatestReply()
	}
	w, h := m.dims()
	switch {
	case m.workers.Open:
		return m.handleWorkersKey(msg)
	case m.peek.Open:
		return m.handlePeekKey(msg)
	case m.palette.Open:
		return m.handlePaletteKey(msg)
	case m.shortcutsOpen:
		_, maxS := RenderShortcutsBox(m.theme, m.keys, m.configPath, w, h, m.shortcutsScroll)
		return m, m.handleScrollableOverlayKey(key, &m.shortcutsOpen, &m.shortcutsScroll, maxS, nil)
	case m.usageOpen:
		_, maxS := m.renderUsageBox(w, h)
		return m, m.handleScrollableOverlayKey(key, &m.usageOpen, &m.usageScroll, maxS, func(k string) tea.Cmd {
			if k == "r" {
				m.refreshingQ = true
				return batchNonNil(m.cmdRefreshQuotas(), m.ensureAnimTick())
			}
			return nil
		})
	}

	if key == "esc" {
		switch {
		case m.streaming && m.streamCancel != nil:
			m.cancelActiveStream()
		case m.uploadingFiles > 0:
			cancelAndClear(&m.uploadCancel)
			m.pendingSubmit = false
			m.abortUpload("", "upload cancelled", nil)
		case m.activeTab == TabForge && (m.forgeSteerMode || m.forgeCancelConfirm || m.forgeForkMode || m.forgeExportMode):
			m.clearForgeInlineModes()
		case m.activeTab == TabInbox && m.inbox.Inspecting != nil:
			m.inbox.Inspecting = nil
		case m.activeTab == TabStream && m.composerMode != modeNormal:
			m.setComposerMode(modeNormal)
		case m.activeTab == TabStream && m.hasActiveAtPicker():
			_, _, q, _ := m.activeAtMatches()
			m.atDismissedToken, m.atIdx = "@"+q, 0
		case m.activeTab == TabStream && m.ghostSuffix != "":
			m.clearGhost()
		case m.activeTab == TabStream && m.composer.Value() == "" && len(m.pendingAttachments) > 0:
			m.removePendingAttachment(len(m.pendingAttachments) - 1)
		}
		return m, nil
	}

	switch {
	case config.MatchesKey(key, kb.ViewStream):
		return m.switchTab(TabStream, false)
	case config.MatchesKey(key, kb.ViewInbox):
		return m.switchTab(TabInbox, true)
	case config.MatchesKey(key, kb.ViewProjects):
		return m.switchTab(TabProjects, true)
	case config.MatchesKey(key, kb.NextTab) && !(m.activeTab == TabStream && kb.NextTab == "tab" && (strings.HasPrefix(strings.TrimSpace(m.composer.Value()), "/") || m.hasActiveAtPicker())):
		return m.switchTab(pick(m.activeTab == TabStream, TabForge, TabStream), false)
	case config.MatchesKey(key, kb.PrevTab):
		return m.switchTab(pick(m.activeTab == TabStream, TabForge, TabStream), false)
	}
	if key == "?" && ((m.activeTab == TabForge && !m.forgeSteerMode && !m.forgeForkMode && !m.forgeExportMode) || m.activeTab == TabInbox || m.activeTab == TabProjects) {
		m.openOverlay("keys")
		return m, nil
	}
	switch m.activeTab {
	case TabForge:
		return m.handleForgeKey(msg)
	case TabInbox:
		return m.handleInboxKey(msg)
	case TabProjects:
		return m.handleProjectsKey(msg)
	default:
		return m.handleStreamKey(msg)
	}
}

func (m Model) handlePaletteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(msg.Runes) > 0 && isLeakedMouseSequence(msg.Runes) {
		return m, nil
	}
	n := len(m.palette.Filtered())
	switch msg.Type {
	case tea.KeyEsc:
		m.palette.Open = false
	case tea.KeyUp:
		m.stepListCursor(&m.palette.Cursor, -1, n)
	case tea.KeyDown:
		m.stepListCursor(&m.palette.Cursor, 1, n)
	case tea.KeyPgUp:
		m.scrollOverlay(&m.palette.Cursor, -6, max(0, n-1), -1)
	case tea.KeyPgDown:
		m.scrollOverlay(&m.palette.Cursor, 6, max(0, n-1), 1)
	case tea.KeyEnter:
		return m.executePaletteSelection()
	default:
		if editLineInput(&m.palette.Query, msg) {
			m.palette.Cursor = 0
		}
	}
	return m, nil
}

func (m Model) mountProject(projectID string) (tea.Model, tea.Cmd) {
	projectID = strings.TrimSpace(projectID)
	var createCmd tea.Cmd
	createdNew := false
	if projectID != "" && !slices.ContainsFunc(m.projects.Projects, func(p brain.Project) bool { return p.ID == projectID }) {
		m.projects.Projects = append(m.projects.Projects, brain.Project{
			ID:            projectID,
			Name:          projectID,
			Stage:         brain.StageBuilding,
			DefaultBranch: "main",
		})
		createdNew = true
		createCmd = m.cmdCreateSpace(projectID)
	}
	m.project, m.semanticTitle, m.activeTab = projectID, "", TabStream
	m.composer.Focus()
	m.syncProgramStatus()
	m.refreshPaletteItems()
	msgText := pick(projectID == "", "Returned to global stream.", pick(createdNew, "Created and mounted Space /in "+projectID, "Mounted Space /in "+projectID))
	m.appendSystem(msgText)
	return m, batchNonNil(m.cmdFetchEvents(), createCmd)
}

func (m Model) executePaletteSelection() (tea.Model, tea.Cmd) {
	filtered := m.palette.Filtered()
	m.palette.Open = false
	if len(filtered) == 0 || m.palette.Cursor >= len(filtered) {
		return m, nil
	}
	chosen := filtered[m.palette.Cursor]
	switch chosen.Kind {
	case "view":
		switch chosen.Payload {
		case "forge":
			return m.switchTab(TabForge, false)
		case "inbox":
			return m.switchTab(TabInbox, false)
		case "projects":
			return m.switchTab(TabProjects, false)
		default:
			return m.switchTab(TabStream, false)
		}
	case "workers":
		return m.openWorkersOverlay("")
	case "sanctuary":
		return m.enterSanctuary()
	case "clear_canvas":
		return m.clearStreamCanvas()
	case "shortcuts":
		m.openOverlay("keys")
	case "usage":
		m.openOverlay("usage")
	case "refresh_quotas":
		m.refreshingQ = true
		return m, batchNonNil(m.cmdRefreshQuotas(), m.ensureAnimTick())
	case "toggle_tools":
		m.toggleAllToolsExpanded()
		m.refreshViewportContent()
	case "fork":
		m.peek.Open, m.peek.Input = true, ""
	case "leave_project":
		return m.mountProject("")
	case "mount_project", "create_space":
		return m.mountProject(chosen.Payload)
	case "toggle_autocomplete":
		m.setAutocomplete(!m.autocompleteEnabled)
	case "select_model":
		return m, m.cmdSelectModel(chosen.Payload)
	}
	return m, nil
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
	if m.composerMode == modeNormal && m.composer.Value() == "" && !msg.Paste && len(msg.Runes) == 1 && (msg.Runes[0] == '?' || msg.Runes[0] == '!') {
		m.setComposerMode(pick(msg.Runes[0] == '!', modeCommand, modeQuestion))
		m.clearGhost()
		return m, nil
	}
	key, kb := msg.String(), m.keys.Merge()
	switch {
	case config.MatchesKey(key, kb.ScrollTop):
		m.viewport.GotoTop()
		m.autoScroll = m.viewport.AtBottom()
		return m, nil
	case config.MatchesKey(key, kb.ScrollBottom):
		m.viewport.GotoBottom()
		m.autoScroll = true
		return m, nil
	case config.MatchesKey(key, kb.Undo), config.MatchesKey(key, kb.Retry):
		return m.triggerUndoOrRetry(config.MatchesKey(key, kb.Retry))
	}
	switch key {
	case "pgup", "pgdown":
		if key == "pgup" {
			m.viewport.HalfViewUp()
		} else {
			m.viewport.HalfViewDown()
		}
		m.autoScroll = m.viewport.AtBottom()
		return m, nil
	case "tab", "left", "right":
		val := m.composer.Value()
		if key == "tab" {
			if start, end, _, matches := m.activeAtMatches(); len(matches) > 0 {
				m.applyAtSelection(start, end, matches)
				m.haptics.TriggerTabAccept()
				return m, nil
			}
			if matches := MatchingSlashCommands(val); len(matches) > 0 {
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
		if key != "tab" && len(m.composerAttachments) > 0 && !strings.Contains(val, "\n") {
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
					m.armedDeleteAttID, m.notice = 0, "removed "+att.Filename
					m.haptics.TriggerClick()
					m.resizeLayout()
					return m, nil
				}
				m.armedDeleteAttID, m.notice = att.ID, "Backspace again to remove "+att.Filename
				return m, nil
			}
		}
		if m.composer.Value() == "" && len(m.pendingAttachments) > 0 {
			m.removePendingAttachment(len(m.pendingAttachments) - 1)
			return m, nil
		}
	case "shift+enter", "alt+enter", "ctrl+j":
		m.clearGhost()
		m.composer.InsertString("\n")
		m.syncComposerHeight()
		return m, m.scheduleGhostDebounce(m.composer.Value(), m.ghostTypingDebounce())
	case "up", "down":
		delta := pick(key == "down", 1, -1)
		if _, _, _, matches := m.activeAtMatches(); len(matches) > 0 {
			m.atIdx = (clampSlashIdx(m.atIdx, len(matches)) + delta + len(matches)) % len(matches)
			return m, nil
		}
		if matches := MatchingSlashCommands(m.composer.Value()); len(matches) > 0 {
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
		if start, end, _, matches := m.activeAtMatches(); len(matches) > 0 {
			m.applyAtSelection(start, end, matches)
			return m, nil
		}
		rawVal := m.composer.Value()
		text := strings.TrimSpace(rawVal)
		if m.composerMode == modeQuestion {
			m.setComposerMode(modeNormal)
			m.resetComposerDraft()
			m.peek.Open, m.peek.Input = true, ""
			return m.askInPeek(text)
		}
		if m.composerMode == modeCommand || (strings.HasPrefix(text, "!") && len(strings.TrimSpace(text[1:])) > 0) {
			cmdText := pick(m.composerMode == modeCommand, text, strings.TrimSpace(strings.TrimPrefix(text, "!")))
			m.setComposerMode(modeNormal)
			m.resetComposerDraft()
			if cmdText == "" || m.localCmdRunning {
				return m, nil
			}
			m.history, m.historyIdx = append(m.history, "!"+cmdText), -1
			return m.startLocalCommand(cmdText)
		}
		if text == "" || m.streaming {
			return m, nil
		}
		if m.uploadingFiles > 0 {
			m.pendingSubmit, m.notice = true, "sending once upload finishes"
			return m, nil
		}
		if matches := MatchingSlashCommands(rawVal); len(matches) > 0 && !strings.Contains(text, " ") {
			if chosen := matches[clampSlashIdx(m.slashIdx, len(matches))].Cmd; text != chosen {
				if d := lookupSlashCommand(strings.ToLower(chosen)); d != nil && d.zeroArg {
					m.resetComposerDraft()
					return m.submitComposerText(chosen)
				}
				m.selectSlashCommand(chosen)
				return m, nil
			}
		}
		m.resetComposerDraft()
		m.history, m.historyIdx = append(m.history, text), -1
		return m.submitComposerText(text)
	}

	prevVal := m.composer.Value()
	var cmd tea.Cmd
	m.composer, cmd = m.composer.Update(msg)
	m.syncComposerHeight()
	newVal := m.composer.Value()
	if m.composerMode == modeNormal && prevVal == "" && !strings.Contains(newVal, "\n") && strings.HasPrefix(newVal, "!") && len(strings.TrimSpace(newVal[1:])) > 0 {
		newVal = strings.TrimLeft(newVal[1:], " ")
		m.setComposerMode(modeCommand)
		m.setComposerValue(newVal)
	}
	if newVal != prevVal {
		m.slashIdx, m.atIdx = 0, 0
		if m.atDismissedToken != "" {
			if _, _, q, ok := ExtractActiveAtToken(newVal, m.composerCursorByte()); !ok || "@"+q != m.atDismissedToken {
				m.atDismissedToken = ""
			}
		}
		var riskCmd tea.Cmd
		if m.composerMode == modeCommand {
			riskCmd = m.scheduleCommandRiskCheck(newVal)
		}
		return m, batchNonNil(cmd, m.onComposerTextChanged(prevVal, newVal), riskCmd)
	} else if !composerCursorAtEnd(m.composer) && m.ghostSuffix != "" {
		m.clearGhost()
	}
	return m, cmd
}

var (
	sgrMouseAnyRe    = regexp.MustCompile(`\[<\d+;\d+;\d+[Mm]`)
	sgrMousePrefixRe = regexp.MustCompile(`^\x1b?\[<[\d;]*$`)
	sgrMouseTailRe   = regexp.MustCompile(`^\d+;\d+;\d+[Mm]$`)
)

func isLeakedMouseSequence(runes []rune) bool {
	return len(runes) >= 2 && isLeakedMouseString(string(runes))
}
func isLeakedMouseString(s string) bool {
	return len(s) >= 2 && (sgrMouseAnyRe.MatchString(s) || sgrMousePrefixRe.MatchString(s) || sgrMouseTailRe.MatchString(s))
}
func isStrayTerminalReply(s string) bool {
	return isLeakedMouseString(s) || strings.Contains(s, "]11;rgb:") || strings.Contains(s, "]10;rgb:") || strings.Contains(s, "11;rgb:") || strings.Contains(s, "]7501;") || strings.Contains(s, "]99;") || strings.HasPrefix(s, "99;i=")
}

func (m Model) computeProgramStatus() ProgramStatus {
	mk := func(st ProgramState, kind BlockedKind, msg string) ProgramStatus {
		return ProgramStatus{st, defaultProgramStatusApp, kind, msg}
	}
	switch {
	case m.streaming:
		msg := "streaming reply"
		if len(m.items) > 0 {
			last := m.items[len(m.items)-1]
			if len(last.ToolTraces) > 0 && last.ToolTraces[len(last.ToolTraces)-1].Output == "" {
				msg = "running " + last.ToolTraces[len(last.ToolTraces)-1].Name
			} else if last.Model != "" {
				msg = "streaming " + shortName(last.Model)
			}
		}
		return mk(ProgramStateWorking, "", msg)
	case m.localCmdRunning:
		return mk(ProgramStateWorking, "", "running local command")
	case m.uploadingFiles > 0:
		return mk(ProgramStateWorking, "", "uploading attachments")
	case m.status != nil && m.status.ActiveRuns > 0:
		msg := fmt.Sprintf("%d active run(s)", m.status.ActiveRuns)
		if r := m.firstActiveRun(); r != nil {
			phase, model := m.activeRunStep(r)
			msg = fmt.Sprintf("%s: %s (%s)", r.ProjectID, phase, model)
		}
		return mk(ProgramStateWorking, "", msg)
	case m.hasForgingChanges():
		title, _ := m.forgeSanctuaryState()
		return mk(ProgramStateWorking, "", "forging: "+defaultIfEmpty(title, "change"))
	case m.lastOutcome == ProgramStateError:
		return mk(ProgramStateError, "", m.lastOutcomeMsg)
	case len(m.forgeWaitingChanges()) > 0:
		waiting := m.forgeWaitingChanges()
		if len(waiting) == 1 {
			ch := waiting[0]
			space := defaultIfEmpty(strings.TrimSpace(ch.SpaceID), "Forge")
			if ch.Status == brain.ForgeStatusGate {
				return mk(ProgramStateBlocked, BlockedKindQuestion, fmt.Sprintf("%s needs decision: %s", space, forgeDisplayTitle(ch)))
			}
			return mk(ProgramStateBlocked, BlockedKindQuestion, fmt.Sprintf("%s ready to land in Forge", space))
		}
		return mk(ProgramStateBlocked, BlockedKindQuestion, pluralize(len(waiting), "change", "changes")+" ready in Forge")
	case m.lastOutcome == ProgramStateDone:
		return mk(ProgramStateDone, "", m.lastOutcomeMsg)
	default:
		return mk(ProgramStateIdle, "", "")
	}
}

func (m *Model) beginUploadBatch(paths []string, notice string) {
	m.uploadingFiles += len(paths)
	for _, p := range paths {
		m.uploadingNames = append(m.uploadingNames, filepath.Base(p))
	}
	if m.uploadStart.IsZero() {
		m.uploadStart = time.Now()
	}
	m.notice = notice
	m.resizeLayout()
}

func (m *Model) startFileUpload(paths []string) tea.Cmd {
	if len(paths) == 0 {
		return nil
	}
	for _, p := range paths {
		m.nextAttachID++
		att := ComposerAttachment{ID: m.nextAttachID, LocalPath: p, Filename: filepath.Base(p), Uploading: true}
		m.composerAttachments = append(m.composerAttachments, att)
		curVal, tok := m.composer.Value(), att.Token()
		sep := pick(curVal == "" || strings.HasSuffix(curVal, " ") || strings.HasSuffix(curVal, "\n"), "", " ")
		m.setComposerValue(curVal + sep + tok + " ")
	}
	m.beginUploadBatch(paths, pick(len(paths) == 1, "uploading "+filepath.Base(paths[0]), fmt.Sprintf("uploading %d files", len(paths))))
	m.syncProgramStatus()
	return batchNonNil(m.launchUploadScan(paths), m.ensureAnimTick())
}

func (m *Model) launchUploadScan(paths []string) tea.Cmd {
	if len(paths) == 0 {
		return nil
	}
	uploadCtx, cancel := context.WithCancel(context.Background())
	m.uploadCancel = cancel
	return m.cmdScanAndUploadFilesCtx(uploadCtx, paths)
}

func (m *Model) attachArtifactsToInlineTokens(uploaded []brain.Artifact) {
	for _, art := range uploaded {
		artCopy, matched := art, false
		for pass := 0; pass < 2 && !matched; pass++ {
			for i := range m.composerAttachments {
				if m.composerAttachments[i].Uploading && (pass == 1 || strings.EqualFold(m.composerAttachments[i].Filename, artCopy.Filename)) {
					m.composerAttachments[i].Uploading, m.composerAttachments[i].Artifact, m.composerAttachments[i].SizeBytes = false, &artCopy, artCopy.SizeBytes
					matched = true
					break
				}
			}
		}
	}
}

func (m *Model) removeUploadingInlineTokens(onlyFilename string) {
	curVal, changed := m.composer.Value(), false
	m.composerAttachments = slices.DeleteFunc(m.composerAttachments, func(a ComposerAttachment) bool {
		if a.Uploading && (onlyFilename == "" || strings.EqualFold(a.Filename, onlyFilename)) {
			curVal, changed = removeInlineToken(curVal, a.Token()), true
			return true
		}
		return false
	})
	if changed {
		m.setComposerValue(curVal)
	}
}

func (m *Model) removeComposerAttachmentByID(id int) {
	var removedArtID, removedName string
	m.composerAttachments = slices.DeleteFunc(m.composerAttachments, func(a ComposerAttachment) bool {
		if a.ID != id {
			return false
		}
		removedName = a.Filename
		if a.Artifact != nil {
			removedArtID = a.Artifact.ID
		}
		return true
	})
	if idx := slices.IndexFunc(m.pendingAttachments, func(p brain.Artifact) bool {
		return (removedArtID != "" && p.ID == removedArtID) || (removedArtID == "" && strings.EqualFold(p.Filename, removedName))
	}); idx >= 0 {
		m.pendingAttachments = slices.Delete(m.pendingAttachments, idx, idx+1)
	}
}

func (m *Model) detachPending(target string) {
	switch {
	case len(m.pendingAttachments) == 0:
		m.notice = "no pending attachments"
	case target == "":
		m.notice, m.pendingAttachments = fmt.Sprintf("removed %d pending attachment(s)", len(m.pendingAttachments)), nil
		m.resizeLayout()
	default:
		for i, a := range m.pendingAttachments {
			if strings.EqualFold(a.Filename, target) || fmt.Sprintf("%d", i+1) == target {
				m.removePendingAttachment(i)
				return
			}
		}
		m.notice = "attachment not found: " + target
	}
}

func (m *Model) removePendingAttachment(idx int) {
	if idx >= 0 && idx < len(m.pendingAttachments) {
		m.notice = "removed " + m.pendingAttachments[idx].Filename
		m.pendingAttachments = slices.Delete(m.pendingAttachments, idx, idx+1)
		m.resizeLayout()
	}
}

func (m *Model) clearUploadState() {
	m.uploadingFiles, m.uploadingNames, m.uploadStart, m.uploadCancel = 0, nil, time.Time{}, nil
}

func (m Model) terminalTitleContext() string {
	base := BrandGlyph + " Pantheon"
	_, attentionN := m.forgeCounts()
	if attentionN > 0 {
		base = fmt.Sprintf("%s (%d) Pantheon", BrandGlyph, attentionN)
	}
	topic := ""
	switch {
	case m.activeTab == TabForge:
		topic = "Forge"
	case m.activeTab == TabStream:
		topic = defaultIfEmpty(m.semanticTitle, m.project)
	case strings.TrimSpace(m.project) != "":
		topic = strings.TrimSpace(m.project)
	case m.activeTab == TabInbox:
		topic = "Inbox"
	case m.activeTab == TabProjects:
		topic = "Projects"
	}
	busy := m.streaming || m.localCmdRunning || m.uploadingFiles > 0
	sep := pick(busy && (m.animFrame/5)%2 == 1, "»", "›")
	if topic != "" {
		return base + " " + sep + " " + topic
	}
	return base + pick(busy, " "+sep, "")
}

var workerPhasePct = map[string]int{"sandbox": 15, "plan": 30, "steering": 40, "code": 55, "verify": 80, "audit": 90, "finalize": 95}

func (m Model) computeProgressState(st ProgramStatus) (ProgressState, int) {
	switch {
	case m.status != nil && m.status.ActiveRuns > 0:
		if r := m.firstActiveRun(); r != nil {
			if r.Budget.MaxSteps > 0 && r.Steps > 0 {
				return ProgressNormal, max(5, min(95, (r.Steps*100)/r.Budget.MaxSteps))
			}
			if step, ok := m.status.ActiveRunSteps[r.ID]; ok {
				if r.Budget.MaxSteps > 0 && step.Seq > 0 {
					return ProgressNormal, max(5, min(95, (step.Seq*100)/r.Budget.MaxSteps))
				}
				if p, ok := workerPhasePct[step.Phase]; ok {
					return ProgressNormal, p
				}
			}
		}
		return ProgressIndeterminate, 0
	case m.streaming || m.localCmdRunning || m.uploadingFiles > 0:
		return ProgressIndeterminate, 0
	case st.State == ProgramStateError:
		return ProgressError, 100
	default:
		return ProgressClear, 0
	}
}

func (m *Model) syncProgramStatus() {
	if m.statusReporter == nil && m.progressReporter == nil {
		return
	}
	st := m.computeProgramStatus()
	pState, pPct := m.computeProgressState(st)
	if m.statusReporter != nil {
		m.statusReporter.Report(st)
		m.statusReporter.SetTitle(m.terminalTitleContext())
		if m.progressReporter == nil {
			m.statusReporter.SetProgress(pState, pPct)
		}
	}
	if m.progressReporter != nil {
		m.progressReporter.Set(pState, pPct)
	}
}

func (m Model) bridgeLocalContext(ctxFiles []LocalContextFile) *LocalContext {
	sid, connected := "", false
	if m.bridge != nil {
		sid, connected = m.bridge.SessionID, m.bridgeConnected || m.bridge.IsConnected()
	}
	return BuildLocalContextWithBridge(sid, connected, m.pinnedDir, ctxFiles, m.localCfg.Shell)
}

func (m Model) submitComposerText(text string) (tea.Model, tea.Cmd) {
	if trimmed := strings.TrimSpace(text); strings.HasPrefix(trimmed, "!") && len(strings.TrimSpace(trimmed[1:])) > 0 {
		if m.localCmdRunning {
			return m, nil
		}
		return m.startLocalCommand(strings.TrimSpace(trimmed[1:]))
	}
	if strings.HasPrefix(text, "/") {
		fields := strings.Fields(text)
		if def := lookupSlashCommand(strings.ToLower(fields[0])); def != nil && def.run != nil {
			rest := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
			if def.minArgs > 0 && (rest == "" || len(strings.SplitN(rest, " ", def.minArgs)) < def.minArgs) {
				return m.usageErr(def.usage)
			}
			return def.run(m, rest)
		}
	}
	if strings.HasPrefix(text, "? ") || text == "?" {
		m.peek.Open, m.peek.Input = true, ""
		return m.askInPeek(strings.TrimSpace(strings.TrimPrefix(text, "?")))
	}
	llmText, _, attached := expandInlineComposerAttachments(text, m.composerAttachments, m.pendingAttachments)
	if llmText != "" {
		text = llmText
	}
	m.pendingAttachments, m.composerAttachments, m.armedDeleteAttID = nil, nil, 0
	if len(attached) > 0 {
		m.resizeLayout()
	}
	var attachIDs []string
	seenAttach := make(map[string]bool)
	for _, a := range attached {
		attachIDs, seenAttach[a.ID] = append(attachIDs, a.ID), true
	}
	addArt := func(a brain.Artifact) {
		if !seenAttach[a.ID] {
			attached, attachIDs, seenAttach[a.ID] = append(attached, a), append(attachIDs, a.ID), true
		}
	}
	modelName := m.foregroundModel()
	var ctxFiles []LocalContextFile
	var toUpload []ResolvedLocalFile
	for _, rf := range ExtractReferencedLocalFiles(text, m.pinnedDir) {
		if m.bridge != nil {
			m.bridge.RecordReferencedFile(rf.AbsPath, rf.SHA256)
		}
		if cached, ok := m.uploadedFileCache[rf.AbsPath+"\x00"+rf.SHA256]; ok && cached.ID != "" {
			addArt(cached)
			ctxFiles = append(ctxFiles, LocalContextFile{rf.DisplayPath, cached.ID, rf.SHA256, rf.SizeBytes})
			continue
		}
		toUpload = append(toUpload, rf)
	}
	if len(toUpload) > 0 && m.client != nil {
		m.uploadingFiles += len(toUpload)
		m.notice = fmt.Sprintf("uploading %d referenced file(s)", len(toUpload))
		m.syncProgramStatus()
		client, projID := m.client, m.project
		return m, withTimeoutCmd(60*time.Second, func(ctx context.Context) tea.Msg {
			cacheAdds := make(map[string]brain.Artifact, len(toUpload))
			var firstErr error
			for _, rf := range toUpload {
				art, err := client.UploadArtifact(ctx, rf.AbsPath, projID)
				if err != nil {
					firstErr = pick(firstErr == nil, err, firstErr)
				} else if art != nil {
					cacheAdds[rf.AbsPath+"\x00"+rf.SHA256] = *art
					addArt(*art)
					ctxFiles = append(ctxFiles, LocalContextFile{rf.DisplayPath, art.ID, rf.SHA256, rf.SizeBytes})
				}
			}
			return localRefsUploadedMsg{text, projID, modelName, false, attached, attachIDs, ctxFiles, cacheAdds, len(toUpload), firstErr}
		})
	}
	return m.launchStreamTurn(text, m.project, modelName, false, attached, attachIDs, ctxFiles)
}

func (m Model) launchStreamTurn(text, projectID, modelName string, fork bool, attached []brain.Artifact, attachIDs []string, ctxFiles []LocalContextFile) (tea.Model, tea.Cmd) {
	m.items = append(m.items,
		ChatItem{Role: "user", Text: text, ProjectID: projectID, Fork: fork, Attachments: attached},
		ChatItem{Role: "assistant", Model: modelName, Streaming: true, StartedAt: time.Now()},
	)
	ctx, cancel := context.WithCancel(context.Background())
	m.streaming, m.attachmentOCR, m.lastOutcome, m.lastOutcomeMsg = true, "", "", ""
	m.streamCancel, m.streamStart, m.autoScroll = cancel, time.Now(), true
	m.streamTTFTMs, m.streamTokSec, m.streamApproxTk, m.streamStatusPhase, m.streamStatusMessage = 0, 0, 0, "", ""
	m.syncProgramStatus()
	m.refreshViewportContent()
	ch := m.client.StreamChatWithContext(ctx, projectID, text, modelName, fork, attachIDs, m.bridgeLocalContext(ctxFiles))
	return m, batchNonNil(readNextStreamChunk(ch, false), m.ensureAnimTick(), m.cmdFetchInlineImagesForArtifacts(attached))
}

func (m Model) triggerInboxAction(actionID string) (tea.Model, tea.Cmd) {
	if len(m.inbox.Cards) == 0 {
		return m, nil
	}
	c := m.inbox.Cards[clampSlashIdx(m.inbox.Cursor, len(m.inbox.Cards))]
	card := c.Card
	switch actionID {
	case "approve", "iterate", "park":
		return m, postNoteCmd(m.client, 15*time.Second, "/api/v1/inbox/"+url.PathEscape(c.ID)+"/decide", map[string]any{"choice": actionID, "notes": ""}, "decided "+actionID)
	case "audit":
		m.inbox.StatusNote = "Running opt-in cross-family blocker audit"
		return m, actionCmd(90*time.Second, func(ctx context.Context) (string, error) {
			rep, err := apiKey[*brain.AuditReport](m.client, ctx, http.MethodPost, "/api/v1/inbox/"+url.PathEscape(c.ID)+"/audit", map[string]any{}, "audit")
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("audit %s (%s): %s", pick(rep.Clean, "CLEAN", fmt.Sprintf("%d blocker(s)", len(rep.Blockers))), shortName(rep.Model), truncateStr(rep.Summary, 60)), nil
		})
	case "pull":
		arts := inboxCardArtifacts(card, c.ProjectID)
		if len(arts) == 0 {
			m.inbox.StatusNote = "No downloadable artifacts on this card"
			return m, nil
		}
		m.inbox.StatusNote = fmt.Sprintf("Pulling %s to current directory", arts[0].Filename)
		return m, m.cmdPullArtifactsToCwd(arts, "inbox")
	case "worker":
		runID := ""
		if card != nil {
			runID = card.RunID
		}
		return m.openWorkersOverlay(runID)
	case "preview":
		if card != nil && card.RunID != "" && m.baseURL() != "" {
			m.inbox.StatusNote = "Live preview: " + strings.TrimRight(m.baseURL(), "/") + "/preview/" + card.RunID + "/"
			return m, nil
		}
		if card != nil && card.ArtifactID != "" {
			return m.triggerInboxAction("inspect")
		}
		m.inbox.StatusNote = "No preview bundle available for this card"
	case "inspect":
		if card != nil && card.ArtifactID != "" {
			if b := m.inbox.PreviewBundles[card.ArtifactID]; b != nil {
				m.inbox.Inspecting, m.inbox.InspectArtifact, m.inbox.InspectTab, m.inbox.InspectScroll = b, card.ArtifactID, 0, 0
				return m, nil
			}
			return m, m.cmdFetchArtifact(card.ArtifactID, true)
		}
	}
	return m, nil
}

func listNavDir(key string) int {
	switch key {
	case "j", "down":
		return 1
	case "k", "up":
		return -1
	}
	return 0
}

func (m Model) handleInboxKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key, kb := msg.String(), m.keys.Merge()
	if m.inbox.Inspecting != nil {
		switch key {
		case "h", "left", "shift+tab":
			m.inbox.InspectTab, m.inbox.InspectScroll = m.inbox.InspectTab-1, 0
		case "l", "right", "tab":
			m.inbox.InspectTab, m.inbox.InspectScroll = m.inbox.InspectTab+1, 0
		case "j", "down":
			m.inbox.InspectScroll++
		case "k", "up":
			m.inbox.InspectScroll = max(0, m.inbox.InspectScroll-1)
		case "d":
			if m.inbox.InspectArtifact != "" {
				fname := fmt.Sprintf("%s-bundle.json", defaultIfEmpty(m.inbox.Inspecting.ProjectID, "pantheon"))
				return m, m.cmdPullArtifactsToCwd([]brain.Artifact{{ID: m.inbox.InspectArtifact, Filename: fname}}, "inbox")
			}
		case "q":
			m.inbox.Inspecting = nil
		}
		return m, nil
	}
	if dir := listNavDir(key); dir != 0 {
		if m.stepListCursor(&m.inbox.Cursor, dir, len(m.inbox.Cards)) {
			return m, batchNonNil(m.maybePrefetchInboxArtifact(), m.maybePrefetchInboxImages())
		}
		return m, nil
	}
	if key == "r" {
		return m, m.cmdFetchInbox()
	}
	for _, b := range []struct{ bind, act string }{
		{"d", "pull"}, {"w", "worker"}, {"enter", "inspect"},
		{kb.Approve, "approve"}, {kb.Iterate, "iterate"}, {kb.Park, "park"}, {kb.Audit, "audit"},
	} {
		if config.MatchesKey(key, b.bind) {
			return m.triggerInboxAction(b.act)
		}
	}
	return m, nil
}

func (m Model) handleProjectsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key, kb := msg.String(), m.keys.Merge()
	if dir := listNavDir(key); dir != 0 {
		if m.stepListCursor(&m.projects.Cursor, dir, len(m.projects.Projects)) {
			m.projects.SelectedRunID = ""
			return m, m.cmdFetchProjectDetail(m.projects.Projects[m.projects.Cursor].ID)
		}
		return m, nil
	}
	switch {
	case key == "r":
		return m, m.cmdFetchProjects()
	case key == "w":
		return m.openWorkersOverlay(m.projects.SelectedRunID)
	case key == "enter" && len(m.projects.Projects) > 0:
		m.project = m.projects.Projects[m.projects.Cursor].ID
		next, _ := m.switchTab(TabStream, false)
		return next, m.cmdFetchEvents()
	case config.MatchesKey(key, kb.CancelRun):
		var target *brain.Run
		if m.projects.Detail != nil {
			target = findActiveRun(m.projects.Detail.Runs)
		}
		if target = pick(target != nil, target, m.firstActiveRun()); target != nil {
			return m, postNoteCmd(m.client, 15*time.Second, "/api/v1/runs/"+url.PathEscape(target.ID)+"/cancel", map[string]any{"reason": "cancelled from TUI"}, "cancelled run "+target.ID)
		}
	}
	return m, nil
}

func (m *Model) maybePrefetchInboxArtifact() tea.Cmd {
	if len(m.inbox.Cards) == 0 || m.inbox.Cursor >= len(m.inbox.Cards) {
		return nil
	}
	c := m.inbox.Cards[m.inbox.Cursor]
	if c.Card == nil || c.Card.ArtifactID == "" || m.inbox.PreviewBundles[c.Card.ArtifactID] != nil {
		return nil
	}
	return m.cmdFetchArtifact(c.Card.ArtifactID, false)
}

func readNextStreamChunk(ch <-chan SSEChunk, peek bool) tea.Cmd {
	return func() tea.Msg {
		if chunk, ok := <-ch; ok {
			return streamChunkMsg{chunk, ch, peek}
		}
		return streamChunkMsg{peek: peek}
	}
}

func (m Model) copyLatestReply() (tea.Model, tea.Cmd) {
	text := ""
	if m.peek.Open {
		_, text = m.peek.LatestAnswer()
	}
	if strings.TrimSpace(text) == "" {
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].Role == "assistant" && strings.TrimSpace(m.items[i].Text) != "" {
				text = m.items[i].Text
				break
			}
		}
	}
	if strings.TrimSpace(text) == "" {
		m.notice = "nothing to copy"
	} else {
		m.statusReporter.CopyClipboard(text)
		m.notice = "copied"
	}
	return m, nil
}

func clampSlashIdx(idx, n int) int { return max(0, min(max(0, n-1), idx)) }

func (m Model) startLocalCommand(cmdStr string) (tea.Model, tea.Cmd) {
	if m.isSSH {
		return m.usageErr("Local shell commands are disabled in SSH sessions.")
	}
	cwd := m.pinnedDir
	if strings.TrimSpace(cwd) == "" {
		cwd, _ = os.Getwd()
	}
	m.items = append(m.items, ChatItem{Role: "local_cmd", Command: cmdStr, Cwd: cwd, Streaming: true, StartedAt: time.Now()})
	itemIdx := len(m.items) - 1
	ctx, cancel := context.WithCancel(context.Background())
	m.localCmdRunning, m.localCmdCancel, m.autoScroll = true, cancel, true
	m.syncProgramStatus()
	m.refreshViewportContent()
	sh := m.localCfg.Shell
	return m, batchNonNil(func() tea.Msg {
		res, err := RunLocalShellCommandWithShell(ctx, cmdStr, cwd, sh)
		return localCmdDoneMsg{itemIdx, res, err}
	}, m.ensureAnimTick())
}

func (m *Model) stopBridge() {
	if m.bridge != nil {
		m.bridge.Stop()
		m.bridge = nil
	}
	m.bridgeConnected, m.pendingApproval = false, nil
}

func (m *Model) ensureBridgeStarted() tea.Cmd {
	if m.pinnedDir == "" || m.client == nil || strings.TrimSpace(m.client.BaseURL) == "" {
		return nil
	}
	if m.bridge != nil {
		m.bridge.SetPinnedDir(m.pinnedDir)
		return nil
	}
	br := NewLocalBridgeClient(m.client.BaseURL, m.client.Token, m.pinnedDir, m.localAutoAllow)
	br.SetGuardConfig(m.localCfg)
	bindBridgeClassifier(br, m.activeLocalAI())
	br.Start()
	m.bridge = br
	return waitBridgeEvent(br.Events)
}

func waitBridgeEvent(ch <-chan LocalBridgeEvent) tea.Cmd {
	return func() tea.Msg {
		if ev, ok := <-ch; ok {
			return bridgeEventMsg{ev}
		}
		return nil
	}
}

func (m *Model) appendSystem(text string) { m.pushItem(ChatItem{Role: "system", Text: text}) }
func (m *Model) appendError(text string)  { m.pushItem(ChatItem{Role: "error", Text: text}) }

func (m *Model) setPinnedDir(absDir string) {
	cleaned := strings.TrimSpace(absDir)
	m.pinnedDir = cleaned
	if m.bridge != nil {
		m.bridge.SetPinnedDir(cleaned)
	}
	if cleaned == "" {
		m.localFiles, m.localFilesRoot = nil, ""
		return
	}
	m.localFiles, m.localFilesRoot = ScanWorkspaceFiles(cleaned, 4000), cleaned
}

func tickAnimAfter(gen int) tea.Cmd {
	return tea.Tick(animTickInterval, func(t time.Time) tea.Msg { return tickMsg{gen, t} })
}
func (m *Model) ensureAnimTick() tea.Cmd {
	if m.tickActive {
		return nil
	}
	m.tickActive = true
	m.tickGen++
	return tickAnimAfter(m.tickGen)
}
func (m *Model) pickerWheelAllowed() bool {
	now := m.now()
	if !m.pickerWheelLast.IsZero() && now.Sub(m.pickerWheelLast) < pickerWheelMinInterval {
		return false
	}
	m.pickerWheelLast = now
	return true
}
func batchNonNil(cmds ...tea.Cmd) tea.Cmd {
	valid := slices.DeleteFunc(cmds, func(c tea.Cmd) bool { return c == nil })
	switch len(valid) {
	case 0:
		return nil
	case 1:
		return valid[0]
	default:
		return tea.Batch(valid...)
	}
}
func (m *Model) refreshPaletteItems() {
	m.palette.Items = BuildPaletteItemsWithContext(m.status, m.autocompleteEnabled, m.project, m.projects.Projects, m.keys)
}

func (m Model) lastUserPrompt() string {
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].Role == "user" && strings.TrimSpace(m.items[i].Text) != "" {
			return m.items[i].Text
		}
	}
	return ""
}

func (m *Model) popLastTurnLocally() {
	for len(m.items) > 0 && (m.items[len(m.items)-1].Role == "error" || m.items[len(m.items)-1].Role == "assistant") {
		m.items = m.items[:len(m.items)-1]
	}
	if len(m.items) > 0 && m.items[len(m.items)-1].Role == "user" {
		m.items = m.items[:len(m.items)-1]
	}
	for _, mp := range []map[int]bool{m.expandedTools, m.expandedThinking, m.expandedMemories} {
		maps.DeleteFunc(mp, func(k int, _ bool) bool { return k >= len(m.items) })
	}
	maps.DeleteFunc(m.expandedLiveTools, func(k string, _ bool) bool {
		itemIdxStr, _, ok := strings.Cut(k, ":")
		idx, err := strconv.Atoi(itemIdxStr)
		return ok && err == nil && idx >= len(m.items)
	})
}

func (m Model) applyUndoResult(prompt string, retry, offline bool) (tea.Model, tea.Cmd) {
	m.popLastTurnLocally()
	m.clearGhost()
	m.refreshViewportContent()
	if retry && strings.TrimSpace(prompt) != "" {
		m.notice = "retrying last turn"
		if offline {
			m.pushItem(ChatItem{Role: "user", Text: prompt, ProjectID: m.project})
			return m, nil
		}
		return m.submitComposerText(prompt)
	}
	if strings.TrimSpace(prompt) != "" {
		m.setComposerValue(prompt)
	}
	m.notice = "undid last turn"
	return m, nil
}

func (m Model) triggerUndoOrRetry(retry bool) (tea.Model, tea.Cmd) {
	if m.streaming {
		m.notice = "wait for stream to finish before undoing"
		return m, nil
	}
	prompt := m.lastUserPrompt()
	if prompt == "" {
		m.notice = "nothing to undo"
		return m, nil
	}
	if m.client == nil {
		return m.applyUndoResult(prompt, retry, true)
	}
	proj, client := m.project, m.client
	return m, withTimeoutCmd(10*time.Second, func(ctx context.Context) tea.Msg {
		err := client.post(ctx, "/api/v1/stream/undo", map[string]any{"session_id": "default", "project_id": proj})
		return undoDoneMsg{prompt, retry, err}
	})
}

func mapEventsToChatItems(events []StreamEventPayload) []ChatItem {
	var out []ChatItem
	for _, ev := range events {
		p := ev.Payload
		switch ev.Kind {
		case "local_cmd":
			out = append(out, ChatItem{ID: ev.ID, Role: "local_cmd", Command: p.Command, Cwd: p.Cwd, ExitCode: p.ExitCode, DurationMs: p.DurationMs, Text: p.Output, Truncated: p.Truncated, ProjectID: ev.ProjectID})
		case "user_msg", "assistant_msg":
			out = append(out, ChatItem{
				ID: ev.ID, Role: pick(ev.Kind == "assistant_msg", "assistant", "user"), WorkRole: p.Role, Text: p.Text, Thinking: p.Thinking, RecalledClaims: p.RecalledClaims,
				Model: p.Model, RouteReason: p.RouteReason, QuotaWarning: p.QuotaWarning, Engine: p.Engine, ProjectID: ev.ProjectID,
				InputTokens: p.InputTokens, CachedTokens: p.CachedTokens, OutputTokens: p.OutputTokens, CostUSD: p.CostUSD,
				TTFTMs: p.TTFTMs, DurationMs: p.DurationMs, TokensPerSec: p.TokensPerSec, ToolTraces: p.ToolTraces, Attachments: p.Attachments,
			})
		}
	}
	return out
}

func shortName(model string) string {
	if idx := strings.LastIndex(model, "/"); idx >= 0 {
		return model[idx+1:]
	}
	return model
}

func truncateStr(s string, maxLen int) string {
	if maxLen <= 3 {
		return s
	}
	if r := []rune(s); len(r) > maxLen {
		return string(r[:maxLen-1]) + "…"
	}
	return s
}

func (m Model) cmdStartRealtime() tea.Cmd {
	if m.client == nil || strings.TrimSpace(m.client.BaseURL) == "" {
		return nil
	}
	client := m.client
	parent := m.realtimeCtx
	if parent == nil {
		parent = context.Background()
	}
	return func() tea.Msg {
		ctx, cancel := context.WithCancel(parent)
		return realtimeStartedMsg{ch: client.StreamRealtime(ctx), cancel: cancel}
	}
}

func waitRealtimePulse(ch <-chan RealtimePulse) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		pulse, ok := <-ch
		if !ok {
			return realtimePulseMsg{closed: true}
		}
		return realtimePulseMsg{pulse: pulse, ch: ch}
	}
}

func (m *Model) scheduleRealtimeFallbackPoll() tea.Cmd {
	if m.realtimeConnected || m.client == nil || strings.TrimSpace(m.client.BaseURL) == "" {
		return nil
	}
	m.realtimeFallbackGen++
	return tickSeqAfter("realtime_fallback", m.realtimeFallbackGen, 60*time.Second)
}

func (m *Model) scheduleProgressErrClear() tea.Cmd {
	m.progressErrClearSeq++
	return tickSeqAfter("progress_err_clear", m.progressErrClearSeq, 5*time.Second)
}

func (m Model) handleRealtimePulse(msg realtimePulseMsg) (tea.Model, tea.Cmd) {
	if msg.closed {
		m.realtimeConnected = false
		return m, m.scheduleRealtimeFallbackPoll()
	}
	var cmds []tea.Cmd
	if msg.ch != nil {
		cmds = append(cmds, waitRealtimePulse(msg.ch))
	}
	if msg.pulse.Connected != nil {
		m.realtimeConnected = *msg.pulse.Connected
		if !m.realtimeConnected {
			cmds = append(cmds, m.scheduleRealtimeFallbackPoll())
		}
		return m, batchNonNil(cmds...)
	}
	switch strings.ToLower(strings.TrimSpace(msg.pulse.Kind)) {
	case brain.PulseForgeUpdated:
		cmds = append(cmds, m.cmdFetchForgeChanges(), m.cmdFetchStatus())
		if sel := m.selectedForgeChange(); m.activeTab == TabForge && sel != nil {
			activeTab := m.effectiveForgeTab(*sel)
			if (sel.Status == brain.ForgeStatusForging || activeTab == forgeTabSteps) && sel.RunID != "" {
				cmds = append(cmds, m.cmdFetchForgeRunSteps(sel.RunID))
			}
			if sel.Status == brain.ForgeStatusFrozen {
				cmds = append(cmds, m.cmdFetchForgeCheckpoints(sel.ID))
			}
			if activeTab == forgeTabXRay {
				cmds = append(cmds, m.cmdFetchForgeXRay(sel.ID))
				if sel.RunID != "" {
					cmds = append(cmds, m.cmdFetchForgeTrace(sel.RunID))
				}
			}
		}
	case "run_updated", "run_step":
		cmds = append(cmds, m.cmdFetchWorkerRuns(), m.cmdFetchStatus(), m.cmdFetchForgeChanges())
		targetRun := ""
		if m.workers.Open {
			if sel := m.workers.selectedRun(); sel != nil {
				targetRun = sel.ID
			} else {
				targetRun = defaultIfEmpty(m.workers.SelectedRunID, msg.pulse.ID)
			}
		} else if msg.pulse.ID != "" && m.workers.SelectedRunID == msg.pulse.ID {
			targetRun = msg.pulse.ID
		}
		if targetRun != "" {
			cmds = append(cmds, m.cmdFetchWorkerDetail(targetRun))
		}
		if sel := m.selectedForgeChange(); m.activeTab == TabForge && sel != nil && sel.RunID != "" {
			activeTab := m.effectiveForgeTab(*sel)
			if sel.Status == brain.ForgeStatusForging || activeTab == forgeTabSteps {
				cmds = append(cmds, m.cmdFetchForgeRunSteps(sel.RunID))
			}
			if activeTab == forgeTabXRay {
				cmds = append(cmds, m.cmdFetchForgeTrace(sel.RunID))
			}
		}
	case "inbox_updated":
		cmds = append(cmds, m.cmdFetchInbox(), m.cmdFetchStatus())
	case "project_updated":
		cmds = append(cmds, m.cmdFetchProjects())
	case "stream_event":
		if !m.streaming && (msg.pulse.ProjectID == "" || msg.pulse.ProjectID == m.project) {
			cmds = append(cmds, m.cmdFetchEvents())
		}
	}
	return m, batchNonNil(cmds...)
}

func (m Model) handleOSC99Activation(id, action string) (tea.Model, tea.Cmd) {
	m.dismissSplashOrSanctuary()
	act := strings.ToLower(strings.TrimSpace(action))
	focusInbox := func(cardID string) (tea.Model, tea.Cmd) {
		m.closeAllOverlays()
		if idx := slices.IndexFunc(m.inbox.Cards, func(c brain.Task) bool { return c.ID == cardID }); idx >= 0 {
			m.inbox.Cursor = idx
		}
		next, switchCmd := m.switchTab(TabInbox, false)
		nm := next.(Model)
		switch act {
		case "approve", "1":
			actM, actCmd := nm.triggerInboxAction("approve")
			return actM, batchNonNil(switchCmd, actCmd)
		case "inspect", "2":
			actM, actCmd := nm.triggerInboxAction("inspect")
			return actM, batchNonNil(switchCmd, actCmd)
		}
		return nm, switchCmd
	}
	if changeID, ok := strings.CutPrefix(id, "forge-"); ok && changeID != "" {
		m.closeAllOverlays()
		if idx := slices.IndexFunc(m.forgeChanges, func(ch brain.ForgeChange) bool { return ch.ID == changeID }); idx >= 0 {
			m.forgeIdx = idx
			m.forgeScroll = 0
		}
		next, switchCmd := m.switchTab(TabForge, false)
		nm := next.(Model)
		if act == "land" {
			actM, actCmd := nm.triggerForgeAction("land")
			return actM, batchNonNil(switchCmd, actCmd)
		}
		return nm, switchCmd
	}
	if cardID, ok := strings.CutPrefix(id, "inbox-"); ok && cardID != "" {
		return focusInbox(cardID)
	}
	if runID, ok := strings.CutPrefix(id, "run-"); ok && runID != "" {
		return m.openWorkersOverlay(pick(runID == "done", "", runID))
	}
	if slices.ContainsFunc(m.inbox.Cards, func(c brain.Task) bool { return c.ID == id }) {
		return focusInbox(id)
	}
	if slices.ContainsFunc(m.workers.Runs, func(r brain.Run) bool { return r.ID == id }) ||
		slices.ContainsFunc(m.recentRuns(), func(r brain.Run) bool { return r.ID == id }) {
		return m.openWorkersOverlay(id)
	}
	return m, nil
}

func (m *Model) cmdFetchInlineImage(art brain.Artifact, maxCols int) tea.Cmd {
	if !m.inlineImagesEnabled || m.client == nil || strings.TrimSpace(art.ID) == "" || !IsImageArtifact(art) {
		return nil
	}
	cols := max(12, min(kittyMaxCols, maxCols))
	key := kittyImgCacheKey{artifactID: art.ID, maxCols: cols}
	if m.kittyCache != nil {
		if _, ok := m.kittyCache.Get(key); ok {
			return nil
		}
	}
	fetchKey := fmt.Sprintf("%s:%d", art.ID, cols)
	if m.kittyFetching == nil {
		m.kittyFetching = make(map[string]bool)
	}
	if m.kittyFetching[fetchKey] {
		return nil
	}
	m.kittyFetching[fetchKey] = true
	client, artID, fname := m.client, art.ID, art.Filename
	return withTimeoutCmd(20*time.Second, func(ctx context.Context) tea.Msg {
		data, err := client.FetchArtifactBytes(ctx, artID)
		if err != nil {
			return inlineImageLoadedMsg{artifactID: artID, maxCols: cols, err: err}
		}
		seq, c, r, origW, origH, err := RenderKittyThumbnail(data, kittyImageIDForArtifact(artID), cols, kittyMaxRows)
		if err != nil {
			return inlineImageLoadedMsg{artifactID: artID, maxCols: cols, err: err}
		}
		return inlineImageLoadedMsg{
			artifactID: artID,
			maxCols:    cols,
			entry:      kittyImgEntry{seq: seq, cols: c, rows: r, origW: origW, origH: origH, filename: fname},
		}
	})
}

func (m *Model) cmdFetchInlineImagesForArtifacts(arts []brain.Artifact) tea.Cmd {
	if !m.inlineImagesEnabled || m.client == nil || len(arts) == 0 {
		return nil
	}
	w, _ := m.dims()
	maxCols := inlineImageMaxCols(max(30, w-2))
	var cmds []tea.Cmd
	for _, a := range arts {
		if cmd := m.cmdFetchInlineImage(a, maxCols); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return batchNonNil(cmds...)
}

func (m *Model) cmdFetchInlineImagesForItems(items []ChatItem) tea.Cmd {
	if !m.inlineImagesEnabled || m.client == nil || len(items) == 0 {
		return nil
	}
	var all []brain.Artifact
	for _, it := range items {
		all = append(all, it.Attachments...)
	}
	return m.cmdFetchInlineImagesForArtifacts(all)
}

func (m *Model) maybePrefetchInboxImages() tea.Cmd {
	if !m.inlineImagesEnabled || m.client == nil || len(m.inbox.Cards) == 0 {
		return nil
	}
	c := m.inbox.Cards[clampSlashIdx(m.inbox.Cursor, len(m.inbox.Cards))]
	arts := inboxCardArtifacts(c.Card, c.ProjectID)
	if len(arts) == 0 {
		return nil
	}
	w, _ := m.dims()
	detailW := max(24, w-41)
	if w < 96 {
		detailW = max(20, w-2)
	}
	maxCols := inlineImageMaxCols(detailW)
	var cmds []tea.Cmd
	for _, a := range arts {
		if cmd := m.cmdFetchInlineImage(a, maxCols); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return batchNonNil(cmds...)
}
