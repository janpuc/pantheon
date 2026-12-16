package config

import (
	"fmt"
	"maps"
	"strings"
)

// Key table surfaces. A key keeps one intent per surface.
const (
	SurfaceGlobal     = "global"
	SurfaceStream     = "stream"
	SurfaceTranscript = "transcript"
	SurfacePeek       = "peek"
	SurfaceForge      = "forge"
	SurfaceOverlay    = "overlay"
)

// KeyMap holds the user's [keybindings] overrides in config.toml, keyed by action id.
// Actions without an entry use the default from the key table. A binding may list
// several keys separated by commas, for example "f1,ctrl+/".
type KeyMap map[string]string

// KeyBindings is a backward-compatible alias for KeyMap.
type KeyBindings = KeyMap

// KeyBindingSpec describes one action of the key table for the Shortcuts overlay, hint rows and the CLI.
type KeyBindingSpec struct {
	Surface    string
	Category   string
	Action     string
	Label      string
	Hint       string
	Key        string
	DefaultKey string
	Customized bool
	Fixed      bool
	Guarded    bool
}

type keyFieldDesc struct {
	surface    string
	category   string
	action     string
	alias      string
	hint       string
	label      string
	defaultKey string
	fixed      bool
	guarded    bool
}

// keyDescriptors is the single key table. Handlers dispatch from it, hint rows and the
// Shortcuts overlay render from it, so help can not drift from behaviour.
// Fixed rows are shown but can not be remapped. Guarded rows move main or end work
// and therefore sit on a capital letter with an undo offer instead of a confirm prompt.
var keyDescriptors = []keyFieldDesc{
	{SurfaceGlobal, "Surfaces", "next_tab", "", "switch", "Switch Stream and Forge", "shift+tab", false, false},
	{SurfaceGlobal, "Surfaces", "view_stream", "", "Stream", "Go to Stream", "alt+1", false, false},
	{SurfaceGlobal, "Surfaces", "view_forge", "", "Forge", "Go to Forge", "alt+2", false, false},
	{SurfaceGlobal, "Overlays", "palette", "picker", "Picker", "Open the Picker", "ctrl+p", false, false},
	{SurfaceGlobal, "Overlays", "models", "", "models", "Pick the model for the Mouth", "ctrl+l", false, false},
	{SurfaceGlobal, "Overlays", "usage", "quotas", "Quotas", "Open the Quotas cockpit", "alt+u,ctrl+g", false, false},
	{SurfaceGlobal, "Overlays", "help", "shortcuts", "keys", "Show these keyboard shortcuts", "f1,ctrl+/", false, false},
	{SurfaceGlobal, "Overlays", "side_peek", "fork_mode", "peek", "Ask a quick Side-Peek", "alt+/", false, false},
	{SurfaceGlobal, "Session", "toggle_tools", "", "fold", "Fold or unfold the blocks", "ctrl+o", false, false},
	{SurfaceGlobal, "Session", "close", "", "close", "Close the layer, then stop", "esc", true, false},
	{SurfaceGlobal, "Session", "interrupt", "", "interrupt", "Stop the turn, then the app", "ctrl+c", true, false},
	{SurfaceGlobal, "Session", "quit", "", "quit", "Quit with an empty composer", "ctrl+d", false, false},

	{SurfaceStream, "Composer", "send", "", "send", "Send the message or queue it", "enter", true, false},
	{SurfaceStream, "Composer", "send_now", "", "send now", "Interrupt and send now", "alt+enter,ctrl+enter", false, false},
	{SurfaceStream, "Composer", "newline", "", "new line", "Insert a new line", "shift+enter,ctrl+j", false, false},
	{SurfaceStream, "Composer", "queue_edit", "", "edit queued", "Pull the queued message back", "alt+up,f4", false, false},
	{SurfaceStream, "Composer", "history", "", "history", "Previous and next prompt", "up,down", true, false},
	{SurfaceStream, "Composer", "complete", "", "complete", "Accept the next word", "tab", true, false},
	{SurfaceStream, "Composer", "peek_char", "", "peek", "Side-Peek on an empty draft", "?", true, false},
	{SurfaceStream, "Composer", "shell_char", "", "shell", "Local shell on an empty draft", "!", true, false},
	{SurfaceStream, "Composer", "line_edit", "", "edit", "Readline editing", "ctrl+a,ctrl+e,ctrl+k,ctrl+u,ctrl+w,ctrl+y", true, false},
	{SurfaceStream, "Composer", "word_jump", "", "word", "Jump by word", "alt+b,alt+f,alt+left,alt+right,ctrl+left,ctrl+right", true, false},
	{SurfaceStream, "Transcript", "scroll_page", "", "scroll", "Scroll the transcript", "pgup,pgdown", true, false},
	{SurfaceStream, "Transcript", "scroll_top", "", "top", "Jump to the start", "ctrl+home", false, false},
	{SurfaceStream, "Transcript", "scroll_bottom", "", "latest", "Jump to the latest output", "ctrl+end", false, false},
	{SurfaceStream, "Transcript", "focus_blocks", "", "blocks", "Focus the transcript blocks", "tab,alt+k", false, false},
	{SurfaceStream, "Transcript", "copy_reply", "copy", "copy", "Copy the latest reply", "alt+y,f5", false, false},
	{SurfaceStream, "Transcript", "undo", "", "undo turn", "Undo the last turn", "alt+z,f6", false, false},
	{SurfaceStream, "Transcript", "retry", "", "retry", "Undo and resend the last turn", "alt+r,f7", false, false},

	{SurfaceTranscript, "Blocks", "block_move", "", "move", "Move between blocks", "j,k,up,down", true, false},
	{SurfaceTranscript, "Blocks", "block_copy", "", "copy", "Copy the focused block", "y", false, false},
	{SurfaceTranscript, "Blocks", "block_fold", "", "fold", "Fold the focused block", "enter", false, false},
	{SurfaceTranscript, "Blocks", "block_open", "", "open", "Open the Forge change", "o", false, false},
	{SurfaceTranscript, "Blocks", "block_back", "", "back", "Return to the composer", "esc,tab,i", true, false},

	{SurfacePeek, "Side-Peek", "peek_promote", "", "promote", "Promote into Stream", "alt+p,f2", false, false},
	{SurfacePeek, "Side-Peek", "peek_save", "", "save", "Save to the Brain", "alt+s,f3", false, false},
	{SurfacePeek, "Side-Peek", "peek_discard", "", "discard", "Discard the Side-Peek", "esc", true, false},

	{SurfaceForge, "Navigate", "forge_move", "", "move", "Move in the focused pane", "j,k,up,down", true, false},
	{SurfaceForge, "Navigate", "forge_top", "", "top", "Jump to the top", "g,home", false, false},
	{SurfaceForge, "Navigate", "forge_bottom", "", "bottom", "Jump to the bottom", "G,end", false, false},
	{SurfaceForge, "Navigate", "forge_open", "", "inspect", "Focus the inspector", "enter,l,right", false, false},
	{SurfaceForge, "Navigate", "forge_back", "", "back", "Back to the change graph", "esc,h,left", true, false},
	{SurfaceForge, "Navigate", "forge_page", "", "scroll", "Scroll the inspector", "pgup,pgdown", true, false},
	{SurfaceForge, "Navigate", "forge_toggle_graph", "", "graph", "Show or collapse the graph", "tab", false, false},
	{SurfaceForge, "Navigate", "forge_filter", "", "filter", "Filter the change graph", "/", false, false},
	{SurfaceForge, "Navigate", "forge_show_abandoned", "", "show", "Show or fold the old changes", ".", false, false},
	{SurfaceForge, "View", "forge_tab_diff", "", "Diff", "Show the Diff tab", "1", false, false},
	{SurfaceForge, "View", "forge_tab_steps", "", "Steps", "Show the Steps tab", "2", false, false},
	{SurfaceForge, "View", "forge_tab_xray", "", "X-Ray", "Show the X-Ray tab", "3", false, false},
	{SurfaceForge, "View", "forge_next_section", "", "next", "Next file, step or group", "]", false, false},
	{SurfaceForge, "View", "forge_prev_section", "", "prev", "Previous file or group", "[", false, false},
	{SurfaceForge, "View", "forge_diff_mode", "", "side by side", "Switch the diff mode", "v", false, false},
	{SurfaceForge, "View", "forge_wrap", "", "wrap", "Wrap or clip long diff lines", "w", false, false},
	{SurfaceForge, "View", "forge_expand", "", "thinking", "Unfold the worker thinking", "t", false, false},
	{SurfaceForge, "Change", "forge_compose", "", "ask", "Ask about the change", "i", false, false},
	{SurfaceForge, "Change", "forge_steer", "", "steer", "Steer the change", "s", false, false},
	{SurfaceForge, "Change", "forge_steer_now", "", "steer now", "Steer the change right now", "S", false, false},
	{SurfaceForge, "Change", "forge_approve", "", "Approve", "Approve the decision", "y", false, false},
	{SurfaceForge, "Change", "forge_decline", "", "Decline", "Decline the decision", "n", false, false},
	{SurfaceForge, "Change", "forge_retry", "", "Retry", "Retry the change", "r", false, false},
	{SurfaceForge, "Change", "forge_retry_other", "", "Retry on", "Retry on another model", "R", false, false},
	{SurfaceForge, "Change", "forge_land", "", "Land", "Land the ready change", "L", false, true},
	{SurfaceForge, "Change", "forge_undo", "", "undo", "Undo your last action", "u", false, false},
	{SurfaceForge, "Change", "forge_freeze", "", "freeze", "Freeze the change", "z", false, false},
	{SurfaceForge, "Change", "forge_fork", "", "fork", "Fork a sibling change", "f", false, false},
	{SurfaceForge, "Change", "forge_export", "", "export", "Export the change", "e", false, false},
	{SurfaceForge, "Change", "forge_clone", "", "clone", "Copy the clone command", "c", false, false},
	{SurfaceForge, "Change", "forge_abandon", "", "Abandon", "Abandon the change", "A", false, true},
	{SurfaceForge, "Change", "forge_cancel", "", "Cancel", "Cancel the running change", "X", false, true},
	{SurfaceForge, "Change", "forge_help", "", "keys", "Show the keys for this screen", "?", false, false},

	{SurfaceOverlay, "Overlays", "overlay_close", "", "close", "Close the overlay", "esc", true, false},
	{SurfaceOverlay, "Overlays", "overlay_move", "", "move", "Move or scroll", "up,down,pgup,pgdown", true, false},
	{SurfaceOverlay, "Overlays", "overlay_tab", "", "tab", "Next tab or scope", "tab", true, false},
	{SurfaceOverlay, "Overlays", "overlay_select", "", "select", "Select the highlighted row", "enter", true, false},
	{SurfaceOverlay, "Overlays", "overlay_refresh", "", "refresh", "Refresh the quotas", "r", true, false},
}

// legacyKeyDefaults lists defaults shipped before the readline safe key map. A config file
// that still carries one of them for that action is following the old default, not a user
// choice, so the new default applies.
var legacyKeyDefaults = map[string][]string{
	"palette": {"ctrl+k"}, "usage": {"ctrl+u"}, "help": {"ctrl+/"}, "side_peek": {"alt+f"},
	"scroll_top": {"home"}, "scroll_bottom": {"end"}, "next_tab": {"shift+tab"}, "view_forge": {"alt+2"},
}

// removedKeyActions are actions of deleted surfaces. They load without an error and are dropped.
var removedKeyActions = map[string]bool{
	"view_inbox": true, "view_projects": true, "approve": true, "iterate": true, "park": true,
	"audit": true, "cancel_run": true, "prev_tab": true,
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

// DefaultKeyMap returns an empty override set, which means every action uses its default.
func DefaultKeyMap() KeyMap { return KeyMap{} }

// Merge returns a copy with every action of the key table present, overrides applied.
func (k KeyMap) Merge() KeyMap {
	out := make(KeyMap, len(keyDescriptors))
	for _, d := range keyDescriptors {
		out[d.action] = d.defaultKey
	}
	for action, key := range k {
		if d, ok := findKeyDesc(action); ok && !d.fixed && strings.TrimSpace(key) != "" {
			out[d.action] = normalizeBinding(key)
		}
	}
	return out
}

// Overrides returns only the bindings that differ from the key table defaults.
func (k KeyMap) Overrides() KeyMap {
	out := KeyMap{}
	for action, key := range k {
		if d, ok := findKeyDesc(action); ok && !d.fixed && strings.TrimSpace(key) != "" && normalizeBinding(key) != normalizeBinding(d.defaultKey) {
			out[d.action] = normalizeBinding(key)
		}
	}
	return out
}

// Clone returns an independent copy.
func (k KeyMap) Clone() KeyMap { return maps.Clone(k) }

// Key returns the effective binding of an action, which may list several keys.
func (k KeyMap) Key(action string) string {
	d, ok := findKeyDesc(action)
	if !ok {
		return ""
	}
	if v := strings.TrimSpace(k[d.action]); v != "" && !d.fixed {
		return normalizeBinding(v)
	}
	return d.defaultKey
}

// First returns the first key of an action's binding, for hints.
func (k KeyMap) First(action string) string {
	first, _, _ := strings.Cut(k.Key(action), ",")
	return first
}

// Is reports whether the pressed key triggers the action.
func (k KeyMap) Is(pressed, action string) bool { return MatchesKey(pressed, k.Key(action)) }

// ActionFor resolves a pressed key to the first matching action of the given surfaces, in order.
func (k KeyMap) ActionFor(pressed string, surfaces ...string) string {
	for _, surface := range surfaces {
		for _, d := range keyDescriptors {
			if d.surface == surface && MatchesKey(pressed, k.Key(d.action)) {
				return d.action
			}
		}
	}
	return ""
}

// GuardedHint returns the guarded action whose capital key is the upper case of the pressed
// lower case key on that surface, so the UI can say that the action needs Shift.
func (k KeyMap) GuardedHint(pressed, surface string) (KeyBindingSpec, bool) {
	if len(pressed) != 1 || pressed[0] < 'a' || pressed[0] > 'z' {
		return KeyBindingSpec{}, false
	}
	upper := strings.ToUpper(pressed)
	for _, spec := range k.AllActions() {
		if spec.Surface == surface && spec.Guarded && spec.Key == upper {
			return spec, true
		}
	}
	return KeyBindingSpec{}, false
}

func normalizeBinding(raw string) string {
	parts := strings.Split(raw, ",")
	out := parts[:0]
	for _, p := range parts {
		if n := NormalizeKey(p); n != "" {
			out = append(out, n)
		}
	}
	return strings.Join(out, ",")
}

// NormalizeKey canonicalizes user keybinding notation for Bubble Tea KeyMsg matching.
// Single letters keep their case because capitals guard destructive actions.
func NormalizeKey(raw string) string {
	s := strings.TrimSpace(raw)
	if len([]rune(s)) == 1 {
		switch s {
		case "\x1f":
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
	if s = strings.ToLower(s); s == "ctrl+_" {
		return "ctrl+/"
	}
	return s
}

// MatchesKey reports whether a Bubble Tea KeyMsg string matches a binding, which may list several keys.
func MatchesKey(pressed, binding string) bool {
	p := NormalizeKey(pressed)
	if p == "" {
		return false
	}
	for _, b := range strings.Split(binding, ",") {
		if NormalizeKey(b) == p {
			return true
		}
	}
	return false
}

var keyDisplayNames = map[string]string{
	"": "-", "ctrl+_": "Ctrl+/", "ctrl+/": "Ctrl+/",
	"ctrl+tab": "Ctrl+Tab", "ctrl+shift+tab": "Ctrl+Shift+Tab", "shift+tab": "⇧Tab",
	"tab": "Tab", "home": "Home", "end": "End", "pgup": "PgUp", "pgdown": "PgDn",
	"esc": "Esc", "enter": "⏎", "ctrl": "Ctrl", "alt": "Alt", "shift": "Shift",
	"up": "↑", "down": "↓", "left": "←", "right": "→", " ": "Space",
}

// FormatKeyDisplay renders one key or a comma separated binding for UI hints, for example
// "f1" as "F1" and "ctrl+p" as "Ctrl+P". Several keys are joined with a space.
func FormatKeyDisplay(raw string) string {
	if strings.Contains(raw, ",") {
		parts := strings.Split(raw, ",")
		for i, p := range parts {
			parts[i] = FormatKeyDisplay(p)
		}
		return strings.Join(parts, " ")
	}
	if t := strings.TrimSpace(raw); len([]rune(t)) == 1 {
		return t
	}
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

// Set updates one named action. It returns an error when the action is unknown, fixed or the key is empty.
func (k *KeyMap) Set(action, key string) error {
	val := normalizeBinding(key)
	if val == "" {
		return fmt.Errorf("key cannot be empty")
	}
	d, ok := findKeyDesc(action)
	if !ok {
		return fmt.Errorf("unknown keybinding action %q (valid: %s)", action, strings.Join(ValidKeyActions(), ", "))
	}
	if d.fixed {
		return fmt.Errorf("keybinding action %q is fixed and cannot be remapped", d.action)
	}
	if *k == nil {
		*k = KeyMap{}
	}
	if val == normalizeBinding(d.defaultKey) {
		delete(*k, d.action)
		return nil
	}
	(*k)[d.action] = val
	return nil
}

// LoadBinding applies one binding read from a config file. Removed actions and values that
// only repeat a default of an older release are dropped without an error.
func (k *KeyMap) LoadBinding(action, key string) error {
	a := strings.ToLower(strings.TrimSpace(action))
	if removedKeyActions[a] {
		return nil
	}
	d, ok := findKeyDesc(a)
	if !ok || d.fixed {
		return nil
	}
	val := normalizeBinding(key)
	for _, legacy := range legacyKeyDefaults[d.action] {
		if val == legacy {
			return nil
		}
	}
	return k.Set(d.action, val)
}

// Get returns the configured binding for a named action.
func (k KeyMap) Get(action string) (string, bool) {
	if _, ok := findKeyDesc(action); !ok {
		return "", false
	}
	return k.Key(action), true
}

// IsCustomized reports whether the given action differs from the key table default.
func (k KeyMap) IsCustomized(action string) bool {
	d, ok := findKeyDesc(action)
	return ok && normalizeBinding(k.Key(action)) != normalizeBinding(d.defaultKey)
}

// ValidKeyActions lists the remappable [keybindings] action names in display order.
func ValidKeyActions() []string {
	out := make([]string, 0, len(keyDescriptors))
	for _, d := range keyDescriptors {
		if !d.fixed {
			out = append(out, d.action)
		}
	}
	return out
}

// AllActions returns the full key table with live and default values.
func (k KeyMap) AllActions() []KeyBindingSpec {
	out := make([]KeyBindingSpec, len(keyDescriptors))
	for i, d := range keyDescriptors {
		cur := k.Key(d.action)
		out[i] = KeyBindingSpec{
			Surface: d.surface, Category: d.category, Action: d.action, Label: d.label, Hint: d.hint,
			Key: cur, DefaultKey: d.defaultKey, Customized: normalizeBinding(cur) != normalizeBinding(d.defaultKey),
			Fixed: d.fixed, Guarded: d.guarded,
		}
	}
	return out
}

// Spec returns the key table row of one action.
func (k KeyMap) Spec(action string) (KeyBindingSpec, bool) {
	for _, spec := range k.AllActions() {
		if spec.Action == action {
			return spec, true
		}
	}
	return KeyBindingSpec{}, false
}
