package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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
	"github.com/charmbracelet/x/term"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/localai"
	"github.com/janpuc/pantheon/internal/usage"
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
	projectsMsg struct {
		projects []Space
		err      error
	}
	chatEventsMsg struct {
		project string
		events  []StreamEventPayload
		err     error
	}
	projectDetailMsg struct {
		detail *ProjectDetail
		err    error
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
	bridgeEventMsg       struct{ ev LocalBridgeEvent }
	bootSplashDoneMsg    struct{}
	configPollMsg        struct{}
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
		key   kittyImgCacheKey
		entry kittyImgEntry
		err   error
	}
)

// Model is the top-level Bubble Tea model for the Pantheon TUI.
type Model struct {
	client                                              *Client
	theme                                               Theme
	width, height                                       int
	ready, autoScroll, toolsExpanded, streaming         bool
	autocompleteEnabled, tickActive, localCmdRunning    bool
	bridgeConnected, bootSplashActive                   bool
	appleRecoveryArmed, usageOpen, shortcutsOpen        bool
	refreshingQ, pendingSubmit, exitArmed, hadActiveRun bool
	focused, inlineImagesEnabled, isSSH                 bool
	realtimeConnected                                   bool
	project, ghostSuffix, ghostPrefetchKey              string
	// paneModel is the optimistic chat model chosen with /model until status confirms it.
	paneModel          string
	activeClientTurnID string
	// trail is this pane's last exchange in the place it just left. It goes with the next
	// message only, so "build it" works right after /in.
	trail                                             *ChatTrail
	lastLocalCmdSummary, streamStatusPhase            string
	streamStatusMessage, pinnedDir, localFilesRoot    string
	herePath                                          string
	localOn                                           bool
	atDismissedToken, semanticTitle                   string
	attachmentOCR, configPath, hoveredTarget          string
	configFile                                        os.FileInfo
	lastOtherSpace                                    string
	chatRestoreY                                      int
	chatAutoScroll                                    bool
	navigateSpace                                     *string
	exitHint, notice, lastOutcomeMsg                  string
	lastOutcome                                       ProgramState
	composerMode                                      ComposerMode
	status                                            *StatusPayload
	items                                             []ChatItem
	viewport                                          viewport.Model
	composer                                          textarea.Model
	expandedTools, expandedThinking, expandedMemories map[int]bool
	expandedLiveTools                                 map[string]bool
	streamCache                                       *streamItemCache
	history, recentLocalFiles                         []string
	localFiles, streamDocLines, uploadingNames        []string
	historyIdx, ghostSeq, streamApproxTk              int
	animFrame, tickGen, atIdx                         int
	workerPollGen                                     int
	realtimeFallbackGen, progressErrClearSeq          int
	slashIdx, noticeSeq                               int
	usageScroll, shortcutsScroll, bgFetching          int
	uploadingFiles, nextAttachID, armedDeleteAttID    int
	sgrState, sgrSeq, exitSeq                         int
	streamTTFTMs, lastTTFTMs                          int64
	streamTokSec, lastTokSec                          float64
	ghostCancel, ghostPrefetchCancel, streamCancel    context.CancelFunc
	localCmdCancel, uploadCancel                      context.CancelFunc
	realtimeCancel                                    context.CancelFunc
	realtimeCtx                                       context.Context
	realtimeCh                                        <-chan RealtimePulse
	ghostCache                                        ghostLRU
	streamStart, pickerWheelLast, bootSplashStart     time.Time
	lastInputAt, uploadStart, sgrStartedAt            time.Time
	nowFn                                             func() time.Time
	localCfg                                          config.LocalConfig
	uiCfg                                             config.UIConfig
	keys                                              config.KeyMap
	uploadedFileCache                                 map[string]brain.Artifact
	bridge                                            *LocalBridgeClient
	runs                                              []brain.Run
	provider                                          string
	localAI                                           localai.Provider
	haptics                                           *HapticsEngine
	pendingSecret                                     *pendingSecretAttachment
	spaces                                            []Space
	spaceDetail                                       *ProjectDetail
	palette                                           PaletteState
	peek                                              PeekState
	streamToolLines                                   []LineRange
	streamTurnLines, streamTurnStarts                 []int
	streamLinks                                       []LinkHit
	selection                                         TextSelection
	pendingAttachments                                []brain.Artifact
	composerAttachments                               []ComposerAttachment
	statusReporter                                    *StatusReporter
	progressReporter                                  *ProgressReporter
	kittyCache                                        *kittyImgCache
	kittyFetching                                     map[kittyImgCacheKey]bool
	knownForgeWaitingIDs                              map[string]brain.ForgeChangeStatus
	forgeLoadedOnce                                   bool
	forgeChanges                                      []brain.ForgeChange
	forgeMeta                                         map[string]ForgeRow
	forgeActionPending                                string
	q                                                 questionState
	queued                                            []string
	cardSelected                                      bool
	cardIdx                                           int
	killRing, slashDismissed                          string
	keysContext                                       config.KeyContext
	overlayStack                                      []overlayLayer
	spacePreview                                      map[string]*ProjectDetail
	peekUndo                                          *PeekState
	undo                                              *undoOffer
	caret                                             *caretTracker
	agents                                            []V2Agent
	previews                                          map[string]brain.Preview
	blocked                                           []brain.BlockedItem
	v2Watermark                                       int64
	focusedAgentID, focusedAgentName                  string
	focusedAgent                                      *V2Agent
	focusedAgentDetail                                *V2AgentDetail
	focusedEvents                                     []V2Event
	v2Results                                         []V2Event
	agentStack                                        []agentFrame
	agentSeen, agentHelperIdx, agentRestoreY          int
	agentFresh, agentRestoring                        bool
	agentFetchedAt                                    time.Time
	v2EventsCh                                        <-chan V2Event
	v2EventsCancel                                    context.CancelFunc
	v2EventsStarted                                   bool
	activeSketch                                      *Sketch
	playArena                                         *Arena
}

// RunOptions configures interactive Pantheon TUI launch.
type RunOptions struct {
	// PinnedDir is the folder the pane runs in, which "here" means. LocalOn starts with local
	// access on, for --local and --dir. Without it access stays off until the user asks.
	BaseURL, Token, InitialProject, PinnedDir, Theme string
	LocalOn                                          bool
	Local                                            config.LocalConfig
	UI                                               config.UIConfig
	Keys                                             config.KeyMap
	KeyNotices                                       []string
	Provider, ConfigPath                             string
	Autocomplete                                     bool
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
	ta.KeyMap.InsertNewline.SetEnabled(false)
	ta.Focus()

	kCache := newKittyImgCache(kittyImgCacheMax)
	m := Model{
		client: client, theme: theme, project: initialProject,
		viewport: viewport.New(80, 20), composer: ta, cardIdx: -1,
		autoScroll: true, focused: true, streamCache: newStreamItemCache(),
		autocompleteEnabled: true, historyIdx: -1,
		uploadedFileCache: make(map[string]brain.Artifact), uiCfg: config.DefaultUIConfig(),
		lastInputAt: time.Now(), haptics: NewHapticsEngine(true),
		kittyCache:    kCache,
		kittyFetching: make(map[kittyImgCacheKey]bool),
	}
	m.initLocalAI("auto")
	return m
}

func RunWithConfig(opts RunOptions) (retErr error) {
	isTTY := stdoutIsTTY()
	if !isTTY || !stdinIsTTY() || strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return ErrNoTerminal
	}
	ConfigureTerminal(opts.Theme, isTTY, os.Getenv)
	reporter := NewDefaultStatusReporter()
	defer reporter.Reset()
	progReporter := NewDefaultProgressReporter()
	defer progReporter.Reset()

	rtCtx, rtCancel := context.WithCancel(context.Background())
	defer rtCancel()

	m := NewModelWithTheme(NewClient(opts.BaseURL, opts.Token), opts.InitialProject, opts.Theme)
	m.keys, m.uiCfg, m.localCfg, m.configPath = opts.Keys, opts.UI, opts.Local, opts.ConfigPath
	m.initLocalAI(opts.Provider)
	m.haptics = NewHapticsEngine(m.uiCfg.Haptics)
	m.autocompleteEnabled = m.uiCfg.GhostText
	m.inlineImagesEnabled = SupportsKittyGraphics(isTTY, m.uiCfg.Images, false, os.Getenv)
	defer reporter.ClearKittyImages()
	if m.uiCfg.BootSplash {
		m.startBootSplash()
	}
	m.configFile, _ = os.Stat(m.configPath)
	if len(opts.KeyNotices) > 0 {
		m.notice = "Keys: " + strings.Join(opts.KeyNotices, " · ")
	}
	if here := strings.TrimSpace(opts.PinnedDir); here != "" {
		m.herePath = here
		m.localFiles, m.localFilesRoot = ScanWorkspaceFiles(here, 4000), here
		if opts.LocalOn {
			m.setLocalOn(true)
		}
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
	// Hover feedback needs every motion event, which floods remote sessions. Buttons, drags
	// and the wheel are enough everywhere else.
	mouseOpt := tea.WithMouseCellMotion()
	if m.uiCfg.Haptics && localai.HapticsSupported() {
		mouseOpt = tea.WithMouseAllMotion()
	}
	m.caret = &caretTracker{}
	out := NewTerminalWriter(os.Stdout, m.caret)
	reporter.w = out
	progOpts := []tea.ProgramOption{tea.WithAltScreen(), mouseOpt, tea.WithReportFocus(), tea.WithOutput(out)}
	if term.IsTerminal(os.Stdin.Fd()) {
		progOpts = append(progOpts, tea.WithInput(newTerminalInput(os.Stdin)))
	}
	if SupportsKittyGraphics(isTTY, true, false, os.Getenv) {
		_, _ = io.WriteString(out, "\x1b[>1u")
		defer func() { _, _ = io.WriteString(out, "\x1b[<u") }()
	}
	_, err := tea.NewProgram(m, progOpts...).Run()
	return err
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink, tickAnimAfter(m.tickGen), m.cmdFetchStatus(), m.cmdFetchEvents(), m.cmdFetchProjects(), m.cmdFetchForgeChanges()}
	if m.client != nil && strings.TrimSpace(m.client.BaseURL) != "" {
		cmds = append(cmds, m.cmdStartRealtime(), m.cmdFetchSnapshotV2())
	}
	if m.bootSplashActive {
		cmds = append(cmds, tea.Tick(bootSplashDuration, func(time.Time) tea.Msg { return bootSplashDoneMsg{} }))
	}
	if m.configPath != "" {
		cmds = append(cmds, pollConfig())
	}
	if m.bridge != nil {
		cmds = append(cmds, waitBridgeEvent(m.bridge.Events))
	}
	return batchNonNil(append(cmds, m.maybeArmAppleRecoveryProbe())...)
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
	if m.paneModel != "" {
		return m.paneModel
	}
	if m.status != nil {
		if m.project != "" && m.status.SpaceModels != nil {
			if sm := strings.TrimSpace(m.status.SpaceModels[m.project]); sm != "" {
				return sm
			}
		}
		if m.status.GlobalForegroundModel != "" {
			return m.status.GlobalForegroundModel
		}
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
	if m.bootSplashActive {
		return false
	}
	if m.emptyCanvasVisible() || m.localCmdRunning || m.hasLiveRunCard() {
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

// Update gives every notice a lifetime and then runs the message through update.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	prevNotice, prevSeq := m.notice, m.noticeSeq
	next, cmd := m.update(msg)
	if nm, ok := next.(Model); ok {
		return nm.updateNoticeExpiry(prevNotice, prevSeq, cmd)
	}
	return next, cmd
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height, m.ready = msg.Width, msg.Height, true
		m.syncComposerHeight()
		m.resizeLayout()
		m.refreshViewportContent()
		return m, m.cmdFetchVisibleImages()
	case tea.FocusMsg:
		m.focused = true
	case tea.BlurMsg:
		m.focused = false
	case realtimeStartedMsg:
		m.realtimeCh, m.realtimeCancel = msg.ch, msg.cancel
		return m, waitRealtimePulse(msg.ch)
	case realtimePulseMsg:
		return m.handleRealtimePulse(msg)
	case v2SnapshotMsg:
		return m.handleV2Snapshot(msg)
	case v2EventsStartedMsg:
		if m.v2EventsCancel != nil {
			m.v2EventsCancel()
		}
		m.v2EventsCh, m.v2EventsCancel, m.v2EventsStarted = msg.ch, msg.cancel, true
		return m, waitV2Event(msg.ch)
	case v2EventMsg:
		return m.handleV2EventMsg(msg)
	case v2EventsClosedMsg:
		m.v2EventsCh = nil
		return m, nil
	case v2AgentsMsg:
		return m.handleV2Agents(msg)
	case v2AgentDetailMsg:
		return m.handleV2AgentDetail(msg)
	case v2SteerMsg:
		return m.handleV2Steer(msg)
	case v2AnswerMsg:
		return m.handleV2Answer(msg)
	case modelSelectResultMsg:
		if msg.err != nil {
			m.paneModel = ""
			return m, tea.Batch(m.setNotice("Could not save model: "+msg.err.Error(), noticeTTL), m.cmdFetchStatus())
		}
		m.paneModel = ""
		return m, m.cmdFetchStatus()
	case inlineImageLoadedMsg:
		if m.kittyFetching != nil {
			delete(m.kittyFetching, msg.key)
		}
		if msg.err == nil && msg.entry.seq != "" && m.kittyCache != nil && m.inlineImagesEnabled {
			m.statusReporter.UploadKittyImage(msg.entry.seq)
			msg.entry.seq = ""
			for _, id := range m.kittyCache.Put(msg.key, msg.entry) {
				m.statusReporter.DeleteKittyImage(id)
			}
			m.refreshViewportContent()
		}
	case tickMsg:
		if msg.gen != m.tickGen {
			return m, nil
		}
		if m.bootSplashActive || m.streaming || m.localCmdRunning || m.peek.Streaming ||
			m.bgFetching > 0 || m.refreshingQ || m.uploadingFiles > 0 || len(m.uploadingNames) > 0 || m.hasActiveRuns() ||
			m.hasForgingChanges() || m.forgeActionPending != "" ||
			m.emptyCanvasVisible() {
			m.tickActive = true
			m.animFrame = (m.animFrame + 1) % 100000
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
			m.dismissSplash()
		}
	case configPollMsg:
		return m, m.reloadConfig()
	case seqMsg:
		switch msg.kind {
		case "worker_poll":
			if !m.realtimeConnected && msg.seq == m.workerPollGen && m.hasActiveRuns() {
				return m, m.cmdFetchWorkerRuns()
			}
		case "realtime_fallback":
			if !m.realtimeConnected && msg.seq == m.realtimeFallbackGen && m.client != nil && m.client.BaseURL != "" {
				cmds := []tea.Cmd{m.cmdFetchStatus(), m.cmdFetchForgeChanges(), m.scheduleRealtimeFallbackPoll()}
				if m.hasActiveRuns() {
					cmds = append(cmds, m.cmdFetchWorkerRuns())
				}
				return m, batchNonNil(cmds...)
			}
		case "progress_err_clear":
			if msg.seq == m.progressErrClearSeq && m.lastOutcome == ProgramStateError {
				m.lastOutcome, m.lastOutcomeMsg = "", ""
				m.syncProgramStatus()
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
		if msg.err != nil {
			return m, nil
		}
		m.runs = msg.val
		if m.hasActiveRuns() {
			return m, batchNonNil(m.scheduleWorkerPoll(), m.ensureAnimTick())
		}
	case forgeChangesMsg:
		m.bgFetching = max(0, m.bgFetching-1)
		if msg.err != nil {
			return m, nil
		}
		if m.knownForgeWaitingIDs == nil {
			m.knownForgeWaitingIDs = make(map[string]brain.ForgeChangeStatus, len(msg.rows))
		}
		if m.forgeLoadedOnce && !m.focused && m.statusReporter != nil {
			for _, row := range msg.rows {
				ch := row.ForgeChange
				if ch.ID == "" || (ch.Status != brain.ForgeStatusReady && ch.Status != brain.ForgeStatusGate && ch.Status != brain.ForgeStatusConflict) {
					continue
				}
				if prevSt, seen := m.knownForgeWaitingIDs[ch.ID]; !seen || prevSt != ch.Status {
					label, title := ch.QualifiedDisplayID(), forgeDisplayTitle(ch)
					if ch.Status == brain.ForgeStatusReady {
						m.statusReporter.Notify("forge-"+ch.ID, "Pantheon", fmt.Sprintf("%s is ready to land: %s", label, title), []NotifyAction{{ID: "inspect", Label: "Review"}})
					} else {
						m.statusReporter.Notify("forge-"+ch.ID, "Pantheon", fmt.Sprintf("%s needs you: %s", label, title), []NotifyAction{{ID: "inspect", Label: "Decide"}})
					}
				}
			}
		}
		clear(m.knownForgeWaitingIDs)
		for _, row := range msg.rows {
			if st := row.Status; row.ID != "" && (st == brain.ForgeStatusReady || st == brain.ForgeStatusGate || st == brain.ForgeStatusConflict) {
				m.knownForgeWaitingIDs[row.ID] = st
			}
		}
		m.applyForgeRows(msg.rows)
		m.forgeLoadedOnce = true
		if m.emptyCanvasVisible() || len(m.items) > 0 {
			m.refreshViewportContent()
		}
		m.resizeLayout()
		m.syncProgramStatus()
		if m.hasForgingChanges() || m.emptyCanvasVisible() {
			return m, m.ensureAnimTick()
		}
		return m, nil
	case forgeActionDoneMsg:
		return m.handleForgeActionDone(msg)
	case questionAnsweredMsg:
		return m.handleQuestionAnswered(msg)

	case bridgeEventMsg:
		return m.handleBridgeEvent(msg.ev)
	case localCmdDoneMsg:
		return m.handleLocalCmdDone(msg)
	case ctrlCResetMsg:
		if msg.seq == m.exitSeq {
			m.exitArmed, m.exitHint = false, ""
		}
	case linkOpenedMsg:
		return m, m.setNotice(pick(msg.err != nil, "Open failed: "+FormatUserErrorSummary(msg.err), "Opened "+msg.label), 2500*time.Millisecond)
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
	case semanticTitleMsg:
		if msg.scope == m.project && msg.title != "" {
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
			if m.autocompleteEnabled && !m.streaming &&
				msg.scope == m.project && msg.mode == m.composerMode && composerCursorAtEnd(m.composer) && m.composer.Value()+m.ghostSuffix == msg.target {
				m.ghostSuffix += msg.suffix
			}
		}
	case undoDoneMsg:
		if msg.err != nil && !(msg.retry && m.lastTurnItem().Role == "error") {
			m.notice = "Undo failed: " + FormatUserErrorSummary(msg.err)
			return m, nil
		}
		return m.applyUndoResult(msg.prompt, msg.retry, false)
	case statusMsg:
		return m.handleStatusMsg(msg)
	case chatEventsMsg:
		if msg.err == nil && msg.project == m.project {
			if m.streaming {
				m.mergeLiveCards(msg.events)
				m.refreshViewportContent()
				return m, m.cmdFetchVisibleImages()
			}
			selected := ""
			if c := m.focusedRunCard(); c != nil {
				selected = c.RunID
			}
			m.items = m.mapEventsToChatItems(msg.events)
			m.cardIdx = -1
			if selected != "" {
				m.cardIdx = m.runCardItemIdx(selected)
			}
			m.cardSelected = m.cardIdx >= 0
			m.resetExpandedStates()
			if len(m.history) == 0 {
				for _, it := range m.items {
					if it.Role == "user" && strings.TrimSpace(it.Text) != "" {
						m.history = append(m.history, it.Text)
					}
				}
			}
			last := m.lastTurnItem()
			if rate := ComputeTurnTokPerSec(last.OutputTokens, last.InputTokens, last.CachedTokens, last.DurationMs, last.TTFTMs, last.TokensPerSec); rate > 0 {
				m.lastTokSec, m.lastTTFTMs = rate, last.TTFTMs
			}
			m.refreshViewportContent()
			var cmds []tea.Cmd
			if imgCmd := m.cmdFetchVisibleImages(); imgCmd != nil {
				cmds = append(cmds, imgCmd)
			}
			if m.emptyCanvasVisible() {
				cmds = append(cmds, m.ensureAnimTick())
			}
			return m, batchNonNil(cmds...)
		}
	case projectsMsg:
		m.bgFetching = max(0, m.bgFetching-1)
		if msg.err == nil {
			for _, p := range msg.projects {
				m.upsertSpace(p)
			}
			m.refreshPaletteItems()
			if m.project != "" {
				return m, m.trackBgFetch(m.cmdFetchProjectDetail(m.project))
			}
		}
	case projectDetailMsg:
		m.bgFetching = max(0, m.bgFetching-1)
		if msg.err == nil && msg.detail != nil {
			m.upsertSpace(msg.detail.Project)
			if msg.detail.Project.ID == m.project {
				m.spaceDetail = msg.detail
				m.resizeLayout()
			}
			if m.spacePreview == nil {
				m.spacePreview = make(map[string]*ProjectDetail)
			}
			m.spacePreview[msg.detail.Project.ID] = msg.detail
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
			m.notice = "Upload warning: " + FormatUserErrorSummary(msg.err)
		}
		return m.launchStreamTurn(msg.prompt, msg.projectID, msg.modelName, msg.fork, msg.attached, msg.attachIDs, msg.ctxFiles)
	case apiMsg[[]usage.PlanQuota]:
		m.refreshingQ = false
		if msg.err != nil {
			m.notice = "Quota refresh failed: " + FormatUserErrorSummary(msg.err)
		} else if m.status != nil {
			m.status.Quotas, m.notice = msg.val, "Quotas refreshed"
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
				m.setErrNotice("Error: ", msg.err)
			} else {
				m.notice = "Error: " + FormatUserErrorSummary(msg.err)
			}
		} else {
			m.notice = msg.note
			if msg.refresh && m.lastOutcome == ProgramStateError {
				m.lastOutcome, m.lastOutcomeMsg = "", ""
			}
		}
		if msg.refresh {
			m.syncProgramStatus()
			return m, tea.Batch(m.cmdFetchStatus(), m.cmdFetchProjects(), m.cmdFetchForgeChanges())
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
		if m.bootSplashActive {
			if msg.Action == tea.MouseActionPress {
				m.dismissSplash()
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
		return m.handleKeyMsg(msg)
	default:
		if chord := enhancedKeyboardChord(msg); chord != "" {
			return m.dispatchKey(tea.KeyMsg{Type: tea.KeyNull}, chord)
		}
		if !m.anyOverlayOpen() && !m.bootSplashActive {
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
	if ev.Enabled != nil && *ev.Enabled != m.localOn {
		m.setLocalOn(*ev.Enabled)
		m.appendSystem(pick(m.localOn, "Local read/write is on. Say \"stop using my files\" to turn it off.", "Local access is off."))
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
	return m, batchNonNil(cmds...)
}

func (m *Model) dismissSplash() {
	m.bootSplashActive = false
	m.refreshViewportContent()
}

func (m *Model) abortUpload(onlyFilename, notice string, err error) {
	m.removeUploadingInlineTokens(onlyFilename)
	m.clearUploadState()
	if err != nil && !errors.Is(err, context.Canceled) {
		m.setErrNotice("Upload error: ", err)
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
			m.abortUpload(msg.flagged.Filename, "Possible secret in "+msg.flagged.Filename, nil)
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
		m.notice = pick(len(arts) == 1, fmt.Sprintf("Attached %s (%s)", arts[0].Filename, FormatBytes(arts[0].SizeBytes)), fmt.Sprintf("Attached %d files", len(arts)))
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
	if m.bootSplashActive && msg.err == nil {
		m.dismissSplash()
	}
	if msg.err != nil {
		m.setErrNotice("offline, ", msg.err)
	} else {
		wasRunning := m.hadActiveRun
		if m.lastOutcome == ProgramStateError && strings.HasPrefix(m.notice, "offline") {
			m.notice = ""
		}
		m.status = msg.status
		m.refreshPaletteItems()
		if msg.status != nil && len(msg.status.RecentRuns) > 0 {
			m.runs = msg.status.RecentRuns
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
			if !m.focused && m.statusReporter != nil {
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
	if ch.Event == "navigate" {
		if ch.RunID != "" {
			next, cmd := m.watchAgent(ch.RunID, ch.SpaceID)
			return next, batchNonNil(cmd, readNextStreamChunk(msg.ch, false))
		}
		if ch.SpaceID != "" {
			space := ch.SpaceID
			m.navigateSpace = &space
		}
		return m, readNextStreamChunk(msg.ch, false)
	}
	if ch.Event == "run_card" && ch.RunCard != nil {
		m.mergeLiveCards([]StreamEventPayload{*ch.RunCard})
		m.refreshViewportContent()
		return m, batchNonNil(readNextStreamChunk(msg.ch, false), m.cmdFetchVisibleImages())
	}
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
		if (cur.Thinking != "" || cur.ThinkTokens > 0) && cur.ThinkDurationMs == 0 && !cur.StartedAt.IsZero() {
			cur.ThinkDurationMs = max(int64(1), time.Since(cur.StartedAt).Milliseconds())
		}
	}

	var extraCmds []tea.Cmd
	ended := false
	switch ch.Event {
	case "start":
		cur.WorkRole, cur.Effort, cur.Model = defaultIfEmpty(ch.WorkRole, cur.WorkRole), defaultIfEmpty(ch.Effort, cur.Effort), defaultIfEmpty(ch.Model, cur.Model)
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
		if ch.Tokens > 0 {
			cur.ThinkTokens = ch.Tokens
			if cur.StartedAt.IsZero() {
				cur.StartedAt = time.Now()
			}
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
	case "dispatch":
		for _, d := range ch.Dispatches {
			if !slices.ContainsFunc(cur.Dispatches, func(existing DispatchRef) bool { return existing.RunID == d.RunID && existing.ChangeID == d.ChangeID }) {
				cur.Dispatches = append(cur.Dispatches, d)
			}
		}
	case "done":
		ended = true
		if f := ch.Final; f != nil {
			cur.Text, cur.Thinking = defaultIfEmpty(f.Text, cur.Text), defaultIfEmpty(f.Thinking, cur.Thinking)
			if len(f.RecalledClaims) > 0 {
				cur.RecalledClaims = f.RecalledClaims
			}
			if (cur.Thinking != "" || cur.ThinkTokens > 0) && cur.ThinkDurationMs == 0 {
				switch {
				case f.TTFTMs > 0:
					cur.ThinkDurationMs = f.TTFTMs
				case !cur.StartedAt.IsZero() && time.Since(cur.StartedAt).Milliseconds() > 0:
					cur.ThinkDurationMs = time.Since(cur.StartedAt).Milliseconds()
				case f.DurationMs > 0:
					cur.ThinkDurationMs = f.DurationMs
				}
			}
			cur.WorkRole, cur.Effort, cur.Model, cur.RouteReason, cur.QuotaWarning, cur.Engine = f.Role, defaultIfEmpty(f.Effort, cur.Effort), f.Model, f.RouteReason, f.QuotaWarning, f.Engine
			cur.InputTokens, cur.CachedTokens, cur.OutputTokens, cur.CostUSD = f.InputTokens, f.CachedTokens, f.OutputTokens, f.CostUSD
			rate := ComputeTurnTokPerSec(f.OutputTokens, f.InputTokens, f.CachedTokens, f.DurationMs, f.TTFTMs, f.TokensPerSec)
			cur.TTFTMs, cur.DurationMs, cur.TokensPerSec = f.TTFTMs, f.DurationMs, rate
			if len(f.ToolTraces) > 0 {
				cur.ToolTraces = filterVisibleToolTraces(f.ToolTraces)
			}
			finalizePendingToolTraces(cur)
			if len(ch.Dispatches) > 0 {
				cur.Dispatches = ch.Dispatches
			}
			m.lastTokSec, m.lastTTFTMs = rate, cur.TTFTMs
		}
		m.lastOutcome = ProgramStateDone
		m.lastOutcomeMsg = defaultIfEmpty(FirstLine(cur.Text), pick(cur.Model != "", "replied via "+shortName(cur.Model), ""))
		if len(cur.ToolTraces) > 0 {
			extraCmds = append(extraCmds, m.cmdFetchWorkerRuns())
		}
		extraCmds = append(extraCmds, m.cmdPostTurnIntelligence(m.lastUserPrompt(), cur.Text))
	case "cancelled":
		ended = true
		cur.Streaming = false
		cur.Cancelled = true
		if cur.CancelledAfter == 0 && !cur.StartedAt.IsZero() {
			cur.CancelledAfter = time.Since(cur.StartedAt)
		}
		finalizePendingToolTraces(cur)
		m.lastOutcome, m.lastOutcomeMsg = ProgramStateIdle, ""
	case "error":
		ended = true
		if n := len(m.items); n > 0 && m.items[n-1].Role == "assistant" && strings.TrimSpace(m.items[n-1].Text) == "" && strings.TrimSpace(m.items[n-1].Thinking) == "" && len(m.items[n-1].ToolTraces) == 0 && len(m.items[n-1].Dispatches) == 0 {
			m.items = m.items[:n-1]
		}
		if ch.Err != nil {
			summary, code, detail, retryable := strings.TrimSpace(ch.Err.Error()), ch.ErrCode, ch.ErrDetail, ch.ErrRetryable
			if code == "" {
				ee := engine.ClassifyError(ch.Err, 0)
				summary, code, retryable, detail = ee.Summary, ee.Code, retryable || ee.Retryable, defaultIfEmpty(detail, ee.Detail)
			}
			errItem := ChatItem{Role: "error", Text: summary, ErrCode: code, ErrDetail: detail, ErrRetryable: retryable, Survived: ch.Survived, Dispatches: ch.Dispatches}
			if len(ch.Dispatches) > 0 {
				errItem.Advice = runCardAdvice
			}
			m.items = append(m.items, errItem)
			m.lastOutcome, m.lastOutcomeMsg = ProgramStateError, FirstLine(summary)
			extraCmds = append(extraCmds, m.scheduleProgressErrClear())
		}
	}
	if ch.Event == "dispatch" || ended {
		m.addDispatchCards(ch.Dispatches)
	}
	if ended {
		m.resetStreamState()
		cur.Streaming = false
		m.syncProgramStatus()
		m.refreshViewportContent()
		endCmd := batchNonNil(append([]tea.Cmd{m.cmdFetchStatus(), m.cmdFetchForgeChanges()}, extraCmds...)...)
		if ch.Event != "done" {
			m.restoreQueueToComposer()
			return m, endCmd
		}
		if m.navigateSpace != nil && len(m.queued) == 0 {
			target := *m.navigateSpace
			m.navigateSpace = nil
			next, nav := m.mountProject(target)
			return next, batchNonNil(endCmd, nav)
		}
		next, queueCmd := m.drainQueue()
		return next, batchNonNil(endCmd, queueCmd)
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
	if ((!m.usageOpen && !m.shortcutsOpen) || m.palette.Open || m.peek.Open) && !msg.Paste {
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

// lastExchange is the last thing said in this place and its reply, carried as the trail.
func (m Model) lastExchange() *ChatTrail {
	for i := len(m.items) - 1; i >= 0; i-- {
		if it := m.items[i]; it.Role == "user" && !it.Fork && strings.TrimSpace(it.Text) != "" {
			t := &ChatTrail{From: m.project, User: it.Text}
			for _, next := range m.items[i+1:] {
				if next.Role == "assistant" && strings.TrimSpace(next.Text) != "" {
					t.Assistant = next.Text
					break
				}
			}
			return t
		}
	}
	return nil
}

func (m *Model) upsertSpace(p Space) {
	for i := range m.spaces {
		old := &m.spaces[i]
		if old.ID != p.ID {
			continue
		}
		old.Name = defaultIfEmpty(p.Name, old.Name)
		if p.Stage != "" {
			old.Stage = p.Stage
		}
		if p.LiveURL != "" || (p.Stage != "" && p.Stage != "live") {
			old.LiveURL = p.LiveURL
		}
		if !p.UpdatedAt.IsZero() {
			old.UpdatedAt = p.UpdatedAt
		}
		old.DefaultBranch = defaultIfEmpty(p.DefaultBranch, old.DefaultBranch)
		return
	}
	m.spaces = append(m.spaces, p)
}

func (m Model) mountProject(projectID string) (tea.Model, tea.Cmd) {
	projectID = strings.TrimSpace(projectID)
	m.closeAllOverlays()
	if m.focusedAgentID != "" {
		m.clearAgentFocus()
	}
	if projectID == m.project {
		m.composer.Focus()
		m.resizeLayout()
		m.refreshViewportContent()
		return m, nil
	}
	if m.streaming || m.uploadingFiles > 0 || m.localCmdRunning {
		return m, m.setNotice("Switch after the current turn finishes", noticeTTL)
	}
	if m.project != "" {
		m.lastOtherSpace = m.project
	}
	m.trail = m.lastExchange()
	m.project, m.semanticTitle, m.paneModel = projectID, "", ""
	m.items, m.history, m.spaceDetail = nil, nil, nil
	m.historyIdx, m.cardIdx, m.cardSelected = -1, -1, false
	m.leaveQuestion()
	m.peek.Reset()
	m.clearGhost()
	m.viewport.GotoBottom()
	m.autoScroll = true
	m.syncProgramStatus()
	m.refreshPaletteItems()
	m.resizeLayout()
	m.refreshViewportContent()
	var detail tea.Cmd
	if projectID != "" && m.client != nil {
		detail = m.cmdFetchProjectDetail(projectID)
	}
	return m, batchNonNil(m.cmdFetchEvents(), m.cmdFetchStatus(), detail)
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
		title, _ := m.emptyStreamWork()
		return mk(ProgramStateWorking, "", "forging: "+defaultIfEmpty(title, "change"))
	case m.lastOutcome == ProgramStateError:
		return mk(ProgramStateError, "", m.lastOutcomeMsg)
	case len(m.forgeWaitingChanges()) > 0:
		waiting := m.forgeWaitingChanges()
		if len(waiting) == 1 {
			ch := waiting[0]
			space := defaultIfEmpty(strings.TrimSpace(ch.SpaceID), "Pantheon")
			if ch.Status == brain.ForgeStatusGate {
				return mk(ProgramStateBlocked, BlockedKindQuestion, fmt.Sprintf("%s needs a decision: %s", space, forgeDisplayTitle(ch)))
			}
			return mk(ProgramStateBlocked, BlockedKindQuestion, fmt.Sprintf("%s is ready to land", space))
		}
		return mk(ProgramStateBlocked, BlockedKindQuestion, pluralize(len(waiting), "change", "changes")+" ready to land")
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
	m.beginUploadBatch(paths, pick(len(paths) == 1, "Uploading "+filepath.Base(paths[0]), fmt.Sprintf("Uploading %d files", len(paths))))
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

func (m *Model) removePendingAttachment(idx int) {
	if idx >= 0 && idx < len(m.pendingAttachments) {
		m.notice = "Removed " + m.pendingAttachments[idx].Filename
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
	default:
		topic = defaultIfEmpty(m.semanticTitle, m.project)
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
	return BuildLocalContextWithBridge(sid, connected, m.localOn, m.hereDir(), ctxFiles, m.localCfg.Shell)
}

func (m Model) submitComposerText(text string) (tea.Model, tea.Cmd) {
	m.turnLocalOnFor(text)
	if trimmed := strings.TrimSpace(text); strings.HasPrefix(trimmed, "!") && len(strings.TrimSpace(trimmed[1:])) > 0 {
		if m.localCmdRunning {
			return m, nil
		}
		return m.startLocalCommand(strings.TrimSpace(trimmed[1:]))
	}
	if strings.HasPrefix(text, "/") {
		name := strings.Fields(text)[0]
		rest := strings.TrimPrefix(text, name)
		if action := slashAction(strings.ToLower(name)); action != "" {
			return m.runAppAction(action, strings.TrimSpace(rest))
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
	for _, rf := range ExtractReferencedLocalFiles(text, m.hereDir()) {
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
		m.notice = fmt.Sprintf("Uploading %d referenced files", len(toUpload))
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
		ChatItem{Role: "user", Text: text, ProjectID: projectID, Fork: fork, Attachments: attached, CreatedAt: time.Now()},
		ChatItem{Role: "assistant", Model: modelName, Streaming: true, StartedAt: time.Now()},
	)
	ctx, cancel := context.WithCancel(context.Background())
	m.streaming, m.attachmentOCR, m.lastOutcome, m.lastOutcomeMsg = true, "", "", ""
	m.streamCancel, m.streamStart, m.autoScroll = cancel, time.Now(), true
	m.streamTTFTMs, m.streamTokSec, m.streamApproxTk, m.streamStatusPhase, m.streamStatusMessage = 0, 0, 0, "", ""
	m.syncProgramStatus()
	m.refreshViewportContent()
	clientTurnID := brain.NewID()
	m.activeClientTurnID = clientTurnID
	ch := m.client.StreamChatOpts(ctx, ChatOptions{ProjectID: projectID, Message: text, Model: modelName, ClientTurnID: clientTurnID, Fork: fork, Attachments: attachIDs, LocalCtx: m.bridgeLocalContext(ctxFiles), Trail: m.trail})
	m.trail = nil
	return m, batchNonNil(readNextStreamChunk(ch, false), m.ensureAnimTick(), m.cmdFetchInlineImagesForArtifacts(attached))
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
		m.notice = "Nothing to copy"
	} else {
		m.statusReporter.CopyClipboard(text)
		m.notice = "Copied the reply"
	}
	return m, nil
}

func clampSlashIdx(idx, n int) int { return max(0, min(max(0, n-1), idx)) }

func (m Model) startLocalCommand(cmdStr string) (tea.Model, tea.Cmd) {
	if m.isSSH {
		return m, m.setNotice(m.localShellNotice(), noticeTTL)
	}
	cwd := m.hereDir()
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
	m.bridgeConnected = false
}

// hereDir is the folder "here" means: the active folder, else the folder the pane runs in.
func (m Model) hereDir() string { return defaultIfEmpty(m.pinnedDir, m.herePath) }

// setLocalOn turns local access for this pane on or off. Off keeps nothing, on needs a folder.
func (m *Model) setLocalOn(on bool) {
	if on && (m.herePath == "" || m.isSSH) {
		return
	}
	m.localOn = on
	m.setPinnedDir(pick(on, m.herePath, ""))
	if m.bridge != nil {
		m.bridge.SetEnabled(on)
	}
	if !on && m.herePath != "" {
		m.localFiles, m.localFilesRoot = ScanWorkspaceFiles(m.herePath, 4000), m.herePath
	}
}

// turnLocalOnFor turns access on when this message asks for the user's files, with @ or a leading !.
func (m *Model) turnLocalOnFor(text string) {
	if m.localOn || m.herePath == "" || m.isSSH {
		return
	}
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "!") || len(ExtractReferencedLocalFiles(text, m.herePath)) > 0 {
		m.setLocalOn(true)
		m.appendSystem("Local read/write is on. Say \"stop using my files\" to turn it off.")
	}
}

func (m *Model) ensureBridgeStarted() tea.Cmd {
	if m.herePath == "" || m.isSSH || m.client == nil || strings.TrimSpace(m.client.BaseURL) == "" {
		return nil
	}
	if m.bridge != nil {
		m.bridge.SetPinnedDir(m.herePath)
		return nil
	}
	br := NewLocalBridgeClient(m.client.BaseURL, m.client.Token, m.herePath)
	br.SetEnabled(m.localOn)
	br.SetGuardConfig(m.localCfg)
	br.loadJournal()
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

func (m *Model) setPinnedDir(absDir string) {
	cleaned := strings.TrimSpace(absDir)
	m.pinnedDir = cleaned
	if m.bridge != nil && cleaned != "" {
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
func (m Model) lastUserPrompt() string {
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].Role == "user" && strings.TrimSpace(m.items[i].Text) != "" {
			return m.items[i].Text
		}
	}
	return ""
}

// lastTurnItem is the newest item of the conversation itself. Run cards sit below the
// reply that started them and are not part of the turn.
func (m Model) lastTurnItem() ChatItem {
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].RunCard == nil {
			return m.items[i]
		}
	}
	return ChatItem{}
}

// popLastTurnLocally drops the last prompt and its reply. Run cards stay, as they do on
// the server.
func (m *Model) popLastTurnLocally() {
	var cards []ChatItem
	for n := len(m.items); n > 0 && m.items[n-1].RunCard != nil; n = len(m.items) {
		cards = append([]ChatItem{m.items[n-1]}, cards...)
		m.items = m.items[:n-1]
	}
	defer func() { m.items = append(m.items, cards...) }()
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
		m.notice = "Retrying the last turn"
		if offline {
			m.pushItem(ChatItem{Role: "user", Text: prompt, ProjectID: m.project})
			return m, nil
		}
		return m.submitComposerText(prompt)
	}
	if strings.TrimSpace(prompt) != "" {
		m.setComposerValue(prompt)
	}
	m.notice = "Undid the last turn"
	return m, nil
}

func (m Model) triggerUndoOrRetry(retry bool) (tea.Model, tea.Cmd) {
	if m.streaming {
		m.notice = "Wait for the stream to finish before undoing"
		return m, nil
	}
	prompt := m.lastUserPrompt()
	if prompt == "" {
		m.notice = "Nothing to undo"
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

// mapEventsToChatItems turns the stored Stream events into the items of the transcript.
// A turn the server marked as cancelled keeps its interrupted marker, and a failed turn
// keeps the builds that survived it.
func (m Model) mapEventsToChatItems(events []StreamEventPayload) []ChatItem {
	var out []ChatItem
	events = orderRunCards(events)
	cards := newRunCardFolder(events)
	for _, ev := range events {
		p := ev.Payload
		switch ev.Kind {
		case string(brain.EventRunCard):
			out = cards.add(out, ev)
		case "local_cmd":
			out = append(out, ChatItem{ID: ev.ID, Role: "local_cmd", Command: p.Command, Cwd: p.Cwd, ExitCode: p.ExitCode, DurationMs: p.DurationMs, Text: p.Output, Truncated: p.Truncated, ProjectID: ev.ProjectID, CreatedAt: ev.CreatedAt})
		case "user_msg", "assistant_msg":
			item := ChatItem{
				ID: ev.ID, Role: pick(ev.Kind == "assistant_msg", "assistant", "user"), WorkRole: p.Role, Effort: p.Effort, Text: p.Text, Thinking: p.Thinking, RecalledClaims: p.RecalledClaims,
				Model: p.Model, RouteReason: p.RouteReason, QuotaWarning: p.QuotaWarning, Engine: p.Engine, ProjectID: ev.ProjectID,
				InputTokens: p.InputTokens, CachedTokens: p.CachedTokens, OutputTokens: p.OutputTokens, CostUSD: p.CostUSD,
				TTFTMs: p.TTFTMs, DurationMs: p.DurationMs, TokensPerSec: p.TokensPerSec, ToolTraces: p.ToolTraces, Attachments: p.Attachments, CreatedAt: ev.CreatedAt,
				Dispatches: p.Dispatches,
			}
			if strings.EqualFold(strings.TrimSpace(p.Status), "cancelled") {
				item.Cancelled = true
			}
			out = append(out, item)
		case "turn_error":
			item := ChatItem{
				ID: ev.ID, Role: "error", Text: defaultIfEmpty(p.Error, "The reply was lost"), ErrCode: p.Code, ErrDetail: p.Detail,
				ErrRetryable: p.Retryable, Survived: p.Survived, Dispatches: p.Dispatches, CreatedAt: ev.CreatedAt,
			}
			if len(p.Dispatches) > 0 {
				item.Advice = runCardAdvice
			}
			out = append(out, item)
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
	case "run_updated", "run_step":
		cmds = append(cmds, m.cmdFetchWorkerRuns(), m.cmdFetchStatus(), m.cmdFetchForgeChanges())
		if m.focusedAgentID != "" && (msg.pulse.ID == "" || strings.EqualFold(msg.pulse.ID, m.focusedAgentID)) {
			cmds = append(cmds, m.cmdFetchAgentDetail(m.focusedAgentID, ""))
		}
		if strings.EqualFold(msg.pulse.Kind, "run_updated") {
			cmds = append(cmds, m.cmdFetchSnapshotV2())
			if msg.pulse.ProjectID == "" || msg.pulse.ProjectID == m.project {
				cmds = append(cmds, m.cmdFetchEvents())
			}
		}
	case "stream_live":
		if cmd := m.applyRemoteLiveTurn(msg.pulse.Data); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case "inbox_updated":
		cmds = append(cmds, m.cmdFetchStatus(), m.cmdFetchForgeChanges())
	case "status":
		var sp StatusPulse
		if m.status != nil && len(msg.pulse.Data) > 0 && json.Unmarshal(msg.pulse.Data, &sp) == nil {
			prevModel := m.status.ForegroundModel
			if sp.Quotas != nil {
				m.status.Quotas = sp.Quotas
			}
			m.status.Counters, m.status.LowPoolWarning = sp.Counters, sp.LowPoolWarning
			if sp.InboxOpenCount != nil {
				m.status.InboxOpenCount = *sp.InboxOpenCount
			}
			if sp.ActiveRuns != nil {
				m.status.ActiveRuns = *sp.ActiveRuns
			}
			if sp.ForegroundModel != "" {
				m.status.ForegroundModel = sp.ForegroundModel
			}
			if sp.GlobalForegroundModel != "" {
				m.status.GlobalForegroundModel = sp.GlobalForegroundModel
			}
			if sp.SpaceModels != nil {
				m.status.SpaceModels = sp.SpaceModels
			}
			if prevModel != m.status.ForegroundModel || m.status.Counters != nil {
				cmds = append(cmds, m.cmdFetchStatus())
			}
			m.resizeLayout()
		} else {
			cmds = append(cmds, m.cmdFetchStatus())
		}
	case "project_updated":
		cmds = append(cmds, m.cmdFetchProjects())
	case "stream_event":
		if msg.pulse.ProjectID == "" || msg.pulse.ProjectID == m.project {
			cmds = append(cmds, m.cmdFetchEvents())
		}
	}
	return m, batchNonNil(cmds...)
}

func (m Model) handleOSC99Activation(id, action string) (tea.Model, tea.Cmd) {
	m.dismissSplash()
	act := strings.ToLower(strings.TrimSpace(action))
	if changeID, ok := strings.CutPrefix(id, "forge-"); ok && changeID != "" {
		_ = act
		return m.openWork(changeID)
	}
	if runID, ok := strings.CutPrefix(id, "run-"); ok && runID != "" {
		return m.openWork(pick(runID == "done", "", runID))
	}
	if slices.ContainsFunc(m.runs, func(r brain.Run) bool { return r.ID == id }) ||
		slices.ContainsFunc(m.recentRuns(), func(r brain.Run) bool { return r.ID == id }) {
		return m.openWork(id)
	}
	return m, nil
}

func (m *Model) cmdFetchInlineImagesForArtifacts(arts []brain.Artifact) tea.Cmd {
	if !m.inlineImagesEnabled || m.client == nil || len(arts) == 0 {
		return nil
	}
	w, _ := m.dims()
	if m.kittyFetching == nil {
		m.kittyFetching = make(map[kittyImgCacheKey]bool)
	}
	var cmds []tea.Cmd
	for _, art := range arts {
		if art.ID == "" || !IsImageArtifact(art) {
			continue
		}
		key := inlineImageKey(art.ID, w)
		if _, cached := m.kittyCache.Get(key); cached || m.kittyFetching[key] {
			continue
		}
		m.kittyFetching[key] = true
		imgID := kittyImageIDForArtifact(fmt.Sprintf("%s:%d:%d", art.ID, key.maxCols, key.maxRows))
		client := m.client
		cmds = append(cmds, withTimeoutCmd(20*time.Second, func(ctx context.Context) tea.Msg {
			data, err := client.FetchArtifactBytes(ctx, art.ID)
			if err != nil {
				return inlineImageLoadedMsg{key: key, err: err}
			}
			seq, c, r, origW, origH, err := RenderKittyThumbnail(data, imgID, key.maxCols, key.maxRows)
			if err != nil {
				return inlineImageLoadedMsg{key: key, err: err}
			}
			return inlineImageLoadedMsg{
				key:   key,
				entry: kittyImgEntry{imgID: imgID, seq: seq, cols: c, rows: r, origW: origW, origH: origH, decodedBytes: kittyDecodedBytes(origW, origH, c, r), filename: art.Filename},
			}
		}))
	}
	return batchNonNil(cmds...)
}

func (m *Model) cmdFetchVisibleImages() tea.Cmd {
	if !m.inlineImagesEnabled || m.client == nil {
		return nil
	}
	if m.focusedAgentID != "" {
		return m.cmdFetchInlineImagesForArtifacts(m.focusedPreviewArtifacts())
	}
	var all []brain.Artifact
	for _, it := range m.items {
		all = append(all, it.Attachments...)
	}
	if card := newestFinishedCard(m.items, m.resolveRunCard); card.ThumbnailID != "" {
		all = append(all, previewImage(card.ThumbnailID))
	}
	return m.cmdFetchInlineImagesForArtifacts(all)
}
