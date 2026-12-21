package router

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/usage"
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
	RoleChat:   "Answers you in the Stream. Never switched to another model behind your back.",
	RoleCode:   "Builds and fixes code. Moves to the next model when a pool is 90% used or down.",
	RoleFast:   "Small background work: titles, summaries, side questions and memory upkeep.",
	RoleDeep:   "Hard problems you send with /deep.",
	RoleReview: "Optional second opinion from another model family. Off by default and not required to land a change.",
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
	Scope             string     `json:"scope"`
	Role              Role       `json:"role"`
	PrimaryModel      string     `json:"primary_model"`
	Fallbacks         []string   `json:"fallbacks"`
	Enabled           bool       `json:"enabled"`
	IsOverride        bool       `json:"is_override"`
	Description       string     `json:"description"`
	DisplayName       string     `json:"display_name"`
	ConfigPrimary     string     `json:"config_primary"`
	ConfigFallbacks   []string   `json:"config_fallbacks"`
	EffectiveScope    string     `json:"effective_scope"`
	OverrideScope     *string    `json:"override_scope"`
	OverrideUpdatedAt *time.Time `json:"override_updated_at"`
	CostHint          *CostHint  `json:"cost_hint,omitempty"`
}

// CostHint describes the model and quota a deliberate deep turn may use.
type CostHint struct {
	DisplayName string `json:"display_name"`
	PoolLabel   string `json:"pool_label"`
	LeftPct     *int   `json:"left_pct"`
}

func deepDescription(mode string) string {
	switch mode {
	case "auto":
		return "Hard problems you send with /deep. A build escalates here only after the same work failure twice in a row on a project of 40 or more files."
	default:
		return "Hard problems you send with /deep. A build never escalates here on its own."
	}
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
	ReasonCode   string      `json:"route_reason_code,omitempty"`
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
	var subModels, otherModels, allModels []string
	var workhorseSub, workhorseOther, workhorseAll, fastModels, frontierModels []string
	seen := make(map[string]bool)
	if r.store != nil {
		hasCatalog := len(r.ModelsConfig()) > 0
		if tanks, err := r.store.ListTanks(ctx); err == nil {
			for _, t := range tanks {
				m := strings.TrimSpace(t.LogicalModel)
				if !t.Enabled || m == "" || seen[m] || hasCatalog && !r.configuredTieredModel(m) {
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
				tier := r.ModelTier(m)
				switch tier {
				case TierFrontier:
					frontierModels = append(frontierModels, m)
				case TierFast:
					fastModels = append(fastModels, m)
					workhorseAll = append(workhorseAll, m)
					if isSub {
						workhorseSub = append(workhorseSub, m)
					} else {
						workhorseOther = append(workhorseOther, m)
					}
				case TierMicro:
					// Micro models stay out of default coding/chat chains unless explicitly configured.
				default:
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

	fg := firstOr(r.ForegroundModel(), rc.Chat.Primary, head(workhorseSub), head(workhorseAll), head(allModels))
	nonFrontierFG := fg
	if r.IsFrontier(nonFrontierFG) {
		nonFrontierFG = firstOr(head(workhorseSub), head(workhorseAll), fg)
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
			ordered = append(append([]string(nil), fastModels...), append(workhorseOther, workhorseSub...)...)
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

	codePrimary := firstOr(rc.Code.Primary, head(workhorseSub), nonFrontierFG)
	codeFB := pickFB(rc.Code.Fallbacks, codePrimary, true, false)

	fastPrimary := firstOr(rc.Fast.Primary, head(fastModels), nonFrontierFG)
	fastFB := pickFB(rc.Fast.Fallbacks, fastPrimary, false, false)

	deepPrimary := firstOr(rc.Deep.Primary, head(frontierModels), head(subModels), fg, head(allModels))
	deepFB := pickFB(rc.Deep.Fallbacks, deepPrimary, true, true)

	reviewPrimary := rc.Review.Primary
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
	reviewFB := pickFB(rc.Review.Fallbacks, reviewPrimary, true, false)

	mk := func(role Role, primary string, fb []string, enabled bool) PolicyView {
		if fb == nil {
			fb = []string{}
		}
		configured := map[Role]RoleConfig{RoleChat: rc.Chat, RoleCode: rc.Code, RoleFast: rc.Fast, RoleDeep: rc.Deep, RoleReview: rc.Review}[role]
		description := roleDescriptions[role]
		if role == RoleDeep {
			description = deepDescription(rc.EffectiveFrontierEscalation())
		}
		return PolicyView{Scope: "global", EffectiveScope: "config", Role: role, PrimaryModel: primary, Fallbacks: fb, Enabled: enabled,
			Description: description, ConfigPrimary: configured.Primary, ConfigFallbacks: append([]string{}, configured.Fallbacks...)}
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
	defaults := r.defaultWorkPolicies(ctx)
	merged := make(map[Role]PolicyView, len(defaults))
	for role, p := range defaults {
		merged[role] = p
	}
	applyScope := func(scope string) {
		rows, err := r.store.ListModelPolicies(ctx, scope)
		if err != nil {
			return
		}
		for _, row := range rows {
			role := NormalizeRole(Role(row.Role))
			base, ok := merged[role]
			if !ok {
				continue
			}
			cur := base
			if row.PrimaryModel != "" {
				cur.PrimaryModel = row.PrimaryModel
			}
			// A legacy row with an empty fallback list inherits the configured chain.
			if len(row.Fallbacks) > 0 || role == RoleChat {
				cur.Fallbacks = row.Fallbacks
			}
			cur.Enabled, cur.Scope, cur.EffectiveScope = role != RoleReview || row.Enabled, scope, scope
			// A project row is compared against the inherited parent policy, not against config.
			cur.IsOverride = cur.PrimaryModel != base.PrimaryModel || !slices.Equal(cur.Fallbacks, base.Fallbacks) || cur.Enabled != base.Enabled
			cur.OverrideScope, cur.OverrideUpdatedAt = nil, nil
			if cur.IsOverride {
				cur.OverrideScope, cur.OverrideUpdatedAt = &scope, &row.UpdatedAt
			}
			merged[role] = cur
		}
	}
	if r.store != nil {
		applyScope("global")
		if pid := strings.TrimSpace(projectID); pid != "" {
			applyScope("project:" + pid)
		}
	}
	out := make([]PolicyView, 0, len(WorkRoles))
	for _, role := range WorkRoles {
		p := merged[role]
		if p.Fallbacks == nil {
			p.Fallbacks = []string{}
		}
		p.DisplayName = r.DisplayName(p.PrimaryModel)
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

// ClearPolicy deletes a persisted scope override (e.g. project:<id> chat model) so it inherits its parent scope.
func (r *Router) ClearPolicy(ctx context.Context, scope string, role Role) error {
	normRole := NormalizeRole(role)
	if !ValidWorkRole(normRole) {
		return fmt.Errorf("invalid work role %q", role)
	}
	scope = strings.TrimSpace(scope)
	if scope == "" || scope == "global" {
		return fmt.Errorf("cannot clear global policy")
	}
	if !strings.HasPrefix(scope, "project:") {
		scope = "project:" + scope
	}
	if r.store == nil {
		return nil
	}
	return r.store.DeleteModelPolicy(ctx, scope, string(normRole))
}

// SpaceChatModels returns all persisted per-Space chat model overrides keyed by space ID.
func (r *Router) SpaceChatModels(ctx context.Context) map[string]string {
	if r == nil || r.store == nil {
		return map[string]string{}
	}
	m, err := r.store.ListSpaceChatModels(ctx)
	if err != nil || m == nil {
		return map[string]string{}
	}
	return m
}

func pinnedChatDecision(model, reason, effort string, tank *brain.Tank, hint string) RouteDecision {
	dec := RouteDecision{Role: RoleChat, Model: model, Effort: effort, Tank: tank, Reason: reason}
	if tank != nil && tank.RemainingPct <= 0 {
		dec.Reason = "pinned (quota 0%)"
		dec.QuotaWarning = fmt.Sprintf("%s quota is at 0%% (%s)", shortModelName(model), hint)
	}
	return dec
}

// IsBackgroundPurpose reports whether purpose is unattended background work governed by
// the explicit background_allowed pool policy.
func IsBackgroundPurpose(purpose string) bool {
	switch strings.ToLower(strings.TrimSpace(purpose)) {
	case "cook", "tend", "self", "harvest":
		return true
	default:
		return false
	}
}

// IsPoolBackgroundAllowed reports whether unattended background work may draw from pool.
func (r *Router) IsPoolBackgroundAllowed(pool string) bool {
	if r == nil {
		return (RolesConfig{}).IsPoolBackgroundAllowed(pool)
	}
	return r.RolesConfig().IsPoolBackgroundAllowed(pool)
}

func (r *Router) hasQuotaLookup() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.quotaLookup != nil
}

// BackgroundModelBlocked reports whether background work may not use model and why.
func (r *Router) BackgroundModelBlocked(model string) (bool, string) {
	if r == nil {
		pool := usage.PoolForModel(model)
		if !(RolesConfig{}).IsPoolBackgroundAllowed(pool) {
			return true, shortPoolLabel(model) + " background not allowed"
		}
		return false, ""
	}
	return r.backgroundModelBlocked(model)
}

// backgroundModelBlocked reports the policy reason a model cannot run in the background.
func (r *Router) backgroundModelBlocked(model string) (bool, string) {
	pool := r.PoolForModel(model)
	if !r.IsPoolBackgroundAllowed(pool) {
		return true, shortPoolLabel(model) + " background not allowed"
	}
	if r.hasQuotaLookup() {
		q, known := r.LookupQuota(pool)
		if !known {
			return true, shortPoolLabel(model) + " quota unknown"
		}
		if q.Status != usage.StatusOK || q.Stale {
			status := strings.TrimSpace(string(q.Status))
			if status == "" {
				status = "unknown"
			}
			return true, shortPoolLabel(model) + " quota " + status
		}
		remaining, _, _ := usage.EffectiveForModel(q, model, time.Now().UTC())
		if remaining <= 0 {
			return true, shortPoolLabel(model) + " depleted"
		}
	}
	return false, ""
}

// ResolveRole resolves a foreground Work Role to an exact model + tank + transparent reason string.
func (r *Router) ResolveRole(ctx context.Context, role Role, projectID, explicitModel, avoidModel string) RouteDecision {
	return r.resolveRole(ctx, role, false, projectID, explicitModel, avoidModel)
}

// ResolveRoleWithContext resolves a Work Role for a purpose. Background purposes skip pools
// that are not background_allowed, have unknown quota when a quota manager is attached, or are depleted.
func (r *Router) ResolveRoleWithContext(ctx context.Context, role Role, purpose, projectID, explicitModel, excludeFamily string) RouteDecision {
	return r.resolveRole(ctx, role, IsBackgroundPurpose(purpose), projectID, explicitModel, excludeFamily)
}

func (r *Router) resolveRole(ctx context.Context, role Role, background bool, projectID, explicitModel, avoidModel string) RouteDecision {
	normRole := NormalizeRole(role)
	if !ValidWorkRole(normRole) {
		normRole = RoleCode
	}
	effort := EffortForRole(normRole)

	if m := strings.TrimSpace(explicitModel); m != "" {
		if !background {
			tank := r.findBestTankAnyHeadroom(ctx, m)
			if normRole == RoleChat {
				return pinnedChatDecision(m, "pinned", effort, tank, "chat is strictly pinned and will not auto-swap")
			}
			return RouteDecision{Role: normRole, Model: m, Effort: effort, Tank: tank, Reason: "explicit"}
		}
		if blocked, _ := r.backgroundModelBlocked(m); !blocked {
			tank := r.findBestTankAnyHeadroom(ctx, m)
			return RouteDecision{Role: normRole, Model: m, Effort: effort, Tank: tank, Reason: "explicit"}
		}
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
		if background {
			if blocked, why := r.backgroundModelBlocked(pinned); blocked {
				return RouteDecision{Role: normRole, Model: "", Effort: effort, Reason: "no background-allowed pool available: " + why}
			}
		}
		if strings.HasPrefix(pol.Scope, "project:") {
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
			allowed := true
			if background {
				if blocked, _ := r.backgroundModelBlocked(tw.Model); blocked {
					allowed = false
				}
			}
			if allowed {
				if t, err := r.SelectTank(ctx, tw.Model); err == nil && t.RemainingPct > 10 {
					return RouteDecision{Role: RoleCode, Model: t.LogicalModel, Effort: effort, Tank: t, Reason: "trial override"}
				}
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
		var skipReason, skipDetail string
		for idx, m := range ordered {
			if avoidFam != "" && modelFamily(m) == avoidFam {
				skipReason = "cross-family vs " + avoidFam
				continue
			}
			t := bestTankFromSlice(byModel[m])
			if t == nil {
				if recordUnavailable && idx == 0 && m == pol.PrimaryModel && skipReason == "" {
					skipReason = shortPoolLabel(m) + " unavailable"
					skipDetail = r.DisplayName(m) + " skipped (unavailable)"
				}
				continue
			}
			if background {
				if blocked, why := r.backgroundModelBlocked(m); blocked {
					if skipReason == "" {
						skipReason = why
						skipDetail = r.DisplayName(m) + " skipped (" + why + ")"
					}
					continue
				}
			}
			if t.RemainingPct <= minHeadroom {
				if skipReason == "" {
					skipReason = fmt.Sprintf("%s at %.0f%%", shortPoolLabel(m), math.Round(100.0-t.RemainingPct))
					skipDetail = fmt.Sprintf("%s skipped (%s %.0f%% used)", r.DisplayName(m), r.limitingQuotaLabel(m), 100-t.RemainingPct)
				}
				continue
			}
			if normRole == RoleCode {
				if pool := r.PoolForModel(m); pool != "" {
					if limit := r.PoolConcurrencyLimit(pool); limit > 0 {
						if active := r.ActiveRunsInPool(ctx, pool); active >= limit {
							if skipReason == "" {
								skipReason = fmt.Sprintf("%s busy %d/%d", shortPoolLabel(m), active, limit)
								skipDetail = fmt.Sprintf("%s skipped (%s concurrency cap %d/%d)", r.DisplayName(m), usage.PoolLabel(pool), active, limit)
							}
							continue
						}
					}
				}
			}
			reason := "policy primary"
			switch {
			case normRole == RoleReview && avoidFam != "":
				reason = "cross-family vs " + avoidFam
			case normRole == RoleFast && strings.HasPrefix(m, "local/"):
				reason = "offline local fallback"
			case strings.HasPrefix(pol.Scope, "project:") && m == pol.PrimaryModel:
				reason = "project policy"
			case skipReason != "":
				reason = skipReason
			case m != pol.PrimaryModel:
				reason = "policy fallback"
			}
			code := reason
			if skipDetail != "" && reason == skipReason {
				reason = skipDetail + ", using " + r.DisplayName(m)
				if tier := string(r.ModelTier(m)); tier != "" {
					reason += ", " + strings.ToUpper(tier[:1]) + tier[1:]
				}
			}
			return RouteDecision{Role: normRole, Model: t.LogicalModel, Effort: effort, Tank: t, Reason: reason, ReasonCode: code}, true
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

	hasCatalog := len(r.ModelsConfig()) > 0
	for _, t := range tanks {
		if !t.Enabled || t.RemainingPct <= 0 || hasCatalog && !r.configuredTieredModel(t.LogicalModel) {
			continue
		}
		if normRole != RoleDeep && r.IsFrontier(t.LogicalModel) {
			continue
		}
		if background {
			if blocked, _ := r.backgroundModelBlocked(t.LogicalModel); blocked {
				continue
			}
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
	if background && fallbackModel != "" {
		if blocked, why := r.backgroundModelBlocked(fallbackModel); blocked {
			return RouteDecision{Role: normRole, Model: "", Effort: effort, Reason: "no background-allowed pool available: " + why}
		}
	}
	return RouteDecision{Role: normRole, Model: fallbackModel, Effort: effort, Reason: "default fallback"}
}

// ResolveMicroTask uses roles.microTask when configured, or any enabled tank marked tier: micro,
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
	for _, mc := range r.ModelsConfig() {
		if mc.IsEnabled() && mc.Tier == TierMicro {
			if t := r.findBestTankAnyHeadroom(ctx, mc.LogicalModel()); t != nil {
				return RouteDecision{Role: RoleFast, Model: t.LogicalModel, Effort: "low", Tank: t, Reason: "micro-task"}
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
	lower := strings.ToLower(strings.TrimSpace(model))
	if hasAnyPrefix(lower, "sub/", "alibaba/", "minimax/", "opencode-go/", "local/", "ollama/") {
		return true
	}
	for _, t := range tanks {
		if t.CostTier == "included" || t.CostTier == "sub" || t.CostTier == "flat" || t.CostTier == "local" {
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
