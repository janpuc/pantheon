package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/localai"
)

const (
	suggestTimeout        = 2500 * time.Millisecond
	suggestMaxTokens      = 16
	suggestTemperature    = 0.1
	suggestMaxChars       = 140
	suggestMaxPrefixChars = 2000
)

// danglingStopwords are articles, prepositions, and conjunctions trimmed off the end
// when finish_reason == "length" hits max_tokens so completions never stop mid-phrase.
var danglingStopwords = map[string]bool{
	"a": true, "an": true, "the": true, "to": true, "of": true,
	"in": true, "on": true, "for": true, "with": true, "and": true,
	"or": true, "by": true, "at": true, "as": true, "from": true,
	"that": true, "which": true,
}

var (
	thinkBlockRe   = regexp.MustCompile(`(?is)<think>.*?</think>`)
	thinkOpenRe    = regexp.MustCompile(`(?is)<think>.*$`)
	chatMLTagRe    = regexp.MustCompile(`<\|im_(?:start|end)\|>`)
	suggestLabelRe = regexp.MustCompile(`(?i)^\s*(output|continuation|completion|suffix)\s*:`)
)

// commonLeadingWords are standalone words that must be preceded by a space
// on the fallback /chat/completions path when continuing after a finished word.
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

// shortInflectionSuffixes stay attached without an inserted space on the fallback path.
var shortInflectionSuffixes = map[string]bool{
	"s": true, "es": true, "ed": true, "d": true, "ing": true, "er": true,
	"ers": true, "est": true, "ly": true, "tion": true, "ation": true,
	"sion": true, "ment": true, "ness": true, "ity": true, "al": true,
	"ic": true, "ous": true, "ive": true, "able": true, "ible": true,
	"ful": true, "less": true, "ize": true, "ise": true, "ized": true,
	"izing": true, "y": true, "ies": true, "ied": true,
}

type suggestTurn struct {
	role string
	text string
}

type suggestRequest struct {
	ProjectID    string   `json:"project_id"`
	Prefix       string   `json:"prefix"`
	LocalDir     string   `json:"local_dir,omitempty"`
	GitBranch    string   `json:"git_branch,omitempty"`
	RecentFiles  []string `json:"recent_files,omitempty"`
	LastLocalCmd string   `json:"last_local_cmd,omitempty"`
	Mode         string   `json:"mode,omitempty"`
}

type suggestHotContext struct {
	projectID    string
	mode         string
	state        string
	nextAction   string
	claims       []string
	localDir     string
	gitBranch    string
	recentFiles  []string
	lastLocalCmd string
	inboxTitles  []string
	turns        []suggestTurn
}

func normalizeSuggestMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "question", "?":
		return "question"
	case "command", "!":
		return "command"
	case "next_step", "next-step", "nextstep":
		return "next_step"
	default:
		return "normal"
	}
}

func (s *Server) handleSuggestStream(w http.ResponseWriter, r *http.Request) {
	var req suggestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	mode := normalizeSuggestMode(req.Mode)
	if mode == "next_step" {
		s.handleSuggestNextStep(w, r, req)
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

	// BPE trailing-space handling: never send a lone trailing ASCII space to /v1/completions.
	hadTrailingSpace := strings.HasSuffix(prefix, " ")
	sendPrefix := strings.TrimRight(prefix, " ")
	if strings.TrimSpace(sendPrefix) == "" {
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
	if !ok || apiAdapter == nil {
		writeJSON(w, http.StatusOK, map[string]any{"suffix": ""})
		return
	}

	candidates := []string{strings.TrimSpace(dec.Model)}
	if fb := strings.TrimSpace(s.Router.RolesConfig().MicroTaskFallback); fb != "" && fb != candidates[0] {
		candidates = append(candidates, fb)
	}

	hotCtx, hotCancel := context.WithTimeout(r.Context(), suggestTimeout)
	hot := s.collectSuggestContext(hotCtx, req)
	hotCancel()

	for _, candidateModel := range candidates {
		if !apiAdapter.CanRoute(candidateModel) {
			continue
		}
		callCtx, callCancel := context.WithTimeout(r.Context(), suggestTimeout)
		suffix, callErr := s.runSuggestCandidate(callCtx, apiAdapter, candidateModel, hot, prefix, sendPrefix, hadTrailingSpace)
		callCancel()
		if callErr == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"suffix": suffix,
				"model":  candidateModel,
			})
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"suffix": ""})
}

func (s *Server) handleSuggestNextStep(w http.ResponseWriter, r *http.Request, req suggestRequest) {
	hotCtx, hotCancel := context.WithTimeout(r.Context(), suggestTimeout)
	hot := s.collectSuggestContext(hotCtx, req)
	hotCancel()

	var ctxParts []string
	if hot.projectID != "" {
		ctxParts = append(ctxParts, "Project: "+hot.projectID)
	}
	if hot.localDir != "" {
		ctxParts = append(ctxParts, "Workspace: "+hot.localDir)
	}
	if hot.lastLocalCmd != "" {
		ctxParts = append(ctxParts, "Last command: "+hot.lastLocalCmd)
	}
	if len(hot.turns) > 0 {
		last := hot.turns[len(hot.turns)-1]
		ctxParts = append(ctxParts, "Latest "+last.role+": "+last.text)
	}
	if p := strings.TrimSpace(req.Prefix); p != "" {
		ctxParts = append(ctxParts, "Context: "+truncateRunes(collapseSingleLine(p), 300))
	}
	if len(ctxParts) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"suffix": ""})
		return
	}

	sys := `/no_think Suggest ONE concise 2 to 5 word follow-up action the developer will likely type next (such as "run go test", "commit and push", or "check pod logs"). Output ONLY the short lowercase action with no quotes, punctuation, or explanation.`
	raw, model := s.runMicroCompletion(r.Context(), sys, strings.Join(ctxParts, "\n"), 16, 0.1, suggestTimeout)
	chip := localai.SanitizeNextStep(raw)
	writeJSON(w, http.StatusOK, map[string]any{"suffix": chip, "model": model})
}

func isLocalSuggestModel(model string) bool {
	lm := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(lm, "local/") || strings.HasPrefix(lm, "ollama/")
}

func (s *Server) runSuggestCandidate(
	ctx context.Context,
	apiAdapter *engine.APIAdapter,
	model string,
	hot suggestHotContext,
	prefix string,
	sendPrefix string,
	hadTrailingSpace bool,
) (string, error) {
	temp := suggestTemperature
	if hot.mode == "command" {
		temp = 0.0
	}

	// Local models use raw POST /v1/completions with an open user turn for exact BPE token continuity.
	// Cloud models go straight to /v1/chat/completions to skip a wasted /v1/completions 404 probe.
	if isLocalSuggestModel(model) {
		rawPrompt, stops := buildSuggestRawPrompt(model, hot, sendPrefix)
		rawRes, rawErr := apiAdapter.CompleteRaw(ctx, model, rawPrompt, suggestMaxTokens, temp, stops)
		if rawErr == nil {
			suffix := cleanRawSuggestSuffixForMode(rawRes.Text, rawRes.FinishReason, hot.mode, hadTrailingSpace)
			return localai.SanitizeGhostSuffix(prefix, suffix), nil
		}
		if !errors.Is(rawErr, engine.ErrCompletionsUnsupported) {
			return "", rawErr
		}
	}

	sysPrompt := buildSuggestChatSystemPrompt(hot)
	userPrompt := "Input: " + prefix + "\nOutput:"
	chatRaw, chatErr := apiAdapter.CompleteSuggest(ctx, model, sysPrompt, userPrompt, suggestMaxTokens, temp)
	if chatErr != nil {
		return "", chatErr
	}
	return localai.SanitizeGhostSuffix(prefix, cleanSuggestSuffix(prefix, chatRaw)), nil
}

func isChatMLModel(model string) bool {
	return strings.Contains(strings.ToLower(model), "qwen")
}

func (s *Server) collectSuggestContext(ctx context.Context, req suggestRequest) suggestHotContext {
	projectID := strings.TrimSpace(req.ProjectID)
	hot := suggestHotContext{
		projectID:    projectID,
		mode:         normalizeSuggestMode(req.Mode),
		localDir:     truncateRunes(collapseSingleLine(req.LocalDir), 64),
		gitBranch:    truncateRunes(collapseSingleLine(req.GitBranch), 48),
		lastLocalCmd: truncateRunes(collapseSingleLine(req.LastLocalCmd), 220),
	}
	for _, f := range req.RecentFiles {
		clean := truncateRunes(collapseSingleLine(f), 64)
		if clean == "" {
			continue
		}
		hot.recentFiles = append(hot.recentFiles, clean)
		if len(hot.recentFiles) >= 6 {
			break
		}
	}
	if s.Brain == nil || s.Brain.Store == nil || hot.mode == "command" {
		return hot
	}
	if projectID != "" {
		if proj, err := s.Brain.Store.GetProject(ctx, projectID); err == nil && proj != nil && proj.Resume != nil {
			hot.state = truncateRunes(collapseSingleLine(proj.Resume.CurrentState), 180)
			hot.nextAction = truncateRunes(collapseSingleLine(proj.Resume.NextSuggestedAction), 160)
		}
		if claims, err := s.Brain.Store.ListClaims(ctx, "project:"+projectID, true); err == nil && len(claims) > 0 {
			for i := 0; i < len(claims) && len(hot.claims) < 3; i++ {
				if st := collapseSingleLine(claims[i].Statement); st != "" {
					hot.claims = append(hot.claims, truncateRunes(st, 120))
				}
			}
		}
	}
	if events, err := s.Brain.Store.ListEvents(ctx, "default", projectID, 30); err == nil && len(events) > 0 {
		var turns []suggestTurn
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
			role := "user"
			if ev.Kind == "assistant_msg" {
				role = "assistant"
			}
			turns = append(turns, suggestTurn{role: role, text: txt})
		}
		if len(turns) > 6 {
			turns = turns[len(turns)-6:]
		}
		for i := range turns {
			limit := 160
			if i >= len(turns)-3 {
				limit = 350
			}
			turns[i].text = truncateRunes(turns[i].text, limit)
		}
		hot.turns = turns
	}
	if cards, err := s.Brain.Store.ListInboxTasks(ctx, false); err == nil && len(cards) > 0 {
		for i := 0; i < len(cards) && i < 3; i++ {
			if t := collapseSingleLine(cards[i].Title); t != "" {
				hot.inboxTitles = append(hot.inboxTitles, truncateRunes(t, 48))
			}
		}
	}
	return hot
}

func formatSuggestSystemHeader(hot suggestHotContext) string {
	var parts []string
	switch hot.mode {
	case "command":
		parts = append(parts, "You are Pantheon, predicting concise local shell commands for the user's pinned workspace.")
	case "question":
		parts = append(parts, "You are Pantheon, a helpful engineering assistant. The user is writing a quick side question about the recent reply.")
	default:
		parts = append(parts, "You are Pantheon, a helpful engineering assistant.")
	}
	if hot.projectID != "" {
		parts = append(parts, "Project: "+truncateRunes(hot.projectID, 48)+".")
	}
	if hot.state != "" {
		parts = append(parts, "State: "+hot.state)
	}
	if hot.nextAction != "" {
		parts = append(parts, "Next action: "+hot.nextAction)
	}
	if len(hot.claims) > 0 {
		parts = append(parts, "Brain: "+strings.Join(hot.claims, " | "))
	}
	if hot.localDir != "" {
		ws := "Workspace: " + hot.localDir
		if hot.gitBranch != "" {
			ws += " (branch " + hot.gitBranch + ")"
		}
		parts = append(parts, ws+".")
	} else if hot.gitBranch != "" {
		parts = append(parts, "Branch: "+hot.gitBranch+".")
	}
	if len(hot.recentFiles) > 0 {
		parts = append(parts, "Recent files: "+strings.Join(hot.recentFiles, ", ")+".")
	}
	if hot.lastLocalCmd != "" {
		parts = append(parts, "Last command: "+hot.lastLocalCmd)
	}
	if len(hot.inboxTitles) > 0 {
		parts = append(parts, "Open inbox: "+strings.Join(hot.inboxTitles, " | "))
	}
	return strings.Join(parts, " ")
}

func formatSuggestCommandContext(hot suggestHotContext) string {
	var parts []string
	if hot.projectID != "" {
		parts = append(parts, "Project: "+truncateRunes(hot.projectID, 48)+".")
	}
	if hot.localDir != "" {
		ws := "Workspace: " + hot.localDir
		if hot.gitBranch != "" {
			ws += " (branch " + hot.gitBranch + ")"
		}
		parts = append(parts, ws+".")
	} else if hot.gitBranch != "" {
		parts = append(parts, "Branch: "+hot.gitBranch+".")
	}
	if len(hot.recentFiles) > 0 {
		parts = append(parts, "Recent files: "+strings.Join(hot.recentFiles, ", ")+".")
	}
	if hot.lastLocalCmd != "" {
		parts = append(parts, "Last command: "+hot.lastLocalCmd)
	}
	return strings.Join(parts, " ")
}

// buildSuggestRawPrompt builds an open raw completion prompt for /v1/completions.
// In command mode, conversational chat history is omitted and the prompt opens directly inside
// an active shell command line ("$ <sendPrefix>") so small local models like qwen3-1.7b complete
// shell tokens directly instead of ending the turn early.
func buildSuggestRawPrompt(model string, hot suggestHotContext, sendPrefix string) (string, []string) {
	var b strings.Builder

	if hot.mode == "command" {
		cmdCtx := formatSuggestCommandContext(hot)
		if isChatMLModel(model) {
			b.WriteString("<|im_start|>system\n")
			b.WriteString(`You are Pantheon, predicting concise local shell commands for the user's pinned workspace. Complete the unfinished single-line shell command after "$ " with one common runnable command, using no <placeholder> tokens, no explanation, and no markdown.`)
			b.WriteString("<|im_end|>\n")
			for _, exCmd := range []string{"git status -sb", "chezmoi diff", "kubectl get pods -A"} {
				b.WriteString("<|im_start|>user\nComplete the shell command.<|im_end|>\n")
				b.WriteString("<|im_start|>assistant\n<think>\n</think>\n$ ")
				b.WriteString(exCmd)
				b.WriteString("<|im_end|>\n")
			}
			b.WriteString("<|im_start|>user\n")
			if cmdCtx != "" {
				b.WriteString("Complete the shell command. ")
				b.WriteString(cmdCtx)
			} else {
				b.WriteString("Complete the shell command.")
			}
			b.WriteString("<|im_end|>\n")
			b.WriteString("<|im_start|>assistant\n<think>\n</think>\n$ ")
			b.WriteString(sendPrefix)
			return b.String(), []string{"<|im_end|>", "\n", "```", " $ "}
		}
		b.WriteString("# Shell command autocomplete\n")
		if cmdCtx != "" {
			b.WriteString("# ")
			b.WriteString(cmdCtx)
			b.WriteString("\n")
		}
		b.WriteString("$ git status -sb\n$ chezmoi diff\n$ kubectl get pods -A\n$ ")
		b.WriteString(sendPrefix)
		return b.String(), []string{"\n", "<|im_end|>", "```", " $ "}
	}

	sysHeader := formatSuggestSystemHeader(hot)

	turns := hot.turns
	if len(turns) == 0 {
		turns = []suggestTurn{
			{role: "user", text: "Tell me what changed on this branch"},
			{role: "assistant", text: "Checking the latest commits on this branch."},
			{role: "user", text: "check the pod logs in the ai namespace"},
			{role: "assistant", text: "Fetching pod logs in the ai namespace."},
			{role: "user", text: "why is the ingress returning 502"},
			{role: "assistant", text: "Inspecting ingress routes and upstream pods."},
		}
	}

	if isChatMLModel(model) {
		b.WriteString("<|im_start|>system\n")
		b.WriteString(sysHeader)
		b.WriteString("<|im_end|>\n")
		for _, t := range turns {
			if t.role == "assistant" {
				b.WriteString("<|im_start|>assistant\n<think>\n</think>\n")
				b.WriteString(t.text)
				b.WriteString("<|im_end|>\n")
			} else {
				b.WriteString("<|im_start|>user\n")
				b.WriteString(t.text)
				b.WriteString("<|im_end|>\n")
			}
		}
		b.WriteString("<|im_start|>user\n")
		b.WriteString(sendPrefix)
		return b.String(), []string{"<|im_end|>", "\n"}
	}

	b.WriteString("System: ")
	b.WriteString(sysHeader)
	b.WriteString("\n")
	for _, t := range turns {
		if t.role == "assistant" {
			b.WriteString("Assistant: ")
		} else {
			b.WriteString("User: ")
		}
		b.WriteString(t.text)
		b.WriteString("\n")
	}
	b.WriteString("User: ")
	b.WriteString(sendPrefix)
	return b.String(), []string{"\n", "User:", "Assistant:"}
}

// cleanRawSuggestSuffix processes raw /v1/completions output with BPE trailing-space handling,
// sentence-boundary trimming, and incomplete trailing-word removal when hitting max_tokens.
func cleanRawSuggestSuffix(text, finishReason string, hadTrailingSpace bool) string {
	return cleanRawSuggestSuffixForMode(text, finishReason, "normal", hadTrailingSpace)
}

func cleanRawSuggestSuffixForMode(text, finishReason, mode string, hadTrailingSpace bool) string {
	s := thinkBlockRe.ReplaceAllString(text, "")
	s = thinkOpenRe.ReplaceAllString(s, "")
	s = chatMLTagRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")

	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		s = s[:idx]
	}
	if strings.TrimSpace(s) == "" {
		return ""
	}

	// BPE trailing-space rule:
	// - When user already typed a trailing space, accept ONLY continuations starting with a space
	//   and strip that single leading space (discarding punctuation or mid-word suffixes).
	// - When user did NOT type a trailing space, preserve natural leading space, comma, or mid-word letters.
	if hadTrailingSpace {
		if !strings.HasPrefix(s, " ") {
			return ""
		}
		s = strings.TrimPrefix(s, " ")
		if strings.TrimSpace(s) == "" {
			return ""
		}
	}

	isCmd := normalizeSuggestMode(mode) == "command"

	// Trim cleanly right after the first complete sentence for prose modes.
	if !isCmd {
		s = trimAfterFirstSentence(s, 12)
	}

	// If max_tokens cut off mid-word or mid-phrase (finish_reason == "length"),
	// trim any chopped trailing word and (for prose) dangling trailing stopwords.
	if strings.EqualFold(strings.TrimSpace(finishReason), "length") {
		s = trimIncompleteTrailingWord(s)
		if !isCmd {
			s = trimDanglingStopwords(s)
		}
	}

	s = strings.TrimRight(s, " \t")
	if strings.TrimSpace(s) == "" {
		return ""
	}
	if r := []rune(s); len(r) > suggestMaxChars {
		s = trimIncompleteTrailingWord(string(r[:suggestMaxChars]))
		if !isCmd {
			s = trimDanglingStopwords(s)
		}
		s = strings.TrimRight(s, " \t")
	}
	return s
}

func trimAfterFirstSentence(s string, minChars int) string {
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '.' && runes[i] != '?' && runes[i] != '!' {
			continue
		}
		// Only treat as a sentence boundary when followed by whitespace and additional non-space text.
		if i+1 < len(runes) && unicode.IsSpace(runes[i+1]) && strings.TrimSpace(string(runes[i+1:])) != "" {
			first := string(runes[:i+1])
			if len([]rune(strings.TrimSpace(first))) >= minChars {
				return first
			}
		}
	}
	return s
}

func trimIncompleteTrailingWord(s string) string {
	if s == "" {
		return ""
	}
	runes := []rune(s)
	last := runes[len(runes)-1]
	// Keep intact if already ending on whitespace or terminal/clause punctuation.
	if unicode.IsSpace(last) || strings.ContainsRune(".?!,:;)]}\"'", last) {
		return strings.TrimRight(s, " \t")
	}
	if idx := strings.LastIndexAny(s, " \t"); idx > 0 {
		return strings.TrimRight(s[:idx], " \t")
	}
	return strings.TrimRight(s, " \t")
}

// trimDanglingStopwords removes trailing articles, prepositions, and conjunctions when max_tokens
// cuts a completion short, preserving any intentional leading space.
func trimDanglingStopwords(s string) string {
	if s == "" {
		return ""
	}
	trimmedRight := strings.TrimRight(s, " \t")
	if trimmedRight == "" {
		return ""
	}
	leadLen := len(trimmedRight) - len(strings.TrimLeft(trimmedRight, " \t"))
	lead := trimmedRight[:leadLen]
	body := trimmedRight[leadLen:]

	for body != "" {
		runes := []rune(body)
		last := runes[len(runes)-1]
		if strings.ContainsRune(".?!)]}\"'", last) {
			break
		}
		lastIdx := strings.LastIndexAny(body, " \t")
		var word string
		if lastIdx >= 0 {
			word = body[lastIdx+1:]
		} else {
			word = body
		}
		cleanWord := strings.ToLower(strings.TrimRight(word, ",:;"))
		if !danglingStopwords[cleanWord] {
			break
		}
		if lastIdx < 0 {
			return ""
		}
		body = strings.TrimRight(body[:lastIdx], " \t")
	}
	if strings.TrimSpace(body) == "" {
		return ""
	}
	return lead + body
}

// buildSuggestChatSystemPrompt builds the fallback system prompt when /v1/completions returns 404/405/501
// or when targeting Anthropic models directly via /v1/chat/completions.
func buildSuggestChatSystemPrompt(hot suggestHotContext) string {
	var b strings.Builder
	switch hot.mode {
	case "command":
		b.WriteString("/no_think Inline autocomplete for a local shell command composer. Continue the unfinished shell command Input from its exact final character with the most common runnable command continuation. Output ONLY the missing continuation (single line, no <placeholder> tokens, no quotes, no explanation).\n")
		b.WriteString("Examples:\nInput: g\nOutput: it status -sb\nInput: c\nOutput: hezmoi diff\nInput: kubectl get p\nOutput: ods -A\n")
	case "question":
		b.WriteString("/no_think Inline autocomplete for a quick side question about the recent reply. Continue the unfinished Input from its exact final character. Never answer the question, never repeat Input, and output ONLY the missing continuation (3 to 12 words, single line, no quotes).\n")
		b.WriteString("Examples:\nInput: T\nOutput: ell me what changed on this branch\nInput: c\nOutput: heck the pod logs in the ai namespace\nInput: why is the ingress \nOutput: returning 502\n")
	default:
		b.WriteString("/no_think Inline autocomplete for a chat composer. Continue the unfinished Input from its exact final character. Never answer the prompt, never repeat Input, and output ONLY the missing continuation (3 to 12 words, single line, no quotes).\n")
		b.WriteString("Examples:\nInput: T\nOutput: ell me what changed on this branch\nInput: c\nOutput: heck the pod logs in the ai namespace\nInput: why is the ingress \nOutput: returning 502\n")
	}
	b.WriteString("Word-boundary rule: if Input ends mid-word, return only the remaining letters of that word plus next words. If Input ends on a complete word with no trailing space, start Output with a single leading space when continuing with a new word, or start directly with punctuation when continuing with punctuation.\n")
	if hot.projectID != "" {
		b.WriteString("Project: ")
		b.WriteString(truncateRunes(hot.projectID, 48))
		b.WriteString("\n")
	}
	if hot.mode != "command" {
		if hot.state != "" {
			b.WriteString("Project state: ")
			b.WriteString(hot.state)
			b.WriteString("\n")
		}
		if hot.nextAction != "" {
			b.WriteString("Next action: ")
			b.WriteString(hot.nextAction)
			b.WriteString("\n")
		}
		if len(hot.claims) > 0 {
			b.WriteString("Brain: ")
			b.WriteString(strings.Join(hot.claims, " | "))
			b.WriteString("\n")
		}
	}
	if hot.localDir != "" {
		b.WriteString("Workspace: ")
		b.WriteString(hot.localDir)
		if hot.gitBranch != "" {
			b.WriteString(" (branch ")
			b.WriteString(hot.gitBranch)
			b.WriteString(")")
		}
		b.WriteString("\n")
	} else if hot.gitBranch != "" {
		b.WriteString("Branch: ")
		b.WriteString(hot.gitBranch)
		b.WriteString("\n")
	}
	if len(hot.recentFiles) > 0 {
		b.WriteString("Recent files: ")
		b.WriteString(strings.Join(hot.recentFiles, ", "))
		b.WriteString("\n")
	}
	if hot.lastLocalCmd != "" {
		b.WriteString("Last command: ")
		b.WriteString(hot.lastLocalCmd)
		b.WriteString("\n")
	}
	if hot.mode != "command" && len(hot.turns) > 0 {
		b.WriteString("Recent conversation:\n")
		for _, t := range hot.turns {
			if t.role == "assistant" {
				b.WriteString("Assistant: ")
			} else {
				b.WriteString("User: ")
			}
			b.WriteString(t.text)
			b.WriteString("\n")
		}
	}
	if hot.mode != "command" && len(hot.inboxTitles) > 0 {
		b.WriteString("Inbox: ")
		b.WriteString(strings.Join(hot.inboxTitles, " | "))
		b.WriteString("\n")
	}
	return b.String()
}

// cleanSuggestSuffix cleans responses on the fallback /v1/chat/completions path.
func cleanSuggestSuffix(prefix, raw string) string {
	s := thinkBlockRe.ReplaceAllString(raw, "")
	s = thinkOpenRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")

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
		if strings.HasPrefix(s, " ") {
			s = s[1:]
		}
	}

	rawHadLeadingSpace := len(s) > 0 && (s[0] == ' ' || s[0] == '\t')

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

	activePrefix := prefix
	if idx := strings.LastIndex(prefix, "\n"); idx >= 0 {
		activePrefix = prefix[idx+1:]
	}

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
		s = strings.TrimLeft(s, " \t")
		pFields := strings.Fields(activePrefix)
		sFields := strings.Fields(s)
		if len(pFields) > 0 && len(sFields) > 1 && strings.EqualFold(pFields[len(pFields)-1], sFields[0]) {
			s = strings.TrimLeft(s[len(sFields[0]):], " \t")
		}
	} else if !strippedPrefix && lastTok != "" && !rawHadLeadingSpace {
		sTrim := strings.TrimLeft(s, " \t")
		if strings.HasPrefix(strings.ToLower(sTrim), strings.ToLower(lastTok)) && len(sTrim) > len(lastTok) {
			s = sTrim[len(lastTok):]
			strippedPartialWord = true
		}
	}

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
