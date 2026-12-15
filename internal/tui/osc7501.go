package tui

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/localai"
)

type ProgramState string

const (
	ProgramStateIdle    ProgramState = "idle"
	ProgramStateWorking ProgramState = "working"
	ProgramStateDone    ProgramState = "done"
	ProgramStateBlocked ProgramState = "blocked"
	ProgramStateError   ProgramState = "error"
)

type BlockedKind string

const (
	BlockedKindNone       BlockedKind = ""
	BlockedKindPermission BlockedKind = "permission"
	BlockedKindQuestion   BlockedKind = "question"
	BlockedKindAuth       BlockedKind = "auth"
)

type ProgramStatus struct {
	State   ProgramState
	App     string
	Kind    BlockedKind
	Message string
}

const (
	ProgramStatusQuery           = "\x1b]7501;?\x1b\\"
	maxProgramStatusMessageBytes = 2048
	defaultProgramStatusApp      = "pantheon"
)

var osc7501AppPattern = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}$`)

func sanitizeProgramStatusMessage(raw string) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
		default:
			b.WriteRune(r)
		}
	}
	return truncateUTF8Bytes(strings.TrimSpace(b.String()), maxProgramStatusMessageBytes)
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	byteCount, lastValid := 0, 0
	for i, r := range s {
		sz := max(1, utf8.RuneLen(r))
		if byteCount+sz > maxBytes {
			break
		}
		byteCount, lastValid = byteCount+sz, i+sz
	}
	return s[:lastValid]
}

// FormatProgramStatus encodes st into an OSC 7501 escape sequence.
func FormatProgramStatus(st ProgramStatus) string {
	state := pick(st.State == "", ProgramStateIdle, st.State)
	app, pairs := defaultIfEmpty(st.App, defaultProgramStatusApp), []string{"state=" + string(state)}
	if osc7501AppPattern.MatchString(app) {
		pairs = append(pairs, "app="+app)
	}
	if state == ProgramStateBlocked && st.Kind != "" {
		pairs = append(pairs, "kind="+string(st.Kind))
	}
	if msg := sanitizeProgramStatusMessage(st.Message); msg != "" {
		pairs = append(pairs, "msg="+base64.StdEncoding.EncodeToString([]byte(msg)))
	}
	return "\x1b]7501;" + strings.Join(pairs, ":") + "\x1b\\"
}

func ShouldEmitProgramStatus(isTTY bool, getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	switch strings.ToLower(strings.TrimSpace(getenv("PANTHEON_PROGRAM_STATUS"))) {
	case "0", "false", "no", "off":
		return false
	case "1", "true", "yes", "on":
		return isTTY
	}
	return isTTY && strings.ToLower(strings.TrimSpace(getenv("TERM"))) != "dumb"
}

func stdoutIsTTY() bool {
	fi, err := os.Stdout.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

// FormatTerminalTitle builds an OSC 0 title using the canonical "Φ Pantheon › <topic>" motif.
func FormatTerminalTitle(contextLabel string) string {
	clean := sanitizeProgramStatusMessage(contextLabel)
	var title string
	switch {
	case clean == "" || strings.EqualFold(clean, "Pantheon") || clean == BrandGlyph+" Pantheon":
		title = BrandGlyph + " Pantheon"
	case strings.HasPrefix(clean, BrandGlyph+" "):
		title = truncateStr(clean, 72)
	case strings.HasPrefix(clean, "Pantheon"):
		title = truncateStr(BrandGlyph+" "+clean, 72)
	default:
		title = BrandGlyph + " Pantheon › " + truncateStr(clean, 58)
	}
	return "\x1b]0;" + title + "\x1b\\"
}

type ProgressState int

const (
	ProgressClear ProgressState = iota
	ProgressNormal
	ProgressError
	ProgressIndeterminate
)

func FormatProgressBar(state ProgressState, pct int) string {
	return fmt.Sprintf("\x1b]9;4;%d;%d\x1b\\", int(state), max(0, min(100, pct)))
}

// StatusReporter deduplicates and emits OSC 7501, OSC 0 title, OSC 9;4 progress, and desktop notifications.
type StatusReporter struct {
	mu                               sync.Mutex
	w                                io.Writer
	enabled                          bool
	osc99Supported, osc9Supported    bool
	lastSeq, lastTitle, lastProgress string
}

func NewStatusReporter(w io.Writer, enabled bool) *StatusReporter {
	return &StatusReporter{w: w, enabled: enabled && w != nil}
}

func NewDefaultStatusReporter() *StatusReporter {
	isTTY := stdoutIsTTY()
	r := NewStatusReporter(os.Stdout, ShouldEmitProgramStatus(isTTY, os.Getenv))
	r.osc99Supported = SupportsOSC99(isTTY, os.Getenv)
	r.osc9Supported = SupportsOSC9(isTTY, os.Getenv)
	return r
}

func (r *StatusReporter) emitDedup(seq string, slot *string, force bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.enabled || r.w == nil || (!force && seq == *slot) {
		return
	}
	if _, err := io.WriteString(r.w, seq); err == nil && slot != nil {
		*slot = seq
	}
}

func (r *StatusReporter) Report(st ProgramStatus) {
	if r != nil {
		r.emitDedup(FormatProgramStatus(st), &r.lastSeq, false)
	}
}
func (r *StatusReporter) SetTitle(contextLabel string) {
	if r != nil {
		r.emitDedup(FormatTerminalTitle(contextLabel), &r.lastTitle, false)
	}
}
func (r *StatusReporter) SetProgress(state ProgressState, p int) {
	if r != nil {
		r.emitDedup(FormatProgressBar(state, p), &r.lastProgress, false)
	}
}

func (r *StatusReporter) Reset() {
	if r != nil {
		r.emitDedup(FormatProgramStatus(ProgramStatus{State: ProgramStateIdle, App: defaultProgramStatusApp}), &r.lastSeq, true)
		r.emitDedup(FormatProgressBar(ProgressClear, 0), &r.lastProgress, true)
	}
}

func FormatOSC52Copy(text string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x1b\\"
}

func (r *StatusReporter) CopyClipboard(text string) bool {
	if text == "" {
		return false
	}
	seq := FormatOSC52Copy(text)
	if r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.w != nil {
			_, err := io.WriteString(r.w, seq)
			return err == nil
		}
	}
	if stdoutIsTTY() {
		_, err := io.WriteString(os.Stdout, seq)
		return err == nil
	}
	return false
}

func FirstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return truncateStr(s, 140)
		}
	}
	return ""
}

type TextSelection struct {
	Active, Dragging, Flash              bool
	View                                 string
	AnchorRow, AnchorCol, EndRow, EndCol int
	FlashSeq                             int
}

func (s TextSelection) Normalized() (startRow, startCol, endRow, endCol int) {
	if s.AnchorRow < s.EndRow || (s.AnchorRow == s.EndRow && s.AnchorCol <= s.EndCol) {
		return s.AnchorRow, s.AnchorCol, s.EndRow, s.EndCol
	}
	return s.EndRow, s.EndCol, s.AnchorRow, s.AnchorCol
}

func (s TextSelection) IsNonEmpty() bool {
	return s.Active && (s.AnchorRow != s.EndRow || s.AnchorCol != s.EndCol)
}

type seqMsg struct {
	kind, id string
	seq      int
}

func tickSeqAfter(kind string, seq int, d time.Duration) tea.Cmd {
	return tickSeqIDAfter(kind, "", seq, d)
}
func tickSeqIDAfter(kind, id string, seq int, d time.Duration) tea.Cmd {
	return tea.Tick(d, func(time.Time) tea.Msg { return seqMsg{kind, id, seq} })
}

var (
	darkSelStyle  = lipgloss.NewStyle().Background(lipgloss.Color("#1e3a5f")).Foreground(lipgloss.Color("#f8fafc"))
	lightSelStyle = lipgloss.NewStyle().Background(lipgloss.Color("#bae6fd")).Foreground(lipgloss.Color("#0f172a"))
)

func selectionRowCols(row, startRow, startCol, endRow, endCol, lineW int) (c1, c2 int) {
	c1, c2 = 0, lineW
	if row == startRow {
		c1 = max(0, min(startCol, lineW))
	}
	if row == endRow {
		c2 = max(c1, min(endCol+1, lineW))
	}
	return c1, c2
}

// ApplySelectionHighlight overlays a selection highlight strictly across the selected rune slice.
func ApplySelectionHighlight(viewContent string, scrollOffset int, sel TextSelection, light bool) string {
	if !sel.IsNonEmpty() {
		return viewContent
	}
	startRow, startCol, endRow, endCol := sel.Normalized()
	selStyle, lines := pick(light, lightSelStyle, darkSelStyle), strings.Split(viewContent, "\n")
	for i, line := range lines {
		docRow := scrollOffset + i
		if docRow < startRow || docRow > endRow {
			continue
		}
		lineW := ansi.StringWidth(line)
		if c1, c2 := selectionRowCols(docRow, startRow, startCol, endRow, endCol, lineW); lineW > 0 && c2 > c1 {
			lines[i] = ansi.Cut(line, 0, c1) + selStyle.Render(ansi.Strip(ansi.Cut(line, c1, c2))) + ansi.Cut(line, c2, lineW)
		}
	}
	return strings.Join(lines, "\n")
}

// ExtractSelectionText extracts clean plain text from rendered lines, stripping ANSI and decorative gutters.
func ExtractSelectionText(renderedLines []string, sel TextSelection) string {
	if !sel.IsNonEmpty() || len(renderedLines) == 0 {
		return ""
	}
	startRow, startCol, endRow, endCol := sel.Normalized()
	startRow, endRow = max(0, startRow), min(len(renderedLines)-1, endRow)
	if startRow > endRow {
		return ""
	}
	raw := make([]string, 0, endRow-startRow+1)
	for r := startRow; r <= endRow; r++ {
		line := renderedLines[r]
		slice := ansi.Strip(line)
		if r == startRow || r == endRow {
			c1, c2 := selectionRowCols(r, startRow, startCol, endRow, endCol, ansi.StringWidth(line))
			slice = ansi.Strip(ansi.Cut(line, c1, c2))
		}
		raw = append(raw, strings.TrimRight(stripDecorativeGutter(slice), " \t"))
	}
	allTwoSpace, hasNonEmpty := true, false
	for _, ln := range raw {
		if ln != "" {
			hasNonEmpty = true
			if !strings.HasPrefix(ln, "  ") {
				allTwoSpace = false
				break
			}
		}
	}
	if hasNonEmpty && allTwoSpace {
		for i, ln := range raw {
			raw[i] = strings.TrimPrefix(ln, "  ")
		}
	}
	for len(raw) > 0 && raw[0] == "" {
		raw = raw[1:]
	}
	for len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
	}
	return strings.Join(raw, "\n")
}

func stripDecorativeGutter(s string) string {
	for _, pref := range []string{"▌  ", "▌ ", "▌", "  ▎ ", "▎ ", "▎", "  ┆ ", "┆ ", "  ┆", "┆", "  ▏ ", "▏ "} {
		if rest, ok := strings.CutPrefix(s, pref); ok {
			return rest
		}
	}
	return s
}

func FormatOSC52CopyBEL(text string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
}

var copyToSystemClipboardFn = copyToSystemClipboard

func copyToSystemClipboard(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	runPipe := func(bin string, args ...string) error {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Stdin = strings.NewReader(text)
		return cmd.Run()
	}
	if runtime.GOOS == "darwin" {
		return runPipe("pbcopy")
	}
	for _, c := range []struct {
		env, bin string
		args     []string
	}{
		{"WAYLAND_DISPLAY", "wl-copy", nil},
		{"DISPLAY", "xclip", []string{"-selection", "clipboard"}},
		{"DISPLAY", "xsel", []string{"--clipboard", "--input"}},
	} {
		if os.Getenv(c.env) != "" {
			if p, err := exec.LookPath(c.bin); err == nil {
				return runPipe(p, c.args...)
			}
		}
	}
	return nil
}

// CopyTextDual writes text to BOTH OSC 52 and local OS clipboard asynchronously.
func CopyTextDual(reporter *StatusReporter, text string) tea.Cmd {
	if text == "" {
		return nil
	}
	if reporter != nil {
		reporter.CopyClipboard(text)
	} else if stdoutIsTTY() {
		_, _ = io.WriteString(os.Stdout, FormatOSC52CopyBEL(text))
	}
	return func() tea.Msg { _ = copyToSystemClipboardFn(text); return nil }
}

func formatCopiedNotice(text string) string {
	if lines := strings.Split(text, "\n"); len(lines) > 1 {
		return fmt.Sprintf("✓ Copied %d lines", len(lines))
	}
	if n := len([]rune(text)); n > 0 {
		return fmt.Sprintf("✓ Copied %d chars", n)
	}
	return "✓ Copied"
}

// HapticsEngine manages calibrated macOS Force Touch tactile feedback with per-event patterns,
// hover target deduplication, scroll-step cadence, boundary/edge detection, and cooldown gating.
type HapticsEngine struct {
	mu                                      sync.Mutex
	cfg                                     config.HapticsConfig
	nowFn                                   func() time.Time
	performFn                               func(pattern int) bool
	lastHoverTarget                         string
	lastHoverAt, lastScrollAt, lastEdgeAt   time.Time
	scrollSteps, lastScrollDir, lastEdgeDir int
	atEdgeLatched                           bool
}

// NewHapticsEngine constructs a HapticsEngine initialized with merged defaults from cfg.
func NewHapticsEngine(cfg config.HapticsConfig) *HapticsEngine {
	return &HapticsEngine{cfg: cfg.Merge(), nowFn: time.Now, performFn: localai.PerformHaptic}
}

func (h *HapticsEngine) Config() config.HapticsConfig {
	if h == nil {
		return config.DefaultHapticsConfig()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cfg.Merge()
}

func (h *HapticsEngine) SetConfig(cfg config.HapticsConfig) {
	if h != nil {
		h.mu.Lock()
		h.cfg, h.scrollSteps, h.lastScrollDir, h.atEdgeLatched, h.lastEdgeDir = cfg.Merge(), 0, 0, false, 0
		h.mu.Unlock()
	}
}

func (h *HapticsEngine) now() time.Time {
	if h.nowFn != nil {
		return h.nowFn()
	}
	return time.Now()
}

func (h *HapticsEngine) emitLocked(patternName string) bool {
	if !h.cfg.IsEnabled() || h.performFn == nil {
		return false
	}
	if code := config.HapticPatternCode(patternName); code >= 0 {
		return h.performFn(code)
	}
	return false
}

func (h *HapticsEngine) emitWithCooldownLocked(last *time.Time, now time.Time, cdMs int, pattern string) bool {
	if (!last.IsZero() && now.Sub(*last) < time.Duration(cdMs)*time.Millisecond) || !h.emitLocked(pattern) {
		return false
	}
	*last = now
	return true
}

func (h *HapticsEngine) triggerLocked(pattern func(config.HapticsConfig) string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.emitLocked(pattern(h.cfg))
}

func (h *HapticsEngine) TriggerClick() bool {
	return h.triggerLocked(func(c config.HapticsConfig) string { return c.Click })
}
func (h *HapticsEngine) TriggerTabAccept() bool {
	return h.triggerLocked(func(c config.HapticsConfig) string { return c.TabAccept })
}
func (h *HapticsEngine) TriggerModeSwitch() bool {
	return h.triggerLocked(func(c config.HapticsConfig) string { return c.ModeSwitch })
}
func (h *HapticsEngine) TriggerAlert() bool {
	return h.triggerLocked(func(c config.HapticsConfig) string { return c.Alert })
}
func (h *HapticsEngine) PreviewPattern(n string) bool {
	return h.triggerLocked(func(config.HapticsConfig) string { return n })
}

func (h *HapticsEngine) TriggerHover(targetID string) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if targetID == "" || targetID == h.lastHoverTarget {
		if targetID == "" {
			h.lastHoverTarget = ""
		}
		return false
	}
	h.lastHoverTarget = targetID
	return h.emitWithCooldownLocked(&h.lastHoverAt, h.now(), h.cfg.EffectiveHoverCooldownMs(), h.cfg.Hover)
}

func (h *HapticsEngine) triggerScroll(dir int, atEdge bool, nonEdge func(now time.Time) bool) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	if atEdge {
		h.scrollSteps = 0
		if h.atEdgeLatched && (dir == 0 || dir == h.lastEdgeDir) {
			return false
		}
		h.atEdgeLatched, h.lastEdgeDir = true, dir
		return h.emitWithCooldownLocked(&h.lastEdgeAt, now, h.cfg.EffectiveEdgeCooldownMs(), h.cfg.ScrollEdge)
	}
	h.atEdgeLatched, h.lastEdgeDir = false, 0
	return nonEdge(now)
}

func (h *HapticsEngine) TriggerScrollWheel(dir int, atEdge, crossedBoundary bool) bool {
	return h.triggerScroll(dir, atEdge, func(now time.Time) bool {
		if crossedBoundary {
			h.scrollSteps = 0
			cdMs := h.cfg.EffectiveScrollCooldownMs()
			return h.emitWithCooldownLocked(&h.lastScrollAt, now, pick(cdMs > 0 && cdMs < 110, 110, cdMs), h.cfg.ScrollBoundary)
		}
		if dir != 0 && dir != h.lastScrollDir {
			h.scrollSteps, h.lastScrollDir = 0, dir
		}
		h.scrollSteps++
		return h.scrollSteps%h.cfg.EffectiveScrollEverySteps() == 0 && h.emitWithCooldownLocked(&h.lastScrollAt, now, h.cfg.EffectiveScrollCooldownMs(), h.cfg.ScrollWheel)
	})
}

func (h *HapticsEngine) TriggerOverlayScroll(dir int, atEdge bool) bool {
	return h.triggerScroll(dir, atEdge, func(now time.Time) bool {
		return h.emitWithCooldownLocked(&h.lastScrollAt, now, max(60, h.cfg.EffectiveScrollCooldownMs()), h.cfg.ScrollBoundary)
	})
}

func crossedTurnBoundary(turnLines []int, prevOffset, nextOffset int) bool {
	return prevOffset != nextOffset && slices.ContainsFunc(turnLines, func(line int) bool {
		return (prevOffset < line && nextOffset >= line) || (prevOffset > line && nextOffset <= line)
	})
}

func (m Model) hoverTargetAt(x, y, w, h int) string {
	switch {
	case m.bootSplashActive || m.sanctuaryActive || m.shortcutsOpen || m.usageOpen || m.peek.Open:
		return ""
	case m.workers.Open:
		if idx, _ := m.workerRowAt(x, y, w, h); idx >= 0 {
			return fmt.Sprintf("workers:run:%d", idx)
		}
		return ""
	case m.palette.Open:
		if idx, _ := m.paletteRowAt(x, y, w, h); idx >= 0 {
			return fmt.Sprintf("palette:%d", idx)
		}
		return ""
	case y == 0:
		_, _, zones := m.topBarLayout(w)
		for _, z := range zones {
			if z.Contains(x, y) {
				return z.ID
			}
		}
		return ""
	}
	topY := m.bodyTopY()
	if m.activeTab == TabStream {
		vpEndY, hit := m.streamViewportEndY(topY, w, h)
		if y >= topY && y < vpEndY {
			docLine := m.viewport.YOffset + (y - topY)
			for _, rng := range m.streamToolLines {
				if docLine == rng.Start {
					return pick(rng.Kind == "live_tool", fmt.Sprintf("stream:live_tool:%d:%d", rng.ItemIdx, rng.ToolIdx), fmt.Sprintf("stream:%s:%d", rng.Kind, rng.ItemIdx))
				}
			}
			for li, lh := range m.streamLinks {
				if lh.Line == docLine && x >= lh.StartCol && x < lh.EndCol {
					return fmt.Sprintf("stream:link:%d", li)
				}
			}
			return ""
		}
		if kind, idx := m.streamDockTargetAt(y, vpEndY, hit); kind != "" {
			return pick(idx >= 0, fmt.Sprintf("stream:%s:%d", kind, idx), "stream:"+kind)
		}
		return ""
	}
	if m.activeTab == TabForge {
		return m.forgeHoverAt(x, y, topY, w, h)
	}
	if m.activeTab == TabInbox && m.inbox.Inspecting == nil && len(m.inbox.Cards) > 0 {
		kind, idx, pillID, _, _ := m.inboxTargetAt(x, y, topY, w, h)
		switch kind {
		case "card", "artifact":
			return fmt.Sprintf("inbox:%s:%d", kind, idx)
		case "pill":
			return "inbox:pill:" + pillID
		}
	}
	return ""
}

func isViewportHoverTarget(id string) bool {
	return slices.ContainsFunc([]string{"stream:tools:", "stream:live_tool:", "stream:tools_expand:", "stream:thinking:", "stream:memories:", "stream:error:", "stream:link:"}, func(p string) bool {
		return strings.HasPrefix(id, p)
	})
}

func (m Model) handleHapticsCommand(rest string) (tea.Model, tea.Cmd) {
	fields, hp := strings.Fields(rest), m.haptics.Config()
	if len(fields) == 0 {
		supported := pick(localai.HapticsSupported(), "macOS Force Touch ready", "inactive on this platform (macOS Apple Silicon native build required)")
		return m.usageErr(strings.Join([]string{
			fmt.Sprintf("Haptics: enabled=%v (%s)", hp.IsEnabled(), supported),
			fmt.Sprintf("  hover=%s  click=%s  alert=%s", hp.Hover, hp.Click, hp.Alert),
			fmt.Sprintf("  scroll_wheel=%s  scroll_boundary=%s  scroll_edge=%s", hp.ScrollWheel, hp.ScrollBoundary, hp.ScrollEdge),
			fmt.Sprintf("  tab_accept=%s  mode_switch=%s", hp.TabAccept, hp.ModeSwitch),
			fmt.Sprintf("  scroll_every_steps=%d  hover_cooldown_ms=%d  scroll_cooldown_ms=%d  edge_cooldown_ms=%d",
				hp.EffectiveScrollEverySteps(), hp.EffectiveHoverCooldownMs(), hp.EffectiveScrollCooldownMs(), hp.EffectiveEdgeCooldownMs()),
			"Usage: /haptics [on|off|reset|<key> <value>]  (patterns: off, light, medium, strong)",
		}, "\n"))
	}
	first := strings.ToLower(strings.TrimSpace(fields[0]))
	applyAndSave := func(mutate func(*config.HapticsConfig) error, notice, sysMsg string, previewFn func(config.HapticsConfig) string) (tea.Model, tea.Cmd) {
		var updated config.HapticsConfig
		_, saveNote, err := m.updateConfig(func(cfg *config.Config) error {
			cfg.Haptics = hp
			if err := mutate(&cfg.Haptics); err != nil {
				return err
			}
			cfg.Haptics = cfg.Haptics.Merge()
			updated = cfg.Haptics
			return nil
		})
		if err != nil {
			m.appendError(err.Error())
			return m, nil
		}
		m.haptics.SetConfig(updated)
		if preview := previewFn(updated); preview != "" {
			m.haptics.PreviewPattern(preview)
		}
		m.notice = notice
		return m.usageErr(fmt.Sprintf("%s (%s)", sysMsg, saveNote))
	}
	switch first {
	case "on", "enable", "true":
		return applyAndSave(func(h *config.HapticsConfig) error { return h.SetField("enabled", "true") },
			"haptics enabled", "Haptics enabled", func(h config.HapticsConfig) string { return h.Click })
	case "off", "disable", "false":
		return applyAndSave(func(h *config.HapticsConfig) error { return h.SetField("enabled", "false") },
			"haptics disabled", "Haptics disabled", func(config.HapticsConfig) string { return "" })
	case "reset", "defaults":
		return applyAndSave(func(h *config.HapticsConfig) error { *h = config.DefaultHapticsConfig(); return nil },
			"haptics reset to defaults", "Reset [haptics] to calibrated defaults", func(h config.HapticsConfig) string { return h.Click })
	}
	if len(fields) < 2 {
		return m.usageErr("Usage: /haptics [on|off|reset|<key> <value>]\nKeys: " + strings.Join(config.ValidHapticsKeys(), ", "))
	}
	val := strings.TrimSpace(fields[1])
	return applyAndSave(func(h *config.HapticsConfig) error { return h.SetField(first, val) },
		fmt.Sprintf("haptics.%s = %s", first, val), fmt.Sprintf("Updated haptics.%s = %s", first, val),
		func(config.HapticsConfig) string {
			p, ok := config.ParseHapticPattern(val, "light")
			return pick(ok && p != "off", p, "")
		})
}
