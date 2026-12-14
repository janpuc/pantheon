package tui

import (
	"encoding/base64"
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

// StatusReporter deduplicates and emits OSC 7501 escape sequences to a terminal writer.
type StatusReporter struct {
	mu      sync.Mutex
	w       io.Writer
	enabled bool
	lastSeq string
}

// NewStatusReporter creates a reporter targeting w. When enabled is false, Report and Reset are no-ops.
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

// Reset unconditionally emits state=idle (when enabled) so the terminal never retains a stale badge on exit.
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
	if _, err := io.WriteString(r.w, seq); err == nil {
		r.lastSeq = seq
	}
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
