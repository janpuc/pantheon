package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
)

// AdvisorConfig bounds deterministic ask_advisor grants for one run.
type AdvisorConfig struct {
	MaxCallsPerRun            int
	MaxFrontierTokensPerRun   int
	MinQuotaPct               float64
	TurnsWithoutEditThreshold int
	SameToolErrorThreshold    int
	FailedVerifyThreshold     int
}

// DefaultAdvisorConfig returns the conservative Release 1 advisor policy.
func DefaultAdvisorConfig() AdvisorConfig {
	return AdvisorConfig{
		MaxCallsPerRun:            3,
		MaxFrontierTokensPerRun:   60000,
		MinQuotaPct:               20.0,
		TurnsWithoutEditThreshold: 6,
		SameToolErrorThreshold:    3,
		FailedVerifyThreshold:     2,
	}
}

func effectiveAdvisorConfig(cfg AdvisorConfig) AdvisorConfig {
	d := DefaultAdvisorConfig()
	if cfg.MaxCallsPerRun <= 0 {
		cfg.MaxCallsPerRun = d.MaxCallsPerRun
	}
	if cfg.MaxFrontierTokensPerRun <= 0 {
		cfg.MaxFrontierTokensPerRun = d.MaxFrontierTokensPerRun
	}
	if cfg.MinQuotaPct <= 0 {
		cfg.MinQuotaPct = d.MinQuotaPct
	}
	if cfg.TurnsWithoutEditThreshold <= 0 {
		cfg.TurnsWithoutEditThreshold = d.TurnsWithoutEditThreshold
	}
	if cfg.SameToolErrorThreshold <= 0 {
		cfg.SameToolErrorThreshold = d.SameToolErrorThreshold
	}
	if cfg.FailedVerifyThreshold <= 0 {
		cfg.FailedVerifyThreshold = d.FailedVerifyThreshold
	}
	return cfg
}

type advisorRunState struct {
	mu             sync.Mutex
	calls          int
	frontierTokens int
	seen           map[string]bool
}

func newAdvisorRunState() *advisorRunState {
	return &advisorRunState{seen: make(map[string]bool)}
}

type advisorInput struct {
	Role             string
	Kind             string
	Question         string
	Evidence         string
	Turn             int
	ReadsOrSearches  int
	Edits            int
	TurnsWithoutEdit int
	MaxSameToolError int
	FailedVerify     int
	HadFailover      bool
	HardTask         bool
}

func normalizeAdvisorQuestion(question string) string {
	q := strings.ToLower(strings.TrimSpace(question))
	q = strings.Join(strings.Fields(q), " ")
	return strings.TrimRight(q, "?.!")
}

func advisorExcerpt(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	if limit <= 0 || len(s) <= limit {
		return s
	}
	return strings.TrimSpace(s[:limit]) + " [truncated]"
}

func compactAdvisorText(s string, limit int) string {
	s = strings.TrimSpace(s)
	if limit <= 0 || len(s) <= limit {
		return s
	}
	return s[:limit]
}

func advisorEarnedNeed(in advisorInput, cfg AdvisorConfig) []string {
	var reasons []string
	if in.FailedVerify >= cfg.FailedVerifyThreshold {
		reasons = append(reasons, fmt.Sprintf("failed verification %d times", in.FailedVerify))
	}
	if in.TurnsWithoutEdit >= cfg.TurnsWithoutEditThreshold {
		reasons = append(reasons, fmt.Sprintf("%d turns without an edit", in.TurnsWithoutEdit))
	}
	if in.MaxSameToolError >= cfg.SameToolErrorThreshold {
		reasons = append(reasons, fmt.Sprintf("same tool failed %d times", in.MaxSameToolError))
	}
	if in.HadFailover {
		reasons = append(reasons, "a model failover occurred")
	}
	if in.Kind == "review" && in.Edits > 0 {
		reasons = append(reasons, "review requested after an edit")
	}
	if in.HardTask {
		reasons = append(reasons, "the task is marked hard")
	}
	return reasons
}

func (m *Manager) logAdvisorDecision(ctx context.Context, in RunInput, kind, question, decision, reason string) {
	if m.Logger != nil {
		m.Logger.Info("advisor_decision", "run_id", in.RunID, "space_id", in.ProjectID, "kind", kind, "decision", decision, "reason", reason)
	}
	if m.Brain == nil || m.Brain.Store == nil {
		return
	}
	data, err := json.Marshal(map[string]any{
		"kind":      "advisor",
		"ask_kind":  kind,
		"decision":  decision,
		"reason":    reason,
		"question":  advisorExcerpt(question, 200),
		"timestamp": time.Now().UTC(),
	})
	if err != nil {
		return
	}
	if _, err := m.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{
		SpaceID: in.ProjectID, AgentID: in.RunID, RunID: in.RunID, Kind: brain.EventAgentStep, Data: data,
	}); err != nil && m.Logger != nil {
		m.Logger.Warn("advisor decision log failed", "run_id", in.RunID, "err", err)
	}
}

// adviseAgent runs the deterministic ask_advisor arbiter, logs grant or decline, and
// returns either the decline reason or the compact frontier model response.
func (m *Manager) adviseAgent(ctx context.Context, in RunInput, a *agentConversation, kind, question, evidence string) (string, error) {
	if a == nil {
		a = &agentConversation{}
	}
	if a.advisor == nil {
		a.advisor = newAdvisorRunState()
	}
	state := a.advisor
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.seen == nil {
		state.seen = make(map[string]bool)
	}
	turnsWithoutEdit := a.turns
	if a.lastEditTurn > 0 && a.turns >= a.lastEditTurn {
		turnsWithoutEdit = a.turns - a.lastEditTurn
	}
	input := advisorInput{
		Role:             firstNonEmpty(in.Role, string(router.RoleCode)),
		Kind:             strings.ToLower(strings.TrimSpace(kind)),
		Question:         strings.TrimSpace(question),
		Evidence:         strings.TrimSpace(evidence),
		Turn:             a.turns,
		ReadsOrSearches:  a.readsOrSearches,
		Edits:            a.editCalls,
		TurnsWithoutEdit: turnsWithoutEdit,
		MaxSameToolError: a.maxSameToolError,
		FailedVerify:     a.failedVerify,
		HadFailover:      a.hadFailover,
		HardTask:         in.HardTask,
	}
	cfg := effectiveAdvisorConfig(m.AdvisorConfig)
	decline := func(reason string) (string, error) {
		m.logAdvisorDecision(ctx, in, input.Kind, input.Question, "decline", reason)
		return "Advisor declined: " + reason, nil
	}
	if input.Kind != "plan" && input.Kind != "debug" && input.Kind != "review" {
		return decline(fmt.Sprintf("unsupported kind %q, expected plan, debug or review", kind))
	}
	if input.Turn <= 1 && input.ReadsOrSearches == 0 {
		return decline("first turn before any read or search")
	}
	if input.Evidence == "" {
		return decline("empty evidence")
	}
	if input.Question == "" {
		return decline("empty question")
	}
	normalized := normalizeAdvisorQuestion(input.Question)
	if state.seen[normalized] {
		return decline("duplicate question already asked in this run")
	}
	if state.calls >= cfg.MaxCallsPerRun {
		return decline(fmt.Sprintf("per-run call ceiling reached (%d of %d)", state.calls, cfg.MaxCallsPerRun))
	}
	if state.frontierTokens >= cfg.MaxFrontierTokensPerRun {
		return decline(fmt.Sprintf("per-run frontier token ceiling reached (%d of %d)", state.frontierTokens, cfg.MaxFrontierTokensPerRun))
	}
	deepModel := ""
	if m.Router != nil {
		dec := m.Router.ResolveRole(ctx, router.RoleDeep, in.ProjectID, "", "")
		deepModel = dec.Model
		if input.Role != string(router.RoleDeep) && deepModel != "" {
			pool := m.Router.PoolForModel(deepModel)
			if q, ok := m.Router.LookupQuota(pool); ok {
				remaining, _, _ := usage.EffectiveForModel(q, deepModel, time.Now().UTC())
				if remaining < cfg.MinQuotaPct {
					return decline(fmt.Sprintf("frontier quota %.1f%% is below %.1f%% minimum", remaining, cfg.MinQuotaPct))
				}
			}
		}
	}
	earned := advisorEarnedNeed(input, cfg)
	if len(earned) == 0 {
		return decline("no earned-need condition met")
	}
	if deepModel == "" {
		return decline("no deep model is configured")
	}
	state.seen[normalized] = true
	state.calls++
	reason := "earned need: " + strings.Join(earned, ", ")
	m.logAdvisorDecision(ctx, in, input.Kind, input.Question, "grant", reason)
	systemPrompt := "You are the compact frontier advisor for a Pantheon worker. Answer only from the question and evidence. Be concise and actionable. Never assume the full transcript."
	userPrompt := fmt.Sprintf("Kind: %s\nQuestion:\n%s\n\nEvidence:\n%s", input.Kind, compactAdvisorText(input.Question, 4000), compactAdvisorText(input.Evidence, 12000))
	comp, err := m.completeForWorkflow(ctx, deepModel, string(router.RoleDeep), systemPrompt, userPrompt)
	if comp != nil {
		state.frontierTokens += comp.InputTokens + comp.OutputTokens
	}
	if err != nil {
		return "", err
	}
	answer := strings.TrimSpace(comp.Text)
	if answer == "" {
		return "", fmt.Errorf("frontier advisor returned an empty response")
	}
	return answer, nil
}
