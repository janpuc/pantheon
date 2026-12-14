package router

import (
	"context"
	"fmt"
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
	return &Router{
		store:           store,
		foregroundModel: strings.TrimSpace(defaultForeground),
		trials:          make(map[string]TrialWindow),
	}
}

// SetRolesConfig applies declarative role defaults (loaded from /etc/pantheon/config.yaml or PANTHEON_ROLES_JSON).
// Precedence: runtime DB override > config.yaml > dynamic default derived from configured models.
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

// SeedDefaultTanks upserts API tanks for all user-configured models.
// When models is empty, only the configured foreground model (if any) is seeded (zero hardcoded vendor models).
func (r *Router) SeedDefaultTanks(ctx context.Context, llmEndpoint string, models []string) error {
	if len(models) == 0 {
		if fg := r.ForegroundModel(); fg != "" && !strings.HasPrefix(fg, "sub/") {
			models = []string{fg}
		} else {
			return nil
		}
	}
	for i, m := range models {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if r.ForegroundModel() == "" {
			r.SetForegroundModel(m)
		}
		tier := "metered"
		window := "unlimited"
		lowerM := strings.ToLower(m)
		switch {
		case strings.HasPrefix(lowerM, "local/"), strings.HasPrefix(lowerM, "ollama/"):
			tier = "local"
		case strings.HasPrefix(lowerM, "alibaba/"), strings.HasPrefix(lowerM, "minimax/"), strings.HasPrefix(lowerM, "opencode-go/"):
			tier = "flat"
			window = "monthly"
		}
		t := &brain.Tank{
			ID:            "api-" + sanitizeID(m),
			LogicalModel:  m,
			EngineAdapter: "api",
			Endpoint:      llmEndpoint,
			CostTier:      tier,
			WindowType:    window,
			RemainingPct:  100.0,
			Priority:      10 + i,
			Enabled:       true,
		}
		if err := r.store.UpsertTank(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

// SeedSubscriptionTanks upserts included-tier tanks for configured sub/* models.
func (r *Router) SeedSubscriptionTanks(ctx context.Context, subEndpoint string, models []string) error {
	for i, raw := range models {
		m := strings.TrimSpace(raw)
		if m == "" {
			continue
		}
		adapter := "pi-rpc"
		lower := strings.ToLower(m)
		switch {
		case strings.HasPrefix(lower, "sub/claude/"):
			adapter = "claude-cli"
		case strings.HasPrefix(lower, "sub/codex/"):
			adapter = "codex-cli"
		case strings.HasPrefix(lower, "sub/agy/"):
			adapter = "acp"
		}
		t := &brain.Tank{
			ID:            "sub-" + sanitizeID(strings.TrimPrefix(m, "sub/")),
			LogicalModel:  m,
			EngineAdapter: adapter,
			Endpoint:      subEndpoint,
			CostTier:      "included",
			WindowType:    "subscription",
			RemainingPct:  100.0,
			Priority:      1 + i,
			Enabled:       true,
		}
		if err := r.store.UpsertTank(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

// EstimateCostUSD estimates incremental USD cost for a model turn based on cost tier.
func EstimateCostUSD(model string, inputTok, cachedTok, outputTok int) float64 {
	m := strings.ToLower(model)
	if strings.HasPrefix(m, "local/") || strings.HasPrefix(m, "ollama/") || strings.HasPrefix(m, "sub/") || strings.HasPrefix(m, "alibaba/") || strings.HasPrefix(m, "minimax/") || strings.HasPrefix(m, "opencode-go/") {
		return 0
	}
	return EstimateListCostUSD(model, inputTok, cachedTok, outputTok)
}

// EstimateListCostUSD estimates equivalent public API list-price USD value regardless of subscription or flat tier.
func EstimateListCostUSD(model string, inputTok, cachedTok, outputTok int) float64 {
	m := strings.ToLower(model)
	if strings.HasPrefix(m, "local/") || strings.HasPrefix(m, "ollama/") {
		return 0
	}
	inRate, outRate := 2.0, 8.0 // USD per 1M tokens default
	switch {
	case strings.Contains(m, "opus"):
		inRate, outRate = 15.0, 75.0
	case strings.Contains(m, "flash-lite"), strings.Contains(m, "haiku"), strings.Contains(m, "minimax"), strings.Contains(m, "deepseek"):
		inRate, outRate = 0.25, 1.25
	case strings.Contains(m, "hydrogen"), strings.Contains(m, "carbon"), strings.Contains(m, "qwen3.8-flash"):
		inRate, outRate = 0.50, 2.50
	case strings.Contains(m, "sonnet"), strings.Contains(m, "neon"), strings.Contains(m, "sol"), strings.Contains(m, "astra"), strings.Contains(m, "qwen3.8-max"):
		inRate, outRate = 3.0, 15.0
	}
	billableIn := inputTok - cachedTok
	if billableIn < 0 {
		billableIn = 0
	}
	return (float64(billableIn)*inRate + float64(cachedTok)*inRate*0.1 + float64(outputTok)*outRate) / 1_000_000.0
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
	defer r.mu.Unlock()
	r.foregroundModel = strings.TrimSpace(model)
}

// StartTrial registers a timed model evaluation trial on a scope.
func (r *Router) StartTrial(scope, model string, days int) TrialWindow {
	if days <= 0 {
		days = 3
	}
	tw := TrialWindow{
		Scope:     scope,
		Model:     model,
		ExpiresAt: time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour),
	}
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
		if !t.Enabled || t.RemainingPct <= 0 {
			continue
		}
		if t.LogicalModel == logicalModel {
			matching = append(matching, t)
		}
	}
	if len(matching) == 0 {
		return nil, fmt.Errorf("no tank with remaining headroom for model %q", logicalModel)
	}
	sort.Slice(matching, func(i, j int) bool {
		ri, rj := tierRank(matching[i].CostTier), tierRank(matching[j].CostTier)
		if ri != rj {
			return ri < rj
		}
		// Prefer expiring windows sooner.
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

// SelectForRole selects the best tank for a background capability role, respecting cross-family review when avoidFamily is set.
func (r *Router) SelectForRole(ctx context.Context, role Role, scope string, avoidModel string) (*brain.Tank, error) {
	// Check active trial override for builder role.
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
	// Fallback to any enabled tank with headroom.
	tanks, err := r.store.ListTanks(ctx)
	if err != nil {
		return nil, err
	}
	avoidFam := modelFamily(avoidModel)
	for _, t := range tanks {
		if t.Enabled && t.RemainingPct > 0 && (avoidFam == "" || modelFamily(t.LogicalModel) != avoidFam) {
			cp := t
			return &cp, nil
		}
	}
	for _, t := range tanks {
		if t.Enabled && t.RemainingPct > 0 {
			cp := t
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("no enabled tanks available for role %q", role)
}

func nowUTC() time.Time {
	return time.Now().UTC()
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
		var sub []string
		for _, t := range list {
			sub = append(sub, fmt.Sprintf("%s %.0f%%", t.CostTier, t.RemainingPct))
		}
		parts = append(parts, fmt.Sprintf("%s [%s]", shortModelName(m), strings.Join(sub, " + ")))
	}
	addModel(fg)
	for _, m := range order {
		if m == fg || len(parts) >= 4 {
			continue
		}
		addModel(m)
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
	switch {
	case strings.Contains(m, "gemini"):
		return "gemini"
	case strings.Contains(m, "claude"), strings.Contains(m, "anthropic"):
		return "anthropic"
	case strings.Contains(m, "gpt"), strings.Contains(m, "openai"):
		return "openai"
	case strings.Contains(m, "deepseek"):
		return "deepseek"
	case strings.Contains(m, "qwen"):
		return "qwen"
	case strings.Contains(m, "minimax"):
		return "minimax"
	default:
		return ""
	}
}

func shortModelName(m string) string {
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		return m[idx+1:]
	}
	return m
}

func sanitizeID(s string) string {
	r := strings.NewReplacer("/", "-", ".", "-", ":", "-", " ", "-")
	return strings.ToLower(r.Replace(s))
}
