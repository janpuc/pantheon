package tui

import (
	"io"
	"strings"
	"testing"

	"github.com/charmbracelet/x/term"
)

var _ term.File = (*terminalInput)(nil)

type terminalChunks []string

func (r *terminalChunks) Read(p []byte) (int, error) {
	if len(*r) == 0 {
		return 0, io.EOF
	}
	n := copy(p, (*r)[0])
	(*r)[0] = (*r)[0][n:]
	if (*r)[0] == "" {
		*r = (*r)[1:]
	}
	return n, nil
}

func TestTerminalInputDropsLateColorReplies(t *testing.T) {
	for _, suffix := range []string{"\x1b\\", "\x07"} {
		reply := "\x1b]11;rgb:ffff/ffff/ffff" + suffix
		for i := 1; i < len(reply); i++ {
			raw := terminalChunks{"normal", reply[:i], reply[i:] + "x"}
			filter := terminalReplyReader{input: &raw, moreInput: func() bool { return len(raw) > 0 }}
			got, err := io.ReadAll(&filter)
			if err != nil || string(got) != "normalx" {
				t.Errorf("suffix %q split at %d: got %q, err=%v", suffix, i, got, err)
			}
		}
	}
	for _, keys := range []string{"\x1b", "\x1b]", "\x1b[A", "\x1b[200~alpha\x1b[201~", "\x1b]99;i=notification;\x1b\\"} {
		filter := terminalReplyReader{input: strings.NewReader(keys)}
		got, err := io.ReadAll(&filter)
		if err != nil || string(got) != keys {
			t.Errorf("lost normal input %q: got %q, err=%v", keys, got, err)
		}
	}
}
