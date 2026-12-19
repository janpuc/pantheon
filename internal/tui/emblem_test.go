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

func TestEmptyCanvasIsAQuietTopLeftBlock(t *testing.T) {
	kb := config.DefaultKeyMap()
	for _, th := range []Theme{DefaultTheme(), LightTheme()} {
		for _, size := range [][2]int{{120, 30}, {80, 16}, {50, 10}} {
			w, h := size[0], size[1]
			out := RenderEmptyCanvasEmblemWithForge(th, w, h, 5, "demo", false, kb, "", 0)
			if strings.Contains(out, "\x1b[48;") {
				t.Fatalf("%dx%d empty canvas must emit zero background ANSI codes", w, h)
			}
			lines := strings.Split(out, "\n")
			if len(lines) > h {
				t.Fatalf("%dx%d canvas has %d lines", w, h, len(lines))
			}
			plain := stripOSCAndCSI(out)
			if strings.Contains(plain, "▐▌") || strings.Contains(plain, "P A N T H E O N") {
				t.Fatalf("%dx%d canvas still draws the emblem:\n%s", w, h, plain)
			}
			first := stripOSCAndCSI(lines[1])
			if strings.TrimRight(first, " ") != " Φ pantheon" {
				t.Fatalf("%dx%d brand line must open the canvas at the top left, got %q", w, h, first)
			}
			if !strings.Contains(stripOSCAndCSI(lines[2]), "/ commands") || !strings.Contains(stripOSCAndCSI(lines[2]), "keys") {
				t.Fatalf("%dx%d hint line lost commands or keys: %q", w, h, stripOSCAndCSI(lines[2]))
			}
			for i, ln := range lines {
				if lw := lipgloss.Width(ln); lw > w {
					t.Fatalf("%dx%d line %d overflowed width: %d", w, h, i, lw)
				}
			}
		}
		busy := stripOSCAndCSI(RenderEmptyCanvasEmblemWithForge(th, 80, 16, 5, "", false, kb, "todo app", 0))
		if !strings.Contains(busy, "» Running: todo app") || !strings.Contains(busy, "Φ pantheon") {
			t.Fatalf("running Forge work must show on the empty canvas:\n%s", busy)
		}
		waiting := stripOSCAndCSI(RenderEmptyCanvasEmblemWithForge(th, 80, 16, 5, "", false, kb, "", 2))
		if !strings.Contains(waiting, "2 changes wait in Forge") {
			t.Fatalf("waiting Forge changes must show on the empty canvas:\n%s", waiting)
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
