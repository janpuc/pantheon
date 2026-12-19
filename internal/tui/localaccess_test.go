package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/config"
)

func localModel(t *testing.T) (Model, string) {
	t.Helper()
	here := t.TempDir()
	if err := os.WriteFile(filepath.Join(here, "main_test.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := testModel(t, 100, 30)
	m.herePath = here
	m.items = []ChatItem{{Role: "user", Text: "hello"}}
	m.refreshViewportContent()
	return m, here
}

// Local access starts off and shows none of its marks.
func TestLocalAccessIsOffAndUnmarkedByDefault(t *testing.T) {
	m, _ := localModel(t)
	if m.localOn || m.pinnedDir != "" {
		t.Fatal("access must start off")
	}
	view := stripOSCAndCSI(m.View())
	if strings.Contains(view, "⇄") || strings.Contains(view, "═") || strings.Contains(view, "local read/write") {
		t.Fatalf("no marks while off:\n%s", view)
	}
}

// @ with a file turns access on, and the three marks show: double rule, ⇄ and the path once.
func TestAtFileTurnsLocalOnWithThreeMarks(t *testing.T) {
	m, here := localModel(t)
	m.turnLocalOnFor("@main_test.go why does the test fail")
	if !m.localOn || m.pinnedDir != here {
		t.Fatalf("expected access on for %s, on=%v dir=%q", here, m.localOn, m.pinnedDir)
	}
	view := stripOSCAndCSI(m.View())
	for _, want := range []string{"⇄", "═══", "local read/write ", "Local read/write is on"} {
		if !strings.Contains(view, want) {
			t.Fatalf("expected %q:\n%s", want, view)
		}
	}
	if n := strings.Count(view, "local read/write"); n != 1 {
		t.Fatalf("the path mark must show once next to the composer, got %d:\n%s", n, view)
	}
}

// A message with no @ or ! and no here leaves access off.
func TestPlainMessageKeepsLocalOff(t *testing.T) {
	m, _ := localModel(t)
	m.turnLocalOnFor("why does the test fail on CI")
	if m.localOn {
		t.Fatal("a plain message must not turn local access on")
	}
}

// A leading ! turns access on, and an SSH pane never does.
func TestBangTurnsLocalOnAndSSHNever(t *testing.T) {
	m, _ := localModel(t)
	m.turnLocalOnFor("!go test ./...")
	if !m.localOn {
		t.Fatal("a leading ! turns access on")
	}
	s, _ := localModel(t)
	s.isSSH = true
	s.turnLocalOnFor("!go test ./...")
	if s.localOn {
		t.Fatal("an SSH pane must never turn local access on")
	}
}

// The model turns access on and off through the bridge, and the pane follows.
func TestModelCallsLocalOnAndOffAndPaneFollows(t *testing.T) {
	m, _ := localModel(t)
	br := NewLocalBridgeClient("http://127.0.0.1:1", "", m.herePath, config.DefaultLocalAutoAllowCommands())
	br.SetEnabled(false)
	m.bridge = br
	res := br.HandleCall(context.Background(), codemode.LocalToolRequest{CallID: "1", Method: "readFile", Args: map[string]any{"path": "main_test.go"}})
	if res.OK || !strings.Contains(res.Error, "local access is off") {
		t.Fatalf("a call while off must be refused with a reason, got %+v", res)
	}
	if res := br.HandleCall(context.Background(), codemode.LocalToolRequest{CallID: "2", Method: "on"}); !res.OK {
		t.Fatalf("on failed: %+v", res)
	}
	ev := <-br.Events
	next, _ := m.handleBridgeEvent(ev)
	m = next.(Model)
	if !m.localOn {
		t.Fatal("the pane must follow local.on()")
	}
	if res := br.HandleCall(context.Background(), codemode.LocalToolRequest{CallID: "3", Method: "readFile", Args: map[string]any{"path": "main_test.go"}}); !res.OK {
		t.Fatalf("read after on failed: %+v", res)
	}
	br.HandleCall(context.Background(), codemode.LocalToolRequest{CallID: "4", Method: "off"})
	next, _ = m.handleBridgeEvent(<-br.Events)
	m = next.(Model)
	if m.localOn || strings.Contains(stripOSCAndCSI(m.View()), "⇄") {
		t.Fatal("off must clear the state and the marks")
	}
}

// Every local write goes to a journal on disk, so undo works after the pane restarted.
func TestRevertJournalLivesOnDiskAndSurvivesARestart(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(target, []byte("before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	br := NewLocalBridgeClient("http://127.0.0.1:1", "", root, config.DefaultLocalAutoAllowCommands())
	if res := br.HandleCall(context.Background(), codemode.LocalToolRequest{CallID: "r", Method: "readFile", Args: map[string]any{"path": "notes.txt"}}); !res.OK {
		t.Fatalf("read: %+v", res)
	}
	if res := br.HandleCall(context.Background(), codemode.LocalToolRequest{CallID: "w", Method: "writeFile", Args: map[string]any{"path": "notes.txt", "content": "after\n"}}); !res.OK {
		t.Fatalf("write: %+v", res)
	}
	if names := journalNames(journalDir()); len(names) == 0 {
		t.Fatal("expected a journal file on disk")
	}
	again := NewLocalBridgeClient("http://127.0.0.1:1", "", root, config.DefaultLocalAutoAllowCommands())
	again.loadJournal()
	res := again.HandleCall(context.Background(), codemode.LocalToolRequest{CallID: "u", Method: "revert", Args: map[string]any{"path": "notes.txt"}})
	if !res.OK {
		t.Fatalf("revert after a restart: %+v", res)
	}
	if got, _ := os.ReadFile(target); string(got) != "before\n" {
		t.Fatalf("expected the file restored, got %q", got)
	}
	for _, n := range journalNames(journalDir()) {
		if raw, _ := os.ReadFile(filepath.Join(journalDir(), n)); strings.Contains(string(raw), "notes.txt") {
			t.Fatal("a reverted entry must leave the journal")
		}
	}
}

// A binary file from the Space reaches the folder through base64.
func TestWriteFileBase64PutsBinaryHere(t *testing.T) {
	root := t.TempDir()
	br := NewLocalBridgeClient("http://127.0.0.1:1", "", root, config.DefaultLocalAutoAllowCommands())
	res := br.HandleCall(context.Background(), codemode.LocalToolRequest{CallID: "b", Method: "writeFile", Args: map[string]any{"path": "shot.png", "content": "iVBORw0K", "encoding": "base64"}})
	if !res.OK {
		t.Fatalf("write: %+v", res)
	}
	got, _ := os.ReadFile(filepath.Join(root, "shot.png"))
	if len(got) != 6 || got[0] != 0x89 || got[1] != 'P' {
		t.Fatalf("expected the decoded bytes, got %x", got)
	}
}
