package config

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

type KeyContext string

const (
	Global   KeyContext = ""
	Composer KeyContext = "composer"
	Select   KeyContext = "select"
	Question KeyContext = "question"
	Agent    KeyContext = "agent"
	List     KeyContext = "list"
	Side     KeyContext = "side"
)

var contexts = []KeyContext{Global, Composer, Select, Question, Agent, List, Side}

func (c KeyContext) Section() string {
	if c == Global {
		return "keys"
	}
	return "keys." + string(c)
}

type Binding struct {
	Context       KeyContext
	Action, Label string
	Chords        []string
	Command       bool
	Custom        bool
}

var bindings = []Binding{
	{Global, "in", "Go into", []string{"ctrl+p"}, true, false},
	{Global, "next", "Next question or card", []string{"tab"}, false, false},
	{Global, "prev", "Previous question or card", []string{"shift+tab"}, false, false},
	{Global, "details", "Toggle tool details", []string{"ctrl+o"}, false, false},
	{Global, "scroll_up", "Scroll up", []string{"pgup", "shift+up"}, false, false},
	{Global, "scroll_down", "Scroll down", []string{"pgdown", "shift+down"}, false, false},
	{Global, "latest", "Latest message", []string{"ctrl+end"}, false, false},
	{Global, "quit", "Quit with an empty draft", []string{"ctrl+d"}, true, false},
	{Global, "out", "Return to the Stream", nil, true, false},
	{Global, "model", "Choose the chat model", nil, true, false},
	{Global, "quotas", "Show quotas", nil, true, false},
	{Global, "keys", "Show keys", nil, true, false},
	{Global, "back", "Close one layer", []string{"esc"}, false, false},
	{Global, "stop", "Stop the current turn", []string{"ctrl+c"}, false, false},
	{Composer, "send", "Send or queue the draft", []string{"enter"}, false, false},
	{Composer, "newline", "Insert a new line", []string{"ctrl+j", "shift+enter"}, false, false},
	{Composer, "send_now", "Stop and send now", []string{"ctrl+s"}, false, false},
	{Composer, "history_prev", "Previous draft or queued message", []string{"up"}, false, false},
	{Composer, "history_next", "Next draft", []string{"down"}, false, false},
	{Composer, "accept", "Accept ghost text", []string{"right"}, false, false},
	{Composer, "copy_reply", "Copy the latest reply", []string{"ctrl+t"}, false, false},
	{Composer, "retry", "Undo and retry the turn", nil, false, false},
	{Composer, "undo_turn", "Undo the last turn", nil, false, false},
	{Select, "open", "Open the Agent", []string{"enter"}, false, false},
	{Select, "older", "Highlight an older card", []string{"up"}, false, false},
	{Select, "newer", "Highlight a newer card", []string{"down"}, false, false},
	{Question, "choose", "Choose the answer", []string{"enter"}, false, false},
	{Question, "up", "Previous answer", []string{"up"}, false, false},
	{Question, "down", "Next answer", []string{"down"}, false, false},
	{Question, "write", "Write an answer", []string{"t"}, false, false},
	{Question, "retry", "Retry sending the answer", []string{"r"}, false, false},
	{Agent, "open", "Open the helper", []string{"enter"}, false, false},
	{Agent, "open_url", "Open the preview or live site", []string{"o"}, false, false},
	{Agent, "undo", "Undo the change", []string{"u"}, false, false},
	{Agent, "line_up", "Scroll up", []string{"up", "k"}, false, false},
	{Agent, "line_down", "Scroll down", []string{"down", "j"}, false, false},
	{Agent, "page_down", "Scroll down a page", []string{"pgdown", "space"}, false, false},
	{Agent, "top", "Go to the top", []string{"g"}, false, false},
	{Agent, "follow", "Follow the latest step", []string{"G"}, false, false},
	{List, "up", "Previous row", []string{"up"}, false, false},
	{List, "down", "Next row", []string{"down"}, false, false},
	{List, "choose", "Open the selected row", []string{"enter"}, false, false},
	{List, "complete", "Complete the selected row", []string{"tab"}, false, false},
	{Side, "keep", "Move the answer into the chat", []string{"ctrl+s"}, false, false},
}

type KeyMap struct{ effective []Binding }

func (k KeyMap) Bindings() []Binding {
	if k.effective == nil {
		return bindings
	}
	return k.effective
}

func (k KeyMap) First(c KeyContext, action string) string {
	for _, b := range k.Bindings() {
		if b.Context == c && b.Action == action && len(b.Chords) > 0 {
			return b.Chords[0]
		}
	}
	return ""
}

func (k KeyMap) Resolve(c KeyContext, chord string) string {
	chord = normalizeChord(chord)
	switch chord {
	case "esc":
		return "back"
	case "ctrl+c":
		return "stop"
	}
	global := ""
	for _, b := range k.Bindings() {
		if !slices.Contains(b.Chords, chord) {
			continue
		}
		if b.Context == c {
			return b.Action
		}
		if b.Context == Global {
			global = b.Action
		}
	}
	return global
}

func (k KeyMap) TOML() string {
	var out strings.Builder
	for _, c := range contexts {
		if c != Global {
			out.WriteByte('\n')
		}
		fmt.Fprintf(&out, "[%s]\n", c.Section())
		for _, b := range k.Bindings() {
			if b.Context != c {
				continue
			}
			if b.Action == "stop" || (b.Action == "back" && !b.Custom) {
				fmt.Fprintf(&out, "# %s always %s\n", b.Chords[0], b.Label)
				continue
			}
			chords := b.Chords
			if chords == nil {
				chords = []string{}
			}
			raw, _ := json.Marshal(chords)
			fmt.Fprintf(&out, "%s = %s\n", b.Action, raw)
		}
	}
	return out.String()
}

func EnhancedChord(chord string) bool {
	return chord == "shift+enter" || chord == "ctrl+enter" || chord == "ctrl+tab"
}

// normalizeChord folds a shift+<letter> chord into the uppercase letter the terminal actually sends.
func normalizeChord(chord string) string {
	tail, ok := strings.CutPrefix(chord, "shift+")
	if !ok {
		return chord
	}
	r := []rune(tail)
	if len(r) != 1 || !unicode.IsLetter(r[0]) {
		return chord
	}
	return string(unicode.ToUpper(r[0]))
}

func barePrintable(chord string) bool {
	r := []rune(chord)
	return chord == "space" || len(r) == 1 && unicode.IsPrint(r[0])
}

func validateChord(b Binding, chord string) error {
	for alias, actual := range map[string]string{"ctrl+i": "Tab", "ctrl+m": "Enter", "ctrl+[": "Esc", "ctrl+h": "Backspace"} {
		if chord == alias {
			return fmt.Errorf("%s is %s in the terminal", chord, actual)
		}
	}
	if (chord == "esc" && b.Action != "back") || chord == "ctrl+c" {
		return fmt.Errorf("%s is fixed", chord)
	}
	if b.Context == Question && slices.Contains([]string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "y", "n"}, chord) {
		return fmt.Errorf("%s is a question option label", chord)
	}
	if barePrintable(chord) {
		if b.Context == Agent || b.Context == Question {
			return nil
		}
		return fmt.Errorf("%s would intercept text input", chord)
	}
	key := chord
	for _, mod := range []string{"ctrl+", "alt+", "shift+"} {
		key = strings.TrimPrefix(key, mod)
	}
	if key != chord && (barePrintable(key) && key == strings.ToLower(key)) {
		return nil
	}
	if slices.Contains([]string{"tab", "enter", "esc", "backspace", "delete", "insert", "left", "right", "up", "down", "home", "end", "pgup", "pgdown"}, key) {
		return nil
	}
	return fmt.Errorf("invalid chord %q", chord)
}

func resolveKeys(overrides map[string][]string) (KeyMap, []string) {
	effective := slices.Clone(bindings)
	var notices []string
	for i, b := range effective {
		name := b.Context.Section() + "." + b.Action
		v, ok := overrides[name]
		if !ok {
			continue
		}
		if b.Action == "stop" {
			notices = append(notices, name+" is fixed")
			continue
		}
		normalized := make([]string, 0, len(v))
		for _, chord := range v {
			normalized = append(normalized, normalizeChord(chord))
		}
		v = normalized
		valid := true
		for _, chord := range v {
			if err := validateChord(b, chord); err != nil {
				notices = append(notices, name+": "+err.Error())
				valid = false
			}
		}
		if !valid {
			continue
		}
		if b.Action == "back" && !slices.Contains(v, "esc") {
			v = append([]string{"esc"}, v...)
		}
		effective[i].Chords, effective[i].Custom = v, true
	}
	for {
		changed := false
		for i, b := range effective {
			for j := i + 1; j < len(effective); j++ {
				other := effective[j]
				if b.Context != other.Context || (!b.Custom && !other.Custom) {
					continue
				}
				for _, chord := range b.Chords {
					if !slices.Contains(other.Chords, chord) {
						continue
					}
					notices = append(notices, fmt.Sprintf("[%s] %s conflicts with %s on %s", b.Context.Section(), b.Action, other.Action, chord))
					effective[i], effective[j] = bindings[i], bindings[j]
					changed = true
					break
				}
				if changed {
					break
				}
			}
			if changed {
				break
			}
		}
		if !changed {
			break
		}
	}
	return KeyMap{effective}, notices
}

func FormatKeyDisplay(chord string) string {
	if tail, ok := strings.CutPrefix(chord, "ctrl+"); ok {
		return "^" + strings.ToUpper(tail)
	}
	switch chord {
	case "enter":
		return "Enter"
	case "esc":
		return "Esc"
	case "tab":
		return "Tab"
	case "up":
		return "↑"
	case "down":
		return "↓"
	case "left":
		return "←"
	case "right":
		return "→"
	default:
		return chord
	}
}
