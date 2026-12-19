//go:build e2e

package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
)

func TestSemanticTabTitleUpdateAndReset(t *testing.T) {
	m := NewModel(nil, "")
	if got := m.terminalTitleContext(); got != "Φ Pantheon" {
		t.Fatalf("initial title = %q, want Φ Pantheon", got)
	}

	nextModel, _ := m.Update(semanticTitleMsg{scope: "", title: "Fix SQLite Lock"})
	m = nextModel.(Model)
	if got := m.terminalTitleContext(); got != "Φ Pantheon › Fix SQLite Lock" {
		t.Fatalf("semantic title = %q, want %q", got, "Φ Pantheon › Fix SQLite Lock")
	}

	// Legacy InboxOpenCount alone must NOT cause ghost waiting badges.
	m.status = &StatusPayload{InboxOpenCount: 2}
	if got := m.terminalTitleContext(); got != "Φ Pantheon › Fix SQLite Lock" {
		t.Fatalf("legacy InboxOpenCount should not trigger ghost badge, got %q", got)
	}

	// Open Forge ready/gate changes drive Φ (N).
	m.forgeChanges = []brain.ForgeChange{
		{ID: "c1", SpaceID: "api", Title: "Fix SQLite Lock", Status: brain.ForgeStatusReady},
		{ID: "c2", SpaceID: "web", Title: "Approve deploy", Status: brain.ForgeStatusGate},
	}
	if got := m.terminalTitleContext(); got != "Φ (2) Pantheon › Fix SQLite Lock" {
		t.Fatalf("semantic title with open Forge count = %q, want %q", got, "Φ (2) Pantheon › Fix SQLite Lock")
	}
	if strings.ContainsAny(m.terminalTitleContext(), "/·—–\"") {
		t.Fatalf("title must not contain slashes, middle dots, dashes, or quotes: %q", m.terminalTitleContext())
	}
}

func TestAttachmentSecretGuardPauseAndDrop(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "leak.env")
	if err := os.WriteFile(secretFile, []byte("GITHUB_TOKEN="+"ghp_"+"1234567890abcdef1234567890abcdef"+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := NewModel(nil, "")
	m.width = 110
	m.height = 30
	m.ready = true

	cmd := m.cmdScanAndUploadFilesCtx(context.Background(), []string{secretFile})
	if cmd == nil {
		t.Fatalf("expected scan command")
	}
	msg := cmd()
	nextModel, _ := m.Update(msg)
	m = nextModel.(Model)

	if m.pendingSecret == nil {
		t.Fatalf("expected secret guard to pause upload before attaching")
	}
	dock, _ := m.streamBottomDockLayout(110)
	if !strings.Contains(dock, "Possible secret in") || !strings.Contains(dock, defaultComposerPlaceholder) {
		t.Fatalf("expected amber secret confirmation bar, got:\n%s", dock)
	}

	// Tab opens the question and n drops the flagged attachment cleanly.
	nextModel, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = nextModel.(Model)
	nextModel, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	m = nextModel.(Model)
	if m.pendingSecret != nil {
		t.Fatalf("expected pendingSecret to clear after pressing n")
	}
	if !strings.Contains(strings.ToLower(m.notice), "dropped leak.env") {
		t.Fatalf("expected dropped notice, got %q", m.notice)
	}
}

func TestSingleLetterGhostDebounceAndSanitizedClear(t *testing.T) {
	m := NewModel(nil, "")
	m.width = 100
	m.height = 30
	m.ready = true
	m.autocompleteEnabled = true
	m.localAI = &stubLocalAIProvider{name: "apple"}

	// Single-letter input must continue triggering ghost-text debounce.
	m.composer.SetValue("T")
	m.composer.CursorEnd()
	cmd := m.scheduleGhostDebounce("T", 0)
	if cmd == nil {
		t.Fatalf("expected single-letter prefix 'T' to schedule ghost debounce")
	}

	// Valid single-letter completion renders cleanly.
	nextModel, _ := m.Update(ghostStreamDeltaMsg{
		seq:    m.ghostSeq,
		scope:  m.project,
		mode:   modeNormal,
		prefix: "T",
		done:   true,
		full:   "ell me what changed",
	})
	m = nextModel.(Model)
	if m.ghostSuffix != "ell me what changed" {
		t.Fatalf("ghostSuffix = %q, want %q", m.ghostSuffix, "ell me what changed")
	}

	// Rejected completion (done=true, full="") must clear any tentative ghostSuffix.
	nextModel, _ = m.Update(ghostStreamDeltaMsg{
		seq:    m.ghostSeq,
		scope:  m.project,
		mode:   modeNormal,
		prefix: "T",
		done:   true,
		full:   "",
	})
	m = nextModel.(Model)
	if m.ghostSuffix != "" {
		t.Fatalf("expected empty done message to clear ghostSuffix, got %q", m.ghostSuffix)
	}
}
