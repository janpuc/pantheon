package tui

import (
	"bytes"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
)

func TestSupportsSyncOutputAndWriter(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	supportedCases := []struct {
		name string
		vars map[string]string
	}{
		{"ghostty_program", map[string]string{"TERM_PROGRAM": "ghostty"}},
		{"ghostty_dir", map[string]string{"GHOSTTY_RESOURCES_DIR": "/usr/share/ghostty"}},
		{"kitty_id", map[string]string{"KITTY_WINDOW_ID": "1"}},
		{"wezterm", map[string]string{"TERM_PROGRAM": "WezTerm"}},
		{"iterm2", map[string]string{"TERM_PROGRAM": "iTerm.app"}},
		{"foot", map[string]string{"TERM": "foot"}},
		{"alacritty", map[string]string{"TERM": "alacritty"}},
	}
	for _, tc := range supportedCases {
		if !SupportsSyncOutput(true, env(tc.vars)) {
			t.Fatalf("expected SupportsSyncOutput=true for %s", tc.name)
		}
	}

	if SupportsSyncOutput(false, env(map[string]string{"TERM_PROGRAM": "ghostty"})) {
		t.Fatal("expected SupportsSyncOutput=false when non-TTY")
	}
	if SupportsSyncOutput(true, env(map[string]string{"TERM": "dumb", "TERM_PROGRAM": "ghostty"})) {
		t.Fatal("expected SupportsSyncOutput=false on TERM=dumb")
	}
	if SupportsSyncOutput(true, env(map[string]string{"TERM": "xterm-256color"})) {
		t.Fatal("expected SupportsSyncOutput=false on generic xterm")
	}

	var buf bytes.Buffer
	sw := NewSyncOutputWriter(&buf)
	n, err := sw.Write(nil)
	if err != nil || n != 0 || buf.Len() != 0 {
		t.Fatalf("empty write should be a no-op, got n=%d err=%v buf=%q", n, err, buf.String())
	}
	payload := []byte("frame-1")
	n, err = sw.Write(payload)
	if err != nil || n != len(payload) {
		t.Fatalf("unexpected write result: n=%d err=%v", n, err)
	}
	want := SyncOutputBegin + "frame-1" + SyncOutputEnd
	if buf.String() != want {
		t.Fatalf("SyncOutputWriter output mismatch: got %q, want %q", buf.String(), want)
	}
}

func TestProgressReporterDedupAndModelStates(t *testing.T) {
	var buf bytes.Buffer
	pr := NewProgressReporter(&buf, true)

	// 1. Indeterminate + dedupe.
	pr.Set(ProgressIndeterminate, 42)
	if buf.String() != "\x1b]9;4;3;0\x07" {
		t.Fatalf("expected indeterminate progress, got %q", buf.String())
	}
	pr.Set(ProgressIndeterminate, 99)
	if buf.String() != "\x1b]9;4;3;0\x07" {
		t.Fatalf("expected duplicate indeterminate progress to be suppressed, got %q", buf.String())
	}

	// 2. Normal progress clamped 0..100 + dedupe.
	buf.Reset()
	pr.Set(ProgressNormal, 64)
	pr.Set(ProgressNormal, 64)
	if buf.String() != "\x1b]9;4;1;64\x07" {
		t.Fatalf("expected single normal 64%% progress write, got %q", buf.String())
	}

	// 3. Error + Reset unconditionally emits 0;0 even if already cleared.
	buf.Reset()
	pr.Set(ProgressError, 100)
	if buf.String() != "\x1b]9;4;2;100\x07" {
		t.Fatalf("expected error 100%% progress, got %q", buf.String())
	}
	buf.Reset()
	pr.Reset()
	pr.Reset()
	if buf.String() != "\x1b]9;4;0;0\x07\x1b]9;4;0;0\x07" {
		t.Fatalf("expected Reset to unconditionally emit 0;0, got %q", buf.String())
	}

	// 4. Wire into Model.syncProgramStatus() across all states.
	buf.Reset()
	m := NewModel(nil, "")
	m.progressReporter = NewProgressReporter(&buf, true)

	// Streaming -> indeterminate (state=3).
	m.streaming = true
	m.syncProgramStatus()
	if buf.String() != "\x1b]9;4;3;0\x07" {
		t.Fatalf("streaming should emit indeterminate progress, got %q", buf.String())
	}

	// Cancel stream -> cleared (state=0).
	buf.Reset()
	m.cancelActiveStream()
	if buf.String() != "\x1b]9;4;0;0\x07" {
		t.Fatalf("cancelActiveStream should clear progress, got %q", buf.String())
	}

	// Local ! command -> indeterminate (state=3).
	buf.Reset()
	m.localCmdRunning = true
	m.syncProgramStatus()
	if buf.String() != "\x1b]9;4;3;0\x07" {
		t.Fatalf("local ! command should emit indeterminate progress, got %q", buf.String())
	}
	m.localCmdRunning = false

	// Active cluster worker with known step budget -> normal clamped 5..95.
	buf.Reset()
	m.status = &StatusPayload{
		ActiveRuns: 1,
		RecentRuns: []brain.Run{{
			ID:        "r-steps",
			ProjectID: "demo",
			Status:    "running",
			Steps:     3,
			Budget:    brain.RunBudget{MaxSteps: 10},
		}},
	}
	m.syncProgramStatus()
	if buf.String() != "\x1b]9;4;1;30\x07" {
		t.Fatalf("expected 30%% step progress, got %q", buf.String())
	}

	// Lower clamp (5%) and upper clamp (95%).
	buf.Reset()
	m.status.RecentRuns[0].Steps = 1
	m.status.RecentRuns[0].Budget.MaxSteps = 100
	m.syncProgramStatus()
	if buf.String() != "\x1b]9;4;1;5\x07" {
		t.Fatalf("expected lower clamped 5%% progress, got %q", buf.String())
	}
	buf.Reset()
	m.status.RecentRuns[0].Steps = 100
	m.syncProgramStatus()
	if buf.String() != "\x1b]9;4;1;95\x07" {
		t.Fatalf("expected upper clamped 95%% progress, got %q", buf.String())
	}

	// Active worker with unknown total steps and no known phase -> indeterminate.
	buf.Reset()
	m.status = &StatusPayload{
		ActiveRuns: 1,
		RecentRuns: []brain.Run{{ID: "r-unk", ProjectID: "demo", Status: "running"}},
	}
	m.syncProgramStatus()
	if buf.String() != "\x1b]9;4;3;0\x07" {
		t.Fatalf("expected indeterminate when worker steps unknown, got %q", buf.String())
	}

	// Worker failure -> error state (2;100).
	buf.Reset()
	m.status = nil
	m.lastOutcome = ProgramStateError
	m.lastOutcomeMsg = "worker failed"
	m.syncProgramStatus()
	if buf.String() != "\x1b]9;4;2;100\x07" {
		t.Fatalf("expected error progress state=2;100, got %q", buf.String())
	}
}

func TestOSC99FormatParseFallbackAndModelFocus(t *testing.T) {
	seq := FormatOSC99Notification("inbox-t1", "Pantheon Inbox", "Build ready", []NotifyAction{
		{ID: "approve", Label: "Approve"},
		{ID: "inspect", Label: "Inspect"},
	})
	for _, want := range []string{
		"\x1b]99;i=pantheon-inbox-t1:d=0:a=focus,report:p=title;Pantheon Inbox\x1b\\",
		"\x1b]99;i=pantheon-inbox-t1:d=0:p=body;Build ready\x1b\\",
		"\x1b]99;i=pantheon-inbox-t1:d=0:p=buttons;Approve\x1b\\",
		"\x1b]99;i=pantheon-inbox-t1:d=1:p=buttons;Inspect\x1b\\",
	} {
		if !strings.Contains(seq, want) {
			t.Fatalf("expected OSC 99 sequence to contain %q, got %q", want, seq)
		}
	}

	// OSC 9 fallback for iTerm2 / Ghostty.
	osc9 := FormatOSC9Notification("Pantheon Inbox", "Build ready")
	if osc9 != "\x1b]9;Pantheon Inbox: Build ready\x07" {
		t.Fatalf("unexpected OSC 9 fallback: %q", osc9)
	}

	// ParseOSC99Response variants.
	parseCases := []struct {
		raw        string
		wantID     string
		wantAction string
		wantOK     bool
	}{
		{"\x1b]99;i=pantheon-inbox-t1;Approve\x1b\\", "inbox-t1", "Approve", true},
		{"]99;i=pantheon-run-r9:p=action;Inspect", "run-r9", "Inspect", true},
		{"\x1b]99;i=pantheon-inbox-t2;\x07", "inbox-t2", "", true},
		{"\x1b]99;i=pantheon-inbox-t1:p=close;\x1b\\", "", "", false},
		{"\x1b]99;i=pantheon-inbox-t1:p=alive;\x1b\\", "", "", false},
		{"plain user typing", "", "", false},
	}
	for _, tc := range parseCases {
		id, act, ok := ParseOSC99Response(tc.raw)
		if ok != tc.wantOK || id != tc.wantID || act != tc.wantAction {
			t.Fatalf("ParseOSC99Response(%q) = (%q,%q,%v), want (%q,%q,%v)", tc.raw, id, act, ok, tc.wantID, tc.wantAction, tc.wantOK)
		}
	}

	// OSC 99 replies must be recognized as stray terminal replies so they never leak into composer.
	if !isStrayTerminalReply("]99;i=pantheon-inbox-t1:p=close;") {
		t.Fatal("expected OSC 99 reply to be filtered by isStrayTerminalReply")
	}

	// Focus tracking + desktop notification when unfocused or in Sanctuary.
	var notifyBuf bytes.Buffer
	rep := NewStatusReporter(&notifyBuf, true)
	rep.SetNotifyModes(true, false)

	m := NewModel(nil, "")
	m.statusReporter = rep
	if !m.focused {
		t.Fatal("expected model to start focused=true")
	}
	// Initial Forge load seeds knownForgeWaitingIDs without spamming notifications.
	updated, _ := m.Update(forgeChangesMsg{changes: []brain.ForgeChange{
		{ID: "c1", SpaceID: "demo", Title: "Initial change", Status: brain.ForgeStatusReady},
	}})
	m = updated.(Model)
	if strings.Contains(notifyBuf.String(), "]99;") {
		t.Fatalf("initial Forge load should not fire desktop notification, got %q", notifyBuf.String())
	}

	// Blur window -> new ready & gate Forge changes fire explicit OSC 99 notifications (legacy inbox does not).
	updated, _ = m.Update(tea.BlurMsg{})
	m = updated.(Model)
	if m.focused {
		t.Fatal("expected BlurMsg to set focused=false")
	}
	notifyBuf.Reset()
	updated, _ = m.Update(inboxMsg{cards: []brain.Task{{ID: "t2", ProjectID: "legacy", Title: "Ghost card"}}})
	m = updated.(Model)
	if strings.Contains(notifyBuf.String(), "]99;") {
		t.Fatalf("legacy inboxMsg must not fire ghost OSC 99 notification, got %q", notifyBuf.String())
	}

	notifyBuf.Reset()
	updated, _ = m.Update(forgeChangesMsg{changes: []brain.ForgeChange{
		{ID: "c1", SpaceID: "demo", Title: "Initial change", Status: brain.ForgeStatusReady},
		{ID: "c2", SpaceID: "payments", Title: "Ship payments v2", Status: brain.ForgeStatusReady},
		{ID: "c3", SpaceID: "billing", Title: "Approve Stripe migration", Status: brain.ForgeStatusGate},
	}})
	m = updated.(Model)
	out99 := notifyBuf.String()
	if !strings.Contains(out99, "i=pantheon-forge-c2") || !strings.Contains(out99, "payments ready to land in Forge") {
		t.Fatalf("expected explicit ready OSC 99 notification, got %q", out99)
	}
	if !strings.Contains(out99, "i=pantheon-forge-c3") || !strings.Contains(out99, "billing needs decision: Approve Stripe migration") {
		t.Fatalf("expected explicit gate OSC 99 notification, got %q", out99)
	}

	// Incoming OSC 99 activation for Forge focuses the corresponding change and switches to TabForge.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("]99;i=pantheon-forge-c2;")})
	m = updated.(Model)
	if m.activeTab != TabForge || m.forgeIdx != 1 {
		t.Fatalf("expected OSC 99 activation to focus Forge change index 1, got tab=%v idx=%d", m.activeTab, m.forgeIdx)
	}

	// Incoming OSC 99 activation for a worker opens Worker Inspector on that run.
	m.workers.Runs = []brain.Run{{ID: "r42", ProjectID: "demo", Status: "succeeded"}}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("]99;i=pantheon-run-r42;Inspect")})
	m = updated.(Model)
	if !m.workers.Open || m.workers.SelectedRunID != "r42" {
		t.Fatalf("expected OSC 99 run activation to open Worker Inspector on r42, got open=%v id=%q", m.workers.Open, m.workers.SelectedRunID)
	}

	// Focus restores focused=true; OSC 9 fallback fires when osc99=false, osc9=true in Sanctuary.
	updated, _ = m.Update(tea.FocusMsg{})
	m = updated.(Model)
	if !m.focused {
		t.Fatal("expected FocusMsg to set focused=true")
	}
	rep.SetNotifyModes(false, true)
	notifyBuf.Reset()
	m.sanctuaryActive = true
	m.hadActiveRun = true
	updated, _ = m.handleStatusMsg(statusMsg{status: &StatusPayload{
		ActiveRuns: 0,
		RecentRuns: []brain.Run{{ID: "r99", ProjectID: "demo", Status: "succeeded"}},
	}})
	m = updated.(Model)
	if !strings.Contains(notifyBuf.String(), "\x1b]9;Pantheon Worker Done: demo run succeeded\x07") {
		t.Fatalf("expected OSC 9 fallback notification in Sanctuary, got %q", notifyBuf.String())
	}
}

func TestNewSSHModelPureRemoteFirst(t *testing.T) {
	var out bytes.Buffer
	renderer := lipgloss.NewRenderer(&out)
	enabled := true
	opts := RunOptions{
		BaseURL:        "http://pantheond.internal:8080",
		Token:          "ssh-tok",
		InitialProject: "alpha",
		PinnedDir:      "/should/be/ignored",
		Theme:          "dark",
		UI:             config.UIConfig{InlineImages: &enabled},
		Autocomplete:   true,
	}
	m := NewSSHModel(opts, renderer)
	if !m.isSSH {
		t.Fatal("expected NewSSHModel to set isSSH=true")
	}
	if m.inlineImagesEnabled {
		t.Fatal("expected NewSSHModel to disable inline images")
	}
	if m.pinnedDir != "" || m.bridge != nil {
		t.Fatalf("expected NewSSHModel to stay pure remote-first, got pinnedDir=%q bridge=%v", m.pinnedDir, m.bridge)
	}
	if m.statusReporter == nil || m.statusReporter.enabled {
		t.Fatal("expected NewSSHModel statusReporter to be disabled/safe for SSH")
	}
	if m.progressReporter == nil || m.progressReporter.enabled {
		t.Fatal("expected NewSSHModel progressReporter to be disabled/safe for SSH")
	}
	// /local and ! commands must be blocked cleanly in SSH mode.
	next, _ := m.handleLocalCommand("/tmp")
	nm := next.(Model)
	if nm.pinnedDir != "" || len(nm.items) == 0 || !strings.Contains(nm.items[len(nm.items)-1].Text, "disabled in SSH") {
		t.Fatalf("expected /local to be disabled in SSH sessions, got items=%+v", nm.items)
	}
	next, _ = nm.startLocalCommand("ls")
	nm = next.(Model)
	if nm.localCmdRunning || !strings.Contains(nm.items[len(nm.items)-1].Text, "disabled in SSH") {
		t.Fatalf("expected ! command to be disabled in SSH sessions, got items=%+v", nm.items)
	}
}
