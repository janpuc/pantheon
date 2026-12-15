package tui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
)

func TestInboxArtifactPullKeyAndClick(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/artifacts/art-diff-1/download":
			w.Header().Set("Content-Disposition", `attachment; filename="todo-go.patch"`)
			_, _ = w.Write([]byte("diff --git a/cmd/todo/main.go b/cmd/todo/main.go\n+fmt.Println(\"ok\")\n"))
		case "/api/v1/artifacts/art-bin-2/download":
			w.Header().Set("Content-Disposition", `attachment; filename="build.log"`)
			_, _ = w.Write([]byte("PASS ok todo-go 0.04s\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tmpCwd := t.TempDir()
	origCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpCwd); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origCwd) }()

	m := NewModel(NewClient(srv.URL, "test-tok"), "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 118, Height: 32})
	m = updated.(Model)
	m.activeTab = TabInbox
	m.inbox.Cards = []brain.Task{
		{
			ID:        "task-1",
			ProjectID: "todo-go",
			Title:     "Verified todo-go CLI build",
			Status:    brain.TaskStatusWaitingHuman,
			CreatedAt: time.Now().Add(-3 * time.Minute),
			Card: &brain.InboxCard{
				Summary:    "Implemented add/list/done subcommands with SQLite store.",
				RunID:      "run-todo-99",
				ArtifactID: "artifact://art-diff-1",
				Artifacts: []brain.Artifact{
					{ID: "artifact://art-diff-1", Filename: "todo-go.patch", SizeBytes: 66},
					{ID: "artifact://art-bin-2", Filename: "build.log", SizeBytes: 21},
				},
			},
		},
	}

	// 1. Pressing 'd' pulls card artifacts into cwd and emits ✓ Saved notice.
	updated, cmd := m.handleInboxKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	m = updated.(Model)
	if cmd == nil {
		t.Fatalf("expected 'd' in Inbox to dispatch artifact pull cmd")
	}
	pullMsg := cmd().(artifactPulledMsg)
	if pullMsg.err != nil {
		t.Fatalf("pull error: %v", pullMsg.err)
	}
	updated, _ = m.Update(pullMsg)
	m = updated.(Model)
	if !strings.Contains(m.notice, "✓ Saved") || !strings.Contains(m.inbox.StatusNote, "✓ Saved") {
		t.Fatalf("expected ✓ Saved notice on pull, got notice=%q statusNote=%q", m.notice, m.inbox.StatusNote)
	}
	b1, err := os.ReadFile(filepath.Join(tmpCwd, "todo-go.patch"))
	if err != nil || !strings.Contains(string(b1), "cmd/todo/main.go") {
		t.Fatalf("expected todo-go.patch saved in cwd, err=%v content=%q", err, string(b1))
	}
	b2, err := os.ReadFile(filepath.Join(tmpCwd, "build.log"))
	if err != nil || !strings.Contains(string(b2), "PASS ok") {
		t.Fatalf("expected build.log saved in cwd, err=%v content=%q", err, string(b2))
	}

	// 2. Clicking the second artifact row downloads build.log without silently clobbering existing file (creates "build (2).log").
	topY := m.bodyTopY()
	footerH := lipglossHeight(m.renderPiFooter(118))
	bodyH := 32 - topY - footerH
	listStartY := topY
	if m.inbox.StatusNote != "" {
		listStartY++
	}
	listW, _, _ := inboxListWindow(&m.inbox, 118, bodyH)
	detailX := listW + 2
	detailW := maxInt(24, 118-listW-3)
	_, meta := renderInboxCardDetailWithMeta(m.theme, &m.inbox, m.keys, m.inbox.Cards[0], detailW, bodyH, "")
	if meta.artifactRowStart < 0 || len(meta.artifacts) != 2 {
		t.Fatalf("expected 2 artifact rows in Inbox card detail, got start=%d count=%d", meta.artifactRowStart, len(meta.artifacts))
	}
	secondRowY := listStartY + meta.artifactRowStart + 1

	// Hover detection over second artifact row matches inbox:artifact:1.
	if gotHover := m.hoverTargetAt(detailX+5, secondRowY, 118, 32); gotHover != "inbox:artifact:1" {
		t.Fatalf("expected hover target inbox:artifact:1, got %q", gotHover)
	}

	updated, clickCmd := m.handleInboxClick(detailX+5, secondRowY, topY, 118, 32)
	m = updated.(Model)
	if clickCmd == nil {
		t.Fatalf("expected click on Inbox artifact row to dispatch download cmd")
	}
	clickMsg := clickCmd().(artifactPulledMsg)
	if clickMsg.err != nil || len(clickMsg.filenames) != 1 || clickMsg.filenames[0] != "build (2).log" {
		t.Fatalf("expected non-clobbering build (2).log on click pull, got %+v", clickMsg)
	}
	if _, err := os.Stat(filepath.Join(tmpCwd, "build (2).log")); err != nil {
		t.Fatalf("expected build (2).log to exist in cwd: %v", err)
	}

	// 3. Pressing 'w' in Inbox opens Worker Inspector directly on card's RunID.
	updated, _ = m.handleInboxKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	m = updated.(Model)
	if !m.workers.Open || m.workers.SelectedRunID != "run-todo-99" {
		t.Fatalf("expected 'w' in Inbox to open Worker Inspector on run-todo-99, got open=%v id=%q", m.workers.Open, m.workers.SelectedRunID)
	}
}
