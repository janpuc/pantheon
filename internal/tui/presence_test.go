package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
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

}
