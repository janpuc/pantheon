package tui

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// ErrNoTerminal is returned when the TUI is started without an interactive terminal.
var ErrNoTerminal = errors.New(`pantheon needs a terminal. For one shot use: pantheon in <space> -p "prompt"`)

// DetectColorProfile decides how much colour to emit. NO_COLOR removes colour and keeps
// bold, underline and reverse. A plain TERM gets the 16 colour roles, a 256 colour TERM
// gets 256, and truecolor is used only when the terminal says it supports it.
func DetectColorProfile(isTTY bool, getenv func(string) string) termenv.Profile {
	if getenv == nil {
		getenv = os.Getenv
	}
	term := strings.ToLower(strings.TrimSpace(getenv("TERM")))
	if getenv("NO_COLOR") != "" || !isTTY || term == "dumb" {
		return termenv.Ascii
	}
	colorterm := strings.ToLower(strings.TrimSpace(getenv("COLORTERM")))
	switch {
	case colorterm == "truecolor" || colorterm == "24bit":
		return termenv.TrueColor
	case strings.Contains(term, "direct") || strings.Contains(term, "truecolor"):
		return termenv.TrueColor
	}
	for _, known := range []string{"kitty", "ghostty", "wezterm", "alacritty", "foot", "rex", "contour", "iterm"} {
		if strings.Contains(term, known) {
			return termenv.TrueColor
		}
	}
	if strings.Contains(term, "256color") {
		return termenv.ANSI256
	}
	return termenv.ANSI
}

var (
	activeProfileMu sync.RWMutex
	activeProfile   = termenv.TrueColor
)

// SetColorProfile applies one colour depth to every renderer of the TUI: Lip Gloss styles,
// the markdown renderer and the hand drawn emblem.
func SetColorProfile(p termenv.Profile) {
	activeProfileMu.Lock()
	changed := activeProfile != p
	activeProfile = p
	activeProfileMu.Unlock()
	// Termenv's ASCII profile strips emphasis too. Keep it until the writer removes color.
	lipgloss.SetColorProfile(pick(p == termenv.Ascii, termenv.ANSI, p))
	if changed {
		cachedDarkTheme, cachedLightTheme = buildTheme(darkPalette, nil), buildTheme(lightPalette, nil)
	}
}

// ColorProfile returns the colour depth in use.
func ColorProfile() termenv.Profile {
	activeProfileMu.RLock()
	defer activeProfileMu.RUnlock()
	return activeProfile
}

// reducedColor reports whether selection and focus need an attribute besides colour.
func reducedColor() bool { return ColorProfile() == termenv.Ascii || ColorProfile() == termenv.ANSI }

// ConfigureTerminal fixes the colour depth and the background kind before the first frame.
// The theme is always explicit, so the terminal is never asked for its background colour.
func ConfigureTerminal(themeName string, isTTY bool, getenv func(string) string) termenv.Profile {
	lipgloss.SetHasDarkBackground(!strings.EqualFold(strings.TrimSpace(themeName), "light"))
	p := DetectColorProfile(isTTY, getenv)
	SetColorProfile(p)
	return p
}

// profileFG returns the SGR sequence for an RGB foreground at the active colour depth.
func profileFG(r, g, b int) string {
	p := ColorProfile()
	if p == termenv.Ascii {
		return ""
	}
	c := p.Color(fmt.Sprintf("#%02x%02x%02x", r, g, b))
	if c == nil {
		return ""
	}
	return "\x1b[" + c.Sequence(false) + "m"
}

// TerminalWriter frames every write in synchronized output markers, which terminals that
// do not know the mode ignore, and parks the hardware cursor at the composer caret after
// each frame so input methods and screen magnifiers follow the text position.
type TerminalWriter struct {
	mu     sync.Mutex
	w      io.Writer
	caret  *caretTracker
	parked bool
}

// NewTerminalWriter wraps w. caret may be nil.
func NewTerminalWriter(w io.Writer, caret *caretTracker) *TerminalWriter {
	return &TerminalWriter{w: w, caret: caret}
}

// Fd, Read and Close let Bubble Tea see the wrapped terminal. Without them the
// program takes the writer for a plain stream, never reads the window size and
// stays at 80 columns and 24 rows.
func (t *TerminalWriter) Fd() uintptr {
	if t != nil {
		if f, ok := t.w.(interface{ Fd() uintptr }); ok {
			return f.Fd()
		}
	}
	return ^uintptr(0)
}

func (t *TerminalWriter) Read(p []byte) (int, error) {
	if t != nil {
		if r, ok := t.w.(io.Reader); ok {
			return r.Read(p)
		}
	}
	return 0, io.EOF
}

// Close leaves the wrapped terminal open. The process owns it.
func (t *TerminalWriter) Close() error { return nil }

func (t *TerminalWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if t == nil || t.w == nil {
		return 0, io.ErrClosedPipe
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	buf := make([]byte, 0, len(p)+48)
	buf = append(buf, SyncOutputBegin...)
	if t.parked {
		buf = append(buf, "\x1b8"...)
		t.parked = false
	}
	buf = append(buf, p...)
	if t.caret != nil && t.caret.visible.Load() && !leavesAltScreen(p) {
		buf = append(buf, "\x1b7"...)
		buf = append(buf, fmt.Sprintf("\x1b[%d;%dH", t.caret.row.Load()+1, t.caret.col.Load()+1)...)
		t.parked = true
	}
	buf = append(buf, SyncOutputEnd...)
	out := buf
	if ColorProfile() == termenv.Ascii {
		out = stripColorSGR(buf)
	}
	if _, err := t.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

var sgrSeqRe = regexp.MustCompile(`\x1b\[([0-9;]*)m`)

// stripColorSGR removes ANSI foreground and background color parameters while keeping
// emphasis attributes (bold, dim, italic, underline, reverse) for NO_COLOR mode.
func stripColorSGR(in []byte) []byte {
	return sgrSeqRe.ReplaceAllFunc(in, func(seq []byte) []byte {
		inner := string(seq[2 : len(seq)-1])
		if inner == "" {
			return seq
		}
		parts := strings.Split(inner, ";")
		kept := make([]string, 0, len(parts))
		for i := 0; i < len(parts); i++ {
			code, err := strconv.Atoi(parts[i])
			if err != nil {
				continue
			}
			switch {
			case code == 38 || code == 48:
				if i+1 < len(parts) {
					switch parts[i+1] {
					case "5":
						i += 2
					case "2":
						i += 4
					}
				}
			case (code >= 30 && code <= 37) || (code >= 40 && code <= 47) ||
				(code >= 90 && code <= 97) || (code >= 100 && code <= 107) ||
				code == 39 || code == 49:
				// Strip color code.
			default:
				kept = append(kept, parts[i])
			}
		}
		if len(kept) == 0 {
			return nil
		}
		return []byte("\x1b[" + strings.Join(kept, ";") + "m")
	})
}

// leavesAltScreen reports whether a write restores the main screen, after which the cursor
// must be left where the shell expects it.
func leavesAltScreen(p []byte) bool { return strings.Contains(string(p), "\x1b[?1049l") }
