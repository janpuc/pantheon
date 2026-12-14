package router

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
)

// First-class Pantheon v0.9 Work Roles.
const (
	RoleChat   Role = "chat"
	RoleCode   Role = "code"
	RoleFast   Role = "fast"
	RoleDeep   Role = "deep"
	RoleReview Role = "review"
)

// WorkRoles defines the canonical display order for the 5 Work Roles.
var WorkRoles = []Role{RoleChat, RoleCode, RoleFast, RoleDeep, RoleReview}

// ValidWorkRole returns true if r is one of the 5 canonical work roles.
func ValidWorkRole(r Role) bool {
	switch NormalizeRole(r) {
	case RoleChat, RoleCode, RoleFast, RoleDeep, RoleReview:
		return true
	default:
		return false
	}
}

// NormalizeRole maps legacy role names to the 5 canonical Work Roles.
func NormalizeRole(r Role) Role {
	switch Role(strings.ToLower(strings.TrimSpace(string(r)))) {
	case RoleChat:
		return RoleChat
	case RoleCode, RoleBuilder:
		return RoleCode
	case RoleFast, RoleLocalInstant, RoleBulkCompiler:
		return RoleFast
	case RoleDeep:
		return RoleDeep
	case RoleReview, RoleAdversarialReviewer:
		return RoleReview
	default:
		return Role(strings.ToLower(strings.TrimSpace(string(r))))
	}
}

// PolicyView is the resolved policy returned by GET /api/v1/policy.
type PolicyView struct {
	Scope        string   `json:"scope"`
	Role         Role     `json:"role"`
	PrimaryModel string   `json:"primary_model"`
	Fallbacks    []string `json:"fallbacks"`
	Enabled      bool     `json:"enabled"`
	IsOverride   bool     `json:"is_override"`
	Description  string   `json:"description"`
}

// EffortForRole returns the role-bound reasoning effort level (zero manual /effort UI knob):
// chat=high, code=high, fast=low, deep=max, review=high.
// Power users may optionally override per role via PANTHEON_EFFORT_<ROLE>.
func EffortForRole(r Role) string {
	norm := NormalizeRole(r)
	if envVal := strings.ToLower(strings.TrimSpace(os.Getenv("PANTHEON_EFFORT_" + strings.ToUpper(string(norm))))); envVal != "" {
		switch envVal {
		case "low", "medium", "high", "max":
			return envVal
		}
	}
	switch norm {
	case RoleFast:
		return "low"
	case RoleDeep:
		return "max"
	default:
		return "high"
	}
}

// RouteDecision captures the chosen model, tank, effort hint, and human-readable routing reason.
type RouteDecision struct {
	Role         Role        `json:"role"`
	Model        string      `json:"model"`
	Effort       string      `json:"effort,omitempty"`
	Tank         *brain.Tank `json:"tank,omitempty"`
	Reason       string      `json:"reason"`
	QuotaWarning string      `json:"quota_warning,omitempty"`
}

// Badge formats the transparent "role · model · reason" badge.
func (d RouteDecision) Badge() string {
	short := shortModelName(d.Model)
	if d.Reason == "" {
		return fmt.Sprintf("%s · %s", d.Role, short)
	}
	return fmt.Sprintf("%s · %s (%s)", d.Role, short, d.Reason)
}

func (r *Router) defaultWorkPolicies() map[Role]PolicyView {
	fg := r.ForegroundModel()
	return map[Role]PolicyView{
		RoleChat: {
			Scope:        "global",
			Role:         RoleChat,
			PrimaryModel: fg,
			Fallbacks:    []string{},
			Enabled:      true,
			Description:  "Strictly pinned foreground voice. Never silently swapped on quota.",
		},
		RoleCode: {
			Scope:        "global",
			Role:         RoleCode,
			PrimaryModel: "sub/agy/gemini-4-neon",
			Fallbacks: []string{
				"sub/codex/gpt-6.3-astra",
				"sub/claude/claude-sonnet-5-5",
				"sub/google-ai-ultra/gemini-4-neon",
				"gemini/gemini-4-neon",
				"anthropic/claude-sonnet-5-5",
				"openai/gpt-6.2-sol",
				"alibaba/deepseek-v4.1-flash",
			},
			Enabled:     true,
			Description: "Quota-aware builder. Fails over across included subscriptions when a pool reaches 90% used.",
		},
		RoleFast: {
			Scope:        "global",
			Role:         RoleFast,
			PrimaryModel: "alibaba/qwen3.8-flash",
			Fallbacks: []string{
				"sub/google-ai-ultra/gemini-3.5-flash-lite",
				"minimax/MiniMax-M3.1-Flash",
				"gemini/gemini-3.5-flash-lite",
				"opencode-go/deepseek-v4.1-flash",
				"local/qwen3-1.7b",
			},
			Enabled:     true,
			Description: "Background Sparks, RLM llm.map, titles, and Brain distillation. Cloud flash first, local fallback.",
		},
		RoleDeep: {
			Scope:        "global",
			Role:         RoleDeep,
			PrimaryModel: "sub/claude/claude-opus-5-5",
			Fallbacks: []string{
				"sub/agy/gemini-4-neon",
				"sub/codex/gpt-6.3-astra",
				"gemini/gemini-4-neon",
				"anthropic/claude-sonnet-5-5",
				"openai/gpt-6.2-sol",
			},
			Enabled:     true,
			Description: "Explicit /deep reasoning and automatic Loop-Breaker strike-2 escalation.",
		},
		RoleReview: {
			Scope:        "global",
			Role:         RoleReview,
			PrimaryModel: "sub/claude/claude-sonnet-5-5",
			Fallbacks: []string{
				"sub/codex/gpt-6.3-astra",
				"sub/agy/gemini-4-neon",
				"anthropic/claude-sonnet-5-5",
				"openai/gpt-6.2-sol",
				"gemini/gemini-4-neon",
			},
			Enabled:     false, // Strictly opt-in, OFF by default!
			Description: "Strictly opt-in cross-family blocker audit (OFF by default). Never blocks Approve & Ship.",
		},
	}
}

// EffectivePolicies returns all 5 Work Roles merged from defaults <- global DB <- project DB override.
func (r *Router) EffectivePolicies(ctx context.Context, projectID string) ([]PolicyView, error) {
	merged := r.defaultWorkPolicies()

	if r.store != nil {
		if globals, err := r.store.ListModelPolicies(ctx, "global"); err == nil {
			for _, gp := range globals {
				role := NormalizeRole(Role(gp.Role))
				cur, ok := merged[role]
				if !ok {
					continue
				}
				if gp.PrimaryModel != "" {
					cur.PrimaryModel = gp.PrimaryModel
				}
				if len(gp.Fallbacks) > 0 || role == RoleChat {
					cur.Fallbacks = gp.Fallbacks
				}
				if role == RoleReview {
					cur.Enabled = gp.Enabled
				} else {
					cur.Enabled = true
				}
				cur.Scope = "global"
				merged[role] = cur
			}
		}
		if projectID = strings.TrimSpace(projectID); projectID != "" {
			projScope := "project:" + projectID
			if overrides, err := r.store.ListModelPolicies(ctx, projScope); err == nil {
				for _, op := range overrides {
					role := NormalizeRole(Role(op.Role))
					cur, ok := merged[role]
					if !ok {
						continue
					}
					if op.PrimaryModel != "" {
						cur.PrimaryModel = op.PrimaryModel
					}
					if len(op.Fallbacks) > 0 || role == RoleChat {
						cur.Fallbacks = op.Fallbacks
					}
					if role == RoleReview {
						cur.Enabled = op.Enabled
					} else {
						cur.Enabled = true
					}
					cur.Scope = projScope
					cur.IsOverride = true
					merged[role] = cur
				}
			}
		}
	}

	out := make([]PolicyView, 0, len(WorkRoles))
	for _, role := range WorkRoles {
		p := merged[role]
		if p.Fallbacks == nil {
			p.Fallbacks = []string{}
		}
		out = append(out, p)
	}
	return out, nil
}

// SavePolicy persists a global or project-scoped policy override for one Work Role.
func (r *Router) SavePolicy(ctx context.Context, scope string, role Role, primary string, fallbacks []string, enabled bool) (*PolicyView, error) {
	normRole := NormalizeRole(role)
	if !ValidWorkRole(normRole) {
		return nil, fmt.Errorf("invalid work role %q (allowed: chat, code, fast, deep, review)", role)
	}
	scope = strings.TrimSpace(scope)
	if scope == "" {
		scope = "global"
	}
	if scope != "global" && !strings.HasPrefix(scope, "project:") {
		scope = "project:" + scope
	}
	if normRole != RoleReview {
		enabled = true
	}
	if normRole == RoleChat {
		// Chat is strictly pinned and never auto-swaps.
		fallbacks = []string{}
		if scope == "global" && strings.TrimSpace(primary) != "" {
			r.SetForegroundModel(primary)
		}
	}
	cleanFB := make([]string, 0, len(fallbacks))
	for _, m := range fallbacks {
		m = strings.TrimSpace(m)
		if m != "" && m != strings.TrimSpace(primary) {
			cleanFB = append(cleanFB, m)
		}
	}
	if r.store != nil {
		if err := r.store.UpsertModelPolicy(ctx, brain.ModelPolicy{
			Scope:        scope,
			Role:         string(normRole),
			PrimaryModel: strings.TrimSpace(primary),
			Fallbacks:    cleanFB,
			Enabled:      enabled,
		}); err != nil {
			return nil, err
		}
	}
	projID := strings.TrimPrefix(scope, "project:")
	if scope == "global" {
		projID = ""
	}
	all, err := r.EffectivePolicies(ctx, projID)
	if err != nil {
		return nil, err
	}
	for _, p := range all {
		if p.Role == normRole {
			cp := p
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("policy not found after save")
}

// ResolveRole resolves a Work Role to an exact model + tank + transparent reason string.
//   - chat: strictly pinned, NEVER silently swapped (emits QuotaWarning if tank remaining_pct <= 0)
//   - code: quota-aware failover across included subs first when any pool crosses >=90% used (remaining_pct <= 10%)
//   - fast: prioritizes fast cloud flash/flat models ahead of local/qwen3-1.7b
//   - deep: explicit /deep or Loop-Breaker strike-2 escalation
//   - review: cross-family blocker audit avoiding avoidModel's family
func (r *Router) ResolveRole(ctx context.Context, role Role, projectID, explicitModel, avoidModel string) RouteDecision {
	normRole := NormalizeRole(role)
	if !ValidWorkRole(normRole) {
		normRole = RoleCode
	}

	// Explicit model override requested directly by caller.
	if strings.TrimSpace(explicitModel) != "" {
		m := strings.TrimSpace(explicitModel)
		tank := r.findBestTankAnyHeadroom(ctx, m)
		dec := RouteDecision{
			Role:   normRole,
			Model:  m,
			Effort: EffortForRole(normRole),
			Tank:   tank,
			Reason: "explicit",
		}
		if normRole == RoleChat {
			dec.Reason = "pinned"
			if tank != nil && tank.RemainingPct <= 0 {
				dec.Reason = "pinned (quota 0%)"
				dec.QuotaWarning = fmt.Sprintf("%s quota is at 0%% (chat is strictly pinned and will not auto-swap)", shortModelName(m))
			}
		}
		return dec
	}

	policies, _ := r.EffectivePolicies(ctx, projectID)
	var pol PolicyView
	for _, p := range policies {
		if p.Role == normRole {
			pol = p
			break
		}
	}

	// 1. CHAT: Strictly pinned, NEVER silently swapped on quota.
	if normRole == RoleChat {
		pinned := pol.PrimaryModel
		if pinned == "" {
			pinned = r.ForegroundModel()
		}
		tank := r.findBestTankAnyHeadroom(ctx, pinned)
		dec := RouteDecision{
			Role:   RoleChat,
			Model:  pinned,
			Effort: EffortForRole(RoleChat),
			Tank:   tank,
			Reason: "pinned",
		}
		if pol.IsOverride {
			dec.Reason = "project pinned"
		}
		if tank != nil && tank.RemainingPct <= 0 {
			dec.Reason = "pinned (quota 0%)"
			dec.QuotaWarning = fmt.Sprintf("%s quota is at 0%% (chat is strictly pinned and will not silently swap; switch model explicitly with /model)", shortModelName(pinned))
		}
		return dec
	}

	// Build candidate list: primary first, then fallbacks.
	candidates := make([]string, 0, 1+len(pol.Fallbacks))
	if pol.PrimaryModel != "" {
		candidates = append(candidates, pol.PrimaryModel)
	}
	candidates = append(candidates, pol.Fallbacks...)

	// Check trial override for code role.
	if normRole == RoleCode && projectID != "" {
		r.mu.RLock()
		tw, ok := r.trials[projectID]
		r.mu.RUnlock()
		if ok && tw.Model != "" && !tw.ExpiresAt.IsZero() && tw.ExpiresAt.After(nowUTC()) {
			if t, err := r.SelectTank(ctx, tw.Model); err == nil && t.RemainingPct > 10 {
				return RouteDecision{Role: RoleCode, Model: t.LogicalModel, Effort: EffortForRole(RoleCode), Tank: t, Reason: "trial override"}
			}
		}
	}

	avoidFam := ""
	if normRole == RoleReview && avoidModel != "" {
		avoidFam = modelFamily(avoidModel)
	}

	tanks, _ := r.store.ListTanks(ctx)
	byModel := indexEnabledTanks(tanks)

	// 2. CODE: Quota-aware failover across [included] subs first when a pool crosses >=90% used (remaining <= 10%).
	if normRole == RoleCode {
		const reserveHeadroomPct = 10.0 // >= 90% used triggers failover to protect chat headroom
		var skipReasons []string

		// Pass A: Prefer candidates in configured order with >10% remaining headroom.
		// Within the chain, prioritize [included] subscriptions that have >10% headroom before metered/flat fallbacks.
		var includedCands, otherCands []string
		for _, m := range candidates {
			if isIncludedModel(m, byModel[m]) {
				includedCands = append(includedCands, m)
			} else {
				otherCands = append(otherCands, m)
			}
		}
		ordered := append(includedCands, otherCands...)
		primary := pol.PrimaryModel
		for idx, m := range ordered {
			t := bestTankFromSlice(byModel[m])
			if t == nil {
				if idx == 0 && m == primary {
					skipReasons = append(skipReasons, shortPoolLabel(m)+" unavailable")
				}
				continue
			}
			usedPct := math.Round(100.0 - t.RemainingPct)
			if t.RemainingPct <= reserveHeadroomPct {
				skipReasons = append(skipReasons, fmt.Sprintf("%s at %.0f%%", shortPoolLabel(m), usedPct))
				continue
			}
			reason := "policy primary"
			if pol.IsOverride && m == primary {
				reason = "project policy"
			} else if len(skipReasons) > 0 {
				reason = skipReasons[0]
			} else if m != primary {
				reason = "policy fallback"
			}
			return RouteDecision{Role: RoleCode, Model: t.LogicalModel, Effort: EffortForRole(RoleCode), Tank: t, Reason: reason}
		}
	}

	// 3. FAST / DEEP / REVIEW (and CODE fallback when all pools >90% used):
	var skipReason string
	for _, m := range candidates {
		if avoidFam != "" && modelFamily(m) == avoidFam {
			skipReason = fmt.Sprintf("cross-family vs %s", avoidFam)
			continue
		}
		t := bestTankFromSlice(byModel[m])
		if t == nil {
			continue
		}
		if t.RemainingPct <= 0 {
			if skipReason == "" {
				skipReason = fmt.Sprintf("%s at 100%%", shortPoolLabel(m))
			}
			continue
		}
		reason := "policy primary"
		if normRole == RoleReview && avoidFam != "" {
			reason = fmt.Sprintf("cross-family vs %s", avoidFam)
		} else if normRole == RoleFast && strings.HasPrefix(m, "local/") {
			reason = "offline local fallback"
		} else if pol.IsOverride && m == pol.PrimaryModel {
			reason = "project policy"
		} else if skipReason != "" {
			reason = skipReason
		} else if m != pol.PrimaryModel {
			reason = "policy fallback"
		}
		return RouteDecision{Role: normRole, Model: t.LogicalModel, Effort: EffortForRole(normRole), Tank: t, Reason: reason}
	}

	// Final fallback: any enabled tank with remaining headroom (still respecting avoidFam if possible).
	for _, t := range tanks {
		if !t.Enabled || t.RemainingPct <= 0 {
			continue
		}
		if avoidFam != "" && modelFamily(t.LogicalModel) == avoidFam {
			continue
		}
		cp := t
		return RouteDecision{Role: normRole, Model: cp.LogicalModel, Effort: EffortForRole(normRole), Tank: &cp, Reason: "fallback available"}
	}

	fallbackModel := pol.PrimaryModel
	if fallbackModel == "" {
		fallbackModel = r.ForegroundModel()
	}
	return RouteDecision{Role: normRole, Model: fallbackModel, Effort: EffortForRole(normRole), Reason: "default fallback"}
}

// ResolveMicroTask narrows local/qwen3-1.7b strictly to tiny micro-tasks (slugify, title,
// intent classification) or offline fallback, keeping RoleFast cloud-flash-first for reasoning.
func (r *Router) ResolveMicroTask(ctx context.Context) RouteDecision {
	if r.store != nil {
		if t := r.findBestTankAnyHeadroom(ctx, "local/qwen3-1.7b"); t != nil {
			return RouteDecision{
				Role:   RoleFast,
				Model:  t.LogicalModel,
				Effort: "low",
				Tank:   t,
				Reason: "micro-task local",
			}
		}
	}
	dec := r.ResolveRole(ctx, RoleFast, "", "", "")
	dec.Effort = "low"
	return dec
}

func (r *Router) findBestTankAnyHeadroom(ctx context.Context, logicalModel string) *brain.Tank {
	if r.store == nil {
		return nil
	}
	tanks, err := r.store.ListTanks(ctx)
	if err != nil {
		return nil
	}
	var matching []brain.Tank
	for _, t := range tanks {
		if t.Enabled && t.LogicalModel == logicalModel {
			matching = append(matching, t)
		}
	}
	return bestTankFromSlice(matching)
}

func indexEnabledTanks(tanks []brain.Tank) map[string][]brain.Tank {
	out := make(map[string][]brain.Tank)
	for _, t := range tanks {
		if !t.Enabled {
			continue
		}
		out[t.LogicalModel] = append(out[t.LogicalModel], t)
	}
	return out
}

func bestTankFromSlice(list []brain.Tank) *brain.Tank {
	if len(list) == 0 {
		return nil
	}
	best := list[0]
	for _, t := range list[1:] {
		if tierRank(t.CostTier) < tierRank(best.CostTier) ||
			(tierRank(t.CostTier) == tierRank(best.CostTier) && t.RemainingPct > best.RemainingPct) {
			best = t
		}
	}
	return &best
}

func isIncludedModel(model string, tanks []brain.Tank) bool {
	if strings.HasPrefix(strings.ToLower(model), "sub/") {
		return true
	}
	for _, t := range tanks {
		if t.CostTier == "included" || t.CostTier == "sub" {
			return true
		}
	}
	return false
}

func shortPoolLabel(model string) string {
	lower := strings.ToLower(model)
	switch {
	case strings.HasPrefix(lower, "sub/agy/"):
		return "agy"
	case strings.HasPrefix(lower, "sub/google-ai-ultra/"):
		return "google-ultra"
	case strings.HasPrefix(lower, "sub/claude/"):
		return "claude"
	case strings.HasPrefix(lower, "sub/codex/"):
		return "codex"
	default:
		return shortModelName(model)
	}
}

// ModelFamily exposes family detection for cross-family audit verification.
func ModelFamily(m string) string {
	return modelFamily(m)
}
