package tui

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/usage"
)

func TestTUIStreamingDeltasSpeedAndOverlays(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	m := NewModel(NewClient(srv.URL, "tok"), "demo")

	// 1. Resize to narrow and wide terminals cleanly.
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	m = updated.(Model)
	if v := m.View(); !strings.Contains(v, "Stream") || !strings.Contains(v, "demo") {
		t.Fatalf("narrow view missing expected chrome: %s", v)
	}
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 160, Height: 50})
	m = updated.(Model)

	// 2. Load status with quotas and rolling speed, check Pi footer.
	resetAt := time.Now().UTC().Add(2*time.Hour + 14*time.Minute)
	updated, _ = m.Update(statusMsg{status: &StatusPayload{
		Version:         "v0.7.0",
		ForegroundModel: "sub/agy/gemini-4-neon",
		InboxOpenCount:  2,
		ActiveRuns:      1,
		Tanks: []EnrichedTank{
			{
				Tank: brain.Tank{
					ID:           "sub-agy-neon",
					LogicalModel: "sub/agy/gemini-4-neon",
					CostTier:     "included",
					RemainingPct: 82,
					ResetAt:      &resetAt,
					Enabled:      true,
				},
				Pool:         "google",
				Windows:      []usage.QuotaWindow{{Label: "5h", RemainingPct: 82, ResetAt: &resetAt}},
				AvgTokPerSec: 68.4,
			},
		},
		Quotas: []usage.PlanQuota{
			{
				Pool:                  "google",
				Label:                 "Google AI Ultra",
				Plan:                  "ultra",
				Status:                usage.StatusOK,
				EffectiveRemainingPct: 82,
				Windows:               []usage.QuotaWindow{{Label: "5h", RemainingPct: 82, UsedPct: 18, ResetAt: &resetAt, ModelScope: "gemini"}},
			},
		},
	}})
	m = updated.(Model)
	m.forgeChanges = []brain.ForgeChange{
		{ID: "c1", SpaceID: "demo", Title: "Ready change", Status: brain.ForgeStatusReady},
		{ID: "c2", SpaceID: "demo", Title: "Gate change", Status: brain.ForgeStatusGate},
	}
	v := m.View()
	if !strings.Contains(v, "gemini-4-neon  included") || !strings.Contains(v, "2 waiting") || !strings.Contains(v, "1 running") || !strings.Contains(v, "brain demo") || !strings.Contains(v, "▰") || !strings.Contains(v, "ctx ") {
		t.Fatalf("2-line pi-footer missing expected fields: %s", v)
	}

	// 3. Stream deltas + tool call + done speed metrics.
	m.streaming = true
	m.streamStart = time.Now().Add(-1500 * time.Millisecond)
	m.items = append(m.items, ChatItem{Role: "assistant", Model: "sub/agy/gemini-4-neon", Streaming: true})

	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:    "tool_start",
		ToolName: "execute_code",
		ToolArgs: `{"code":"return llm.query('bulk','hi');"}`,
	}})
	m = updated.(Model)
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:      "tool_result",
		ToolName:   "execute_code",
		ToolResult: `{"result":42}`,
	}})
	m = updated.(Model)
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:        "delta",
		Text:         "Hello **Pantheon**",
		TTFTMs:       380,
		TokPerSec:    68.4,
		ApproxTokens: 20,
	}})
	m = updated.(Model)
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event: "done",
		Final: &engine.TurnResult{
			Model:        "sub/agy/gemini-4-neon",
			Text:         "Hello **Pantheon**",
			InputTokens:  100,
			OutputTokens: 56,
			TTFTMs:       380,
			DurationMs:   1200,
			TokensPerSec: 68.4,
			ToolTraces: []engine.ToolTrace{{
				Name:       "execute_code",
				Arguments:  json.RawMessage(`{"code":"return llm.query('bulk','hi');"}`),
				Output:     `{"result":42}`,
				DurationMs: 12,
			}},
		},
	}})
	m = updated.(Model)
	if m.streaming || m.lastTokSec < 68.0 || m.lastTokSec > 68.6 || m.lastTTFTMs != 380 {
		t.Fatalf("expected finished stream with ~68.3 tok/s and 380ms TTFT, got streaming=%v tok/s=%v ttft=%v", m.streaming, m.lastTokSec, m.lastTTFTMs)
	}
	v = m.View()
	if !strings.Contains(v, "68.3 t/s") || !strings.Contains(v, "1 tool, 1 sub-query") {
		t.Fatalf("expected compact t/s and tool/sub-query summary in rendered stream: %s", v)
	}

	// 4. Ctrl+O toggles tool block expand/collapse.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	if !m.toolsExpanded {
		t.Fatal("expected Ctrl+O to expand tool blocks")
	}

	// 5. Switch views via Alt+2 (Inbox) and Alt+3 (Projects).
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}, Alt: true})
	m = updated.(Model)
	if m.activeTab != TabInbox {
		t.Fatalf("expected TabInbox, got %v", m.activeTab)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}, Alt: true})
	m = updated.(Model)
	if m.activeTab != TabProjects {
		t.Fatalf("expected TabProjects, got %v", m.activeTab)
	}

	// 6. Open Ctrl+K picker and filter for "neon", then Esc closes it.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	m = updated.(Model)
	if !m.palette.Open {
		t.Fatal("expected Ctrl+K to open palette")
	}
	m.palette.Query = "neon"
	if got := m.palette.Filtered(); len(got) != 1 || got[0].Payload != "sub/agy/gemini-4-neon" {
		t.Fatalf("unexpected palette filter results: %+v", got)
	}
	if pv := m.View(); !strings.Contains(pv, "68.4 tok/s") {
		t.Fatalf("expected rolling speed in Ctrl+K picker: %s", pv)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.palette.Open {
		t.Fatal("expected Esc to close palette")
	}

	// 7. Open /usage overlay and verify Google AI Ultra multi-window bars.
	m.usageOpen = true
	if uv := m.View(); !strings.Contains(uv, "Google AI Ultra") || !strings.Contains(uv, "82.0%") {
		t.Fatalf("expected /usage overlay quota bars: %s", uv)
	}

	// 8. Verify Esc cancels an active stream instead of exiting.
	cancelled := false
	_, cancel := context.WithCancel(context.Background())
	m.usageOpen = false
	m.streaming = true
	m.streamCancel = func() { cancelled = true; cancel() }
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if !cancelled || m.streaming {
		t.Fatal("expected Esc to cancel active stream")
	}

	// 9. Zero waiting/running badges and >30m stale quota gauge hide cleanly.
	oldOK := time.Now().UTC().Add(-45 * time.Minute)
	m.forgeChanges = nil
	m.status.InboxOpenCount = 2 // Legacy InboxOpenCount must still yield 0 waiting!
	m.status.ActiveRuns = 0
	m.status.Quotas[0].LastOKAt = &oldOK
	m.status.Quotas[0].Stale = true
	zeroView := m.View()
	if strings.Contains(zeroView, "waiting") || strings.Contains(zeroView, "running") {
		t.Fatalf("expected waiting/running badges hidden at 0: %s", zeroView)
	}
	if strings.Contains(zeroView, "5h ") {
		t.Fatalf("expected >30m stale quota gauge hidden: %s", zeroView)
	}
}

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
	if !m.exitArmed || !strings.Contains(m.View(), "Cleared input. Press Ctrl+C again to exit") {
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
	if !m.exitArmed || !strings.Contains(m.View(), "Press Ctrl+C again to exit Pantheon") {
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

func TestTUIV09NowRunningResumeStepRailAndSteer(t *testing.T) {
	m := NewModel(NewClient("http://127.0.0.1:1", ""), "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 34})
	m = updated.(Model)

	// 1. At 0 active runs, Now Running bar MUST be completely hidden.
	m.status = &StatusPayload{ActiveRuns: 0}
	if bar := m.renderNowRunningBar(110); bar != "" {
		t.Fatalf("expected Now Running bar to be hidden at 0 active runs, got %q", bar)
	}

	// 2. When 1 run is active, Now Running bar renders live phase + model + steer/steps hints.
	m.status = &StatusPayload{
		ActiveRuns: 1,
		RecentRuns: []brain.Run{
			{ID: "01M9RUNACTIVE123", ProjectID: "demo-app", Status: "running", Role: "code", Model: "sub/codex/gpt-6.3-astra", StartedAt: time.Now().Add(-15 * time.Second)},
		},
		ActiveRunSteps: map[string]brain.RunStep{
			"01M9RUNACTIVE123": {RunID: "01M9RUNACTIVE123", Phase: "verify", StepName: "write_and_verify_1", Model: "sub/codex/gpt-6.3-astra"},
		},
	}
	bar := m.renderNowRunningBar(110)
	if !strings.Contains(strings.ToLower(bar), "now running") || !strings.Contains(bar, "demo-app") || !strings.Contains(bar, "verify") {
		t.Fatalf("expected active Now running bar with phase/project, got %q", bar)
	}

	// 3. parseSteerArgs handles both single-active-run shorthand and explicit run ID.
	id1, msg1 := parseSteerArgs("use chi router instead", m.status)
	if id1 != "01M9RUNACTIVE123" || msg1 != "use chi router instead" {
		t.Fatalf("unexpected shorthand steer parse: id=%q msg=%q", id1, msg1)
	}
	id2, msg2 := parseSteerArgs("01M9RUNACTIVE123 keep tests fast", m.status)
	if id2 != "01M9RUNACTIVE123" || msg2 != "keep tests fast" {
		t.Fatalf("unexpected explicit steer parse: id=%q msg=%q", id2, msg2)
	}

	// 4. Projects view renders 3-bullet "Where we left off" Resume Header and vertical Step Rail.
	projSt := &ProjectsState{
		Projects: []brain.Project{
			{
				ID:            "demo-app",
				Name:          "Demo App",
				Stage:         brain.StageShipping,
				DefaultBranch: "main",
				Resume: &brain.ProjectResume{
					CurrentState:         "Build verified (2/2 sensors passed).",
					LastVerifiedArtifact: "artifact://01M9DEMOART",
					NextSuggestedAction:  "Approve & Ship the Inbox card.",
				},
			},
		},
		StepRail: []brain.RunStep{
			{Seq: 1, Phase: "sandbox", StepName: "create_sandbox", Status: "done", ElapsedMs: 320},
			{Seq: 2, Phase: "code", StepName: "generate_code_1", Status: "done", Model: "sub/codex/gpt-6.3-astra", ElapsedMs: 1400},
		},
	}
	projView := RenderProjectsView(DefaultTheme(), projSt, m.status.RecentRuns, 110, 34)
	for _, want := range []string{"Summary", "Build verified", "Verified bundle ready", "Step Rail", "generate_code_1", "Mount in Stream"} {
		if !strings.Contains(projView, want) {
			t.Fatalf("expected Projects view to contain %q, got:\n%s", want, projView)
		}
	}
	if strings.Contains(projView, "artifact://01M9DEMOART") || strings.Contains(projView, "01M9RUNACTIVE123") {
		t.Fatalf("expected zero raw ULIDs or artifact:// URIs in Projects view, got:\n%s", projView)
	}

	// 5. Stream document renders transparent "role / model (reason)" badge.
	doc, _, _ := RenderStreamDocument(DefaultTheme(), []ChatItem{
		{Role: "assistant", WorkRole: "code", Model: "sub/codex/gpt-6.3-astra", RouteReason: "agy at 91%", Text: "Done."},
	}, StreamRenderOptions{Width: 90})
	if !strings.Contains(doc, "code / gpt-6.3-astra (agy at 91%)") {
		t.Fatalf("expected transparent route badge in Stream, got:\n%s", doc)
	}
}

func TestTUIMouseClicksDynamicKeybindingsAndShortcuts(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")

	m := NewModel(NewClient("http://127.0.0.1:1", "tok"), "")
	m.configPath = cfgPath
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)

	// 1. Verify top-right clickable utility triggers (Picker, Usage, Keys) via exact layout zones.
	findZone := func(id string) HitZone {
		_, _, curZones := m.topBarLayout(120)
		for _, z := range curZones {
			if z.ID == id {
				return z
			}
		}
		t.Fatalf("missing topbar hit zone %q in %+v", id, curZones)
		return HitZone{}
	}

	zPicker := findZone("util:picker")
	updated, _ = m.Update(tea.MouseMsg{X: zPicker.X1 + 1, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.palette.Open {
		t.Fatal("expected clicking Picker trigger to open palette")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)

	zUsage := findZone("util:usage")
	updated, _ = m.Update(tea.MouseMsg{X: zUsage.X1 + 1, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.usageOpen {
		t.Fatal("expected clicking Usage trigger to open usage overlay")
	}
	updated, _ = m.Update(tea.MouseMsg{X: 5, Y: 5, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if m.usageOpen {
		t.Fatal("expected click to dismiss usage overlay")
	}

	zKeys := findZone("util:keys")
	updated, _ = m.Update(tea.MouseMsg{X: zKeys.X1 + 1, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.shortcutsOpen {
		t.Fatal("expected clicking Keys trigger to open shortcuts overlay")
	}
	sv := m.View()
	for _, want := range []string{"Φ Shortcuts", "Global", "Navigation", cfgPath} {
		if !strings.Contains(sv, want) {
			t.Fatalf("shortcuts overlay missing %q:\n%s", want, sv)
		}
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)

	// 2. Press Ctrl+/ (ctrl+_) and type /keys to open Shortcuts overlay; bare ? opens it on Inbox/Projects.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlUnderscore})
	m = updated.(Model)
	if !m.shortcutsOpen {
		t.Fatal("expected Ctrl+/ (ctrl+_) to open shortcuts overlay")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlUnderscore})
	m = updated.(Model)
	if m.shortcutsOpen {
		t.Fatal("expected second Ctrl+/ to close shortcuts overlay")
	}
	m.activeTab = TabInbox
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}})
	m = updated.(Model)
	if !m.shortcutsOpen {
		t.Fatal("expected bare ? on Inbox to open shortcuts overlay")
	}
	m.shortcutsOpen = false
	m.activeTab = TabStream
	updated, _ = m.submitComposerText("/keys")
	m = updated.(Model)
	if !m.shortcutsOpen {
		t.Fatal("expected /keys command to open shortcuts overlay")
	}
	m.shortcutsOpen = false

	// 3. Remap bindings live via /bind, verify persistence to config.toml and dynamic UI hints everywhere.
	updated, _ = m.submitComposerText("/bind approve y")
	m = updated.(Model)
	updated, _ = m.submitComposerText("/bind toggle_tools ctrl+t")
	m = updated.(Model)
	updated, _ = m.submitComposerText("/bind palette ctrl+p")
	m = updated.(Model)

	loaded := config.LoadFromDir(dir)
	if loaded.KeyBindings.Approve != "y" || loaded.KeyBindings.ToggleOut != "ctrl+t" || loaded.KeyBindings.Palette != "ctrl+p" {
		t.Fatalf("expected /bind changes persisted to config.toml, got %+v", loaded.KeyBindings)
	}
	topRendered := stripOSCAndCSI(m.renderTopBar(120))
	if !strings.Contains(topRendered, "^P") || !strings.Contains(topRendered, "Picker") {
		t.Fatalf("expected topbar to dynamically show remapped ^P Picker, got %q", topRendered)
	}
	m.shortcutsOpen = true
	sv = m.View()
	if !strings.Contains(sv, "custom") || !strings.Contains(sv, "Ctrl+P") || !strings.Contains(sv, "Ctrl+T") {
		t.Fatalf("expected shortcuts overlay to show custom and remapped keys, got:\n%s", sv)
	}
	m.shortcutsOpen = false

	// 4. Stream mouse click on Code Mode tool block toggles toolsExpanded; click composer focuses composer.
	m.items = []ChatItem{
		{
			Role: "assistant",
			Text: "Checked cluster.",
			ToolTraces: []engine.ToolTrace{
				{Name: "execute_code", Arguments: json.RawMessage(`{"code":"return 42;"}`), Output: "42", DurationMs: 9},
			},
		},
	}
	m.refreshViewportContent()
	if len(m.streamToolLines) == 0 {
		t.Fatal("expected streamToolLines to track Code Mode tool block")
	}
	toolClickY := m.bodyTopY() + m.streamToolLines[0].Start - m.viewport.YOffset
	updated, _ = m.Update(tea.MouseMsg{X: 10, Y: toolClickY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.isItemExpanded(0) {
		t.Fatal("expected clicking Code Mode tool block in Stream to expand that item's tools")
	}
	vpTools := stripOSCAndCSI(m.viewport.View())
	if !strings.Contains(vpTools, "▾ 1 tool") || !strings.Contains(vpTools, "▎") || strings.Contains(vpTools, "click to collapse") {
		t.Fatalf("expected spare expanded tool block with ▎ rail and zero tutorial noise, got:\n%s", vpTools)
	}
	// Pressing remapped Ctrl+T toggles global toolsExpanded cleanly.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	m = updated.(Model)
	if !m.toolsExpanded {
		t.Fatal("expected remapped Ctrl+T to toggle toolsExpanded")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	m = updated.(Model)
	if m.toolsExpanded {
		t.Fatal("expected second remapped Ctrl+T to collapse toolsExpanded")
	}
	m.composer.Blur()
	updated, _ = m.Update(tea.MouseMsg{X: 10, Y: m.bodyTopY() + m.viewport.Height + 1, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.composer.Focused() {
		t.Fatal("expected clicking composer region to focus composer")
	}

	// 5. Switch to Forge via topbar click, and also test Inbox card selection + inline Inspect pill via legacy /inbox route.
	zForge := findZone("tab:forge")
	updated, _ = m.Update(tea.MouseMsg{X: zForge.X1 + 1, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if m.activeTab != TabForge {
		t.Fatalf("expected TabForge after clicking Forge tab, got %v", m.activeTab)
	}

	m.inbox.Cards = []brain.Task{
		{ID: "t1", ProjectID: "p1", Title: "First Card"},
		{
			ID: "t2", ProjectID: "p2", Title: "Second Card",
			Card: &brain.InboxCard{ArtifactID: "art-2", RunID: "run-2", Summary: "Ready to review"},
		},
	}
	m.inbox.PreviewBundles["art-2"] = &ArtifactBundle{Summary: "Bundle 2", Files: map[string]string{"main.go": "package main"}}

	updated, _ = m.switchTab(TabInbox, false)
	m = updated.(Model)
	if m.activeTab != TabInbox {
		t.Fatalf("expected TabInbox after switching to Inbox, got %v", m.activeTab)
	}
	inboxView := m.View()
	if !strings.Contains(inboxView, "[y] Approve") {
		t.Fatalf("expected Inbox inline pill to reflect remapped 'y' approve key, got:\n%s", inboxView)
	}
	// Click card 1 (Y = bodyTopY(2) + idx(1) = 3)
	updated, _ = m.Update(tea.MouseMsg{X: 8, Y: 3, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if m.inbox.Cursor != 1 {
		t.Fatalf("expected clicking Inbox card 1 to select cursor=1, got %d", m.inbox.Cursor)
	}

	// Compute exact X of inline Inspect pill and click it (Y = bodyTopY(2) + actionRow(2) = 4).
	listW := min(38, 120/3)
	detailX := listW + 2
	pills := buildInboxActionPills(m.theme, m.keys, m.inbox.Cards[1])
	px := detailX + 2
	inspectX := -1
	for _, p := range pills {
		if p.ID == "inspect" {
			inspectX = px + 1
			break
		}
		px += p.Width + 2
	}
	if inspectX < 0 {
		t.Fatal("expected inline Inspect pill for card with artifact")
	}
	updated, _ = m.Update(tea.MouseMsg{X: inspectX, Y: 4, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if m.inbox.Inspecting == nil || m.inbox.InspectArtifact != "art-2" {
		t.Fatalf("expected clicking inline Inspect pill to open artifact inspector for art-2, got %+v", m.inbox.Inspecting)
	}
	m.inbox.Inspecting = nil

	// 6. Switch to Projects via legacy /projects route, select project 1, then click Run row 1 to inspect its Step Rail.
	m.projects.Projects = []brain.Project{
		{ID: "p1", Name: "Alpha", Stage: brain.StageShaping, DefaultBranch: "main"},
		{ID: "p2", Name: "Beta", Stage: brain.StageBuilding, DefaultBranch: "main"},
	}
	m.projects.Detail = &ProjectDetail{
		Project: m.projects.Projects[1],
		Runs: []brain.Run{
			{ID: "run-a", ProjectID: "p2", Status: "succeeded", Model: "sub/codex/gpt-6.3-astra"},
			{ID: "run-b", ProjectID: "p2", Status: "running", Model: "sub/claude/claude-opus-5-5"},
		},
	}
	updated, _ = m.switchTab(TabProjects, false)
	m = updated.(Model)
	if m.activeTab != TabProjects {
		t.Fatalf("expected TabProjects after switching to Projects, got %v", m.activeTab)
	}
	// Click project 1 (Y = bodyTopY(2) + idx(1) = 3)
	updated, _ = m.Update(tea.MouseMsg{X: 8, Y: 3, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if m.projects.Cursor != 1 {
		t.Fatalf("expected clicking project row 1 to select cursor=1, got %d", m.projects.Cursor)
	}
	pListW := min(34, 120/3)
	pDetailX := pListW + 2
	_, runMeta := renderProjectDetail(m.theme, &m.projects, nil, 120-pListW-3, 25)
	run1Y := 2 + runMeta.runsStartRow + 1
	updated, _ = m.Update(tea.MouseMsg{X: pDetailX + 4, Y: run1Y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if m.projects.SelectedRunID != "run-b" {
		t.Fatalf("expected clicking Run row 1 to select run-b, got %q", m.projects.SelectedRunID)
	}

	// 7. Verify exact terminal height stability across ALL tabs (no jumping or footer collision).
	for _, tab := range []ViewTab{TabStream, TabForge, TabInbox, TabProjects} {
		m.activeTab = tab
		rendered := m.View()
		lines := strings.Split(rendered, "\n")
		if len(lines) != m.height {
			t.Fatalf("tab %v rendered %d lines, expected exact height %d", tab, len(lines), m.height)
		}
	}
}

func TestTransparentThemeAndCollapsedTools(t *testing.T) {
	// 1. Verify zero hardcoded dark background patches in theme styles and glamour inline code.
	for _, th := range []Theme{DefaultTheme(), LightTheme()} {
		samples := []string{
			th.TabActive.Render("1 Stream"),
			th.SelectedRow.Render("▸ todo-demo"),
			th.FooterStyle.Render("pantheon / global"),
		}
		for _, s := range samples {
			if strings.Contains(s, "48;2;") || strings.Contains(s, "48;5;") {
				t.Fatalf("expected transparent theme style without ANSI background escape, got %q", s)
			}
		}
	}
	mdOut := RenderMarkdown("Checked `todo-demo` and `go-test` cleanly.", 80)
	if strings.Contains(mdOut, "48;2;") || strings.Contains(mdOut, "48;5;") {
		t.Fatalf("expected glamour inline code without ANSI background patch, got %q", mdOut)
	}

	// 2. Verify collapsed tool traces render ONE clean line without dumping raw JS.
	traces := []engine.ToolTrace{
		{Name: "execute_code", Arguments: json.RawMessage(`{"code":"const s1 = pantheon.readState('todo-demo');"}`), DurationMs: 14},
		{Name: "execute_code", Arguments: json.RawMessage(`{"code":"const s2 = pantheon.readState('other');"}`), DurationMs: 9},
	}
	collapsed := renderToolTracesWithHover(DefaultTheme(), traces, 90, false, false, config.DefaultKeyMap())
	if strings.Contains(collapsed, "\n") {
		t.Fatalf("expected single collapsed line, got multi-line: %q", collapsed)
	}
	if !strings.Contains(collapsed, "▸ 2 tools") || strings.Contains(collapsed, "(Ctrl+O)") {
		t.Fatalf("expected spare collapsed summary '▸ 2 tools' without tutorial parentheticals, got %q", collapsed)
	}
	if strings.Contains(collapsed, "const s1") || strings.Contains(collapsed, "execute_code") {
		t.Fatalf("collapsed tool block must not dump raw JS code, got %q", collapsed)
	}

	expanded := renderToolTracesWithHover(DefaultTheme(), traces, 90, true, false, config.DefaultKeyMap())
	if !strings.Contains(expanded, "const s1") || !strings.Contains(expanded, "✓ execute_code") || strings.Contains(expanded, "[1] execute_code") {
		t.Fatalf("expanded tool block should show ✓ execute_code and code without [1] numbering, got %q", expanded)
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
	composerLine := lines[len(lines)-4]
	if !strings.Contains(composerLine, "› ") || !strings.Contains(composerLine, "/") {
		t.Fatalf("expected composer prompt ('› /') on line above footer hairline, got %q\nfull view:\n%s", composerLine, v)
	}
	if !strings.Contains(v, "/model") && !strings.Contains(v, "/in") {
		t.Fatalf("expected slash command autocomplete suggestions in View(), got:\n%s", v)
	}
	if !strings.Contains(v, "global") || !strings.Contains(v, "gemini-4-neon") || !strings.Contains(v, "ctx ") {
		t.Fatalf("expected 2-line footer with scope pill, model, and ctx percentage to remain visible, got:\n%s", v)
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
			if strings.Contains(line, "▸ 3 tools") || strings.Contains(line, "▾ 3 tools") {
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

func TestStreamGhostTextTier0AndAcceptanceKeys(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)
	m.history = []string{"check why flux kustomization failed"}
	m.projects.Projects = []brain.Project{{ID: "todo-demo", Name: "Todo Demo"}}

	// 1. Tier-0 local history match triggers immediately on typing "check".
	for _, r := range "check" {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(Model)
	}
	if m.ghostSuffix != " why flux kustomization failed" {
		t.Fatalf("expected Tier-0 local history ghost suffix, got %q", m.ghostSuffix)
	}
	// Rendered view shows inline ghost text and keeps exact height 30.
	v := m.View()
	if gotH := len(strings.Split(v, "\n")); gotH != 30 {
		t.Fatalf("expected exact height 30 with ghost text, got %d", gotH)
	}
	if !strings.Contains(v, "why flux") {
		t.Fatalf("expected muted ghost text rendered inline in composer, got:\n%s", v)
	}

	// 2. Typing matching characters slices ghost text locally in 0ms with zero flicker.
	for _, r := range " wh" {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(Model)
	}
	if m.composer.Value() != "check wh" || m.ghostSuffix != "y flux kustomization failed" {
		t.Fatalf("expected 0ms ghost slicing, composer=%q ghost=%q", m.composer.Value(), m.ghostSuffix)
	}

	// 3. Tab accepts NEXT WORD only.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if m.composer.Value() != "check why" || m.ghostSuffix != " flux kustomization failed" {
		t.Fatalf("expected Tab to accept next word, composer=%q ghost=%q", m.composer.Value(), m.ghostSuffix)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if m.composer.Value() != "check why flux" || m.ghostSuffix != " kustomization failed" {
		t.Fatalf("expected second Tab to accept ' flux', composer=%q ghost=%q", m.composer.Value(), m.ghostSuffix)
	}

	// 4. Right Arrow at end of input accepts FULL suggestion.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m = updated.(Model)
	if m.composer.Value() != "check why flux kustomization failed" || m.ghostSuffix != "" {
		t.Fatalf("expected Right Arrow to accept full ghost suggestion, composer=%q ghost=%q", m.composer.Value(), m.ghostSuffix)
	}

	// 5. Shift+Tab toggles primary views (Stream <-> Forge), while Right Arrow accepts full ghost.
	m.activeTab = TabStream
	m.composer.SetValue("deploy ")
	m.composer.CursorEnd()
	m.ghostSuffix = "pantheon to namespace ai"
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	m = updated.(Model)
	if m.activeTab != TabForge {
		t.Fatalf("expected Shift+Tab to switch to Forge, got tab=%v", m.activeTab)
	}
	m.activeTab = TabStream

	// 6. Esc dismisses ghost text silently in 0ms.
	m.composer.SetValue("restart ")
	m.composer.CursorEnd()
	m.ghostSuffix = "restate pod"
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.ghostSuffix != "" || m.composer.Value() != "restart " {
		t.Fatalf("expected Esc to dismiss ghost text only, composer=%q ghost=%q", m.composer.Value(), m.ghostSuffix)
	}

	// 7. Non-matching character dismisses ghost text silently in 0ms.
	m.ghostSuffix = "restate pod"
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}})
	m = updated.(Model)
	if m.ghostSuffix != "" {
		t.Fatalf("expected non-matching char to dismiss ghost text, got %q", m.ghostSuffix)
	}

	// 8. When typing '/', Tab still completes slash commands first.
	m.composer.SetValue("/mod")
	m.composer.CursorEnd()
	m.ghostSuffix = "ignored"
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if m.composer.Value() != "/model " {
		t.Fatalf("expected Tab to complete slash command first, got %q", m.composer.Value())
	}

	// 9. Tier-0 /in <project> match works immediately.
	m.composer.Reset()
	for _, r := range "/in tod" {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(Model)
	}
	if m.ghostSuffix != "o-demo" {
		t.Fatalf("expected Tier-0 /in project match 'o-demo', got %q", m.ghostSuffix)
	}
}

func TestStreamUndoAndRetryShortcutsAndSlashCommands(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)
	m.items = []ChatItem{
		{Role: "user", Text: "Explain the Flux sync status"},
		{Role: "assistant", Text: "All kustomizations are ready."},
	}
	m.refreshViewportContent()

	// Alt+Z undoes the last turn and restores the prompt into composer.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}, Alt: true})
	m = updated.(Model)
	if len(m.items) != 0 {
		t.Fatalf("expected Alt+Z to remove last turn, got %d items", len(m.items))
	}
	if m.composer.Value() != "Explain the Flux sync status" {
		t.Fatalf("expected Alt+Z to restore prompt into composer, got %q", m.composer.Value())
	}

	// Alt+R retries the last turn.
	m.items = []ChatItem{
		{Role: "user", Text: "Check pods in ai"},
		{Role: "assistant", Text: "3 pods running."},
	}
	m.composer.Reset()
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}, Alt: true})
	m = updated.(Model)
	if m.notice != "retrying last turn" || len(m.items) != 1 || m.items[0].Text != "Check pods in ai" {
		t.Fatalf("expected Alt+R to retry last turn, notice=%q items=%+v", m.notice, m.items)
	}

	// Shortcuts overlay dynamically displays remapped undo/retry bindings.
	_ = m.keys.Set("undo", "alt+u")
	_ = m.keys.Set("retry", "alt+t")
	ov, _ := RenderShortcutsBox(m.theme, m.keys, "~/.config/pantheon/config.toml", 120, 40, 0)
	if !strings.Contains(ov, "Alt+U") || !strings.Contains(ov, "Alt+T") || !strings.Contains(ov, "Undo last turn") {
		t.Fatalf("expected Shortcuts overlay to render dynamic undo/retry bindings, got:\n%s", ov)
	}
}

func TestStreamGhostCursorChainingAndMultiline(t *testing.T) {
	client := NewClient("http://127.0.0.1:0", "tok")
	m := NewModel(client, "todo-demo")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)

	// 1. Composer uses steady static cursor and thin vertical beam caret with zero reverse-video block.
	if m.composer.Cursor.Mode() != cursor.CursorStatic {
		t.Fatalf("expected static composer cursor to prevent blink-out flicker, got %v", m.composer.Cursor.Mode())
	}
	caret := renderGhostCaret(m.theme)
	if !strings.Contains(caret, ghostCaretGlyph) {
		t.Fatalf("expected thin beam caret glyph %q, got %q", ghostCaretGlyph, caret)
	}

	// 2. Single-character input schedules a Tier-1 suggest debounce cmd.
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	m = updated.(Model)
	if cmd == nil {
		t.Fatalf("expected 1-char input 'f' to schedule Tier-1 suggest debounce cmd")
	}

	// 3. Rendered composer displays zero-shift underlined first ghost rune + muted rest after trailing space.
	m.composer.SetValue("check ")
	m.composer.CursorEnd()
	m.ghostSuffix = "flux logs"
	line := renderComposerWithGhostAndAttachments(m.composer, m.theme, m.ghostSuffix, 120, modeNormal, nil, 0, 0)
	wantTail := m.theme.fgStyleForColor(m.theme.Accent).Underline(true).Render("f") + m.theme.MetaText.Render("lux logs")
	if !strings.Contains(line, wantTail) {
		t.Fatalf("expected zero-shift underlined 'f' + muted 'lux logs', got %q", line)
	}

	// 4. Right Arrow at end of input accepts full ghost and immediately schedules follow-up chaining suggest cmd.
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m = updated.(Model)
	if m.composer.Value() != "check flux logs" || m.ghostSuffix != "" {
		t.Fatalf("expected Right Arrow to accept full ghost, val=%q ghost=%q", m.composer.Value(), m.ghostSuffix)
	}
	if cmd == nil {
		t.Fatalf("expected Right Arrow to schedule follow-up suggest cmd for continuous chaining")
	}

	// 5. Second Right Arrow chains next full ghost cleanly.
	m.ghostSuffix = " in namespace ai"
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m = updated.(Model)
	if m.composer.Value() != "check flux logs in namespace ai" || m.ghostSuffix != "" {
		t.Fatalf("expected Right Arrow to accept full ghost, val=%q ghost=%q", m.composer.Value(), m.ghostSuffix)
	}
	if cmd == nil {
		t.Fatalf("expected Right Arrow to schedule follow-up suggest cmd for continuous chaining")
	}

	// 6. Exhausting last word via Tab also schedules follow-up chaining suggest cmd.
	m.ghostSuffix = " now"
	updated, cmd = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if m.composer.Value() != "check flux logs in namespace ai now" || m.ghostSuffix != "" {
		t.Fatalf("expected Tab on final word to accept it, val=%q ghost=%q", m.composer.Value(), m.ghostSuffix)
	}
	if cmd == nil {
		t.Fatalf("expected exhausting final word via Tab to schedule follow-up suggest cmd")
	}

	// 7. Multi-line prompt supports cursor-at-end detection and renders ghost text on the active last line.
	m.composer.SetValue("First line context\ncheck ")
	m.composer.CursorEnd()
	m.syncComposerHeight()
	if !composerCursorAtEnd(m.composer) {
		t.Fatalf("expected composerCursorAtEnd=true on multi-line prompt at end")
	}
	multiRendered := renderComposerWithGhostAndAttachments(m.composer, m.theme, "flux pods", 120, modeNormal, nil, 0, 0)
	multiLines := strings.Split(multiRendered, "\n")
	if len(multiLines) != 2 {
		t.Fatalf("expected 2 rendered lines for multi-line composer with ghost, got %d: %q", len(multiLines), multiRendered)
	}
	if !strings.Contains(multiLines[1], m.theme.fgStyleForColor(m.theme.Accent).Underline(true).Render("f")+m.theme.MetaText.Render("lux pods")) {
		t.Fatalf("expected zero-shift underlined first rune + muted suffix on active last line, got %q", multiLines[1])
	}
}

func TestPendingAttachmentsCleanRenderAndRemoval(t *testing.T) {
	client := NewClient("http://127.0.0.1:0", "tok")
	m := NewModel(client, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)

	updated, _ = m.Update(filesUploadedMsg{
		artifacts: []brain.Artifact{
			{ID: "artifact://01M9V0N5NX3D6B3F0JH91HBJ0G", Filename: "screen-a.png", SizeBytes: 8090},
			{ID: "artifact://01M9V0N5NX3D6B3F0JH91HBJ0H", Filename: "trace.log", SizeBytes: 2048},
		},
	})
	m = updated.(Model)

	view := m.View()
	if strings.Contains(view, "📎") || strings.Contains(view, "artifact://") {
		t.Fatalf("expected zero emoji and zero raw artifact:// ULID in pending attachment view, got:\n%s", view)
	}
	if !strings.Contains(view, "screen-a.png") || !strings.Contains(view, "trace.log") || !strings.Contains(view, "×") {
		t.Fatalf("expected clean filename and × remove mark in view, got:\n%s", view)
	}
	if !strings.Contains(view, "Backspace to remove") {
		t.Fatalf("expected Backspace to remove hint when composer is empty, got:\n%s", view)
	}

	// 1. Backspace on empty composer pops the last pending attachment.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	m = updated.(Model)
	if len(m.pendingAttachments) != 1 || m.pendingAttachments[0].Filename != "screen-a.png" {
		t.Fatalf("expected Backspace on empty composer to pop trace.log, got %+v", m.pendingAttachments)
	}
	if m.notice != "removed trace.log" {
		t.Fatalf("expected notice 'removed trace.log', got %q", m.notice)
	}

	// 2. Mouse click on pending attachment row removes that specific attachment.
	m.pendingAttachments = append(m.pendingAttachments, brain.Artifact{
		ID: "artifact://01M9V0N5NX3D6B3F0JH91HBJ0J", Filename: "second.txt", SizeBytes: 512,
	})
	m.resizeLayout()
	topY := m.bodyTopY()
	footerH := lipgloss.Height(m.renderPiFooter(m.width))
	bodyH := max(1, m.height-topY-footerH)
	dockStr, hit := m.streamBottomDockLayout(m.width)
	vpHeight := max(3, bodyH-lipgloss.Height(dockStr))
	firstAttachY := topY + vpHeight + hit.attachStart

	updated, _ = m.Update(tea.MouseMsg{
		X:      10,
		Y:      firstAttachY,
		Action: tea.MouseActionPress,
		Button: tea.MouseButtonLeft,
	})
	m = updated.(Model)
	if len(m.pendingAttachments) != 1 || m.pendingAttachments[0].Filename != "second.txt" {
		t.Fatalf("expected mouse click on row 0 to remove screen-a.png, got %+v", m.pendingAttachments)
	}

	// 3. /detach clears all remaining pending attachments.
	m.pendingAttachments = append(m.pendingAttachments, brain.Artifact{
		ID: "artifact://01M9V0N5NX3D6B3F0JH91HBJ0K", Filename: "third.txt", SizeBytes: 128,
	})
	updated, _ = m.submitComposerText("/detach")
	m = updated.(Model)
	if len(m.pendingAttachments) != 0 {
		t.Fatalf("expected /detach to clear all pending attachments, got %+v", m.pendingAttachments)
	}

	// 4. Esc on idle empty composer pops last pending attachment.
	m.pendingAttachments = []brain.Artifact{
		{ID: "artifact://01M9V0N5NX3D6B3F0JH91HBJ0M", Filename: "fourth.txt", SizeBytes: 64},
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if len(m.pendingAttachments) != 0 {
		t.Fatalf("expected Esc on idle empty composer to pop pending attachment, got %+v", m.pendingAttachments)
	}
}

func TestStreamGhostFooterTipAndAutocompleteTogglePersistence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")

	m := NewModel(NewClient("http://127.0.0.1:0", "tok"), "")
	m.configPath = cfgPath
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)
	m.history = []string{"check cluster pods right now"}

	// 1. Idle footer has ZERO ghost hint clutter.
	idleView := m.View()
	if strings.Contains(idleView, "Tab word") {
		t.Fatalf("idle footer must not show ghost accept tips when no suggestion is active")
	}
	if len(strings.Split(idleView, "\n")) != 30 {
		t.Fatalf("expected exact height 30 in idle view")
	}

	// 2. Active ghost shows calm contextual tip on top footer line with zero layout shift.
	m.composer.SetValue("check ")
	m.composer.CursorEnd()
	m.ghostSuffix = "cluster pods right now"
	activeView := stripOSCAndCSI(m.View())
	if !strings.Contains(activeView, "Tab") || !strings.Contains(activeView, "word") || !strings.Contains(activeView, "→") || !strings.Contains(activeView, "all") || !strings.Contains(activeView, "Esc") {
		t.Fatalf("expected contrast key-cap ghost accept tip in footer when ghostSuffix is active, got:\n%s", activeView)
	}
	if len(strings.Split(activeView, "\n")) != 30 {
		t.Fatalf("expected zero vertical shift (height 30) with ghost footer tip, got %d", len(strings.Split(activeView, "\n")))
	}

	// 3. /suggest off clears ghost immediately, persists autocomplete=false, and skips Tier-0 + Tier-1.
	updated, _ = m.submitComposerText("/suggest off")
	m = updated.(Model)
	if m.autocompleteEnabled || m.ghostSuffix != "" || m.notice != "Autocomplete off" {
		t.Fatalf("expected /suggest off to disable and clear ghost, enabled=%v ghost=%q notice=%q", m.autocompleteEnabled, m.ghostSuffix, m.notice)
	}
	if persisted := config.LoadFromDir(dir); persisted.AutocompleteEnabled() {
		t.Fatalf("expected /suggest off to persist autocomplete=false in %s", cfgPath)
	}
	m.composer.Reset()
	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	m = updated.(Model)
	if m.ghostSuffix != "" || cmd != nil {
		t.Fatalf("expected Tier-0 and Tier-1 to be skipped while autocomplete is off, ghost=%q cmd=%v", m.ghostSuffix, cmd)
	}

	// 4. Bare /suggest toggles back ON and persists autocomplete=true.
	updated, _ = m.submitComposerText("/suggest")
	m = updated.(Model)
	if !m.autocompleteEnabled || m.notice != "Autocomplete on" {
		t.Fatalf("expected bare /suggest to toggle back on, enabled=%v notice=%q", m.autocompleteEnabled, m.notice)
	}
	if persisted := config.LoadFromDir(dir); !persisted.AutocompleteEnabled() {
		t.Fatalf("expected /suggest toggle on to persist autocomplete=true")
	}

	// 5. Shortcuts overlay includes ghost text and /suggest tips.
	ov, _ := RenderShortcutsBox(m.theme, m.keys, cfgPath, 120, 40, 0)
	if !strings.Contains(ov, "Tab word") || !strings.Contains(ov, "/suggest") {
		t.Fatalf("expected Shortcuts overlay to list ghost tips and /suggest, got:\n%s", ov)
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
	if !strings.Contains(v, "? Side-Peek") || !strings.Contains(v, "what port is restate on") {
		t.Fatalf("expected Side-Peek overlay rendered, got:\n%s", v)
	}

	// 2. Esc dismisses Side-Peek with ZERO trace in main Stream.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.peek.Open || len(m.items) != 0 {
		t.Fatalf("expected Esc to dismiss Side-Peek cleanly with 0 Stream items, open=%v items=%d", m.peek.Open, len(m.items))
	}

	// 3. Alt+F opens Side-Peek, completed answer + 'p' promotes to Stream.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}, Alt: true})
	m = updated.(Model)
	if !m.peek.Open {
		t.Fatalf("expected Alt+F to open Side-Peek")
	}
	m.peek.Turns = []PeekTurn{{Question: "Check ingress port", Answer: "Restate ingress runs on 8080.", Model: "sub/agy/gemini-4-neon", WorkRole: "chat"}}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	m = updated.(Model)
	if m.peek.Open || len(m.items) != 2 || m.notice != "promoted to stream" {
		t.Fatalf("expected 'p' to promote turn to Stream and close peek, open=%v items=%d notice=%q", m.peek.Open, len(m.items), m.notice)
	}

	// 4. 's' saves to Brain and closes peek without adding to Stream.
	m.peek.Open = true
	m.peek.Turns = []PeekTurn{{Question: "Cache PVC", Answer: "Worker cache uses miroir-fast-local 5Gi."}}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	m = updated.(Model)
	if m.peek.Open || len(m.items) != 2 || m.notice != "saved to brain" {
		t.Fatalf("expected 's' to save to Brain and close peek, open=%v items=%d notice=%q", m.peek.Open, len(m.items), m.notice)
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
	if !strings.Contains(doc, "deep / claude-opus-5-5") {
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
	if oscBuf.String() != wantOSC || m.notice != "copied" {
		t.Fatalf("expected OSC 52 sequence %q and notice='copied', got seq=%q notice=%q", wantOSC, oscBuf.String(), m.notice)
	}
}

func TestMountedProjectOrientationAndPaletteSwitch(t *testing.T) {
	m := NewModel(nil, "")
	m.projects.Projects = []brain.Project{
		{ID: "todo-demo", Name: "Todo Demo", Stage: brain.StageShipping},
		{ID: "payments-api", Name: "Payments API", Stage: brain.StageBuilding},
	}
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)

	// 1. Global stream should NOT show mounted project tag above composer.
	vGlobal := m.View()
	if strings.Contains(vGlobal, "/out for global") {
		t.Fatalf("did not expect mounted project banner in global stream: %s", vGlobal)
	}
	if len(strings.Split(vGlobal, "\n")) != 30 {
		t.Fatalf("expected exact height 30 in global stream")
	}

	// 2. Open Ctrl+K picker from global stream: should offer Switch to /in <project>, NOT /out.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	m = updated.(Model)
	var hasOut, hasTodo, hasPayments bool
	for _, it := range m.palette.Items {
		if it.Kind == "leave_project" {
			hasOut = true
		}
		if it.Kind == "mount_project" && it.Payload == "todo-demo" {
			hasTodo = true
		}
		if it.Kind == "mount_project" && it.Payload == "payments-api" {
			hasPayments = true
		}
	}
	if hasOut || !hasTodo || !hasPayments {
		t.Fatalf("unexpected global palette items: hasOut=%v hasTodo=%v hasPayments=%v", hasOut, hasTodo, hasPayments)
	}

	// 3. Select 'Switch to /in todo-demo' via palette -> mounts project and displays cyan tag above composer.
	m.palette.Query = "todo-demo"
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.project != "todo-demo" {
		t.Fatalf("expected palette mount_project to set m.project='todo-demo', got %q", m.project)
	}
	vMounted := stripOSCAndCSI(m.View())
	if !strings.Contains(vMounted, "todo-demo") || !strings.Contains(vMounted, "brain todo-demo") {
		t.Fatalf("expected mounted project scope pill in footer, got: %s", vMounted)
	}
	if strings.Contains(vMounted, "/out for global") {
		t.Fatalf("redundant /out for global row above composer must be removed, got: %s", vMounted)
	}
	if len(strings.Split(vMounted, "\n")) != 30 {
		t.Fatalf("expected exact height 30 with mounted project banner")
	}

	// 4. Open Ctrl+K picker while mounted -> offers 'Return to global stream (/out)' and selecting it returns to global.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	m = updated.(Model)
	m.palette.Query = "/out"
	filtered := m.palette.Filtered()
	if len(filtered) != 1 || filtered[0].Kind != "leave_project" {
		t.Fatalf("expected Return to global stream (/out) entry, got: %+v", filtered)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.project != "" {
		t.Fatalf("expected leave_project to return to global stream, got m.project=%q", m.project)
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

func TestModalComposerModesAnimatedToolTreeAndAutoScrollLock(t *testing.T) {
	m := NewModel(nil, "")
	m.setPinnedDir(t.TempDir())
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 28})
	m = updated.(Model)

	// 0. Baseline normal mode dock height, minimal placeholder, and distinct Crimson Red Command color.
	if m.composer.Placeholder != "Message Pantheon" {
		t.Fatalf("expected minimal normal placeholder 'Message Pantheon', got %q", m.composer.Placeholder)
	}
	normalDockH := lipgloss.Height(m.renderStreamBottomDock(m.width))
	normalFooter := m.renderPiFooter(m.width)
	if DefaultTheme().Command != lipgloss.Color("#ef4444") || LightTheme().Command != lipgloss.Color("#dc2626") {
		t.Fatalf("expected distinct Crimson Red Command color, got dark=%q light=%q", DefaultTheme().Command, LightTheme().Command)
	}
	if DefaultTheme().Command == DefaultTheme().Warning || LightTheme().Command == LightTheme().Warning {
		t.Fatalf("Command and Warning colors must be distinct")
	}

	// 1. Pressing '?' on empty composer consumes '?' (zero literal '?') and switches to modeQuestion
	// with IDENTICAL dock height (zero 1-row jump) and tinted footer top hairline.
	updated, _ = m.handleStreamKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}})
	m = updated.(Model)
	if m.composerMode != modeQuestion || m.composer.Value() != "" {
		t.Fatalf("expected modeQuestion with empty value, got mode=%v val=%q", m.composerMode, m.composer.Value())
	}
	if m.composer.Placeholder != "Quick question" {
		t.Fatalf("expected minimal question placeholder 'Quick question', got %q", m.composer.Placeholder)
	}
	if qDockH := lipgloss.Height(m.renderStreamBottomDock(m.width)); qDockH != normalDockH {
		t.Fatalf("expected zero-jump identical dock height in modeQuestion (%d == %d)", qDockH, normalDockH)
	}
	qFooter := m.renderPiFooter(m.width)
	if !strings.HasPrefix(qFooter, m.theme.RuleColored(max(20, m.width), m.theme.Warning)+"\n") {
		t.Fatalf("expected footer top rule tinted Warning in modeQuestion")
	}
	vQ := stripOSCAndCSI(m.View())
	if !strings.Contains(vQ, "? ") || !strings.Contains(vQ, "Quick question") {
		t.Fatalf("expected amber ? prompt and question placeholder in View(), got:\n%s", vQ)
	}
	// Backspace on empty exits back to modeNormal.
	updated, _ = m.handleStreamKey(tea.KeyMsg{Type: tea.KeyBackspace})
	m = updated.(Model)
	if m.composerMode != modeNormal {
		t.Fatalf("expected Backspace on empty to return to modeNormal, got %v", m.composerMode)
	}
	if m.renderPiFooter(m.width) != normalFooter {
		t.Fatalf("expected footer rule to revert to normal after exiting modeQuestion")
	}

	// 2. Pressing '!' on empty composer consumes '!' (zero literal '!') and switches to modeCommand
	// with IDENTICAL dock height (zero 1-row jump) and Crimson Red footer top hairline.
	updated, _ = m.handleStreamKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'!'}})
	m = updated.(Model)
	if m.composerMode != modeCommand || m.composer.Value() != "" {
		t.Fatalf("expected modeCommand with empty value, got mode=%v val=%q", m.composerMode, m.composer.Value())
	}
	if m.composer.Placeholder != "Run local command" {
		t.Fatalf("expected minimal command placeholder 'Run local command', got %q", m.composer.Placeholder)
	}
	if cDockH := lipgloss.Height(m.renderStreamBottomDock(m.width)); cDockH != normalDockH {
		t.Fatalf("expected zero-jump identical dock height in modeCommand (%d == %d)", cDockH, normalDockH)
	}
	cFooter := m.renderPiFooter(m.width)
	if !strings.HasPrefix(cFooter, m.theme.RuleColored(max(20, m.width), m.theme.Command)+"\n") {
		t.Fatalf("expected footer top rule tinted Command in modeCommand")
	}
	vCmd := stripOSCAndCSI(m.View())
	if !strings.Contains(vCmd, "! ") || !strings.Contains(vCmd, "Run local command") {
		t.Fatalf("expected red ! prompt and command placeholder in View(), got:\n%s", vCmd)
	}
	// Esc exits back to modeNormal cleanly.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.composerMode != modeNormal {
		t.Fatalf("expected Esc to exit modeCommand, got %v", m.composerMode)
	}

	// 2b. Bridge approval delivery never silently drops approval events when Events channel is full.
	br := NewLocalBridgeClient("http://127.0.0.1:0", "", t.TempDir(), nil)
	for i := 0; i < cap(br.Events); i++ {
		br.Events <- LocalBridgeEvent{WriteNotice: fmt.Sprintf("fill-%d", i)}
	}
	ar := &LocalApprovalRequest{CallID: "c-full", Kind: "exec", Command: "rm -rf /tmp/x"}
	// Context-canceled delivery unblocks cleanly with context.DeadlineExceeded.
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer shortCancel()
	if err := br.emitEventCtx(shortCtx, LocalBridgeEvent{Approval: ar}); err != context.DeadlineExceeded {
		t.Fatalf("expected context.DeadlineExceeded on full channel, got %v", err)
	}
	// Once consumer drains a slot, emitEventCtx delivers the approval cleanly without dropping it.
	delivered := make(chan error, 1)
	go func() {
		delivered <- br.emitEventCtx(context.Background(), LocalBridgeEvent{Approval: ar})
	}()
	<-br.Events
	select {
	case err := <-delivered:
		if err != nil {
			t.Fatalf("expected approval event delivered once channel drained, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for approval event delivery")
	}
	// Stop unblocks waiting approval send cleanly.
	for len(br.Events) < cap(br.Events) {
		br.Events <- LocalBridgeEvent{WriteNotice: "refill"}
	}
	stopErr := make(chan error, 1)
	go func() {
		stopErr <- br.emitEventCtx(context.Background(), LocalBridgeEvent{Approval: ar})
	}()
	time.Sleep(10 * time.Millisecond)
	br.Stop()
	select {
	case err := <-stopErr:
		if err == nil || !strings.Contains(err.Error(), "bridge stopped") {
			t.Fatalf("expected 'bridge stopped' error when bridge stops, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for stopped bridge to unblock approval send")
	}

	// 3. Vibrant live tool step tree during streaming -> collapses cleanly to 1-line summary when finished.
	liveRaw, _, _ := RenderStreamDocument(DefaultTheme(), []ChatItem{
		{Role: "user", Text: "Check local git status"},
		{
			Role:      "assistant",
			Model:     "sub/agy/gemini-4-neon",
			Streaming: true,
			StartedAt: time.Now().Add(-700 * time.Millisecond),
			ToolTraces: []engine.ToolTrace{
				{Name: "execute_code", Arguments: json.RawMessage(`{"code":"local.readFile('cmd/main.go')"}`), Output: "ok", DurationMs: 12},
				{Name: "execute_code", Arguments: json.RawMessage(`{"code":"local.exec('git diff')"}`), Output: ""},
			},
			ToolStarts: []time.Time{time.Now().Add(-500 * time.Millisecond), time.Now().Add(-300 * time.Millisecond)},
		},
	}, StreamRenderOptions{Width: 100, SpinnerView: OculusArcSpinner(0), LiveStats: "184.0 tok/s"})
	liveDoc := stripOSCAndCSI(liveRaw)
	if !strings.Contains(liveDoc, "✓ Read local cmd/main.go") || !strings.Contains(liveDoc, "◜ Running local: git diff") {
		t.Fatalf("expected live step tree with completed + active local steps, got:\n%s", liveDoc)
	}

	doneRaw, _, _ := RenderStreamDocument(DefaultTheme(), []ChatItem{
		{Role: "user", Text: "Check local git status"},
		{
			Role:      "assistant",
			Model:     "sub/agy/gemini-4-neon",
			Streaming: false,
			Text:      "Everything is clean.",
			ToolTraces: []engine.ToolTrace{
				{Name: "execute_code", Arguments: json.RawMessage(`{"code":"local.readFile('cmd/main.go')"}`), Output: "ok", DurationMs: 12},
				{Name: "execute_code", Arguments: json.RawMessage(`{"code":"local.exec('git diff')"}`), Output: "clean", DurationMs: 45},
			},
		},
	}, StreamRenderOptions{Width: 100, SpinnerView: OculusArcSpinner(0)})
	doneDoc := stripOSCAndCSI(doneRaw)
	if !strings.Contains(doneDoc, "▸ 2 tools") || strings.Contains(doneDoc, "◜ Running local") {
		t.Fatalf("expected completed turn to collapse live step tree into 1-line summary, got:\n%s", doneDoc)
	}

	// 4. Auto-scroll preservation: scrolling up mid-stream shows "↓ New output" and never yanks back down.
	var longHistory []ChatItem
	for i := 0; i < 18; i++ {
		longHistory = append(longHistory, ChatItem{Role: "user", Text: "Question line\nmore text"})
		longHistory = append(longHistory, ChatItem{Role: "assistant", Text: "Answer paragraph with multiple lines\nline 2\nline 3"})
	}
	longHistory = append(longHistory, ChatItem{Role: "assistant", Streaming: true, Text: "Streaming now"})
	m.items = longHistory
	m.streaming = true
	m.autoScroll = true
	m.refreshViewportContent()

	// User scrolls up to top -> autoScroll turns false; incoming delta must NOT yank back to bottom.
	m.viewport.GotoTop()
	m.autoScroll = m.viewport.AtBottom()
	if m.autoScroll {
		t.Fatalf("expected autoScroll=false after scrolling up in long transcript")
	}
	yBefore := m.viewport.YOffset
	updated, _ = m.handleStreamChunk(streamChunkMsg{chunk: SSEChunk{Event: "delta", Text: " more tokens"}})
	m = updated.(Model)
	if m.viewport.YOffset != yBefore {
		t.Fatalf("expected viewport YOffset=%d preserved while user scrolled up, got %d", yBefore, m.viewport.YOffset)
	}
	vScroll := stripOSCAndCSI(m.View())
	if !strings.Contains(vScroll, "↓ New output") {
		t.Fatalf("expected '↓ New output' cue when scrolled up during active stream, got:\n%s", vScroll)
	}
}

func TestComposerSoftWrapZeroShiftCaretAndLookaheadPrefetch(t *testing.T) {
	// 1. Soft-wrapping a 180-char single-line prompt onto multiple visual lines without ever
	// falling back to Bubble Tea's solid block cursor or losing ghost text.
	var prefetchCalls int
	var lastReq SuggestRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/stream/suggest" {
			prefetchCalls++
			_ = json.NewDecoder(r.Body).Decode(&lastReq)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"suffix": " in namespace ai"})
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	m := NewModel(NewClient(srv.URL, ""), "")
	m.width = 70
	m.height = 24
	m.ready = true
	m.autocompleteEnabled = true
	m.pinnedDir = t.TempDir()
	m.resizeLayout()

	longPrompt := "Check why the flux kustomization in namespace ai is failing to reconcile after the latest HelmRelease upgrade and verify whether the control plane pod logs show any database timeout"
	if len(longPrompt) < 180 {
		t.Fatalf("expected >=180-char test prompt, got %d", len(longPrompt))
	}
	m.composer.SetValue(longPrompt)
	m.composer.CursorEnd()
	m.syncComposerHeight()

	if m.composer.Height() < 3 {
		t.Fatalf("expected soft-wrapped composer height >= 3 for 180-char prompt at width 70, got %d", m.composer.Height())
	}
	if !composerCursorAtEnd(m.composer) {
		t.Fatalf("expected composerCursorAtEnd=true on soft-wrapped 180-char prompt")
	}

	renderedLong := renderComposerWithGhostAndAttachments(m.composer, m.theme, " errors right now", m.width, modeNormal, nil, 0, 0)
	plainLong := stripOSCAndCSI(renderedLong)
	longLines := strings.Split(plainLong, "\n")
	if len(longLines) < 3 {
		t.Fatalf("expected >=3 rendered wrapped visual lines, got %d:\n%s", len(longLines), plainLong)
	}
	if !strings.HasPrefix(longLines[0], "› ") || !strings.HasPrefix(longLines[1], "  ") {
		t.Fatalf("expected '› ' on line 0 and '  ' on continuation lines, got:\n%s", plainLong)
	}
	if !strings.Contains(plainLong, "timeout▏errors") {
		t.Fatalf("expected thin beam caret absorbing leading space on final wrapped line, got:\n%s", plainLong)
	}
	if strings.Contains(renderedLong, "█") {
		t.Fatalf("must never fall back to block cursor on wrapped prompts, got:\n%q", renderedLong)
	}

	// 2. Tab zero-shift leading-space absorption: "Give me a list" + " of all" -> "Give me a list▏of all"
	// with exact 1 cell between "list" and "of" (never a 2-cell "list▏ of" jump).
	m.composer.SetValue("Give me a list")
	m.composer.CursorEnd()
	m.syncComposerHeight()
	renderedSpace := stripOSCAndCSI(renderComposerWithGhostAndAttachments(m.composer, m.theme, " of all the pods", m.width, modeNormal, nil, 0, 0))
	if renderedSpace != "› Give me a list▏of all the pods" {
		t.Fatalf("expected exact 1-cell leading-space absorption '› Give me a list▏of all the pods', got %q", renderedSpace)
	}

	// 3. Mid-word and post-space ghost text insert ZERO extra columns (underlined first rune).
	m.composer.SetValue("Check why the fl")
	m.composer.CursorEnd()
	renderedMid := stripOSCAndCSI(renderComposerWithGhostAndAttachments(m.composer, m.theme, "ux deployment", m.width, modeNormal, nil, 0, 0))
	if renderedMid != "› Check why the flux deployment" {
		t.Fatalf("expected 0-shift mid-word render '› Check why the flux deployment', got %q", renderedMid)
	}
	m.composer.SetValue("Check why the flux ")
	m.composer.CursorEnd()
	renderedPostSpace := stripOSCAndCSI(renderComposerWithGhostAndAttachments(m.composer, m.theme, "deployment", m.width, modeNormal, nil, 0, 0))
	if renderedPostSpace != "› Check why the flux deployment" {
		t.Fatalf("expected 0-shift post-space render '› Check why the flux deployment', got %q", renderedPostSpace)
	}

	// 4. 32-entry 60s-TTL LRU cache gives 0ms hit and evicts oldest past 32 entries.
	var cache ghostLRU
	now := time.Now()
	for i := 0; i < 35; i++ {
		cache.Put(ghostCacheKey("p", modeNormal, fmt.Sprintf("prefix-%d", i)), fmt.Sprintf(" suffix-%d", i), now)
	}
	if _, ok := cache.Get(ghostCacheKey("p", modeNormal, "prefix-0"), now); ok {
		t.Fatalf("expected oldest entry prefix-0 to be evicted past 32 entries")
	}
	if got, ok := cache.Get(ghostCacheKey("p", modeNormal, "prefix-34"), now.Add(30*time.Second)); !ok || got != " suffix-34" {
		t.Fatalf("expected hit for prefix-34 within 60s TTL, got (%q, %v)", got, ok)
	}
	if _, ok := cache.Get(ghostCacheKey("p", modeNormal, "prefix-34"), now.Add(61*time.Second)); ok {
		t.Fatalf("expected prefix-34 to expire after 60s TTL")
	}

	// 5. Lookahead prefetch on Tab when <= 2 words remain, stitching seamlessly onto tail.
	m.composer.SetValue("Give me a list")
	m.composer.CursorEnd()
	m.ghostSuffix = " of all the pods"
	// Tab 1: accepts " of" -> rest = " all the pods" (3 words, no prefetch yet)
	updated, cmd := m.handleStreamKey(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if m.composer.Value() != "Give me a list of" || m.ghostSuffix != " all the pods" {
		t.Fatalf("after Tab 1 got val=%q ghost=%q", m.composer.Value(), m.ghostSuffix)
	}
	if cmd != nil {
		t.Fatalf("expected no prefetch yet when 3 words remain")
	}
	// Tab 2: accepts " all" -> rest = " the pods" (2 words <= 2 -> triggers lookahead prefetch!)
	updated, cmd = m.handleStreamKey(tea.KeyMsg{Type: tea.KeyTab})
	m = updated.(Model)
	if m.composer.Value() != "Give me a list of all" || m.ghostSuffix != " the pods" {
		t.Fatalf("after Tab 2 got val=%q ghost=%q", m.composer.Value(), m.ghostSuffix)
	}
	if cmd == nil {
		t.Fatalf("expected lookahead prefetch cmd when <= 2 words remain")
	}
	prefetchMsg := cmd()
	updated, _ = m.Update(prefetchMsg)
	m = updated.(Model)
	if prefetchCalls != 1 {
		t.Fatalf("expected 1 lookahead prefetch request, got %d", prefetchCalls)
	}
	if lastReq.Prefix != "Give me a list of all the pods" || lastReq.Mode != "normal" || lastReq.LocalDir == "" {
		t.Fatalf("expected lookahead prefetch for full composer+ghost with rich context, got %+v", lastReq)
	}
	if m.ghostSuffix != " the pods in namespace ai" {
		t.Fatalf("expected prefetched continuation stitched smoothly onto tail, got %q", m.ghostSuffix)
	}
}

func stripOSCAndCSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
				i++
			}
			if i < len(s) {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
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

func TestOculusStatusRuleExactWidthsAndZeroJump(t *testing.T) {
	for _, themeName := range []string{"dark", "light"} {
		th := ThemeByName(themeName)
		for _, w := range []int{52, 80, 120} {
			for frame := 0; frame < 6; frame++ {
				line := th.OculusStatusRule(w, frame, "Thinking", "1.4s", th.Accent, true)
				if strings.Contains(line, "\n") {
					t.Fatalf("theme=%s w=%d frame=%d: expected single-line notch, got newline:\n%s", themeName, w, frame, line)
				}
				if gotW := lipgloss.Width(line); gotW != w {
					t.Fatalf("theme=%s w=%d frame=%d: lipgloss.Width=%d, want %d (plain=%q)", themeName, w, frame, gotW, w, stripOSCAndCSI(line))
				}
				plain := stripOSCAndCSI(line)
				arc := OculusArcSpinner(frame)
				if !strings.Contains(plain, arc) || !strings.Contains(plain, "Thinking") || !strings.Contains(plain, "1.4s") {
					t.Fatalf("theme=%s w=%d frame=%d: missing arc/phase/elapsed in %q", themeName, w, frame, plain)
				}
				if w >= 64 && !strings.Contains(plain, "Esc") {
					t.Fatalf("theme=%s w=%d: expected Esc hint at wide width, got %q", themeName, w, plain)
				}
				if w < 64 && strings.Contains(plain, "Esc") {
					t.Fatalf("theme=%s w=%d: expected Esc hint omitted on narrow width < 64, got %q", themeName, w, plain)
				}
			}
		}
	}

	// Verify idle composer dock height == active composer dock height (0-row vertical jump).
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)
	idleDock := m.renderStreamBottomDock(100)
	idleH := lipgloss.Height(idleDock)

	m.streaming = true
	m.streamStart = time.Now().Add(-800 * time.Millisecond)
	m.items = []ChatItem{
		{Role: "user", Text: "Hello"},
		{Role: "assistant", Streaming: true, StartedAt: m.streamStart},
	}
	activeDock := m.renderStreamBottomDock(100)
	activeH := lipgloss.Height(activeDock)
	if idleH != activeH {
		t.Fatalf("expected 0-row height jump between idle (%d) and active (%d) composer dock", idleH, activeH)
	}
	plainActive := stripOSCAndCSI(activeDock)
	if !strings.Contains(plainActive, "Esc") || !strings.Contains(plainActive, OculusArcSpinner(m.animFrame)) {
		t.Fatalf("expected embedded Oculus notch in active composer dock, got:\n%s", plainActive)
	}
}

func TestFooterContextMicroMeterBandsAndNarrowOmission(t *testing.T) {
	th := DefaultTheme()

	low := th.RenderContextMeter(20)
	warn := th.RenderContextMeter(75)
	crit := th.RenderContextMeter(92)
	for name, rendered := range map[string]string{"low": low, "warn": warn, "crit": crit} {
		plain := stripOSCAndCSI(rendered)
		if lipgloss.Width(plain) != 6 {
			t.Fatalf("%s meter width = %d, want 6 (%q)", name, lipgloss.Width(plain), plain)
		}
		if !strings.Contains(plain, "▪") {
			t.Fatalf("%s meter missing filled micro-dot ▪: %q", name, plain)
		}
	}
	if low == warn || warn == crit {
		t.Fatalf("expected distinct color bands across low/warn/crit context percentages")
	}

	// Verify footer shows 6-cell ▪/▫ meter at width >= 76 and omits it cleanly at width < 76.
	m := NewModel(nil, "")
	m.status = &StatusPayload{ForegroundModel: "gemini/gemini-4-neon"}
	m.items = []ChatItem{{Role: "assistant", InputTokens: 25600}} // 20% of 128k

	wideFooter := stripOSCAndCSI(m.renderPiFooter(110))
	if !strings.Contains(wideFooter, "ctx ") || !strings.Contains(wideFooter, "▪") || !strings.Contains(wideFooter, "20%") {
		t.Fatalf("expected wide footer to render 6-cell context meter and 20%%, got:\n%s", wideFooter)
	}

	narrowFooter := stripOSCAndCSI(m.renderPiFooter(68))
	if strings.Contains(narrowFooter, "▪") || strings.Contains(narrowFooter, "▫") {
		t.Fatalf("expected narrow footer (<76 cols) to omit 6-cell context meter, got:\n%s", narrowFooter)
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

func TestPlatinumErrorUXAmberRetryNotchAndInPlaceRetry(t *testing.T) {
	m := NewModel(nil, "")
	m.width = 110
	m.height = 30
	m.ready = true
	m.streaming = true
	m.streamStart = time.Now().Add(-500 * time.Millisecond)
	m.items = []ChatItem{
		{Role: "user", Text: "check cluster status"},
		{Role: "assistant", Streaming: true, StartedAt: m.streamStart},
	}

	// 1. SSE status event renders live amber retry notch in composer top rule.
	next, _ := m.handleStreamChunk(streamChunkMsg{
		chunk: SSEChunk{
			Event:         "status",
			StatusPhase:   "retrying",
			StatusMessage: "Reconnecting to subscription runner (2/4)",
		},
	})
	m = next.(Model)
	dock := stripOSCAndCSI(m.renderStreamBottomDock(110))
	if !strings.Contains(dock, "Reconnecting to subscription runner (2/4)") {
		t.Fatalf("expected amber retry notch text, got:\n%s", dock)
	}

	// 2. Structured error chunk drops empty placeholder assistant item, shows crimson summary, hides raw ClusterIP by default.
	rawDetail := `call subscription runner: Post "http://pantheon-sub-runner:9090/v1/turn": dial tcp 10.43.88.84:9090: connect: connection refused`
	next, _ = m.handleStreamChunk(streamChunkMsg{
		chunk: SSEChunk{
			Event:        "error",
			Err:          fmt.Errorf("Subscription runner temporarily unreachable"),
			ErrCode:      "sub_runner_unreachable",
			ErrDetail:    rawDetail,
			ErrRetryable: true,
		},
	})
	m = next.(Model)
	if len(m.items) != 2 || m.items[1].Role != "error" {
		t.Fatalf("expected [user, error] with empty assistant placeholder removed, got %+v", m.items)
	}
	docCollapsed, zones, _ := RenderStreamDocument(m.theme, m.items, StreamRenderOptions{Width: 110, ExpandedTools: m.expandedTools, Keys: m.keys})
	plainCollapsed := stripOSCAndCSI(docCollapsed)
	if !strings.Contains(plainCollapsed, "▎ Subscription runner temporarily unreachable") {
		t.Fatalf("expected crimson-railed clean summary, got:\n%s", plainCollapsed)
	}
	if !strings.Contains(plainCollapsed, "Alt+R retry") || !strings.Contains(plainCollapsed, "▸ details") {
		t.Fatalf("expected Alt+R retry and collapsed details hint, got:\n%s", plainCollapsed)
	}
	if strings.Contains(plainCollapsed, "10.43.88.84") {
		t.Fatalf("raw ClusterIP detail must stay hidden when collapsed, got:\n%s", plainCollapsed)
	}
	if len(zones) != 1 || zones[0].Kind != "error" {
		t.Fatalf("expected clickable error detail zone, got %+v", zones)
	}

	// 3. Expanding via per-item toggle reveals raw technical detail cleanly.
	m.toggleItemExpanded(1)
	docExpanded, _, _ := RenderStreamDocument(m.theme, m.items, StreamRenderOptions{Width: 110, ExpandedTools: m.expandedTools, Keys: m.keys})
	plainExpanded := stripOSCAndCSI(docExpanded)
	if !strings.Contains(plainExpanded, "10.43.88.84:9090") {
		t.Fatalf("expected raw technical detail when expanded, got:\n%s", plainExpanded)
	}

	// 4. Alt+R retries failed turn in place without duplicating the user prompt band or leaving stale error card.
	next, _ = m.triggerUndoOrRetry(true)
	m = next.(Model)
	userCount := 0
	errCount := 0
	for _, it := range m.items {
		if it.Role == "user" {
			userCount++
		}
		if it.Role == "error" {
			errCount++
		}
	}
	if userCount != 1 || errCount != 0 {
		t.Fatalf("expected exactly 1 user band and 0 error items after Alt+R in-place retry, got user=%d err=%d items=%+v", userCount, errCount, m.items)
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

func TestPlatinumPaletteAndInlinePickers(t *testing.T) {
	th := DefaultTheme()
	st := &StatusPayload{
		ForegroundModel: "sub/agy/gemini-4-neon",
		Tanks: []EnrichedTank{
			{Pool: "agy", RemainingPct: 88, AvgTokPerSec: 94.2},
		},
	}
	st.Tanks[0].LogicalModel = "sub/agy/gemini-4-neon"
	st.Tanks[0].CostTier = "included"
	st.Tanks[0].Enabled = true

	p := PaletteState{
		Open:  true,
		Items: BuildPaletteItemsWithContext(st, true, "", nil),
	}
	rendered := stripOSCAndCSI(RenderPaletteBox(th, &p, 110, 32, ""))
	if !strings.Contains(rendered, BrandGlyph+" Picker") || !strings.Contains(rendered, "▎") || !strings.Contains(rendered, "●") {
		t.Fatalf("expected Platinum palette header, ▎ focus rail, and active ● model dot, got:\n%s", rendered)
	}

	m := NewModel(nil, "")
	m.width = 100
	m.height = 30
	m.ready = true
	m.composer.SetValue("/mo")
	slashDock := stripOSCAndCSI(m.renderStreamBottomDock(100))
	if !strings.Contains(slashDock, "Commands (1/") || !strings.Contains(slashDock, "▎") {
		t.Fatalf("expected Platinum inline slash panel with header and ▎ focus rail, got:\n%s", slashDock)
	}
}
