package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
)

func TestBootArrivalHoldInstantSkipAndDisable(t *testing.T) {
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	m := NewModel(NewClient("https://pantheon.example.com", "tok"), "")
	m.nowFn = func() time.Time { return now }
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)

	// 1. Active boot splash renders Sovereign Basilica + Connecting status.
	m.startBootSplash()
	if !m.bootSplashActive {
		t.Fatalf("expected bootSplashActive=true after startBootSplash")
	}
	view := stripOSCAndCSI(m.View())
	if !strings.Contains(view, BrandWordmark) || !strings.Contains(view, "Connecting to pantheon.example.com") {
		t.Fatalf("expected Basilica wordmark and Connecting status in boot splash, got:\n%s", view)
	}

	// Once status arrives during hold, status line upgrades to Ready.
	m.status = &StatusPayload{Version: "v1.29.0", ForegroundModel: "sub/agy/gemini-4-neon"}
	now = now.Add(600 * time.Millisecond)
	viewReady := stripOSCAndCSI(m.View())
	if !strings.Contains(viewReady, "Ready") {
		t.Fatalf("expected Ready status once status arrives during boot splash, got:\n%s", viewReady)
	}

	// 2. bootSplashDoneMsg ends the hold cleanly.
	updated, _ = m.Update(bootSplashDoneMsg{})
	m = updated.(Model)
	if m.bootSplashActive {
		t.Fatalf("expected bootSplashDoneMsg to dismiss boot splash")
	}

	// 3. Instant-skip on typing a printable rune dismisses splash and passes rune straight to composer.
	m.startBootSplash()
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}})
	m = updated.(Model)
	if m.bootSplashActive {
		t.Fatalf("expected keypress to immediately skip boot splash")
	}
	if m.composer.Value() != "h" {
		t.Fatalf("expected typed rune 'h' passed straight to composer on instant-skip, got %q", m.composer.Value())
	}

	// 4. Instant-skip on mouse press dismisses splash cleanly.
	m.startBootSplash()
	updated, _ = m.Update(tea.MouseMsg{X: 10, Y: 10, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if m.bootSplashActive {
		t.Fatalf("expected mouse click to immediately skip boot splash")
	}

	// 5. boot_splash = false disables boot splash completely.
	disabled := false
	uiCfg := config.UIConfig{BootSplash: &disabled}.Merge()
	if uiCfg.BootSplashEnabled() {
		t.Fatalf("expected BootSplashEnabled()=false when configured false")
	}
}

func TestAmbientSanctuaryManualIdleWorkerAmberAndWakeKey(t *testing.T) {
	now := time.Date(2026, 12, 15, 19, 0, 0, 0, time.UTC)
	m := NewModel(NewClient("https://pantheon.example.com", "tok"), "")
	m.nowFn = func() time.Time { return now }
	m.lastInputAt = now
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)

	// 1. Manual /sanctuary enters Living Ambient Sanctuary.
	updated, _ = m.submitComposerText("/sanctuary")
	m = updated.(Model)
	if !m.sanctuaryActive {
		t.Fatalf("expected /sanctuary to activate Ambient Sanctuary")
	}

	// Active worker + open Forge changes renders live worker status line + amber Forge cue + wake hint.
	m.status = &StatusPayload{
		ActiveRuns: 1,
		RecentRuns: []brain.Run{
			{ID: "run-1", ProjectID: "todo-go", Status: "running", Steps: 4, StartedAt: now.Add(-32 * time.Second)},
		},
		ActiveRunSteps: map[string]brain.RunStep{
			"run-1": {RunID: "run-1", Seq: 4, StepName: "running tests", Status: "running"},
		},
	}
	m.forgeChanges = []brain.ForgeChange{
		{ID: "c1", SpaceID: "todo-go", Title: "CLI tests", Status: brain.ForgeStatusReady},
		{ID: "c2", SpaceID: "api", Title: "Schema migration", Status: brain.ForgeStatusGate},
	}
	sView := stripOSCAndCSI(m.View())
	for _, want := range []string{BrandWordmark, "Worker", "todo-go", "step 4", "running tests", "2 changes ready in Forge", "Press any key to return"} {
		if !strings.Contains(sView, want) {
			t.Fatalf("expected Ambient Sanctuary to contain %q, got:\n%s", want, sView)
		}
	}
	if strings.Contains(sView, "·") {
		// Note: Sovereign Basilica art row 0 has two decorative sky motes '·', so check only status/hint lines.
		for _, ln := range strings.Split(sView, "\n") {
			if (strings.Contains(ln, "Worker") || strings.Contains(ln, "Inbox") || strings.Contains(ln, "Press any key")) && strings.Contains(ln, "·") {
				t.Fatalf("unexpected middle dot in Sanctuary status line: %q", ln)
			}
		}
	}

	// 2. Wake keypress exits Sanctuary AND consumes the key so nothing leaks into composer!
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m = updated.(Model)
	if m.sanctuaryActive {
		t.Fatalf("expected keypress to exit Ambient Sanctuary")
	}
	if m.composer.Value() != "" {
		t.Fatalf("expected wake key to be consumed cleanly without typing into composer, got %q", m.composer.Value())
	}

	// 3. Idle trigger does NOT fire when composer is non-empty or while streaming.
	m.idleCheckGen = 7
	m.lastInputAt = now
	now = now.Add(10 * time.Minute)
	m.composer.SetValue("drafting a prompt")
	updated, _ = m.Update(sanctuaryIdleCheckMsg{gen: 7})
	m = updated.(Model)
	if m.sanctuaryActive {
		t.Fatalf("expected idle Sanctuary NOT to trigger with non-empty composer")
	}

	m.composer.Reset()
	m.streaming = true
	updated, _ = m.Update(sanctuaryIdleCheckMsg{gen: m.idleCheckGen})
	m = updated.(Model)
	if m.sanctuaryActive {
		t.Fatalf("expected idle Sanctuary NOT to trigger while streaming")
	}

	// 4. Idle trigger fires cleanly when idle, composer empty, and not streaming.
	m.streaming = false
	updated, _ = m.Update(sanctuaryIdleCheckMsg{gen: m.idleCheckGen})
	m = updated.(Model)
	if !m.sanctuaryActive {
		t.Fatalf("expected idle Sanctuary to activate after sanctuary_idle_seconds of inactivity")
	}
}

func TestClearCanvasAndEmptyInboxBasilica(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)
	m.items = []ChatItem{
		{Role: "user", Text: "Hello"},
		{Role: "assistant", Text: "World"},
	}
	m.refreshViewportContent()

	// /clear clears visible canvas back to Sovereign Basilica without deleting remote history.
	updated, _ = m.submitComposerText("/clear")
	m = updated.(Model)
	if len(m.items) != 0 {
		t.Fatalf("expected /clear to clear visible items, got %d", len(m.items))
	}
	vpView := stripOSCAndCSI(m.viewport.View())
	if !strings.Contains(vpView, BrandWordmark) {
		t.Fatalf("expected Sovereign Basilica empty canvas after /clear, got:\n%s", vpView)
	}

	// Empty Inbox Sanctuary renders 9-line Compact Monolithic Temple Basilica above Inbox clear.
	emptyInbox := stripOSCAndCSI(RenderInboxView(m.theme, &InboxState{AnimFrame: 5}, 100, 24, m.keys))
	for _, want := range []string{"▐▌", "Inbox clear", "No decisions waiting", "to Stream"} {
		if !strings.Contains(emptyInbox, want) {
			t.Fatalf("expected empty Inbox Sanctuary to contain %q, got:\n%s", want, emptyInbox)
		}
	}
}
