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
type HapticsConfig struct {
	Enabled          *bool  `json:"enabled,omitempty"`
	Hover            string `json:"hover,omitempty"`
	Click            string `json:"click,omitempty"`
	ScrollWheel      string `json:"scroll_wheel,omitempty"`
	ScrollBoundary   string `json:"scroll_boundary,omitempty"`
	ScrollEdge       string `json:"scroll_edge,omitempty"`
	TabAccept        string `json:"tab_accept,omitempty"`
	ModeSwitch       string `json:"mode_switch,omitempty"`
	Alert            string `json:"alert,omitempty"`
	ScrollEverySteps *int   `json:"scroll_every_steps,omitempty"`
	HoverCooldownMs  *int   `json:"hover_cooldown_ms,omitempty"`
	ScrollCooldownMs *int   `json:"scroll_cooldown_ms,omitempty"`
	EdgeCooldownMs   *int   `json:"edge_cooldown_ms,omitempty"`
}

func intPtr(v int) *int    { return &v }
func boolPtr(v bool) *bool { return &v }

type hapticPatternField struct {
	key, def, trueDef string
	ptr               func(*HapticsConfig) *string
}

type hapticIntField struct {
	key         string
	def, lo, hi int
	ptr         func(*HapticsConfig) **int
}

var hapticPatternFields = []hapticPatternField{
	{"hover", "light", "light", func(h *HapticsConfig) *string { return &h.Hover }},
	{"click", "medium", "medium", func(h *HapticsConfig) *string { return &h.Click }},
	{"scroll_wheel", "off", "off", func(h *HapticsConfig) *string { return &h.ScrollWheel }},
	{"scroll_boundary", "light", "light", func(h *HapticsConfig) *string { return &h.ScrollBoundary }},
	{"scroll_edge", "strong", "strong", func(h *HapticsConfig) *string { return &h.ScrollEdge }},
	{"tab_accept", "off", "light", func(h *HapticsConfig) *string { return &h.TabAccept }},
	{"mode_switch", "off", "light", func(h *HapticsConfig) *string { return &h.ModeSwitch }},
	{"alert", "medium", "medium", func(h *HapticsConfig) *string { return &h.Alert }},
}

var hapticIntFields = []hapticIntField{
	{"scroll_every_steps", 6, 1, 50, func(h *HapticsConfig) **int { return &h.ScrollEverySteps }},
	{"hover_cooldown_ms", 80, 0, 2000, func(h *HapticsConfig) **int { return &h.HoverCooldownMs }},
	{"scroll_cooldown_ms", 90, 0, 2000, func(h *HapticsConfig) **int { return &h.ScrollCooldownMs }},
	{"edge_cooldown_ms", 160, 0, 5000, func(h *HapticsConfig) **int { return &h.EdgeCooldownMs }},
}

// DefaultHapticsConfig returns the calibrated out-of-the-box [haptics] defaults.
func DefaultHapticsConfig() HapticsConfig {
	out := HapticsConfig{Enabled: boolPtr(true)}
	for _, f := range hapticPatternFields {
		*f.ptr(&out) = f.def
	}
	for _, f := range hapticIntFields {
		*f.ptr(&out) = intPtr(f.def)
	}
	return out
}

// Merge returns a complete HapticsConfig with calibrated defaults filled in for any unset fields.
func (h HapticsConfig) Merge() HapticsConfig {
	out := DefaultHapticsConfig()
	if h.Enabled != nil {
		out.Enabled = boolPtr(*h.Enabled)
	}
	for _, f := range hapticPatternFields {
		if p, ok := ParseHapticPattern(*f.ptr(&h), f.trueDef); ok {
			*f.ptr(&out) = p
		}
	}
	for _, f := range hapticIntFields {
		if src := *f.ptr(&h); src != nil {
			*f.ptr(&out) = intPtr(min(max(*src, f.lo), f.hi))
		}
	}
	return out
}

// IsEnabled reports whether haptics are globally enabled (defaults to true).
func (h HapticsConfig) IsEnabled() bool { return boolOrDefault(h.Enabled, true) }

// EffectiveScrollEverySteps returns the calibrated scroll step cadence (>= 1, default 6).
func (h HapticsConfig) EffectiveScrollEverySteps() int { return *h.Merge().ScrollEverySteps }

// EffectiveHoverCooldownMs returns the hover haptic cooldown in milliseconds (default 80).
func (h HapticsConfig) EffectiveHoverCooldownMs() int { return *h.Merge().HoverCooldownMs }

// EffectiveScrollCooldownMs returns the scroll haptic cooldown in milliseconds (default 90).
func (h HapticsConfig) EffectiveScrollCooldownMs() int { return *h.Merge().ScrollCooldownMs }

// EffectiveEdgeCooldownMs returns the scroll-edge haptic cooldown in milliseconds (default 160).
func (h HapticsConfig) EffectiveEdgeCooldownMs() int { return *h.Merge().EdgeCooldownMs }

// ParseHapticPattern normalizes pattern strings ("off", "light", "medium", "strong") and
// backward-compatible booleans ("true" -> trueDefault, "false" -> "off").
func ParseHapticPattern(raw, trueDefault string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", false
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

// HapticPatternCode maps a pattern name to its native NSHapticFeedbackManager integer code.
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
	keys := make([]string, 0, 1+len(hapticPatternFields)+len(hapticIntFields))
	keys = append(keys, "enabled")
	for _, f := range hapticPatternFields {
		keys = append(keys, f.key)
	}
	for _, f := range hapticIntFields {
		keys = append(keys, f.key)
	}
	return keys
}

// SetField updates a single [haptics] key cleanly with validation.
func (h *HapticsConfig) SetField(key, value string) error {
	k, v := strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
	if k == "enabled" {
		bv, ok := parseConfigBool(v)
		if !ok {
			return fmt.Errorf("haptics.enabled must be true or false")
		}
		h.Enabled = boolPtr(bv)
		return nil
	}
	for _, f := range hapticPatternFields {
		if f.key == k {
			p, ok := ParseHapticPattern(v, f.trueDef)
			if !ok {
				return fmt.Errorf("haptics.%s must be off, light, medium, or strong", k)
			}
			*f.ptr(h) = p
			return nil
		}
	}
	for _, f := range hapticIntFields {
		if f.key == k {
			n, err := strconv.Atoi(v)
			if err != nil || n < f.lo || n > f.hi {
				return fmt.Errorf("haptics.%s must be an integer between %d and %d", k, f.lo, f.hi)
			}
			*f.ptr(h) = intPtr(n)
			return nil
		}
	}
	return fmt.Errorf("unknown haptics setting %q (valid: %s)", key, strings.Join(ValidHapticsKeys(), ", "))
}
