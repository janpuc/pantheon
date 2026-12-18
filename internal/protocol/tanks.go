package protocol

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
)

// EnrichedTank augments a persisted brain.Tank with live quota windows, probe status, and rolling speed.
type EnrichedTank struct {
	brain.Tank
	Configured   bool                `json:"configured"`
	DisplayName  string              `json:"display_name"`
	Status       string              `json:"status"`
	Pool         string              `json:"pool,omitempty"`
	Tier         string              `json:"tier,omitempty"`
	ProbeStatus  usage.QuotaStatus   `json:"probe_status,omitempty"`
	Stale        bool                `json:"stale,omitempty"`
	Windows      []usage.QuotaWindow `json:"windows,omitempty"`
	QuotaNote    string              `json:"quota_note,omitempty"`
	AvgTokPerSec float64             `json:"avg_tok_per_sec,omitempty"`
	LastTTFTMs   int64               `json:"last_ttft_ms,omitempty"`
}

// EnrichedTankUsage adds estimated API list-price value and subscription savings to TankUsage.
type EnrichedTankUsage struct {
	brain.TankUsage
	ListCostUSD float64 `json:"list_cost_usd"`
	SavedUSD    float64 `json:"saved_usd"`
}

func (s *Server) enrichTanksWithQuotas(tanks []brain.Tank, all bool, snap map[string]usage.PlanQuota) []EnrichedTank {
	now := time.Now().UTC()
	hasCatalog := s.hasModelCatalog()
	out := make([]EnrichedTank, 0, len(tanks))
	for _, t := range tanks {
		avgTokSec, lastTTFT := s.getModelSpeed(t.LogicalModel)
		pool := usage.PoolForModel(t.LogicalModel)
		tier, displayName := "", t.LogicalModel
		configured := t.Enabled
		if s.Router != nil {
			if p := s.Router.PoolForModel(t.LogicalModel); p != "" {
				pool = p
			}
			tier, displayName = string(s.Router.ModelTier(t.LogicalModel)), s.Router.DisplayName(t.LogicalModel)
			if hasCatalog {
				mc, ok := s.Router.ModelConfigFor(t.LogicalModel)
				configured = ok && mc.IsEnabled()
			}
		}
		et := EnrichedTank{Tank: t, Configured: configured, DisplayName: displayName, Pool: pool, Tier: tier, QuotaNote: usage.QuotaNoteForModel(t.LogicalModel), AvgTokPerSec: avgTokSec, LastTTFTMs: lastTTFT}
		if !all && !visibleTank(et, hasCatalog) {
			continue
		}
		if pq, ok := snap[et.Pool]; et.Pool != "" && ok && pq.Status != usage.StatusUnconfigured {
			et.RemainingPct, et.ResetAt, et.Windows = usage.EffectiveForModel(pq, t.LogicalModel, now)
			et.ProbeStatus, et.Stale = pq.Status, pq.Stale
		}
		switch {
		case !et.Configured || !et.Enabled:
			et.Status = "unconfigured"
		case et.RemainingPct <= 0:
			et.Status = "empty"
		case et.Stale || (et.CostTier == "included" || et.CostTier == "flat") && et.ProbeStatus != "" && et.ProbeStatus != usage.StatusOK:
			et.Status = "stale"
		case et.RemainingPct < 15:
			et.Status = "low"
		default:
			et.Status = "ok"
		}
		out = append(out, et)
	}
	return out
}

func (s *Server) enrichedTankUsage(ctx context.Context) []EnrichedTankUsage {
	raw, _ := s.Brain.Store.ListTankUsage(ctx)
	out := make([]EnrichedTankUsage, len(raw))
	for i, u := range raw {
		listUSD := router.EstimateListCostUSD(u.LogicalModel, int(u.InputTokens), int(u.CachedTokens), int(u.OutputTokens))
		savedUSD := roundUSD(max(listUSD-u.CostUSD, 0))
		u.CostUSD = roundUSD(u.CostUSD)
		out[i] = EnrichedTankUsage{TankUsage: u, ListCostUSD: roundUSD(listUSD), SavedUSD: savedUSD}
	}
	return out
}

func (s *Server) tanksSnapshotHandler(refresh bool) http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if refresh && s.Usage != nil {
			s.Usage.Refresh(r.Context())
		}
		tanks, err := s.Brain.Store.ListTanks(r.Context())
		if err != nil {
			return nil, err
		}
		policies, _ := s.Router.EffectivePolicies(r.Context(), "")
		snap := s.quotaSnapshot()
		fg := chatPolicyModel(policies, s.Router.ForegroundModel())
		enriched := s.enrichTanksWithQuotas(tanks, r.URL.Query().Get("all") == "true", snap)
		quotas := s.describePools(snap, policies, fg)
		if refresh {
			s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "quotas"})
		}
		return map[string]any{
			"foreground_model": fg, "display_name": s.Router.DisplayName(fg), "status_line": s.statusLine(fg, enriched),
			"tanks": enriched, "quotas": quotas, "usage": s.enrichedTankUsage(r.Context()),
		}, nil
	})
}

func roundUSD(v float64) float64 { return math.Round(v*10_000) / 10_000 }

func (s *Server) quotaSnapshot() map[string]usage.PlanQuota {
	if s.Usage != nil {
		return s.Usage.Snapshot()
	}
	return nil
}

// hasModelCatalog reports whether a declarative models catalog is configured.
func (s *Server) hasModelCatalog() bool {
	return s.Router != nil && len(s.Router.ModelsConfig()) > 0
}

// visibleTank keeps the strict configured and tiered filter only when a declarative catalog exists.
// Without a catalog the enabled legacy gateway and subscription models stay in the default list.
func visibleTank(t EnrichedTank, hasCatalog bool) bool {
	if !hasCatalog {
		return t.Configured
	}
	return t.Configured && t.Tier != ""
}

func (s *Server) statusLine(fg string, enriched []EnrichedTank) string {
	hasCatalog := s.hasModelCatalog()
	tanks := make([]brain.Tank, 0, len(enriched))
	for _, t := range enriched {
		if visibleTank(t, hasCatalog) {
			tanks = append(tanks, t.Tank)
		}
	}
	return s.Router.StatusLineForTanks(fg, tanks)
}

type quotaModel struct {
	Model       string `json:"model"`
	DisplayName string `json:"display_name"`
}

type lowPoolWarning struct {
	Pool      string      `json:"pool"`
	PoolLabel string      `json:"pool_label"`
	Window    string      `json:"window"`
	LeftPct   int         `json:"left_pct"`
	ResetAt   *time.Time  `json:"reset_at"`
	NextModel *quotaModel `json:"next_model"`
}

func chatPolicyModel(policies []router.PolicyView, fallback string) string {
	for _, policy := range policies {
		if policy.Role == router.RoleChat && policy.PrimaryModel != "" {
			return policy.PrimaryModel
		}
	}
	return fallback
}

func (s *Server) describePools(snap map[string]usage.PlanQuota, policies []router.PolicyView, fg string) []usage.PlanQuota {
	out := make([]usage.PlanQuota, 0, len(snap))
	// The aggregate Google pool only exists for older clients. Once the two
	// independent pools are known and no role routes to the aggregate it would
	// show the same windows twice, so it is left out.
	_, hasGemini := snap["google-gemini"]
	_, hasOther := snap["google-claude-gpt"]
	for _, q := range snap {
		q.Active = fg != "" && q.Pool == s.Router.PoolForModel(fg)
		q.Roles = []string{}
		if q.Label == "" {
			q.Label = usage.PoolLabel(q.Pool)
		}
		if w, ok := usage.LimitingWindow(q.Windows); ok {
			q.Label = usage.PoolLabel(q.Pool) + " " + usage.WindowLabel(q.Pool, w)
			if q.Pool == "google-gemini" || q.Pool == "google-claude-gpt" || q.Pool == "google-ai-ultra" {
				q.Label = usage.PoolLabel(q.Pool)
			}
		}
		for _, pol := range policies {
			if !pol.Enabled {
				continue
			}
			if s.Router.PoolForModel(pol.PrimaryModel) == q.Pool {
				q.Roles = append(q.Roles, string(pol.Role))
			}
			for i, fb := range pol.Fallbacks {
				if s.Router.PoolForModel(fb) == q.Pool {
					q.Roles = append(q.Roles, fmt.Sprintf("%s fallback %d", pol.Role, i+1))
				}
			}
		}
		if q.Pool == usage.LegacyGooglePool && (hasGemini || hasOther) && !q.Active && len(q.Roles) == 0 {
			continue
		}
		out = append(out, q)
	}
	usage.SortPools(out)
	return out
}

func (s *Server) describeLowPool(snap map[string]usage.PlanQuota, policies []router.PolicyView, foreground string) *lowPoolWarning {
	q, ok := snap[s.Router.PoolForModel(foreground)]
	if !ok || q.Status == usage.StatusUnconfigured {
		return nil
	}
	left, reset, windows := usage.EffectiveForModel(q, foreground, time.Now())
	if left >= 15 {
		return nil
	}
	window := "rate limit"
	if w, ok := usage.LimitingWindow(windows); ok && q.LimitedUntil == nil {
		window = usage.WindowLabel(q.Pool, w)
	}
	warning := &lowPoolWarning{Pool: q.Pool, PoolLabel: usage.PoolLabel(q.Pool), Window: window, LeftPct: int(left), ResetAt: reset}
	for _, p := range policies {
		if p.Role == router.RoleChat {
			for _, next := range p.Fallbacks {
				if next != "" && next != foreground {
					warning.NextModel = &quotaModel{Model: next, DisplayName: s.Router.DisplayName(next)}
					break
				}
			}
			break
		}
	}
	return warning
}

func (s *Server) addCostHints(policies []router.PolicyView, snap map[string]usage.PlanQuota) {
	for i := range policies {
		p := &policies[i]
		if p.Role != router.RoleDeep || p.PrimaryModel == "" {
			continue
		}
		pool := s.Router.PoolForModel(p.PrimaryModel)
		p.CostHint = &router.CostHint{DisplayName: p.DisplayName, PoolLabel: usage.PoolLabel(pool)}
		if q, ok := snap[pool]; ok && q.Status != usage.StatusUnconfigured {
			left, _, windows := usage.EffectiveForModel(q, p.PrimaryModel, time.Now())
			pct := int(left)
			p.CostHint.LeftPct = &pct
			if w, ok := usage.LimitingWindow(windows); ok && q.LimitedUntil == nil {
				p.CostHint.PoolLabel += " " + usage.WindowLabel(pool, w)
			}
		}
	}
}
