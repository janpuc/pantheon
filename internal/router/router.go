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
	mu              sync.RWMutex
	store           *brain.Store
	foregroundModel string
	rolesConfig     RolesConfig
	trials          map[string]TrialWindow
}

// New creates a Tank Router backed by the Pantheon store.
func New(store *brain.Store, defaultForeground string) *Router {
	return &Router{store: store, foregroundModel: strings.TrimSpace(defaultForeground), trials: make(map[string]TrialWindow)}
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

// ModelTier classifies a model in Pantheon's 4-tier efficiency-first hierarchy.
type ModelTier int

const (
	TierFrontier  ModelTier = 0 // Request-only (/deep, explicit override); never in default workhorse roles.
	TierWorkhorse ModelTier = 1 // Primary daily chat/code/review workhorses.
	TierFast      ModelTier = 2 // Fast/bulk sparks and flat-rate flash models.
	TierLocal     ModelTier = 3 // Zero-cost local / micro-task models.
)

// BuiltinTankSpec describes a built-in subscription tank's adapter, cost tier, quota pool, and hierarchy tier.
type BuiltinTankSpec struct {
	LogicalModel string
	Adapter      string
	CostTier     string
	Pool         string
	Tier         ModelTier
}

var builtinSubTanks = []BuiltinTankSpec{
	// Tier 0 Frontier (strictly request-only / deep role)
	{LogicalModel: "sub/claude/claude-fable-5-2", Adapter: "claude-cli", CostTier: "included", Pool: "claude", Tier: TierFrontier},
	{LogicalModel: "sub/codex/gpt-6.3-astra", Adapter: "codex-cli", CostTier: "included", Pool: "chatgpt", Tier: TierFrontier},
	{LogicalModel: "sub/google-ai-ultra/gemini-4-carbon", Adapter: "pi-rpc", CostTier: "included", Pool: "google", Tier: TierFrontier},

	// Tier 1 Workhorse
	{LogicalModel: "sub/codex/gpt-6.2-sol", Adapter: "codex-cli", CostTier: "included", Pool: "chatgpt", Tier: TierWorkhorse},
	{LogicalModel: "sub/agy/gemini-4-neon", Adapter: "acp", CostTier: "included", Pool: "google", Tier: TierWorkhorse},
	{LogicalModel: "sub/claude/claude-opus-5-5", Adapter: "claude-cli", CostTier: "included", Pool: "claude", Tier: TierWorkhorse},
	{LogicalModel: "sub/claude/claude-sonnet-5-5", Adapter: "claude-cli", CostTier: "included", Pool: "claude", Tier: TierWorkhorse},

	// Tier 2 Fast / Bulk
	{LogicalModel: "sub/agy/gemini-4-hydrogen", Adapter: "acp", CostTier: "included", Pool: "google", Tier: TierFast},
	{LogicalModel: "sub/google-ai-ultra/gemini-3.5-flash-lite", Adapter: "pi-rpc", CostTier: "included", Pool: "google", Tier: TierFast},
}

var frontierBaseModels = []string{
	"claude-fable-5-2",
	"gpt-6.3-astra",
	"gemini-4-carbon",
}

// BuiltinSubscriptionTanks returns a copy of Pantheon's built-in subscription tank specifications.
func BuiltinSubscriptionTanks() []BuiltinTankSpec {
	out := make([]BuiltinTankSpec, len(builtinSubTanks))
	copy(out, builtinSubTanks)
	return out
}

// BuiltinSubscriptionTank looks up a built-in subscription tank specification by logical model ID.
func BuiltinSubscriptionTank(model string) (BuiltinTankSpec, bool) {
	norm := strings.ToLower(strings.TrimSpace(model))
	for _, spec := range builtinSubTanks {
		if strings.ToLower(spec.LogicalModel) == norm {
			return spec, true
		}
	}
	return BuiltinTankSpec{}, false
}

// BuiltinSubscriptionTankModels returns the logical model IDs of all built-in subscription tanks.
func BuiltinSubscriptionTankModels() []string {
	out := make([]string, len(builtinSubTanks))
	for i, spec := range builtinSubTanks {
		out[i] = spec.LogicalModel
	}
	return out
}

// PoolForModel maps a logical model name to its backing quota pool, or "" for metered/local models.
func PoolForModel(model string) string {
	if spec, ok := BuiltinSubscriptionTank(model); ok {
		return spec.Pool
	}
	m := strings.ToLower(strings.TrimSpace(model))
	for _, entry := range [][2]string{
		{"sub/agy/", "google"}, {"sub/google-ai-ultra/", "google"}, {"sub/claude/", "claude"},
		{"sub/codex/", "chatgpt"}, {"minimax/", "minimax"}, {"opencode-go/", "opencode-go"},
	} {
		if strings.HasPrefix(m, entry[0]) {
			return entry[1]
		}
	}
	return ""
}

// IsFrontierModel reports whether modelID refers to a Tier 0 Frontier model
// (claude-fable-5-2, gpt-6.3-astra, gemini-4-carbon) regardless of provider prefix.
func IsFrontierModel(modelID string) bool {
	bare := shortModelName(strings.ToLower(strings.TrimSpace(modelID)))
	if bare == "" {
		return false
	}
	for _, f := range frontierBaseModels {
		if bare == f || strings.HasPrefix(bare, f+"-") {
			return true
		}
	}
	return false
}

// NextCrossFamilyFallback returns the first candidate from a different provider/model family
// than currentModel, or "" if no cross-family candidate exists.
func NextCrossFamilyFallback(currentModel string, candidates []string) string {
	cur := strings.TrimSpace(currentModel)
	curFam := providerOrModelFamily(cur)
	for _, raw := range candidates {
		c := strings.TrimSpace(raw)
		if c == "" || strings.EqualFold(c, cur) {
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

// SeedSubscriptionTanks upserts included-tier tanks for configured sub/* models.
// When models is empty, it seeds Pantheon's built-in subscription tank catalog.
func (r *Router) SeedSubscriptionTanks(ctx context.Context, subEndpoint string, models []string) error {
	if len(models) == 0 {
		models = BuiltinSubscriptionTankModels()
	}
	return r.seedTanks(ctx, models, func(i int, m string) brain.Tank {
		adapter, costTier := "pi-rpc", "included"
		if spec, ok := BuiltinSubscriptionTank(m); ok {
			adapter, costTier = spec.Adapter, spec.CostTier
		} else {
			lower := strings.ToLower(m)
			switch {
			case strings.HasPrefix(lower, "sub/claude/"):
				adapter = "claude-cli"
			case strings.HasPrefix(lower, "sub/codex/"):
				adapter = "codex-cli"
			case strings.HasPrefix(lower, "sub/agy/"):
				adapter = "acp"
			}
		}
		return brain.Tank{ID: "sub-" + sanitizeID(strings.TrimPrefix(m, "sub/")), EngineAdapter: adapter, Endpoint: subEndpoint, CostTier: costTier, WindowType: "subscription", Priority: 1 + i}
	})
}

// SeedBuiltinSubscriptionTanks upserts all built-in subscription tanks for subEndpoint.
func (r *Router) SeedBuiltinSubscriptionTanks(ctx context.Context, subEndpoint string) error {
	return r.SeedSubscriptionTanks(ctx, subEndpoint, BuiltinSubscriptionTankModels())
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
	case containsAny(m, "opus", "fable"):
		inRate, outRate = 15.0, 75.0
	case containsAny(m, "flash-lite", "haiku", "minimax", "deepseek"):
		inRate, outRate = 0.25, 1.25
	case containsAny(m, "hydrogen", "carbon", "qwen3.8-flash"):
		inRate, outRate = 0.50, 2.50
	case containsAny(m, "sonnet", "neon", "sol", "astra", "qwen3.8-max"):
		inRate, outRate = 3.0, 15.0
	}
	return (float64(max(inputTok-cachedTok, 0))*inRate + float64(cachedTok)*inRate*0.1 + float64(outputTok)*outRate) / 1_000_000.0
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
	if err != nil || len(tanks) == 0 {
		return fmt.Sprintf("%s [direct]", shortModelName(r.ForegroundModel()))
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
	fg := r.ForegroundModel()
	var parts []string
	addModel := func(m string) {
		list, ok := byModel[m]
		if !ok {
			return
		}
		sub := make([]string, len(list))
		for i, t := range list {
			sub[i] = fmt.Sprintf("%s %.0f%%", t.CostTier, t.RemainingPct)
		}
		parts = append(parts, fmt.Sprintf("%s [%s]", shortModelName(m), strings.Join(sub, " + ")))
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
