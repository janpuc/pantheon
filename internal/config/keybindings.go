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

// DefaultKeyMap returns the canonical Pantheon TUI keybindings.
func DefaultKeyMap() KeyMap {
	return KeyMap{
		Palette:      "ctrl+k",
		Shortcuts:    "ctrl+/",
		Usage:        "ctrl+u",
		ToggleOut:    "ctrl+o",
		ForkMode:     "alt+f",
		ViewStream:   "alt+1",
		ViewInbox:    "alt+2",
		ViewProjects: "alt+3",
		NextTab:      "ctrl+tab",
		PrevTab:      "ctrl+shift+tab",
		Approve:      "a",
		Iterate:      "i",
		Park:         "p",
		Audit:        "u",
		CancelRun:    "c",
		ScrollTop:    "home",
		ScrollBottom: "end",
		Undo:         "alt+z",
		Retry:        "alt+r",
		CopyReply:    "alt+y",
	}
}

// DefaultKeyBindings returns the default KeyMap.
func DefaultKeyBindings() KeyBindings {
	return DefaultKeyMap()
}

// Merge fills any empty binding fields from DefaultKeyMap.
func (k KeyMap) Merge() KeyMap {
	def := DefaultKeyMap()
	if strings.TrimSpace(k.Palette) == "" {
		k.Palette = def.Palette
	}
	if strings.TrimSpace(k.Shortcuts) == "" {
		k.Shortcuts = def.Shortcuts
	}
	if strings.TrimSpace(k.Usage) == "" {
		k.Usage = def.Usage
	}
	if strings.TrimSpace(k.ToggleOut) == "" {
		k.ToggleOut = def.ToggleOut
	}
	if strings.TrimSpace(k.ForkMode) == "" {
		k.ForkMode = def.ForkMode
	}
	if strings.TrimSpace(k.ViewStream) == "" {
		k.ViewStream = def.ViewStream
	}
	if strings.TrimSpace(k.ViewInbox) == "" {
		k.ViewInbox = def.ViewInbox
	}
	if strings.TrimSpace(k.ViewProjects) == "" {
		k.ViewProjects = def.ViewProjects
	}
	if strings.TrimSpace(k.NextTab) == "" {
		k.NextTab = def.NextTab
	}
	if strings.TrimSpace(k.PrevTab) == "" {
		k.PrevTab = def.PrevTab
	}
	if strings.TrimSpace(k.Approve) == "" {
		k.Approve = def.Approve
	}
	if strings.TrimSpace(k.Iterate) == "" {
		k.Iterate = def.Iterate
	}
	if strings.TrimSpace(k.Park) == "" {
		k.Park = def.Park
	}
	if strings.TrimSpace(k.Audit) == "" {
		k.Audit = def.Audit
	}
	if strings.TrimSpace(k.CancelRun) == "" {
		k.CancelRun = def.CancelRun
	}
	if strings.TrimSpace(k.ScrollTop) == "" {
		k.ScrollTop = def.ScrollTop
	}
	if strings.TrimSpace(k.ScrollBottom) == "" {
		k.ScrollBottom = def.ScrollBottom
	}
	if strings.TrimSpace(k.Undo) == "" {
		k.Undo = def.Undo
	}
	if strings.TrimSpace(k.Retry) == "" {
		k.Retry = def.Retry
	}
	if strings.TrimSpace(k.CopyReply) == "" {
		k.CopyReply = def.CopyReply
	}
	return k
}

// NormalizeKey canonicalizes user keybinding notation for Bubble Tea KeyMsg matching.
func NormalizeKey(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "ctrl+_", "\x1f":
		return "ctrl+/"
	case "ω", "Ω":
		return "alt+z"
	case "®":
		return "alt+r"
	case "¥":
		return "alt+y"
	}
	return s
}

// MatchesKey reports whether a Bubble Tea KeyMsg string matches a configured binding.
func MatchesKey(pressed, binding string) bool {
	p := NormalizeKey(pressed)
	b := NormalizeKey(binding)
	if p == "" || b == "" {
		return false
	}
	return p == b
}

// FormatKeyDisplay renders a keybinding string cleanly for UI hints (e.g. "f1" -> "F1", "ctrl+k" -> "Ctrl+K").
func FormatKeyDisplay(raw string) string {
	k := strings.ToLower(strings.TrimSpace(raw))
	switch k {
	case "":
		return "-"
	case "ctrl+_", "ctrl+/":
		return "Ctrl+/"
	case "ctrl+tab":
		return "Ctrl+Tab"
	case "ctrl+shift+tab":
		return "Ctrl+Shift+Tab"
	case "shift+tab":
		return "Shift+Tab"
	case "tab":
		return "Tab"
	case "home":
		return "Home"
	case "end":
		return "End"
	case "pgup":
		return "PgUp"
	case "pgdown":
		return "PgDn"
	case "esc":
		return "Esc"
	case "enter":
		return "Enter"
	}
	if strings.HasPrefix(k, "f") && len(k) >= 2 && k[1] >= '1' && k[1] <= '9' {
		return strings.ToUpper(k)
	}
	if strings.Contains(k, "+") {
		parts := strings.Split(k, "+")
		for i, p := range parts {
			switch p {
			case "ctrl":
				parts[i] = "Ctrl"
			case "alt":
				parts[i] = "Alt"
			case "shift":
				parts[i] = "Shift"
			case "tab":
				parts[i] = "Tab"
			case "enter":
				parts[i] = "Enter"
			default:
				if len(p) == 1 {
					parts[i] = strings.ToUpper(p)
				}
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
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "palette":
		k.Palette = val
	case "help", "shortcuts":
		k.Shortcuts = val
	case "usage":
		k.Usage = val
	case "toggle_tools":
		k.ToggleOut = val
	case "fork_mode":
		k.ForkMode = val
	case "view_stream":
		k.ViewStream = val
	case "view_inbox":
		k.ViewInbox = val
	case "view_projects":
		k.ViewProjects = val
	case "next_tab":
		k.NextTab = val
	case "prev_tab":
		k.PrevTab = val
	case "approve":
		k.Approve = val
	case "iterate":
		k.Iterate = val
	case "park":
		k.Park = val
	case "audit":
		k.Audit = val
	case "cancel_run":
		k.CancelRun = val
	case "scroll_top":
		k.ScrollTop = val
	case "scroll_bottom":
		k.ScrollBottom = val
	case "undo":
		k.Undo = val
	case "retry":
		k.Retry = val
	case "copy_reply", "copy":
		k.CopyReply = val
	default:
		return fmt.Errorf("unknown keybinding action %q (valid: %s)", action, strings.Join(ValidKeyActions(), ", "))
	}
	return nil
}

// Get returns the configured binding for a named action.
func (k KeyMap) Get(action string) (string, bool) {
	m := k.Merge()
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "palette":
		return m.Palette, true
	case "help", "shortcuts":
		return m.Shortcuts, true
	case "usage":
		return m.Usage, true
	case "toggle_tools":
		return m.ToggleOut, true
	case "fork_mode":
		return m.ForkMode, true
	case "view_stream":
		return m.ViewStream, true
	case "view_inbox":
		return m.ViewInbox, true
	case "view_projects":
		return m.ViewProjects, true
	case "next_tab":
		return m.NextTab, true
	case "prev_tab":
		return m.PrevTab, true
	case "approve":
		return m.Approve, true
	case "iterate":
		return m.Iterate, true
	case "park":
		return m.Park, true
	case "audit":
		return m.Audit, true
	case "cancel_run":
		return m.CancelRun, true
	case "scroll_top":
		return m.ScrollTop, true
	case "scroll_bottom":
		return m.ScrollBottom, true
	case "undo":
		return m.Undo, true
	case "retry":
		return m.Retry, true
	case "copy_reply", "copy":
		return m.CopyReply, true
	default:
		return "", false
	}
}

// IsCustomized reports whether the given action differs from DefaultKeyMap.
func (k KeyMap) IsCustomized(action string) bool {
	cur, ok := k.Get(action)
	if !ok {
		return false
	}
	def, _ := DefaultKeyMap().Get(action)
	return NormalizeKey(cur) != NormalizeKey(def)
}

// ValidKeyActions lists all supported [keybindings] action names in display order.
func ValidKeyActions() []string {
	return []string{
		"palette", "help", "usage", "toggle_tools", "fork_mode",
		"view_stream", "view_inbox", "view_projects", "next_tab", "prev_tab",
		"scroll_top", "scroll_bottom", "undo", "retry", "copy_reply",
		"approve", "iterate", "park", "audit",
		"cancel_run",
	}
}

// AllActions returns the full categorized list of configurable keybindings with live and default values.
func (k KeyMap) AllActions() []KeyBindingSpec {
	m := k.Merge()
	def := DefaultKeyMap()
	add := func(cat, action, label, cur, d string) KeyBindingSpec {
		return KeyBindingSpec{
			Category:   cat,
			Action:     action,
			Label:      label,
			Key:        cur,
			DefaultKey: d,
			Customized: NormalizeKey(cur) != NormalizeKey(d),
		}
	}
	return []KeyBindingSpec{
		add("Global", "palette", "Open Command & Model Picker", m.Palette, def.Palette),
		add("Global", "help", "Toggle Keyboard Shortcuts overlay", m.Shortcuts, def.Shortcuts),
		add("Global", "usage", "Open live Quota & Usage overlay", m.Usage, def.Usage),
		add("Global", "toggle_tools", "Expand or collapse Code Mode tool blocks", m.ToggleOut, def.ToggleOut),
		add("Global", "fork_mode", "Open Ephemeral Side-Peek (?)", m.ForkMode, def.ForkMode),

		add("Navigation", "view_stream", "Switch to Stream view", m.ViewStream, def.ViewStream),
		add("Navigation", "view_inbox", "Switch to Inbox triage view", m.ViewInbox, def.ViewInbox),
		add("Navigation", "view_projects", "Switch to Projects & Brain view", m.ViewProjects, def.ViewProjects),
		add("Navigation", "next_tab", "Cycle to next top-level view", m.NextTab, def.NextTab),
		add("Navigation", "prev_tab", "Cycle to previous top-level view", m.PrevTab, def.PrevTab),

		add("Stream", "scroll_top", "Scroll Stream to top", m.ScrollTop, def.ScrollTop),
		add("Stream", "scroll_bottom", "Jump Stream to bottom", m.ScrollBottom, def.ScrollBottom),
		add("Stream", "undo", "Undo last turn into composer", m.Undo, def.Undo),
		add("Stream", "retry", "Undo and retry last turn", m.Retry, def.Retry),
		add("Stream", "copy_reply", "Copy latest reply to clipboard (OSC 52)", m.CopyReply, def.CopyReply),

		add("Inbox", "approve", "Approve selected Inbox card", m.Approve, def.Approve),
		add("Inbox", "iterate", "Request iteration on Inbox card", m.Iterate, def.Iterate),
		add("Inbox", "park", "Park selected Inbox card", m.Park, def.Park),
		add("Inbox", "audit", "Run opt-in cross-family blocker audit", m.Audit, def.Audit),

		add("Projects", "cancel_run", "Cancel active worker run", m.CancelRun, def.CancelRun),
	}
}
