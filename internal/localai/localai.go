package localai

import (
	"context"
	"strings"
	"unicode"
)

// RiskLevel classifies the safety impact of a shell command.
type RiskLevel string

const (
	RiskReadOnly    RiskLevel = "read-only"
	RiskMutating    RiskLevel = "mutating"
	RiskDestructive RiskLevel = "destructive"
)

// ProviderStatus reports the active local intelligence provider and platform capabilities.
type ProviderStatus struct {
	Requested       string `json:"requested"` // auto | apple | remote | off
	Active          string `json:"active"`    // apple | remote | off
	Available       bool   `json:"available"`
	NativeCompiled  bool   `json:"native_compiled"`
	AppleAvailable  bool   `json:"apple_available"`
	AppleReason     string `json:"apple_reason,omitempty"`
	VisionAvailable bool   `json:"vision_available"`
	FallbackReason  string `json:"fallback_reason,omitempty"`
}

// PrewarmRequest carries recent context to warm the local model KV cache before the user types.
type PrewarmRequest struct {
	ProjectID    string   `json:"project_id,omitempty"`
	LocalDir     string   `json:"local_dir,omitempty"`
	GitBranch    string   `json:"git_branch,omitempty"`
	RecentFiles  []string `json:"recent_files,omitempty"`
	LastReply    string   `json:"last_reply,omitempty"`
	LastLocalCmd string   `json:"last_local_cmd,omitempty"`
	OCRContext   string   `json:"ocr_context,omitempty"`
}

// CompleteRequest asks for an inline ghost-text continuation for the active composer.
type CompleteRequest struct {
	ProjectID    string   `json:"project_id,omitempty"`
	Prefix       string   `json:"prefix"`
	Mode         string   `json:"mode,omitempty"` // normal | question | command
	LocalDir     string   `json:"local_dir,omitempty"`
	GitBranch    string   `json:"git_branch,omitempty"`
	RecentFiles  []string `json:"recent_files,omitempty"`
	LastReply    string   `json:"last_reply,omitempty"`
	LastLocalCmd string   `json:"last_local_cmd,omitempty"`
	OCRContext   string   `json:"ocr_context,omitempty"`
}

// NextStepRequest asks for a 2-5 word empty-composer follow-up chip after a reply completes.
type NextStepRequest struct {
	ProjectID    string   `json:"project_id,omitempty"`
	LastPrompt   string   `json:"last_prompt,omitempty"`
	LastReply    string   `json:"last_reply,omitempty"`
	LocalDir     string   `json:"local_dir,omitempty"`
	GitBranch    string   `json:"git_branch,omitempty"`
	RecentFiles  []string `json:"recent_files,omitempty"`
	LastLocalCmd string   `json:"last_local_cmd,omitempty"`
}

// ClassifyCommandRequest asks for a risk tier and concise human gloss for a shell command.
type ClassifyCommandRequest struct {
	Command string `json:"command"`
	Cwd     string `json:"cwd,omitempty"`
}

// CommandRisk holds the risk classification and <=6 word human gloss for a shell command.
type CommandRisk struct {
	Risk          RiskLevel `json:"risk"`
	Gloss         string    `json:"gloss"`
	Authoritative bool      `json:"-"`
}

// TriageOutputRequest asks for a <=12 word root cause summary for a failed shell command.
type TriageOutputRequest struct {
	Command  string `json:"command"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output"`
}

// TabTitleRequest asks for a concise 2-4 word terminal tab title summarizing the active thread.
type TabTitleRequest struct {
	Prompt       string `json:"prompt"`
	ReplySnippet string `json:"reply_snippet"`
	Project      string `json:"project,omitempty"`
}

// Provider unifies the native Apple Neural Engine bridge and remote microTask fallback behind one Go interface.
type Provider interface {
	Name() string
	Status() ProviderStatus
	Prewarm(ctx context.Context, req PrewarmRequest)
	StreamComplete(ctx context.Context, req CompleteRequest, onDelta func(delta string)) (string, error)
	NextStep(ctx context.Context, req NextStepRequest) (string, error)
	ClassifyCommand(ctx context.Context, req ClassifyCommandRequest) (CommandRisk, error)
	TriageOutput(ctx context.Context, req TriageOutputRequest) (string, error)
	SummarizeTitle(ctx context.Context, req TabTitleRequest) (string, error)
	OCRImage(ctx context.Context, imagePath string) (string, error)
}

// RemoteClient is the transport interface implemented by internal/tui.Client for remote microTask parity.
type RemoteClient interface {
	SuggestText(ctx context.Context, req CompleteRequest) (string, error)
	SuggestNextStep(ctx context.Context, req NextStepRequest) (string, error)
	ClassifyCommandRemote(ctx context.Context, req ClassifyCommandRequest) (CommandRisk, error)
	TriageOutputRemote(ctx context.Context, req TriageOutputRequest) (string, error)
	SummarizeTitleRemote(ctx context.Context, req TabTitleRequest) (string, error)
}

// NormalizeProviderMode normalizes a provider setting into auto, apple, remote, or off.
func NormalizeProviderMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "apple", "ane", "native":
		return "apple"
	case "remote", "server":
		return "remote"
	case "off", "none", "disabled":
		return "off"
	default:
		return "auto"
	}
}

// probePlatform is a package hook defaulting to probeApplePlatform so tests can simulate Apple ANE availability transitions.
var probePlatform = probeApplePlatform

// InspectStatus probes the local platform capabilities and computes the effective provider without network calls.
func InspectStatus(requested string) ProviderStatus {
	req := NormalizeProviderMode(requested)
	nativeCompiled, appleOK, appleReason, visionOK := probePlatform()
	st := ProviderStatus{
		Requested:       req,
		NativeCompiled:  nativeCompiled,
		AppleAvailable:  appleOK,
		AppleReason:     appleReason,
		VisionAvailable: visionOK,
	}
	switch req {
	case "off":
		st.Active = "off"
		st.Available = false
	case "remote":
		st.Active = "remote"
		st.Available = true
	case "apple":
		if appleOK {
			st.Active = "apple"
			st.Available = true
		} else {
			st.Active = "remote"
			st.Available = true
			st.FallbackReason = appleReason
		}
	default: // auto
		if appleOK {
			st.Active = "apple"
			st.Available = true
		} else {
			st.Active = "remote"
			st.Available = true
			if nativeCompiled && appleReason != "" {
				st.FallbackReason = appleReason
			}
		}
	}
	return st
}

// NewProvider resolves and constructs the active Provider for requested ("auto"|"apple"|"remote"|"off").
func NewProvider(requested string, remote RemoteClient) Provider {
	st := InspectStatus(requested)
	switch st.Active {
	case "off":
		return &offProvider{status: st}
	case "apple":
		if p := newAppleProvider(st, remote); p != nil {
			return p
		}
		st.Active = "remote"
		return newRemoteProvider(st, remote)
	default:
		return newRemoteProvider(st, remote)
	}
}

type offProvider struct {
	status ProviderStatus
}

func (o *offProvider) Name() string                                                     { return "off" }
func (o *offProvider) Status() ProviderStatus                                           { return o.status }
func (o *offProvider) Prewarm(context.Context, PrewarmRequest)                          {}
func (o *offProvider) StreamComplete(context.Context, CompleteRequest, func(string)) (string, error) {
	return "", nil
}
func (o *offProvider) NextStep(context.Context, NextStepRequest) (string, error) { return "", nil }
func (o *offProvider) ClassifyCommand(_ context.Context, req ClassifyCommandRequest) (CommandRisk, error) {
	risk, _ := ClassifyCommandFast(req.Command)
	return risk, nil
}
func (o *offProvider) TriageOutput(context.Context, TriageOutputRequest) (string, error) {
	return "", nil
}
func (o *offProvider) SummarizeTitle(context.Context, TabTitleRequest) (string, error) {
	return "", nil
}
func (o *offProvider) OCRImage(context.Context, string) (string, error) { return "", nil }

// SanitizeTabTitle enforces 2-5 words, max 36 chars, zero middle dots, dashes, semicolons, ellipses, or quotes.
func SanitizeTabTitle(raw string) string {
	s := stripControlAndWrappers(raw)
	for _, bad := range []string{"·", "—", "–", ";", "…", "...", "\"", "'", "`", "*", "#"} {
		s = strings.ReplaceAll(s, bad, " ")
	}
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "Title:"), "title:"))
	words := strings.Fields(s)
	if len(words) < 2 {
		return ""
	}
	if len(words) > 5 {
		words = words[:5]
	}
	out := strings.Join(words, " ")
	out = strings.TrimRight(out, ".,:!?-")
	for len([]rune(out)) > 36 && len(words) > 2 {
		words = words[:len(words)-1]
		out = strings.TrimRight(strings.Join(words, " "), ".,:!?-")
	}
	if r := []rune(out); len(r) > 36 {
		out = strings.TrimSpace(string(r[:36]))
	}
	if len(strings.Fields(out)) < 2 {
		return ""
	}
	return out
}

// SanitizeNextStep normalizes a next-step follow-up chip to 2-5 crisp lowercase words (max 42 chars).
func SanitizeNextStep(raw string) string {
	s := stripControlAndWrappers(raw)
	for _, bad := range []string{"—", "–", ";", "…", "...", "\"", "'", "`", "*", "- ", "• "} {
		s = strings.ReplaceAll(s, bad, " ")
	}
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "Next:"), "next:"))
	words := strings.Fields(s)
	if len(words) < 2 {
		return ""
	}
	if len(words) > 5 {
		words = words[:5]
	}
	out := strings.TrimRight(strings.Join(words, " "), ".,:!?")
	if r := []rune(out); len(r) > 42 {
		out = strings.TrimSpace(string(r[:42]))
	}
	if len(strings.Fields(out)) < 2 {
		return ""
	}
	return out
}

// SanitizeTriageSummary normalizes a failed command root-cause summary to <= 12 words (max 84 chars).
func SanitizeTriageSummary(raw string) string {
	s := stripControlAndWrappers(raw)
	for _, bad := range []string{"—", "–", ";", "…", "...", "\"", "`"} {
		s = strings.ReplaceAll(s, bad, " ")
	}
	s = strings.TrimSpace(s)
	words := strings.Fields(s)
	if len(words) == 0 {
		return ""
	}
	if len(words) > 12 {
		words = words[:12]
	}
	out := strings.TrimRight(strings.Join(words, " "), ".,:")
	if r := []rune(out); len(r) > 84 {
		out = strings.TrimSpace(string(r[:84]))
	}
	return out
}

// SanitizeCommandGloss normalizes a command risk gloss to <= 6 words (max 48 chars).
func SanitizeCommandGloss(raw string) string {
	s := stripControlAndWrappers(raw)
	for _, bad := range []string{"—", "–", ";", "…", "...", "\"", "`"} {
		s = strings.ReplaceAll(s, bad, " ")
	}
	words := strings.Fields(s)
	if len(words) == 0 {
		return ""
	}
	if len(words) > 6 {
		words = words[:6]
	}
	out := strings.TrimRight(strings.Join(words, " "), ".,:")
	if r := []rune(out); len(r) > 48 {
		out = strings.TrimSpace(string(r[:48]))
	}
	return out
}

var ghostMetaBoilerplate = []string{
	"continue with",
	"next action",
	"unfinished",
	"missing suffix",
	"missing continuation",
	"prompt continuation",
	"user input",
	"inline completion",
	"autocomplete",
	"as an ai",
	"here is",
	"output:",
	"draft:",
	"continuation:",
	"completion:",
	" -> ",
	"-> \"",
	" $ ",
}

// isTrailingAllCapsAcronym reports whether prefix ends with at least 2 consecutive uppercase letters
// (such as "HT" or "SQ"), where continuing immediately with another uppercase letter is legitimate.
func isTrailingAllCapsAcronym(prefix string) bool {
	runes := []rune(prefix)
	if len(runes) < 2 {
		return false
	}
	count := 0
	for i := len(runes) - 1; i >= 0; i-- {
		r := runes[i]
		if !unicode.IsLetter(r) {
			break
		}
		if !unicode.IsUpper(r) {
			return false
		}
		count++
	}
	return count >= 2
}

// isMidWordUppercaseGlue reports whether appending suffix to prefix would glue an uppercase letter
// directly onto a non-acronym word or single letter (such as "T" + "Continue...").
func isMidWordUppercaseGlue(prefix, suffix string) bool {
	pRunes := []rune(prefix)
	sRunes := []rune(suffix)
	if len(pRunes) == 0 || len(sRunes) == 0 {
		return false
	}
	lastP := pRunes[len(pRunes)-1]
	if unicode.IsSpace(lastP) || !unicode.IsLetter(lastP) {
		return false
	}
	if !unicode.IsUpper(sRunes[0]) {
		return false
	}
	return !isTrailingAllCapsAcronym(prefix)
}

// SanitizeGhostSuffix validates and cleans a model-produced ghost-text suffix relative to prefix.
// It strips control characters, newlines, and wrapping quotes, strips multi-character echoed prefixes,
// blocks meta-boilerplate phrases, and rejects mid-word uppercase glue (e.g. "T" + "Continue...").
func SanitizeGhostSuffix(prefix, raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = s[:idx]
	}
	var cleaned strings.Builder
	cleaned.Grow(len(s))
	for _, r := range s {
		if (r < 0x20 && r != '\t') || r == 0x7f {
			continue
		}
		cleaned.WriteRune(r)
	}
	s = cleaned.String()

	rawHadLeadSpace := len(s) > 0 && (s[0] == ' ' || s[0] == '\t')
	trimmed := strings.TrimSpace(s)
	for _, q := range []string{"\"", "'", "`"} {
		if len(trimmed) >= 2 && strings.HasPrefix(trimmed, q) && strings.HasSuffix(trimmed, q) {
			inner := trimmed[1 : len(trimmed)-1]
			if len(inner) > 0 && (inner[0] == ' ' || inner[0] == '\t') {
				rawHadLeadSpace = true
			}
			s = inner
			trimmed = strings.TrimSpace(s)
		}
	}
	s = strings.Trim(s, "\"`")
	if rawHadLeadSpace && len(s) > 0 && s[0] != ' ' && s[0] != '\t' {
		s = " " + s
	}
	if strings.TrimSpace(s) == "" {
		return ""
	}

	activePrefix := prefix
	if idx := strings.LastIndex(prefix, "\n"); idx >= 0 {
		activePrefix = prefix[idx+1:]
	}
	for _, cand := range []string{prefix, activePrefix} {
		if len([]rune(strings.TrimSpace(cand))) < 2 {
			continue
		}
		lowerCand := strings.ToLower(cand)
		if strings.HasPrefix(strings.ToLower(s), lowerCand) {
			s = s[len(cand):]
			break
		}
		if !rawHadLeadSpace {
			ls := strings.TrimLeft(s, " \t")
			if strings.HasPrefix(strings.ToLower(ls), lowerCand) {
				s = ls[len(cand):]
				break
			}
		}
	}

	pRunes := []rune(prefix)
	endsSpace := len(pRunes) > 0 && unicode.IsSpace(pRunes[len(pRunes)-1])
	if endsSpace {
		s = strings.TrimLeft(s, " \t")
	}
	s = strings.TrimRight(s, " \t")
	if strings.TrimSpace(s) == "" {
		return ""
	}

	lowerS := strings.ToLower(s)
	for _, phrase := range ghostMetaBoilerplate {
		if strings.Contains(lowerS, phrase) {
			return ""
		}
	}

	if isMidWordUppercaseGlue(prefix, s) {
		return ""
	}

	// Anti-label & anti-parrot firewall for 1-2 character prefixes:
	// - Reject "Pl: ..." / "P: ..." colon label prefixes when prefix is <= 2 chars.
	// - Reject "P active claims..." broken single-letter fragments starting with whitespace
	//   unless the single character is a standalone English word ("I", "a", "A").
	trimmedPrefixRunes := []rune(strings.TrimSpace(prefix))
	if len(trimmedPrefixRunes) <= 2 && strings.HasPrefix(strings.TrimLeft(s, " \t"), ":") {
		return ""
	}
	if len(trimmedPrefixRunes) == 1 && !endsSpace && (strings.HasPrefix(s, " ") || strings.HasPrefix(s, "\t")) {
		ch := trimmedPrefixRunes[0]
		if ch != 'I' && ch != 'a' && ch != 'A' {
			return ""
		}
	}

	if r := []rune(s); len(r) > 120 {
		s = strings.TrimRight(string(r[:120]), " \t")
	}
	return s
}

// CleanCompletionSuffix cleans a model completion string relative to prefix while preserving word boundaries.
func CleanCompletionSuffix(prefix, raw string) string {
	return SanitizeGhostSuffix(prefix, raw)
}

func stripControlAndWrappers(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		// Take first non-empty line
		for _, ln := range strings.Split(s, "\n") {
			if strings.TrimSpace(ln) != "" {
				s = ln
				break
			}
		}
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
