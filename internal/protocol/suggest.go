package protocol

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/janpuc/pantheon/internal/engine"
)

const (
	suggestTimeout        = 1500 * time.Millisecond
	suggestMaxTokens      = 36
	suggestTemperature    = 0.2
	suggestMaxChars       = 120
	suggestMaxPrefixChars = 2000
)

var (
	thinkBlockRe   = regexp.MustCompile(`(?is)<think>.*?</think>`)
	thinkOpenRe    = regexp.MustCompile(`(?is)<think>.*$`)
	suggestLabelRe = regexp.MustCompile(`(?i)^\s*(output|continuation|completion|suffix)\s*:`)
)

// commonLeadingWords are standalone words that must be preceded by a space
// when continuing directly after a finished word with no trailing whitespace.
var commonLeadingWords = map[string]bool{
	"a": true, "about": true, "after": true, "again": true, "all": true,
	"also": true, "an": true, "and": true, "are": true, "as": true, "at": true,
	"be": true, "because": true, "before": true, "between": true, "but": true,
	"by": true, "can": true, "check": true, "could": true, "do": true, "does": true,
	"for": true, "from": true, "get": true, "has": true, "have": true, "how": true,
	"if": true, "in": true, "into": true, "is": true, "it": true, "just": true,
	"make": true, "more": true, "not": true, "now": true, "of": true, "on": true,
	"or": true, "out": true, "please": true, "run": true, "see": true, "set": true,
	"should": true, "show": true, "so": true, "still": true, "than": true,
	"that": true, "the": true, "their": true, "them": true, "then": true,
	"there": true, "these": true, "this": true, "to": true, "up": true,
	"update": true, "use": true, "using": true, "via": true, "was": true,
	"we": true, "were": true, "what": true, "when": true, "where": true,
	"which": true, "while": true, "why": true, "will": true, "with": true,
	"without": true, "would": true, "you": true,
}

// shortInflectionSuffixes stay attached without an inserted space when the model
// completes an inflection or derivation on a word of >= 4 characters.
var shortInflectionSuffixes = map[string]bool{
	"s": true, "es": true, "ed": true, "d": true, "ing": true, "er": true,
	"ers": true, "est": true, "ly": true, "tion": true, "ation": true,
	"sion": true, "ment": true, "ness": true, "ity": true, "al": true,
	"ic": true, "ous": true, "ive": true, "able": true, "ible": true,
	"ful": true, "less": true, "ize": true, "ise": true, "ized": true,
	"izing": true, "y": true, "ies": true, "ied": true,
}

func (s *Server) handleSuggestStream(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProjectID string `json:"project_id"`
		Prefix    string `json:"prefix"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	prefix := req.Prefix
	trimmed := strings.TrimSpace(prefix)
	// Allow 1-char and multi-line prompts; skip only empty or '/' slash commands.
	if len(trimmed) < 1 || strings.HasPrefix(trimmed, "/") {
		writeJSON(w, http.StatusOK, map[string]any{"suffix": ""})
		return
	}
	if pr := []rune(prefix); len(pr) > suggestMaxPrefixChars {
		prefix = string(pr[len(pr)-suggestMaxPrefixChars:])
	}

	if s.Router == nil || s.Engines == nil {
		writeJSON(w, http.StatusOK, map[string]any{"suffix": ""})
		return
	}

	// Strictly require an explicit roles.microTask model so ghost-text never burns cloud quota.
	dec := s.Router.ResolveMicroTask(r.Context())
	if dec.Reason != "micro-task" || strings.TrimSpace(dec.Model) == "" {
		writeJSON(w, http.StatusOK, map[string]any{"suffix": ""})
		return
	}

	rawAdapter, err := s.Engines.Get("api")
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"suffix": ""})
		return
	}
	apiAdapter, ok := rawAdapter.(*engine.APIAdapter)
	if !ok || apiAdapter == nil || apiAdapter.BaseURL == "" {
		writeJSON(w, http.StatusOK, map[string]any{"suffix": ""})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), suggestTimeout)
	defer cancel()

	sysPrompt := s.buildSuggestSystemPrompt(ctx, strings.TrimSpace(req.ProjectID))
	userPrompt := "Input: " + prefix + "\nOutput:"

	raw, err := apiAdapter.CompleteSuggest(ctx, dec.Model, sysPrompt, userPrompt, suggestMaxTokens, suggestTemperature)
	if err != nil {
		// Never fail typing on timeout or local model sleep; return empty suffix silently.
		writeJSON(w, http.StatusOK, map[string]any{"suffix": ""})
		return
	}

	suffix := cleanSuggestSuffix(prefix, raw)
	writeJSON(w, http.StatusOK, map[string]any{
		"suffix": suffix,
		"model":  dec.Model,
	})
}

// buildSuggestSystemPrompt constructs a KV-cache-friendly prompt containing neutral format rules
// (zero sticky domain examples that could leak), mounted project resume state, up to 6 recent
// user+assistant conversation turns, and open Inbox titles.
func (s *Server) buildSuggestSystemPrompt(ctx context.Context, projectID string) string {
	var b strings.Builder
	b.WriteString("/no_think Inline autocomplete for a chat composer. Continue the unfinished Input from its exact final character. Never answer the prompt, never repeat Input, and output ONLY the missing continuation (3 to 10 words, single line, no quotes).\n")
	b.WriteString("Word-boundary rule: if Input ends mid-word, return only the remaining letters of that word plus next words. If Input ends on a complete word with no trailing space, start Output with a single leading space when continuing with a new word, or start directly with punctuation when continuing with punctuation. Ground continuations strictly in the conversation and project context below.\n")

	if projectID != "" {
		b.WriteString("Project: ")
		b.WriteString(truncateRunes(projectID, 48))
		b.WriteString("\n")
	}

	if s.Brain != nil && s.Brain.Store != nil {
		if projectID != "" {
			if proj, err := s.Brain.Store.GetProject(ctx, projectID); err == nil && proj != nil && proj.Resume != nil {
				if st := collapseSingleLine(proj.Resume.CurrentState); st != "" {
					b.WriteString("Project state: ")
					b.WriteString(truncateRunes(st, 180))
					b.WriteString("\n")
				}
				if nxt := collapseSingleLine(proj.Resume.NextSuggestedAction); nxt != "" {
					b.WriteString("Next action: ")
					b.WriteString(truncateRunes(nxt, 160))
					b.WriteString("\n")
				}
			}
		}

		// Fetch enough recent events so tool/status events never crowd out conversation turns.
		if events, err := s.Brain.Store.ListEvents(ctx, "default", projectID, 30); err == nil && len(events) > 0 {
			type convTurn struct {
				role string
				text string
			}
			var turns []convTurn
			for _, ev := range events {
				if ev.Kind != "user_msg" && ev.Kind != "assistant_msg" {
					continue
				}
				var payload struct {
					Text string `json:"text"`
				}
				if err := json.Unmarshal(ev.Payload, &payload); err != nil {
					continue
				}
				txt := collapseSingleLine(payload.Text)
				if txt == "" {
					continue
				}
				role := "User"
				if ev.Kind == "assistant_msg" {
					role = "Assistant"
				}
				turns = append(turns, convTurn{role: role, text: txt})
			}
			if len(turns) > 6 {
				turns = turns[len(turns)-6:]
			}
			if len(turns) > 0 {
				b.WriteString("Recent conversation:\n")
				for i, t := range turns {
					limit := 160
					if i >= len(turns)-3 {
						limit = 350
					}
					b.WriteString(t.role)
					b.WriteString(": ")
					b.WriteString(truncateRunes(t.text, limit))
					b.WriteString("\n")
				}
			}
		}

		if cards, err := s.Brain.Store.ListInboxTasks(ctx, false); err == nil && len(cards) > 0 {
			var titles []string
			for i := 0; i < len(cards) && i < 3; i++ {
				t := collapseSingleLine(cards[i].Title)
				if t != "" {
					titles = append(titles, truncateRunes(t, 48))
				}
			}
			if len(titles) > 0 {
				b.WriteString("Inbox: ")
				b.WriteString(strings.Join(titles, " | "))
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

// cleanSuggestSuffix strips thinking tags, echoed prefixes, partial-word overlaps, quotes, and newlines
// while preserving legitimate leading spaces and deterministic word boundaries so prefix + suffix
// never mashes words together and never inserts stray spaces mid-word or before punctuation.
func cleanSuggestSuffix(prefix, raw string) string {
	s := thinkBlockRe.ReplaceAllString(raw, "")
	s = thinkOpenRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")

	// Keep only the first non-empty line, preserving any leading space on that line.
	firstLine := ""
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			firstLine = line
			break
		}
	}
	s = firstLine
	if s == "" {
		return ""
	}

	if loc := suggestLabelRe.FindStringIndex(s); loc != nil {
		s = s[loc[1]:]
		// Drop the single separator space immediately after "Output:" while keeping any extra leading space.
		if strings.HasPrefix(s, " ") {
			s = s[1:]
		}
	}

	rawHadLeadingSpace := len(s) > 0 && (s[0] == ' ' || s[0] == '\t')

	// Trim matching wrapping quotes or backticks without losing leading space inside them.
	trimmed := strings.TrimSpace(s)
	for _, q := range []string{"\"", "'", "`"} {
		if len(trimmed) >= 2 && strings.HasPrefix(trimmed, q) && strings.HasSuffix(trimmed, q) {
			inner := trimmed[1 : len(trimmed)-1]
			if len(inner) > 0 && (inner[0] == ' ' || inner[0] == '\t') {
				rawHadLeadingSpace = true
			}
			s = inner
			trimmed = strings.TrimSpace(s)
		}
	}
	s = strings.Trim(s, "\"`")
	if strings.TrimSpace(s) == "" {
		return ""
	}

	// Active line of a multi-line prefix for overlap comparisons.
	activePrefix := prefix
	if idx := strings.LastIndex(prefix, "\n"); idx >= 0 {
		activePrefix = prefix[idx+1:]
	}

	// Case-insensitive full prefix or active-line echo stripping.
	strippedPrefix := false
	for _, cand := range []string{prefix, strings.TrimSpace(prefix), activePrefix, strings.TrimSpace(activePrefix)} {
		if cand == "" {
			continue
		}
		lowerCand := strings.ToLower(cand)
		lowerS := strings.ToLower(s)
		ls := strings.TrimLeft(s, " \t")
		lowerLS := strings.ToLower(ls)
		if strings.HasPrefix(lowerS, lowerCand) {
			s = s[len(cand):]
			strippedPrefix = true
			break
		}
		if strings.HasPrefix(lowerLS, lowerCand) {
			s = ls[len(cand):]
			strippedPrefix = true
			break
		}
	}

	prefixRunes := []rune(prefix)
	prefixEndsSpace := len(prefixRunes) > 0 && unicode.IsSpace(prefixRunes[len(prefixRunes)-1])
	prefixEndsWord := len(prefixRunes) > 0 && (unicode.IsLetter(prefixRunes[len(prefixRunes)-1]) || unicode.IsDigit(prefixRunes[len(prefixRunes)-1]))
	lastTok := trailingNonSpaceToken(activePrefix)

	strippedPartialWord := false
	if prefixEndsSpace {
		// Prefix already ends with whitespace -> remove leading space and deduplicate repeated trailing word.
		s = strings.TrimLeft(s, " \t")
		pFields := strings.Fields(activePrefix)
		sFields := strings.Fields(s)
		if len(pFields) > 0 && len(sFields) > 1 && strings.EqualFold(pFields[len(pFields)-1], sFields[0]) {
			s = strings.TrimLeft(s[len(sFields[0]):], " \t")
		}
	} else if !strippedPrefix && lastTok != "" && !rawHadLeadingSpace {
		// Detect trailing partial-word overlap (e.g. prefix="check why the f" + raw="flux logs" -> "lux logs").
		sTrim := strings.TrimLeft(s, " \t")
		if strings.HasPrefix(strings.ToLower(sTrim), strings.ToLower(lastTok)) && len(sTrim) > len(lastTok) {
			s = sTrim[len(lastTok):]
			strippedPartialWord = true
		}
	}

	// Deterministic word-boundary spacing when prefix ends on a word character (no trailing space).
	if !prefixEndsSpace && prefixEndsWord && !strippedPartialWord && len(s) > 0 {
		if rawHadLeadingSpace || s[0] == ' ' || s[0] == '\t' {
			s = " " + strings.TrimLeft(s, " \t")
		} else {
			firstRune := []rune(s)[0]
			if unicode.IsLetter(firstRune) || unicode.IsDigit(firstRune) {
				firstWord := strings.ToLower(leadingWordToken(s))
				prevWordLen := len([]rune(lastTok))
				needsSpace := commonLeadingWords[firstWord] ||
					(prevWordLen >= 4 && len([]rune(firstWord)) >= 2 && !shortInflectionSuffixes[firstWord])
				if needsSpace {
					s = " " + s
				}
			}
		}
	}

	// Trim trailing whitespace and cap length.
	s = strings.TrimRight(s, " \t")
	if strings.TrimSpace(s) == "" {
		return ""
	}
	if r := []rune(s); len(r) > suggestMaxChars {
		s = strings.TrimRight(string(r[:suggestMaxChars]), " \t")
	}
	return s
}

func trailingNonSpaceToken(s string) string {
	r := []rune(s)
	end := len(r)
	start := end
	for start > 0 && !unicode.IsSpace(r[start-1]) {
		start--
	}
	return string(r[start:end])
}

func leadingWordToken(s string) string {
	r := []rune(s)
	i := 0
	for i < len(r) && (unicode.IsLetter(r[i]) || unicode.IsDigit(r[i])) {
		i++
	}
	return string(r[:i])
}

func collapseSingleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1])
}
