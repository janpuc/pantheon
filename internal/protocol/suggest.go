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
	suggestTimeout     = 800 * time.Millisecond
	suggestMaxTokens   = 20
	suggestTemperature = 0.2
	suggestMaxChars    = 80
)

var (
	thinkBlockRe  = regexp.MustCompile(`(?is)<think>.*?</think>`)
	thinkOpenRe   = regexp.MustCompile(`(?is)<think>.*$`)
	suggestLabelRe = regexp.MustCompile(`(?i)^\s*(output|continuation|completion|suffix)\s*:\s*`)
)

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
	// Skip empty, single-char, multiline, or slash-command prefixes.
	if len(trimmed) < 2 || strings.Contains(prefix, "\n") || strings.HasPrefix(trimmed, "/") {
		writeJSON(w, http.StatusOK, map[string]any{"suffix": ""})
		return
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

// buildSuggestSystemPrompt constructs a tiny (<150-token), KV-cache-stable hot context
// containing only the mounted project name, last assistant turn snippet, and open Inbox titles.
func (s *Server) buildSuggestSystemPrompt(ctx context.Context, projectID string) string {
	var b strings.Builder
	b.WriteString("/no_think Inline autocomplete. Complete the unfinished user prompt from the exact end. Never answer it. Output ONLY the next 2 to 6 words that continue the sentence, with no quotes or newlines.\n")
	b.WriteString("Example:\nInput: check why the flux \nOutput: kustomization failed to reconcile\n")
	b.WriteString("Example:\nInput: add unit tests for \nOutput: the new suggest endpoint\n")

	if projectID != "" {
		b.WriteString("Project: ")
		b.WriteString(truncateRunes(projectID, 40))
		b.WriteString("\n")
	}

	if s.Brain != nil && s.Brain.Store != nil {
		if events, err := s.Brain.Store.ListEvents(ctx, "default", projectID, 6); err == nil {
			for i := len(events) - 1; i >= 0; i-- {
				if events[i].Kind != "assistant_msg" {
					continue
				}
				var payload struct {
					Text string `json:"text"`
				}
				if err := json.Unmarshal(events[i].Payload, &payload); err == nil {
					snippet := collapseSingleLine(payload.Text)
					if snippet != "" {
						b.WriteString("Last reply: ")
						b.WriteString(truncateRunes(snippet, 140))
						b.WriteString("\n")
						break
					}
				}
			}
		}
		if cards, err := s.Brain.Store.ListInboxTasks(ctx, false); err == nil && len(cards) > 0 {
			var titles []string
			for i := 0; i < len(cards) && i < 3; i++ {
				t := collapseSingleLine(cards[i].Title)
				if t != "" {
					titles = append(titles, truncateRunes(t, 40))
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

// cleanSuggestSuffix strips thinking tags, echoed prefixes, labels, quotes, and newlines
// so the returned suffix joins smoothly onto prefix without duplicate spaces or words.
func cleanSuggestSuffix(prefix, raw string) string {
	s := thinkBlockRe.ReplaceAllString(raw, "")
	s = thinkOpenRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")

	// Keep only the first non-empty line.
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

	s = suggestLabelRe.ReplaceAllString(s, "")

	// Trim matching wrapping quotes or backticks without losing meaningful internal punctuation.
	trimmed := strings.TrimSpace(s)
	for _, q := range []string{"\"", "'", "`"} {
		if len(trimmed) >= 2 && strings.HasPrefix(trimmed, q) && strings.HasSuffix(trimmed, q) {
			trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			s = trimmed
		}
	}
	s = strings.Trim(s, "\"`")
	if strings.TrimSpace(s) == "" {
		return ""
	}

	// Case-insensitive prefix stripping if the model echoed the prompt prefix.
	lowerS := strings.ToLower(s)
	lowerP := strings.ToLower(prefix)
	trimmedP := strings.TrimSpace(prefix)
	lowerTrimP := strings.ToLower(trimmedP)

	switch {
	case lowerP != "" && strings.HasPrefix(lowerS, lowerP):
		s = s[len(prefix):]
	case lowerTrimP != "" && strings.HasPrefix(strings.TrimLeft(lowerS, " \t"), lowerTrimP):
		ls := strings.TrimLeft(s, " \t")
		s = ls[len(trimmedP):]
	}

	// Deduplicate repeated trailing word when prefix ends with whitespace (e.g. "refactor the " + "the app").
	prefixEndsSpace := len(prefix) > 0 && unicode.IsSpace(rune(prefix[len(prefix)-1]))
	if prefixEndsSpace {
		s = strings.TrimLeft(s, " \t")
		pFields := strings.Fields(prefix)
		sFields := strings.Fields(s)
		if len(pFields) > 0 && len(sFields) > 1 && strings.EqualFold(pFields[len(pFields)-1], sFields[0]) {
			s = strings.TrimLeft(s[len(sFields[0]):], " \t")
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
