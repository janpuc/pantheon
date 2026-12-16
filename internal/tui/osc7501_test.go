package tui

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
)

func TestFormatProgramStatusExactWireFormat(t *testing.T) {
	// 1. Idle minimal report.
	gotIdle := FormatProgramStatus(ProgramStatus{State: ProgramStateIdle})
	wantIdle := "\x1b]7501;state=idle:app=pantheon\x1b\\"
	if gotIdle != wantIdle {
		t.Fatalf("idle mismatch: got %q, want %q", gotIdle, wantIdle)
	}

	// 2. Working report with UTF-8 message base64-encoded.
	gotWork := FormatProgramStatus(ProgramStatus{
		State:   ProgramStateWorking,
		Message: "demo: verify (gpt-6.3-astra)",
	})
	wantMsg := base64.StdEncoding.EncodeToString([]byte("demo: verify (gpt-6.3-astra)"))
	wantWork := "\x1b]7501;state=working:app=pantheon:msg=" + wantMsg + "\x1b\\"
	if gotWork != wantWork {
		t.Fatalf("working mismatch: got %q, want %q", gotWork, wantWork)
	}

	// 3. Blocked report includes kind=question / permission / auth.
	gotBlocked := FormatProgramStatus(ProgramStatus{
		State:   ProgramStateBlocked,
		Kind:    BlockedKindQuestion,
		Message: "Approve & Ship: todo-demo",
	})
	wantBlocked := "\x1b]7501;state=blocked:app=pantheon:kind=question:msg=" +
		base64.StdEncoding.EncodeToString([]byte("Approve & Ship: todo-demo")) + "\x1b\\"
	if gotBlocked != wantBlocked {
		t.Fatalf("blocked mismatch: got %q, want %q", gotBlocked, wantBlocked)
	}

	// 4. Kind-only-on-blocked rule: kind MUST be omitted for non-blocked states.
	for _, st := range []ProgramState{ProgramStateIdle, ProgramStateWorking, ProgramStateDone, ProgramStateError} {
		got := FormatProgramStatus(ProgramStatus{
			State: st,
			Kind:  BlockedKindPermission,
		})
		if strings.Contains(got, ":kind=") {
			t.Fatalf("kind must only be emitted when state=blocked, got %q for state=%s", got, st)
		}
	}
}

func TestFormatProgramStatusControlCharStrippingAndUTF8Truncation(t *testing.T) {
	// 1. Control chars (BEL, ESC, NUL, DEL, C1) are stripped; newlines become spaces.
	raw := "Line 1\x07\x1b[31m\x00\nLine 2\x7f\u0085OK"
	seq := FormatProgramStatus(ProgramStatus{
		State:   ProgramStateError,
		Message: raw,
	})
	idx := strings.Index(seq, "msg=")
	if idx < 0 {
		t.Fatalf("expected msg= in %q", seq)
	}
	b64 := strings.TrimSuffix(seq[idx+4:], "\x1b\\")
	decoded, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("base64 decode failed: %v", err)
	}
	gotText := string(decoded)
	if strings.ContainsAny(gotText, "\x00\x07\x1b\x7f\n\r") {
		t.Fatalf("decoded message still contains control chars: %q", gotText)
	}
	if gotText != "Line 1[31m Line 2OK" {
		t.Fatalf("unexpected sanitized message: %q", gotText)
	}

	// 2. 2048-byte UTF-8 boundary truncation (3-byte runes never split mid-rune).
	longUTF8 := strings.Repeat("ą", 1500) // 1500 * 2 = 3000 bytes
	seqLong := FormatProgramStatus(ProgramStatus{
		State:   ProgramStateWorking,
		Message: longUTF8,
	})
	idx = strings.Index(seqLong, "msg=")
	b64Long := strings.TrimSuffix(seqLong[idx+4:], "\x1b\\")
	decodedLong, err := base64.StdEncoding.DecodeString(b64Long)
	if err != nil {
		t.Fatalf("base64 decode long failed: %v", err)
	}
	if len(decodedLong) > 2048 {
		t.Fatalf("expected <=2048 UTF-8 bytes, got %d", len(decodedLong))
	}
	if !utf8.Valid(decodedLong) {
		t.Fatalf("truncated UTF-8 message is invalid UTF-8")
	}
	if len(decodedLong) != 2048 {
		t.Fatalf("expected exact 2048 bytes for 2-byte runes, got %d", len(decodedLong))
	}
}

func TestShouldEmitProgramStatusEnvOverride(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	if ShouldEmitProgramStatus(true, env(map[string]string{"PANTHEON_PROGRAM_STATUS": "0"})) {
		t.Fatal("PANTHEON_PROGRAM_STATUS=0 must disable reporting even on TTY")
	}
	if ShouldEmitProgramStatus(true, env(map[string]string{"PANTHEON_PROGRAM_STATUS": "false"})) {
		t.Fatal("PANTHEON_PROGRAM_STATUS=false must disable reporting")
	}
	if !ShouldEmitProgramStatus(true, env(map[string]string{"PANTHEON_PROGRAM_STATUS": "1", "TERM": "dumb"})) {
		t.Fatal("PANTHEON_PROGRAM_STATUS=1 must enable reporting on TTY even with TERM=dumb")
	}
	if ShouldEmitProgramStatus(false, env(map[string]string{"PANTHEON_PROGRAM_STATUS": "1"})) {
		t.Fatal("reporting must stay off when no TTY is attached")
	}
	if ShouldEmitProgramStatus(true, env(map[string]string{"TERM": "dumb"})) {
		t.Fatal("default must stay off on TERM=dumb")
	}
	if !ShouldEmitProgramStatus(true, env(map[string]string{"TERM": "xterm-256color"})) {
		t.Fatal("default must enable on non-dumb TTY")
	}
}

func TestStatusReporterTransitionsAndExitReset(t *testing.T) {
	var buf bytes.Buffer
	rep := NewStatusReporter(&buf, true)

	m := NewModel(NewClient("http://127.0.0.1:1", ""), "")
	m.statusReporter = rep

	// 1. Working when streaming reply.
	m.streaming = true
	m.items = []ChatItem{{Role: "assistant", Model: "gemini/gemini-4-neon", Streaming: true}}
	m.syncProgramStatus()
	if !strings.Contains(buf.String(), "\x1b]7501;state=working:app=pantheon:msg=") {
		t.Fatalf("expected working report during stream, got %q", buf.String())
	}

	// Deduplication: repeating identical state writes nothing extra.
	prevLen := buf.Len()
	m.syncProgramStatus()
	if buf.Len() != prevLen {
		t.Fatalf("expected duplicate status report to be suppressed")
	}

	// 2. Done when stream finishes cleanly (and no waiting inbox cards).
	buf.Reset()
	updated, _ := m.handleStreamChunk(streamChunkMsg{
		chunk: SSEChunk{Event: "done", Final: &engine.TurnResult{Model: "gemini/gemini-4-neon", Text: "All good"}},
	})
	m = updated.(Model)
	if !strings.Contains(buf.String(), "\x1b]7501;state=done:app=pantheon:msg=") {
		t.Fatalf("expected done report on stream finish, got %q", buf.String())
	}

	// 3. Blocked (kind=question) ONLY when Forge has an open ready/gate change (legacy inbox does not ghost-block).
	buf.Reset()
	updated, _ = m.Update(inboxMsg{
		cards: []brain.Task{{ID: "t1", ProjectID: "todo-demo", Title: "Legacy inbox card"}},
	})
	m = updated.(Model)
	if strings.Contains(buf.String(), "state=blocked") {
		t.Fatalf("legacy inboxMsg must not trigger ghost blocked status, got %q", buf.String())
	}

	buf.Reset()
	updated, _ = m.Update(forgeChangesMsg{
		changes: []brain.ForgeChange{{ID: "chg-1", SpaceID: "todo-demo", Title: "Add SQLite store", Status: brain.ForgeStatusReady}},
	})
	m = updated.(Model)
	wantBlocked := FormatProgramStatus(ProgramStatus{
		State:   ProgramStateBlocked,
		App:     defaultProgramStatusApp,
		Kind:    BlockedKindQuestion,
		Message: "todo-demo ready to land in Forge",
	})
	if !strings.Contains(buf.String(), wantBlocked) {
		t.Fatalf("expected blocked kind=question on ready Forge change (%q), got %q", wantBlocked, buf.String())
	}

	// 4. Error when a stream error occurs.
	buf.Reset()
	updated, _ = m.handleStreamChunk(streamChunkMsg{
		chunk: SSEChunk{Event: "error", Err: errString("gateway timeout")},
	})
	m = updated.(Model)
	if !strings.Contains(buf.String(), "\x1b]7501;state=error:app=pantheon:msg=") {
		t.Fatalf("expected error report on stream error, got %q", buf.String())
	}

	// 5. Reset unconditionally emits state=idle and clears OSC 9;4 progress on TUI exit.
	buf.Reset()
	rep.Reset()
	if buf.String() != "\x1b]7501;state=idle:app=pantheon\x1b\\\x1b]9;4;0;0\x1b\\" {
		t.Fatalf("expected idle + progress clear on exit, got %q", buf.String())
	}

	// 6. OSC 0 title (zero middle dots) and OSC 9;4 worker build progress emit cleanly.
	buf.Reset()
	m.project = "todo-demo"
	m.lastOutcome = ""
	m.status = &StatusPayload{
		ActiveRuns: 1,
		RecentRuns: []brain.Run{{ID: "r1", ProjectID: "todo-demo", Status: "running", Model: "sub/codex/gpt-6.3-astra"}},
		ActiveRunSteps: map[string]brain.RunStep{
			"r1": {RunID: "r1", Phase: "verify", Model: "sub/codex/gpt-6.3-astra"},
		},
	}
	m.syncProgramStatus()
	out := buf.String()
	if !strings.Contains(out, "\x1b]0;Φ (1) Pantheon › todo-demo\x1b\\") {
		t.Fatalf("expected OSC 0 title with waiting count and project, got %q", out)
	}
	if strings.Contains(out, "⌶") || strings.Contains(out, "·") || strings.Contains(out, "/") {
		t.Fatalf("expected clean Φ Pantheon › title without slashes or dots, got %q", out)
	}
	if !strings.Contains(out, "\x1b]9;4;1;80\x1b\\") {
		t.Fatalf("expected OSC 9;4;1;80 progress bar for verify phase, got %q", out)
	}

	// Verify dynamic tab titles with waiting inbox card (N=1) and zero waiting (N=0).
	buf.Reset()
	m.project = ""
	m.activeTab = TabInbox
	m.syncProgramStatus()
	if !strings.Contains(buf.String(), "\x1b]0;Φ (1) Pantheon › Inbox\x1b\\") {
		t.Fatalf("expected OSC 0 title for Φ (1) Pantheon › Inbox, got %q", buf.String())
	}
	buf.Reset()
	m.activeTab = TabProjects
	m.syncProgramStatus()
	if !strings.Contains(buf.String(), "\x1b]0;Φ (1) Pantheon › Projects\x1b\\") {
		t.Fatalf("expected OSC 0 title for Φ (1) Pantheon › Projects, got %q", buf.String())
	}
	buf.Reset()
	m.activeTab = TabStream
	m.syncProgramStatus()
	if !strings.Contains(buf.String(), "\x1b]0;Φ (1) Pantheon\x1b\\") {
		t.Fatalf("expected OSC 0 title for Φ (1) Pantheon, got %q", buf.String())
	}

	// Clear open Forge changes (e.g. landed) -> zero-count titles even if legacy inbox cards remain.
	m.forgeChanges = []brain.ForgeChange{{ID: "chg-1", SpaceID: "todo-demo", Title: "Add SQLite store", Status: brain.ForgeStatusLanded}}
	buf.Reset()
	m.activeTab = TabStream
	m.syncProgramStatus()
	if !strings.Contains(buf.String(), "\x1b]0;Φ Pantheon\x1b\\") {
		t.Fatalf("expected OSC 0 title for Φ Pantheon, got %q", buf.String())
	}
	buf.Reset()
	m.project = "payments-api"
	m.syncProgramStatus()
	if !strings.Contains(buf.String(), "\x1b]0;Φ Pantheon › payments-api\x1b\\") {
		t.Fatalf("expected OSC 0 title for Φ Pantheon › payments-api, got %q", buf.String())
	}
	buf.Reset()
	m.project = ""
	m.activeTab = TabInbox
	m.syncProgramStatus()
	if !strings.Contains(buf.String(), "\x1b]0;Φ Pantheon › Inbox\x1b\\") {
		t.Fatalf("expected OSC 0 title for Φ Pantheon › Inbox, got %q", buf.String())
	}
	buf.Reset()
	m.activeTab = TabProjects
	m.syncProgramStatus()
	if !strings.Contains(buf.String(), "\x1b]0;Φ Pantheon › Projects\x1b\\") {
		t.Fatalf("expected OSC 0 title for Φ Pantheon › Projects, got %q", buf.String())
	}

	// 7. Disabled reporter emits nothing.
	var disabledBuf bytes.Buffer
	disabled := NewStatusReporter(&disabledBuf, false)
	disabled.Report(ProgramStatus{State: ProgramStateWorking, Message: "hidden"})
	disabled.Reset()
	if disabledBuf.Len() != 0 {
		t.Fatalf("expected disabled reporter to emit nothing, got %q", disabledBuf.String())
	}
}

type errString string

func (e errString) Error() string { return string(e) }
