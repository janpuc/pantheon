package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/usage"
)

func TestCycle2BridgeSecurityContainmentSizeAndProcessGroup(t *testing.T) {
	pinned := t.TempDir()
	outside := t.TempDir()

	// 1. Multi-level symlink containment: <pinned>/symlink-to-outside/newsubdir/file.txt
	// must resolve as OUTSIDE pinned and require explicit approval.
	linkPath := filepath.Join(pinned, "symlink-to-outside")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	br := NewLocalBridgeClient("http://127.0.0.1:0", "", pinned, nil)
	br.SetGuardMode("prompt")
	target := filepath.Join("symlink-to-outside", "newsubdir", "file.txt")
	_, _, inside, err := br.resolvePath(target)
	if err != nil {
		t.Fatalf("resolvePath: %v", err)
	}
	if inside {
		t.Fatalf("expected multi-level symlink escape %q to be treated as OUTSIDE pinned workspace", target)
	}

	// Verify handleWriteFile pauses for explicit approval (and fails when denied).
	done := make(chan codemode.LocalToolResponse, 1)
	go func() {
		done <- br.HandleCall(context.Background(), codemode.LocalToolRequest{
			CallID: "sym-write",
			Method: "writeFile",
			Args:   map[string]any{"path": target, "content": "escape"},
		})
	}()
	select {
	case ev := <-br.Events:
		if ev.Approval == nil || ev.Approval.Kind != "write" {
			t.Fatalf("expected write approval prompt for multi-level symlink escape, got %+v", ev)
		}
		ev.Approval.Decision <- false
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for write approval prompt on multi-level symlink escape")
	}
	resp := <-done
	if resp.OK {
		t.Fatalf("expected denied symlink escape write to fail")
	}

	// 2. handleExec with cwd outside pinned workspace must NOT auto-run even for allowlisted "git status".
	execDone := make(chan codemode.LocalToolResponse, 1)
	go func() {
		execDone <- br.HandleCall(context.Background(), codemode.LocalToolRequest{
			CallID: "outside-cwd",
			Method: "exec",
			Args:   map[string]any{"cmd": "git status", "cwd": outside},
		})
	}()
	select {
	case ev := <-br.Events:
		if ev.Approval == nil || ev.Approval.Kind != "exec" {
			t.Fatalf("expected exec approval prompt when cwd is outside pinned workspace, got %+v", ev)
		}
		ev.Approval.Decision <- false
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for exec approval prompt for outside cwd")
	}
	if r := <-execDone; r.OK {
		t.Fatalf("expected denied outside-cwd exec to fail")
	}

	// 3. IsCommandAutoAllowed blocks .., ~, absolute / paths, and dangerous git flags.
	allow := []string{"git status", "git log", "git diff", "ls", "cat"}
	for _, blocked := range []string{
		"cat ../secret.txt",
		"ls ~/.ssh",
		"cat /etc/passwd",
		"git status -c core.pager=sh",
		"git diff --ext-diff",
		"git log --pager=sh",
		"git log --exec=id",
		"git diff --upload-pack=sh",
		"git status -C /tmp",
	} {
		if IsCommandAutoAllowed(blocked, allow) {
			t.Fatalf("expected IsCommandAutoAllowed(%q) == false", blocked)
		}
	}
	if !IsCommandAutoAllowed("git status --short", allow) {
		t.Fatalf("expected safe 'git status --short' to remain auto-allowed")
	}

	// 4. handleReadFile rejects files > 16 MiB before calling os.ReadFile (sparse 17 MiB file).
	hugePath := filepath.Join(pinned, "huge.bin")
	f, err := os.Create(hugePath)
	if err != nil {
		t.Fatalf("create huge file: %v", err)
	}
	if err := f.Truncate(17 * 1024 * 1024); err != nil {
		f.Close()
		t.Fatalf("truncate huge file: %v", err)
	}
	_ = f.Close()
	readResp := br.HandleCall(context.Background(), codemode.LocalToolRequest{
		CallID: "huge-read",
		Method: "readFile",
		Args:   map[string]any{"path": "huge.bin"},
	})
	if readResp.OK || !strings.Contains(readResp.Error, "too large") {
		t.Fatalf("expected >16 MiB read rejection, got %+v", readResp)
	}

	// 5. Process-group cancellation terminates child subshell promptly without hanging.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _ = RunLocalShellCommandWithShell(ctx, "sleep 10 & wait", pinned, "")
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("expected cancelled process group to exit promptly, took %s", elapsed)
	}
}

func TestCycle2UTF8SpacedAtFilesProjectsIsolationAndNarrowOverlays(t *testing.T) {
	// 1. UTF-8 rune indexing in fuzzyPathScore with Polish diacritics.
	score := fuzzyPathScore("źródło/zażółć_gęślą_jaźń.go", "źzgj")
	if score <= 0 {
		t.Fatalf("expected positive fuzzyPathScore for UTF-8 Polish path, got %d", score)
	}

	// 2. Spaced filenames in @ picker insertion and ExtractReferencedLocalFiles resolution.
	dir := t.TempDir()
	spacedRel := filepath.Join("docs", "my design notes.md")
	if err := os.MkdirAll(filepath.Join(dir, "docs"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, spacedRel), []byte("notes"), 0o644); err != nil {
		t.Fatalf("write spaced file: %v", err)
	}
	m := NewModel(nil, "")
	m.setPinnedDir(dir)
	m.composer.SetValue("Review @notes")
	m.composer.CursorEnd()
	m.applyAtSelection(7, 13, []string{"docs/my design notes.md"})
	if m.composer.Value() != `Review @"docs/my design notes.md" ` {
		t.Fatalf("expected quoted spaced @path insertion, got %q", m.composer.Value())
	}
	refs := ExtractReferencedLocalFiles(`Check @"docs/my design notes.md" please`, dir)
	if len(refs) != 1 || refs[0].DisplayPath != "docs/my design notes.md" {
		t.Fatalf("expected ExtractReferencedLocalFiles to resolve spaced quoted @file, got %+v", refs)
	}

	// 3. projectDetailRuns returns empty slice when Detail is loaded with 0 runs, and filters recentRuns by project when Detail is nil.
	st := &ProjectsState{
		Projects: []brain.Project{
			{ID: "proj-a", Name: "Project A"},
			{ID: "proj-b", Name: "Project B"},
		},
		Cursor: 0,
		Detail: &ProjectDetail{
			Project: brain.Project{ID: "proj-a", Name: "Project A"},
			Runs:    []brain.Run{},
		},
	}
	otherRuns := []brain.Run{
		{ID: "r-b1", ProjectID: "proj-b", Status: "succeeded"},
		{ID: "r-a1", ProjectID: "proj-a", Status: "succeeded"},
	}
	if got := projectDetailRuns(st, otherRuns); len(got) != 0 {
		t.Fatalf("expected empty Detail.Runs to be returned directly without falling back to other project runs, got %+v", got)
	}
	st.Detail = nil
	gotFiltered := projectDetailRuns(st, otherRuns)
	if len(gotFiltered) != 1 || gotFiltered[0].ID != "r-a1" {
		t.Fatalf("expected fallback recentRuns strictly filtered to proj-a, got %+v", gotFiltered)
	}

	// 4. Narrow 80x24 Usage overlay keeps header and footer visible even with 6 quota providers.
	var manyQuotas []usage.PlanQuota
	for i := 0; i < 6; i++ {
		manyQuotas = append(manyQuotas, usage.PlanQuota{
			Pool:   fmt.Sprintf("pool-%d", i),
			Label:  fmt.Sprintf("Provider %d", i),
			Status: usage.StatusOK,
			Windows: []usage.QuotaWindow{
				{Label: "5h", RemainingPct: 80},
				{Label: "7d", RemainingPct: 60},
			},
		})
	}
	usageBox, _ := RenderUsageBox(DefaultTheme(), manyQuotas, []TankUsageLedger{{SavedUSD: 1.25, CostUSD: 0.12}}, true, 80, 24, 0)
	usageOut := stripOSCAndCSI(usageBox)
	if !strings.Contains(usageOut, "Φ Quotas") || !strings.Contains(usageOut, "Included saved:") {
		t.Fatalf("expected Usage overlay header and footer visible on 80x24 terminal, got:\n%s", usageOut)
	}
	if strings.Contains(usageOut, "probing providers...") {
		t.Fatalf("expected no ellipsis in Usage overlay refreshing label")
	}
	if lipgloss.Height(usageOut) > 24 {
		t.Fatalf("expected Usage overlay height <= 24 on 80x24, got %d", lipgloss.Height(usageOut))
	}

	// 5. Narrow 80x24 Inbox & Projects windowing + click alignment.
	var manyCards []brain.Task
	var manyProjects []brain.Project
	for i := 0; i < 15; i++ {
		manyCards = append(manyCards, brain.Task{ID: fmt.Sprintf("t%d", i), ProjectID: "demo", Title: fmt.Sprintf("Card %d", i)})
		manyProjects = append(manyProjects, brain.Project{ID: fmt.Sprintf("p%d", i), Name: fmt.Sprintf("Project %d", i), Stage: brain.StageBuilding})
	}
	m.width = 80
	m.height = 24
	m.ready = true
	m.inbox.Cards = manyCards
	m.inbox.Cursor = 10
	m.activeTab = TabInbox
	topY := m.bodyTopY()
	// Click row 0 of the windowed Inbox list (which corresponds to start > 0, not index 0).
	footerH := lipgloss.Height(m.renderPiFooter(80))
	_, startInbox, _ := inboxListWindow(&m.inbox, 80, max(1, 24-topY-footerH))
	if startInbox <= 0 {
		t.Fatalf("expected Inbox list window to shift for cursor=10 at 80x24, got start=%d", startInbox)
	}
	updated, _ := m.handleInboxClick(2, topY, topY, 80, 24)
	m = updated.(Model)
	if m.inbox.Cursor != startInbox {
		t.Fatalf("expected clicking first visible windowed Inbox row to select index %d, got %d", startInbox, m.inbox.Cursor)
	}

	m.projects.Projects = manyProjects
	m.projects.Cursor = 10
	m.activeTab = TabProjects
	_, startProj, _ := projectListWindow(&m.projects, 70, max(1, 24-topY-footerH))
	if startProj <= 0 {
		t.Fatalf("expected narrow stacked Projects list window to shift for cursor=10 at 70x24, got start=%d", startProj)
	}
	updated, _ = m.handleProjectsClick(2, topY, topY, 70, 24)
	m = updated.(Model)
	if m.projects.Cursor != startProj {
		t.Fatalf("expected clicking first visible windowed Projects row to select index %d, got %d", startProj, m.projects.Cursor)
	}

	// 6. util:picker click uses BuildPaletteItemsWithContext (includes /out when project mounted) + sleek caret.
	m.activeTab = TabStream
	m.project = "demo"
	_, _, zones := m.topBarLayout(120)
	var pickerZone HitZone
	for _, z := range zones {
		if z.ID == "util:picker" {
			pickerZone = z
		}
	}
	m.width = 120
	m.height = 30
	updated, _ = m.handleMouseMsg(tea.MouseMsg{X: pickerZone.X1, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = updated.(Model)
	if !m.palette.Open {
		t.Fatalf("expected clicking util:picker to open palette")
	}
	hasOut := false
	for _, it := range m.palette.Items {
		if it.Kind == "leave_project" {
			hasOut = true
			break
		}
	}
	if !hasOut {
		t.Fatalf("expected util:picker to populate context items including /out when project is mounted")
	}
	palOut := stripOSCAndCSI(RenderPaletteBox(DefaultTheme(), &m.palette, 100, 28, ""))
	if strings.Contains(palOut, "█") || !strings.Contains(palOut, "› ") || !strings.Contains(palOut, ghostCaretGlyph) {
		t.Fatalf("expected Palette to use '› ' + thin beam caret without block cursor, got:\n%s", palOut)
	}

	// 7. Side-Peek overlay: wheel scrolls m.peek.Scroll, clicks never leak to tabs underneath, uses '?' + thin beam caret.
	m.palette.Open = false
	m.peek.Open = true
	m.peek.Scroll = 0
	m.peek.Turns = []PeekTurn{{Question: "test", Answer: "streaming", Streaming: true}}
	updated, _ = m.handleMouseMsg(tea.MouseMsg{X: 10, Y: m.peekTopY(m.height) + 2, Button: tea.MouseButtonWheelDown})
	m = updated.(Model)
	if m.peek.Scroll != 3 {
		t.Fatalf("expected wheel down while Side-Peek open to scroll peek (+3), got %d", m.peek.Scroll)
	}
	// Click directly on Inbox tab while Side-Peek is open must NOT switch activeTab.
	updated, _ = m.handleMouseMsg(tea.MouseMsg{X: 15, Y: 0, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m = updated.(Model)
	if m.activeTab != TabStream {
		t.Fatalf("expected clicks while Side-Peek is open never to leak to topbar tabs underneath")
	}
	peekOut := stripOSCAndCSI(RenderPeekDockedSheet(DefaultTheme(), &m.peek, "demo", 80, 10, 0))
	if strings.Contains(peekOut, "▍") || !strings.Contains(peekOut, "? ") || !strings.Contains(peekOut, ghostCaretGlyph) {
		t.Fatalf("expected Side-Peek to use '? ' + thin beam caret without '▍', got:\n%s", peekOut)
	}
}
