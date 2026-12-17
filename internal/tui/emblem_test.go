package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/config"
	"strings"
	"testing"
	"time"
)

func TestSovereignAndCompactBasilicaExactGeometryAndZeroBackgroundANSI(t *testing.T) {
	for _, light := range []bool{false, true} {
		for _, amber := range []bool{false, true} {
			for _, boost := range []bool{false, true} {
				sov := RenderSovereignBasilica(light, 1.3, boost, amber)
				if len(sov) != 14 {
					t.Fatalf("expected 14 lines for Sovereign Basilica, got %d", len(sov))
				}
				for i, ln := range sov {
					if strings.Contains(ln, "\x1b[48;") {
						t.Fatalf("sovereign line %d contains background ANSI code:\n%q", i, ln)
					}
					if w := lipgloss.Width(ln); w != 51 {
						t.Fatalf("sovereign line %d width = %d, want 51 (plain=%q)", i, w, stripOSCAndCSI(ln))
					}
				}

				cmp := RenderCompactBasilica(light, 1.3, boost, amber)
				if len(cmp) != 9 {
					t.Fatalf("expected 9 lines for Compact Basilica, got %d", len(cmp))
				}
				for i, ln := range cmp {
					if strings.Contains(ln, "\x1b[48;") {
						t.Fatalf("compact line %d contains background ANSI code:\n%q", i, ln)
					}
					if w := lipgloss.Width(ln); w != 43 {
						t.Fatalf("compact line %d width = %d, want 43 (plain=%q)", i, w, stripOSCAndCSI(ln))
					}
				}
			}
		}
	}

	// Dark and light palettes produce distinct foreground colors.
	darkA := strings.Join(RenderSovereignBasilica(false, 0.8, false, false), "\n")
	lightA := strings.Join(RenderSovereignBasilica(true, 0.8, false, false), "\n")
	if darkA == lightA {
		t.Fatalf("expected dark and light Sovereign Basilica palettes to differ")
	}

	// Live animation advances smoothly across frames.
	f0 := strings.Join(RenderSovereignBasilica(false, 0.0, false, false), "\n")
	f1 := strings.Join(RenderSovereignBasilica(false, 1.5, false, false), "\n")
	if f0 == f1 {
		t.Fatalf("expected Sovereign Basilica shading to animate across time")
	}

	// Amber Human Gate state shifts sanctuary/plinth/Phi into warm amber while keeping sky shaft cyan.
	idleLines := RenderSovereignBasilica(false, 1.0, false, false)
	amberLines := RenderSovereignBasilica(false, 1.0, false, true)
	if idleLines[1] != amberLines[1] {
		t.Fatalf("expected upper sky shaft (line 1) to remain cool cyan in amber gate mode")
	}
	if idleLines[10] == amberLines[10] {
		t.Fatalf("expected central sanctuary (line 10) to shift to warm amber when inbox waiting > 0")
	}
}

func TestEmptyCanvasEmblemResponsiveFallbacks(t *testing.T) {
	kb := config.DefaultKeyMap()
	for _, th := range []Theme{DefaultTheme(), LightTheme()} {
		// 1. 120x36 -> full 14-line Sovereign Basilica + Φ  P A N T H E O N
		full := RenderEmptyCanvasEmblemWithForge(th, 120, 30, 5, "", false, kb, "", 0)
		if strings.Contains(full, "\x1b[48;") {
			t.Fatalf("120x30 empty canvas must emit zero background ANSI codes")
		}
		plainFull := stripOSCAndCSI(full)
		if !strings.Contains(plainFull, "Φ  P A N T H E O N") || !strings.Contains(plainFull, "▐▌   ▐▌   ▐▌") {
			t.Fatalf("expected full 6-column Sovereign Basilica at 120x30, got:\n%s", plainFull)
		}
		for i, ln := range strings.Split(full, "\n") {
			if w := lipgloss.Width(ln); w > 120 {
				t.Fatalf("120x30 line %d overflowed width: %d > 120", i, w)
			}
		}

		// 2. 80x18 -> 9-line Compact Monolithic Temple (viewport height < 20)
		compact := RenderEmptyCanvasEmblemWithForge(th, 80, 16, 5, "", false, kb, "", 0)
		if strings.Contains(compact, "\x1b[48;") {
			t.Fatalf("80x16 compact canvas must emit zero background ANSI codes")
		}
		plainCompact := stripOSCAndCSI(compact)
		if !strings.Contains(plainCompact, "Φ  P A N T H E O N") || !strings.Contains(plainCompact, "▐▌  ▐▌  ▐▌") {
			t.Fatalf("expected 9-line Compact Basilica at 80x16, got:\n%s", plainCompact)
		}
		if strings.Contains(plainCompact, "▐▌   ▐▌   ▐▌") {
			t.Fatalf("expected compact fallback (not full Sovereign Basilica) at height 16")
		}

		// 3. 50x12 -> minimal Φ  P A N T H E O N wordmark with zero overflow
		tiny := RenderEmptyCanvasEmblemWithForge(th, 50, 10, 5, "", false, kb, "", 0)
		plainTiny := stripOSCAndCSI(tiny)
		if !strings.Contains(plainTiny, "Φ  P A N T H E O N") {
			t.Fatalf("expected minimal wordmark at 50x10, got:\n%s", plainTiny)
		}
		if strings.Contains(plainTiny, "▐▌") {
			t.Fatalf("tiny 50x10 fallback must omit temple art to prevent clipping, got:\n%s", plainTiny)
		}
		for i, ln := range strings.Split(tiny, "\n") {
			if w := lipgloss.Width(ln); w > 50 {
				t.Fatalf("50x10 line %d overflowed width: %d > 50", i, w)
			}
		}
	}
}

func TestHeaderPhiBrandMarkAndEmptyCanvasTickHygiene(t *testing.T) {
	m := testModel(t, 120, 36)

	header, zones := m.headerLayout(120)
	plainTop := stripOSCAndCSI(header)
	if !strings.Contains(plainTop, BrandGlyph) {
		t.Fatalf("expected the brand glyph in the header, got %q", plainTop)
	}
	if strings.Contains(plainTop, "◎") {
		t.Fatalf("legacy ◎ glyph must be replaced by Φ in the header, got %q", plainTop)
	}
	if !strings.Contains(plainTop, "Stream") || strings.Contains(plainTop, "Forge") {
		t.Fatalf("expected the header to name only the Stream, got %q", plainTop)
	}
	if strings.Contains(plainTop, "⇧Tab") {
		t.Fatalf("the header must not render the ⇧Tab hint, got %q", plainTop)
	}
	var tabZones int
	for _, z := range zones {
		if strings.HasPrefix(z.ID, "tab:") {
			tabZones++
		}
	}
	if tabZones != 1 {
		t.Fatalf("expected exactly 1 tab hitzone in the header, got %d", tabZones)
	}
	// With the change history open, a click on the title closes it back to the Stream.
	m.activeTab = TabChanges
	_, zones = m.headerLayout(120)
	for _, z := range zones {
		if z.ID == "tab:stream" {
			updated, _ := m.Update(tea.MouseMsg{X: z.X1 + 1, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
			m = updated.(Model)
			if m.activeTab != TabStream {
				t.Fatalf("clicking tab:stream zone %+v did not close the change history", z)
			}
			break
		}
	}

	// Switch back to empty Stream -> tickMsg continues animating the empty canvas.
	m.activeTab = TabStream
	m.items = nil
	m.refreshViewportContent()
	_, cmd := m.Update(tickMsg{gen: m.tickGen, at: time.Now()})
	if cmd == nil {
		t.Fatalf("expected tickMsg to continue animating while empty Stream canvas is visible")
	}

	// Once conversation has messages and is idle -> tickMsg MUST return nil (0% idle CPU).
	m.items = []ChatItem{{Role: "user", Text: "Hello"}, {Role: "assistant", Text: "Hi"}}
	m.refreshViewportContent()
	_, idleCmd := m.Update(tickMsg{gen: m.tickGen, at: time.Now()})
	if idleCmd != nil {
		t.Fatalf("expected tickMsg to stop ticking (return nil) on non-empty idle chat")
	}
}
