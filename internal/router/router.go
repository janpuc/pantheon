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

// SeedSubscriptionTanks upserts included-tier tanks for configured sub/* models.
func (r *Router) SeedSubscriptionTanks(ctx context.Context, subEndpoint string, models []string) error {
	return r.seedTanks(ctx, models, func(i int, m string) brain.Tank {
		adapter, lower := "pi-rpc", strings.ToLower(m)
		switch {
		case strings.HasPrefix(lower, "sub/claude/"):
			adapter = "claude-cli"
		case strings.HasPrefix(lower, "sub/codex/"):
			adapter = "codex-cli"
		case strings.HasPrefix(lower, "sub/agy/"):
			adapter = "acp"
		}
		return brain.Tank{ID: "sub-" + sanitizeID(strings.TrimPrefix(m, "sub/")), EngineAdapter: adapter, Endpoint: subEndpoint, CostTier: "included", WindowType: "subscription", Priority: 1 + i}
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
	case strings.Contains(m, "opus"):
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
		{"gpt", "openai"}, {"openai", "openai"}, {"deepseek", "deepseek"}, {"qwen", "qwen"}, {"minimax", "minimax"},
	} {
		if strings.Contains(m, e[0]) {
			return e[1]
		}
	}
	return ""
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
