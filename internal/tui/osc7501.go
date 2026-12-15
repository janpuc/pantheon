package tui

import (
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

// ProgramState defines the allowed states in the OSC 7501 Program Status Protocol.
// Spec: https://www.superlogical.com/rex/docs/build/program-status
type ProgramState string

const (
	ProgramStateIdle    ProgramState = "idle"
	ProgramStateWorking ProgramState = "working"
	ProgramStateDone    ProgramState = "done"
	ProgramStateBlocked ProgramState = "blocked"
	ProgramStateError   ProgramState = "error"
)

// BlockedKind classifies why a program is blocked (valid only when State == ProgramStateBlocked).
type BlockedKind string

const (
	BlockedKindNone       BlockedKind = ""
	BlockedKindPermission BlockedKind = "permission"
	BlockedKindQuestion   BlockedKind = "question"
	BlockedKindAuth       BlockedKind = "auth"
)

// ProgramStatus is one OSC 7501 status report payload.
type ProgramStatus struct {
	State   ProgramState
	App     string
	Kind    BlockedKind
	Message string
}

const (
	// ProgramStatusQuery is the optional OSC 7501 feature detection query.
	ProgramStatusQuery = "\x1b]7501;?\x1b\\"
	// maxProgramStatusMessageBytes matches the OSC 7501 spec limit (2048 decoded UTF-8 bytes -> <=2732 base64 bytes).
	maxProgramStatusMessageBytes = 2048
	defaultProgramStatusApp      = "pantheon"
)

var (
	osc7501AppPattern   = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}$`)
	osc7501ReplyPattern = regexp.MustCompile(`^\x1b\]7501;\?[^\x07\x1b]*(?:\x07|\x1b\\)$`)
)

// IsProgramStatusReply returns true if seq matches a terminal reply to ProgramStatusQuery.
func IsProgramStatusReply(seq string) bool {
	return osc7501ReplyPattern.MatchString(seq)
}

// sanitizeProgramStatusMessage strips ASCII and C1 control characters, collapses newlines to spaces,
// trims surrounding whitespace, and truncates safely on UTF-8 rune boundaries to <= 2048 bytes.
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
			// Strip control characters so terminals never discard the OSC 7501 report.
			continue
		default:
			b.WriteRune(r)
		}
	}
	cleaned := strings.TrimSpace(b.String())
	return truncateUTF8Bytes(cleaned, maxProgramStatusMessageBytes)
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	byteCount := 0
	lastValid := 0
	for i, r := range s {
		sz := utf8.RuneLen(r)
		if sz < 0 {
			sz = 1
		}
		if byteCount+sz > maxBytes {
			break
		}
		byteCount += sz
		lastValid = i + sz
	}
	return s[:lastValid]
}

// FormatProgramStatus encodes a ProgramStatus into an OSC 7501 escape sequence:
// \x1b]7501;state=<state>:app=pantheon[:kind=<kind>][:msg=<base64-utf8>]\x1b\\
func FormatProgramStatus(st ProgramStatus) string {
	state := st.State
	if state == "" {
		state = ProgramStateIdle
	}
	app := st.App
	if app == "" {
		app = defaultProgramStatusApp
	}

	pairs := make([]string, 0, 4)
	pairs = append(pairs, "state="+string(state))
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

// ShouldEmitProgramStatus determines whether OSC 7501 reporting should be active for the current process.
// PANTHEON_PROGRAM_STATUS=0|false|no|off explicitly disables it;
// PANTHEON_PROGRAM_STATUS=1|true|yes|on explicitly enables it when a TTY is attached;
// otherwise it defaults to enabled on any non-dumb TTY.
func ShouldEmitProgramStatus(isTTY bool, getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	raw := strings.ToLower(strings.TrimSpace(getenv("PANTHEON_PROGRAM_STATUS")))
	switch raw {
	case "0", "false", "no", "off":
		return false
	case "1", "true", "yes", "on":
		return isTTY
	}
	if !isTTY {
		return false
	}
	term := strings.ToLower(strings.TrimSpace(getenv("TERM")))
	if term == "dumb" {
		return false
	}
	return true
}

func stdoutIsTTY() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// FormatTerminalTitle builds an OSC 0 (icon + window title) sequence using the canonical
// "Φ Pantheon › <topic>" / "Φ (N) Pantheon › <topic>" brand motif with zero slashes or middle dots.
// While working, active callers pulse "›" <-> "»" cleanly without replacing "Pantheon".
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

// ProgressState defines OSC 9;4 progress bar states (0=clear, 1=normal, 2=error, 3=indeterminate).
type ProgressState int

const (
	ProgressClear         ProgressState = 0
	ProgressNormal        ProgressState = 1
	ProgressError         ProgressState = 2
	ProgressIndeterminate ProgressState = 3
)

// FormatProgressBar builds an OSC 9;4 progress bar sequence (\x1b]9;4;<state>;<pct>\x1b\\).
func FormatProgressBar(state ProgressState, pct int) string {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return fmt.Sprintf("\x1b]9;4;%d;%d\x1b\\", int(state), pct)
}

// StatusReporter deduplicates and emits OSC 7501, OSC 0 title, and OSC 9;4 progress sequences.
type StatusReporter struct {
	mu           sync.Mutex
	w            io.Writer
	enabled      bool
	lastSeq      string
	lastTitle    string
	lastProgress string
}

// NewStatusReporter creates a reporter targeting w. When enabled is false, all writes are no-ops.
func NewStatusReporter(w io.Writer, enabled bool) *StatusReporter {
	return &StatusReporter{
		w:       w,
		enabled: enabled && w != nil,
	}
}

// NewDefaultStatusReporter configures a reporter for os.Stdout using PANTHEON_PROGRAM_STATUS and TTY detection.
func NewDefaultStatusReporter() *StatusReporter {
	return NewStatusReporter(os.Stdout, ShouldEmitProgramStatus(stdoutIsTTY(), os.Getenv))
}

// Report emits st if enabled and the encoded sequence differs from the last emitted report.
func (r *StatusReporter) Report(st ProgramStatus) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.enabled || r.w == nil {
		return
	}
	seq := FormatProgramStatus(st)
	if seq == r.lastSeq {
		return
	}
	if _, err := io.WriteString(r.w, seq); err == nil {
		r.lastSeq = seq
	}
}

// SetTitle emits an OSC 0 terminal title ("Pantheon" / "Pantheon / <context>") when changed.
func (r *StatusReporter) SetTitle(contextLabel string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.enabled || r.w == nil {
		return
	}
	seq := FormatTerminalTitle(contextLabel)
	if seq == r.lastTitle {
		return
	}
	if _, err := io.WriteString(r.w, seq); err == nil {
		r.lastTitle = seq
	}
}

// SetProgress emits an OSC 9;4 progress bar sequence when changed.
func (r *StatusReporter) SetProgress(state ProgressState, pct int) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.enabled || r.w == nil {
		return
	}
	seq := FormatProgressBar(state, pct)
	if seq == r.lastProgress {
		return
	}
	if _, err := io.WriteString(r.w, seq); err == nil {
		r.lastProgress = seq
	}
}

// Reset unconditionally emits OSC 7501 state=idle and clears OSC 9;4 progress on exit.
func (r *StatusReporter) Reset() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.enabled || r.w == nil {
		return
	}
	seq := FormatProgramStatus(ProgramStatus{State: ProgramStateIdle, App: defaultProgramStatusApp})
	progClear := FormatProgressBar(ProgressClear, 0)
	if _, err := io.WriteString(r.w, seq+progClear); err == nil {
		r.lastSeq = seq
		r.lastProgress = progClear
	}
}

// FormatOSC52Copy encodes text as a standard OSC 52 clipboard write sequence (\x1b]52;c;<base64>\x1b\\)
// so copying works natively over SSH and remote terminals like Rex, Ghostty, and iTerm2.
func FormatOSC52Copy(text string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x1b\\"
}

// CopyClipboard emits an OSC 52 clipboard sequence directly to the terminal writer.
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

// FirstLine returns the concise first non-empty line of text for OSC 7501 msg payloads.
func FirstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			return truncateStr(s, 140)
		}
	}
	return ""
}
