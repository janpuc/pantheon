package tui

import (
	"bytes"
	"io"
	"os"
)

// terminalInput preserves the terminal descriptor for Bubble Tea's raw mode.
type terminalInput struct {
	*os.File
	terminalReplyReader
}

func newTerminalInput(f *os.File) *terminalInput {
	return &terminalInput{File: f, terminalReplyReader: terminalReplyReader{
		input: f, moreInput: func() bool { return terminalInputReady(f.Fd()) },
	}}
}

func (t *terminalInput) Read(p []byte) (int, error) { return t.terminalReplyReader.Read(p) }

// terminalReplyReader removes color replies before Bubble Tea can parse their framing
// as Alt chords. Non-color OSC replies still reach their existing handlers.
type terminalReplyReader struct {
	input     io.Reader
	moreInput func() bool
	prefix    []byte
	out       []byte
	err       error
	inColor   bool
	inST      bool
}

var colorReplyPrefixes = [][]byte{[]byte("\x1b]10;rgb:"), []byte("\x1b]11;rgb:")}

func (r *terminalReplyReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.out) == 0 && r.err == nil {
		var raw [256]byte
		n, err := r.input.Read(raw[:min(len(p), len(raw))])
		r.err = err
		data := raw[:n]
		if len(r.prefix) > 0 {
			data = append(r.prefix, data...)
			r.prefix = nil
		}
		r.filter(data)
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	if n > 0 {
		return n, nil
	}
	// Let Bubble Tea's cancel reader wait for another read if all bytes were filtered.
	return 0, r.err
}

func (r *terminalReplyReader) filter(data []byte) {
	for len(data) > 0 {
		b := data[0]
		if r.inST {
			r.inST, r.inColor = false, false
			if b == '\\' {
				data = data[1:]
				continue
			}
			r.out = append(r.out, '\x1b')
		}
		if r.inColor {
			switch {
			case b == '\a':
				r.inColor = false
			case b == '\x1b':
				r.inST = true
			case b == '/' || b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F':
			default:
				r.inColor = false
				continue
			}
			data = data[1:]
			continue
		}
		if b == '\x1b' {
			for _, prefix := range colorReplyPrefixes {
				if bytes.HasPrefix(data, prefix) {
					r.inColor = true
					data = data[len(prefix):]
					break
				}
				if bytes.HasPrefix(prefix, data) && r.err == nil && r.moreInput != nil && r.moreInput() {
					r.prefix = bytes.Clone(data)
					return
				}
			}
			if r.inColor {
				continue
			}
		}
		r.out = append(r.out, b)
		data = data[1:]
	}
}
