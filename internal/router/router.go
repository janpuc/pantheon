package router

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/usage"
)

// Role identifies a background capability routing class.
type Role string

const (
	RoleLocalInstant        Role = "local-instant"
	RoleBulkCompiler        Role = "bulk-compiler"
	RoleBuilder             Role = "builder"
	RoleAdversarialReviewer Role = "adversarial-reviewer"
)

// TrialWindow tracks a temporary model evaluation override for a project scope.
type TrialWindow struct {
	Scope     string    `json:"scope"`
	Model     string    `json:"model"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Router manages same-model tank pooling, explicit foreground voice, and background role selection.
type Router struct {
	mu                sync.RWMutex
	store             *brain.Store
	foregroundModel   string
	rolesConfig       RolesConfig
	modelsCatalog     map[string]ModelConfig
	trials            map[string]TrialWindow
	quotaLookup       func(string) (usage.PlanQuota, bool)
	activePoolCounter func(context.Context, string) int
}

// New creates a Tank Router backed by the Pantheon store.
func New(store *brain.Store, defaultForeground string) *Router {
	return &Router{
		store:           store,
		foregroundModel: strings.TrimSpace(defaultForeground),
		modelsCatalog:   make(map[string]ModelConfig),
		trials:          make(map[string]TrialWindow),
	}
}

// SetModelsConfig applies the declarative models catalog loaded from config.yaml.
func (r *Router) SetModelsConfig(models []ModelConfig) {
	clean := SanitizeModelsConfig(models)
	counts := make(map[string]int, len(clean))
	for i := range clean {
		if clean[i].DisplayName == "" {
			clean[i].DisplayName = shortModelName(clean[i].LogicalModel())
		}
		counts[strings.ToLower(clean[i].DisplayName)]++
	}
	cat := make(map[string]ModelConfig, len(clean))
	for _, mc := range clean {
		if counts[strings.ToLower(mc.DisplayName)] > 1 {
			mc.DisplayName += " (" + providerName(mc.LogicalModel()) + ")"
		}
		cat[strings.ToLower(mc.LogicalModel())] = mc
	}
	r.mu.Lock()
	r.modelsCatalog = cat
	r.mu.Unlock()
}

// ModelsConfig returns a copy of the loaded declarative models catalog.
func (r *Router) ModelsConfig() []ModelConfig {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ModelConfig, 0, len(r.modelsCatalog))
	for _, mc := range r.modelsCatalog {
		out = append(out, mc)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].LogicalModel() < out[j].LogicalModel()
	})
	return out
}

// ModelConfigFor looks up the declarative ModelConfig for modelID (case-insensitive).
func (r *Router) ModelConfigFor(modelID string) (ModelConfig, bool) {
	if r == nil {
		return ModelConfig{}, false
	}
	key := strings.ToLower(strings.TrimSpace(modelID))
	if key == "" {
		return ModelConfig{}, false
	}
	r.mu.RLock()
	mc, ok := r.modelsCatalog[key]
	r.mu.RUnlock()
	return mc, ok
}

// DisplayName returns the configured short name, or the last segment of the model ID.
func (r *Router) DisplayName(model string) string {
	if mc, ok := r.ModelConfigFor(model); ok {
		return mc.DisplayName
	}
	return shortModelName(model)
}

func providerName(model string) string {
	parts := strings.Split(model, "/")
	if len(parts) > 2 && parts[0] == "sub" {
		return parts[1]
	}
	return parts[0]
}

// ModelTier returns the declarative tier configured for modelID (or "" if unspecified).
func (r *Router) ModelTier(modelID string) ModelTier {
	if mc, ok := r.ModelConfigFor(modelID); ok {
		return mc.Tier
	}
	return ""
}

func (r *Router) configuredTieredModel(id string) bool {
	mc, ok := r.ModelConfigFor(id)
	return ok && mc.IsEnabled() && mc.Tier != ""
}

// IsFrontier reports whether modelID is marked tier: frontier in declarative config.
func (r *Router) IsFrontier(modelID string) bool {
	return r.ModelTier(modelID) == TierFrontier
}

// SetQuotaLookup lets route explanations name the binding window already cached by the probe manager.
func (r *Router) SetQuotaLookup(lookup func(string) (usage.PlanQuota, bool)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.quotaLookup = lookup
}

// LookupQuota returns the cached quota reading for pool when a quota probe source is attached.
func (r *Router) LookupQuota(pool string) (usage.PlanQuota, bool) {
	r.mu.RLock()
	lookup := r.quotaLookup
	r.mu.RUnlock()
	if lookup == nil {
		return usage.PlanQuota{}, false
	}
	return lookup(strings.ToLower(strings.TrimSpace(pool)))
}

// SetActivePoolCounter overrides how active concurrent runs per pool are counted (primarily for tests).
func (r *Router) SetActivePoolCounter(fn func(context.Context, string) int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.activePoolCounter = fn
}

// PoolConcurrencyLimit returns the configured concurrent code-run limit for pool, or 0 if uncapped.
func (r *Router) PoolConcurrencyLimit(pool string) int {
	p := strings.ToLower(strings.TrimSpace(pool))
	if p == "" {
		return 0
	}
	r.mu.RLock()
	limit := r.rolesConfig.PoolConcurrency[p]
	r.mu.RUnlock()
	return limit
}

// ActiveRunsInPool returns the number of currently queued or running code runs on pool.
func (r *Router) ActiveRunsInPool(ctx context.Context, pool string) int {
	p := strings.ToLower(strings.TrimSpace(pool))
	if p == "" {
		return 0
	}
	r.mu.RLock()
	counter := r.activePoolCounter
	r.mu.RUnlock()
	if counter != nil {
		return counter(ctx, p)
	}
	if r.store == nil {
		return 0
	}
	runs, err := r.store.ListRuns(ctx, "", 64)
	if err != nil {
		return 0
	}
	active := 0
	for _, run := range runs {
		if run.Status != "running" && run.Status != "queued" {
			continue
		}
		if strings.EqualFold(r.PoolForModel(run.Model), p) {
			active++
		}
	}
	return active
}

func (r *Router) limitingQuotaLabel(model string) string {
	pool := r.PoolForModel(model)
	label := usage.PoolLabel(pool)
	if label == "" {
		return "quota"
	}
	r.mu.RLock()
	lookup := r.quotaLookup
	r.mu.RUnlock()
	if lookup != nil {
		if q, ok := lookup(pool); ok && q.LimitedUntil == nil {
			_, _, windows := usage.EffectiveForModel(q, model, time.Now())
			if w, ok := usage.LimitingWindow(windows); ok {
				label += " " + w.Label
			}
		}
	}
	return label
}

// PoolForModel returns the configured quota pool for modelID, falling back to prefix inference.
func (r *Router) PoolForModel(modelID string) string {
	if mc, ok := r.ModelConfigFor(modelID); ok && mc.Pool != "" {
		return mc.Pool
	}
	_, _, pool, _ := InferModelDefaults(modelID)
	return pool
}

// SeedConfiguredModels registers the declarative models catalog and upserts tanks for every entry
// using explicit adapter/costTier/pool metadata or automatic prefix inference.
func (r *Router) SeedConfiguredModels(ctx context.Context, llmEndpoint, subEndpoint string, models []ModelConfig) error {
	clean := SanitizeModelsConfig(models)
	r.SetModelsConfig(clean)
	if len(clean) == 0 || r.store == nil {
		return nil
	}
	for i, mc := range clean {
		id := mc.LogicalModel()
		isSub := strings.HasPrefix(strings.ToLower(id), "sub/")
		endpoint := llmEndpoint
		if isSub {
			if strings.TrimSpace(subEndpoint) == "" {
				// Keep metadata in modelsCatalog even if sub-runner is not connected yet.
				continue
			}
			endpoint = subEndpoint
		}
		_, _, _, winType := InferModelDefaults(id)
		if mc.CostTier == "included" && isSub {
			winType = "subscription"
		} else if mc.CostTier == "flat" {
			winType = "monthly"
		} else if mc.CostTier == "local" {
			winType = "unlimited"
		}
		prio := mc.Priority
		if prio <= 0 {
			if isSub {
				prio = 1 + i
			} else {
				prio = 10 + i
			}
		}
		tankID := "api-" + sanitizeID(id)
		if isSub {
			tankID = "sub-" + sanitizeID(strings.TrimPrefix(id, "sub/"))
		}
		t := brain.Tank{
			ID:            tankID,
			LogicalModel:  id,
			EngineAdapter: mc.Adapter,
			Endpoint:      endpoint,
			CostTier:      mc.CostTier,
			WindowType:    winType,
			RemainingPct:  100.0,
			Priority:      prio,
			Enabled:       mc.IsEnabled(),
		}
		if r.ForegroundModel() == "" && mc.IsEnabled() && mc.Tier != TierFrontier {
			r.SetForegroundModel(id)
		}
		if err := r.store.UpsertTank(ctx, &t); err != nil {
			return err
		}
	}
	return nil
}

// SetRolesConfig applies declarative role defaults (loaded from /etc/pantheon/config.yaml or PANTHEON_ROLES_JSON).
func (r *Router) SetRolesConfig(cfg RolesConfig) {
	cfg = sanitizeRolesConfig(cfg)
	r.mu.Lock()
	r.rolesConfig = cfg
	if r.foregroundModel == "" && cfg.Chat.Primary != "" {
		r.foregroundModel = cfg.Chat.Primary
	}
	r.mu.Unlock()
}

// RolesConfig returns a copy of the loaded declarative roles config.
func (r *Router) RolesConfig() RolesConfig {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.rolesConfig
}

func (r *Router) seedTanks(ctx context.Context, models []string, build func(i int, m string) brain.Tank) error {
	for i, raw := range models {
		if m := strings.TrimSpace(raw); m != "" {
			t := build(i, m)
			t.LogicalModel, t.RemainingPct, t.Enabled = m, 100.0, true
			if err := r.store.UpsertTank(ctx, &t); err != nil {
				return err
			}
		}
	}
	return nil
}

// SeedDefaultTanks upserts API tanks for all user-configured models.
func (r *Router) SeedDefaultTanks(ctx context.Context, llmEndpoint string, models []string) error {
	if len(models) == 0 {
		if fg := r.ForegroundModel(); fg != "" && !strings.HasPrefix(fg, "sub/") {
			models = []string{fg}
		} else {
			return nil
		}
	}
	return r.seedTanks(ctx, models, func(i int, m string) brain.Tank {
		if r.ForegroundModel() == "" {
			r.SetForegroundModel(m)
		}
		tier, window, lowerM := "metered", "unlimited", strings.ToLower(m)
		switch {
		case hasAnyPrefix(lowerM, "local/", "ollama/"):
			tier = "local"
		case hasAnyPrefix(lowerM, "alibaba/", "minimax/", "opencode-go/"):
			tier, window = "flat", "monthly"
		}
		return brain.Tank{ID: "api-" + sanitizeID(m), EngineAdapter: "api", Endpoint: llmEndpoint, CostTier: tier, WindowType: window, Priority: 10 + i}
	})
}

// PoolForModel maps a logical model name to its inferred quota pool using provider/subscription prefixes.
func PoolForModel(model string) string {
	_, _, pool, _ := InferModelDefaults(model)
	return pool
}

// NextCrossFamilyFallback returns the first candidate from a different provider or model family
// than currentModel, skipping failed models by lowercase model ID.
func NextCrossFamilyFallback(currentModel string, candidates []string, failed map[string]bool) string {
	cur := strings.TrimSpace(currentModel)
	curFam := providerOrModelFamily(cur)
	for _, raw := range candidates {
		c := strings.TrimSpace(raw)
		if c == "" || strings.EqualFold(c, cur) || failed[strings.ToLower(c)] {
			continue
		}
		if cur == "" {
			return c
		}
		cFam := providerOrModelFamily(c)
		if curFam != "" && cFam != "" {
			if cFam != curFam {
				return c
			}
			continue
		}
		return c
	}
	return ""
}

// SeedSubscriptionTanks upserts included-tier tanks for caller-provided sub/* models,
// inferring adapter/cost/pool from logical model prefixes or declarative ModelConfig.
func (r *Router) SeedSubscriptionTanks(ctx context.Context, subEndpoint string, models []string) error {
	if len(models) == 0 {
		return nil
	}
	return r.seedTanks(ctx, models, func(i int, m string) brain.Tank {
		adapter, costTier, _, _ := InferModelDefaults(m)
		if mc, ok := r.ModelConfigFor(m); ok {
			if mc.Adapter != "" {
				adapter = mc.Adapter
			}
			if mc.CostTier != "" {
				costTier = mc.CostTier
			}
		}
		return brain.Tank{ID: "sub-" + sanitizeID(strings.TrimPrefix(m, "sub/")), EngineAdapter: adapter, Endpoint: subEndpoint, CostTier: costTier, WindowType: "subscription", Priority: 1 + i}
	})
}

// EstimateCostUSD estimates incremental USD cost for a model turn based on cost tier.
func EstimateCostUSD(model string, inputTok, cachedTok, outputTok int) float64 {
	if hasAnyPrefix(strings.ToLower(model), "local/", "ollama/", "sub/", "alibaba/", "minimax/", "opencode-go/") {
		return 0
	}
	return EstimateListCostUSD(model, inputTok, cachedTok, outputTok)
}

// EstimateListCostUSD estimates equivalent public API list-price USD value regardless of subscription or flat tier.
func EstimateListCostUSD(model string, inputTok, cachedTok, outputTok int) float64 {
	m := strings.ToLower(model)
	if hasAnyPrefix(m, "local/", "ollama/") {
		return 0
	}
	inRate, outRate := 2.0, 8.0
	switch {
	case containsAny(m, "opus", "frontier", "pro-max"):
		inRate, outRate = 15.0, 75.0
	case containsAny(m, "flash-lite", "haiku", "mini", "nano", "lite", "flash"):
		inRate, outRate = 0.25, 1.25
	case containsAny(m, "sonnet", "pro", "codex"):
		inRate, outRate = 3.0, 15.0
	}
	inputTok = max(inputTok, 0)
	cachedTok = min(max(cachedTok, 0), inputTok)
	return (float64(inputTok-cachedTok)*inRate + float64(cachedTok)*inRate*0.1 + float64(max(outputTok, 0))*outRate) / 1_000_000.0
}

// ForegroundModel returns the currently pinned explicit foreground voice.
func (r *Router) ForegroundModel() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.foregroundModel
}

// SetForegroundModel switches the explicit foreground voice (never done silently).
func (r *Router) SetForegroundModel(model string) {
	r.mu.Lock()
	r.foregroundModel = strings.TrimSpace(model)
	r.mu.Unlock()
}

// StartTrial registers a timed model evaluation trial on a scope.
func (r *Router) StartTrial(scope, model string, days int) TrialWindow {
	if days <= 0 {
		days = 3
	}
	tw := TrialWindow{Scope: scope, Model: model, ExpiresAt: time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour)}
	r.mu.Lock()
	r.trials[scope] = tw
	r.mu.Unlock()
	return tw
}

// SelectTank pools tanks sharing the exact same logical_model and drains local -> expiring sub -> flat -> metered.
func (r *Router) SelectTank(ctx context.Context, logicalModel string) (*brain.Tank, error) {
	tanks, err := r.store.ListTanks(ctx)
	if err != nil {
		return nil, err
	}
	var matching []brain.Tank
	for _, t := range tanks {
		if t.Enabled && t.RemainingPct > 0 && t.LogicalModel == logicalModel {
			matching = append(matching, t)
		}
	}
	if len(matching) == 0 {
		return nil, fmt.Errorf("no tank with remaining headroom for model %q", logicalModel)
	}
	sort.Slice(matching, func(i, j int) bool {
		if ri, rj := tierRank(matching[i].CostTier), tierRank(matching[j].CostTier); ri != rj {
			return ri < rj
		}
		if matching[i].ResetAt != nil && matching[j].ResetAt != nil && !matching[i].ResetAt.Equal(*matching[j].ResetAt) {
			return matching[i].ResetAt.Before(*matching[j].ResetAt)
		}
		if matching[i].Priority != matching[j].Priority {
			return matching[i].Priority < matching[j].Priority
		}
		return matching[i].RemainingPct > matching[j].RemainingPct
	})
	chosen := matching[0]
	return &chosen, nil
}

// SelectForRole selects the best tank for a background capability role, respecting cross-family review when avoidModel is set.
func (r *Router) SelectForRole(ctx context.Context, role Role, scope, avoidModel string) (*brain.Tank, error) {
	if role == RoleBuilder && scope != "" {
		r.mu.RLock()
		tw, ok := r.trials[scope]
		r.mu.RUnlock()
		if ok && time.Now().UTC().Before(tw.ExpiresAt) {
			if t, err := r.SelectTank(ctx, tw.Model); err == nil {
				return t, nil
			}
		}
	}
	if dec := r.ResolveRole(ctx, role, strings.TrimPrefix(scope, "project:"), "", avoidModel); dec.Tank != nil {
		return dec.Tank, nil
	}
	tanks, err := r.store.ListTanks(ctx)
	if err != nil {
		return nil, err
	}
	avoidFam := modelFamily(avoidModel)
	var fallback *brain.Tank
	for i := range tanks {
		t := &tanks[i]
		if !t.Enabled || t.RemainingPct <= 0 {
			continue
		}
		if avoidFam == "" || modelFamily(t.LogicalModel) != avoidFam {
			cp := *t
			return &cp, nil
		}
		if fallback == nil {
			cp := *t
			fallback = &cp
		}
	}
	if fallback != nil {
		return fallback, nil
	}
	return nil, fmt.Errorf("no enabled tanks available for role %q", role)
}

// StatusLine builds a compact human-readable model and tank headroom summary.
func (r *Router) StatusLine(ctx context.Context) string {
	tanks, err := r.store.ListTanks(ctx)
	if err != nil {
		tanks = nil
	}
	return r.StatusLineForTanks(r.ForegroundModel(), tanks)
}

// StatusLineForTanks formats supplied headroom without reading the store.
func (r *Router) StatusLineForTanks(fg string, tanks []brain.Tank) string {
	if len(tanks) == 0 {
		return fmt.Sprintf("%s [direct]", r.DisplayName(fg))
	}
	byModel := make(map[string][]brain.Tank)
	var order []string
	for _, t := range tanks {
		if !t.Enabled {
			continue
		}
		if _, seen := byModel[t.LogicalModel]; !seen {
			order = append(order, t.LogicalModel)
		}
		byModel[t.LogicalModel] = append(byModel[t.LogicalModel], t)
	}
	var parts []string
	seen := make(map[string]bool)
	addModel := func(m string) {
		list, ok := byModel[m]
		name := r.DisplayName(m)
		if !ok || seen[strings.ToLower(name)] {
			return
		}
		sub := make([]string, len(list))
		for i, t := range list {
			sub[i] = fmt.Sprintf("%s %d%% left", t.CostTier, int(t.RemainingPct))
		}
		seen[strings.ToLower(name)] = true
		parts = append(parts, fmt.Sprintf("%s [%s]", name, strings.Join(sub, " + ")))
	}
	addModel(fg)
	for _, m := range order {
		if m != fg && len(parts) < 4 {
			addModel(m)
		}
	}
	return strings.Join(parts, " | ")
}

func tierRank(tier string) int {
	switch tier {
	case "local":
		return 0
	case "included", "sub":
		return 1
	case "flat":
		return 2
	default:
		return 3
	}
}

func modelFamily(m string) string {
	m = strings.ToLower(m)
	for _, e := range [][2]string{
		{"gemini", "gemini"}, {"claude", "anthropic"}, {"anthropic", "anthropic"},
		{"gpt", "openai"}, {"openai", "openai"}, {"codex", "openai"},
		{"deepseek", "deepseek"}, {"qwen", "qwen"}, {"minimax", "minimax"},
	} {
		if strings.Contains(m, e[0]) {
			return e[1]
		}
	}
	return ""
}

func providerOrModelFamily(m string) string {
	if fam := modelFamily(m); fam != "" {
		return fam
	}
	lower := strings.ToLower(strings.TrimSpace(m))
	if lower == "" {
		return ""
	}
	parts := strings.Split(lower, "/")
	if len(parts) >= 3 && parts[0] == "sub" {
		return parts[1]
	}
	if len(parts) >= 2 {
		return parts[0]
	}
	return lower
}

func shortModelName(m string) string {
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		return m[idx+1:]
	}
	return m
}

var idReplacer = strings.NewReplacer("/", "-", ".", "-", ":", "-", " ", "-")

func sanitizeID(s string) string { return strings.ToLower(idReplacer.Replace(s)) }

func hasAnyPrefix(s string, prefixes ...string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(s, p) })
}

func containsAny(s string, subs ...string) bool {
	return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(s, sub) })
}
