package config

import (
	"fmt"
	"strconv"
	"strings"
)

// Haptic pattern code constants matching NSHapticFeedbackManager.FeedbackPattern.
const (
	HapticPatternOff    = -1
	HapticPatternLight  = 0 // .alignment
	HapticPatternMedium = 1 // .levelChange
	HapticPatternStrong = 2 // .generic
)

// HapticsConfig controls native macOS Force Touch haptics in ~/.config/pantheon/config.toml under [haptics].
// Every event trigger and cadence/cooldown threshold has calibrated defaults when omitted.
type HapticsConfig struct {
	Enabled *bool `json:"enabled,omitempty"`

	// Per-event physical pattern: "off" | "light" (.alignment) | "medium" (.levelChange) | "strong" (.generic)
	Hover          string `json:"hover,omitempty"`
	Click          string `json:"click,omitempty"`
	ScrollWheel    string `json:"scroll_wheel,omitempty"`
	ScrollBoundary string `json:"scroll_boundary,omitempty"`
	ScrollEdge     string `json:"scroll_edge,omitempty"`
	TabAccept      string `json:"tab_accept,omitempty"`
	ModeSwitch     string `json:"mode_switch,omitempty"`
	Alert          string `json:"alert,omitempty"`

	// Cadence and cooldown tuning
	ScrollEverySteps *int `json:"scroll_every_steps,omitempty"`
	HoverCooldownMs  *int `json:"hover_cooldown_ms,omitempty"`
	ScrollCooldownMs *int `json:"scroll_cooldown_ms,omitempty"`
	EdgeCooldownMs   *int `json:"edge_cooldown_ms,omitempty"`
}

func intPtr(v int) *int    { return &v }
func boolPtr(v bool) *bool { return &v }

// DefaultHapticsConfig returns the calibrated out-of-the-box [haptics] defaults.
func DefaultHapticsConfig() HapticsConfig {
	return HapticsConfig{
		Enabled:          boolPtr(true),
		Hover:            "light",
		Click:            "medium",
		ScrollWheel:      "light",
		ScrollBoundary:   "light",
		ScrollEdge:       "medium",
		TabAccept:        "off",
		ModeSwitch:       "off",
		Alert:            "medium",
		ScrollEverySteps: intPtr(3),
		HoverCooldownMs:  intPtr(45),
		ScrollCooldownMs: intPtr(55),
		EdgeCooldownMs:   intPtr(160),
	}
}

// Merge returns a complete HapticsConfig with calibrated defaults filled in for any unset fields.
func (h HapticsConfig) Merge() HapticsConfig {
	def := DefaultHapticsConfig()
	out := def
	if h.Enabled != nil {
		out.Enabled = boolPtr(*h.Enabled)
	}
	if p, ok := ParseHapticPattern(h.Hover, def.Hover); ok {
		out.Hover = p
	}
	if p, ok := ParseHapticPattern(h.Click, def.Click); ok {
		out.Click = p
	}
	if p, ok := ParseHapticPattern(h.ScrollWheel, def.ScrollWheel); ok {
		out.ScrollWheel = p
	}
	if p, ok := ParseHapticPattern(h.ScrollBoundary, def.ScrollBoundary); ok {
		out.ScrollBoundary = p
	}
	if p, ok := ParseHapticPattern(h.ScrollEdge, def.ScrollEdge); ok {
		out.ScrollEdge = p
	}
	if p, ok := ParseHapticPattern(h.TabAccept, "light"); ok {
		out.TabAccept = p
	}
	if p, ok := ParseHapticPattern(h.ModeSwitch, "light"); ok {
		out.ModeSwitch = p
	}
	if p, ok := ParseHapticPattern(h.Alert, def.Alert); ok {
		out.Alert = p
	}
	if h.ScrollEverySteps != nil {
		out.ScrollEverySteps = intPtr(clampInt(*h.ScrollEverySteps, 1, 50))
	}
	if h.HoverCooldownMs != nil {
		out.HoverCooldownMs = intPtr(clampInt(*h.HoverCooldownMs, 0, 2000))
	}
	if h.ScrollCooldownMs != nil {
		out.ScrollCooldownMs = intPtr(clampInt(*h.ScrollCooldownMs, 0, 2000))
	}
	if h.EdgeCooldownMs != nil {
		out.EdgeCooldownMs = intPtr(clampInt(*h.EdgeCooldownMs, 0, 5000))
	}
	return out
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// IsEnabled reports whether haptics are globally enabled (defaults to true).
func (h HapticsConfig) IsEnabled() bool {
	if h.Enabled == nil {
		return true
	}
	return *h.Enabled
}

// EffectiveScrollEverySteps returns the calibrated scroll step cadence (>= 1, default 3).
func (h HapticsConfig) EffectiveScrollEverySteps() int {
	return *h.Merge().ScrollEverySteps
}

// EffectiveHoverCooldownMs returns the hover haptic cooldown in milliseconds (default 45).
func (h HapticsConfig) EffectiveHoverCooldownMs() int {
	return *h.Merge().HoverCooldownMs
}

// EffectiveScrollCooldownMs returns the scroll haptic cooldown in milliseconds (default 55).
func (h HapticsConfig) EffectiveScrollCooldownMs() int {
	return *h.Merge().ScrollCooldownMs
}

// EffectiveEdgeCooldownMs returns the scroll-edge haptic cooldown in milliseconds (default 160).
func (h HapticsConfig) EffectiveEdgeCooldownMs() int {
	return *h.Merge().EdgeCooldownMs
}

// ParseHapticPattern normalizes pattern strings ("off", "light", "medium", "strong") and
// backward-compatible booleans ("true" -> trueDefault, "false" -> "off").
func ParseHapticPattern(raw, trueDefault string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", false
	}
	switch s {
	case "off", "false", "0", "no", "none", "disabled":
		return "off", true
	case "light", "alignment":
		return "light", true
	case "medium", "levelchange", "level_change":
		return "medium", true
	case "strong", "generic", "heavy":
		return "strong", true
	case "true", "on", "1", "yes":
		if trueDefault == "" || trueDefault == "off" {
			return "light", true
		}
		return trueDefault, true
	default:
		return "", false
	}
}

// HapticPatternCode maps a pattern name to its native NSHapticFeedbackManager integer code:
// "light" -> 0 (.alignment), "medium" -> 1 (.levelChange), "strong" -> 2 (.generic), "off" -> -1.
func HapticPatternCode(pattern string) int {
	p, ok := ParseHapticPattern(pattern, "light")
	if !ok {
		return HapticPatternOff
	}
	switch p {
	case "light":
		return HapticPatternLight
	case "medium":
		return HapticPatternMedium
	case "strong":
		return HapticPatternStrong
	default:
		return HapticPatternOff
	}
}

// ValidHapticsKeys lists every supported key under [haptics] in canonical display order.
func ValidHapticsKeys() []string {
	return []string{
		"enabled",
		"hover",
		"click",
		"scroll_wheel",
		"scroll_boundary",
		"scroll_edge",
		"tab_accept",
		"mode_switch",
		"alert",
		"scroll_every_steps",
		"hover_cooldown_ms",
		"scroll_cooldown_ms",
		"edge_cooldown_ms",
	}
}

// SetField updates a single [haptics] key cleanly with validation.
func (h *HapticsConfig) SetField(key, value string) error {
	k := strings.ToLower(strings.TrimSpace(key))
	v := strings.TrimSpace(value)
	def := DefaultHapticsConfig()

	switch k {
	case "enabled":
		bv, ok := parseConfigBool(v)
		if !ok {
			return fmt.Errorf("haptics.enabled must be true or false")
		}
		h.Enabled = boolPtr(bv)
		return nil
	case "hover":
		p, ok := ParseHapticPattern(v, def.Hover)
		if !ok {
			return fmt.Errorf("haptics.%s must be off, light, medium, or strong", k)
		}
		h.Hover = p
		return nil
	case "click":
		p, ok := ParseHapticPattern(v, def.Click)
		if !ok {
			return fmt.Errorf("haptics.%s must be off, light, medium, or strong", k)
		}
		h.Click = p
		return nil
	case "scroll_wheel":
		p, ok := ParseHapticPattern(v, def.ScrollWheel)
		if !ok {
			return fmt.Errorf("haptics.%s must be off, light, medium, or strong", k)
		}
		h.ScrollWheel = p
		return nil
	case "scroll_boundary":
		p, ok := ParseHapticPattern(v, def.ScrollBoundary)
		if !ok {
			return fmt.Errorf("haptics.%s must be off, light, medium, or strong", k)
		}
		h.ScrollBoundary = p
		return nil
	case "scroll_edge":
		p, ok := ParseHapticPattern(v, def.ScrollEdge)
		if !ok {
			return fmt.Errorf("haptics.%s must be off, light, medium, or strong", k)
		}
		h.ScrollEdge = p
		return nil
	case "tab_accept":
		p, ok := ParseHapticPattern(v, "light")
		if !ok {
			return fmt.Errorf("haptics.%s must be off, light, medium, or strong", k)
		}
		h.TabAccept = p
		return nil
	case "mode_switch":
		p, ok := ParseHapticPattern(v, "light")
		if !ok {
			return fmt.Errorf("haptics.%s must be off, light, medium, or strong", k)
		}
		h.ModeSwitch = p
		return nil
	case "alert":
		p, ok := ParseHapticPattern(v, def.Alert)
		if !ok {
			return fmt.Errorf("haptics.%s must be off, light, medium, or strong", k)
		}
		h.Alert = p
		return nil
	case "scroll_every_steps":
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 50 {
			return fmt.Errorf("haptics.scroll_every_steps must be an integer between 1 and 50")
		}
		h.ScrollEverySteps = intPtr(n)
		return nil
	case "hover_cooldown_ms":
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 2000 {
			return fmt.Errorf("haptics.hover_cooldown_ms must be an integer between 0 and 2000")
		}
		h.HoverCooldownMs = intPtr(n)
		return nil
	case "scroll_cooldown_ms":
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 2000 {
			return fmt.Errorf("haptics.scroll_cooldown_ms must be an integer between 0 and 2000")
		}
		h.ScrollCooldownMs = intPtr(n)
		return nil
	case "edge_cooldown_ms":
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 5000 {
			return fmt.Errorf("haptics.edge_cooldown_ms must be an integer between 0 and 5000")
		}
		h.EdgeCooldownMs = intPtr(n)
		return nil
	default:
		return fmt.Errorf("unknown haptics setting %q (valid: %s)", key, strings.Join(ValidHapticsKeys(), ", "))
	}
}
