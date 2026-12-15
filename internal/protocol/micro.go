package protocol

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/localai"
)

const (
	microClassifyTimeout = 1800 * time.Millisecond
	microTriageTimeout   = 2200 * time.Millisecond
	microTitleTimeout    = 2000 * time.Millisecond
)

func (s *Server) resolveMicroTaskAdapter(ctx context.Context) (*engine.APIAdapter, []string) {
	if s.Router == nil || s.Engines == nil {
		return nil, nil
	}
	dec := s.Router.ResolveMicroTask(ctx)
	if dec.Reason != "micro-task" || strings.TrimSpace(dec.Model) == "" {
		return nil, nil
	}
	rawAdapter, err := s.Engines.Get("api")
	if err != nil {
		return nil, nil
	}
	apiAdapter, ok := rawAdapter.(*engine.APIAdapter)
	if !ok || apiAdapter == nil {
		return nil, nil
	}
	candidates := []string{strings.TrimSpace(dec.Model)}
	if fb := strings.TrimSpace(s.Router.RolesConfig().MicroTaskFallback); fb != "" && fb != candidates[0] {
		candidates = append(candidates, fb)
	}
	return apiAdapter, candidates
}

func (s *Server) runMicroCompletion(ctx context.Context, sysPrompt, userPrompt string, maxTokens int, temp float64, timeout time.Duration) (string, string) {
	apiAdapter, candidates := s.resolveMicroTaskAdapter(ctx)
	if apiAdapter == nil || len(candidates) == 0 {
		return "", ""
	}
	for _, model := range candidates {
		if !apiAdapter.CanRoute(model) {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, timeout)
		raw, err := apiAdapter.CompleteSuggest(callCtx, model, sysPrompt, userPrompt, maxTokens, temp)
		cancel()
		if err == nil && strings.TrimSpace(raw) != "" {
			cleaned := thinkBlockRe.ReplaceAllString(raw, "")
			cleaned = thinkOpenRe.ReplaceAllString(cleaned, "")
			cleaned = strings.TrimSpace(cleaned)
			if cleaned != "" {
				return cleaned, model
			}
		}
	}
	return "", ""
}

// handleMicroClassifyCmd classifies a shell command into read-only, mutating, or destructive with a <=6 word gloss.
func (s *Server) handleMicroClassifyCmd(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Command string `json:"command"`
		Cwd     string `json:"cwd"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	cmd := strings.TrimSpace(req.Command)
	if cmd == "" {
		writeJSON(w, http.StatusOK, map[string]any{"risk": string(localai.RiskReadOnly), "gloss": "empty command"})
		return
	}
	fast, auth := localai.ClassifyCommandFast(cmd)
	if auth {
		writeJSON(w, http.StatusOK, map[string]any{"risk": string(fast.Risk), "gloss": fast.Gloss})
		return
	}

	sys := `/no_think Classify the shell command safety risk. Output strict JSON only: {"risk":"read-only|mutating|destructive","gloss":"<=6 word plain English gloss"}.`
	user := "Directory: " + truncateRunes(collapseSingleLine(req.Cwd), 80) + "\nCommand: " + truncateRunes(cmd, 300)
	raw, model := s.runMicroCompletion(r.Context(), sys, user, 48, 0.0, microClassifyTimeout)
	if raw != "" {
		if parsed, ok := parseMicroRiskJSON(raw); ok {
			if fast.Risk == localai.RiskDestructive {
				parsed.Risk = localai.RiskDestructive
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"risk":  string(parsed.Risk),
				"gloss": parsed.Gloss,
				"model": model,
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"risk": string(fast.Risk), "gloss": fast.Gloss})
}

func parseMicroRiskJSON(raw string) (localai.CommandRisk, bool) {
	start := strings.IndexByte(raw, '{')
	end := strings.LastIndexByte(raw, '}')
	if start < 0 || end <= start {
		return localai.CommandRisk{}, false
	}
	var obj struct {
		Risk  string `json:"risk"`
		Gloss string `json:"gloss"`
	}
	if err := json.Unmarshal([]byte(raw[start:end+1]), &obj); err != nil {
		return localai.CommandRisk{}, false
	}
	gloss := localai.SanitizeCommandGloss(obj.Gloss)
	if gloss == "" {
		return localai.CommandRisk{}, false
	}
	return localai.CommandRisk{
		Risk:  localai.NormalizeRiskLevel(obj.Risk),
		Gloss: gloss,
	}, true
}

// handleMicroTriageOutput summarizes a failed command's root cause in <=12 words.
func (s *Server) handleMicroTriageOutput(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Command  string `json:"command"`
		ExitCode int    `json:"exit_code"`
		Output   string `json:"output"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	out := strings.TrimSpace(req.Output)
	if out == "" {
		writeJSON(w, http.StatusOK, map[string]any{"summary": ""})
		return
	}
	if r := []rune(out); len(r) > 2000 {
		out = string(r[len(r)-2000:])
	}

	sys := `/no_think Summarize the exact root cause of this failed shell command in 12 words or fewer. Cite file:line or error symbol if present. Output ONLY the plain single-line summary with no quotes or markdown.`
	user := "Command: " + truncateRunes(collapseSingleLine(req.Command), 160) + "\nOutput:\n" + out
	raw, model := s.runMicroCompletion(r.Context(), sys, user, 36, 0.0, microTriageTimeout)
	if clean := localai.SanitizeTriageSummary(raw); clean != "" {
		writeJSON(w, http.StatusOK, map[string]any{"summary": clean, "model": model})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"summary": localai.DeterministicTriageOutput(out)})
}

// handleMicroTabTitle produces a concise 2-4 word terminal tab title for the active exchange.
func (s *Server) handleMicroTabTitle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Prompt       string `json:"prompt"`
		ReplySnippet string `json:"reply_snippet"`
		Project      string `json:"project"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	prompt := truncateRunes(collapseSingleLine(req.Prompt), 240)
	reply := truncateRunes(collapseSingleLine(req.ReplySnippet), 320)
	if prompt == "" && reply == "" {
		writeJSON(w, http.StatusOK, map[string]any{"title": ""})
		return
	}

	sys := `/no_think Write a concise 2 to 4 word terminal tab title for this engineering exchange. Output ONLY the title with no quotes, no punctuation, and no markdown.`
	user := "Project: " + truncateRunes(collapseSingleLine(req.Project), 48) + "\nUser: " + prompt + "\nReply: " + reply
	raw, model := s.runMicroCompletion(r.Context(), sys, user, 16, 0.1, microTitleTimeout)
	title := localai.SanitizeTabTitle(raw)
	writeJSON(w, http.StatusOK, map[string]any{"title": title, "model": model})
}
