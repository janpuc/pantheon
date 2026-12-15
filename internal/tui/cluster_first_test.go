package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestUnpinnedClusterFirstNoBridgeLocalBangStillWorksAndPinOptIn(t *testing.T) {
	client := NewClient("http://127.0.0.1:18080", "test-tok")
	m := NewModel(client, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)

	// 1. Unpinned TUI does NOT start LocalBridgeClient and footer displays quiet "cluster" without a local path.
	if cmd := m.ensureBridgeStarted(); cmd != nil {
		t.Fatalf("expected ensureBridgeStarted() to return nil when unpinned")
	}
	if m.bridge != nil || m.pinnedDir != "" {
		t.Fatalf("expected pure cluster-first unpinned state (bridge=nil, pinnedDir=''), got bridge=%v pinnedDir=%q", m.bridge != nil, m.pinnedDir)
	}
	footer := stripOSCAndCSI(m.renderPiFooter(110))
	if !strings.Contains(footer, "cluster") {
		t.Fatalf("expected quiet 'cluster' indicator in unpinned footer, got:\n%s", footer)
	}

	// 2. User-typed ! local shell command still executes in os.Getwd() even when unpinned (and never starts bridge).
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	absCwd, _ := filepath.Abs(cwd)
	updated, cmd := m.startLocalCommand("pwd")
	m = updated.(Model)
	if m.bridge != nil {
		t.Fatalf("running ! command while unpinned must NOT start LocalBridgeClient")
	}
	if cmd == nil {
		t.Fatalf("expected ! command to return runnable tea.Cmd")
	}
	if len(m.items) == 0 || m.items[len(m.items)-1].Cwd != cwd {
		t.Fatalf("expected ! command item cwd=%q, got %+v", cwd, m.items)
	}
	// Execute the local command closure directly to verify it runs in cwd.
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub == nil {
				continue
			}
			if done, isDone := sub().(localCmdDoneMsg); isDone {
				if done.res.ExitCode != 0 || !strings.Contains(strings.TrimSpace(done.res.Stdout), filepath.Base(absCwd)) {
					t.Fatalf("unexpected !pwd result: %+v err=%v", done.res, done.err)
				}
			}
		}
	}

	// 3. Bare /local opts in cleanly to os.Getwd() for this session and starts LocalBridgeClient.
	updated, pinCmd := m.handleLocalCommand("")
	m = updated.(Model)
	defer m.stopBridge()
	if m.pinnedDir != absCwd {
		t.Fatalf("expected bare /local to attach abs cwd %q, got %q", absCwd, m.pinnedDir)
	}
	if m.bridge == nil || pinCmd == nil {
		t.Fatalf("expected /local to opt in and start LocalBridgeClient")
	}
	pinnedFooter := stripOSCAndCSI(m.renderPiFooter(110))
	if !strings.Contains(pinnedFooter, "local: "+ShortenLocalPath(absCwd)) {
		t.Fatalf("expected 'local: %s' badge in footer after /local, got:\n%s", ShortenLocalPath(absCwd), pinnedFooter)
	}

	// 4. /local off cleanly stops the bridge and returns to pure remote mode.
	updated, _ = m.handleLocalCommand("off")
	m = updated.(Model)
	if m.bridge != nil || m.pinnedDir != "" {
		t.Fatalf("expected clean remote state after /local off")
	}
}
