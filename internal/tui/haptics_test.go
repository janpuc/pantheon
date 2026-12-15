package tui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/config"
)

func TestHapticsEngineCadenceCooldownsAndHoverDedupe(t *testing.T) {
	now := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	var fired []int

	eng := NewHapticsEngine(config.DefaultHapticsConfig())
	eng.nowFn = func() time.Time { return now }
	eng.performFn = func(pattern int) bool {
		fired = append(fired, pattern)
		return true
	}

	// 1. Hover deduplicates same target and enforces hover_cooldown_ms (45ms default).
	if !eng.TriggerHover("tab:stream") {
		t.Fatalf("expected initial hover on tab:stream to fire")
	}
	if eng.TriggerHover("tab:stream") {
		t.Fatalf("expected repeated hover on same target to be suppressed")
	}
	now = now.Add(20 * time.Millisecond)
	if eng.TriggerHover("tab:inbox") {
		t.Fatalf("expected hover within 45ms cooldown to be suppressed")
	}
	now = now.Add(30 * time.Millisecond)
	if !eng.TriggerHover("tab:projects") {
		t.Fatalf("expected hover after 45ms cooldown on new target to fire")
	}
	if len(fired) != 2 || fired[0] != config.HapticPatternLight || fired[1] != config.HapticPatternLight {
		t.Fatalf("expected 2 light hover pulses, got %v", fired)
	}

	// 2. Scroll wheel cadence: default scroll_every_steps = 3, scroll_cooldown_ms = 55ms.
	fired = nil
	now = now.Add(100 * time.Millisecond)
	if eng.TriggerScrollWheel(1, false, false) {
		t.Fatalf("step 1 of 3 should not fire")
	}
	now = now.Add(60 * time.Millisecond)
	if eng.TriggerScrollWheel(1, false, false) {
		t.Fatalf("step 2 of 3 should not fire")
	}
	now = now.Add(60 * time.Millisecond)
	if !eng.TriggerScrollWheel(1, false, false) {
		t.Fatalf("step 3 of 3 should fire scroll_wheel")
	}
	// Immediate next 3 steps within 55ms cooldown must be gated.
	now = now.Add(10 * time.Millisecond)
	eng.TriggerScrollWheel(1, false, false)
	eng.TriggerScrollWheel(1, false, false)
	if eng.TriggerScrollWheel(1, false, false) {
		t.Fatalf("scroll_wheel inside 55ms cooldown should be suppressed")
	}
	if len(fired) != 1 || fired[0] != config.HapticPatternLight {
		t.Fatalf("expected 1 light scroll_wheel pulse, got %v", fired)
	}

	// 3. Scroll boundary vs scroll edge + edge_cooldown_ms (160ms default).
	fired = nil
	now = now.Add(100 * time.Millisecond)
	if !eng.TriggerScrollWheel(1, false, true) {
		t.Fatalf("crossing boundary should fire scroll_boundary")
	}
	if !eng.TriggerScrollWheel(1, true, false) {
		t.Fatalf("hitting edge should fire scroll_edge")
	}
	now = now.Add(100 * time.Millisecond)
	if eng.TriggerScrollWheel(1, true, false) {
		t.Fatalf("scroll_edge within 160ms cooldown should be suppressed")
	}
	now = now.Add(70 * time.Millisecond)
	if !eng.TriggerScrollWheel(1, true, false) {
		t.Fatalf("scroll_edge after 160ms cooldown should fire")
	}
	if len(fired) != 3 || fired[0] != config.HapticPatternLight || fired[1] != config.HapticPatternMedium || fired[2] != config.HapticPatternMedium {
		t.Fatalf("unexpected boundary/edge pulse sequence: %v", fired)
	}

	// 4. tab_accept and mode_switch default to "off".
	fired = nil
	if eng.TriggerTabAccept() || eng.TriggerModeSwitch() {
		t.Fatalf("expected tab_accept and mode_switch to default to off")
	}
	if !eng.TriggerClick() || !eng.TriggerAlert() {
		t.Fatalf("expected click and alert to fire by default")
	}
	if len(fired) != 2 || fired[0] != config.HapticPatternMedium || fired[1] != config.HapticPatternMedium {
		t.Fatalf("expected medium pulses for click and alert, got %v", fired)
	}
}

func TestHapticsSlashCommandLiveTuningAndPersistence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	m := NewModel(nil, "")
	m.configPath = cfgPath

	var previewed []int
	m.haptics.performFn = func(pattern int) bool {
		previewed = append(previewed, pattern)
		return true
	}

	// Inspect current values.
	updated, _ := m.handleHapticsCommand("")
	m = updated.(Model)
	if len(m.items) == 0 || !strings.Contains(m.items[len(m.items)-1].Text, "scroll_every_steps=3") {
		t.Fatalf("expected /haptics status output, got %+v", m.items)
	}

	// Tune individual keys live and verify persistence.
	for _, arg := range []string{
		"scroll_wheel off",
		"scroll_edge strong",
		"scroll_every_steps 2",
	} {
		updated, _ = m.handleHapticsCommand(arg)
		m = updated.(Model)
	}
	hp := m.haptics.Config()
	if hp.ScrollWheel != "off" || hp.ScrollEdge != "strong" || hp.EffectiveScrollEverySteps() != 2 {
		t.Fatalf("unexpected live haptics config after /haptics commands: %+v", hp)
	}
	if len(previewed) == 0 || previewed[len(previewed)-1] != config.HapticPatternStrong {
		t.Fatalf("expected strong preview pulse when setting scroll_edge strong, got %v", previewed)
	}

	reloaded := config.LoadFromDir(dir)
	if reloaded.Haptics.ScrollWheel != "off" || reloaded.Haptics.ScrollEdge != "strong" || reloaded.Haptics.EffectiveScrollEverySteps() != 2 {
		t.Fatalf("expected /haptics edits persisted to config.toml, got %+v", reloaded.Haptics)
	}

	// Toggle off, then reset back to calibrated defaults.
	updated, _ = m.handleHapticsCommand("off")
	m = updated.(Model)
	if m.haptics.Config().IsEnabled() {
		t.Fatalf("expected /haptics off to disable haptics")
	}

	updated, _ = m.handleHapticsCommand("reset")
	m = updated.(Model)
	resetCfg := m.haptics.Config()
	if !resetCfg.IsEnabled() || resetCfg.ScrollWheel != "light" || resetCfg.ScrollEdge != "medium" || resetCfg.EffectiveScrollEverySteps() != 3 {
		t.Fatalf("expected /haptics reset to restore calibrated defaults, got %+v", resetCfg)
	}
}
