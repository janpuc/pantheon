package tui

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/engine"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStreamChatSSEClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: start\ndata: {\"model\":\"gemini/gemini-4-neon\",\"engine\":\"api\"}\n\n"))
		_, _ = w.Write([]byte("event: delta\ndata: {\"text\":\"Hi \",\"ttft_ms\":120,\"tok_per_sec\":42.5}\n\n"))
		_, _ = w.Write([]byte("event: delta\ndata: {\"text\":\"there\",\"ttft_ms\":120,\"tok_per_sec\":55.0}\n\n"))
		_, _ = w.Write([]byte("event: done\ndata: {\"model\":\"gemini/gemini-4-neon\",\"text\":\"Hi there\",\"output_tokens\":2,\"ttft_ms\":120,\"tokens_per_sec\":55.0}\n\n"))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	ch := c.StreamChat(context.Background(), "", "hello", "", false, nil)
	var deltas strings.Builder
	var gotDone *engine.TurnResult
	for chunk := range ch {
		if chunk.Event == "delta" {
			deltas.WriteString(chunk.Text)
		}
		if chunk.Event == "done" {
			gotDone = chunk.Final
		}
	}
	if deltas.String() != "Hi there" || gotDone == nil || gotDone.TokensPerSec != 55.0 {
		t.Fatalf("unexpected SSE stream client result: deltas=%q done=%+v", deltas.String(), gotDone)
	}
}

func TestDroppedFilePathsAndOSC8Links(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "My Report.txt")
	f2 := filepath.Join(dir, "data.csv")
	if err := os.WriteFile(f1, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("a,b\n1,2\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Shell-escaped space path
	escaped := strings.ReplaceAll(f1, " ", `\ `)
	got := ExtractDroppedFilePaths(escaped)
	if len(got) != 1 || got[0] != f1 {
		t.Fatalf("expected [%s], got %v", f1, got)
	}

	// Quoted multi-file drop
	multi := "'" + f1 + "' \"" + f2 + "\""
	got = ExtractDroppedFilePaths(multi)
	if len(got) != 2 || got[0] != f1 || got[1] != f2 {
		t.Fatalf("expected 2 files, got %v", got)
	}

	// Normal prose paste must NOT trigger upload
	if got := ExtractDroppedFilePaths("hello world not a file"); len(got) != 0 {
		t.Fatalf("expected empty for prose paste, got %v", got)
	}

	// OSC 8 hyperlink wrapping
	linked := LinkifyArtifacts("Download artifact://01TESTARTIFACT1234567890 here", "https://pantheon.example.com")
	wantURL := "\x1b]8;;https://pantheon.example.com/api/v1/artifacts/01TESTARTIFACT1234567890/download\x1b\\"
	if !strings.Contains(linked, wantURL) || !strings.Contains(linked, "\x1b]8;;\x1b\\") {
		t.Fatalf("expected OSC 8 hyperlink in %q", linked)
	}
}

func TestTUIExitGuardThreeTierCtrlCAndEsc(t *testing.T) {
	m := NewModel(NewClient("http://127.0.0.1:1", ""), "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)

	// 1. Single Esc on idle screen NEVER quits.
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("expected single Esc on idle screen to be a no-op, not quit")
	}

	// 2. Ctrl+C with draft text clears draft and shows hint without quitting.
	m.composer.SetValue("unsent draft message")
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	m = updated.(Model)
	if m.composer.Value() != "" {
		t.Fatalf("expected Ctrl+C to clear composer draft, got %q", m.composer.Value())
	}
	if !m.exitArmed || !strings.Contains(m.View(), "Draft cleared, Ctrl+C again quits") {
		t.Fatalf("expected armed cleared-input hint in footer, got armed=%v view=%s", m.exitArmed, m.View())
	}
	if cmd == nil {
		t.Fatal("expected 2s reset timer cmd")
	}

	// 3. Timeout resets the arm state so next Ctrl+C arms again instead of quitting.
	updated, _ = m.Update(ctrlCResetMsg{seq: m.exitSeq})
	m = updated.(Model)
	if m.exitArmed || m.exitHint != "" {
		t.Fatalf("expected timeout to reset exitArmed, got armed=%v hint=%q", m.exitArmed, m.exitHint)
	}

	// 4. First Ctrl+C on empty composer arms exit confirmation without quitting.
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	m = updated.(Model)
	if !m.exitArmed || !strings.Contains(m.View(), "Ctrl+C again quits Pantheon") {
		t.Fatalf("expected armed exit hint, got armed=%v hint=%q", m.exitArmed, m.exitHint)
	}
	if cmd == nil {
		t.Fatal("expected 2s reset timer cmd")
	}

	// 5. Second Ctrl+C within 2s quits cleanly.
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("expected tea.Quit command on double Ctrl+C")
	}
	if _, isQuit := cmd().(tea.QuitMsg); !isQuit {
		t.Fatalf("expected tea.QuitMsg, got %T", cmd())
	}
}

func TestTUIOSC11GuardArrowHistoryAndCleanComposer(t *testing.T) {
	m := NewModel(NewClient("http://127.0.0.1:1", ""), "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)

	// 1. Empty composer has single prompt line (no stacked '›' rows).
	compView := m.composer.View()
	if strings.Count(compView, "›") != 1 {
		t.Fatalf("expected exactly one prompt chevron on empty composer, got %d in %q", strings.Count(compView, "›"), compView)
	}

	// 2. Stray OSC 11 terminal reply cannot pollute composer.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("]11;rgb:1e1e/1e1e/2e2e\\")})
	m = updated.(Model)
	if m.composer.Value() != "" {
		t.Fatalf("expected stray OSC 11 reply to be dropped, got %q", m.composer.Value())
	}

	// 3. Up/Down arrow prompt history works cleanly.
	m.history = []string{"first prompt", "second prompt"}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m = updated.(Model)
	if m.composer.Value() != "second prompt" {
		t.Fatalf("expected Up arrow to recall 'second prompt', got %q", m.composer.Value())
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m = updated.(Model)
	if m.composer.Value() != "first prompt" {
		t.Fatalf("expected second Up arrow to recall 'first prompt', got %q", m.composer.Value())
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.composer.Value() != "second prompt" {
		t.Fatalf("expected Down arrow to move forward to 'second prompt', got %q", m.composer.Value())
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.composer.Value() != "" {
		t.Fatalf("expected second Down arrow to clear back to empty, got %q", m.composer.Value())
	}

	// 4. Static Cyber-Roman glamour rendering produces clean inline code without orange background (ANSI 48;5;203 or 38;5;203).
	rendered := RenderMarkdown("Use `k8s-job` workers in **Pantheon**.", 80)
	if !strings.Contains(rendered, "k8s-job") {
		t.Fatalf("expected rendered inline code to contain k8s-job, got %q", rendered)
	}
	if strings.Contains(rendered, "38;5;203") {
		t.Fatalf("expected default orange glamour inline code to be replaced, got %q", rendered)
	}
}

func TestStreamSlashAutocompleteKeepsComposerVisible(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)
	m.status = &StatusPayload{
		ForegroundModel: "sub/agy/gemini-4-neon",
		Tanks:           []EnrichedTank{{LogicalModel: "sub/agy/gemini-4-neon", CostTier: "included", RemainingPct: 80}},
	}
	m.composer.SetValue("/")
	m.resizeLayout()

	v := m.View()
	lines := strings.Split(v, "\n")
	if len(lines) != 30 {
		t.Fatalf("expected exact terminal height 30 with slash autocomplete open, got %d", len(lines))
	}
	composerLine := lines[len(lines)-2]
	if !strings.Contains(composerLine, "› ") || !strings.Contains(composerLine, "/") {
		t.Fatalf("expected the composer prompt ('› /') on the row above the status row, got %q\nfull view:\n%s", composerLine, v)
	}
	if !strings.Contains(v, "/model") && !strings.Contains(v, "/in") {
		t.Fatalf("expected slash command autocomplete suggestions in View(), got:\n%s", v)
	}
	if !strings.Contains(v, "global") || !strings.Contains(v, "gemini-4-neon") {
		t.Fatalf("expected the scope and the model to remain visible, got:\n%s", v)
	}
}

func TestMultiTurnStreamToolClickTogglesExpand(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = updated.(Model)

	threeTraces := []engine.ToolTrace{
		{Name: "execute_code", Arguments: json.RawMessage(`{"code":"const a = 1;"}`), DurationMs: 5},
		{Name: "execute_code", Arguments: json.RawMessage(`{"code":"const b = 2;"}`), DurationMs: 6},
		{Name: "execute_code", Arguments: json.RawMessage(`{"code":"const c = 3;"}`), DurationMs: 7},
	}
	m.items = []ChatItem{
		{Role: "user", Text: "First question"},
		{Role: "assistant", Model: "sub/agy/gemini-4-neon", Text: "First answer", ToolTraces: threeTraces},
		{Role: "user", Text: "Second question"},
		{Role: "assistant", Model: "sub/agy/gemini-4-neon", Text: "Second answer", ToolTraces: threeTraces},
	}
	m.refreshViewportContent()

	findActionRows := func(rendered string) []int {
		var rows []int
		for i, line := range strings.Split(rendered, "\n") {
			if strings.Contains(line, "3 tools ▸") || strings.Contains(line, "3 tools ▾") {
				rows = append(rows, i)
			}
		}
		return rows
	}

	rows := findActionRows(m.View())
	if len(rows) != 2 {
		t.Fatalf("expected 2 collapsed '▸ 3 tools' rows (turn 2 and turn 4), got %v\nview:\n%s", rows, m.View())
	}

	// Click exact rendered line of turn 2 (idx=1) -> expands ONLY turn 2, leaving turn 4 collapsed.
	updated, _ = m.Update(tea.MouseMsg{X: 10, Y: rows[0], Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.isItemExpanded(1) || m.isItemExpanded(3) {
		t.Fatalf("expected clicking turn 2 tool line (Y=%d) to expand ONLY idx=1 (got idx1=%v idx3=%v); toolZones=%+v", rows[0], m.isItemExpanded(1), m.isItemExpanded(3), m.streamToolLines)
	}

	// Click exact rendered line of turn 4 (idx=3) -> expands turn 4 too while keeping turn 2 expanded.
	rowsAfterFirst := findActionRows(m.View())
	if len(rowsAfterFirst) != 2 {
		t.Fatalf("expected 2 action rows (1 expanded, 1 collapsed), got %v", rowsAfterFirst)
	}
	updated, _ = m.Update(tea.MouseMsg{X: 10, Y: rowsAfterFirst[1], Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.isItemExpanded(1) || !m.isItemExpanded(3) {
		t.Fatalf("expected clicking turn 4 tool line (Y=%d) to expand idx=3 (got idx1=%v idx3=%v); toolZones=%+v", rowsAfterFirst[1], m.isItemExpanded(1), m.isItemExpanded(3), m.streamToolLines)
	}

	// Click turn 4 again -> collapses ONLY turn 4, keeping turn 2 expanded.
	rowsBothExpanded := findActionRows(m.View())
	updated, _ = m.Update(tea.MouseMsg{X: 10, Y: rowsBothExpanded[1], Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.isItemExpanded(1) || m.isItemExpanded(3) {
		t.Fatalf("expected clicking turn 4 again to collapse ONLY idx=3 (got idx1=%v idx3=%v); toolZones=%+v", m.isItemExpanded(1), m.isItemExpanded(3), m.streamToolLines)
	}
}

func TestSidePeekOverlayPromoteSaveAndDismiss(t *testing.T) {
	m := NewModel(nil, "todo-demo")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 32})
	m = updated.(Model)

	// 1. Typing '? what port is restate on' + Enter opens Side-Peek without polluting m.items.
	m.composer.SetValue("? what port is restate on")
	m.composer.CursorEnd()
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if !m.peek.Open || len(m.items) != 0 {
		t.Fatalf("expected Side-Peek open with 0 main Stream items, open=%v items=%d", m.peek.Open, len(m.items))
	}
	if len(m.peek.Turns) != 1 || m.peek.Turns[0].Question != "what port is restate on" {
		t.Fatalf("expected leading '? ' stripped in Side-Peek turn, got %+v", m.peek.Turns)
	}
	v := m.View()
	if !strings.Contains(v, "? Side question") || !strings.Contains(v, "what port is restate on") {
		t.Fatalf("expected Side-Peek overlay rendered, got:\n%s", v)
	}

	// 2. Esc dismisses Side-Peek with ZERO trace in main Stream.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.peek.Open || len(m.items) != 0 {
		t.Fatalf("expected Esc to dismiss Side-Peek cleanly with 0 Stream items, open=%v items=%d", m.peek.Open, len(m.items))
	}

	// 3. Alt+/ opens the Side-Peek, a completed answer plus Alt+P promotes to Stream.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}, Alt: true})
	m = updated.(Model)
	if !m.peek.Open {
		t.Fatalf("expected Alt+/ to open the Side-Peek")
	}
	m.peek.Turns = []PeekTurn{{Question: "Check ingress port", Answer: "Restate ingress runs on 8080.", Model: "sub/agy/gemini-4-neon", WorkRole: "chat"}}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}, Alt: true})
	m = updated.(Model)
	if m.peek.Open || len(m.items) != 2 || !strings.Contains(m.notice, "Promoted to Stream") {
		t.Fatalf("expected Alt+P to promote the turn to Stream and close the peek, open=%v items=%d notice=%q", m.peek.Open, len(m.items), m.notice)
	}

	// 4. Alt+S saves to the Brain and closes the peek without adding to Stream.
	m.peek.Open = true
	m.peek.Turns = []PeekTurn{{Question: "Cache PVC", Answer: "Worker cache uses miroir-fast-local 5Gi."}}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}, Alt: true})
	m = updated.(Model)
	if m.peek.Open || len(m.items) != 2 || !strings.Contains(m.notice, "Saved to the Brain") {
		t.Fatalf("expected Alt+S to save to the Brain and close the peek, open=%v items=%d notice=%q", m.peek.Open, len(m.items), m.notice)
	}
}

func TestStreamMarkdownUsesFullTerminalWidth(t *testing.T) {
	theme := DefaultTheme()
	// 125-char plain sentence should NOT wrap at 96 columns when terminal width is 170.
	longLine := "Alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima mike november oscar papa quebec romeo sierra tango."
	rendered, _, _ := RenderStreamDocument(
		theme,
		[]ChatItem{{Role: "assistant", Text: longLine}},
		StreamRenderOptions{Width: 170},
	)
	plain := stripOSCAndCSI(rendered)
	foundFull := false
	for _, ln := range strings.Split(plain, "\n") {
		if strings.Contains(ln, "Alpha bravo") && strings.Contains(ln, "sierra tango.") {
			foundFull = true
			break
		}
	}
	if !foundFull {
		t.Fatalf("expected 125-char sentence to stay on one line at width 170, got:\n%s", plain)
	}
}

func TestActiveStreamEmptyTranscriptNoPlaceholder(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)

	m.streaming = true
	m.streamStart = time.Now().Add(-1500 * time.Millisecond)
	m.items = []ChatItem{
		{Role: "user", Text: "Check cluster status"},
		{Role: "assistant", Streaming: true, StartedAt: m.streamStart},
	}
	m.refreshViewportContent()

	vp := stripOSCAndCSI(m.viewport.View())
	if strings.Contains(vp, "Thinking") || strings.Contains(vp, "Working") {
		t.Fatalf("active stream with zero chunks must not render synthetic Thinking/Working placeholder in transcript:\n%s", vp)
	}
	if !strings.Contains(vp, "Check cluster status") {
		t.Fatalf("user prompt band must still render cleanly in transcript:\n%s", vp)
	}
}

func TestClientStreamChatAutoReconnectsOnTransient503(t *testing.T) {
	var attempts int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			http.Error(w, "rolling restart", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		_, _ = fmt.Fprintf(w, "event: delta\ndata: {\"text\":\"Back online\"}\n\n")
		_, _ = fmt.Fprintf(w, "event: done\ndata: {\"text\":\"Back online\",\"model\":\"sub/agy/gemini-4-neon\"}\n\n")
		if fl != nil {
			fl.Flush()
		}
	}))
	defer ts.Close()

	c := NewClient(ts.URL, "tok")
	c.StreamRetryBackoffs = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}

	var gotStatus string
	var gotDone string
	for chunk := range c.StreamChat(context.Background(), "", "ping", "", false, nil) {
		if chunk.Event == "status" {
			gotStatus = chunk.StatusMessage
		}
		if chunk.Event == "done" && chunk.Final != nil {
			gotDone = chunk.Final.Text
		}
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if !strings.Contains(gotStatus, "Reconnecting to Pantheon (2/4)") {
		t.Fatalf("expected reconnect status chunk, got %q", gotStatus)
	}
	if gotDone != "Back online" {
		t.Fatalf("expected recovered done text 'Back online', got %q", gotDone)
	}
}

func TestBangHistoryPasteAndEnterRoutingNeverCallsLLM(t *testing.T) {
	m := NewModel(nil, "")
	m.width = 100
	m.height = 30
	m.ready = true
	m.pinnedDir = t.TempDir()
	m.history = []string{"normal prompt", "!echo FROM_HISTORY"}

	// 1. Pressing Up onto a "!..." history entry enters modeCommand with stripped command text.
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m = next.(Model)
	if m.composerMode != modeCommand || m.composer.Value() != "echo FROM_HISTORY" {
		t.Fatalf("expected modeCommand with 'echo FROM_HISTORY', got mode=%v val=%q", m.composerMode, m.composer.Value())
	}

	// 2. Pressing Up again onto a normal prompt returns cleanly to modeNormal.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m = next.(Model)
	if m.composerMode != modeNormal || m.composer.Value() != "normal prompt" {
		t.Fatalf("expected modeNormal with 'normal prompt', got mode=%v val=%q", m.composerMode, m.composer.Value())
	}

	// 3. Submitting a pasted "!echo PASTED_CMD" in modeNormal routes to local_cmd, NEVER a user/LLM chat message.
	m.composer.SetValue("!echo PASTED_CMD")
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if len(m.items) != 1 || m.items[0].Role != "local_cmd" || m.items[0].Command != "echo PASTED_CMD" {
		t.Fatalf("expected pasted ! command to route to local_cmd, got items=%+v", m.items)
	}
	if m.localCmdCancel != nil {
		m.localCmdCancel()
	}
}

func TestStreamMicroCraftHeaderQuietMetaSlashNavAndOSC52(t *testing.T) {
	// 1. Quiet assistant headers (no repetitive 'chat / gemini-4-neon (pinned)' spam) + non-default/switch badge shown.
	items := []ChatItem{
		{Role: "user", Text: "Hi"},
		{Role: "assistant", WorkRole: "chat", Model: "sub/agy/gemini-4-neon", RouteReason: "pinned", Text: "Hello", TokensPerSec: 663.2, DurationMs: 4600, InputTokens: 9799, OutputTokens: 120},
		{Role: "user", Text: "Follow-up"},
		{Role: "assistant", WorkRole: "chat", Model: "sub/agy/gemini-4-neon", RouteReason: "pinned", Text: "Still here"},
		{Role: "user", Text: "Deep check"},
		{Role: "assistant", WorkRole: "deep", Model: "sub/claude/claude-opus-5-5", RouteReason: "explicit", Text: "Deep answer"},
	}
	doc, _, _ := RenderStreamDocument(DefaultTheme(), items, StreamRenderOptions{Width: 100})
	if strings.Contains(doc, "(pinned)") || strings.Contains(doc, "chat / gemini-4-neon") {
		t.Fatalf("expected repetitive default chat header spam removed, got:\n%s", doc)
	}
	if !strings.Contains(doc, "Frontier  claude-opus-5-5") {
		t.Fatalf("expected non-default deep role/model badge shown, got:\n%s", doc)
	}
	if strings.Contains(doc, "663 tok/s") || strings.Contains(doc, "9799 tok") {
		t.Fatalf("expected zero per-turn tok/s or raw token noise inside transcript (speed belongs in footer), got:\n%s", doc)
	}
	if strings.Contains(doc, "\nyou\n") || strings.Contains(doc, "\npantheon\n") {
		t.Fatalf("expected zero 'you' or 'pantheon' IRC labels in Platinum Stream, got:\n%s", doc)
	}

	// 2. Slash autocomplete Up/Down keyboard nav + Tab completion + composer stays visible.
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)
	m.composer.SetValue("/")
	m.composer.CursorEnd()
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.slashIdx != 1 {
		t.Fatalf("expected Down arrow to select slashIdx=1, got %d", m.slashIdx)
	}
	v := m.View()
	if len(strings.Split(v, "\n")) != 30 {
		t.Fatalf("expected exact height 30 during slash nav")
	}
	matches := MatchingSlashCommands("/")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if m.composer.Value() != matches[1].Cmd+" " {
		t.Fatalf("expected Tab to complete highlighted slash command %q, got %q", matches[1].Cmd+" ", m.composer.Value())
	}

	// 3. Remote-native OSC 52 clipboard copy via Alt+Y and /copy.
	var oscBuf bytes.Buffer
	m.statusReporter = NewStatusReporter(&oscBuf, true)
	m.items = []ChatItem{
		{Role: "user", Text: "Give me the command"},
		{Role: "assistant", Text: "kubectl -n pantheon get pods"},
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}, Alt: true})
	m = updated.(Model)
	wantOSC := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("kubectl -n pantheon get pods")) + "\x1b\\"
	if oscBuf.String() != wantOSC || m.notice != "Copied the reply" {
		t.Fatalf("expected OSC 52 sequence %q and notice='Copied the reply', got seq=%q notice=%q", wantOSC, oscBuf.String(), m.notice)
	}
}

// TestStreamUndoAndRetryShortcutsAndSlashCommands checks the undo and the retry of a turn.
func TestStreamUndoAndRetryShortcutsAndSlashCommands(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)
	m.items = []ChatItem{
		{Role: "user", Text: "Explain the Flux sync status"},
		{Role: "assistant", Text: "All kustomizations are ready."},
	}
	m.refreshViewportContent()

	// Alt+Z undoes the last turn and restores the prompt into the composer.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}, Alt: true})
	m = updated.(Model)
	if len(m.items) != 0 {
		t.Fatalf("expected Alt+Z to remove the last turn, got %d items", len(m.items))
	}
	if m.composer.Value() != "Explain the Flux sync status" {
		t.Fatalf("expected Alt+Z to restore the prompt into the composer, got %q", m.composer.Value())
	}

	// Alt+R retries the last turn.
	m.items = []ChatItem{
		{Role: "user", Text: "Check pods in ai"},
		{Role: "assistant", Text: "3 pods running."},
	}
	m.composer.Reset()
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}, Alt: true})
	m = updated.(Model)
	if m.notice != "Retrying the last turn" || len(m.items) != 1 || m.items[0].Text != "Check pods in ai" {
		t.Fatalf("expected Alt+R to retry the last turn, notice=%q items=%+v", m.notice, m.items)
	}

	// The Shortcuts overlay shows the remapped undo and retry bindings.
	_ = m.keys.Set("undo", "alt+u")
	_ = m.keys.Set("retry", "alt+t")
	m.shortcutsOpen = true
	ov := ansi.Strip(shortcutsFrame(m))
	if !strings.Contains(ov, "Alt+U") || !strings.Contains(ov, "Alt+T") {
		t.Fatalf("expected the Shortcuts overlay to render the remapped undo and retry bindings, got:\n%s", ov)
	}
}
