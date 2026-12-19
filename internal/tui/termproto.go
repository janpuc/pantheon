package tui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// DEC Mode 2026 Synchronized Output escape sequences prevent partial-frame tearing.
const (
	SyncOutputBegin = "\x1b[?2026h"
	SyncOutputEnd   = "\x1b[?2026l"
)

// SupportsSyncOutput reports whether synchronized output is emitted. Terminals that do not
// know private mode 2026 ignore it, so it is on for every interactive terminal.
func SupportsSyncOutput(isTTY bool, getenv func(string) string) bool {
	if !isTTY {
		return false
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	return strings.ToLower(strings.TrimSpace(getenv("TERM"))) != "dumb"
}

// SyncOutputWriter brackets non-empty writes in DEC Mode 2026 synchronized output sequences.
type SyncOutputWriter struct {
	mu sync.Mutex
	w  io.Writer
}

// NewSyncOutputWriter wraps w with DEC Mode 2026 synchronized output framing.
func NewSyncOutputWriter(w io.Writer) *SyncOutputWriter {
	return &SyncOutputWriter{w: w}
}

func (s *SyncOutputWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if s == nil || s.w == nil {
		return 0, io.ErrClosedPipe
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	buf := make([]byte, 0, len(SyncOutputBegin)+len(p)+len(SyncOutputEnd))
	buf = append(buf, SyncOutputBegin...)
	buf = append(buf, p...)
	buf = append(buf, SyncOutputEnd...)
	if _, err := s.w.Write(buf); err != nil {
		return 0, err
	}
	return len(p), nil
}

// FormatOSC94Progress formats a BEL-terminated OSC 9;4 native tab/taskbar progress sequence.
func FormatOSC94Progress(state ProgressState, pct int) string {
	clamped := max(0, min(100, pct))
	if state == ProgressClear || state == ProgressIndeterminate {
		clamped = 0
	}
	return fmt.Sprintf("\x1b]9;4;%d;%d\x07", int(state), clamped)
}

// ProgressReporter deduplicates and emits OSC 9;4 native tab/taskbar progress updates.
type ProgressReporter struct {
	mu      sync.Mutex
	w       io.Writer
	enabled bool
	hasLast bool
	lastSt  ProgressState
	lastPct int
}

// NewProgressReporter constructs a ProgressReporter writing OSC 9;4 sequences to w when enabled.
func NewProgressReporter(w io.Writer, enabled bool) *ProgressReporter {
	return &ProgressReporter{w: w, enabled: enabled && w != nil}
}

// NewDefaultProgressReporter constructs a ProgressReporter targeting stdout when attached to a TTY.
func NewDefaultProgressReporter() *ProgressReporter {
	return NewProgressReporter(os.Stdout, ShouldEmitProgramStatus(stdoutIsTTY(), os.Getenv))
}

// Set emits an OSC 9;4 progress update if (state, pct) changed since the last emission.
func (p *ProgressReporter) Set(state ProgressState, pct int) {
	if p == nil {
		return
	}
	clamped := max(0, min(100, pct))
	if state == ProgressClear || state == ProgressIndeterminate {
		clamped = 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.enabled || p.w == nil {
		return
	}
	if p.hasLast && p.lastSt == state && p.lastPct == clamped {
		return
	}
	if _, err := io.WriteString(p.w, FormatOSC94Progress(state, clamped)); err == nil {
		p.hasLast, p.lastSt, p.lastPct = true, state, clamped
	}
}

// Reset unconditionally clears the OSC 9;4 progress indicator (state=0;0) for clean TUI exit.
func (p *ProgressReporter) Reset() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.enabled || p.w == nil {
		return
	}
	if _, err := io.WriteString(p.w, FormatOSC94Progress(ProgressClear, 0)); err == nil {
		p.hasLast, p.lastSt, p.lastPct = true, ProgressClear, 0
	}
}

// NotifyAction defines an interactive button action for OSC 99 desktop notifications.
type NotifyAction struct {
	ID    string
	Label string
}

// SupportsOSC99 reports whether the terminal advertises Kitty OSC 99 desktop notifications.
func SupportsOSC99(isTTY bool, getenv func(string) string) bool {
	if !isTTY {
		return false
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	term := strings.ToLower(strings.TrimSpace(getenv("TERM")))
	if term == "dumb" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(getenv("PANTHEON_NOTIFY")), "osc99") {
		return true
	}
	if getenv("KITTY_WINDOW_ID") != "" {
		return true
	}
	tp := strings.ToLower(strings.TrimSpace(getenv("TERM_PROGRAM")))
	return strings.Contains(tp, "kitty") || strings.Contains(term, "kitty") || strings.Contains(tp, "rex") || strings.Contains(term, "rex")
}

// SupportsOSC9 reports whether the terminal supports OSC 9 desktop notifications (iTerm2, Ghostty, WezTerm).
func SupportsOSC9(isTTY bool, getenv func(string) string) bool {
	if !isTTY {
		return false
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	term := strings.ToLower(strings.TrimSpace(getenv("TERM")))
	if term == "dumb" {
		return false
	}
	if getenv("GHOSTTY_RESOURCES_DIR") != "" || getenv("ITERM_SESSION_ID") != "" || getenv("WEZTERM_EXECUTABLE") != "" || getenv("WEZTERM_PANE") != "" {
		return true
	}
	tp := strings.ToLower(strings.TrimSpace(getenv("TERM_PROGRAM")))
	for _, known := range []string{"ghostty", "iterm", "wezterm", "rex"} {
		if strings.Contains(tp, known) || strings.Contains(term, known) {
			return true
		}
	}
	return false
}

func sanitizeOSC99ID(id string) string {
	clean := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			return r
		}
		if r == ':' || r == '/' || r == ' ' {
			return '-'
		}
		return -1
	}, strings.TrimSpace(id))
	clean = strings.Trim(clean, "-")
	if clean == "" {
		clean = "event"
	}
	if !strings.HasPrefix(clean, "pantheon-") {
		clean = "pantheon-" + clean
	}
	return truncateUTF8Bytes(clean, 64)
}

// FormatOSC99Notification encodes a chunked Kitty OSC 99 desktop notification with optional action buttons.
func FormatOSC99Notification(id, title, body string, actions []NotifyAction) string {
	nid := sanitizeOSC99ID(id)
	cleanTitle := defaultIfEmpty(sanitizeProgramStatusMessage(title), "Pantheon")
	cleanBody := sanitizeProgramStatusMessage(body)

	type chunk struct {
		part, payload string
		withAction    bool
	}
	chunks := []chunk{{part: "title", payload: cleanTitle, withAction: true}}
	if cleanBody != "" {
		chunks = append(chunks, chunk{part: "body", payload: cleanBody})
	}
	for _, act := range actions {
		if lbl := sanitizeProgramStatusMessage(act.Label); lbl != "" {
			chunks = append(chunks, chunk{part: "buttons", payload: lbl})
		}
	}

	var b strings.Builder
	for i, c := range chunks {
		done := pick(i == len(chunks)-1, 1, 0)
		if c.withAction {
			fmt.Fprintf(&b, "\x1b]99;i=%s:d=%d:a=focus,report:p=%s;%s\x1b\\", nid, done, c.part, c.payload)
		} else {
			fmt.Fprintf(&b, "\x1b]99;i=%s:d=%d:p=%s;%s\x1b\\", nid, done, c.part, c.payload)
		}
	}
	return b.String()
}

// FormatOSC9Notification encodes a fallback OSC 9 desktop notification for iTerm2 and Ghostty.
func FormatOSC9Notification(title, body string) string {
	t, b := sanitizeProgramStatusMessage(title), sanitizeProgramStatusMessage(body)
	msg := t
	switch {
	case t != "" && b != "":
		msg = t + ": " + b
	case t == "":
		msg = b
	}
	if msg == "" {
		return ""
	}
	return "\x1b]9;" + msg + "\x07"
}

// ParseOSC99Response parses an incoming OSC 99 activation reply, returning the notification ID and optional action.
func ParseOSC99Response(raw string) (id string, action string, ok bool) {
	s := raw
	if idx := strings.Index(s, "]99;"); idx >= 0 {
		s = s[idx+4:]
	} else if strings.HasPrefix(s, "99;") {
		s = s[3:]
	} else {
		return "", "", false
	}
	if idx := strings.Index(s, "\x1b\\"); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.IndexByte(s, '\x07'); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimRight(s, "\r\n")
	meta, payload, hasSemi := strings.Cut(s, ";")
	if !hasSemi {
		return "", "", false
	}
	var rawID, part string
	for pair := range strings.SplitSeq(meta, ":") {
		k, v, hasEq := strings.Cut(pair, "=")
		if !hasEq {
			continue
		}
		switch strings.TrimSpace(k) {
		case "i":
			rawID = strings.TrimSpace(v)
		case "p":
			part = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if rawID == "" || part == "close" || part == "alive" {
		return "", "", false
	}
	return strings.TrimPrefix(rawID, "pantheon-"), strings.TrimSpace(payload), true
}

// SetNotifyModes configures OSC 99 / OSC 9 desktop notification capabilities on StatusReporter.
func (r *StatusReporter) SetNotifyModes(osc99, osc9 bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.osc99Supported, r.osc9Supported = osc99, osc9
	r.mu.Unlock()
}

// Notify emits a desktop notification using OSC 99 when supported or OSC 9 as fallback.
func (r *StatusReporter) Notify(id, title, body string, actions []NotifyAction) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.enabled || r.w == nil {
		return
	}
	var seq string
	switch {
	case r.osc99Supported:
		seq = FormatOSC99Notification(id, title, body, actions)
	case r.osc9Supported:
		seq = FormatOSC9Notification(title, body)
	default:
		return
	}
	if seq != "" {
		_, _ = io.WriteString(r.w, seq)
	}
}

func (r *StatusReporter) UploadKittyImage(seq string) {
	if r == nil || seq == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.w != nil {
		_, _ = io.WriteString(r.w, seq)
	}
}

// ClearKittyImages emits KittyClearAllSeq to clear any placed inline graphics cleanly.
func (r *StatusReporter) ClearKittyImages() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.w != nil {
		_, _ = io.WriteString(r.w, KittyClearAllSeq)
	}
}

// DeleteKittyImage frees one evicted Kitty Graphics image from terminal memory.
func (r *StatusReporter) DeleteKittyImage(id uint32) {
	if r == nil || id == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.w != nil {
		_, _ = io.WriteString(r.w, KittyDeleteImageSeq(id))
	}
}
