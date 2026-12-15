package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/localai"
	"github.com/janpuc/pantheon/internal/usage"
)

// ViewTab identifies one of the 3 top-level Pantheon TUI views.
type ViewTab int

const (
	TabStream ViewTab = iota
	TabInbox
	TabProjects
)

// --- Bubble Tea async messages ---

type statusMsg struct {
	status *StatusPayload
	err    error
}

type eventsMsg struct {
	events []StreamEventPayload
	err    error
}

type inboxMsg struct {
	cards []brain.Task
	err   error
}

type artifactMsg struct {
	id      string
	bundle  *ArtifactBundle
	inspect bool
	err     error
}

type projectsMsg struct {
	projects []brain.Project
	claims   []brain.Claim
	err      error
}

type projectDetailMsg struct {
	detail   *ProjectDetail
	stepRail []brain.RunStep
	err      error
}

type runStepsMsg struct {
	runID string
	steps []brain.RunStep
	err   error
}

type systemDumpMsg struct {
	text string
	err  error
}

type quotasRefreshedMsg struct {
	quotas []usage.PlanQuota
	err    error
}

type compareDoneMsg struct {
	res *CompareResult
	err error
}

type actionNoteMsg struct {
	note string
	err  error
}

type filesUploadedMsg struct {
	artifacts []brain.Artifact
	err       error
}

type streamChunkMsg struct {
	chunk SSEChunk
	ch    <-chan SSEChunk
}

type tickMsg struct {
	gen int
	at  time.Time
}

type ctrlCResetMsg struct {
	seq int
}

type sgrFlushMsg struct {
	seq int
}

type linkOpenedMsg struct {
	label string
	err   error
}

type ghostDebounceMsg struct {
	seq    int
	scope  string
	mode   ComposerMode
	prefix string
}

type ghostResultMsg struct {
	seq    int
	scope  string
	mode   ComposerMode
	prefix string
	suffix string
}

type ghostPrefetchMsg struct {
	scope  string
	mode   ComposerMode
	target string
	suffix string
}

type undoDoneMsg struct {
	prompt string
	retry  bool
	err    error
}

type peekChunkMsg struct {
	chunk SSEChunk
	ch    <-chan SSEChunk
}

type peekActionMsg struct {
	note string
	err  error
}

type localCmdDoneMsg struct {
	itemIdx int
	res     LocalShellResult
	err     error
}

type bridgeEventMsg struct {
	ev LocalBridgeEvent
}

type localRefsUploadedMsg struct {
	prompt      string
	projectID   string
	modelName   string
	fork        bool
	attached    []brain.Artifact
	attachIDs   []string
	ctxFiles    []LocalContextFile
	cacheAdds   map[string]brain.Artifact
	uploadCount int
	err         error
}

type bootSplashDoneMsg struct{}

type sanctuaryIdleCheckMsg struct {
	gen int
}

type workerRunsPollMsg struct {
	gen int
}

type workerRunsLoadedMsg struct {
	runs []brain.Run
	err  error
}

type workerStepsPollMsg struct {
	gen   int
	runID string
}

type workerDetailLoadedMsg struct {
	runID  string
	steps  []brain.RunStep
	steers []brain.RunSteer
	err    error
}

type workerActionDoneMsg struct {
	note         string
	err          error
	refreshRuns  bool
	refreshSteps bool
	runID        string
}

type artifactPulledMsg struct {
	filenames []string
	err       error
	target    string // inbox | workers | stream
}

// Model is the top-level Bubble Tea model for the Pantheon Pi-inspired TUI.
type Model struct {
	client *Client
	theme  Theme

	width  int
	height int
	ready  bool

	activeTab ViewTab
	project   string

	status   *StatusPayload
	items    []ChatItem
	viewport viewport.Model
	composer textarea.Model
	spinner  spinner.Model

	autoScroll        bool
	toolsExpanded     bool
	expandedTools     map[int]bool
	expandedLiveTools map[string]bool
	expandedThinking  map[int]bool
	expandedMemories  map[int]bool

	// Prompt history & inline ghost-text autocomplete
	history             []string
	historyIdx          int
	autocompleteEnabled bool
	ghostSuffix         string
	ghostSeq            int
	ghostCancel         context.CancelFunc
	ghostCache          ghostLRU
	ghostPrefetchKey    string
	ghostPrefetchCancel context.CancelFunc
	recentLocalFiles    []string
	lastLocalCmdSummary string

	// Active SSE stream state
	streaming           bool
	streamCancel        context.CancelFunc
	streamStart         time.Time
	streamTTFTMs        int64
	streamTokSec        float64
	streamApproxTk      int
	streamStatusPhase   string
	streamStatusMessage string
	lastTokSec          float64
	lastTTFTMs          int64

	// Local workspace pinning, @ fuzzy file picker, modal composer, and ephemeral WS bridge
	composerMode      ComposerMode
	animFrame         int
	tickActive        bool
	tickGen           int
	pickerWheelLast   time.Time
	nowFn             func() time.Time
	pinnedDir         string
	localCfg          config.LocalConfig
	localAutoAllow    []string
	localFiles        []string
	localFilesRoot    string
	uploadedFileCache map[string]brain.Artifact
	atIdx             int
	atDismissedToken  string
	localCmdRunning   bool
	localCmdCancel    context.CancelFunc
	bridge            *LocalBridgeClient
	bridgeConnected   bool
	pendingApproval   *LocalApprovalRequest

	// Sovereign Basilica presence (Boot Arrival & Living Ambient Sanctuary)
	uiCfg            config.UIConfig
	bootSplashActive bool
	bootSplashStart  time.Time
	sanctuaryActive  bool
	lastInputAt      time.Time
	idleCheckGen     int

	// Live Cluster Worker Strip & Worker Inspector overlay
	workers            WorkerInspectorState
	workerPollGen      int
	workerStepsPollGen int

	// Local Intelligence Layer (Apple Neural Engine + remote roles.microTask parity)
	intelCfg           config.IntelligenceConfig
	localAI            localai.Provider
	appleRecoveryArmed bool
	haptics            *HapticsEngine
	nextStepSeq        int
	cmdRiskSeq     int
	cmdRiskPreview *localai.CommandRisk
	cmdRiskCmd     string
	approvalRisk   *localai.CommandRisk
	pendingSecret  *pendingSecretAttachment
	semanticTitle  string
	attachmentOCR  string

	// Views & Overlays
	inbox              InboxState
	projects           ProjectsState
	palette            PaletteState
	peek               PeekState
	slashIdx           int
	keys               config.KeyMap
	configPath         string
	streamToolLines    []LineRange
	streamTurnLines    []int
	streamDocLines     []string
	streamLinks        []LinkHit
	hoveredTarget      string
	selection          TextSelection
	noticeSeq          int
	usageOpen          bool
	usageScroll        int
	shortcutsOpen      bool
	shortcutsScroll    int
	refreshingQ         bool
	bgFetching          int
	uploadingFiles      int
	uploadingNames      []string
	uploadStart         time.Time
	uploadCancel        context.CancelFunc
	pendingSubmit       bool
	pendingAttachments  []brain.Artifact
	composerAttachments []ComposerAttachment
	nextAttachID        int
	armedDeleteAttID    int
	sgrState            int // 0=idle, 1=buffered '[', 2=inside leaked SGR mouse sequence
	sgrStartedAt        time.Time
	sgrSeq              int
	exitArmed          bool
	exitSeq            int
	exitHint           string
	notice             string
	statusReporter     *StatusReporter
	lastOutcome        ProgramState
	lastOutcomeMsg     string
	hadActiveRun       bool
}

// NewModel builds the Pantheon TUI model ready for tea.NewProgram or unit testing.
func NewModel(client *Client, initialProject string) Model {
	return NewModelWithTheme(client, initialProject, "dark")
}

// NewModelWithTheme builds the Pantheon TUI model using the requested theme ("dark" or "light").
func NewModelWithTheme(client *Client, initialProject, themeName string) Model {
	theme := ThemeByName(themeName)

	ta := textarea.New()
	ta.Placeholder = defaultComposerPlaceholder
	ta.ShowLineNumbers = false
	ta.CharLimit = 8000
	ta.SetHeight(1)
	ta.SetPromptFunc(2, func(lineIdx int) string {
		if lineIdx == 0 {
			return "› "
		}
		return "  "
	})
	ta.FocusedStyle.Base = lipgloss.NewStyle()
	ta.FocusedStyle.CursorLine = lipgloss.NewStyle()
	ta.FocusedStyle.Prompt = lipgloss.NewStyle().Foreground(theme.Accent).Bold(true)
	ta.FocusedStyle.Placeholder = lipgloss.NewStyle().Foreground(theme.Muted)
	ta.FocusedStyle.Text = lipgloss.NewStyle().Foreground(theme.Text)
	ta.BlurredStyle.Base = lipgloss.NewStyle()
	ta.BlurredStyle.CursorLine = lipgloss.NewStyle()
	ta.BlurredStyle.Prompt = lipgloss.NewStyle().Foreground(theme.Muted)
	ta.Cursor.Style = lipgloss.NewStyle().Foreground(theme.Accent)
	ta.Cursor.TextStyle = lipgloss.NewStyle().Foreground(theme.Text)
	ta.Cursor.SetMode(cursor.CursorStatic)
	ta.Focus()

	sp := spinner.New()
	sp.Spinner = spinner.MiniDot

	vp := viewport.New(80, 20)

	m := Model{
		client:              client,
		theme:               theme,
		activeTab:           TabStream,
		project:             initialProject,
		viewport:            vp,
		composer:            ta,
		spinner:             sp,
		keys:                config.DefaultKeyMap(),
		configPath:          config.DefaultTOMLPath(),
		autoScroll:          true,
		autocompleteEnabled: true,
		historyIdx:          -1,
		localAutoAllow:      config.DefaultLocalAutoAllowCommands(),
		uploadedFileCache:   make(map[string]brain.Artifact),
		uiCfg:               config.DefaultUIConfig(),
		lastInputAt:         time.Now(),
		intelCfg:            config.DefaultIntelligenceConfig(),
		haptics:             NewHapticsEngine(config.DefaultHapticsConfig()),
		inbox: InboxState{
			PreviewBundles: make(map[string]*ArtifactBundle),
		},
	}
	m.initLocalAI(m.intelCfg)
	return m
}

// Run starts the interactive Pantheon TUI with alt-screen, mouse clicks/wheel, and OSC 7501 status reporting.
func Run(baseURL, token, initialProject string) error {
	return RunWithBindings(baseURL, token, initialProject, config.DefaultKeyBindings())
}

// RunWithBindings starts the Pantheon TUI with user-configured [keybindings] from config.toml.
func RunWithBindings(baseURL, token, initialProject string, kb config.KeyBindings) error {
	return RunWithOptions(baseURL, token, initialProject, kb, "dark")
}

// RunOptions configures interactive Pantheon TUI launch.
type RunOptions struct {
	BaseURL        string
	Token          string
	InitialProject string
	PinnedDir      string
	Local          config.LocalConfig
	LocalAutoAllow []string
	UI             config.UIConfig
	KeyBindings    config.KeyBindings
	Theme          string
	Autocomplete   bool
	Intelligence   config.IntelligenceConfig
	Haptics        config.HapticsConfig
}

// RunWithOptions starts the Pantheon TUI with user-configured [keybindings], theme ("dark" or "light"),
// and optional inline autocomplete setting.
func RunWithOptions(baseURL, token, initialProject string, kb config.KeyBindings, themeName string, autocompleteOpt ...bool) error {
	ac := true
	if len(autocompleteOpt) > 0 {
		ac = autocompleteOpt[0]
	}
	return RunWithConfig(RunOptions{
		BaseURL:        baseURL,
		Token:          token,
		InitialProject: initialProject,
		KeyBindings:    kb,
		Theme:          themeName,
		Autocomplete:   ac,
	})
}

// RunWithConfig starts the Pantheon TUI with full workspace, keybinding, theme, and autocomplete options.
func RunWithConfig(opts RunOptions) (retErr error) {
	reporter := NewDefaultStatusReporter()
	defer reporter.Reset()

	m := NewModelWithTheme(NewClient(opts.BaseURL, opts.Token), opts.InitialProject, opts.Theme)
	m.keys = mergeKeyBindings(opts.KeyBindings)
	intelCfg := opts.Intelligence
	if strings.TrimSpace(intelCfg.Provider) == "" && intelCfg.Autocomplete == nil && intelCfg.NextStepChip == nil &&
		intelCfg.CommandRisk == nil && intelCfg.CommandTriage == nil && intelCfg.SemanticTabTitle == nil && intelCfg.ScreenshotOCR == nil {
		intelCfg = config.DefaultIntelligenceConfig()
	}
	m.initLocalAI(intelCfg)
	m.haptics = NewHapticsEngine(opts.Haptics)
	m.autocompleteEnabled = opts.Autocomplete && m.intelCfg.AutocompleteEnabled()
	m.uiCfg = opts.UI.Merge()
	if m.uiCfg.BootSplashEnabled() && m.uiCfg.EffectiveBootSplashMs() > 0 {
		m.startBootSplash()
	}
	m.localCfg = opts.Local
	if opts.LocalAutoAllow != nil {
		m.localAutoAllow = append([]string(nil), opts.LocalAutoAllow...)
		if m.localCfg.AutoAllowCommands == nil {
			m.localCfg.AutoAllowCommands = append([]string(nil), opts.LocalAutoAllow...)
		}
	}
	if strings.TrimSpace(opts.PinnedDir) != "" {
		m.setPinnedDir(opts.PinnedDir)
		if strings.TrimSpace(opts.BaseURL) != "" {
			br := NewLocalBridgeClient(opts.BaseURL, opts.Token, m.pinnedDir, m.localAutoAllow)
			br.SetGuardConfig(m.localCfg)
			if prov := m.effectiveLocalAI(); prov != nil && prov.Name() != "off" {
				br.SetCommandClassifier(func(ctx context.Context, command, cwd string) localai.CommandRisk {
					risk, _ := prov.ClassifyCommand(ctx, localai.ClassifyCommandRequest{Command: command, Cwd: cwd})
					return risk
				})
			}
			br.Start()
			defer br.Stop()
			m.bridge = br
		}
	}
	m.statusReporter = reporter
	reporter.SetTitle(m.terminalTitleContext())
	reporter.Report(ProgramStatus{State: ProgramStateIdle, App: defaultProgramStatusApp})

	defer func() {
		if r := recover(); r != nil {
			retErr = fmt.Errorf("terminal UI recovered from an unexpected error: %v", r)
		}
	}()

	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseAllMotion())
	_, err := p.Run()
	return err
}

func mergeKeyBindings(kb config.KeyBindings) config.KeyBindings {
	return kb.Merge()
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		textarea.Blink,
		m.spinner.Tick,
		tickAnimAfter(m.tickGen),
		m.cmdFetchStatus(),
		m.cmdFetchEvents(),
		m.cmdFetchInbox(),
		m.cmdFetchProjects(),
	}
	if m.bootSplashActive {
		ms := m.uiCfg.EffectiveBootSplashMs()
		cmds = append(cmds, bootSplashDoneAfter(time.Duration(ms)*time.Millisecond))
	}
	if idleCmd := m.scheduleSanctuaryIdleCheck(); idleCmd != nil {
		cmds = append(cmds, idleCmd)
	}
	if m.bridge != nil {
		cmds = append(cmds, waitBridgeEvent(m.bridge.Events))
	}
	if cmd := m.maybeArmAppleRecoveryProbe(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	return tea.Batch(cmds...)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.ready = true
		m.syncComposerHeight()
		m.resizeLayout()
		m.refreshViewportContent()
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		if m.streaming {
			m.refreshViewportContent()
		}
		return m, cmd

	case tickMsg:
		if msg.gen != m.tickGen {
			return m, nil
		}
		emptyInboxAnim := m.activeTab == TabInbox && len(m.inbox.Cards) == 0
		if m.bootSplashActive || m.sanctuaryActive || m.workers.Open || m.streaming || m.localCmdRunning || m.peek.Streaming || m.bgFetching > 0 || m.refreshingQ || m.uploadingFiles > 0 || len(m.uploadingNames) > 0 || m.hasActiveRuns() || m.emptyCanvasVisible() || emptyInboxAnim {
			m.tickActive = true
			m.animFrame = (m.animFrame + 1) % 100000
			m.inbox.AnimFrame = m.animFrame
			m.projects.AnimFrame = m.animFrame
			if !m.bootSplashActive && !m.sanctuaryActive && (m.streaming || m.localCmdRunning || m.emptyCanvasVisible()) {
				m.refreshViewportContent()
			}
			if (m.streaming || m.localCmdRunning || m.uploadingFiles > 0) && m.animFrame%4 == 0 {
				m.syncProgramStatus()
			}
			return m, tickAnimAfter(m.tickGen)
		}
		m.tickActive = false
		return m, nil

	case bootSplashDoneMsg:
		if m.bootSplashActive {
			m.bootSplashActive = false
			m.refreshViewportContent()
		}
		return m, nil

	case sanctuaryIdleCheckMsg:
		if msg.gen != m.idleCheckGen {
			return m, nil
		}
		idleSec := m.uiCfg.EffectiveSanctuaryIdleSeconds()
		if idleSec <= 0 {
			return m, nil
		}
		if m.sanctuaryActive || m.bootSplashActive {
			return m, nil
		}
		if m.canAutoEnterSanctuary() && m.now().Sub(m.lastInputAt) >= time.Duration(idleSec)*time.Second {
			m.sanctuaryActive = true
			return m, m.ensureAnimTick()
		}
		return m, m.scheduleSanctuaryIdleCheck()

	case workerRunsPollMsg:
		if msg.gen != m.workerPollGen {
			return m, nil
		}
		if !m.workers.Open && !m.hasActiveRuns() {
			return m, nil
		}
		return m, m.cmdFetchWorkerRuns()

	case workerRunsLoadedMsg:
		m.workers.Loading = false
		if msg.err != nil {
			if m.workers.Open {
				m.workers.StatusNote = FormatUserErrorSummary(msg.err)
			}
			return m, nil
		}
		m.mergeWorkerRuns(msg.runs)
		var cmds []tea.Cmd
		if m.workers.Open {
			if sel := m.workers.selectedRun(); sel != nil && sel.ID != m.workers.SelectedRunID {
				m.workers.SelectedRunID = sel.ID
				cmds = append(cmds, m.cmdFetchWorkerDetail(sel.ID))
			}
		}
		if m.hasActiveRuns() || m.workers.Open {
			cmds = append(cmds, m.scheduleWorkerPoll())
			if tc := m.ensureAnimTick(); tc != nil {
				cmds = append(cmds, tc)
			}
		}
		return m, batchNonNil(cmds...)

	case workerStepsPollMsg:
		if msg.gen != m.workerStepsPollGen || !m.workers.Open {
			return m, nil
		}
		sel := m.workers.selectedRun()
		if sel == nil || sel.ID != msg.runID || !isRunActiveStatus(sel.Status) {
			return m, nil
		}
		return m, m.cmdFetchWorkerDetail(sel.ID)

	case workerDetailLoadedMsg:
		if msg.err != nil {
			if m.workers.Open {
				m.workers.StatusNote = FormatUserErrorSummary(msg.err)
			}
			return m, nil
		}
		if sel := m.workers.selectedRun(); sel != nil && sel.ID == msg.runID {
			m.workers.Steps = msg.steps
			m.workers.Steers = msg.steers
			if m.workers.Open && isRunActiveStatus(sel.Status) {
				return m, m.scheduleWorkerStepsPoll(sel.ID)
			}
		}
		return m, nil

	case workerActionDoneMsg:
		if msg.err != nil {
			clean := FormatUserErrorSummary(msg.err)
			m.workers.StatusNote = "error: " + clean
			m.notice = "error: " + clean
			return m, nil
		}
		m.workers.StatusNote = msg.note
		m.notice = msg.note
		var cmds []tea.Cmd
		if msg.refreshRuns {
			cmds = append(cmds, m.cmdFetchWorkerRuns(), m.cmdFetchStatus())
		}
		if msg.refreshSteps && msg.runID != "" {
			cmds = append(cmds, m.cmdFetchWorkerDetail(msg.runID))
		}
		return m, batchNonNil(cmds...)

	case artifactPulledMsg:
		m.noticeSeq++
		if msg.err != nil {
			clean := FormatUserErrorSummary(msg.err)
			m.notice = "pull error: " + clean
			if msg.target == "inbox" {
				m.inbox.StatusNote = "pull error: " + clean
			} else if msg.target == "workers" {
				m.workers.StatusNote = "pull error: " + clean
			}
			return m, clearNoticeAfter(m.noticeSeq, 4*time.Second)
		}
		var savedNote string
		if len(msg.filenames) == 1 {
			savedNote = "✓ Saved " + msg.filenames[0]
		} else {
			savedNote = fmt.Sprintf("✓ Saved %d files (%s)", len(msg.filenames), strings.Join(msg.filenames, ", "))
		}
		m.notice = savedNote
		if msg.target == "inbox" {
			m.inbox.StatusNote = savedNote
		} else if msg.target == "workers" {
			m.workers.StatusNote = savedNote
		}
		m.haptics.PreviewPattern("light")
		return m, clearNoticeAfter(m.noticeSeq, 4*time.Second)

	case bridgeEventMsg:
		ev := msg.ev
		var cmds []tea.Cmd
		if ev.Connected != nil {
			m.bridgeConnected = *ev.Connected
		}
		if ev.WriteNotice != "" {
			m.noticeSeq++
			m.notice = ev.WriteNotice
			cmds = append(cmds, clearNoticeAfter(m.noticeSeq, 4*time.Second))
			if len(ev.WrittenFiles) > 0 {
				for _, wf := range ev.WrittenFiles {
					m.recordRecentLocalFile(wf.Path)
				}
				// Record local write summaries directly onto the active streaming assistant turn (NEVER split m.items with mid-stream system rows).
				if cur := m.activeStreamingAssistantItem(); cur != nil {
					cur.LocalWrites = append(cur.LocalWrites, ev.WrittenFiles...)
				}
			} else if f := strings.TrimSpace(strings.TrimPrefix(ev.WriteNotice, "Updated ")); f != "" {
				if idx := strings.Index(f, " ("); idx > 0 {
					f = f[:idx]
				}
				m.recordRecentLocalFile(f)
			}
			if m.pinnedDir != "" {
				m.localFiles = ScanWorkspaceFiles(m.pinnedDir, 4000)
				m.localFilesRoot = m.pinnedDir
			}
			m.refreshViewportContent()
		}
		if ev.BlockedNotice != "" {
			m.items = append(m.items, ChatItem{
				Role:         "error",
				Text:         ev.BlockedNotice,
				ErrCode:      "safety_guard",
				ErrRetryable: false,
			})
			m.haptics.TriggerAlert()
			m.refreshViewportContent()
		}
		if ev.Approval != nil {
			m.pendingApproval = ev.Approval
			m.haptics.TriggerAlert()
			if rc := m.startApprovalRiskCheck(ev.Approval); rc != nil {
				cmds = append(cmds, rc)
			}
			m.resizeLayout()
		}
		if m.bridge != nil {
			cmds = append(cmds, waitBridgeEvent(m.bridge.Events))
		}
		if len(cmds) > 0 {
			return m, tea.Batch(cmds...)
		}
		return m, nil

	case localCmdDoneMsg:
		m.localCmdRunning = false
		m.localCmdCancel = nil
		if msg.itemIdx >= 0 && msg.itemIdx < len(m.items) {
			it := &m.items[msg.itemIdx]
			it.Streaming = false
			it.ExitCode = msg.res.ExitCode
			it.DurationMs = msg.res.DurationMs
			it.Truncated = msg.res.Truncated
			it.Text = msg.res.Combined
			if msg.err != nil && it.Text == "" {
				it.Text = msg.err.Error()
			}
		}
		m.syncProgramStatus()
		m.refreshViewportContent()
		if strings.TrimSpace(msg.res.Command) != "" {
			snippet := strings.Join(strings.Fields(msg.res.Combined), " ")
			if len([]rune(snippet)) > 120 {
				snippet = string([]rune(snippet)[:120])
			}
			if snippet != "" {
				m.lastLocalCmdSummary = fmt.Sprintf("%s (exit %d): %s", strings.TrimSpace(msg.res.Command), msg.res.ExitCode, snippet)
			} else {
				m.lastLocalCmdSummary = fmt.Sprintf("%s (exit %d)", strings.TrimSpace(msg.res.Command), msg.res.ExitCode)
			}
		}
		var cmds []tea.Cmd
		if m.client != nil && strings.TrimSpace(msg.res.Command) != "" {
			client := m.client
			proj := m.project
			res := msg.res
			cmds = append(cmds, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = client.RecordLocalCommand(ctx, proj, res.Command, res.Cwd, res.ExitCode, res.DurationMs, res.Combined, res.Truncated)
				return nil
			})
		}
		if msg.res.ExitCode != 0 {
			if tc := m.cmdTriageFailedLocalCmd(msg.itemIdx, msg.res); tc != nil {
				cmds = append(cmds, tc)
			}
		}
		if len(cmds) > 0 {
			return m, tea.Batch(cmds...)
		}
		return m, nil

	case ctrlCResetMsg:
		if msg.seq == m.exitSeq {
			m.exitArmed = false
			m.exitHint = ""
		}
		return m, nil

	case sgrFlushMsg:
		if m.sgrState == 1 && msg.seq == m.sgrSeq {
			m.sgrState = 0
			return m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'['}})
		}
		return m, nil

	case selectionFlashClearMsg:
		if msg.seq == m.selection.FlashSeq && !m.selection.Dragging {
			m.selection = TextSelection{}
		}
		return m, nil

	case noticeClearMsg:
		if msg.seq == m.noticeSeq {
			m.notice = ""
		}
		return m, nil

	case linkOpenedMsg:
		m.noticeSeq++
		if msg.err != nil {
			m.notice = "open failed: " + FormatUserErrorSummary(msg.err)
		} else {
			m.notice = "Opened " + msg.label
		}
		return m, clearNoticeAfter(m.noticeSeq, 2500*time.Millisecond)

	case ghostDebounceMsg:
		prov := m.effectiveLocalAI()
		if !m.autocompleteEnabled || prov == nil || prov.Name() == "off" || msg.seq != m.ghostSeq || m.activeTab != TabStream || m.streaming {
			return m, nil
		}
		if prov.Name() == "remote" && m.client == nil {
			return m, nil
		}
		if msg.scope != m.project || msg.mode != m.composerMode {
			return m, nil
		}
		if m.composer.Value() != msg.prefix || !composerCursorAtEnd(m.composer) {
			return m, nil
		}
		m.cancelGhostRequest()
		ctx, cancel := context.WithTimeout(context.Background(), 3000*time.Millisecond)
		m.ghostCancel = cancel
		return m, m.cmdStreamGhostLocalAI(ctx, msg.seq, msg.scope, msg.mode, m.buildCompleteRequest(msg.prefix))

	case appleRecoveryTickMsg:
		return m.handleAppleRecoveryTick()

	case ghostStreamDeltaMsg:
		if msg.done {
			if msg.full != "" {
				m.ghostCache.Put(ghostCacheKey(msg.scope, msg.mode, msg.prefix), msg.full, time.Now())
			}
			if m.autocompleteEnabled && msg.seq == m.ghostSeq && m.activeTab == TabStream && !m.streaming &&
				msg.scope == m.project && msg.mode == m.composerMode && m.composer.Value() == msg.prefix && composerCursorAtEnd(m.composer) {
				m.ghostSuffix = msg.full
			}
			if cmd := m.maybeArmAppleRecoveryProbe(); cmd != nil {
				return m, cmd
			}
			return m, nil
		}
		if !m.autocompleteEnabled || msg.seq != m.ghostSeq || m.activeTab != TabStream || m.streaming {
			return m, nil
		}
		if msg.scope == m.project && msg.mode == m.composerMode && m.composer.Value() == msg.prefix && composerCursorAtEnd(m.composer) {
			if msg.delta != "" {
				m.ghostSuffix += msg.delta
			}
			if msg.ch != nil {
				return m, readNextGhostStreamDelta(msg.seq, msg.scope, msg.mode, msg.prefix, msg.ch)
			}
		}
		return m, nil

	case nextStepChipMsg:
		if !m.autocompleteEnabled || !m.intelCfg.NextStepChipEnabled() || msg.seq != m.nextStepSeq {
			return m, nil
		}
		if m.activeTab == TabStream && !m.streaming && m.composerMode == modeNormal && msg.scope == m.project && m.composer.Value() == "" && msg.chip != "" {
			m.ghostSuffix = msg.chip
		}
		return m, nil

	case cmdRiskDebounceMsg:
		if msg.seq != m.cmdRiskSeq || m.composerMode != modeCommand || strings.TrimSpace(m.composer.Value()) != msg.cmd {
			return m, nil
		}
		return m, m.cmdRefineCommandRisk(msg.seq, msg.cmd)

	case cmdRiskResultMsg:
		if msg.seq != m.cmdRiskSeq || m.composerMode != modeCommand || strings.TrimSpace(m.composer.Value()) != msg.cmd {
			return m, nil
		}
		r := msg.risk
		m.cmdRiskPreview = &r
		return m, nil

	case approvalRiskMsg:
		if m.pendingApproval != nil && m.pendingApproval.Kind == "exec" && strings.TrimSpace(m.pendingApproval.Command) == msg.command {
			r := msg.risk
			m.approvalRisk = &r
			m.resizeLayout()
		}
		return m, nil

	case cmdTriageMsg:
		if msg.itemIdx >= 0 && msg.itemIdx < len(m.items) && m.items[msg.itemIdx].Role == "local_cmd" && msg.summary != "" {
			m.items[msg.itemIdx].TriageSummary = msg.summary
			m.refreshViewportContent()
		}
		return m, nil

	case semanticTitleMsg:
		if m.intelCfg.SemanticTabTitleEnabled() && msg.scope == m.project && msg.title != "" {
			m.semanticTitle = msg.title
			m.syncProgramStatus()
		}
		return m, nil

	case attachmentScanDoneMsg:
		m.uploadingFiles = maxInt(0, m.uploadingFiles-msg.processed)
		if msg.ocrText != "" {
			m.appendOCRContext(msg.ocrText)
		}
		if len(msg.uploaded) > 0 {
			m.pendingAttachments = append(m.pendingAttachments, msg.uploaded...)
			m.attachArtifactsToInlineTokens(msg.uploaded)
		}
		if msg.flagged != nil {
			m.removeUploadingInlineTokens(msg.flagged.Filename)
			m.clearUploadState()
			m.pendingSecret = msg.flagged
			m.notice = fmt.Sprintf("possible secret in %s", msg.flagged.Filename)
			m.haptics.TriggerAlert()
			m.resizeLayout()
			m.syncProgramStatus()
			return m, nil
		}
		if msg.err != nil {
			m.removeUploadingInlineTokens("")
			m.clearUploadState()
			if errors.Is(msg.err, context.Canceled) {
				m.resizeLayout()
				m.syncProgramStatus()
				return m, nil
			}
			clean := FormatUserErrorSummary(msg.err)
			m.notice = "upload error: " + clean
			m.lastOutcome = ProgramStateError
			m.lastOutcomeMsg = FirstLine(clean)
			m.resizeLayout()
			m.syncProgramStatus()
			return m, nil
		}
		m.clearUploadState()
		m.resizeLayout()
		if len(msg.uploaded) == 1 {
			m.notice = fmt.Sprintf("attached %s (%s)", msg.uploaded[0].Filename, FormatBytes(msg.uploaded[0].SizeBytes))
		} else if len(msg.uploaded) > 1 {
			m.notice = fmt.Sprintf("attached %d files", len(msg.uploaded))
		}
		m.syncProgramStatus()
		if m.uploadingFiles == 0 && m.pendingSubmit {
			m.pendingSubmit = false
			if text := strings.TrimSpace(m.composer.Value()); text != "" {
				m.clearGhost()
				m.slashIdx = 0
				m.composer.Reset()
				m.syncComposerHeight()
				m.history = append(m.history, text)
				m.historyIdx = -1
				return m.submitComposerText(text)
			}
		}
		return m, nil

	case ghostResultMsg:
		if msg.suffix != "" {
			m.ghostCache.Put(ghostCacheKey(msg.scope, msg.mode, msg.prefix), msg.suffix, time.Now())
		}
		if !m.autocompleteEnabled || msg.seq != m.ghostSeq || m.activeTab != TabStream || m.streaming {
			return m, nil
		}
		if msg.scope == m.project && msg.mode == m.composerMode && m.composer.Value() == msg.prefix && composerCursorAtEnd(m.composer) {
			m.ghostSuffix = msg.suffix
		}
		return m, nil

	case ghostPrefetchMsg:
		key := ghostCacheKey(msg.scope, msg.mode, msg.target)
		if m.ghostPrefetchKey == key {
			m.ghostPrefetchKey = ""
			m.ghostPrefetchCancel = nil
		}
		if msg.suffix == "" {
			return m, nil
		}
		m.ghostCache.Put(key, msg.suffix, time.Now())
		if !m.autocompleteEnabled || m.activeTab != TabStream || m.streaming {
			return m, nil
		}
		if msg.scope == m.project && msg.mode == m.composerMode && composerCursorAtEnd(m.composer) {
			if m.composer.Value()+m.ghostSuffix == msg.target {
				m.ghostSuffix += msg.suffix
			}
		}
		return m, nil

	case undoDoneMsg:
		trailingErr := len(m.items) > 0 && m.items[len(m.items)-1].Role == "error"
		if msg.err != nil && !(msg.retry && trailingErr) {
			m.notice = "undo failed: " + FormatUserErrorSummary(msg.err)
			return m, nil
		}
		m.popLastTurnLocally()
		m.clearGhost()
		m.refreshViewportContent()
		if msg.retry && strings.TrimSpace(msg.prompt) != "" {
			m.notice = "retrying last turn"
			return m.submitComposerText(msg.prompt)
		}
		if strings.TrimSpace(msg.prompt) != "" {
			m.composer.SetValue(msg.prompt)
			m.composer.CursorEnd()
			m.syncComposerHeight()
		}
		m.notice = "undid last turn"
		return m, nil

	case statusMsg:
		var cmds []tea.Cmd
		if msg.err != nil {
			clean := FormatUserErrorSummary(msg.err)
			m.notice = "offline: " + clean
			m.lastOutcome = ProgramStateError
			m.lastOutcomeMsg = FirstLine("offline: " + clean)
		} else {
			wasRunning := m.hadActiveRun
			m.status = msg.status
			m.notice = ""
			m.refreshPaletteItems()
			if msg.status != nil && len(msg.status.RecentRuns) > 0 {
				m.mergeWorkerRuns(msg.status.RecentRuns)
			}
			if msg.status != nil && msg.status.ActiveRuns > 0 {
				m.hadActiveRun = true
				m.lastOutcome = ""
				m.lastOutcomeMsg = ""
				cmds = append(cmds, m.scheduleWorkerPoll())
				if tc := m.ensureAnimTick(); tc != nil {
					cmds = append(cmds, tc)
				}
			} else if wasRunning && msg.status != nil && msg.status.ActiveRuns == 0 {
				m.hadActiveRun = false
				m.lastOutcome = ProgramStateDone
				m.lastOutcomeMsg = "worker run finished"
				if len(msg.status.RecentRuns) > 0 {
					r := msg.status.RecentRuns[0]
					if r.Status == "failed" || r.Status == "timed_out" {
						m.lastOutcome = ProgramStateError
						m.lastOutcomeMsg = FirstLine(r.ProjectID + " run " + r.Status)
					} else {
						m.lastOutcomeMsg = FirstLine(r.ProjectID + " run succeeded")
					}
				}
			}
		}
		m.syncProgramStatus()
		return m, batchNonNil(cmds...)

	case eventsMsg:
		if msg.err == nil && !m.streaming {
			m.items = mapEventsToChatItems(msg.events)
			m.expandedTools = nil
			m.expandedLiveTools = nil
			m.expandedThinking = nil
			m.expandedMemories = nil
			if len(m.history) == 0 {
				for _, it := range m.items {
					if it.Role == "user" && strings.TrimSpace(it.Text) != "" {
						m.history = append(m.history, it.Text)
					}
				}
			}
			if len(m.items) > 0 {
				last := m.items[len(m.items)-1]
				if last.TokensPerSec > 0 {
					m.lastTokSec = last.TokensPerSec
					m.lastTTFTMs = last.TTFTMs
				}
			}
			m.refreshViewportContent()
			if m.emptyCanvasVisible() {
				return m, m.ensureAnimTick()
			}
		}
		return m, nil

	case inboxMsg:
		m.bgFetching = maxInt(0, m.bgFetching-1)
		if msg.err == nil {
			m.inbox.Cards = msg.cards
			m.syncProgramStatus()
			if len(msg.cards) > 0 && msg.cards[0].Card != nil && msg.cards[0].Card.ArtifactID != "" {
				aid := msg.cards[0].Card.ArtifactID
				if _, seen := m.inbox.PreviewBundles[aid]; !seen {
					return m, m.cmdFetchArtifact(aid, false)
				}
			}
		}
		return m, nil

	case artifactMsg:
		if msg.err != nil {
			m.inbox.StatusNote = "artifact error: " + FormatUserErrorSummary(msg.err)
			return m, nil
		}
		if m.inbox.PreviewBundles == nil {
			m.inbox.PreviewBundles = make(map[string]*ArtifactBundle)
		}
		m.inbox.PreviewBundles[msg.id] = msg.bundle
		if msg.inspect {
			m.inbox.Inspecting = msg.bundle
			m.inbox.InspectArtifact = msg.id
			m.inbox.InspectTab = 0
			m.inbox.InspectScroll = 0
		}
		return m, nil

	case projectsMsg:
		m.bgFetching = maxInt(0, m.bgFetching-1)
		if msg.err == nil {
			m.projects.Projects = msg.projects
			m.projects.Claims = msg.claims
			m.refreshPaletteItems()
			if len(msg.projects) > 0 {
				idx := minInt(m.projects.Cursor, len(msg.projects)-1)
				return m, m.trackBgFetch(m.cmdFetchProjectDetail(msg.projects[idx].ID))
			}
		}
		return m, nil

	case projectDetailMsg:
		m.bgFetching = maxInt(0, m.bgFetching-1)
		if msg.err == nil {
			m.projects.Detail = msg.detail
			m.projects.StepRail = msg.stepRail
			if msg.detail != nil && len(msg.detail.Runs) > 0 && m.projects.SelectedRunID == "" {
				m.projects.SelectedRunID = msg.detail.Runs[0].ID
			}
		}
		return m, nil

	case runStepsMsg:
		m.bgFetching = maxInt(0, m.bgFetching-1)
		if msg.err != nil {
			m.projects.StatusNote = "steps error: " + FormatUserErrorSummary(msg.err)
		} else {
			m.projects.SelectedRunID = msg.runID
			m.projects.StepRail = msg.steps
			m.projects.StatusNote = ""
		}
		return m, nil

	case systemDumpMsg:
		m.bgFetching = maxInt(0, m.bgFetching-1)
		if msg.err != nil {
			summary, detail, retryable := FormatUserError(msg.err)
			m.items = append(m.items, ChatItem{Role: "error", Text: summary, ErrDetail: detail, ErrRetryable: retryable})
		} else if msg.text != "" {
			m.items = append(m.items, ChatItem{Role: "system", Text: msg.text})
		}
		m.refreshViewportContent()
		return m, nil

	case localRefsUploadedMsg:
		m.uploadingFiles = maxInt(0, m.uploadingFiles-msg.uploadCount)
		if m.uploadedFileCache == nil {
			m.uploadedFileCache = make(map[string]brain.Artifact)
		}
		for k, v := range msg.cacheAdds {
			m.uploadedFileCache[k] = v
		}
		if msg.err != nil {
			m.notice = "upload warning: " + FormatUserErrorSummary(msg.err)
		}
		return m.launchStreamTurn(msg.prompt, msg.projectID, msg.modelName, msg.fork, msg.attached, msg.attachIDs, msg.ctxFiles)

	case quotasRefreshedMsg:
		m.refreshingQ = false
		if msg.err != nil {
			m.notice = "quota refresh failed: " + FormatUserErrorSummary(msg.err)
		} else if m.status != nil {
			m.status.Quotas = msg.quotas
			m.notice = "quotas refreshed"
		}
		return m, m.cmdFetchStatus()

	case compareDoneMsg:
		m.streaming = false
		if msg.err != nil {
			summary, detail, retryable := FormatUserError(msg.err)
			m.items = append(m.items, ChatItem{Role: "error", Text: summary, ErrDetail: detail, ErrRetryable: retryable})
			m.lastOutcome = ProgramStateError
			m.lastOutcomeMsg = FirstLine(summary)
		} else if msg.res != nil {
			m.items = append(m.items, ChatItem{Role: "compare", Compare: msg.res})
			m.lastOutcome = ProgramStateDone
			m.lastOutcomeMsg = "model compare complete"
		}
		m.syncProgramStatus()
		m.refreshViewportContent()
		return m, m.cmdFetchStatus()

	case actionNoteMsg:
		if msg.err != nil {
			clean := FormatUserErrorSummary(msg.err)
			m.notice = "error: " + clean
			m.lastOutcome = ProgramStateError
			m.lastOutcomeMsg = FirstLine(clean)
		} else {
			m.notice = msg.note
			if m.lastOutcome == ProgramStateError {
				m.lastOutcome = ""
				m.lastOutcomeMsg = ""
			}
		}
		m.syncProgramStatus()
		return m, tea.Batch(m.cmdFetchStatus(), m.cmdFetchInbox(), m.cmdFetchProjects())

	case filesUploadedMsg:
		m.clearUploadState()
		if msg.err != nil {
			m.removeUploadingInlineTokens("")
			clean := FormatUserErrorSummary(msg.err)
			m.notice = "upload error: " + clean
			m.lastOutcome = ProgramStateError
			m.lastOutcomeMsg = FirstLine(clean)
			m.syncProgramStatus()
			return m, nil
		}
		m.pendingAttachments = append(m.pendingAttachments, msg.artifacts...)
		m.attachArtifactsToInlineTokens(msg.artifacts)
		m.resizeLayout()
		if len(msg.artifacts) == 1 {
			m.notice = fmt.Sprintf("attached %s (%s)", msg.artifacts[0].Filename, FormatBytes(msg.artifacts[0].SizeBytes))
		} else {
			m.notice = fmt.Sprintf("attached %d files", len(msg.artifacts))
		}
		m.syncProgramStatus()
		if m.uploadingFiles == 0 && m.pendingSubmit {
			m.pendingSubmit = false
			if text := strings.TrimSpace(m.composer.Value()); text != "" {
				m.clearGhost()
				m.slashIdx = 0
				m.composer.Reset()
				m.syncComposerHeight()
				m.history = append(m.history, text)
				m.historyIdx = -1
				return m.submitComposerText(text)
			}
		}
		return m, nil

	case streamChunkMsg:
		return m.handleStreamChunk(msg)

	case peekChunkMsg:
		return m.handlePeekChunk(msg)

	case peekActionMsg:
		if msg.err != nil {
			m.notice = "error: " + FormatUserErrorSummary(msg.err)
		} else {
			m.notice = msg.note
		}
		return m, nil

	case tea.MouseMsg:
		m.lastInputAt = m.now()
		if m.bootSplashActive {
			if msg.Action == tea.MouseActionPress {
				m.bootSplashActive = false
				m.refreshViewportContent()
			}
			return m, nil
		}
		if m.sanctuaryActive {
			if msg.Action == tea.MouseActionPress {
				m.sanctuaryActive = false
				m.refreshViewportContent()
				return m, m.scheduleSanctuaryIdleCheck()
			}
			return m, nil
		}
		return m.handleMouseMsg(msg)

	case tea.KeyMsg:
		m.lastInputAt = m.now()
		if m.bootSplashActive {
			m.bootSplashActive = false
			m.refreshViewportContent()
			k := msg.String()
			if k == "esc" || k == "enter" || k == " " || k == "space" {
				return m, nil
			}
		}
		if m.sanctuaryActive {
			if len(msg.Runes) > 0 && (isLeakedMouseSequence(msg.Runes) || isStrayTerminalReply(string(msg.Runes))) {
				return m, nil
			}
			// Consume wake key cleanly so nothing gets typed accidentally into composer.
			m.sanctuaryActive = false
			m.refreshViewportContent()
			return m, m.scheduleSanctuaryIdleCheck()
		}
		return m.handleKeyMsg(msg)
	}

	if m.activeTab == TabStream && !m.palette.Open && !m.usageOpen && !m.workers.Open && !m.bootSplashActive && !m.sanctuaryActive {
		var cmd tea.Cmd
		m.composer, cmd = m.composer.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m *Model) activeStreamingAssistantItem() *ChatItem {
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
			it.ToolTraces[i].Output = "done"
			if i < len(it.ToolStarts) && !it.ToolStarts[i].IsZero() {
				dur := now.Sub(it.ToolStarts[i]).Milliseconds()
				if dur <= 0 {
					dur = 1
				}
				it.ToolTraces[i].DurationMs = dur
			} else {
				it.ToolTraces[i].DurationMs = 1
			}
		}
	}
}

func (m Model) handleStreamChunk(msg streamChunkMsg) (tea.Model, tea.Cmd) {
	ch := msg.chunk
	if ch.Event == "" && ch.Err == nil && ch.Final == nil {
		// Channel closed cleanly.
		m.streaming = false
		m.streamCancel = nil
		m.streamStatusPhase = ""
		m.streamStatusMessage = ""
		if cur := m.activeStreamingAssistantItem(); cur != nil {
			cur.Streaming = false
			finalizePendingToolTraces(cur)
		} else if len(m.items) > 0 {
			m.items[len(m.items)-1].Streaming = false
			finalizePendingToolTraces(&m.items[len(m.items)-1])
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

	switch ch.Event {
	case "start":
		if ch.WorkRole != "" {
			cur.WorkRole = ch.WorkRole
		}
		if ch.Model != "" {
			cur.Model = ch.Model
		}
		if ch.RouteReason != "" {
			cur.RouteReason = ch.RouteReason
		}
		if ch.QuotaWarning != "" {
			cur.QuotaWarning = ch.QuotaWarning
		}
		if ch.Engine != "" {
			cur.Engine = ch.Engine
		}
		if len(ch.RecalledClaims) > 0 {
			cur.RecalledClaims = ch.RecalledClaims
		}
	case "status":
		m.streamStatusPhase = ch.StatusPhase
		m.streamStatusMessage = ch.StatusMessage
		if ch.Model != "" {
			cur.Model = ch.Model
		}
	case "thought":
		m.streamStatusPhase = ""
		m.streamStatusMessage = ""
		if ch.Text != "" {
			if cur.StartedAt.IsZero() {
				cur.StartedAt = time.Now()
			}
			cur.Thinking += ch.Text
		}
	case "delta":
		m.streamStatusPhase = ""
		m.streamStatusMessage = ""
		if cur.Thinking != "" && cur.ThinkDurationMs == 0 && !cur.StartedAt.IsZero() {
			dur := time.Since(cur.StartedAt).Milliseconds()
			if dur <= 0 {
				dur = 1
			}
			cur.ThinkDurationMs = dur
		}
		cur.Text += ch.Text
		if ch.TTFTMs > 0 {
			m.streamTTFTMs = ch.TTFTMs
		}
		if ch.TokPerSec > 0 {
			m.streamTokSec = ch.TokPerSec
		}
		if ch.ApproxTokens > 0 {
			m.streamApproxTk = ch.ApproxTokens
		}
	case "tool_start":
		if isInternalHousekeepingTool(ch.ToolName) {
			break
		}
		m.streamStatusPhase = ""
		m.streamStatusMessage = ""
		if cur.Thinking != "" && cur.ThinkDurationMs == 0 && !cur.StartedAt.IsZero() {
			dur := time.Since(cur.StartedAt).Milliseconds()
			if dur <= 0 {
				dur = 1
			}
			cur.ThinkDurationMs = dur
		}
		tcID := strings.TrimSpace(ch.ToolCallID)
		updatedIdx := -1
		if tcID != "" {
			for i := len(cur.ToolTraces) - 1; i >= 0; i-- {
				if cur.ToolTraces[i].ToolCallID == tcID {
					updatedIdx = i
					break
				}
			}
		}
		if updatedIdx >= 0 {
			if strings.TrimSpace(ch.ToolName) != "" {
				cur.ToolTraces[updatedIdx].Name = ch.ToolName
			}
			if strings.TrimSpace(ch.ToolArgs) != "" {
				cur.ToolTraces[updatedIdx].Arguments = json.RawMessage(ch.ToolArgs)
			}
		} else {
			cur.ToolTraces = append(cur.ToolTraces, engine.ToolTrace{
				ToolCallID: tcID,
				Name:       ch.ToolName,
				Arguments:  json.RawMessage(ch.ToolArgs),
			})
			cur.ToolStarts = append(cur.ToolStarts, time.Now())
		}
	case "tool_result":
		if isInternalHousekeepingTool(ch.ToolName) {
			break
		}
		tcID := strings.TrimSpace(ch.ToolCallID)
		matchIdx := -1
		if tcID != "" {
			for i := len(cur.ToolTraces) - 1; i >= 0; i-- {
				if cur.ToolTraces[i].ToolCallID == tcID {
					matchIdx = i
					break
				}
			}
		}
		if matchIdx < 0 {
			cleanIn := strings.ToLower(cleanToolDisplayName(ch.ToolName))
			for i := len(cur.ToolTraces) - 1; i >= 0; i-- {
				if cur.ToolTraces[i].Output == "" && (cur.ToolTraces[i].Name == ch.ToolName || strings.ToLower(cleanToolDisplayName(cur.ToolTraces[i].Name)) == cleanIn) {
					matchIdx = i
					break
				}
			}
		}
		if matchIdx < 0 && tcID == "" {
			// Fallback: close the oldest still-running tool row when provider omitted ToolCallID/Name on result.
			for i := 0; i < len(cur.ToolTraces); i++ {
				if cur.ToolTraces[i].Output == "" && cur.ToolTraces[i].DurationMs == 0 {
					matchIdx = i
					break
				}
			}
		}
		if matchIdx >= 0 {
			out := strings.TrimSpace(ch.ToolResult)
			if out == "" {
				out = "done"
			}
			cur.ToolTraces[matchIdx].Output = out
			if matchIdx < len(cur.ToolStarts) && !cur.ToolStarts[matchIdx].IsZero() {
				dur := time.Since(cur.ToolStarts[matchIdx]).Milliseconds()
				if dur <= 0 {
					dur = 1
				}
				cur.ToolTraces[matchIdx].DurationMs = dur
			}
		}
	case "done":
		m.streaming = false
		m.streamCancel = nil
		m.streamStatusPhase = ""
		m.streamStatusMessage = ""
		cur.Streaming = false
		if ch.Final != nil {
			if ch.Final.Text != "" {
				cur.Text = ch.Final.Text
			}
			if ch.Final.Thinking != "" {
				cur.Thinking = ch.Final.Thinking
			}
			if len(ch.Final.RecalledClaims) > 0 {
				cur.RecalledClaims = ch.Final.RecalledClaims
			}
			if cur.Thinking != "" && cur.ThinkDurationMs == 0 {
				if ch.Final.TTFTMs > 0 {
					cur.ThinkDurationMs = ch.Final.TTFTMs
				} else if !cur.StartedAt.IsZero() {
					if dur := time.Since(cur.StartedAt).Milliseconds(); dur > 0 {
						cur.ThinkDurationMs = dur
					}
				} else if ch.Final.DurationMs > 0 {
					cur.ThinkDurationMs = ch.Final.DurationMs
				}
			}
			cur.WorkRole = ch.Final.Role
			cur.Model = ch.Final.Model
			cur.RouteReason = ch.Final.RouteReason
			cur.QuotaWarning = ch.Final.QuotaWarning
			cur.Engine = ch.Final.Engine
			cur.InputTokens = ch.Final.InputTokens
			cur.CachedTokens = ch.Final.CachedTokens
			cur.OutputTokens = ch.Final.OutputTokens
			cur.CostUSD = ch.Final.CostUSD
			cur.TTFTMs = ch.Final.TTFTMs
			cur.DurationMs = ch.Final.DurationMs
			cur.TokensPerSec = ch.Final.TokensPerSec
			if len(ch.Final.ToolTraces) > 0 {
				cur.ToolTraces = filterVisibleToolTraces(ch.Final.ToolTraces)
			}
			finalizePendingToolTraces(cur)
			if cur.TokensPerSec > 0 {
				m.lastTokSec = cur.TokensPerSec
				m.lastTTFTMs = cur.TTFTMs
			}
		}
		m.lastOutcome = ProgramStateDone
		m.lastOutcomeMsg = FirstLine(cur.Text)
		if m.lastOutcomeMsg == "" && cur.Model != "" {
			m.lastOutcomeMsg = "replied via " + shortName(cur.Model)
		}
		m.syncProgramStatus()
		m.refreshViewportContent()
		var postCmds []tea.Cmd
		postCmds = append(postCmds, m.cmdFetchStatus())
		if len(cur.ToolTraces) > 0 {
			postCmds = append(postCmds, m.cmdFetchWorkerRuns())
		}
		if postCmd := m.cmdPostTurnIntelligence(m.lastUserPrompt(), cur.Text); postCmd != nil {
			postCmds = append(postCmds, postCmd)
		}
		return m, batchNonNil(postCmds...)
	case "error":
		m.streaming = false
		m.streamCancel = nil
		m.streamStatusPhase = ""
		m.streamStatusMessage = ""
		cur.Streaming = false
		// Drop empty assistant placeholder before appending the error callout so the transcript stays clean.
		if len(m.items) > 0 {
			last := m.items[len(m.items)-1]
			if last.Role == "assistant" && strings.TrimSpace(last.Text) == "" && strings.TrimSpace(last.Thinking) == "" && len(last.ToolTraces) == 0 {
				m.items = m.items[:len(m.items)-1]
			}
		}
		if ch.Err != nil {
			summary := strings.TrimSpace(ch.Err.Error())
			code := ch.ErrCode
			detail := ch.ErrDetail
			retryable := ch.ErrRetryable
			if code == "" {
				ee := engine.ClassifyError(ch.Err, 0)
				summary = ee.Summary
				code = ee.Code
				if detail == "" {
					detail = ee.Detail
				}
				retryable = retryable || ee.Retryable
			}
			m.items = append(m.items, ChatItem{
				Role:         "error",
				Text:         summary,
				ErrCode:      code,
				ErrDetail:    detail,
				ErrRetryable: retryable,
			})
			m.lastOutcome = ProgramStateError
			m.lastOutcomeMsg = FirstLine(summary)
		}
		m.syncProgramStatus()
		m.refreshViewportContent()
		return m, m.cmdFetchStatus()
	}

	m.syncProgramStatus()
	m.refreshViewportContent()
	if msg.ch != nil {
		return m, readNextStreamChunk(msg.ch)
	}
	return m, nil
}

func (m Model) handleKeyMsg(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// 1. Multi-rune leaked SGR mouse bursts (e.g. "[<65;43;42M", "[<65;43;42M[<65;43;42M", "[<").
	if len(msg.Runes) > 0 && isLeakedMouseSequence(msg.Runes) {
		m.sgrState = 0
		return m, nil
	}

	// 2. Stateful single-rune SGR mouse-leak filter: Bubble Tea can split leaked SGR sequences
	//    into single-rune KeyRunes ('[', '<', '6', '4', ';', ..., 'M'/'m') when ESC drops under rapid trackpad inertia.
	textInputActive := (m.activeTab == TabStream && !m.usageOpen && !m.shortcutsOpen) || m.palette.Open || m.peek.Open
	if textInputActive && !msg.Paste {
		if m.sgrState == 2 {
			if msg.Type == tea.KeyRunes && len(msg.Runes) == 1 && time.Since(m.sgrStartedAt) < 120*time.Millisecond {
				r := msg.Runes[0]
				if (r >= '0' && r <= '9') || r == ';' {
					return m, nil
				}
				if r == 'M' || r == 'm' {
					m.sgrState = 0
					return m, nil
				}
			}
			m.sgrState = 0
		}
		if m.sgrState == 1 {
			if msg.Type == tea.KeyRunes && len(msg.Runes) > 0 && msg.Runes[0] == '<' && time.Since(m.sgrStartedAt) < 35*time.Millisecond {
				// Confirmed split SGR mouse leak: discard buffered '[' and swallow until 'M'/'m'.
				s := string(msg.Runes)
				if strings.HasSuffix(s, "M") || strings.HasSuffix(s, "m") {
					m.sgrState = 0
				} else {
					m.sgrState = 2
				}
				return m, nil
			}
			// Not a leaked SGR sequence: flush buffered '[' immediately before handling current key.
			m.sgrState = 0
			flushedModel, cmd1 := m.handleKeyMsgCore(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'['}})
			nextM, ok := flushedModel.(Model)
			if !ok {
				return flushedModel, cmd1
			}
			finalModel, cmd2 := nextM.handleKeyMsgCore(msg)
			if cmd1 != nil && cmd2 != nil {
				return finalModel, tea.Batch(cmd1, cmd2)
			}
			if cmd2 != nil {
				return finalModel, cmd2
			}
			return finalModel, cmd1
		}
		if msg.Type == tea.KeyRunes && len(msg.Runes) == 1 && msg.Runes[0] == '[' {
			m.sgrState = 1
			m.sgrStartedAt = time.Now()
			m.sgrSeq++
			seq := m.sgrSeq
			return m, tea.Tick(25*time.Millisecond, func(time.Time) tea.Msg {
				return sgrFlushMsg{seq: seq}
			})
		}
	}

	return m.handleKeyMsgCore(msg)
}

func (m Model) handleKeyMsgCore(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(msg.Runes) > 0 && isLeakedMouseSequence(msg.Runes) {
		return m, nil
	}
	key := msg.String()

	// Smart 3-tier Ctrl+C exit guard:
	// 1. Active stream -> abort stream without exiting.
	// 2. Non-empty composer draft -> clear draft and arm 2s confirmation.
	// 3. Empty composer -> first press arms 2s confirmation; second press within 2s quits.
	if key == "ctrl+c" {
		if m.localCmdRunning && m.localCmdCancel != nil {
			m.localCmdCancel()
			m.localCmdRunning = false
			m.localCmdCancel = nil
			m.notice = "local command cancelled"
			m.refreshViewportContent()
			return m, nil
		}
		if m.streaming && m.streamCancel != nil {
			m.streamCancel()
			m.streaming = false
			m.streamCancel = nil
			if len(m.items) > 0 {
				m.items[len(m.items)-1].Streaming = false
			}
			m.exitArmed = false
			m.exitHint = ""
			m.notice = "stream cancelled"
			m.refreshViewportContent()
			return m, nil
		}
		if m.activeTab == TabStream && strings.TrimSpace(m.composer.Value()) != "" {
			m.composer.Reset()
			m.clearGhost()
			m.exitArmed = true
			m.exitSeq++
			m.exitHint = "Cleared input. Press Ctrl+C again to exit"
			return m, resetCtrlCAfter2s(m.exitSeq)
		}
		if m.exitArmed {
			return m, tea.Quit
		}
		m.exitArmed = true
		m.exitSeq++
		m.exitHint = "Press Ctrl+C again to exit Pantheon"
		return m, resetCtrlCAfter2s(m.exitSeq)
	}
	// Any other key clears an armed exit confirmation.
	if m.exitArmed {
		m.exitArmed = false
		m.exitHint = ""
	}

	kb := m.keys.Merge()

	// Pending local bridge approval bar intercepts y/Enter (approve) and n/Esc (deny) immediately.
	if m.pendingApproval != nil {
		switch key {
		case "y", "Y", "enter":
			ap := m.pendingApproval
			m.pendingApproval = nil
			m.approvalRisk = nil
			m.resizeLayout()
			select {
			case ap.Decision <- true:
			default:
			}
			m.notice = "approved local action"
			return m, nil
		case "n", "N", "esc":
			ap := m.pendingApproval
			m.pendingApproval = nil
			m.approvalRisk = nil
			m.resizeLayout()
			select {
			case ap.Decision <- false:
			default:
			}
			m.notice = "denied local action"
			return m, nil
		}
	}

	// Pending attachment secret-guard bar intercepts y (attach anyway) and n/Esc (drop) before upload.
	if m.pendingSecret != nil {
		switch key {
		case "y", "Y":
			p := m.pendingSecret
			m.pendingSecret = nil
			if p.OCRText != "" {
				m.appendOCRContext(p.OCRText)
			}
			m.uploadingFiles += 1 + len(p.Remaining)
			m.uploadingNames = append(m.uploadingNames, p.Filename)
			for _, rem := range p.Remaining {
				m.uploadingNames = append(m.uploadingNames, filepath.Base(rem))
			}
			if m.uploadStart.IsZero() {
				m.uploadStart = time.Now()
			}
			m.notice = "attaching " + p.Filename
			m.resizeLayout()
			var cmds []tea.Cmd
			cmds = append(cmds, m.cmdUploadFiles([]string{p.Path}))
			if tc := m.ensureAnimTick(); tc != nil {
				cmds = append(cmds, tc)
			}
			if len(p.Remaining) > 0 {
				uploadCtx, cancel := context.WithCancel(context.Background())
				m.uploadCancel = cancel
				cmds = append(cmds, m.cmdScanAndUploadFilesCtx(uploadCtx, p.Remaining))
			}
			return m, tea.Batch(cmds...)
		case "n", "N", "esc":
			p := m.pendingSecret
			m.pendingSecret = nil
			m.notice = "dropped " + p.Filename
			m.resizeLayout()
			if len(p.Remaining) > 0 {
				return m, m.startFileUpload(p.Remaining)
			}
			return m, nil
		}
	}

	// Global Command & Model Picker (default Ctrl+K, remappable via [keybindings].palette).
	if config.MatchesKey(key, kb.Palette) {
		m.usageOpen = false
		m.shortcutsOpen = false
		m.workers.Open = false
		m.palette.Open = !m.palette.Open
		if m.palette.Open {
			m.palette.Query = ""
			m.palette.Cursor = 0
			m.refreshPaletteItems()
		}
		return m, nil
	}

	// Global Quota & Usage overlay (default Ctrl+U, remappable via [keybindings].usage).
	if config.MatchesKey(key, kb.Usage) {
		m.palette.Open = false
		m.shortcutsOpen = false
		m.workers.Open = false
		m.usageOpen = !m.usageOpen
		return m, nil
	}

	// Global Shortcuts overlay (default Ctrl+/, matching ctrl+/, ctrl+_, and 0x1f; remappable via [keybindings].help).
	if config.MatchesKey(key, kb.Shortcuts) {
		m.palette.Open = false
		m.usageOpen = false
		m.workers.Open = false
		m.shortcutsOpen = !m.shortcutsOpen
		return m, nil
	}

	// Global toggle tool block details (default Ctrl+O, remappable via [keybindings].toggle_tools).
	if config.MatchesKey(key, kb.ToggleOut) {
		m.toggleAllToolsExpanded()
		m.refreshViewportContent()
		return m, nil
	}

	// Global Ephemeral Side-Peek '?' toggle (default Alt+F, remappable via [keybindings].fork_mode).
	if config.MatchesKey(key, kb.ForkMode) {
		m.palette.Open = false
		m.usageOpen = false
		m.shortcutsOpen = false
		if m.peek.Open {
			m.peek.Reset()
		} else {
			m.peek.Open = true
			m.peek.Input = ""
		}
		return m, nil
	}

	// Global remote-native OSC 52 copy of latest reply (default Alt+Y, remappable via [keybindings].copy_reply).
	if config.MatchesKey(key, kb.CopyReply) {
		return m.copyLatestReply()
	}

	// Overlays intercept keys first.
	if m.workers.Open {
		return m.handleWorkersKey(msg)
	}
	if m.peek.Open {
		return m.handlePeekKey(msg)
	}
	if m.palette.Open {
		return m.handlePaletteKey(msg)
	}
	if m.shortcutsOpen {
		w, h := m.width, m.height
		if w <= 0 {
			w = 80
		}
		if h <= 0 {
			h = 24
		}
		_, maxS := RenderShortcutsBox(m.theme, m.keys, m.configPath, w, h, m.shortcutsScroll)
		prev := m.shortcutsScroll
		dir := 0
		switch key {
		case "esc", "q":
			m.shortcutsOpen = false
			return m, nil
		case "up", "k":
			dir = -1
			m.shortcutsScroll = maxInt(0, m.shortcutsScroll-1)
		case "down", "j":
			dir = 1
			m.shortcutsScroll = minInt(maxS, m.shortcutsScroll+1)
		case "pgup":
			dir = -1
			m.shortcutsScroll = maxInt(0, m.shortcutsScroll-6)
		case "pgdown":
			dir = 1
			m.shortcutsScroll = minInt(maxS, m.shortcutsScroll+6)
		}
		if m.shortcutsScroll != prev {
			landed := m.shortcutsScroll == 0 || m.shortcutsScroll == maxS
			m.haptics.TriggerOverlayScroll(dir, landed)
		}
		return m, nil
	}
	if m.usageOpen {
		w, h := m.width, m.height
		if w <= 0 {
			w = 80
		}
		if h <= 0 {
			h = 24
		}
		var quotas []usage.PlanQuota
		var ledger []TankUsageLedger
		if m.status != nil {
			quotas = m.status.Quotas
			ledger = m.status.Usage
		}
		_, maxS := RenderUsageBox(m.theme, quotas, ledger, m.refreshingQ, w, h, m.usageScroll)
		prev := m.usageScroll
		dir := 0
		switch key {
		case "esc", "q":
			m.usageOpen = false
			return m, nil
		case "up", "k":
			dir = -1
			m.usageScroll = maxInt(0, m.usageScroll-1)
		case "down", "j":
			dir = 1
			m.usageScroll = minInt(maxS, m.usageScroll+1)
		case "pgup":
			dir = -1
			m.usageScroll = maxInt(0, m.usageScroll-6)
		case "pgdown":
			dir = 1
			m.usageScroll = minInt(maxS, m.usageScroll+6)
		case "r":
			m.refreshingQ = true
			return m, batchNonNil(m.cmdRefreshQuotas(), m.ensureAnimTick())
		}
		if m.usageScroll != prev {
			landed := m.usageScroll == 0 || m.usageScroll == maxS
			m.haptics.TriggerOverlayScroll(dir, landed)
		}
		return m, nil
	}

	// Esc cancels active stream, cancels active upload, or closes artifact inspector (never quits app immediately).
	if key == "esc" {
		if m.streaming && m.streamCancel != nil {
			m.streamCancel()
			m.streaming = false
			m.streamCancel = nil
			if len(m.items) > 0 {
				m.items[len(m.items)-1].Streaming = false
			}
			m.notice = "stream cancelled"
			m.refreshViewportContent()
			return m, nil
		}
		if m.uploadingFiles > 0 {
			if m.uploadCancel != nil {
				m.uploadCancel()
			}
			m.pendingSubmit = false
			m.removeUploadingInlineTokens("")
			m.clearUploadState()
			m.notice = "upload cancelled"
			m.resizeLayout()
			m.syncProgramStatus()
			return m, nil
		}
		if m.activeTab == TabInbox && m.inbox.Inspecting != nil {
			m.inbox.Inspecting = nil
			return m, nil
		}
		if m.activeTab == TabStream && m.composerMode != modeNormal {
			m.setComposerMode(modeNormal)
			return m, nil
		}
		if m.activeTab == TabStream {
			if _, _, q, matches := m.activeAtMatches(); len(matches) > 0 {
				m.atDismissedToken = "@" + q
				m.atIdx = 0
				return m, nil
			}
		}
		if m.activeTab == TabStream && m.ghostSuffix != "" {
			m.clearGhost()
			return m, nil
		}
		if m.activeTab == TabStream && m.composer.Value() == "" && len(m.pendingAttachments) > 0 {
			removed := m.pendingAttachments[len(m.pendingAttachments)-1]
			m.pendingAttachments = m.pendingAttachments[:len(m.pendingAttachments)-1]
			m.notice = fmt.Sprintf("removed %s", removed.Filename)
			m.resizeLayout()
			return m, nil
		}
		return m, nil
	}

	// Top-level tab switches (all dynamically bound via [keybindings]).
	switch {
	case config.MatchesKey(key, kb.ViewStream):
		m.activeTab = TabStream
		m.composer.Focus()
		m.syncProgramStatus()
		if m.emptyCanvasVisible() {
			m.refreshViewportContent()
			return m, m.ensureAnimTick()
		}
		return m, nil
	case config.MatchesKey(key, kb.ViewInbox):
		m.activeTab = TabInbox
		m.syncProgramStatus()
		return m, m.trackBgFetch(m.cmdFetchInbox())
	case config.MatchesKey(key, kb.ViewProjects):
		m.activeTab = TabProjects
		m.syncProgramStatus()
		return m, m.trackBgFetch(m.cmdFetchProjects())
	case config.MatchesKey(key, kb.NextTab) && !(m.activeTab == TabStream && kb.NextTab == "tab" && (strings.HasPrefix(strings.TrimSpace(m.composer.Value()), "/") || m.hasActiveAtPicker())):
		m.activeTab = (m.activeTab + 1) % 3
		m.syncProgramStatus()
		if m.activeTab == TabStream {
			m.composer.Focus()
			return m, nil
		} else if m.activeTab == TabInbox {
			return m, m.cmdFetchInbox()
		}
		return m, m.cmdFetchProjects()
	case config.MatchesKey(key, kb.PrevTab):
		m.activeTab = (m.activeTab + 2) % 3
		m.syncProgramStatus()
		if m.activeTab == TabStream {
			m.composer.Focus()
			return m, nil
		} else if m.activeTab == TabInbox {
			return m, m.cmdFetchInbox()
		}
		return m, m.cmdFetchProjects()
	}

	// Bare ? on non-text views (Inbox and Projects) opens Shortcuts overlay cleanly.
	if key == "?" && (m.activeTab == TabInbox || m.activeTab == TabProjects) && !m.palette.Open && !m.usageOpen && !m.shortcutsOpen {
		m.shortcutsOpen = true
		return m, nil
	}

	switch m.activeTab {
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
	switch msg.Type {
	case tea.KeyEsc:
		m.palette.Open = false
		return m, nil
	case tea.KeyUp:
		prev := m.palette.Cursor
		if m.palette.Cursor > 0 {
			m.palette.Cursor--
		}
		if m.palette.Cursor != prev {
			m.haptics.TriggerOverlayScroll(-1, m.palette.Cursor == 0)
		}
		return m, nil
	case tea.KeyDown:
		filtered := m.palette.Filtered()
		prev := m.palette.Cursor
		if m.palette.Cursor < len(filtered)-1 {
			m.palette.Cursor++
		}
		if m.palette.Cursor != prev {
			m.haptics.TriggerOverlayScroll(1, m.palette.Cursor == len(filtered)-1)
		}
		return m, nil
	case tea.KeyPgUp:
		prev := m.palette.Cursor
		m.palette.Cursor = maxInt(0, m.palette.Cursor-6)
		if m.palette.Cursor != prev {
			m.haptics.TriggerOverlayScroll(-1, m.palette.Cursor == 0)
		}
		return m, nil
	case tea.KeyPgDown:
		filtered := m.palette.Filtered()
		prev := m.palette.Cursor
		if len(filtered) > 0 {
			m.palette.Cursor = minInt(len(filtered)-1, m.palette.Cursor+6)
		}
		if m.palette.Cursor != prev {
			m.haptics.TriggerOverlayScroll(1, m.palette.Cursor == len(filtered)-1)
		}
		return m, nil
	case tea.KeyBackspace:
		if len(m.palette.Query) > 0 {
			m.palette.Query = m.palette.Query[:len(m.palette.Query)-1]
			m.palette.Cursor = 0
		}
		return m, nil
	case tea.KeyEnter:
		return m.executePaletteSelection()
	default:
		if msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace {
			m.palette.Query += msg.String()
			m.palette.Cursor = 0
		}
		return m, nil
	}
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
		if chosen.Payload == "inbox" {
			m.activeTab = TabInbox
			return m, m.cmdFetchInbox()
		} else if chosen.Payload == "projects" {
			m.activeTab = TabProjects
			return m, m.cmdFetchProjects()
		}
		m.activeTab = TabStream
		m.composer.Focus()
		return m, nil
	case "workers":
		return m.openWorkersOverlay("")
	case "sanctuary":
		return m.enterSanctuary()
	case "clear_canvas":
		return m.clearStreamCanvas()
	case "shortcuts":
		m.shortcutsOpen = true
		return m, nil
	case "usage":
		m.usageOpen = true
		return m, nil
	case "refresh_quotas":
		m.refreshingQ = true
		return m, batchNonNil(m.cmdRefreshQuotas(), m.ensureAnimTick())
	case "toggle_tools":
		m.toggleAllToolsExpanded()
		m.refreshViewportContent()
		return m, nil
	case "fork":
		m.peek.Open = true
		m.peek.Input = ""
		return m, nil
	case "leave_project":
		m.project = ""
		m.activeTab = TabStream
		m.composer.Focus()
		m.syncProgramStatus()
		m.refreshPaletteItems()
		m.items = append(m.items, ChatItem{Role: "system", Text: "Returned to global stream."})
		m.refreshViewportContent()
		return m, m.cmdFetchEvents()
	case "mount_project":
		m.project = chosen.Payload
		m.activeTab = TabStream
		m.composer.Focus()
		m.syncProgramStatus()
		m.refreshPaletteItems()
		m.items = append(m.items, ChatItem{Role: "system", Text: "Mounted remote project /in " + m.project})
		m.refreshViewportContent()
		return m, m.cmdFetchEvents()
	case "toggle_autocomplete":
		m.setAutocomplete(!m.autocompleteEnabled)
		return m, nil
	case "select_model":
		return m, m.cmdSelectModel(chosen.Payload)
	}
	return m, nil
}

func (m Model) handleStreamKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Defensive guard: drop leaked SGR mouse fragments and stray terminal OSC/CSI replies so they never pollute composer.
	if len(msg.Runes) > 0 && (isLeakedMouseSequence(msg.Runes) || isStrayTerminalReply(string(msg.Runes))) {
		return m, nil
	}

	// Drag-and-drop / bracketed paste containing local file path(s): scan and auto-upload immediately!
	// For text pastes, normalize CRLF/CR to LF cleanly without triggering prefix modes on multi-line pastes.
	if msg.Paste && len(msg.Runes) > 0 {
		rawPaste := string(msg.Runes)
		if paths := ExtractDroppedFilePaths(rawPaste); len(paths) > 0 {
			return m, m.startFileUpload(paths)
		}
		norm := strings.ReplaceAll(strings.ReplaceAll(rawPaste, "\r\n", "\n"), "\r", "\n")
		if norm != rawPaste {
			msg.Runes = []rune(norm)
		}
	}

	// Modal Composer Prefix Modes: consume leading '?' (Question) or '!' (Local Command) on an empty composer.
	if m.composerMode == modeNormal && m.composer.Value() == "" && !msg.Paste && len(msg.Runes) == 1 {
		switch msg.Runes[0] {
		case '?':
			m.setComposerMode(modeQuestion)
			m.clearGhost()
			return m, nil
		case '!':
			m.setComposerMode(modeCommand)
			m.clearGhost()
			return m, nil
		}
	}

	key := msg.String()
	if key != "backspace" {
		m.armedDeleteAttID = 0
	}
	kb := m.keys.Merge()
	if config.MatchesKey(key, kb.ScrollTop) {
		m.viewport.GotoTop()
		m.autoScroll = m.viewport.AtBottom()
		return m, nil
	}
	if config.MatchesKey(key, kb.ScrollBottom) {
		m.viewport.GotoBottom()
		m.autoScroll = true
		return m, nil
	}
	if config.MatchesKey(key, kb.Undo) {
		return m.triggerUndoOrRetry(false)
	}
	if config.MatchesKey(key, kb.Retry) {
		return m.triggerUndoOrRetry(true)
	}
	switch key {
	case "pgup":
		m.viewport.HalfViewUp()
		m.autoScroll = m.viewport.AtBottom()
		return m, nil
	case "pgdown":
		m.viewport.HalfViewDown()
		m.autoScroll = m.viewport.AtBottom()
		return m, nil
	case "tab":
		if start, end, _, matches := m.activeAtMatches(); len(matches) > 0 {
			m.applyAtSelection(start, end, matches)
			m.haptics.TriggerTabAccept()
			return m, nil
		}
		matches := MatchingSlashCommands(m.composer.Value())
		if len(matches) > 0 {
			sel := clampSlashIdx(m.slashIdx, len(matches))
			m.composer.SetValue(matches[sel].Cmd + " ")
			m.composer.CursorEnd()
			m.slashIdx = 0
			m.clearGhost()
			m.haptics.TriggerTabAccept()
			return m, nil
		}
		if m.composer.Value() == "" && m.ghostSuffix != "" && m.composerMode == modeNormal {
			accepted, rest := nextWordFromSuffix(strings.TrimLeft(m.ghostSuffix, " "))
			if accepted != "" {
				m.composer.SetValue(accepted)
				m.composer.CursorEnd()
				m.syncComposerHeight()
				m.ghostSuffix = rest
				m.haptics.TriggerTabAccept()
				return m, nil
			}
		}
		if m.ghostSuffix != "" && composerCursorAtEnd(m.composer) {
			accepted, rest := nextWordFromSuffix(m.ghostSuffix)
			if accepted != "" {
				m.haptics.TriggerTabAccept()
				nextVal := m.composer.Value() + accepted
				m.composer.SetValue(nextVal)
				m.composer.CursorEnd()
				m.syncComposerHeight()
				m.ghostSuffix = rest
				if rest == "" {
					if cached, ok := m.ghostCache.Get(ghostCacheKey(m.project, m.composerMode, nextVal), time.Now()); ok {
						m.ghostSuffix = cached
						if countGhostWords(cached) <= 2 {
							return m, m.maybePrefetchGhostTail(nextVal + cached)
						}
						return m, nil
					}
					return m, m.scheduleGhostDebounce(nextVal, ghostDebounceChain)
				}
				if countGhostWords(rest) <= 2 {
					return m, m.maybePrefetchGhostTail(nextVal + rest)
				}
				return m, nil
			}
		}
	case "left":
		if len(m.composerAttachments) > 0 && !strings.Contains(m.composer.Value(), "\n") {
			bounds := findInlineTokenRuneBounds(m.composer.Value(), m.composerAttachments)
			cur := m.composer.LineInfo().CharOffset
			for _, sp := range bounds {
				if cur > sp[0] && cur <= sp[1] {
					m.composer.SetCursor(sp[0])
					return m, nil
				}
			}
		}
	case "right":
		if m.composer.Value() == "" && m.ghostSuffix != "" && m.composerMode == modeNormal {
			nextVal := m.ghostSuffix
			m.composer.SetValue(nextVal)
			m.composer.CursorEnd()
			m.syncComposerHeight()
			m.clearGhost()
			return m, nil
		}
		if m.ghostSuffix != "" && composerCursorAtEnd(m.composer) {
			nextVal := m.composer.Value() + m.ghostSuffix
			m.composer.SetValue(nextVal)
			m.composer.CursorEnd()
			m.syncComposerHeight()
			m.clearGhost()
			return m, m.scheduleGhostDebounce(nextVal, ghostDebounceChain)
		}
		if len(m.composerAttachments) > 0 && !strings.Contains(m.composer.Value(), "\n") {
			bounds := findInlineTokenRuneBounds(m.composer.Value(), m.composerAttachments)
			cur := m.composer.LineInfo().CharOffset
			for _, sp := range bounds {
				if cur >= sp[0] && cur < sp[1] {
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
					nextVal := removeInlineToken(m.composer.Value(), att.Token())
					m.composer.SetValue(nextVal)
					m.composer.CursorEnd()
					m.syncComposerHeight()
					m.removeComposerAttachmentByID(att.ID)
					m.armedDeleteAttID = 0
					m.haptics.TriggerClick()
					m.notice = fmt.Sprintf("removed %s", att.Filename)
					m.resizeLayout()
					return m, nil
				}
				m.armedDeleteAttID = att.ID
				m.notice = fmt.Sprintf("Backspace again to remove %s", att.Filename)
				return m, nil
			}
		}
		if m.composer.Value() == "" && len(m.pendingAttachments) > 0 {
			removed := m.pendingAttachments[len(m.pendingAttachments)-1]
			m.pendingAttachments = m.pendingAttachments[:len(m.pendingAttachments)-1]
			m.notice = fmt.Sprintf("removed %s", removed.Filename)
			m.resizeLayout()
			return m, nil
		}
	case "shift+enter", "alt+enter", "ctrl+j":
		m.clearGhost()
		m.composer.InsertString("\n")
		m.syncComposerHeight()
		return m, m.scheduleGhostDebounce(m.composer.Value(), m.ghostTypingDebounce())
	case "up":
		if _, _, _, matches := m.activeAtMatches(); len(matches) > 0 {
			sel := clampSlashIdx(m.atIdx, len(matches))
			m.atIdx = (sel - 1 + len(matches)) % len(matches)
			return m, nil
		}
		if matches := MatchingSlashCommands(m.composer.Value()); len(matches) > 0 {
			sel := clampSlashIdx(m.slashIdx, len(matches))
			sel = (sel - 1 + len(matches)) % len(matches)
			m.slashIdx = sel
			return m, nil
		}
		if m.composer.Line() == 0 && len(m.history) > 0 {
			if m.historyIdx == -1 {
				m.historyIdx = len(m.history) - 1
			} else if m.historyIdx > 0 {
				m.historyIdx--
			}
			m.clearGhost()
			m.applyHistoryEntry(m.history[m.historyIdx])
			m.composer.CursorEnd()
			m.syncComposerHeight()
			return m, nil
		}
	case "down":
		if _, _, _, matches := m.activeAtMatches(); len(matches) > 0 {
			sel := clampSlashIdx(m.atIdx, len(matches))
			m.atIdx = (sel + 1) % len(matches)
			return m, nil
		}
		if matches := MatchingSlashCommands(m.composer.Value()); len(matches) > 0 {
			sel := clampSlashIdx(m.slashIdx, len(matches))
			sel = (sel + 1) % len(matches)
			m.slashIdx = sel
			return m, nil
		}
		if m.historyIdx >= 0 && m.composer.Line() >= m.composer.LineCount()-1 {
			if m.historyIdx < len(m.history)-1 {
				m.historyIdx++
				m.applyHistoryEntry(m.history[m.historyIdx])
			} else {
				m.historyIdx = -1
				m.setComposerMode(modeNormal)
				m.composer.SetValue("")
			}
			m.clearGhost()
			m.composer.CursorEnd()
			m.syncComposerHeight()
			return m, nil
		}
	case "enter":
		if start, end, _, matches := m.activeAtMatches(); len(matches) > 0 {
			m.applyAtSelection(start, end, matches)
			return m, nil
		}
		rawVal := m.composer.Value()
		text := strings.TrimSpace(rawVal)
		if m.composerMode == modeQuestion {
			m.setComposerMode(modeNormal)
			m.clearGhost()
			m.composer.Reset()
			m.syncComposerHeight()
			m.peek.Open = true
			m.peek.Input = ""
			if text == "" {
				return m, nil
			}
			return m.askInPeek(text)
		}
		if m.composerMode == modeCommand {
			m.setComposerMode(modeNormal)
			m.clearGhost()
			m.composer.Reset()
			m.syncComposerHeight()
			if text == "" || m.localCmdRunning {
				return m, nil
			}
			m.history = append(m.history, "!"+text)
			m.historyIdx = -1
			return m.startLocalCommand(text)
		}
		// Defense-in-depth: pasted or recalled "!cmd" in normal mode routes directly to local shell, never the LLM.
		if strings.HasPrefix(text, "!") && len(strings.TrimSpace(text[1:])) > 0 {
			cmdText := strings.TrimSpace(text[1:])
			m.clearGhost()
			m.slashIdx = 0
			m.composer.Reset()
			m.syncComposerHeight()
			if m.localCmdRunning {
				return m, nil
			}
			m.history = append(m.history, "!"+cmdText)
			m.historyIdx = -1
			return m.startLocalCommand(cmdText)
		}
		if text == "" || m.streaming {
			return m, nil
		}
		// Smart submit while uploads are in flight: queue automatic submit once uploads complete.
		if m.uploadingFiles > 0 {
			m.pendingSubmit = true
			m.notice = "sending once upload finishes"
			return m, nil
		}
		// If typing a partial slash command with an active highlight, complete or execute it cleanly.
		if matches := MatchingSlashCommands(rawVal); len(matches) > 0 && !strings.Contains(text, " ") {
			sel := clampSlashIdx(m.slashIdx, len(matches))
			chosen := matches[sel].Cmd
			if text != chosen {
				if isZeroArgSlashCmd(chosen) {
					m.clearGhost()
					m.slashIdx = 0
					m.composer.Reset()
					m.syncComposerHeight()
					return m.submitComposerText(chosen)
				}
				m.composer.SetValue(chosen + " ")
				m.composer.CursorEnd()
				m.slashIdx = 0
				m.clearGhost()
				return m, nil
			}
		}
		m.clearGhost()
		m.slashIdx = 0
		m.composer.Reset()
		m.syncComposerHeight()
		m.history = append(m.history, text)
		m.historyIdx = -1
		return m.submitComposerText(text)
	}

	prevVal := m.composer.Value()
	var cmd tea.Cmd
	m.composer, cmd = m.composer.Update(msg)
	m.syncComposerHeight()
	newVal := m.composer.Value()
	// Pasting single-line "!cmd" into an empty normal composer automatically activates crimson ! Command Mode.
	// Multi-line pastes never accidentally trigger prefix modes.
	if m.composerMode == modeNormal && prevVal == "" && !strings.Contains(newVal, "\n") && strings.HasPrefix(newVal, "!") && len(strings.TrimSpace(newVal[1:])) > 0 {
		stripped := strings.TrimLeft(newVal[1:], " ")
		m.setComposerMode(modeCommand)
		m.composer.SetValue(stripped)
		m.composer.CursorEnd()
		m.syncComposerHeight()
		newVal = stripped
	}
	if newVal != prevVal {
		m.slashIdx = 0
		m.atIdx = 0
		if m.atDismissedToken != "" {
			if _, _, q, ok := ExtractActiveAtToken(newVal, m.composerCursorByte()); !ok || "@"+q != m.atDismissedToken {
				m.atDismissedToken = ""
			}
		}
		var followCmds []tea.Cmd
		if cmd != nil {
			followCmds = append(followCmds, cmd)
		}
		if ghostCmd := m.onComposerTextChanged(prevVal, newVal); ghostCmd != nil {
			followCmds = append(followCmds, ghostCmd)
		}
		if m.composerMode == modeCommand {
			if riskCmd := m.scheduleCommandRiskCheck(newVal); riskCmd != nil {
				followCmds = append(followCmds, riskCmd)
			}
		}
		if len(followCmds) > 0 {
			return m, tea.Batch(followCmds...)
		}
	} else if !composerCursorAtEnd(m.composer) && m.ghostSuffix != "" {
		m.clearGhost()
	}
	return m, cmd
}

func (m *Model) applyHistoryEntry(entry string) {
	trimmed := strings.TrimSpace(entry)
	if strings.HasPrefix(trimmed, "!") && len(strings.TrimSpace(trimmed[1:])) > 0 {
		cmdText := strings.TrimSpace(trimmed[1:])
		m.setComposerMode(modeCommand)
		m.composer.SetValue(cmdText)
		m.scheduleCommandRiskCheck(cmdText)
		return
	}
	m.setComposerMode(modeNormal)
	m.composer.SetValue(entry)
}

func (m *Model) syncComposerHeight() {
	lines := len(wrapComposerLines(m.composer.Value(), composerContentWidth(m.width)))
	if lines < 1 {
		lines = 1
	}
	if lines > 6 {
		lines = 6
	}
	if m.composer.Height() != lines {
		m.composer.SetHeight(lines)
		m.resizeLayout()
	}
}

var (
	sgrMouseAnyRe    = regexp.MustCompile(`\[<\d+;\d+;\d+[Mm]`)
	sgrMousePrefixRe = regexp.MustCompile(`^\x1b?\[<[\d;]*$`)
	sgrMouseTailRe   = regexp.MustCompile(`^\d+;\d+;\d+[Mm]$`)
)

// isLeakedMouseSequence reports whether a KeyRunes burst is a split or concatenated SGR mouse
// escape sequence (e.g. "[<65;43;42M", "[<65;43;42M[<65;43;42M", "[<35;10;20m", or bare "[<").
func isLeakedMouseSequence(runes []rune) bool {
	if len(runes) < 2 {
		return false
	}
	return isLeakedMouseString(string(runes))
}

func isLeakedMouseString(s string) bool {
	if len(s) < 2 {
		return false
	}
	if sgrMouseAnyRe.MatchString(s) {
		return true
	}
	if sgrMousePrefixRe.MatchString(s) {
		return true
	}
	if sgrMouseTailRe.MatchString(s) {
		return true
	}
	return false
}

func isStrayTerminalReply(s string) bool {
	if isLeakedMouseString(s) {
		return true
	}
	if strings.Contains(s, "]11;rgb:") || strings.Contains(s, "]10;rgb:") || strings.Contains(s, "11;rgb:") || strings.Contains(s, "]7501;") {
		return true
	}
	return false
}

// computeProgramStatus maps the live TUI state to an OSC 7501 ProgramStatus report.
func (m Model) computeProgramStatus() ProgramStatus {
	// 1. Active foreground stream, upload, or background worker run -> working.
	if m.streaming {
		msg := "streaming reply"
		if len(m.items) > 0 {
			last := m.items[len(m.items)-1]
			if len(last.ToolTraces) > 0 && last.ToolTraces[len(last.ToolTraces)-1].Output == "" {
				msg = "running " + last.ToolTraces[len(last.ToolTraces)-1].Name
			} else if last.Model != "" {
				msg = "streaming " + shortName(last.Model)
			}
		}
		return ProgramStatus{State: ProgramStateWorking, App: defaultProgramStatusApp, Message: msg}
	}
	if m.localCmdRunning {
		return ProgramStatus{State: ProgramStateWorking, App: defaultProgramStatusApp, Message: "running local command"}
	}
	if m.uploadingFiles > 0 {
		return ProgramStatus{State: ProgramStateWorking, App: defaultProgramStatusApp, Message: "uploading attachments"}
	}
	if m.status != nil && m.status.ActiveRuns > 0 {
		msg := fmt.Sprintf("%d active run(s)", m.status.ActiveRuns)
		for i := range m.status.RecentRuns {
			r := &m.status.RecentRuns[i]
			if r.Status == "running" || r.Status == "queued" {
				phase := r.Status
				model := shortName(r.Model)
				if st, ok := m.status.ActiveRunSteps[r.ID]; ok {
					if st.Phase != "" {
						phase = st.Phase
					}
					if st.Model != "" {
						model = shortName(st.Model)
					}
				}
				msg = fmt.Sprintf("%s: %s (%s)", r.ProjectID, phase, model)
				break
			}
		}
		return ProgramStatus{State: ProgramStateWorking, App: defaultProgramStatusApp, Message: msg}
	}

	// 2. Last turn or run failed -> error.
	if m.lastOutcome == ProgramStateError {
		return ProgramStatus{State: ProgramStateError, App: defaultProgramStatusApp, Message: m.lastOutcomeMsg}
	}

	// 3. Waiting Inbox Human Gate card -> blocked (kind=question) for Rex Ctrl+Cmd+N jump.
	if len(m.inbox.Cards) > 0 {
		top := m.inbox.Cards[0]
		title := FirstLine(top.Title)
		if title == "" {
			title = top.ProjectID + " waiting in Inbox"
		}
		return ProgramStatus{
			State:   ProgramStateBlocked,
			App:     defaultProgramStatusApp,
			Kind:    BlockedKindQuestion,
			Message: title,
		}
	}
	if m.status != nil && m.status.InboxOpenCount > 0 {
		return ProgramStatus{
			State:   ProgramStateBlocked,
			App:     defaultProgramStatusApp,
			Kind:    BlockedKindQuestion,
			Message: fmt.Sprintf("%d waiting in Inbox", m.status.InboxOpenCount),
		}
	}

	// 4. Clean completion of a stream turn or worker run -> done.
	if m.lastOutcome == ProgramStateDone {
		return ProgramStatus{State: ProgramStateDone, App: defaultProgramStatusApp, Message: m.lastOutcomeMsg}
	}

	// 5. Idle / clear.
	return ProgramStatus{State: ProgramStateIdle, App: defaultProgramStatusApp}
}

func (m *Model) startFileUpload(paths []string) tea.Cmd {
	if len(paths) == 0 {
		return nil
	}
	m.uploadingFiles += len(paths)
	for _, p := range paths {
		base := filepath.Base(p)
		m.uploadingNames = append(m.uploadingNames, base)
		m.nextAttachID++
		att := ComposerAttachment{
			ID:        m.nextAttachID,
			LocalPath: p,
			Filename:  base,
			Uploading: true,
		}
		m.composerAttachments = append(m.composerAttachments, att)
		curVal := m.composer.Value()
		tok := att.Token()
		switch {
		case curVal == "":
			m.composer.SetValue(tok + " ")
		case strings.HasSuffix(curVal, " ") || strings.HasSuffix(curVal, "\n"):
			m.composer.SetValue(curVal + tok + " ")
		default:
			m.composer.SetValue(curVal + " " + tok + " ")
		}
		m.composer.CursorEnd()
		m.syncComposerHeight()
	}
	if m.uploadStart.IsZero() {
		m.uploadStart = time.Now()
	}
	if len(paths) == 1 {
		m.notice = "uploading " + filepath.Base(paths[0])
	} else {
		m.notice = fmt.Sprintf("uploading %d files", len(paths))
	}
	uploadCtx, cancel := context.WithCancel(context.Background())
	m.uploadCancel = cancel
	m.resizeLayout()
	m.syncProgramStatus()
	return batchNonNil(m.cmdScanAndUploadFilesCtx(uploadCtx, paths), m.ensureAnimTick())
}

func (m *Model) attachArtifactsToInlineTokens(uploaded []brain.Artifact) {
	for _, art := range uploaded {
		artCopy := art
		matched := false
		for i := range m.composerAttachments {
			if m.composerAttachments[i].Uploading && strings.EqualFold(m.composerAttachments[i].Filename, artCopy.Filename) {
				m.composerAttachments[i].Uploading = false
				m.composerAttachments[i].Artifact = &artCopy
				m.composerAttachments[i].SizeBytes = artCopy.SizeBytes
				matched = true
				break
			}
		}
		if !matched {
			for i := range m.composerAttachments {
				if m.composerAttachments[i].Uploading {
					m.composerAttachments[i].Uploading = false
					m.composerAttachments[i].Artifact = &artCopy
					m.composerAttachments[i].SizeBytes = artCopy.SizeBytes
					break
				}
			}
		}
	}
}

func (m *Model) removeUploadingInlineTokens(onlyFilename string) {
	var kept []ComposerAttachment
	curVal := m.composer.Value()
	changed := false
	for _, a := range m.composerAttachments {
		if a.Uploading && (onlyFilename == "" || strings.EqualFold(a.Filename, onlyFilename)) {
			curVal = removeInlineToken(curVal, a.Token())
			changed = true
			continue
		}
		kept = append(kept, a)
	}
	m.composerAttachments = kept
	if changed {
		m.composer.SetValue(curVal)
		m.composer.CursorEnd()
		m.syncComposerHeight()
	}
}

func (m *Model) removeComposerAttachmentByID(id int) {
	var kept []ComposerAttachment
	var removedArtID string
	var removedName string
	for _, a := range m.composerAttachments {
		if a.ID == id {
			removedName = a.Filename
			if a.Artifact != nil {
				removedArtID = a.Artifact.ID
			}
			continue
		}
		kept = append(kept, a)
	}
	m.composerAttachments = kept
	var keptPending []brain.Artifact
	removedPending := false
	for _, p := range m.pendingAttachments {
		if !removedPending && ((removedArtID != "" && p.ID == removedArtID) || (removedArtID == "" && strings.EqualFold(p.Filename, removedName))) {
			removedPending = true
			continue
		}
		keptPending = append(keptPending, p)
	}
	m.pendingAttachments = keptPending
}

func (m *Model) clearUploadState() {
	m.uploadingFiles = 0
	m.uploadingNames = nil
	m.uploadStart = time.Time{}
	m.uploadCancel = nil
}

func (m Model) terminalTitleContext() string {
	inboxN := len(m.inbox.Cards)
	if m.status != nil && m.status.InboxOpenCount > inboxN {
		inboxN = m.status.InboxOpenCount
	}
	base := BrandGlyph + " Pantheon"
	if inboxN > 0 {
		base = fmt.Sprintf("%s (%d) Pantheon", BrandGlyph, inboxN)
	}
	topic := ""
	if m.activeTab == TabStream {
		if st := strings.TrimSpace(m.semanticTitle); st != "" {
			topic = st
		} else if proj := strings.TrimSpace(m.project); proj != "" {
			topic = proj
		}
	} else if proj := strings.TrimSpace(m.project); proj != "" {
		topic = proj
	} else {
		switch m.activeTab {
		case TabInbox:
			topic = "Inbox"
		case TabProjects:
			topic = "Projects"
		}
	}
	working := m.streaming || m.localCmdRunning || m.uploadingFiles > 0
	sep := "›"
	if working && (m.animFrame/5)%2 == 1 {
		sep = "»"
	}
	if topic != "" {
		return base + " " + sep + " " + topic
	}
	if working {
		return base + " " + sep
	}
	return base
}

func (m *Model) syncProgramStatus() {
	if m.statusReporter == nil {
		return
	}
	m.statusReporter.SetTitle(m.terminalTitleContext())
	st := m.computeProgramStatus()
	m.statusReporter.Report(st)

	// Emit OSC 9;4 progress bar when worker builds or streams are active, clear when idle/done.
	if m.status != nil && m.status.ActiveRuns > 0 {
		pct := 25
		for i := range m.status.RecentRuns {
			r := &m.status.RecentRuns[i]
			if r.Status == "running" || r.Status == "queued" {
				if step, ok := m.status.ActiveRunSteps[r.ID]; ok {
					switch step.Phase {
					case "sandbox":
						pct = 15
					case "plan":
						pct = 30
					case "steering":
						pct = 40
					case "code":
						pct = 55
					case "verify":
						pct = 80
					case "audit":
						pct = 90
					case "finalize":
						pct = 95
					}
				}
				break
			}
		}
		m.statusReporter.SetProgress(ProgressNormal, pct)
	} else if m.streaming || m.uploadingFiles > 0 {
		m.statusReporter.SetProgress(ProgressIndeterminate, 0)
	} else if st.State == ProgramStateError {
		m.statusReporter.SetProgress(ProgressError, 100)
	} else {
		m.statusReporter.SetProgress(ProgressClear, 0)
	}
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
		cmd := strings.ToLower(fields[0])
		rest := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
		switch cmd {
		case "/quit", "/exit":
			return m, tea.Quit
		case "/usage", "/quotas":
			m.usageOpen = true
			return m, nil
		case "/keys", "/help", "/shortcuts":
			m.shortcutsOpen = true
			return m, nil
		case "/bind":
			return m.handleBindCommand(rest)
		case "/suggest":
			switch strings.ToLower(strings.TrimSpace(rest)) {
			case "":
				m.setAutocomplete(!m.autocompleteEnabled)
			case "on", "true", "1":
				m.setAutocomplete(true)
			case "off", "false", "0":
				m.setAutocomplete(false)
			default:
				m.items = append(m.items, ChatItem{Role: "system", Text: "Usage: /suggest [on|off]"})
				m.refreshViewportContent()
			}
			return m, nil
		case "/intelligence":
			return m.handleIntelligenceCommand(rest)
		case "/haptics":
			return m.handleHapticsCommand(rest)
		case "/copy":
			return m.copyLatestReply()
		case "/undo":
			return m.triggerUndoOrRetry(false)
		case "/retry":
			return m.triggerUndoOrRetry(true)
		case "/inbox":
			m.activeTab = TabInbox
			return m, m.cmdFetchInbox()
		case "/projects":
			m.activeTab = TabProjects
			return m, m.cmdFetchProjects()
		case "/out":
			m.project = ""
			m.semanticTitle = ""
			m.syncProgramStatus()
			m.refreshPaletteItems()
			m.items = append(m.items, ChatItem{Role: "system", Text: "Returned to global stream."})
			m.refreshViewportContent()
			return m, m.cmdFetchEvents()
		case "/in":
			if rest == "" {
				m.items = append(m.items, ChatItem{Role: "system", Text: "Usage: /in <project-id>"})
				m.refreshViewportContent()
				return m, nil
			}
			m.project = rest
			m.semanticTitle = ""
			m.syncProgramStatus()
			m.refreshPaletteItems()
			m.items = append(m.items, ChatItem{Role: "system", Text: "Mounted remote project /in " + m.project})
			m.refreshViewportContent()
			return m, m.cmdFetchEvents()
		case "/local":
			return m.handleLocalCommand(rest)
		case "/pin":
			return m.handleLocalCommand(rest)
		case "/unpin":
			return m.handleLocalCommand("off")
		case "/workers":
			return m.openWorkersOverlay(strings.TrimSpace(rest))
		case "/sanctuary":
			return m.enterSanctuary()
		case "/clear":
			return m.clearStreamCanvas()
		case "/history":
			m.notice = "reloading stream history"
			return m, m.cmdFetchEvents()
		case "/revert":
			if m.bridge == nil {
				m.items = append(m.items, ChatItem{Role: "system", Text: "No local edits to revert."})
				m.refreshViewportContent()
				return m, nil
			}
			msgText, err := m.bridge.RevertFile(rest)
			if err != nil {
				m.items = append(m.items, ChatItem{Role: "error", Text: err.Error()})
			} else {
				m.notice = "reverted local edit"
				m.items = append(m.items, ChatItem{Role: "system", Text: msgText})
			}
			m.refreshViewportContent()
			return m, nil
		case "/model":
			if rest == "" {
				m.palette.Open = true
				m.palette.Query = "model"
				m.refreshPaletteItems()
				return m, nil
			}
			return m, m.cmdSelectModel(rest)
		case "/spark":
			if rest == "" {
				m.items = append(m.items, ChatItem{Role: "system", Text: "Usage: /spark <idea>"})
				m.refreshViewportContent()
				return m, nil
			}
			return m, m.cmdCreateSpark(rest)
		case "/attach":
			if rest == "" {
				m.items = append(m.items, ChatItem{Role: "system", Text: "Usage: /attach <local-file-path>"})
				m.refreshViewportContent()
				return m, nil
			}
			paths := ExtractDroppedFilePaths(rest)
			if len(paths) == 0 {
				m.items = append(m.items, ChatItem{Role: "error", Text: "file not found: " + rest})
				m.refreshViewportContent()
				return m, nil
			}
			return m, m.startFileUpload(paths)
		case "/detach":
			if len(m.pendingAttachments) == 0 {
				m.notice = "no pending attachments"
				return m, nil
			}
			target := strings.TrimSpace(rest)
			if target == "" {
				count := len(m.pendingAttachments)
				m.pendingAttachments = nil
				m.notice = fmt.Sprintf("removed %d pending attachment(s)", count)
				m.resizeLayout()
				return m, nil
			}
			removedName := ""
			var kept []brain.Artifact
			for i, a := range m.pendingAttachments {
				if removedName == "" && (strings.EqualFold(a.Filename, target) || fmt.Sprintf("%d", i+1) == target) {
					removedName = a.Filename
					continue
				}
				kept = append(kept, a)
			}
			if removedName == "" {
				m.notice = "attachment not found: " + target
				return m, nil
			}
			m.pendingAttachments = kept
			m.notice = fmt.Sprintf("removed %s", removedName)
			m.resizeLayout()
			return m, nil
		case "/download":
			parts := strings.Fields(rest)
			if len(parts) < 1 {
				m.items = append(m.items, ChatItem{Role: "system", Text: "Usage: /download <artifact-id> [dest-path]"})
				m.refreshViewportContent()
				return m, nil
			}
			dest := ""
			if len(parts) >= 2 {
				dest = parts[1]
			}
			return m, m.cmdDownloadArtifact(parts[0], dest)
		case "/run":
			parts := strings.SplitN(rest, " ", 2)
			if len(parts) < 2 {
				m.items = append(m.items, ChatItem{Role: "system", Text: "Usage: /run <project> <brief>"})
				m.refreshViewportContent()
				return m, nil
			}
			return m, tea.Batch(m.cmdStartRun(parts[0], parts[1]), m.scheduleWorkerPoll())
		case "/steer":
			runID, steerMsg := parseSteerArgs(rest, m.status)
			if runID == "" || steerMsg == "" {
				m.items = append(m.items, ChatItem{Role: "system", Text: "Usage: /steer <run-id> <message> (or /steer <message> when 1 run is active)"})
				m.refreshViewportContent()
				return m, nil
			}
			return m, m.cmdSteerRun(runID, steerMsg)
		case "/steps":
			target := strings.TrimSpace(rest)
			if target == "" && m.status != nil && len(m.status.RecentRuns) > 0 {
				target = m.status.RecentRuns[0].ID
			}
			if target == "" {
				m.items = append(m.items, ChatItem{Role: "system", Text: "Usage: /steps <run-id>"})
				m.refreshViewportContent()
				return m, nil
			}
			return m, m.cmdShowSteps(target)
		case "/policy":
			return m, m.cmdShowPolicy(m.project)
		case "/scoreboard":
			return m, m.cmdShowScoreboard()
		case "/compare":
			parts := strings.SplitN(rest, " ", 3)
			if len(parts) < 3 {
				m.items = append(m.items, ChatItem{Role: "system", Text: "Usage: /compare <model-a> <model-b> <prompt>"})
				m.refreshViewportContent()
				return m, nil
			}
			m.streaming = true
			m.items = append(m.items, ChatItem{Role: "system", Text: fmt.Sprintf("Comparing %s vs %s", parts[0], parts[1])})
			m.refreshViewportContent()
			return m, m.cmdCompare(parts[0], parts[1], parts[2])
		case "/brain":
			if rest == "" {
				m.activeTab = TabProjects
				return m, m.trackBgFetch(m.cmdFetchProjects())
			}
			return m, m.trackBgFetch(m.cmdRecallBrain(rest))
		}
	}

	// Route pasted '? <question>' directly into the Ephemeral Side-Peek overlay
	// so main Stream history stays completely untouched.
	if strings.HasPrefix(text, "? ") || text == "?" {
		cleanQ := strings.TrimSpace(strings.TrimPrefix(text, "?"))
		m.peek.Open = true
		m.peek.Input = ""
		if cleanQ == "" {
			return m, nil
		}
		return m.askInPeek(cleanQ)
	}

	fork := false

	llmText, _, attached := expandInlineComposerAttachments(text, m.composerAttachments, m.pendingAttachments)
	if llmText != "" {
		text = llmText
	}
	m.pendingAttachments = nil
	m.composerAttachments = nil
	m.armedDeleteAttID = 0
	if len(attached) > 0 {
		m.resizeLayout()
	}
	var attachIDs []string
	seenAttach := make(map[string]bool)
	for _, a := range attached {
		attachIDs = append(attachIDs, a.ID)
		seenAttach[a.ID] = true
	}
	modelName := ""
	if m.status != nil {
		modelName = m.status.ForegroundModel
	}

	// Resolve any @path local file references, using SHA-256 session cache for 0ms repeat hits.
	refs := ExtractReferencedLocalFiles(text, m.pinnedDir)
	var ctxFiles []LocalContextFile
	var toUpload []ResolvedLocalFile
	for _, rf := range refs {
		if m.bridge != nil {
			m.bridge.RecordReferencedFile(rf.AbsPath, rf.SHA256)
		}
		cacheKey := rf.AbsPath + "\x00" + rf.SHA256
		if cached, ok := m.uploadedFileCache[cacheKey]; ok && cached.ID != "" {
			if !seenAttach[cached.ID] {
				attached = append(attached, cached)
				attachIDs = append(attachIDs, cached.ID)
				seenAttach[cached.ID] = true
			}
			ctxFiles = append(ctxFiles, LocalContextFile{
				Path:       rf.DisplayPath,
				ArtifactID: cached.ID,
				SHA256:     rf.SHA256,
				SizeBytes:  rf.SizeBytes,
			})
			continue
		}
		toUpload = append(toUpload, rf)
	}

	if len(toUpload) > 0 && m.client != nil {
		m.uploadingFiles += len(toUpload)
		m.notice = fmt.Sprintf("uploading %d referenced file(s)", len(toUpload))
		m.syncProgramStatus()
		client := m.client
		projID := m.project
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cacheAdds := make(map[string]brain.Artifact, len(toUpload))
			var firstErr error
			for _, rf := range toUpload {
				art, err := client.UploadArtifact(ctx, rf.AbsPath, projID)
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
				if art != nil {
					cacheAdds[rf.AbsPath+"\x00"+rf.SHA256] = *art
					if !seenAttach[art.ID] {
						attached = append(attached, *art)
						attachIDs = append(attachIDs, art.ID)
						seenAttach[art.ID] = true
					}
					ctxFiles = append(ctxFiles, LocalContextFile{
						Path:       rf.DisplayPath,
						ArtifactID: art.ID,
						SHA256:     rf.SHA256,
						SizeBytes:  rf.SizeBytes,
					})
				}
			}
			return localRefsUploadedMsg{
				prompt:      text,
				projectID:   projID,
				modelName:   modelName,
				fork:        fork,
				attached:    attached,
				attachIDs:   attachIDs,
				ctxFiles:    ctxFiles,
				cacheAdds:   cacheAdds,
				uploadCount: len(toUpload),
				err:         firstErr,
			}
		}
	}

	return m.launchStreamTurn(text, m.project, modelName, fork, attached, attachIDs, ctxFiles)
}

func (m Model) launchStreamTurn(text, projectID, modelName string, fork bool, attached []brain.Artifact, attachIDs []string, ctxFiles []LocalContextFile) (tea.Model, tea.Cmd) {
	m.items = append(m.items, ChatItem{
		Role:        "user",
		Text:        text,
		ProjectID:   projectID,
		Fork:        fork,
		Attachments: attached,
	})
	m.items = append(m.items, ChatItem{
		Role:      "assistant",
		Model:     modelName,
		Streaming: true,
		StartedAt: time.Now(),
	})

	ctx, cancel := context.WithCancel(context.Background())
	m.streaming = true
	m.attachmentOCR = ""
	m.lastOutcome = ""
	m.lastOutcomeMsg = ""
	m.streamCancel = cancel
	m.streamStart = time.Now()
	m.streamTTFTMs = 0
	m.streamTokSec = 0
	m.streamApproxTk = 0
	m.streamStatusPhase = ""
	m.streamStatusMessage = ""
	m.autoScroll = true
	m.syncProgramStatus()
	m.refreshViewportContent()

	sid := ""
	connected := false
	if m.bridge != nil {
		sid = m.bridge.SessionID
		connected = m.bridgeConnected || m.bridge.IsConnected()
	}
	localCtx := BuildLocalContextWithBridge(sid, connected, m.pinnedDir, ctxFiles, m.localCfg.Shell)
	ch := m.client.StreamChatWithContext(ctx, projectID, text, modelName, fork, attachIDs, localCtx)
	return m, batchNonNil(readNextStreamChunk(ch), m.ensureAnimTick())
}

func (m Model) handlePinCommand(rest string) (tea.Model, tea.Cmd) {
	return m.handleLocalCommand(rest)
}

func (m Model) handleLocalCommand(rest string) (tea.Model, tea.Cmd) {
	fields := strings.Fields(rest)
	if len(fields) == 1 && (strings.EqualFold(fields[0], "off") || strings.EqualFold(fields[0], "clear") || strings.EqualFold(fields[0], "stop")) {
		m.stopBridge()
		m.pinnedDir = ""
		m.localFiles = nil
		m.localFilesRoot = ""
		m.atIdx = 0
		m.atDismissedToken = ""
		m.notice = "local access off"
		m.items = append(m.items, ChatItem{Role: "system", Text: "Local session access revoked (pure remote mode)."})
		m.refreshViewportContent()
		return m, nil
	}
	if len(fields) == 0 || (len(fields) == 1 && strings.EqualFold(fields[0], "on")) {
		wd, err := os.Getwd()
		if err != nil || strings.TrimSpace(wd) == "" {
			m.items = append(m.items, ChatItem{Role: "error", Text: "cannot resolve current directory: " + fmt.Sprint(err)})
			m.refreshViewportContent()
			return m, nil
		}
		absDir, err := ExpandAndValidateDir(wd, "")
		if err != nil {
			m.items = append(m.items, ChatItem{Role: "error", Text: "cannot enable local access: " + err.Error()})
			m.refreshViewportContent()
			return m, nil
		}
		m.setPinnedDir(absDir)
		bridgeCmd := m.ensureBridgeStarted()
		m.notice = "local: " + ShortenLocalPath(absDir)
		m.items = append(m.items, ChatItem{Role: "system", Text: "Local session shelf enabled: " + absDir + " (session-only, run /local off to revoke)"})
		m.refreshViewportContent()
		return m, bridgeCmd
	}

	rawPath := strings.TrimSpace(rest)
	absDir, err := ExpandAndValidateDir(rawPath, m.pinnedDir)
	if err != nil {
		m.items = append(m.items, ChatItem{Role: "error", Text: "cannot enable local access: " + err.Error()})
		m.refreshViewportContent()
		return m, nil
	}
	m.setPinnedDir(absDir)
	bridgeCmd := m.ensureBridgeStarted()
	m.notice = "local: " + ShortenLocalPath(absDir)
	m.items = append(m.items, ChatItem{Role: "system", Text: "Local session shelf enabled: " + absDir + " (session-only, run /local off to revoke)"})
	m.refreshViewportContent()
	return m, bridgeCmd
}

func (m Model) handleBindCommand(rest string) (tea.Model, tea.Cmd) {
	fields := strings.Fields(rest)
	path := m.configPath
	if path == "" {
		path = config.DefaultTOMLPath()
	}
	if len(fields) == 0 {
		m.items = append(m.items, ChatItem{
			Role: "system",
			Text: "Usage: /bind <action> <key> or /bind reset\nActions: " + strings.Join(config.ValidKeyActions(), ", "),
		})
		m.refreshViewportContent()
		return m, nil
	}
	if strings.EqualFold(fields[0], "reset") {
		m.keys = config.DefaultKeyMap()
		cfg := config.LoadFromDir(filepath.Dir(path))
		cfg.KeyBindings = m.keys
		if err := config.SaveTOML(path, cfg); err != nil {
			m.notice = "bind save failed: " + err.Error()
		} else {
			m.notice = "reset keybindings to defaults"
		}
		m.refreshPaletteItems()
		m.refreshViewportContent()
		return m, nil
	}
	if len(fields) < 2 {
		m.items = append(m.items, ChatItem{
			Role: "system",
			Text: "Usage: /bind <action> <key> (example: /bind palette ctrl+p)",
		})
		m.refreshViewportContent()
		return m, nil
	}
	action, newKey := fields[0], fields[1]
	next := m.keys.Merge()
	if err := next.Set(action, newKey); err != nil {
		m.items = append(m.items, ChatItem{Role: "error", Text: err.Error()})
		m.refreshViewportContent()
		return m, nil
	}
	m.keys = next
	cfg := config.LoadFromDir(filepath.Dir(path))
	cfg.KeyBindings = m.keys
	if err := config.SaveTOML(path, cfg); err != nil {
		m.notice = fmt.Sprintf("bound %s -> %s (save error: %v)", action, displayKey(newKey), err)
	} else {
		m.notice = fmt.Sprintf("bound %s -> %s (saved)", action, displayKey(newKey))
	}
	m.refreshPaletteItems()
	m.items = append(m.items, ChatItem{
		Role: "system",
		Text: fmt.Sprintf("Remapped %s -> %s in %s", action, displayKey(newKey), path),
	})
	m.refreshViewportContent()
	return m, nil
}

func (m Model) triggerInboxAction(actionID string) (tea.Model, tea.Cmd) {
	if len(m.inbox.Cards) == 0 {
		return m, nil
	}
	idx := minInt(maxInt(0, m.inbox.Cursor), len(m.inbox.Cards)-1)
	c := m.inbox.Cards[idx]
	switch actionID {
	case "approve":
		return m, m.cmdDecideInbox(c.ID, "approve")
	case "iterate":
		return m, m.cmdDecideInbox(c.ID, "iterate")
	case "park":
		return m, m.cmdDecideInbox(c.ID, "park")
	case "audit":
		m.inbox.StatusNote = "Running opt-in cross-family blocker audit"
		return m, m.cmdAuditInbox(c.ID)
	case "pull":
		arts := inboxCardArtifacts(c.Card, c.ProjectID)
		if len(arts) == 0 {
			m.inbox.StatusNote = "No downloadable artifacts on this card"
			return m, nil
		}
		m.inbox.StatusNote = fmt.Sprintf("Pulling %s to current directory", arts[0].Filename)
		return m, m.cmdPullArtifactsToCwd(arts, "inbox")
	case "worker":
		runID := ""
		if c.Card != nil {
			runID = c.Card.RunID
		}
		return m.openWorkersOverlay(runID)
	case "preview":
		if c.Card != nil && c.Card.RunID != "" && m.client != nil && m.client.BaseURL != "" {
			previewURL := strings.TrimRight(m.client.BaseURL, "/") + "/preview/" + c.Card.RunID + "/"
			m.inbox.StatusNote = "Live preview: " + previewURL
			return m, nil
		}
		if c.Card != nil && c.Card.ArtifactID != "" {
			return m.triggerInboxAction("inspect")
		}
		m.inbox.StatusNote = "No preview bundle available for this card"
		return m, nil
	case "inspect":
		if c.Card != nil && c.Card.ArtifactID != "" {
			if b, ok := m.inbox.PreviewBundles[c.Card.ArtifactID]; ok && b != nil {
				m.inbox.Inspecting = b
				m.inbox.InspectArtifact = c.Card.ArtifactID
				m.inbox.InspectTab = 0
				m.inbox.InspectScroll = 0
				return m, nil
			}
			return m, m.cmdFetchArtifact(c.Card.ArtifactID, true)
		}
	}
	return m, nil
}

func (m Model) handleInboxKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key != "backspace" {
		m.armedDeleteAttID = 0
	}
	kb := m.keys.Merge()
	if m.inbox.Inspecting != nil {
		switch key {
		case "h", "left", "shift+tab":
			m.inbox.InspectTab--
			m.inbox.InspectScroll = 0
		case "l", "right", "tab":
			m.inbox.InspectTab++
			m.inbox.InspectScroll = 0
		case "j", "down":
			m.inbox.InspectScroll++
		case "k", "up":
			if m.inbox.InspectScroll > 0 {
				m.inbox.InspectScroll--
			}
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

	switch {
	case key == "j" || key == "down":
		if m.inbox.Cursor < len(m.inbox.Cards)-1 {
			m.inbox.Cursor++
			return m, m.maybePrefetchInboxArtifact()
		}
	case key == "k" || key == "up":
		if m.inbox.Cursor > 0 {
			m.inbox.Cursor--
			return m, m.maybePrefetchInboxArtifact()
		}
	case key == "r":
		return m, m.cmdFetchInbox()
	case key == "d":
		return m.triggerInboxAction("pull")
	case key == "w":
		return m.triggerInboxAction("worker")
	case config.MatchesKey(key, kb.Approve):
		return m.triggerInboxAction("approve")
	case config.MatchesKey(key, kb.Iterate):
		return m.triggerInboxAction("iterate")
	case config.MatchesKey(key, kb.Park):
		return m.triggerInboxAction("park")
	case config.MatchesKey(key, kb.Audit):
		return m.triggerInboxAction("audit")
	case key == "enter":
		return m.triggerInboxAction("inspect")
	}
	return m, nil
}

func (m Model) handleProjectsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key != "backspace" {
		m.armedDeleteAttID = 0
	}
	kb := m.keys.Merge()
	switch {
	case key == "j" || key == "down":
		if m.projects.Cursor < len(m.projects.Projects)-1 {
			m.projects.Cursor++
			m.projects.SelectedRunID = ""
			return m, m.cmdFetchProjectDetail(m.projects.Projects[m.projects.Cursor].ID)
		}
	case key == "k" || key == "up":
		if m.projects.Cursor > 0 {
			m.projects.Cursor--
			m.projects.SelectedRunID = ""
			return m, m.cmdFetchProjectDetail(m.projects.Projects[m.projects.Cursor].ID)
		}
	case key == "r":
		return m, m.cmdFetchProjects()
	case key == "w":
		return m.openWorkersOverlay(m.projects.SelectedRunID)
	case key == "enter":
		if len(m.projects.Projects) > 0 {
			m.project = m.projects.Projects[m.projects.Cursor].ID
			m.activeTab = TabStream
			m.composer.Focus()
			m.syncProgramStatus()
			return m, m.cmdFetchEvents()
		}
	case config.MatchesKey(key, kb.CancelRun):
		if m.projects.Detail != nil {
			for _, r := range m.projects.Detail.Runs {
				if r.Status == "running" || r.Status == "queued" {
					return m, m.cmdCancelRun(r.ID)
				}
			}
		}
		if m.status != nil {
			for _, r := range m.status.RecentRuns {
				if r.Status == "running" || r.Status == "queued" {
					return m, m.cmdCancelRun(r.ID)
				}
			}
		}
	}
	return m, nil
}

func (m *Model) maybePrefetchInboxArtifact() tea.Cmd {
	if len(m.inbox.Cards) == 0 || m.inbox.Cursor >= len(m.inbox.Cards) {
		return nil
	}
	c := m.inbox.Cards[m.inbox.Cursor]
	if c.Card == nil || c.Card.ArtifactID == "" {
		return nil
	}
	if _, seen := m.inbox.PreviewBundles[c.Card.ArtifactID]; seen {
		return nil
	}
	return m.cmdFetchArtifact(c.Card.ArtifactID, false)
}

func (m *Model) resizeLayout() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	m.composer.SetWidth(maxInt(24, m.width-2))
	topBar := m.renderTopBar(m.width)
	if m.activeTab != TabStream {
		if nowBar := m.renderNowRunningBar(m.width); nowBar != "" {
			topBar = topBar + "\n" + nowBar
		}
	}
	footer := m.renderPiFooter(m.width)
	bodyH := maxInt(1, m.height-lipgloss.Height(topBar)-lipgloss.Height(footer))
	dockLines := lipgloss.Height(m.renderStreamBottomDock(m.width))
	m.viewport.Width = maxInt(24, m.width-2)
	m.viewport.Height = maxInt(3, bodyH-dockLines)
}

func (m Model) activeStreamPhase() string {
	for i := len(m.items) - 1; i >= 0; i-- {
		it := m.items[i]
		if it.Role != "assistant" {
			continue
		}
		if strings.TrimSpace(it.Text) != "" {
			return "Writing"
		}
		if len(it.ToolTraces) > 0 {
			return "Running tools"
		}
		if strings.TrimSpace(it.Thinking) != "" || len(it.RecalledClaims) > 0 {
			return "Thinking"
		}
		if it.Model == "" && !m.streamStart.IsZero() && time.Since(m.streamStart) < 700*time.Millisecond {
			return "Recalling"
		}
		return "Thinking"
	}
	return "Thinking"
}

func (m Model) renderStreamBottomDock(width int) string {
	rendered, _ := m.streamBottomDockLayout(width)
	return rendered
}

type streamDockHitMap struct {
	jumpLine    int
	slashStart  int
	slashIdx0   int
	slashCount  int
	atStart     int
	atIdx0      int
	atCount     int
	attachStart int
	attachCount int
	workerLine  int
}

func (m Model) streamBottomDockLayout(width int) (string, streamDockHitMap) {
	var dock []string
	lineOffset := 0
	hit := streamDockHitMap{
		jumpLine:    -1,
		slashStart:  -1,
		atStart:     -1,
		attachStart: -1,
		workerLine:  -1,
	}
	hoverCol := m.theme.HoverColor()
	hoverText := lipgloss.NewStyle().Foreground(hoverCol).Bold(true)
	hoverRail := lipgloss.NewStyle().Foreground(hoverCol).Render("▏")
	appendBlock := func(s string) {
		dock = append(dock, s)
		lineOffset += strings.Count(s, "\n") + 1
	}
	if !m.autoScroll && m.viewport.TotalLineCount() > m.viewport.Height {
		hit.jumpLine = lineOffset
		keyLbl := displayKey(m.keys.Merge().ScrollBottom)
		jumpLbl := fmt.Sprintf("↓ Jump to latest  %s", keyLbl)
		if m.streaming || m.localCmdRunning {
			jumpLbl = fmt.Sprintf("↓ New output  %s", keyLbl)
		}
		pillStyle := m.theme.JumpPill
		if m.hoveredTarget == "stream:jump-bottom" {
			pillStyle = pillStyle.Foreground(hoverCol).Bold(true)
		}
		pill := pillStyle.Render(jumpLbl)
		appendBlock(lipgloss.PlaceHorizontal(width, lipgloss.Center, pill))
	}
	if m.pendingApproval != nil {
		ap := m.pendingApproval
		rail := m.theme.BadgeWarn.Render("▎")
		var row1, row2 string
		actionsHint := m.theme.BadgeOK.Render("Enter/y Allow") + "   " + m.theme.MetaText.Render("Esc/n Deny")
		switch ap.Kind {
		case "write":
			row1 = fmt.Sprintf("  %s %s  %s  %s",
				rail,
				m.theme.BadgeWarn.Render("Write outside workspace"),
				lipgloss.NewStyle().Foreground(m.theme.Text).Bold(true).Render(truncateStr(ShortenLocalPath(ap.Path), maxInt(16, width-36))),
				m.theme.MetaText.Render(ap.Summary),
			)
			row2 = fmt.Sprintf("  %s %s", rail, actionsHint)
		case "read":
			row1 = fmt.Sprintf("  %s %s  %s",
				rail,
				m.theme.BadgeWarn.Render("Read outside workspace"),
				lipgloss.NewStyle().Foreground(m.theme.Text).Bold(true).Render(truncateStr(ShortenLocalPath(ap.Path), maxInt(16, width-32))),
			)
			row2 = fmt.Sprintf("  %s %s", rail, actionsHint)
		default:
			dirLbl := ShortenLocalPath(ap.Cwd)
			if dirLbl == "" {
				dirLbl = "local"
			}
			row1 = fmt.Sprintf("  %s %s  %s",
				rail,
				m.theme.BadgeCmd.Render("Local command ("+dirLbl+")"),
				lipgloss.NewStyle().Foreground(m.theme.Text).Bold(true).Render(truncateStr(ap.Command, maxInt(16, width-32))),
			)
			if badge := renderRiskBadge(m.theme, m.approvalRisk); badge != "" {
				row2 = fmt.Sprintf("  %s %s   %s", rail, badge, actionsHint)
			} else {
				row2 = fmt.Sprintf("  %s %s", rail, actionsHint)
			}
		}
		appendBlock(m.theme.RuleColored(maxInt(20, width-1), m.theme.Warning) + "\n" + row1 + "\n" + row2)
	}
	if m.pendingSecret != nil {
		appendBlock(renderSecretGuardBar(m.theme, m.pendingSecret, width))
	}
	if matches := MatchingSlashCommands(m.composer.Value()); len(matches) > 0 {
		sel := clampSlashIdx(m.slashIdx, len(matches))
		maxVisible := 5
		start := 0
		if sel >= maxVisible {
			start = sel - maxVisible + 1
		}
		end := minInt(len(matches), start+maxVisible)
		hit.slashStart = lineOffset + 1 // +1 skips the "Commands (...)" header line
		hit.slashIdx0 = start
		hit.slashCount = end - start
		rail := m.theme.BadgeInfo.Render("▎")
		var ac []string
		ac = append(ac, "  "+m.theme.MetaText.Render(fmt.Sprintf("Commands (%d/%d)   ↑↓ move   Tab/Enter select", sel+1, len(matches))))
		for i := start; i < end; i++ {
			sc := matches[i]
			cmdCol := fmt.Sprintf("%-14s", sc.Cmd)
			hint := truncateStr(sc.Hint, maxInt(14, width-22))
			isHovered := m.hoveredTarget == fmt.Sprintf("stream:slash:%d", i)
			if i == sel {
				hintStyle := lipgloss.NewStyle().Foreground(m.theme.Text).Bold(true)
				if isHovered {
					hintStyle = hoverText
				}
				ac = append(ac, "  "+rail+" "+m.theme.BadgeInfo.Render(cmdCol)+" "+hintStyle.Render(hint))
			} else if isHovered {
				ac = append(ac, "  "+hoverRail+" "+hoverText.Render(cmdCol)+" "+hoverText.Render(hint))
			} else {
				ac = append(ac, "    "+m.theme.BadgeInfo.Render(cmdCol)+" "+m.theme.MetaText.Render(hint))
			}
		}
		appendBlock(strings.Join(ac, "\n"))
	} else if _, _, _, atMatches := m.activeAtMatches(); len(atMatches) > 0 {
		sel := clampSlashIdx(m.atIdx, len(atMatches))
		maxVisible := 6
		start := 0
		if sel >= maxVisible {
			start = sel - maxVisible + 1
		}
		end := minInt(len(atMatches), start+maxVisible)
		hit.atStart = lineOffset + 1 // +1 skips the "Workspace files (...)" header line
		hit.atIdx0 = start
		hit.atCount = end - start
		rail := m.theme.BadgeInfo.Render("▎")
		var ac []string
		ac = append(ac, "  "+m.theme.MetaText.Render(fmt.Sprintf("Workspace files (%d/%d)   ↑↓ move   Tab/Enter attach", sel+1, len(atMatches))))
		for i := start; i < end; i++ {
			cand := atMatches[i]
			label := "@" + truncateStr(cand, maxInt(20, width-14))
			isHovered := m.hoveredTarget == fmt.Sprintf("stream:at:%d", i)
			if i == sel {
				lblStyle := lipgloss.NewStyle().Foreground(m.theme.Text).Bold(true)
				if isHovered {
					lblStyle = hoverText
				}
				ac = append(ac, "  "+rail+" "+lblStyle.Render(label))
			} else if isHovered {
				ac = append(ac, "  "+hoverRail+" "+hoverText.Render(label))
			} else {
				ac = append(ac, "    "+m.theme.MetaText.Render(label))
			}
		}
		appendBlock(strings.Join(ac, "\n"))
	}
	// Show stacked legacy rows ONLY for pending attachments not already represented by inline composer tokens.
	inlineArtIDs := make(map[string]bool, len(m.composerAttachments))
	inlineNames := make(map[string]bool, len(m.composerAttachments))
	for _, ca := range m.composerAttachments {
		if ca.Artifact != nil && ca.Artifact.ID != "" {
			inlineArtIDs[ca.Artifact.ID] = true
		}
		inlineNames[strings.ToLower(ca.Filename)] = true
	}
	var nonInlinePending []brain.Artifact
	for _, a := range m.pendingAttachments {
		if (a.ID != "" && inlineArtIDs[a.ID]) || inlineNames[strings.ToLower(a.Filename)] {
			continue
		}
		nonInlinePending = append(nonInlinePending, a)
	}
	if len(nonInlinePending) > 0 {
		hit.attachStart = lineOffset
		hit.attachCount = len(nonInlinePending)
		baseURL := ""
		if m.client != nil {
			baseURL = m.client.BaseURL
		}
		var rows []string
		for i, a := range nonInlinePending {
			isHovered := m.hoveredTarget == fmt.Sprintf("stream:attach:%d", i)
			chipText := RenderArtifactChip(baseURL, a)
			chip := m.theme.BadgeInfo.Render(chipText)
			removeBtn := m.theme.MetaText.Render("  ×")
			if isHovered {
				chip = hoverText.Render(chipText)
				removeBtn = lipgloss.NewStyle().Foreground(m.theme.Danger).Bold(true).Render("  ×")
			}
			hint := ""
			if i == len(nonInlinePending)-1 && m.composer.Value() == "" {
				hint = m.theme.MetaText.Render("  Backspace to remove")
			}
			rows = append(rows, "  "+chip+removeBtn+hint)
		}
		appendBlock(strings.Join(rows, "\n"))
	}
	if m.uploadingFiles > 0 && len(m.composerAttachments) == 0 {
		names := m.uploadingNames
		if len(names) == 0 {
			for i := 0; i < m.uploadingFiles; i++ {
				names = append(names, fmt.Sprintf("file-%d", i+1))
			}
		}
		var tokens []string
		baseIdx := len(m.pendingAttachments) + 1
		for i, name := range names {
			tokens = append(tokens, m.theme.RenderUploadingToken(baseIdx+i, name, m.animFrame))
		}
		appendBlock("  " + strings.Join(tokens, "  "))
	}
	if activeRuns := m.activeWorkerRuns(); len(activeRuns) > 0 {
		var stepMap map[string]brain.RunStep
		if m.status != nil {
			stepMap = m.status.ActiveRunSteps
		}
		if strip := RenderStreamWorkerStrip(m.theme, activeRuns, stepMap, m.animFrame, width, m.hoveredTarget == "stream:worker-strip", m.now()); strip != "" {
			hit.workerLine = lineOffset
			appendBlock(strip)
		}
	}
	ruleW := maxInt(20, width-1)
	if m.localCmdRunning {
		elapsed := ""
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].Role == "local_cmd" && !m.items[i].StartedAt.IsZero() {
				elapsed = FormatCompactElapsed(time.Since(m.items[i].StartedAt))
				break
			}
		}
		appendBlock(m.theme.OculusStatusRule(ruleW, m.animFrame, "Running command", elapsed, m.theme.Command, true))
	} else if m.streaming {
		phase := m.activeStreamPhase()
		accent := m.theme.Accent
		if strings.TrimSpace(m.streamStatusMessage) != "" {
			phase = strings.TrimSpace(m.streamStatusMessage)
			accent = m.theme.Warning
		}
		elapsed := ""
		if !m.streamStart.IsZero() {
			elapsed = FormatCompactElapsed(time.Since(m.streamStart))
		}
		appendBlock(m.theme.OculusStatusRule(ruleW, m.animFrame, phase, elapsed, accent, true))
	} else if m.uploadingFiles > 0 {
		uploadPhase := fmt.Sprintf("Uploading %d files", m.uploadingFiles)
		if m.pendingSubmit {
			uploadPhase = "Sending once upload finishes"
		} else if len(m.uploadingNames) == 1 {
			uploadPhase = "Uploading " + m.uploadingNames[0]
		} else if m.uploadingFiles == 1 && len(m.uploadingNames) > 0 {
			uploadPhase = "Uploading " + m.uploadingNames[0]
		}
		elapsed := ""
		if !m.uploadStart.IsZero() {
			elapsed = FormatCompactElapsed(time.Since(m.uploadStart))
		}
		appendBlock(m.theme.OculusStatusRule(ruleW, m.animFrame, uploadPhase, elapsed, m.theme.Accent, true))
	} else {
		switch m.composerMode {
		case modeQuestion:
			appendBlock(m.theme.RuleColored(ruleW, m.theme.Warning))
		case modeCommand:
			appendBlock(m.theme.RuleColored(ruleW, m.theme.Command))
		default:
			appendBlock(m.theme.Rule(ruleW))
		}
	}
	appendBlock(renderComposerWithGhostAndAttachments(m.composer, m.theme, m.ghostSuffix, width, m.composerMode, m.composerAttachments, m.armedDeleteAttID, m.animFrame))
	if m.composerMode == modeCommand && m.cmdRiskPreview != nil && strings.TrimSpace(m.composer.Value()) != "" {
		if badge := renderRiskBadge(m.theme, m.cmdRiskPreview); badge != "" {
			appendBlock("  " + badge)
		}
	}
	return strings.Join(dock, "\n"), hit
}

func (m Model) isItemExpanded(idx int) bool {
	if m.expandedTools != nil {
		if v, ok := m.expandedTools[idx]; ok {
			return v
		}
	}
	return m.toolsExpanded
}

func (m *Model) toggleItemExpanded(idx int) {
	if m.expandedTools == nil {
		m.expandedTools = make(map[int]bool)
	}
	m.expandedTools[idx] = !m.isItemExpanded(idx)
}

func (m Model) isLiveToolExpanded(itemIdx, toolIdx int) bool {
	if m.expandedLiveTools != nil {
		if v, ok := m.expandedLiveTools[fmt.Sprintf("%d:%d", itemIdx, toolIdx)]; ok {
			return v
		}
	}
	return m.isItemExpanded(itemIdx)
}

func (m *Model) toggleLiveToolExpanded(itemIdx, toolIdx int) {
	if m.expandedLiveTools == nil {
		m.expandedLiveTools = make(map[string]bool)
	}
	key := fmt.Sprintf("%d:%d", itemIdx, toolIdx)
	m.expandedLiveTools[key] = !m.isLiveToolExpanded(itemIdx, toolIdx)
}

func (m Model) isItemThinkingExpanded(idx int) bool {
	if m.expandedThinking != nil {
		if v, ok := m.expandedThinking[idx]; ok {
			return v
		}
	}
	if idx >= 0 && idx < len(m.items) {
		it := m.items[idx]
		inThinkingPhase := it.Streaming && strings.TrimSpace(it.Text) == "" && len(it.ToolTraces) == 0
		if !inThinkingPhase && strings.TrimSpace(it.Thinking) != "" {
			w := m.width
			if w <= 0 {
				w = 80
			}
			contentW := maxInt(20, maxInt(30, w-2)-4)
			if len(wrapPlainLines(strings.TrimSpace(it.Thinking), contentW)) <= 6 {
				return true
			}
		}
	}
	return m.toolsExpanded
}

func (m *Model) toggleItemThinkingExpanded(idx int) {
	if m.expandedThinking == nil {
		m.expandedThinking = make(map[int]bool)
	}
	m.expandedThinking[idx] = !m.isItemThinkingExpanded(idx)
}

func (m Model) isItemMemoriesExpanded(idx int) bool {
	if m.expandedMemories != nil {
		if v, ok := m.expandedMemories[idx]; ok {
			return v
		}
	}
	return m.toolsExpanded
}

func (m *Model) toggleItemMemoriesExpanded(idx int) {
	if m.expandedMemories == nil {
		m.expandedMemories = make(map[int]bool)
	}
	m.expandedMemories[idx] = !m.isItemMemoriesExpanded(idx)
}

func (m *Model) toggleAllToolsExpanded() {
	m.toolsExpanded = !m.toolsExpanded
	m.expandedTools = nil
	m.expandedLiveTools = nil
	m.expandedThinking = nil
	m.expandedMemories = nil
}

func (m *Model) refreshViewportContent() {
	w := m.width
	if w <= 0 {
		w = 80
	}
	if len(m.items) == 0 {
		docW := maxInt(24, w-2)
		vpH := m.viewport.Height
		if vpH <= 0 {
			vpH = maxInt(12, m.height-6)
		}
		doc := RenderEmptyCanvasEmblem(m.theme, docW, vpH, m.animFrame, m.project, m.inboxWaitingCount(), m.streaming, m.keys)
		m.streamToolLines = nil
		m.streamTurnLines = nil
		m.streamDocLines = strings.Split(doc, "\n")
		m.streamLinks = nil
		m.viewport.SetContent(doc)
		m.viewport.GotoTop()
		return
	}
	liveStats := ""
	if m.streaming {
		liveStats = FormatLiveSpeed(m.streamStart, m.streamTTFTMs, m.streamTokSec, m.streamApproxTk)
	}
	baseURL := ""
	if m.client != nil {
		baseURL = m.client.BaseURL
	}
	spinGlyph := OculusArcSpinner(m.animFrame)
	doc, toolZones, turnLines := RenderStreamDocumentWithLiveTools(m.theme, m.items, w, m.toolsExpanded, m.expandedTools, m.expandedLiveTools, m.expandedThinking, m.expandedMemories, spinGlyph, liveStats, m.project, baseURL, m.pinnedDir, m.hoveredTarget, m.keys)
	m.streamToolLines = toolZones
	m.streamTurnLines = turnLines
	m.streamLinks = ExtractRenderedLinks(doc, baseURL, m.pinnedDir)
	if strings.HasPrefix(m.hoveredTarget, "stream:link:") {
		if idx, err := strconv.Atoi(strings.TrimPrefix(m.hoveredTarget, "stream:link:")); err == nil && idx >= 0 && idx < len(m.streamLinks) {
			doc = highlightHoveredLinkLine(doc, m.streamLinks[idx], m.theme)
		}
	}
	m.streamDocLines = strings.Split(doc, "\n")
	m.viewport.SetContent(doc)
	if m.autoScroll {
		m.viewport.GotoBottom()
	}
}

func highlightHoveredLinkLine(doc string, lh LinkHit, theme Theme) string {
	lines := strings.Split(doc, "\n")
	if lh.Line < 0 || lh.Line >= len(lines) {
		return doc
	}
	line := lines[lh.Line]
	lineW := ansi.StringWidth(line)
	c1 := maxInt(0, minInt(lh.StartCol, lineW))
	c2 := maxInt(c1, minInt(lh.EndCol, lineW))
	if c2 <= c1 {
		return doc
	}
	hoverStyle := lipgloss.NewStyle().Foreground(theme.HoverColor()).Underline(true).Bold(true)
	lines[lh.Line] = ansi.Cut(line, 0, c1) + hoverStyle.Render(ansi.Strip(ansi.Cut(line, c1, c2))) + ansi.Cut(line, c2, lineW)
	return strings.Join(lines, "\n")
}

func (m Model) peekTopY(h int) int {
	w := m.width
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}
	topBarH := m.bodyTopY()
	footerH := lipgloss.Height(m.renderPiFooter(w))
	bodyH := maxInt(1, h-topBarH-footerH)
	peekH := maxInt(6, minInt(maxInt(6, bodyH-4), (bodyH*38)/100))
	vpH := maxInt(3, bodyH-peekH-1)
	return topBarH + vpH + 1 // +1 breathing blank line above amber hairline
}

func (m Model) extractActiveSelection(w, h int) string {
	switch m.selection.View {
	case "stream":
		return ExtractSelectionText(m.streamDocLines, m.selection)
	case "peek":
		topBarH := m.bodyTopY()
		footerH := lipgloss.Height(m.renderPiFooter(w))
		bodyH := maxInt(1, h-topBarH-footerH)
		peekH := maxInt(6, minInt(maxInt(6, bodyH-4), (bodyH*38)/100))
		sheet := RenderPeekDockedSheet(m.theme, &m.peek, m.project, w, peekH, m.animFrame)
		lines := strings.Split(sheet, "\n")
		if len(lines) > 2 {
			return ExtractSelectionText(lines[1:len(lines)-1], m.selection)
		}
		return ""
	case "inbox":
		topBarH := m.bodyTopY()
		footerH := lipgloss.Height(m.renderPiFooter(w))
		bodyH := maxInt(1, h-topBarH-footerH)
		body := RenderInboxView(m.theme, &m.inbox, w, bodyH, m.keys)
		return ExtractSelectionText(strings.Split(body, "\n"), m.selection)
	case "projects":
		topBarH := m.bodyTopY()
		footerH := lipgloss.Height(m.renderPiFooter(w))
		bodyH := maxInt(1, h-topBarH-footerH)
		var recent []brain.Run
		if m.status != nil {
			recent = m.status.RecentRuns
		}
		body := RenderProjectsView(m.theme, &m.projects, recent, w, bodyH, m.keys)
		return ExtractSelectionText(strings.Split(body, "\n"), m.selection)
	default:
		return ""
	}
}

func (m Model) openClickedLink(lh LinkHit) (tea.Model, tea.Cmd) {
	m.haptics.TriggerClick()
	switch lh.Kind {
	case "artifact":
		if m.client == nil {
			m.notice = "offline: cannot download artifact"
			return m, nil
		}
		client := m.client
		artID := lh.Target
		hintName := lh.Label
		if strings.HasPrefix(hintName, "artifact://") || strings.Contains(hintName, "/api/v1/artifacts/") {
			hintName = ""
		}
		m.notice = "downloading artifact"
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			dest := ""
			if hintName != "" {
				dest = UniqueDownloadDest(hintName)
			} else {
				dest = UniqueDownloadDest("artifact-" + artID)
			}
			saved, _, err := client.DownloadArtifact(ctx, artID, dest)
			if err != nil {
				return linkOpenedMsg{label: filepath.Base(dest), err: err}
			}
			if openErr := openLocalTargetFn(saved); openErr != nil {
				return linkOpenedMsg{label: filepath.Base(saved), err: openErr}
			}
			return linkOpenedMsg{label: filepath.Base(saved)}
		}
	case "file":
		target := lh.Target
		lbl := filepath.Base(target)
		return m, func() tea.Msg {
			err := openLocalTargetFn(target)
			return linkOpenedMsg{label: lbl, err: err}
		}
	case "url":
		target := lh.Target
		lbl := truncateStr(target, 40)
		return m, func() tea.Msg {
			err := openLocalTargetFn(target)
			return linkOpenedMsg{label: lbl, err: err}
		}
	}
	return m, nil
}

// renderBaseView draws the active workspace view (Stream, Side-Peek, Inbox, or Projects)
// so overlays can composite centered Monolithic Basalt modals over a dimmed live backdrop.
func (m Model) renderBaseView(w, h int) string {
	topBar := m.renderTopBar(w)
	if m.activeTab != TabStream {
		if nowBar := m.renderNowRunningBar(w); nowBar != "" {
			topBar = topBar + "\n" + nowBar
		}
	}
	footer := m.renderPiFooter(w)
	topBarH := lipgloss.Height(topBar)
	footerH := lipgloss.Height(footer)
	bodyH := maxInt(1, h-topBarH-footerH)
	clampBody := func(s string) string {
		return lipgloss.NewStyle().Width(w).Height(bodyH).MaxHeight(bodyH).Render(s)
	}

	if m.peek.Open {
		peekH := maxInt(6, minInt(maxInt(6, bodyH-4), (bodyH*38)/100))
		vp := m.viewport
		vp.Height = maxInt(3, bodyH-peekH-1) // reserve 1 breathing line above amber hairline
		if m.autoScroll {
			vp.GotoBottom()
		}
		sheet := RenderPeekDockedSheet(m.theme, &m.peek, m.project, w, peekH, m.animFrame)
		if m.selection.IsNonEmpty() && m.selection.View == "peek" {
			sheet = ApplySelectionHighlight(sheet, maxInt(0, m.peek.Scroll-1), m.selection, m.theme.Light)
		}
		body := vp.View() + "\n\n" + sheet
		return lipgloss.JoinVertical(lipgloss.Left, topBar, clampBody(body), footer)
	}

	switch m.activeTab {
	case TabInbox:
		body := RenderInboxViewWithHover(m.theme, &m.inbox, w, bodyH, m.hoveredTarget, m.keys)
		if m.selection.IsNonEmpty() && m.selection.View == "inbox" {
			body = ApplySelectionHighlight(body, 0, m.selection, m.theme.Light)
		}
		return lipgloss.JoinVertical(lipgloss.Left, topBar, clampBody(body), footer)

	case TabProjects:
		var recent []brain.Run
		if m.status != nil {
			recent = m.status.RecentRuns
		}
		body := RenderProjectsView(m.theme, &m.projects, recent, w, bodyH, m.keys)
		if m.selection.IsNonEmpty() && m.selection.View == "projects" {
			body = ApplySelectionHighlight(body, 0, m.selection, m.theme.Light)
		}
		return lipgloss.JoinVertical(lipgloss.Left, topBar, clampBody(body), footer)

	default:
		bottomDock := m.renderStreamBottomDock(w)
		bottomDockLines := lipgloss.Height(bottomDock)
		vp := m.viewport
		vp.Height = maxInt(3, bodyH-bottomDockLines)
		if m.autoScroll {
			vp.GotoBottom()
		}
		vpRendered := vp.View()
		if m.selection.IsNonEmpty() && m.selection.View == "stream" {
			vpRendered = ApplySelectionHighlight(vpRendered, vp.YOffset, m.selection, m.theme.Light)
		}
		body := vpRendered + "\n" + bottomDock
		return lipgloss.JoinVertical(lipgloss.Left, topBar, clampBody(body), footer)
	}
}

// View renders the complete Pantheon interface.
func (m Model) View() string {
	w := m.width
	h := m.height
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}

	if m.bootSplashActive {
		return RenderBootSplashScreen(m.theme, w, h, m.animFrame, m.bootSplashProgress(), m.bootSplashStatusLine())
	}
	if m.sanctuaryActive {
		return RenderSanctuaryScreen(m.theme, w, h, m.animFrame, m.sanctuaryWorkerLine(), m.inboxWaitingCount())
	}

	base := m.renderBaseView(w, h)
	if m.workers.Open {
		box, _ := RenderWorkersBox(m.theme, &m.workers, m.animFrame, w, h, m.hoveredTarget, m.now())
		return CompositeOverlay(base, box, w, h, m.theme.Light)
	}
	if m.palette.Open {
		box := RenderPaletteBox(m.theme, &m.palette, w, h, m.hoveredTarget)
		return CompositeOverlay(base, box, w, h, m.theme.Light)
	}
	if m.shortcutsOpen {
		box, _ := RenderShortcutsBox(m.theme, m.keys, m.configPath, w, h, m.shortcutsScroll)
		return CompositeOverlay(base, box, w, h, m.theme.Light)
	}
	if m.usageOpen {
		var quotas []usage.PlanQuota
		var ledger []TankUsageLedger
		if m.status != nil {
			quotas = m.status.Quotas
			ledger = m.status.Usage
		}
		box, _ := RenderUsageBox(m.theme, quotas, ledger, m.refreshingQ, w, h, m.usageScroll)
		return CompositeOverlay(base, box, w, h, m.theme.Light)
	}
	return base
}

func (m Model) hasActiveRuns() bool {
	if len(m.activeWorkerRuns()) > 0 {
		return true
	}
	return m.status != nil && m.status.ActiveRuns > 0
}

func (m Model) inboxWaitingCount() int {
	n := len(m.inbox.Cards)
	if m.status != nil && m.status.InboxOpenCount > n {
		n = m.status.InboxOpenCount
	}
	return n
}

func (m Model) emptyCanvasVisible() bool {
	return m.activeTab == TabStream && len(m.items) == 0 && !m.palette.Open && !m.usageOpen && !m.shortcutsOpen && !m.peek.Open && !m.workers.Open && !m.bootSplashActive && !m.sanctuaryActive
}

func (m *Model) trackBgFetch(cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	m.bgFetching++
	if m.bgFetching == 1 && !m.streaming && !m.localCmdRunning && !m.peek.Streaming {
		return batchNonNil(cmd, m.ensureAnimTick())
	}
	return cmd
}

func (m Model) renderTopBar(width int) string {
	left, right, _ := m.topBarLayout(width)
	pad := maxInt(1, width-lipgloss.Width(left)-lipgloss.Width(right)-1)
	ruleW := maxInt(20, width-1)
	rule := m.theme.Rule(ruleW)
	if m.bgFetching > 0 || m.refreshingQ {
		rule = m.theme.ShimmerRule(ruleW, m.animFrame, m.theme.Accent)
	}
	return left + strings.Repeat(" ", pad) + right + "\n" + rule
}

// renderNowRunningBar returns a compact 1-line bar ONLY when background runs are active (empty at 0 active runs).
func (m Model) renderNowRunningBar(width int) string {
	if m.status == nil || m.status.ActiveRuns <= 0 {
		return ""
	}
	var active *brain.Run
	for i := range m.status.RecentRuns {
		r := &m.status.RecentRuns[i]
		if r.Status == "running" || r.Status == "queued" {
			active = r
			break
		}
	}
	if active == nil {
		return ""
	}
	phase := active.Status
	elapsed := time.Since(active.StartedAt).Round(time.Second)
	model := shortName(active.Model)
	if st, ok := m.status.ActiveRunSteps[active.ID]; ok {
		if st.Phase != "" {
			phase = st.Phase
		}
		if st.Model != "" {
			model = shortName(st.Model)
		}
	}
	left := m.theme.RenderMicroBeam(m.animFrame, m.theme.Accent, true) + " " +
		m.theme.BadgeInfo.Render("Now running") + " " +
		m.theme.AsstLabel.Render(active.ProjectID) + " " +
		m.theme.MetaText.Render(fmt.Sprintf("[%s  %s  %s]", phase, model, elapsed))
	right := m.theme.MetaText.Render(fmt.Sprintf("/steps %s   /steer <msg>", truncateStr(active.ID, 10)))
	pad := maxInt(1, width-lipgloss.Width(left)-lipgloss.Width(right)-1)
	if lipgloss.Width(left)+lipgloss.Width(right)+2 > width {
		return left
	}
	return left + strings.Repeat(" ", pad) + right
}

func (m Model) renderPiFooter(width int) string {
	innerW := maxInt(24, width-2)

	// --- Line 1: left = mounted project (foreground-only bold cyan, omitted when global) + pinned dir/branch ---
	scopeName := ""
	scopeBranch := ""
	brainScope := ""
	if m.project != "" {
		scopeName = m.project
		if m.projects.Detail != nil && m.projects.Detail.Project.ID == m.project && m.projects.Detail.Project.DefaultBranch != "" {
			scopeBranch = m.projects.Detail.Project.DefaultBranch
		}
		brainScope = m.project
	} else if m.pinnedDir != "" {
		scopeBranch = DetectLocalGitBranch(m.pinnedDir)
	}

	inboxN := len(m.inbox.Cards)
	runsN := 0
	if m.status != nil {
		if m.status.InboxOpenCount > inboxN {
			inboxN = m.status.InboxOpenCount
		}
		runsN = m.status.ActiveRuns
	}

	var right1Parts []string
	if m.exitArmed && m.exitHint != "" {
		right1Parts = append(right1Parts, m.theme.BadgeWarn.Render(m.exitHint))
	} else {
		if inboxN > 0 {
			right1Parts = append(right1Parts, m.theme.AmberPill.Render(fmt.Sprintf("%d waiting", inboxN)))
		}
		if runsN > 0 {
			right1Parts = append(right1Parts, m.theme.CyanPill.Render(fmt.Sprintf("%d running", runsN)))
		}
	}
	connDot := m.theme.MetaText.Render("○")
	if m.status != nil {
		connDot = m.theme.MemoryLine.Render("●")
	}
	brainText := "brain"
	if brainScope != "" {
		brainText = "brain " + brainScope
	}
	brainLabel := connDot + " " + m.theme.MetaText.Render(brainText)
	if m.activeTab == TabStream && m.ghostSuffix != "" && !m.exitArmed {
		brainLabel = m.theme.KeyCap.Render("Tab") + " " + m.theme.MetaText.Render("word") + "  " +
			m.theme.KeyCap.Render("→") + " " + m.theme.MetaText.Render("all") + "  " +
			m.theme.KeyCap.Render("Esc")
	}
	right1Full := strings.Join(append(append([]string(nil), right1Parts...), brainLabel), "  ")
	right1Compact := strings.Join(right1Parts, "  ")

	pinnedShort := ShortenLocalPath(m.pinnedDir)
	var extraParts []string
	if pinnedShort != "" {
		extraParts = append(extraParts, "local: "+pinnedShort)
	}
	if scopeBranch != "" {
		extraParts = append(extraParts, "⎇ "+scopeBranch)
	}
	var leftSegments []string
	if scopeName != "" {
		leftSegments = append(leftSegments, m.theme.ScopePillMounted.Render(scopeName))
	}
	if len(extraParts) > 0 {
		leftSegments = append(leftSegments, m.theme.MetaText.Render(strings.Join(extraParts, "  ")))
	}
	if len(leftSegments) == 0 {
		leftSegments = append(leftSegments, m.theme.MetaText.Render("cluster"))
	}
	line1Left := strings.Join(leftSegments, "  ")
	right1 := right1Full
	if lipgloss.Width(line1Left)+lipgloss.Width(right1)+2 > innerW {
		right1 = right1Compact
	}
	if lipgloss.Width(line1Left)+lipgloss.Width(right1)+2 > innerW {
		maxLeft := maxInt(10, innerW-lipgloss.Width(right1)-2)
		if scopeName != "" {
			line1Left = m.theme.ScopePillMounted.Render(truncateStr(scopeName, maxLeft))
		} else if len(extraParts) > 0 {
			line1Left = m.theme.MetaText.Render(truncateStr(strings.Join(extraParts, "  "), maxLeft))
		}
	}
	pad1 := maxInt(1, innerW-lipgloss.Width(line1Left)-lipgloss.Width(right1))
	line1 := line1Left + strings.Repeat(" ", pad1) + right1

	// --- Line 2: left = model + tier + 8-cell ▰/▱ quota gauge, right = speed + ctx gauge ---
	modelLabel := "connecting"
	tier := ""
	var matchedTank *EnrichedTank
	var matchedQuota *usage.PlanQuota

	if m.status != nil {
		modelLabel = shortName(m.status.ForegroundModel)
		for i := range m.status.Tanks {
			if m.status.Tanks[i].LogicalModel == m.status.ForegroundModel {
				matchedTank = &m.status.Tanks[i]
				tier = matchedTank.CostTier
				break
			}
		}
		if matchedTank != nil && matchedTank.Pool != "" {
			for i := range m.status.Quotas {
				if m.status.Quotas[i].Pool == matchedTank.Pool {
					matchedQuota = &m.status.Quotas[i]
					break
				}
			}
		}
	}

	// Hide quota gauge cleanly if unconfigured or stale >30m.
	showQuota := false
	var quotaUsedPct float64
	var quotaWinLbl string
	var quotaReset string
	if matchedTank != nil && matchedTank.Pool != "" {
		showQuota = true
		quotaUsedPct = 100 - matchedTank.RemainingPct
		quotaWinLbl = "5h"
		if len(matchedTank.Windows) > 0 && matchedTank.Windows[0].Label != "" {
			quotaWinLbl = matchedTank.Windows[0].Label
		}
		quotaReset = FormatCountdown(matchedTank.ResetAt)
		if matchedQuota != nil {
			if matchedQuota.Status == usage.StatusUnconfigured {
				showQuota = false
			} else if matchedQuota.LastOKAt != nil && time.Since(*matchedQuota.LastOKAt) > 30*time.Minute {
				showQuota = false
			} else if matchedQuota.Stale && matchedQuota.LastOKAt == nil {
				showQuota = false
			}
		}
	}

	speedStr := ""
	if m.streaming {
		speedStr = FormatLiveSpeed(m.streamStart, m.streamTTFTMs, m.streamTokSec, m.streamApproxTk)
	} else if m.lastTokSec > 0 {
		speedStr = fmt.Sprintf("%.1f t/s  %.2fs", m.lastTokSec, float64(m.lastTTFTMs)/1000.0)
	}

	// Context gauge from last turn input tokens or compiled context packet against 128k window.
	ctxTokens := 0
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].InputTokens > 0 {
			ctxTokens = m.items[i].InputTokens
			break
		}
	}
	if ctxTokens == 0 && m.projects.Detail != nil && m.projects.Detail.CompiledContext != nil {
		ctxTokens = m.projects.Detail.CompiledContext.TokenCount
	}
	ctxPct := (float64(ctxTokens) / 128000.0) * 100.0
	if ctxPct > 100 {
		ctxPct = 100
	}

	buildLine2 := func(gaugeCells int, showCtx bool, showReset bool) (string, string) {
		mPart := m.theme.AsstLabel.Render(modelLabel)
		if tier != "" {
			mPart += "  " + m.theme.MetaText.Render(tier)
		}
		if showQuota {
			g := m.theme.RenderSegmentedGauge(quotaUsedPct, gaugeCells)
			qTxt := fmt.Sprintf("  %s %s %.0f%%", m.theme.MetaText.Render(quotaWinLbl), g, 100-quotaUsedPct)
			if showReset && quotaReset != "" {
				qTxt += m.theme.MetaText.Render("  " + quotaReset)
			}
			mPart += qTxt
		}
		var rParts []string
		if speedStr != "" {
			rParts = append(rParts, m.theme.MetaText.Render(speedStr))
		}
		if showCtx {
			if width >= 76 {
				rParts = append(rParts, m.theme.MetaText.Render("ctx ")+m.theme.RenderContextMeter(ctxPct)+m.theme.MetaText.Render(fmt.Sprintf(" %.0f%%", ctxPct)))
			} else {
				rParts = append(rParts, m.theme.MetaText.Render(fmt.Sprintf("ctx %.0f%%", ctxPct)))
			}
		}
		return mPart, strings.Join(rParts, "  ")
	}

	l2, r2 := buildLine2(8, true, true)
	if lipgloss.Width(l2)+lipgloss.Width(r2)+2 > innerW {
		l2, r2 = buildLine2(6, true, false)
	}
	if lipgloss.Width(l2)+lipgloss.Width(r2)+2 > innerW {
		l2, r2 = buildLine2(4, false, false)
	}
	if lipgloss.Width(l2)+lipgloss.Width(r2)+2 > innerW {
		r2 = ""
	}
	pad2 := maxInt(1, innerW-lipgloss.Width(l2)-lipgloss.Width(r2))
	line2 := l2 + strings.Repeat(" ", pad2) + r2

	footerRule := m.theme.Rule(maxInt(20, width))
	if m.activeTab == TabStream {
		switch m.composerMode {
		case modeQuestion:
			footerRule = m.theme.RuleColored(maxInt(20, width), m.theme.Warning)
		case modeCommand:
			footerRule = m.theme.RuleColored(maxInt(20, width), m.theme.Command)
		}
	}
	return footerRule + "\n" + m.theme.FooterStyle.Render(line1+"\n"+line2)
}

// --- Async commands ---

func (m Model) cmdFetchStatus() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		st, err := m.client.FetchStatus(ctx)
		return statusMsg{status: st, err: err}
	}
}

func (m Model) cmdFetchEvents() tea.Cmd {
	proj := m.project
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		evs, err := m.client.FetchEvents(ctx, proj)
		return eventsMsg{events: evs, err: err}
	}
}

func (m Model) cmdFetchInbox() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cards, err := m.client.FetchInbox(ctx)
		return inboxMsg{cards: cards, err: err}
	}
}

func (m Model) cmdFetchArtifact(id string, inspect bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		b, err := m.client.FetchArtifact(ctx, id)
		return artifactMsg{id: id, bundle: b, inspect: inspect, err: err}
	}
}

func (m Model) cmdDecideInbox(taskID, choice string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := m.client.DecideInbox(ctx, taskID, choice, "")
		return actionNoteMsg{note: "decided " + choice, err: err}
	}
}

func (m Model) cmdFetchProjects() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		projs, err := m.client.FetchProjects(ctx)
		if err != nil {
			return projectsMsg{err: err}
		}
		claims, _ := m.client.FetchClaims(ctx, "")
		return projectsMsg{projects: projs, claims: claims}
	}
}

func (m Model) cmdFetchProjectDetail(projectID string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		d, err := m.client.FetchProjectDetail(ctx, projectID)
		var steps []brain.RunStep
		if err == nil && d != nil && len(d.Runs) > 0 {
			steps, _, _ = m.client.FetchRunSteps(ctx, d.Runs[0].ID)
		}
		return projectDetailMsg{detail: d, stepRail: steps, err: err}
	}
}

func (m Model) cmdFetchRunSteps(runID string) tea.Cmd {
	return func() tea.Msg {
		if m.client == nil {
			return runStepsMsg{runID: runID}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		steps, _, err := m.client.FetchRunSteps(ctx, runID)
		return runStepsMsg{runID: runID, steps: steps, err: err}
	}
}

func (m Model) cmdAuditInbox(taskID string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		rep, err := m.client.AuditInbox(ctx, taskID)
		if err != nil {
			return actionNoteMsg{err: err}
		}
		status := "CLEAN"
		if !rep.Clean {
			status = fmt.Sprintf("%d blocker(s)", len(rep.Blockers))
		}
		return actionNoteMsg{note: fmt.Sprintf("audit %s (%s): %s", status, shortName(rep.Model), truncateStr(rep.Summary, 60))}
	}
}

func (m Model) cmdSteerRun(runID, message string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		st, err := m.client.SteerRun(ctx, runID, message)
		if err != nil {
			return actionNoteMsg{err: err}
		}
		return actionNoteMsg{note: fmt.Sprintf("steered %s: %s", truncateStr(runID, 10), truncateStr(st.Message, 50))}
	}
}

func (m Model) cmdShowSteps(runID string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		steps, steers, err := m.client.FetchRunSteps(ctx, runID)
		if err != nil {
			return systemDumpMsg{err: err}
		}
		var lines []string
		lines = append(lines, fmt.Sprintf("Step Rail for run %s (%d steps):", runID, len(steps)))
		for _, st := range steps {
			mark := "●"
			if st.Status == "done" {
				mark = "✓"
			} else if st.Status == "failed" {
				mark = "✗"
			}
			line := fmt.Sprintf("  %s [%s] %s (%dms)", mark, st.Phase, st.StepName, st.ElapsedMs)
			if st.Model != "" {
				line += fmt.Sprintf("  %s / %s", st.Role, shortName(st.Model))
				if st.RouteReason != "" {
					line += fmt.Sprintf(" (%s)", st.RouteReason)
				}
			}
			lines = append(lines, line)
			if st.Summary != "" {
				lines = append(lines, "      "+st.Summary)
			}
		}
		for _, sr := range steers {
			state := "queued"
			if sr.AppliedAt != nil {
				state = "applied"
			}
			lines = append(lines, fmt.Sprintf("  [steer:%s] %s", state, sr.Message))
		}
		return systemDumpMsg{text: strings.Join(lines, "\n")}
	}
}

func (m Model) cmdShowPolicy(projectID string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		pols, err := m.client.FetchPolicies(ctx, projectID)
		if err != nil {
			return systemDumpMsg{err: err}
		}
		var lines []string
		scope := "global"
		if projectID != "" {
			scope = "project:" + projectID
		}
		lines = append(lines, fmt.Sprintf("5-Role Model Policy (%s):", scope))
		for _, p := range pols {
			st := "on"
			if !p.Enabled {
				st = "opt-in/off"
			}
			lines = append(lines, fmt.Sprintf("  %-6s [%-10s] %s", p.Role, st, p.PrimaryModel))
		}
		return systemDumpMsg{text: strings.Join(lines, "\n")}
	}
}

func (m Model) cmdShowScoreboard() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		rows, err := m.client.FetchScoreboard(ctx)
		if err != nil {
			return systemDumpMsg{err: err}
		}
		if len(rows) == 0 {
			return systemDumpMsg{text: "Scoreboard is empty."}
		}
		var lines []string
		lines = append(lines, "Personal Scoreboard (role / model):")
		for _, r := range rows {
			lines = append(lines, fmt.Sprintf("  %-6s %-26s runs=%-3d pass=%3.0f%% tok/s=%5.1f wins=%d spend=$%.4f saved=$%.4f",
				r.Role, shortName(r.Model), r.Runs, r.PassRate, r.AvgTokPerSec, r.CompareWins, r.ActualSpendUSD, r.SavingsUSD))
		}
		return systemDumpMsg{text: strings.Join(lines, "\n")}
	}
}

func parseSteerArgs(rest string, st *StatusPayload) (string, string) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", ""
	}
	parts := strings.SplitN(rest, " ", 2)
	// If first token matches an active run ID (or looks like a ULID), use it directly.
	if st != nil {
		var activeIDs []string
		for _, r := range st.RecentRuns {
			if r.Status == "running" || r.Status == "queued" {
				activeIDs = append(activeIDs, r.ID)
				if r.ID == parts[0] && len(parts) == 2 {
					return parts[0], strings.TrimSpace(parts[1])
				}
			}
		}
		if len(activeIDs) == 1 {
			return activeIDs[0], rest
		}
	}
	if len(parts) == 2 {
		return parts[0], strings.TrimSpace(parts[1])
	}
	return "", ""
}

func (m Model) cmdSelectModel(model string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := m.client.SelectModel(ctx, model)
		return actionNoteMsg{note: "voice -> " + model, err: err}
	}
}

func (m Model) cmdRefreshQuotas() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		q, err := m.client.RefreshQuotas(ctx)
		return quotasRefreshedMsg{quotas: q, err: err}
	}
}

func (m Model) cmdCancelRun(runID string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := m.client.CancelRun(ctx, runID)
		return actionNoteMsg{note: "cancelled run " + runID, err: err}
	}
}

func (m Model) cmdCreateSpark(idea string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		t, err := m.client.CreateSpark(ctx, idea)
		if err != nil {
			return actionNoteMsg{err: err}
		}
		return actionNoteMsg{note: "spark created: " + t.ProjectID}
	}
}

func (m Model) cmdStartRun(projectID, brief string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		r, err := m.client.StartRun(ctx, projectID, brief)
		if err != nil {
			return actionNoteMsg{err: err}
		}
		return actionNoteMsg{note: "run started: " + r.ID}
	}
}

func (m Model) cmdCompare(modelA, modelB, prompt string) tea.Cmd {
	proj := m.project
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		res, err := m.client.CompareModels(ctx, proj, modelA, modelB, prompt)
		return compareDoneMsg{res: res, err: err}
	}
}

func (m Model) cmdRecallBrain(query string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		claims, err := m.client.RecallClaims(ctx, query)
		if err != nil {
			return actionNoteMsg{err: err}
		}
		if len(claims) == 0 {
			return actionNoteMsg{note: "brain recall: 0 matches"}
		}
		return actionNoteMsg{note: fmt.Sprintf("brain recall: %d claims (top: %s)", len(claims), truncateStr(claims[0].Statement, 60))}
	}
}

func (m Model) cmdUploadFiles(paths []string) tea.Cmd {
	proj := m.project
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		var uploaded []brain.Artifact
		for _, p := range paths {
			art, err := m.client.UploadArtifact(ctx, p, proj)
			if err != nil {
				return filesUploadedMsg{err: err}
			}
			uploaded = append(uploaded, *art)
		}
		return filesUploadedMsg{artifacts: uploaded}
	}
}

func (m Model) cmdDownloadArtifact(id, dest string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		saved, n, err := m.client.DownloadArtifact(ctx, id, dest)
		if err != nil {
			return actionNoteMsg{err: err}
		}
		return actionNoteMsg{note: fmt.Sprintf("downloaded %s (%s)", saved, FormatBytes(n))}
	}
}

func readNextStreamChunk(ch <-chan SSEChunk) tea.Cmd {
	return func() tea.Msg {
		chunk, ok := <-ch
		if !ok {
			return streamChunkMsg{}
		}
		return streamChunkMsg{chunk: chunk, ch: ch}
	}
}

func readNextPeekChunk(ch <-chan SSEChunk) tea.Cmd {
	return func() tea.Msg {
		chunk, ok := <-ch
		if !ok {
			return peekChunkMsg{}
		}
		return peekChunkMsg{chunk: chunk, ch: ch}
	}
}

func (m Model) handlePeekKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if len(msg.Runes) > 0 && isLeakedMouseSequence(msg.Runes) {
		return m, nil
	}
	key := msg.String()
	switch key {
	case "esc":
		m.peek.Reset()
		return m, nil
	case "up":
		if m.peek.Scroll > 0 {
			m.peek.Scroll--
		}
		return m, nil
	case "down":
		m.peek.Scroll++
		return m, nil
	case "pgup":
		m.peek.Scroll = maxInt(0, m.peek.Scroll-6)
		return m, nil
	case "pgdown":
		m.peek.Scroll += 6
		return m, nil
	case "ctrl+p":
		if m.peek.HasCompletedTurn() && !m.peek.Streaming {
			return m.promotePeekToStream()
		}
		return m, nil
	case "ctrl+s":
		if m.peek.HasCompletedTurn() && !m.peek.Streaming {
			return m.savePeekToBrain()
		}
		return m, nil
	case "p":
		if m.peek.Input == "" && m.peek.HasCompletedTurn() && !m.peek.Streaming {
			return m.promotePeekToStream()
		}
	case "s":
		if m.peek.Input == "" && m.peek.HasCompletedTurn() && !m.peek.Streaming {
			return m.savePeekToBrain()
		}
	case "backspace":
		r := []rune(m.peek.Input)
		if len(r) > 0 {
			m.peek.Input = string(r[:len(r)-1])
		}
		return m, nil
	case "enter":
		q := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(m.peek.Input), "? "))
		if q == "" || m.peek.Streaming {
			return m, nil
		}
		m.peek.Input = ""
		return m.askInPeek(q)
	}
	if msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace {
		if !isStrayTerminalReply(string(msg.Runes)) {
			m.peek.Input += msg.String()
		}
	}
	return m, nil
}

func (m Model) askInPeek(question string) (tea.Model, tea.Cmd) {
	cleanQ := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(question), "? "))
	if cleanQ == "" {
		return m, nil
	}
	promptToSend := cleanQ
	if len(m.peek.Turns) > 0 {
		var prior []string
		for _, t := range m.peek.Turns {
			if strings.TrimSpace(t.Question) != "" && strings.TrimSpace(t.Answer) != "" {
				prior = append(prior, "User: "+t.Question+"\nAssistant: "+truncateStr(t.Answer, 600))
			}
		}
		if len(prior) > 0 {
			promptToSend = "Ephemeral side-question context:\n" + strings.Join(prior, "\n\n") + "\n\nFollow-up question: " + cleanQ
		}
	}

	modelName := ""
	if m.status != nil {
		modelName = m.status.ForegroundModel
	}
	m.peek.Open = true
	m.peek.Turns = append(m.peek.Turns, PeekTurn{
		Question:  cleanQ,
		Model:     modelName,
		WorkRole:  "chat",
		Streaming: m.client != nil,
	})
	if m.client == nil {
		return m, nil
	}
	if m.peek.Cancel != nil {
		m.peek.Cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.peek.Cancel = cancel
	m.peek.Streaming = true
	m.peek.StartedAt = time.Now()
	sid := ""
	connected := false
	if m.bridge != nil {
		sid = m.bridge.SessionID
		connected = m.bridgeConnected || m.bridge.IsConnected()
	}
	localCtx := BuildLocalContextWithBridge(sid, connected, m.pinnedDir, nil, m.localCfg.Shell)
	ch := m.client.StreamChatWithContext(ctx, m.project, promptToSend, modelName, true, nil, localCtx)
	return m, batchNonNil(readNextPeekChunk(ch), m.ensureAnimTick())
}

func (m Model) handlePeekChunk(msg peekChunkMsg) (tea.Model, tea.Cmd) {
	if !m.peek.Open || len(m.peek.Turns) == 0 {
		return m, nil
	}
	cur := &m.peek.Turns[len(m.peek.Turns)-1]
	ch := msg.chunk
	if ch.Event == "" && ch.Err == nil && ch.Final == nil {
		m.peek.Streaming = false
		m.peek.Cancel = nil
		cur.Streaming = false
		return m, nil
	}
	switch ch.Event {
	case "start":
		if ch.Model != "" {
			cur.Model = ch.Model
		}
		if ch.WorkRole != "" {
			cur.WorkRole = ch.WorkRole
		}
	case "delta":
		cur.Answer += ch.Text
	case "done":
		m.peek.Streaming = false
		m.peek.Cancel = nil
		cur.Streaming = false
		if ch.Final != nil {
			if ch.Final.Text != "" {
				cur.Answer = ch.Final.Text
			}
			if ch.Final.Model != "" {
				cur.Model = ch.Final.Model
			}
			if ch.Final.Role != "" {
				cur.WorkRole = ch.Final.Role
			}
		}
		return m, nil
	case "error":
		m.peek.Streaming = false
		m.peek.Cancel = nil
		cur.Streaming = false
		if ch.Err != nil {
			cur.Answer = "Error: " + FormatUserErrorSummary(ch.Err)
		}
		return m, nil
	}
	if msg.ch != nil {
		return m, readNextPeekChunk(msg.ch)
	}
	return m, nil
}

func (m Model) promotePeekToStream() (tea.Model, tea.Cmd) {
	turns := append([]PeekTurn(nil), m.peek.Turns...)
	m.peek.Reset()
	for _, t := range turns {
		if strings.TrimSpace(t.Question) != "" {
			m.items = append(m.items, ChatItem{
				Role:      "user",
				Text:      t.Question,
				ProjectID: m.project,
			})
		}
		if strings.TrimSpace(t.Answer) != "" {
			m.items = append(m.items, ChatItem{
				Role:      "assistant",
				WorkRole:  t.WorkRole,
				Model:     t.Model,
				Text:      t.Answer,
				ProjectID: m.project,
			})
		}
	}
	m.autoScroll = true
	m.refreshViewportContent()
	m.notice = "promoted to stream"
	if m.client == nil {
		return m, nil
	}
	client := m.client
	proj := m.project
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := client.PromotePeek(ctx, proj, turns)
		return peekActionMsg{note: "promoted to stream", err: err}
	}
}

func (m Model) savePeekToBrain() (tea.Model, tea.Cmd) {
	q, ans := m.peek.LatestAnswer()
	m.peek.Reset()
	if strings.TrimSpace(ans) == "" {
		return m, nil
	}
	statement := strings.TrimSpace(ans)
	if strings.TrimSpace(q) != "" {
		statement = q + " -> " + statement
	}
	m.notice = "saved to brain"
	if m.client == nil {
		return m, nil
	}
	client := m.client
	proj := m.project
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := client.RetainClaim(ctx, proj, statement)
		return peekActionMsg{note: "saved to brain", err: err}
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
		return m, nil
	}
	m.statusReporter.CopyClipboard(text)
	m.notice = "copied"
	return m, nil
}

func clampSlashIdx(idx, n int) int {
	if n <= 0 {
		return 0
	}
	if idx < 0 {
		return 0
	}
	if idx >= n {
		return n - 1
	}
	return idx
}

const defaultComposerPlaceholder = "Message Pantheon"

func (m *Model) setComposerMode(mode ComposerMode) {
	if m.composerMode != mode {
		m.clearGhost()
		if mode != modeCommand {
			m.cmdRiskPreview = nil
			m.cmdRiskCmd = ""
		}
		m.haptics.TriggerModeSwitch()
	}
	m.composerMode = mode
	marker, col := composerModePromptAndColor(mode, m.theme)
	m.composer.FocusedStyle.Prompt = lipgloss.NewStyle().Foreground(col).Bold(true)
	m.composer.SetPromptFunc(2, func(lineIdx int) string {
		if lineIdx == 0 {
			return marker
		}
		return "  "
	})
	switch mode {
	case modeQuestion:
		m.composer.Placeholder = "Quick question"
	case modeCommand:
		m.composer.Placeholder = "Run local command"
	default:
		m.composer.Placeholder = defaultComposerPlaceholder
	}
	m.resizeLayout()
}

func (m Model) startLocalCommand(cmdStr string) (tea.Model, tea.Cmd) {
	cwd := m.pinnedDir
	if strings.TrimSpace(cwd) == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}
	item := ChatItem{
		Role:      "local_cmd",
		Command:   cmdStr,
		Cwd:       cwd,
		Streaming: true,
		StartedAt: time.Now(),
	}
	m.items = append(m.items, item)
	itemIdx := len(m.items) - 1

	ctx, cancel := context.WithCancel(context.Background())
	m.localCmdRunning = true
	m.localCmdCancel = cancel
	m.autoScroll = true
	m.syncProgramStatus()
	m.refreshViewportContent()

	shellOverride := m.localCfg.Shell
	runCmd := func() tea.Msg {
		res, err := RunLocalShellCommandWithShell(ctx, cmdStr, cwd, shellOverride)
		return localCmdDoneMsg{itemIdx: itemIdx, res: res, err: err}
	}
	return m, batchNonNil(runCmd, m.ensureAnimTick())
}

func (m *Model) stopBridge() {
	if m.bridge != nil {
		m.bridge.Stop()
		m.bridge = nil
	}
	m.bridgeConnected = false
	m.pendingApproval = nil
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
	if prov := m.effectiveLocalAI(); prov != nil && prov.Name() != "off" {
		br.SetCommandClassifier(func(ctx context.Context, command, cwd string) localai.CommandRisk {
			risk, _ := prov.ClassifyCommand(ctx, localai.ClassifyCommandRequest{Command: command, Cwd: cwd})
			return risk
		})
	}
	br.Start()
	m.bridge = br
	return waitBridgeEvent(br.Events)
}

func waitBridgeEvent(ch <-chan LocalBridgeEvent) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return bridgeEventMsg{ev: ev}
	}
}

func isZeroArgSlashCmd(cmd string) bool {
	switch cmd {
	case "/usage", "/keys", "/inbox", "/projects", "/out", "/local", "/unpin", "/workers", "/sanctuary", "/clear", "/history", "/revert", "/undo", "/retry", "/copy", "/suggest", "/intelligence", "/policy", "/scoreboard", "/detach", "/quit":
		return true
	}
	return false
}

func (m *Model) setPinnedDir(absDir string) {
	cleaned := strings.TrimSpace(absDir)
	m.pinnedDir = cleaned
	if m.bridge != nil {
		m.bridge.SetPinnedDir(cleaned)
	}
	if cleaned == "" {
		m.localFiles = nil
		m.localFilesRoot = ""
		return
	}
	m.localFiles = ScanWorkspaceFiles(cleaned, 4000)
	m.localFilesRoot = cleaned
}

func (m Model) composerCursorByte() int {
	val := m.composer.Value()
	if val == "" {
		return 0
	}
	lines := strings.Split(val, "\n")
	curLine := m.composer.Line()
	if curLine < 0 {
		curLine = 0
	}
	if curLine >= len(lines) {
		return len(val)
	}
	offset := 0
	for i := 0; i < curLine; i++ {
		offset += len(lines[i]) + 1
	}
	colRunes := m.composer.LineInfo().CharOffset
	lineRunes := []rune(lines[curLine])
	if colRunes < 0 {
		colRunes = 0
	}
	if colRunes > len(lineRunes) {
		colRunes = len(lineRunes)
	}
	return offset + len(string(lineRunes[:colRunes]))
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
	if !ok {
		return 0, 0, "", nil
	}
	if m.atDismissedToken != "" && m.atDismissedToken == "@"+query {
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
	sel := clampSlashIdx(m.atIdx, len(matches))
	chosen := matches[sel]
	val := m.composer.Value()
	if start < 0 || end > len(val) || start > end {
		return
	}
	var insert string
	if strings.ContainsAny(chosen, " \t") {
		if strings.HasSuffix(chosen, "/") {
			insert = `@"` + chosen
		} else {
			insert = `@"` + chosen + `" `
			m.recordRecentLocalFile(chosen)
		}
	} else {
		insert = "@" + chosen
		if !strings.HasSuffix(chosen, "/") {
			insert += " "
			m.recordRecentLocalFile(chosen)
		}
	}
	next := val[:start] + insert + val[end:]
	m.composer.SetValue(next)
	m.composer.CursorEnd()
	m.syncComposerHeight()
	m.atIdx = 0
	m.atDismissedToken = ""
	m.clearGhost()
}

const (
	animTickInterval       = 120 * time.Millisecond
	pickerWheelMinInterval = 45 * time.Millisecond
)

func tickAnimAfter(gen int) tea.Cmd {
	return tea.Tick(animTickInterval, func(t time.Time) tea.Msg {
		return tickMsg{gen: gen, at: t}
	})
}

func (m *Model) ensureAnimTick() tea.Cmd {
	if m.tickActive {
		return nil
	}
	m.tickActive = true
	m.tickGen++
	return tickAnimAfter(m.tickGen)
}

func (m *Model) nowTime() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *Model) pickerWheelAllowed() bool {
	now := m.nowTime()
	if !m.pickerWheelLast.IsZero() && now.Sub(m.pickerWheelLast) < pickerWheelMinInterval {
		return false
	}
	m.pickerWheelLast = now
	return true
}

func batchNonNil(cmds ...tea.Cmd) tea.Cmd {
	var valid []tea.Cmd
	for _, c := range cmds {
		if c != nil {
			valid = append(valid, c)
		}
	}
	switch len(valid) {
	case 0:
		return nil
	case 1:
		return valid[0]
	default:
		return tea.Batch(valid...)
	}
}

func resetCtrlCAfter2s(seq int) tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg {
		return ctrlCResetMsg{seq: seq}
	})
}

func (m *Model) cancelGhostRequest() {
	if m.ghostCancel != nil {
		m.ghostCancel()
		m.ghostCancel = nil
	}
}

func (m *Model) cancelGhostPrefetch() {
	if m.ghostPrefetchCancel != nil {
		m.ghostPrefetchCancel()
		m.ghostPrefetchCancel = nil
	}
	m.ghostPrefetchKey = ""
}

func (m *Model) clearGhost() {
	m.cancelGhostRequest()
	m.cancelGhostPrefetch()
	m.ghostSuffix = ""
	m.ghostSeq++
}

func (m *Model) recordRecentLocalFile(path string) {
	p := strings.TrimSpace(path)
	if p == "" {
		return
	}
	out := make([]string, 0, 6)
	out = append(out, p)
	for _, existing := range m.recentLocalFiles {
		if existing == p {
			continue
		}
		out = append(out, existing)
		if len(out) >= 6 {
			break
		}
	}
	m.recentLocalFiles = out
}

func (m Model) buildSuggestRequest(prefix string) SuggestRequest {
	req := SuggestRequest{
		ProjectID:    m.project,
		Prefix:       prefix,
		Mode:         composerModeString(m.composerMode),
		LastLocalCmd: m.lastLocalCmdSummary,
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

const (
	ghostDebounceType  = 160 * time.Millisecond
	ghostDebounceChain = 80 * time.Millisecond
)

func (m *Model) setAutocomplete(enabled bool) {
	m.autocompleteEnabled = enabled
	b := enabled
	m.intelCfg.Autocomplete = &b
	if !enabled {
		m.clearGhost()
		m.notice = "Autocomplete off"
	} else {
		m.notice = "Autocomplete on"
	}
	path := m.configPath
	if path == "" {
		path = config.DefaultTOMLPath()
	}
	cfg := config.LoadFromDir(filepath.Dir(path))
	cfg.Autocomplete = &b
	cfg.Intelligence.Autocomplete = &b
	_ = config.SaveTOML(path, cfg)
	m.refreshPaletteItems()
}

func (m *Model) refreshPaletteItems() {
	m.palette.Items = BuildPaletteItemsWithContext(m.status, m.autocompleteEnabled, m.project, m.projects.Projects, m.keys)
}

func (m *Model) scheduleGhostDebounce(prefix string, delay time.Duration) tea.Cmd {
	trimmed := strings.TrimSpace(prefix)
	prov := m.effectiveLocalAI()
	if !m.autocompleteEnabled || prov == nil || prov.Name() == "off" || m.streaming || len(trimmed) < 1 || strings.HasPrefix(trimmed, "/") || m.hasActiveAtPicker() {
		return nil
	}
	if prov.Name() == "remote" && m.client == nil {
		return nil
	}
	if delay <= 0 {
		delay = m.ghostTypingDebounce()
	}
	m.ghostSeq++
	seq := m.ghostSeq
	scope := m.project
	mode := m.composerMode
	return tea.Tick(delay, func(time.Time) tea.Msg {
		return ghostDebounceMsg{seq: seq, scope: scope, mode: mode, prefix: prefix}
	})
}

// maybePrefetchGhostTail triggers a background continuation fetch for target (= composer + remainingGhost)
// when the user is within <= 2 words of finishing the active ghost suffix, or stitches instantly on LRU hit.
func (m *Model) maybePrefetchGhostTail(target string) tea.Cmd {
	trimmed := strings.TrimSpace(target)
	if !m.autocompleteEnabled || m.streaming || len(trimmed) < 1 || strings.HasPrefix(trimmed, "/") {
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
	m.cancelGhostPrefetch()
	ctx, cancel := context.WithTimeout(context.Background(), 3000*time.Millisecond)
	m.ghostPrefetchCancel = cancel
	m.ghostPrefetchKey = key
	return m.cmdPrefetchGhost(ctx, m.project, m.composerMode, target, m.buildSuggestRequest(target))
}

// onComposerTextChanged runs Tier-0 0ms ghost slicing + 60s LRU cache + local history/project match
// and schedules the Tier-1 server suggest debounce (supports single-char and multi-line prompts).
func (m *Model) onComposerTextChanged(prevVal, newVal string) tea.Cmd {
	m.cancelGhostRequest()
	m.ghostSeq++

	if !m.autocompleteEnabled || newVal == "" || !composerCursorAtEnd(m.composer) {
		m.ghostSuffix = ""
		return nil
	}

	// Tier 0a: 0ms Fish-shell prefix slice if typed chars match the active ghost suggestion.
	if m.ghostSuffix != "" && strings.HasPrefix(newVal, prevVal) {
		added := newVal[len(prevVal):]
		if added != "" && strings.HasPrefix(m.ghostSuffix, added) {
			m.ghostSuffix = m.ghostSuffix[len(added):]
			if m.ghostSuffix != "" {
				if countGhostWords(m.ghostSuffix) <= 2 {
					return m.maybePrefetchGhostTail(newVal + m.ghostSuffix)
				}
				return nil
			}
			if cached, ok := m.ghostCache.Get(ghostCacheKey(m.project, m.composerMode, newVal), time.Now()); ok {
				m.ghostSuffix = cached
				return nil
			}
			return m.scheduleGhostDebounce(newVal, ghostDebounceChain)
		}
	}

	// Tier 0b: 0ms 32-entry 60s-TTL LRU cache hit (instant on backspace/retype).
	if cached, ok := m.ghostCache.Get(ghostCacheKey(m.project, m.composerMode, newVal), time.Now()); ok {
		m.ghostSuffix = cached
		return nil
	}

	// Tier 0c: Instant local history / project prefix match before server debounce fires.
	if m.composerMode == modeNormal {
		if local := localGhostMatch(newVal, m.history, m.projects.Projects); local != "" {
			m.ghostSuffix = local
			return nil
		}
	}

	// Non-matching character dismisses silently in 0ms.
	m.ghostSuffix = ""
	return m.scheduleGhostDebounce(newVal, m.ghostTypingDebounce())
}

func (m Model) cmdFetchGhost(ctx context.Context, seq int, scope string, mode ComposerMode, req SuggestRequest) tea.Cmd {
	client := m.client
	return func() tea.Msg {
		if client == nil {
			return ghostResultMsg{seq: seq, scope: scope, mode: mode, prefix: req.Prefix}
		}
		suffix, err := client.SuggestStreamWithContext(ctx, req)
		if err != nil {
			return ghostResultMsg{seq: seq, scope: scope, mode: mode, prefix: req.Prefix}
		}
		return ghostResultMsg{seq: seq, scope: scope, mode: mode, prefix: req.Prefix, suffix: suffix}
	}
}

func (m Model) cmdPrefetchGhost(ctx context.Context, scope string, mode ComposerMode, target string, req SuggestRequest) tea.Cmd {
	client := m.client
	return func() tea.Msg {
		if client == nil {
			return ghostPrefetchMsg{scope: scope, mode: mode, target: target}
		}
		suffix, err := client.SuggestStreamWithContext(ctx, req)
		if err != nil {
			return ghostPrefetchMsg{scope: scope, mode: mode, target: target}
		}
		return ghostPrefetchMsg{scope: scope, mode: mode, target: target, suffix: suffix}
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

func (m *Model) popLastTurnLocally() {
	if len(m.items) == 0 {
		return
	}
	// Drop any trailing error callout and assistant turn, then the preceding user turn.
	for len(m.items) > 0 && (m.items[len(m.items)-1].Role == "error" || m.items[len(m.items)-1].Role == "assistant") {
		m.items = m.items[:len(m.items)-1]
	}
	if len(m.items) > 0 && m.items[len(m.items)-1].Role == "user" {
		m.items = m.items[:len(m.items)-1]
	}
	for k := range m.expandedTools {
		if k >= len(m.items) {
			delete(m.expandedTools, k)
		}
	}
	for k := range m.expandedLiveTools {
		if itemIdxStr, _, ok := strings.Cut(k, ":"); ok {
			if idx, err := strconv.Atoi(itemIdxStr); err == nil && idx >= len(m.items) {
				delete(m.expandedLiveTools, k)
			}
		}
	}
	for k := range m.expandedThinking {
		if k >= len(m.items) {
			delete(m.expandedThinking, k)
		}
	}
	for k := range m.expandedMemories {
		if k >= len(m.items) {
			delete(m.expandedMemories, k)
		}
	}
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
		// Offline/unit-test path: update local state cleanly.
		m.popLastTurnLocally()
		m.clearGhost()
		m.refreshViewportContent()
		if retry {
			m.notice = "retrying last turn"
			m.items = append(m.items, ChatItem{Role: "user", Text: prompt, ProjectID: m.project})
			m.refreshViewportContent()
			return m, nil
		}
		m.composer.SetValue(prompt)
		m.composer.CursorEnd()
		m.syncComposerHeight()
		m.notice = "undid last turn"
		return m, nil
	}
	proj := m.project
	client := m.client
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := client.UndoLastTurn(ctx, proj)
		return undoDoneMsg{prompt: prompt, retry: retry, err: err}
	}
}

func mapEventsToChatItems(events []StreamEventPayload) []ChatItem {
	var out []ChatItem
	for _, ev := range events {
		if ev.Kind == "local_cmd" {
			out = append(out, ChatItem{
				ID:         ev.ID,
				Role:       "local_cmd",
				Command:    ev.Payload.Command,
				Cwd:        ev.Payload.Cwd,
				ExitCode:   ev.Payload.ExitCode,
				DurationMs: ev.Payload.DurationMs,
				Text:       ev.Payload.Output,
				Truncated:  ev.Payload.Truncated,
				ProjectID:  ev.ProjectID,
			})
			continue
		}
		if ev.Kind != "user_msg" && ev.Kind != "assistant_msg" {
			continue
		}
		role := "user"
		if ev.Kind == "assistant_msg" {
			role = "assistant"
		}
		out = append(out, ChatItem{
			ID:           ev.ID,
			Role:         role,
			WorkRole:       ev.Payload.Role,
			Text:           ev.Payload.Text,
			Thinking:       ev.Payload.Thinking,
			RecalledClaims: ev.Payload.RecalledClaims,
			Model:          ev.Payload.Model,
			RouteReason:  ev.Payload.RouteReason,
			QuotaWarning: ev.Payload.QuotaWarning,
			Engine:       ev.Payload.Engine,
			ProjectID:    ev.ProjectID,
			InputTokens:  ev.Payload.InputTokens,
			CachedTokens: ev.Payload.CachedTokens,
			OutputTokens: ev.Payload.OutputTokens,
			CostUSD:      ev.Payload.CostUSD,
			TTFTMs:       ev.Payload.TTFTMs,
			DurationMs:   ev.Payload.DurationMs,
			TokensPerSec: ev.Payload.TokensPerSec,
			ToolTraces:   ev.Payload.ToolTraces,
			Attachments:  ev.Payload.Attachments,
		})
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
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen-1]) + "…"
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
