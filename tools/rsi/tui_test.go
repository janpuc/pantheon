package main

import (
	"context"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestCountSGR(t *testing.T) {
	tests := []struct {
		name, stream string
		want         colorCount
	}{
		{"plain attributes", "\x1b[0m\x1b[1m\x1b[4;7m\x1b[39;49m\x1b[m", colorCount{}},
		{"truecolor foreground", "\x1b[38;2;10;20;30m", colorCount{truecolor: 1}},
		{"combined", "\x1b[1;38;2;31;41;91;48;2;38;5;100m", colorCount{truecolor: 2}},
		{"indexed", "\x1b[38;5;38m\x1b[1;48;5;2m", colorCount{indexed: 2}},
		{"colon form", "\x1b[38:2::1:2:3;48:5:9;1m", colorCount{truecolor: 1, indexed: 1}},
		{"basic", "\x1b[31;47m\x1b[96;101m", colorCount{basic: 4}},
		{"colour after extended", "\x1b[38;5;200;32m", colorCount{indexed: 1, basic: 1}},
		{"private and non SGR", "\x1b[>4;2m\x1b[?1049h\x1b[38;2H 38;2;1;2;3", colorCount{}},
	}
	for _, tc := range tests {
		if got := countSGR(tc.stream); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAltScreen(t *testing.T) {
	if altScreenEntered("hello") || !altScreenEntered("x"+altEnter+"y") {
		t.Error("enter detection")
	}
	tests := []struct {
		name, stream string
		want         bool
	}{
		{"never left", altEnter + "frame", false},
		{"clean exit", altEnter + "frame" + altLeave, true},
		{"mode resets follow", altEnter + altLeave + "\x1b[?25h\x1b[?1002l\x1b]0;\x07\r\n", true},
		{"text follows", altEnter + altLeave + "error: boom", false},
		{"entered again", altEnter + altLeave + altEnter, false},
		{"nothing", "", false},
	}
	for _, tc := range tests {
		if got := altScreenExited(tc.stream); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
}

func TestFindPanic(t *testing.T) {
	for _, stream := range []string{
		"\x1b[31mpanic: boom\x1b[0m",
		"ok\r\ngoroutine 1 [running]:\r\n",
		"x\x1b[3;1Hruntime error: index out of range",
		"Caught panic:",
		"terminal UI recovered from an unexpected error: boom",
	} {
		if findPanic(stream) == "" {
			t.Errorf("missed %q", stream)
		}
	}
	for _, stream := range []string{"", "Forge is running", "one goroutine per run"} {
		if got := findPanic(stream); got != "" {
			t.Errorf("false positive %q", got)
		}
	}
}

func TestCopyLawViolations(t *testing.T) {
	bad := "Loading" + "\u2026"
	stream := "\x1b[38;2;1;2;3mLoad\x1b[1ming" + "\u2026" + "\x1b[0m\r\nfine - here\r\n" + bad + "\r\na " + "\u2014" + " b\x1b[5;1H1" + "\u2013" + "2" +
		"\x1b]0;title " + "\u2014" + "\x07"
	got := copyLawViolations(stream)
	want := []string{bad, "a " + "\u2014" + " b", "1" + "\u2013" + "2"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := copyLawViolations("plain \u2192 text - with dots."); len(got) != 0 {
		t.Errorf("false positive %q", got)
	}
}

func TestResizedTo(t *testing.T) {
	frame := func(width int) string {
		return syncBegin + strings.Repeat("\x1b[1m"+strings.Repeat("x", width)+"\r\n", resizeRedrawLines)
	}
	if !resizedTo(frame(78), 80) || !resizedTo(frame(80)+frame(140), 140) {
		t.Error("a full redraw at the new width was not seen")
	}
	// The old bug: the terminal grows and the frames stay 80 columns wide.
	if resizedTo(frame(80), 140) {
		t.Error("an 80 column frame passed for 140 columns")
	}
	if resizedTo(frame(120), 80) {
		t.Error("a stale wide frame passed for 80 columns")
	}
	if resizedTo(syncBegin+strings.Repeat("x", 140), 140) {
		t.Error("a single line passed for a redraw")
	}
}

func TestFreePorts(t *testing.T) {
	ports, err := freePorts(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(ports) != 2 || ports[0] == ports[1] {
		t.Fatalf("ports = %v", ports)
	}
	for _, port := range ports {
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			t.Errorf("port %d is not free: %v", port, err)
			continue
		}
		l.Close()
	}
}

func TestTUIRecorder(t *testing.T) {
	rec := &tuiRecorder{env: tuiEnv{token: "run-token-value"}, suite: Suite{Name: "tui", Status: StatusPass}}
	rec.add("resize", 0, nil, "drawn")
	rec.add("quit", 0, joined([]string{"still running"}), "run-token-value "+"\u2026")
	if rec.suite.Status != StatusFail || len(rec.found) != 1 {
		t.Fatalf("suite %+v, found %+v", rec.suite, rec.found)
	}
	s := rec.found[0]
	if s.Rule != "tui-quit" || s.Severity != SeverityHigh || !strings.Contains(s.Hint, "internal/tui") {
		t.Errorf("shortcoming = %+v", s)
	}
	out := rec.suite.Checks[1].OutputTail
	if strings.Contains(out, "run-token-value") || strings.Contains(out, "\u2026") {
		t.Errorf("output not cleaned: %q", out)
	}
	for name, hint := range tuiHints {
		if !strings.Contains(hint, "internal/tui") {
			t.Errorf("hint of %s names no file: %q", name, hint)
		}
	}
}

func TestTUISetupFailureSkips(t *testing.T) {
	suite, found := runTUI(context.Background(), options{repo: fakeRepo(t), out: t.TempDir()})
	if suite.Status != StatusSkipped || suite.Reason == "" {
		t.Fatalf("suite = %+v", suite)
	}
	if len(found) != 1 || found[0].Rule != "tui-setup" || found[0].Severity != SeverityHigh {
		t.Fatalf("found = %+v", found)
	}
}

func TestTUIEndToEnd(t *testing.T) {
	if os.Getenv("RSI_TUI_E2E") != "1" {
		t.Skip("set RSI_TUI_E2E=1 to build and drive the real TUI")
	}
	repo, err := findRepo("")
	if err != nil {
		t.Fatal(err)
	}
	suite, found := runTUI(context.Background(), options{repo: repo, out: t.TempDir()})
	// Failing checks are findings about the TUI, not about the suite.
	if suite.Status == StatusSkipped || len(suite.Checks) != 6 {
		t.Fatalf("suite = %+v", suite)
	}
	for _, s := range found {
		t.Log(s.Rule, s.Message)
	}
}
