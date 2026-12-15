package config

import (
	"fmt"
	"strings"
)

// KeyMap defines every remappable Pantheon TUI action under [keybindings] in config.toml.
type KeyMap struct {
	Palette      string `json:"palette"`
	Shortcuts    string `json:"help"` // TOML key: help (alias: shortcuts)
	Usage        string `json:"usage"`
	ToggleOut    string `json:"toggle_tools"`
	ForkMode     string `json:"fork_mode"`
	ViewStream   string `json:"view_stream"`
	ViewInbox    string `json:"view_inbox"`
	ViewProjects string `json:"view_projects"`
	NextTab      string `json:"next_tab"`
	PrevTab      string `json:"prev_tab"`
	Approve      string `json:"approve"`
	Iterate      string `json:"iterate"`
	Park         string `json:"park"`
	Audit        string `json:"audit"`
	CancelRun    string `json:"cancel_run"`
	ScrollTop    string `json:"scroll_top"`
	ScrollBottom string `json:"scroll_bottom"`
	Undo         string `json:"undo"`
	Retry        string `json:"retry"`
	CopyReply    string `json:"copy_reply"`
}

// KeyBindings is a backward-compatible alias for KeyMap.
type KeyBindings = KeyMap

// KeyBindingSpec describes one configurable action for the Shortcuts overlay and CLI.
type KeyBindingSpec struct {
	Category   string
	Action     string
	Label      string
	Key        string
	DefaultKey string
	Customized bool
}

type keyFieldDesc struct {
	category   string
	action     string
	alias      string
	label      string
	defaultKey string
	ptr        func(*KeyMap) *string
}

var keyDescriptors = []keyFieldDesc{
	{"Global", "palette", "", "Open Command & Model Picker", "ctrl+k", func(k *KeyMap) *string { return &k.Palette }},
	{"Global", "help", "shortcuts", "Toggle Keyboard Shortcuts overlay", "ctrl+/", func(k *KeyMap) *string { return &k.Shortcuts }},
	{"Global", "usage", "", "Open live Quota & Usage overlay", "ctrl+u", func(k *KeyMap) *string { return &k.Usage }},
	{"Global", "toggle_tools", "", "Expand or collapse tool blocks", "ctrl+o", func(k *KeyMap) *string { return &k.ToggleOut }},
	{"Global", "fork_mode", "", "Quick Ask (?)", "alt+f", func(k *KeyMap) *string { return &k.ForkMode }},
	{"Navigation", "view_stream", "", "Switch to Stream view", "alt+1", func(k *KeyMap) *string { return &k.ViewStream }},
	{"Navigation", "view_inbox", "", "Switch to Inbox triage view", "alt+2", func(k *KeyMap) *string { return &k.ViewInbox }},
	{"Navigation", "view_projects", "", "Switch to Projects & Brain view", "alt+3", func(k *KeyMap) *string { return &k.ViewProjects }},
	{"Navigation", "next_tab", "", "Cycle to next top-level view", "shift+tab", func(k *KeyMap) *string { return &k.NextTab }},
	{"Navigation", "prev_tab", "", "Cycle to previous top-level view", "ctrl+shift+tab", func(k *KeyMap) *string { return &k.PrevTab }},
	{"Stream", "scroll_top", "", "Scroll Stream to top", "home", func(k *KeyMap) *string { return &k.ScrollTop }},
	{"Stream", "scroll_bottom", "", "Jump Stream to bottom", "end", func(k *KeyMap) *string { return &k.ScrollBottom }},
	{"Stream", "undo", "", "Undo last turn into composer", "alt+z", func(k *KeyMap) *string { return &k.Undo }},
	{"Stream", "retry", "", "Undo and retry last turn", "alt+r", func(k *KeyMap) *string { return &k.Retry }},
	{"Stream", "copy_reply", "copy", "Copy latest reply to clipboard (OSC 52)", "alt+y", func(k *KeyMap) *string { return &k.CopyReply }},
	{"Inbox", "approve", "", "Approve selected Inbox card", "a", func(k *KeyMap) *string { return &k.Approve }},
	{"Inbox", "iterate", "", "Request iteration on Inbox card", "i", func(k *KeyMap) *string { return &k.Iterate }},
	{"Inbox", "park", "", "Park selected Inbox card", "p", func(k *KeyMap) *string { return &k.Park }},
	{"Inbox", "audit", "", "Run opt-in cross-family blocker audit", "u", func(k *KeyMap) *string { return &k.Audit }},
	{"Projects", "cancel_run", "", "Cancel active worker run", "c", func(k *KeyMap) *string { return &k.CancelRun }},
}

func findKeyDesc(action string) (keyFieldDesc, bool) {
	a := strings.ToLower(strings.TrimSpace(action))
	for _, d := range keyDescriptors {
		if d.action == a || (d.alias != "" && d.alias == a) {
			return d, true
		}
	}
	return keyFieldDesc{}, false
}

// DefaultKeyMap returns the canonical Pantheon TUI keybindings.
func DefaultKeyMap() KeyMap {
	var k KeyMap
	for _, d := range keyDescriptors {
		*d.ptr(&k) = d.defaultKey
	}
	return k
}

// Merge fills any empty binding fields from DefaultKeyMap.
func (k KeyMap) Merge() KeyMap {
	for _, d := range keyDescriptors {
		p := d.ptr(&k)
		if strings.TrimSpace(*p) == "" {
			*p = d.defaultKey
		}
	}
	return k
}

// NormalizeKey canonicalizes user keybinding notation for Bubble Tea KeyMsg matching.
func NormalizeKey(raw string) string {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "ctrl+_", "\x1f":
		return "ctrl+/"
	case "ω", "Ω":
		return "alt+z"
	case "®":
		return "alt+r"
	case "¥":
		return "alt+y"
	default:
		return s
	}
}

// MatchesKey reports whether a Bubble Tea KeyMsg string matches a configured binding.
func MatchesKey(pressed, binding string) bool {
	p, b := NormalizeKey(pressed), NormalizeKey(binding)
	return p != "" && p == b
}

var keyDisplayNames = map[string]string{
	"": "-", "ctrl+_": "Ctrl+/", "ctrl+/": "Ctrl+/",
	"ctrl+tab": "Ctrl+Tab", "ctrl+shift+tab": "Ctrl+Shift+Tab", "shift+tab": "Shift+Tab",
	"tab": "Tab", "home": "Home", "end": "End", "pgup": "PgUp", "pgdown": "PgDn",
	"esc": "Esc", "enter": "Enter", "ctrl": "Ctrl", "alt": "Alt", "shift": "Shift",
}

// FormatKeyDisplay renders a keybinding string cleanly for UI hints (e.g. "f1" -> "F1", "ctrl+k" -> "Ctrl+K").
func FormatKeyDisplay(raw string) string {
	k := strings.ToLower(strings.TrimSpace(raw))
	if name, ok := keyDisplayNames[k]; ok {
		return name
	}
	if len(k) >= 2 && k[0] == 'f' && k[1] >= '1' && k[1] <= '9' {
		return strings.ToUpper(k)
	}
	if strings.Contains(k, "+") {
		parts := strings.Split(k, "+")
		for i, p := range parts {
			if name, ok := keyDisplayNames[p]; ok {
				parts[i] = name
			} else if len(p) == 1 {
				parts[i] = strings.ToUpper(p)
			}
		}
		return strings.Join(parts, "+")
	}
	return k
}

// Set updates one named action on KeyMap and returns an error if the action is unknown or key is empty.
func (k *KeyMap) Set(action, key string) error {
	val := NormalizeKey(key)
	if val == "" {
		return fmt.Errorf("key cannot be empty")
	}
	d, ok := findKeyDesc(action)
	if !ok {
		return fmt.Errorf("unknown keybinding action %q (valid: %s)", action, strings.Join(ValidKeyActions(), ", "))
	}
	*d.ptr(k) = val
	return nil
}

// Get returns the configured binding for a named action.
func (k KeyMap) Get(action string) (string, bool) {
	d, ok := findKeyDesc(action)
	if !ok {
		return "", false
	}
	m := k.Merge()
	return *d.ptr(&m), true
}

// IsCustomized reports whether the given action differs from DefaultKeyMap.
func (k KeyMap) IsCustomized(action string) bool {
	cur, ok := k.Get(action)
	if !ok {
		return false
	}
	d, _ := findKeyDesc(action)
	return NormalizeKey(cur) != NormalizeKey(d.defaultKey)
}

// ValidKeyActions lists all supported [keybindings] action names in display order.
func ValidKeyActions() []string {
	out := make([]string, len(keyDescriptors))
	for i, d := range keyDescriptors {
		out[i] = d.action
	}
	return out
}

// AllActions returns the full categorized list of configurable keybindings with live and default values.
func (k KeyMap) AllActions() []KeyBindingSpec {
	m := k.Merge()
	out := make([]KeyBindingSpec, len(keyDescriptors))
	for i, d := range keyDescriptors {
		cur := *d.ptr(&m)
		out[i] = KeyBindingSpec{
			Category: d.category, Action: d.action, Label: d.label,
			Key: cur, DefaultKey: d.defaultKey, Customized: NormalizeKey(cur) != NormalizeKey(d.defaultKey),
		}
	}
	return out
}
