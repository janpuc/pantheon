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

	"github.com/janpuc/pantheon/internal/modelinfo"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/localai"
)

const (
	suggestTimeout        = 2500 * time.Millisecond
	microClassifyTimeout  = 1800 * time.Millisecond
	microTriageTimeout    = 2200 * time.Millisecond
	microTitleTimeout     = 2000 * time.Millisecond
	suggestMaxTokens      = 16
	suggestTemperature    = 0.1
	suggestMaxChars       = 140
	suggestMaxPrefixChars = 2000
)

func wordSet(words string) map[string]bool {
	m := make(map[string]bool)
	for _, w := range strings.Fields(words) {
		m[w] = true
	}
	return m
}

var (
	thinkBlockRe            = regexp.MustCompile(`(?is)<think>.*?</think>`)
	thinkOpenRe             = regexp.MustCompile(`(?is)<think>.*$`)
	chatMLTagRe             = regexp.MustCompile(`<\|im_(?:start|end)\|>`)
	suggestLabelRe          = regexp.MustCompile(`(?i)^\s*(output|continuation|completion|suffix)\s*:`)
	danglingStopwords       = wordSet("a an the to of in on for with and or by at as from that which")
	commonLeadingWords      = wordSet("a about after again all also an and are as at be because before between but by can check could do does for from get has have how if in into is it just make more not now of on or out please run see set should show so still than that the their them then there these this to up update use using via was we were what when where which while why will with without would you")
	shortInflectionSuffixes = wordSet("s es ed d ing er ers est ly tion ation sion ment ness ity al ic ous ive able ible ful less ize ise ized izing y ies ied")
)

func stripThinkTags(s string) string {
	return thinkOpenRe.ReplaceAllString(thinkBlockRe.ReplaceAllString(s, ""), "")
}

func cleanLine(s string, limit int) string {
	return truncateRunes(strings.Join(strings.Fields(s), " "), limit)
}

func collectClean[T any](items []T, maxItems, maxChars int, extract func(T) string) []string {
	var out []string
	for _, it := range items {
		if len(out) >= maxItems {
			break
		}
		if s := cleanLine(extract(it), maxChars); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// --- Micro-task LLM runner and handlers ---

func (s *Server) forEachMicroModel(ctx context.Context, timeout time.Duration, try func(context.Context, *engine.APIAdapter, string) (string, bool)) (string, string) {
	if s.Router == nil || s.Engines == nil {
		return "", ""
	}
	dec := s.Router.ResolveMicroTask(ctx)
	if dec.Reason != "micro-task" || strings.TrimSpace(dec.Model) == "" {
		return "", ""
	}
	rawAdapter, err := s.Engines.Get("api")
	apiAdapter, ok := rawAdapter.(*engine.APIAdapter)
	if err != nil || !ok || apiAdapter == nil {
		return "", ""
	}
	candidates := []string{strings.TrimSpace(dec.Model)}
	if fb := strings.TrimSpace(s.Router.RolesConfig().MicroTaskFallback); fb != "" && fb != candidates[0] {
		candidates = append(candidates, fb)
	}
	ctx = engine.WithProviderSession(ctx, brain.NewID())
	for _, model := range candidates {
		if !apiAdapter.CanRoute(model) {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, timeout)
		res, ok := try(callCtx, apiAdapter, model)
		cancel()
		if ok {
			return res, model
		}
	}
	return "", ""
}

func (s *Server) runMicroCompletion(ctx context.Context, sysPrompt, userPrompt string, maxTokens int, temp float64, timeout time.Duration) (string, string) {
	return s.forEachMicroModel(ctx, timeout, func(cctx context.Context, ad *engine.APIAdapter, model string) (string, bool) {
		raw, err := ad.CompleteSuggest(cctx, model, sysPrompt, userPrompt, maxTokens, temp)
		if err != nil {
			return "", false
		}
		cleaned := strings.TrimSpace(stripThinkTags(raw))
		return cleaned, cleaned != ""
	})
}

func (s *Server) handleMicroClassifyCmd() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Command string `json:"command"`
		Cwd     string `json:"cwd"`
	}) (any, error) {
		cmd := strings.TrimSpace(req.Command)
		if cmd == "" {
			return map[string]any{"risk": string(localai.RiskReadOnly), "gloss": "empty command"}, nil
		}
		fast, auth := localai.ClassifyCommandFast(cmd)
		if !auth {
			const sys = `/no_think Classify the shell command safety risk. Output strict JSON only: {"risk":"read-only|mutating|destructive","gloss":"<=6 word plain English gloss"}.`
			if raw, model := s.runMicroCompletion(r.Context(), sys, "Directory: "+cleanLine(req.Cwd, 80)+"\nCommand: "+truncateRunes(cmd, 300), 48, 0.0, microClassifyTimeout); raw != "" {
				if start, end := strings.IndexByte(raw, '{'), strings.LastIndexByte(raw, '}'); start >= 0 && end > start {
					var obj struct{ Risk, Gloss string }
					if json.Unmarshal([]byte(raw[start:end+1]), &obj) == nil {
						if gloss := localai.SanitizeCommandGloss(obj.Gloss); gloss != "" {
							risk := localai.NormalizeRiskLevel(obj.Risk)
							if fast.Risk == localai.RiskDestructive {
								risk = localai.RiskDestructive
							}
							return map[string]any{"risk": string(risk), "gloss": gloss, "model": model}, nil
						}
					}
				}
			}
		}
		return map[string]any{"risk": string(fast.Risk), "gloss": fast.Gloss}, nil
	})
}

func (s *Server) handleMicroTriageOutput() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Command  string `json:"command"`
		ExitCode int    `json:"exit_code"`
		Output   string `json:"output"`
	}) (any, error) {
		out := strings.TrimSpace(req.Output)
		if out == "" {
			return map[string]any{"summary": ""}, nil
		}
		if runes := []rune(out); len(runes) > 2000 {
			out = string(runes[len(runes)-2000:])
		}
		const sys = `/no_think Summarize the exact root cause of this failed shell command in 12 words or fewer. Cite file:line or error symbol if present. Output ONLY the plain single-line summary with no quotes or markdown.`
		raw, model := s.runMicroCompletion(r.Context(), sys, "Command: "+cleanLine(req.Command, 160)+"\nOutput:\n"+out, 36, 0.0, microTriageTimeout)
		if clean := localai.SanitizeTriageSummary(raw); clean != "" {
			return map[string]any{"summary": clean, "model": model}, nil
		}
		return map[string]any{"summary": localai.DeterministicTriageOutput(out)}, nil
	})
}

func (s *Server) handleMicroTabTitle() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Prompt       string `json:"prompt"`
		ReplySnippet string `json:"reply_snippet"`
		Project      string `json:"project"`
	}) (any, error) {
		prompt, reply := cleanLine(req.Prompt, 240), cleanLine(req.ReplySnippet, 320)
		if prompt == "" && reply == "" {
			return map[string]any{"title": ""}, nil
		}
		const sys = `/no_think Write a concise 2 to 4 word terminal tab title for this engineering exchange. Output ONLY the title with no quotes, no punctuation, and no markdown.`
		raw, model := s.runMicroCompletion(r.Context(), sys, "Project: "+cleanLine(req.Project, 48)+"\nUser: "+prompt+"\nReply: "+reply, 16, 0.1, microTitleTimeout)
		return map[string]any{"title": localai.SanitizeTabTitle(raw), "model": model}, nil
	})
}

// --- Ghost-text stream completion ---

type suggestTurn struct{ role, text string }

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
	projectID, mode, state, nextAction, localDir, gitBranch, lastLocalCmd string
	claims, recentFiles, inboxTitles                                      []string
	turns                                                                 []suggestTurn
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

func (s *Server) handleSuggestStream() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req suggestRequest) (any, error) {
		hotCtx, hotCancel := context.WithTimeout(r.Context(), suggestTimeout)
		defer hotCancel()
		if normalizeSuggestMode(req.Mode) == "next_step" {
			return s.suggestNextStep(r.Context(), s.collectSuggestContext(hotCtx, req), req.Prefix), nil
		}
		prefix := req.Prefix
		if pr := []rune(prefix); len(pr) > suggestMaxPrefixChars {
			prefix = string(pr[len(pr)-suggestMaxPrefixChars:])
		}
		hadTrailingSpace, sendPrefix := strings.HasSuffix(prefix, " "), strings.TrimRight(prefix, " ")
		if trimmed := strings.TrimSpace(sendPrefix); trimmed == "" || strings.HasPrefix(trimmed, "/") {
			return map[string]any{"suffix": ""}, nil
		}
		hot := s.collectSuggestContext(hotCtx, req)
		suffix, model := s.forEachMicroModel(r.Context(), suggestTimeout, func(cctx context.Context, ad *engine.APIAdapter, m string) (string, bool) {
			suf, err := s.runSuggestCandidate(cctx, ad, m, hot, prefix, sendPrefix, hadTrailingSpace)
			return suf, err == nil
		})
		if model != "" {
			return map[string]any{"suffix": suffix, "model": model}, nil
		}
		return map[string]any{"suffix": ""}, nil
	})
}

func (s *Server) suggestNextStep(ctx context.Context, hot suggestHotContext, prefix string) map[string]any {
	var parts []string
	for _, kv := range [][2]string{{"Project", hot.projectID}, {"Workspace", hot.localDir}, {"Last command", hot.lastLocalCmd}} {
		if kv[1] != "" {
			parts = append(parts, kv[0]+": "+kv[1])
		}
	}
	if len(hot.turns) > 0 {
		last := hot.turns[len(hot.turns)-1]
		parts = append(parts, "Latest "+last.role+": "+last.text)
	}
	if c := cleanLine(prefix, 300); c != "" {
		parts = append(parts, "Context: "+c)
	}
	if len(parts) == 0 {
		return map[string]any{"suffix": ""}
	}
	const sys = `/no_think Suggest ONE concise 2 to 5 word follow-up action the developer will likely type next (such as "run go test", "commit and push", or "check pod logs"). Output ONLY the short lowercase action with no quotes, punctuation, or explanation.`
	raw, model := s.runMicroCompletion(ctx, sys, strings.Join(parts, "\n"), 16, 0.1, suggestTimeout)
	return map[string]any{"suffix": localai.SanitizeNextStep(raw), "model": model}
}

func (s *Server) runSuggestCandidate(ctx context.Context, apiAdapter *engine.APIAdapter, model string, hot suggestHotContext, prefix, sendPrefix string, hadTrailingSpace bool) (string, error) {
	temp := suggestTemperature
	if hot.mode == "command" {
		temp = 0.0
	}
	if lm := strings.ToLower(strings.TrimSpace(model)); strings.HasPrefix(lm, "local/") || strings.HasPrefix(lm, "ollama/") {
		rawPrompt, stops := buildSuggestRawPrompt(model, hot, sendPrefix)
		if rawRes, rawErr := apiAdapter.CompleteRaw(ctx, model, rawPrompt, suggestMaxTokens, temp, stops); rawErr == nil {
			return localai.SanitizeGhostSuffix(prefix, cleanRawSuggestSuffixForMode(rawRes.Text, rawRes.FinishReason, hot.mode, hadTrailingSpace)), nil
		} else if !errors.Is(rawErr, engine.ErrCompletionsUnsupported) {
			return "", rawErr
		}
	}
	chatRaw, chatErr := apiAdapter.CompleteSuggest(ctx, model, buildSuggestChatSystemPrompt(hot), "Input: "+prefix+"\nOutput:", suggestMaxTokens, temp)
	if chatErr != nil {
		return "", chatErr
	}
	return localai.SanitizeGhostSuffix(prefix, cleanSuggestSuffix(prefix, chatRaw)), nil
}

func (s *Server) collectSuggestContext(ctx context.Context, req suggestRequest) suggestHotContext {
	projectID := strings.TrimSpace(req.ProjectID)
	hot := suggestHotContext{
		projectID: projectID, mode: normalizeSuggestMode(req.Mode),
		localDir: cleanLine(req.LocalDir, 64), gitBranch: cleanLine(req.GitBranch, 48), lastLocalCmd: cleanLine(req.LastLocalCmd, 220),
		recentFiles: collectClean(req.RecentFiles, 6, 64, func(f string) string { return f }),
	}
	if s.Brain == nil || s.Brain.Store == nil || hot.mode == "command" {
		return hot
	}
	if projectID != "" {
		if proj, err := s.Brain.Store.GetProject(ctx, projectID); err == nil && proj != nil && proj.Resume != nil {
			hot.state, hot.nextAction = cleanLine(proj.Resume.CurrentState, 180), cleanLine(proj.Resume.NextSuggestedAction, 160)
		}
		if claims, err := s.Brain.Store.ListClaims(ctx, "project:"+projectID, true); err == nil {
			hot.claims = collectClean(claims, 3, 120, func(c brain.Claim) string { return c.Statement })
		}
	}
	if events, err := s.Brain.Store.ListEvents(ctx, projectID, 30); err == nil {
		var turns []suggestTurn
		for _, ev := range events {
			if role, txt, ok := extractChatEvent(ev); ok {
				if flat := strings.Join(strings.Fields(txt), " "); flat != "" {
					turns = append(turns, suggestTurn{role, flat})
				}
			}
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
	if cards, err := s.Brain.Store.ListInboxTasks(ctx, false); err == nil {
		hot.inboxTitles = collectClean(cards, 3, 48, func(t brain.Task) string { return t.Title })
	}
	return hot
}

func formatHotContextFields(hot suggestHotContext, includeProse, withPeriod bool) []string {
	dot, stateLbl, inboxLbl := "", "Project state: ", "Inbox: "
	if withPeriod {
		dot, stateLbl, inboxLbl = ".", "State: ", "Open inbox: "
	}
	var parts []string
	add := func(prefix, val, suffix string) {
		if val != "" {
			parts = append(parts, prefix+val+suffix)
		}
	}
	add("Project: ", truncateRunes(hot.projectID, 48), dot)
	if includeProse {
		add(stateLbl, hot.state, "")
		add("Next action: ", hot.nextAction, "")
		add("Brain: ", strings.Join(hot.claims, " | "), "")
	}
	if hot.localDir != "" {
		ws := hot.localDir
		if hot.gitBranch != "" {
			ws += " (branch " + hot.gitBranch + ")"
		}
		add("Workspace: ", ws, dot)
	} else {
		add("Branch: ", hot.gitBranch, dot)
	}
	add("Recent files: ", strings.Join(hot.recentFiles, ", "), dot)
	add("Last command: ", hot.lastLocalCmd, "")
	if includeProse {
		add(inboxLbl, strings.Join(hot.inboxTitles, " | "), "")
	}
	return parts
}

func writeFormattedTurns(b *strings.Builder, turns []suggestTurn, chatML bool) {
	for _, t := range turns {
		if chatML {
			if t.role == "assistant" {
				b.WriteString("<|im_start|>assistant\n<think>\n</think>\n" + t.text + "<|im_end|>\n")
			} else {
				b.WriteString("<|im_start|>user\n" + t.text + "<|im_end|>\n")
			}
		} else if t.role == "assistant" {
			b.WriteString("Assistant: " + t.text + "\n")
		} else {
			b.WriteString("User: " + t.text + "\n")
		}
	}
}

func buildSuggestRawPrompt(model string, hot suggestHotContext, sendPrefix string) (string, []string) {
	var b strings.Builder
	chatML := modelinfo.TraitsOf(model).ChatML
	if hot.mode == "command" {
		cmdCtx := strings.Join(formatHotContextFields(hot, false, true), " ")
		if chatML {
			b.WriteString("<|im_start|>system\nYou are Pantheon, predicting concise local shell commands for the user's pinned workspace. Complete the unfinished single-line shell command after \"$ \" with one common runnable command, using no <placeholder> tokens, no explanation, and no markdown.<|im_end|>\n")
			for _, ex := range []string{"git status -sb", "chezmoi diff", "kubectl get pods -A"} {
				b.WriteString("<|im_start|>user\nComplete the shell command.<|im_end|>\n<|im_start|>assistant\n<think>\n</think>\n$ " + ex + "<|im_end|>\n")
			}
			b.WriteString("<|im_start|>user\nComplete the shell command.")
			if cmdCtx != "" {
				b.WriteString(" " + cmdCtx)
			}
			b.WriteString("<|im_end|>\n<|im_start|>assistant\n<think>\n</think>\n$ " + sendPrefix)
			return b.String(), []string{"<|im_end|>", "\n", "```", " $ "}
		}
		b.WriteString("# Shell command autocomplete\n")
		if cmdCtx != "" {
			b.WriteString("# " + cmdCtx + "\n")
		}
		b.WriteString("$ git status -sb\n$ chezmoi diff\n$ kubectl get pods -A\n$ " + sendPrefix)
		return b.String(), []string{"\n", "<|im_end|>", "```", " $ "}
	}
	intro := "You are Pantheon, a helpful engineering assistant."
	if hot.mode == "question" {
		intro += " The user is writing a quick side question about the recent reply."
	}
	sysHeader, turns := strings.Join(append([]string{intro}, formatHotContextFields(hot, true, true)...), " "), hot.turns
	if len(turns) == 0 {
		turns = []suggestTurn{
			{"user", "Tell me what changed on this branch"}, {"assistant", "Checking the latest commits on this branch."},
			{"user", "check the pod logs in the ai namespace"}, {"assistant", "Fetching pod logs in the ai namespace."},
			{"user", "why is the ingress returning 502"}, {"assistant", "Inspecting ingress routes and upstream pods."},
		}
	}
	if chatML {
		b.WriteString("<|im_start|>system\n" + sysHeader + "<|im_end|>\n")
		writeFormattedTurns(&b, turns, true)
		b.WriteString("<|im_start|>user\n" + sendPrefix)
		return b.String(), []string{"<|im_end|>", "\n"}
	}
	b.WriteString("System: " + sysHeader + "\n")
	writeFormattedTurns(&b, turns, false)
	b.WriteString("User: " + sendPrefix)
	return b.String(), []string{"\n", "User:", "Assistant:"}
}

func cleanRawSuggestSuffixForMode(text, finishReason, mode string, hadTrailingSpace bool) string {
	s, _, _ := strings.Cut(strings.ReplaceAll(chatMLTagRe.ReplaceAllString(stripThinkTags(text), ""), "\r\n", "\n"), "\n")
	if strings.TrimSpace(s) == "" {
		return ""
	}
	if hadTrailingSpace {
		if !strings.HasPrefix(s, " ") {
			return ""
		}
		if s = strings.TrimPrefix(s, " "); strings.TrimSpace(s) == "" {
			return ""
		}
	}
	isCmd := normalizeSuggestMode(mode) == "command"
	if !isCmd {
		s = trimAfterFirstSentence(s, 12)
	}
	trimTail := func(in string) string {
		if r := []rune(in); len(r) > 0 && !unicode.IsSpace(r[len(r)-1]) && !strings.ContainsRune(".?!,:;)]}\"'", r[len(r)-1]) {
			if idx := strings.LastIndexAny(in, " \t"); idx > 0 {
				in = in[:idx]
			}
		}
		in = strings.TrimRight(in, " \t")
		if !isCmd {
			in = trimDanglingStopwords(in)
		}
		return in
	}
	if strings.EqualFold(strings.TrimSpace(finishReason), "length") {
		s = trimTail(s)
	}
	if s = strings.TrimRight(s, " \t"); strings.TrimSpace(s) == "" {
		return ""
	}
	if r := []rune(s); len(r) > suggestMaxChars {
		s = strings.TrimRight(trimTail(string(r[:suggestMaxChars])), " \t")
	}
	return s
}

func trimAfterFirstSentence(s string, minChars int) string {
	runes := []rune(s)
	for i := range runes {
		if strings.ContainsRune(".?!", runes[i]) && i+1 < len(runes) && unicode.IsSpace(runes[i+1]) && strings.TrimSpace(string(runes[i+1:])) != "" {
			if first := string(runes[:i+1]); len([]rune(strings.TrimSpace(first))) >= minChars {
				return first
			}
		}
	}
	return s
}

func trimDanglingStopwords(s string) string {
	tr := strings.TrimRight(s, " \t")
	leadLen := len(tr) - len(strings.TrimLeft(tr, " \t"))
	lead, body := tr[:leadLen], tr[leadLen:]
	for body != "" {
		if r := []rune(body); strings.ContainsRune(".?!)]}\"'", r[len(r)-1]) {
			break
		}
		lastIdx := strings.LastIndexAny(body, " \t")
		if !danglingStopwords[strings.ToLower(strings.TrimRight(body[lastIdx+1:], ",:;"))] {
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

func buildSuggestChatSystemPrompt(hot suggestHotContext) string {
	var b strings.Builder
	const proseExamples = "Examples:\nInput: T\nOutput: ell me what changed on this branch\nInput: c\nOutput: heck the pod logs in the ai namespace\nInput: why is the ingress \nOutput: returning 502\n"
	switch hot.mode {
	case "command":
		b.WriteString("/no_think Inline autocomplete for a local shell command composer. Continue the unfinished shell command Input from its exact final character with the most common runnable command continuation. Output ONLY the missing continuation (single line, no <placeholder> tokens, no quotes, no explanation).\nExamples:\nInput: g\nOutput: it status -sb\nInput: c\nOutput: hezmoi diff\nInput: kubectl get p\nOutput: ods -A\n")
	case "question":
		b.WriteString("/no_think Inline autocomplete for a quick side question about the recent reply. Continue the unfinished Input from its exact final character. Never answer the question, never repeat Input, and output ONLY the missing continuation (3 to 12 words, single line, no quotes).\n" + proseExamples)
	default:
		b.WriteString("/no_think Inline autocomplete for a chat composer. Continue the unfinished Input from its exact final character. Never answer the prompt, never repeat Input, and output ONLY the missing continuation (3 to 12 words, single line, no quotes).\n" + proseExamples)
	}
	b.WriteString("Word-boundary rule: if Input ends mid-word, return only the remaining letters of that word plus next words. If Input ends on a complete word with no trailing space, start Output with a single leading space when continuing with a new word, or start directly with punctuation when continuing with punctuation.\n")
	for _, line := range formatHotContextFields(hot, hot.mode != "command", false) {
		b.WriteString(line + "\n")
	}
	if hot.mode != "command" && len(hot.turns) > 0 {
		b.WriteString("Recent conversation:\n")
		writeFormattedTurns(&b, hot.turns, false)
	}
	return b.String()
}

func cleanSuggestSuffix(prefix, raw string) string {
	s := ""
	for line := range strings.SplitSeq(strings.ReplaceAll(stripThinkTags(raw), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			s = line
			break
		}
	}
	if s == "" {
		return ""
	}
	if loc := suggestLabelRe.FindStringIndex(s); loc != nil {
		s = strings.TrimPrefix(s[loc[1]:], " ")
	}
	rawHadLeadingSpace, trimmed := len(s) > 0 && (s[0] == ' ' || s[0] == '\t'), strings.TrimSpace(s)
	for _, q := range []string{"\"", "'", "`"} {
		if len(trimmed) >= 2 && strings.HasPrefix(trimmed, q) && strings.HasSuffix(trimmed, q) {
			inner := trimmed[1 : len(trimmed)-1]
			rawHadLeadingSpace = rawHadLeadingSpace || (len(inner) > 0 && (inner[0] == ' ' || inner[0] == '\t'))
			s, trimmed = inner, strings.TrimSpace(inner)
		}
	}
	if s = strings.Trim(s, "\"`"); strings.TrimSpace(s) == "" {
		return ""
	}
	activePrefix, strippedPrefix := prefix[strings.LastIndex(prefix, "\n")+1:], false
	for _, cand := range []string{prefix, strings.TrimSpace(prefix), activePrefix, strings.TrimSpace(activePrefix)} {
		if cand == "" {
			continue
		}
		lc := strings.ToLower(cand)
		for _, src := range []string{s, strings.TrimLeft(s, " \t")} {
			if strings.HasPrefix(strings.ToLower(src), lc) {
				s, strippedPrefix = src[len(cand):], true
				break
			}
		}
		if strippedPrefix {
			break
		}
	}
	pr := []rune(prefix)
	prefixEndsSpace := len(pr) > 0 && unicode.IsSpace(pr[len(pr)-1])
	prefixEndsWord := len(pr) > 0 && (unicode.IsLetter(pr[len(pr)-1]) || unicode.IsDigit(pr[len(pr)-1]))
	lastTok := activePrefix[strings.LastIndexFunc(activePrefix, unicode.IsSpace)+1:]
	strippedPartialWord := false
	if prefixEndsSpace {
		s = strings.TrimLeft(s, " \t")
		if pFields, sFields := strings.Fields(activePrefix), strings.Fields(s); len(pFields) > 0 && len(sFields) > 1 && strings.EqualFold(pFields[len(pFields)-1], sFields[0]) {
			s = strings.TrimLeft(s[len(sFields[0]):], " \t")
		}
	} else if !strippedPrefix && lastTok != "" && !rawHadLeadingSpace {
		if sTrim := strings.TrimLeft(s, " \t"); strings.HasPrefix(strings.ToLower(sTrim), strings.ToLower(lastTok)) && len(sTrim) > len(lastTok) {
			s, strippedPartialWord = sTrim[len(lastTok):], true
		}
	}
	if !prefixEndsSpace && prefixEndsWord && !strippedPartialWord && len(s) > 0 {
		if rawHadLeadingSpace || s[0] == ' ' || s[0] == '\t' {
			s = " " + strings.TrimLeft(s, " \t")
		} else if firstRune := []rune(s)[0]; unicode.IsLetter(firstRune) || unicode.IsDigit(firstRune) {
			firstWord := s
			if idx := strings.IndexFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }); idx >= 0 {
				firstWord = s[:idx]
			}
			firstWord = strings.ToLower(firstWord)
			if commonLeadingWords[firstWord] || (len([]rune(lastTok)) >= 4 && len([]rune(firstWord)) >= 2 && !shortInflectionSuffixes[firstWord]) {
				s = " " + s
			}
		}
	}
	if s = strings.TrimRight(s, " \t"); strings.TrimSpace(s) == "" {
		return ""
	}
	if r := []rune(s); len(r) > suggestMaxChars {
		s = strings.TrimRight(string(r[:suggestMaxChars]), " \t")
	}
	return s
}

func truncateRunes(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		if limit <= 1 {
			return string(r[:limit])
		}
		return string(r[:limit-1])
	}
	return s
}
