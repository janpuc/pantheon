package tui

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/muesli/termenv"
)

// envFunc builds a getenv function from a map.
func envFunc(env map[string]string) func(string) string {
	return func(k string) string { return env[k] }
}

// TestDetectColorProfile checks the colour depth of the common terminals.
func TestDetectColorProfile(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want termenv.Profile
	}{
		{"no colour", map[string]string{"TERM": "xterm-256color", "NO_COLOR": "1"}, termenv.Ascii},
		{"dumb terminal", map[string]string{"TERM": "dumb"}, termenv.Ascii},
		{"plain xterm", map[string]string{"TERM": "xterm"}, termenv.ANSI},
		{"256 colours", map[string]string{"TERM": "xterm-256color"}, termenv.ANSI256},
		{"true colour", map[string]string{"TERM": "xterm", "COLORTERM": "truecolor"}, termenv.TrueColor},
		{"rex terminal", map[string]string{"TERM": "xterm-rex"}, termenv.TrueColor},
	}
	for _, tc := range cases {
		if got := DetectColorProfile(true, envFunc(tc.env)); got != tc.want {
			t.Fatalf("%s: expected profile %v, got %v", tc.name, tc.want, got)
		}
	}
}

func TestTerminalFrameColorProfiles(t *testing.T) {
	prev := ColorProfile()
	t.Cleanup(func() { SetColorProfile(prev) })
	sgr := regexp.MustCompile(`\x1b\[([0-9;]*)m`)
	for _, tc := range []struct {
		name, term, colorterm, noColor string
		want                           string
	}{
		{"16", "xterm", "", "", "basic"},
		{"256", "xterm-256color", "", "", "indexed"},
		{"truecolor", "xterm", "truecolor", "", "rgb"},
		{"no color", "xterm-256color", "", "1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ConfigureTerminal("dark", true, envFunc(map[string]string{
				"TERM": tc.term, "TERM_PROGRAM": "rex", "COLORTERM": tc.colorterm, "NO_COLOR": tc.noColor,
			}))
			m := NewModel(nil, "")
			m.width, m.height = 80, 24
			var buf bytes.Buffer
			if _, err := NewTerminalWriter(&buf, nil).Write([]byte(m.View())); err != nil {
				t.Fatal(err)
			}
			families, emphasis := map[string]bool{}, map[string]bool{}
			for _, seq := range sgr.FindAllStringSubmatch(buf.String(), -1) {
				parts := strings.Split(seq[1], ";")
				for i := 0; i < len(parts); i++ {
					switch p := parts[i]; {
					case (p == "38" || p == "48") && i+1 < len(parts):
						if parts[i+1] == "2" {
							families["rgb"] = true
							i += 4
						} else if parts[i+1] == "5" {
							families["indexed"] = true
							i += 2
						}
					case (p >= "30" && p <= "37") || (p >= "40" && p <= "47") || (p >= "90" && p <= "97") || (p >= "100" && p <= "107"):
						families["basic"] = true
					default:
						emphasis[p] = true
					}
				}
			}
			if (tc.want == "" && len(families) != 0) || (tc.want != "" && (len(families) != 1 || !families[tc.want])) {
				t.Errorf("wanted %q SGR family, got %v", tc.want, families)
			}
			if tc.noColor != "" && (!emphasis["1"] || !emphasis["4"] || !emphasis["7"]) {
				t.Errorf("lost emphasis in no color: %v", emphasis)
			}
		})
	}
}

// TestDetectColorProfileNeedsATerminal checks that a pipe gets no colour.
func TestDetectColorProfileNeedsATerminal(t *testing.T) {
	if got := DetectColorProfile(false, envFunc(map[string]string{"TERM": "xterm-256color"})); got != termenv.Ascii {
		t.Fatalf("expected no colour without a terminal, got %v", got)
	}
}

// TestTerminalWriterWrapsEveryWriteInSyncMarkers checks the synchronized output markers.
func TestTerminalWriterWrapsEveryWriteInSyncMarkers(t *testing.T) {
	var buf bytes.Buffer
	w := NewTerminalWriter(&buf, nil)
	n, err := w.Write([]byte("frame-1"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != len("frame-1") {
		t.Fatalf("expected the write to report %d bytes, got %d", len("frame-1"), n)
	}
	out := buf.String()
	if !strings.HasPrefix(out, SyncOutputBegin) {
		t.Fatalf("expected the write to start with the sync marker, got %q", out)
	}
	if !strings.HasSuffix(out, SyncOutputEnd) {
		t.Fatalf("expected the write to end with the sync marker, got %q", out)
	}
	if !strings.Contains(out, "frame-1") {
		t.Fatalf("expected the frame inside the markers, got %q", out)
	}

	buf.Reset()
	if _, err := w.Write([]byte("frame-2")); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out = buf.String()
	if !strings.HasPrefix(out, SyncOutputBegin) || !strings.HasSuffix(out, SyncOutputEnd) {
		t.Fatalf("expected every write to be framed, got %q", out)
	}
}

// TestTerminalWriterParksTheCursorAtTheCaret checks the caret parking.
func TestTerminalWriterParksTheCursorAtTheCaret(t *testing.T) {
	caret := &caretTracker{}
	caret.row.Store(3)
	caret.col.Store(5)
	caret.visible.Store(true)

	var buf bytes.Buffer
	w := NewTerminalWriter(&buf, caret)
	if _, err := w.Write([]byte("frame")); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "\x1b7") {
		t.Fatalf("expected the cursor to be saved, got %q", out)
	}
	if !strings.Contains(out, "\x1b[4;6H") {
		t.Fatalf("expected the cursor to be parked at the caret, got %q", out)
	}

	// The next frame restores the parked cursor before it draws.
	buf.Reset()
	if _, err := w.Write([]byte("next")); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out = buf.String()
	if !strings.Contains(out, "\x1b8") {
		t.Fatalf("expected the parked cursor to be restored, got %q", out)
	}
}

// TestTerminalWriterWithoutACaretWritesPlainFrames checks a writer with no caret.
func TestTerminalWriterWithoutACaretWritesPlainFrames(t *testing.T) {
	var buf bytes.Buffer
	w := NewTerminalWriter(&buf, nil)
	if _, err := w.Write([]byte("frame")); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(buf.String(), "\x1b7") {
		t.Fatalf("expected no cursor parking without a caret, got %q", buf.String())
	}
}
