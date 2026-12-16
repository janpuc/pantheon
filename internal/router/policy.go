package router

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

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

var roleDescriptions = map[Role]string{
	RoleChat:   "Strictly pinned foreground voice. Never silently swapped on quota.",
	RoleCode:   "Quota-aware builder. Fails over across configured models when a pool reaches 90% used.",
	RoleFast:   "Background Sparks, parallel sub-queries, titles, and memory compaction.",
	RoleDeep:   "Explicit /deep reasoning and automatic Loop-Breaker strike-2 escalation.",
	RoleReview: "Strictly opt-in cross-family blocker audit (OFF by default). Never blocks Approve & Ship.",
}

// ValidWorkRole returns true if r is one of the 5 canonical work roles.
func ValidWorkRole(r Role) bool { _, ok := roleDescriptions[NormalizeRole(r)]; return ok }

// NormalizeRole maps legacy role names to the 5 canonical Work Roles.
func NormalizeRole(r Role) Role {
	switch norm := Role(strings.ToLower(strings.TrimSpace(string(r)))); norm {
	case RoleBuilder:
		return RoleCode
	case RoleLocalInstant, RoleBulkCompiler:
		return RoleFast
	case RoleAdversarialReviewer:
		return RoleReview
	default:
		return norm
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

// EffortForRole returns the role-bound reasoning effort level (zero manual /effort UI knob).
func EffortForRole(r Role) string {
	norm := NormalizeRole(r)
	switch envVal := strings.ToLower(strings.TrimSpace(os.Getenv("PANTHEON_EFFORT_" + strings.ToUpper(string(norm))))); envVal {
	case "low", "medium", "high", "max":
		return envVal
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

func (r *Router) defaultWorkPolicies(ctx context.Context) map[Role]PolicyView {
	rc := r.RolesConfig()
	tpl := DefaultRolesConfig()
	var subModels, otherModels, allModels []string
	var workhorseSub, workhorseOther, workhorseAll, frontierModels []string
	seen := make(map[string]bool)
	if r.store != nil {
		if tanks, err := r.store.ListTanks(ctx); err == nil {
			for _, t := range tanks {
				m := strings.TrimSpace(t.LogicalModel)
				if !t.Enabled || m == "" || seen[m] {
					continue
				}
				seen[m] = true
				allModels = append(allModels, m)
				isSub := strings.HasPrefix(strings.ToLower(m), "sub/")
				if isSub {
					subModels = append(subModels, m)
				} else {
					otherModels = append(otherModels, m)
				}
				if IsFrontierModel(m) {
					frontierModels = append(frontierModels, m)
				} else {
					workhorseAll = append(workhorseAll, m)
					if isSub {
						workhorseSub = append(workhorseSub, m)
					} else {
						workhorseOther = append(workhorseOther, m)
					}
				}
			}
		}
	}

	firstOr := func(vals ...string) string {
		for _, v := range vals {
			if v != "" {
				return v
			}
		}
		return ""
	}
	head := func(s []string) string {
		if len(s) > 0 {
			return s[0]
		}
		return ""
	}
	templateAvailable := func(def RoleConfig) (string, []string) {
		var avail []string
		if def.Primary != "" && seen[def.Primary] {
			avail = append(avail, def.Primary)
		}
		for _, m := range def.Fallbacks {
			if m != "" && seen[m] && m != def.Primary {
				avail = append(avail, m)
			}
		}
		if len(avail) == 0 {
			return "", nil
		}
		return avail[0], avail[1:]
	}

	tplChatP, _ := templateAvailable(tpl.Chat)
	tplCodeP, tplCodeFB := templateAvailable(tpl.Code)
	tplFastP, tplFastFB := templateAvailable(tpl.Fast)
	tplDeepP, tplDeepFB := templateAvailable(tpl.Deep)
	tplRevP, tplRevFB := templateAvailable(tpl.Review)

	fg := firstOr(r.ForegroundModel(), rc.Chat.Primary, tplChatP, head(workhorseSub), head(workhorseAll))
	nonFrontierFG := fg
	if IsFrontierModel(nonFrontierFG) {
		nonFrontierFG = firstOr(tplChatP, head(workhorseSub), head(workhorseAll))
	}

	pickFB := func(configured []string, primary string, preferSub, allowFrontier bool) []string {
		if len(configured) > 0 {
			return configured
		}
		var ordered []string
		if allowFrontier {
			ordered = append(ordered, frontierModels...)
			if preferSub {
				ordered = append(ordered, workhorseSub...)
				ordered = append(ordered, workhorseOther...)
			} else {
				ordered = append(ordered, workhorseOther...)
				ordered = append(ordered, workhorseSub...)
			}
		} else if preferSub {
			ordered = append(append([]string(nil), workhorseSub...), workhorseOther...)
		} else {
			ordered = append(append([]string(nil), workhorseOther...), workhorseSub...)
		}
		var out []string
		added := make(map[string]bool)
		for _, m := range ordered {
			if m != primary && !added[m] {
				added[m] = true
				out = append(out, m)
			}
		}
		return out
	}

	chatPrimary, chatFB := firstOr(rc.Chat.Primary, nonFrontierFG), rc.Chat.Fallbacks
	if chatFB == nil {
		chatFB = []string{}
	}

	codePrimary := firstOr(rc.Code.Primary, tplCodeP, head(workhorseSub), nonFrontierFG)
	codeFB := rc.Code.Fallbacks
	if len(codeFB) == 0 {
		if rc.Code.Primary == "" && tplCodeP != "" {
			codeFB = tplCodeFB
		} else {
			codeFB = pickFB(nil, codePrimary, true, false)
		}
	}

	fastPrimary := firstOr(rc.Fast.Primary, tplFastP, nonFrontierFG)
	fastFB := rc.Fast.Fallbacks
	if len(fastFB) == 0 {
		if rc.Fast.Primary == "" && tplFastP != "" {
			fastFB = tplFastFB
		} else {
			fastFB = pickFB(nil, fastPrimary, false, false)
		}
	}

	deepPrimary := firstOr(rc.Deep.Primary, tplDeepP, head(frontierModels), head(subModels), fg, head(allModels))
	deepFB := rc.Deep.Fallbacks
	if len(deepFB) == 0 {
		if rc.Deep.Primary == "" && tplDeepP != "" {
			deepFB = tplDeepFB
		} else {
			deepFB = pickFB(nil, deepPrimary, true, true)
		}
	}

	reviewPrimary := rc.Review.Primary
	if reviewPrimary == "" {
		reviewPrimary = tplRevP
	}
	if reviewPrimary == "" {
		codeFam := modelFamily(codePrimary)
		for _, m := range append(append([]string(nil), workhorseSub...), workhorseOther...) {
			if m != codePrimary && (codeFam == "" || modelFamily(m) != codeFam) {
				reviewPrimary = m
				break
			}
		}
		reviewPrimary = firstOr(reviewPrimary, nonFrontierFG)
	}
	reviewFB := rc.Review.Fallbacks
	if len(reviewFB) == 0 {
		if rc.Review.Primary == "" && tplRevP != "" {
			reviewFB = tplRevFB
		} else {
			reviewFB = pickFB(nil, reviewPrimary, true, false)
		}
	}

	mk := func(role Role, primary string, fb []string, enabled bool) PolicyView {
		if fb == nil {
			fb = []string{}
		}
		return PolicyView{Scope: "global", Role: role, PrimaryModel: primary, Fallbacks: fb, Enabled: enabled, Description: roleDescriptions[role]}
	}
	return map[Role]PolicyView{
		RoleChat:   mk(RoleChat, chatPrimary, chatFB, true),
		RoleCode:   mk(RoleCode, codePrimary, codeFB, true),
		RoleFast:   mk(RoleFast, fastPrimary, fastFB, true),
		RoleDeep:   mk(RoleDeep, deepPrimary, deepFB, true),
		RoleReview: mk(RoleReview, reviewPrimary, reviewFB, rc.Review.Enabled != nil && *rc.Review.Enabled),
	}
}

// EffectivePolicies returns all 5 Work Roles merged from dynamic defaults <- config.yaml <- global DB <- project DB override.
func (r *Router) EffectivePolicies(ctx context.Context, projectID string) ([]PolicyView, error) {
	merged := r.defaultWorkPolicies(ctx)
	applyScope := func(scope string, isOverride bool) {
		rows, err := r.store.ListModelPolicies(ctx, scope)
		if err != nil {
			return
		}
		for _, row := range rows {
			role := NormalizeRole(Role(row.Role))
			cur, ok := merged[role]
			if !ok {
				continue
			}
			if row.PrimaryModel != "" {
				cur.PrimaryModel = row.PrimaryModel
			}
			if len(row.Fallbacks) > 0 || role == RoleChat {
				cur.Fallbacks = row.Fallbacks
			}
			cur.Enabled, cur.Scope = role != RoleReview || row.Enabled, scope
			if isOverride {
				cur.IsOverride = true
			}
			merged[role] = cur
		}
	}
	if r.store != nil {
		applyScope("global", false)
		if pid := strings.TrimSpace(projectID); pid != "" {
			applyScope("project:"+pid, true)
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
	} else if scope != "global" && !strings.HasPrefix(scope, "project:") {
		scope = "project:" + scope
	}
	primary = strings.TrimSpace(primary)
	if normRole != RoleReview {
		enabled = true
	}
	if normRole == RoleChat {
		fallbacks = []string{}
		if scope == "global" && primary != "" {
			r.SetForegroundModel(primary)
		}
	}
	cleanFB := make([]string, 0, len(fallbacks))
	for _, m := range fallbacks {
		if m = strings.TrimSpace(m); m != "" && m != primary {
			cleanFB = append(cleanFB, m)
		}
	}
	if r.store != nil {
		if err := r.store.UpsertModelPolicy(ctx, brain.ModelPolicy{Scope: scope, Role: string(normRole), PrimaryModel: primary, Fallbacks: cleanFB, Enabled: enabled}); err != nil {
			return nil, err
		}
	}
	projID := ""
	if scope != "global" {
		projID = strings.TrimPrefix(scope, "project:")
	}
	all, err := r.EffectivePolicies(ctx, projID)
	if err != nil {
		return nil, err
	}
	for _, p := range all {
		if p.Role == normRole {
			return &p, nil
		}
	}
	return nil, fmt.Errorf("policy not found after save")
}

func pinnedChatDecision(model, reason, effort string, tank *brain.Tank, hint string) RouteDecision {
	dec := RouteDecision{Role: RoleChat, Model: model, Effort: effort, Tank: tank, Reason: reason}
	if tank != nil && tank.RemainingPct <= 0 {
		dec.Reason = "pinned (quota 0%)"
		dec.QuotaWarning = fmt.Sprintf("%s quota is at 0%% (%s)", shortModelName(model), hint)
	}
	return dec
}

// ResolveRole resolves a Work Role to an exact model + tank + transparent reason string.
func (r *Router) ResolveRole(ctx context.Context, role Role, projectID, explicitModel, avoidModel string) RouteDecision {
	normRole := NormalizeRole(role)
	if !ValidWorkRole(normRole) {
		normRole = RoleCode
	}
	effort := EffortForRole(normRole)

	if m := strings.TrimSpace(explicitModel); m != "" {
		tank := r.findBestTankAnyHeadroom(ctx, m)
		if normRole == RoleChat {
			return pinnedChatDecision(m, "pinned", effort, tank, "chat is strictly pinned and will not auto-swap")
		}
		return RouteDecision{Role: normRole, Model: m, Effort: effort, Tank: tank, Reason: "explicit"}
	}

	policies, _ := r.EffectivePolicies(ctx, projectID)
	var pol PolicyView
	for _, p := range policies {
		if p.Role == normRole {
			pol = p
			break
		}
	}

	if normRole == RoleChat {
		pinned, reason := pol.PrimaryModel, "pinned"
		if pinned == "" {
			pinned = r.ForegroundModel()
		}
		if pol.IsOverride {
			reason = "project pinned"
		}
		return pinnedChatDecision(pinned, reason, effort, r.findBestTankAnyHeadroom(ctx, pinned), "chat is strictly pinned and will not silently swap; switch model explicitly with /model")
	}

	candidates := make([]string, 0, 1+len(pol.Fallbacks))
	if pol.PrimaryModel != "" {
		candidates = append(candidates, pol.PrimaryModel)
	}
	candidates = append(candidates, pol.Fallbacks...)

	if normRole == RoleCode && projectID != "" {
		r.mu.RLock()
		tw, ok := r.trials[projectID]
		r.mu.RUnlock()
		if ok && tw.Model != "" && tw.ExpiresAt.After(time.Now().UTC()) {
			if t, err := r.SelectTank(ctx, tw.Model); err == nil && t.RemainingPct > 10 {
				return RouteDecision{Role: RoleCode, Model: t.LogicalModel, Effort: effort, Tank: t, Reason: "trial override"}
			}
		}
	}

	avoidFam := ""
	if normRole == RoleReview && avoidModel != "" {
		avoidFam = modelFamily(avoidModel)
	}
	tanks, _ := r.store.ListTanks(ctx)
	byModel := indexEnabledTanks(tanks)

	pickCandidate := func(ordered []string, minHeadroom float64, recordUnavailable bool) (RouteDecision, bool) {
		var skipReason string
		for idx, m := range ordered {
			if avoidFam != "" && modelFamily(m) == avoidFam {
				skipReason = "cross-family vs " + avoidFam
				continue
			}
			t := bestTankFromSlice(byModel[m])
			if t == nil {
				if recordUnavailable && idx == 0 && m == pol.PrimaryModel && skipReason == "" {
					skipReason = shortPoolLabel(m) + " unavailable"
				}
				continue
			}
			if t.RemainingPct <= minHeadroom {
				if skipReason == "" {
					skipReason = fmt.Sprintf("%s at %.0f%%", shortPoolLabel(m), math.Round(100.0-t.RemainingPct))
				}
				continue
			}
			reason := "policy primary"
			switch {
			case normRole == RoleReview && avoidFam != "":
				reason = "cross-family vs " + avoidFam
			case normRole == RoleFast && strings.HasPrefix(m, "local/"):
				reason = "offline local fallback"
			case pol.IsOverride && m == pol.PrimaryModel:
				reason = "project policy"
			case skipReason != "":
				reason = skipReason
			case m != pol.PrimaryModel:
				reason = "policy fallback"
			}
			return RouteDecision{Role: normRole, Model: t.LogicalModel, Effort: effort, Tank: t, Reason: reason}, true
		}
		return RouteDecision{}, false
	}

	if normRole == RoleCode {
		var inc, oth []string
		for _, m := range candidates {
			if isIncludedModel(m, byModel[m]) {
				inc = append(inc, m)
			} else {
				oth = append(oth, m)
			}
		}
		if dec, ok := pickCandidate(append(inc, oth...), 10.0, true); ok {
			return dec
		}
	}
	if dec, ok := pickCandidate(candidates, 0.0, false); ok {
		return dec
	}

	for _, t := range tanks {
		if !t.Enabled || t.RemainingPct <= 0 {
			continue
		}
		if normRole != RoleDeep && IsFrontierModel(t.LogicalModel) {
			continue
		}
		if avoidFam == "" || modelFamily(t.LogicalModel) != avoidFam {
			cp := t
			return RouteDecision{Role: normRole, Model: cp.LogicalModel, Effort: effort, Tank: &cp, Reason: "fallback available"}
		}
	}
	fallbackModel := pol.PrimaryModel
	if fallbackModel == "" {
		fallbackModel = r.ForegroundModel()
	}
	return RouteDecision{Role: normRole, Model: fallbackModel, Effort: effort, Reason: "default fallback"}
}

// ResolveMicroTask uses roles.microTask when configured, then built-in default microTask if enabled,
// falling back to RoleFast with low effort.
func (r *Router) ResolveMicroTask(ctx context.Context) RouteDecision {
	if micro := r.RolesConfig().MicroTask; micro != "" {
		t := r.findBestTankAnyHeadroom(ctx, micro)
		model := micro
		if t != nil {
			model = t.LogicalModel
		}
		return RouteDecision{Role: RoleFast, Model: model, Effort: "low", Tank: t, Reason: "micro-task"}
	}
	if defMicro := DefaultRolesConfig().MicroTask; defMicro != "" {
		if t := r.findBestTankAnyHeadroom(ctx, defMicro); t != nil {
			return RouteDecision{Role: RoleFast, Model: t.LogicalModel, Effort: "low", Tank: t, Reason: "micro-task"}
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
	return bestTankFromSlice(indexEnabledTanks(tanks)[logicalModel])
}

func indexEnabledTanks(tanks []brain.Tank) map[string][]brain.Tank {
	out := make(map[string][]brain.Tank)
	for _, t := range tanks {
		if t.Enabled {
			out[t.LogicalModel] = append(out[t.LogicalModel], t)
		}
	}
	return out
}

func bestTankFromSlice(list []brain.Tank) *brain.Tank {
	if len(list) == 0 {
		return nil
	}
	best := list[0]
	for _, t := range list[1:] {
		if tierRank(t.CostTier) < tierRank(best.CostTier) || (tierRank(t.CostTier) == tierRank(best.CostTier) && t.RemainingPct > best.RemainingPct) {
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
	for _, p := range [][2]string{{"sub/agy/", "agy"}, {"sub/google-ai-ultra/", "google-ultra"}, {"sub/claude/", "claude"}, {"sub/codex/", "codex"}} {
		if strings.HasPrefix(lower, p[0]) {
			return p[1]
		}
	}
	return shortModelName(model)
}
