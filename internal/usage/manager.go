package usage

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/httpclient"
	"github.com/janpuc/pantheon/internal/notify"
)

// MetricsSink exports normalized quota readings to Prometheus gauges without creating a package cycle.
type MetricsSink interface {
	ObserveQuota(pool string, ok bool, windows []QuotaWindow, effectiveRem float64, nextReset *time.Time)
}

// Manager coordinates periodic and on-demand quota probes, fault-isolated caching,
// reactive rate-limit fallback, tank table updates, Prometheus gauges, and Pushover hysteresis.
type Manager struct {
	mu                                      sync.RWMutex
	store                                   *brain.Store
	poolForModel                            func(string) string
	onChange                                func()
	notifier                                notify.Notifier
	metrics                                 MetricsSink
	logger                                  *slog.Logger
	httpClient                              *http.Client
	publicURL, subRunnerURL, subRunnerToken string
	minimaxKey, opencodeKey                 string
	staleAfter                              time.Duration
	warnThreshold, rearmThreshold           float64
	nowFn                                   func() time.Time
	fetchSubFn                              func(ctx context.Context) (map[string]PlanQuota, error)
	probeMinimaxFn, probeOpencodeFn         func(ctx context.Context) PlanQuota
	samples                                 map[string][]quotaSample
	quotas                                  map[string]PlanQuota
	alerted                                 map[string]bool
}

// Config configures the quota Manager.
type Config struct {
	Store                                   *brain.Store
	PoolForModel                            func(string) string
	OnChange                                func()
	Notifier                                notify.Notifier
	Metrics                                 MetricsSink
	Logger                                  *slog.Logger
	PublicURL, SubRunnerURL, SubRunnerToken string
	MinimaxAPIKey, OpencodeAPIKey           string
	StaleAfter                              time.Duration
}

// NewManager creates a schema-drift-resilient quota probe manager.
func NewManager(cfg Config) *Manager {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = 20 * time.Minute
	}
	if cfg.PoolForModel == nil {
		cfg.PoolForModel = PoolForModel
	}
	m := &Manager{
		poolForModel: cfg.PoolForModel, onChange: cfg.OnChange, samples: make(map[string][]quotaSample),
		store: cfg.Store, notifier: cfg.Notifier, publicURL: cfg.PublicURL, metrics: cfg.Metrics, logger: cfg.Logger,
		subRunnerURL: cfg.SubRunnerURL, subRunnerToken: cfg.SubRunnerToken, minimaxKey: cfg.MinimaxAPIKey, opencodeKey: cfg.OpencodeAPIKey,
		httpClient: httpclient.New(35 * time.Second), staleAfter: cfg.StaleAfter, warnThreshold: 85.0, rearmThreshold: 75.0,
		nowFn: func() time.Time { return time.Now().UTC() }, quotas: make(map[string]PlanQuota), alerted: make(map[string]bool),
	}
	m.fetchSubFn = func(ctx context.Context) (map[string]PlanQuota, error) {
		return FetchSubRunnerUsage(ctx, m.subRunnerURL, m.subRunnerToken, m.httpClient)
	}
	m.probeMinimaxFn = func(ctx context.Context) PlanQuota { return ProbeMinimax(ctx, m.minimaxKey, m.httpClient) }
	m.probeOpencodeFn = func(ctx context.Context) PlanQuota { return ProbeOpencodeGo(ctx, m.opencodeKey, m.httpClient) }
	return m
}

// Refresh executes all configured probes in parallel with strict fault isolation and updates tanks + metrics.
func (m *Manager) Refresh(ctx context.Context) map[string]PlanQuota {
	now, collected := m.nowFn(), make(map[string]PlanQuota)
	var colMu sync.Mutex
	var wg sync.WaitGroup

	if m.subRunnerURL != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			subQuotas, err := m.fetchSubFn(ctx)
			colMu.Lock()
			defer colMu.Unlock()
			if err != nil {
				m.logger.Warn("sub-runner usage fetch failed", "err", err)
				for _, pool := range []string{"google-gemini", "google-claude-gpt", "google-ai-ultra", "chatgpt", "claude"} {
					collected[pool] = PlanQuota{Pool: pool, Label: PoolLabel(pool), Status: StatusStale, Error: err.Error(), CheckedAt: now}
				}
				return
			}
			for pool, q := range subQuotas {
				if q.Pool == "" {
					q.Pool = pool
				}
				if pool == LegacyGooglePool {
					for key, bucket := range splitGoogleQuota(q, now) {
						if key == LegacyGooglePool {
							collected[key] = bucket
							continue
						}
						if _, supplied := subQuotas[key]; !supplied {
							collected[key] = bucket
						}
					}
					continue
				}
				collected[pool] = q
			}
			if _, ok := collected[LegacyGooglePool]; !ok {
				if agg, ok := mergeGoogleBuckets(now, collected["google-gemini"], collected["google-claude-gpt"]); ok {
					collected[LegacyGooglePool] = agg
				}
			}
		}()
	}
	for pool, probe := range map[string]func(context.Context) PlanQuota{"minimax": m.probeMinimaxFn, "opencode-go": m.probeOpencodeFn} {
		wg.Add(1)
		go func(p string, fn func(context.Context) PlanQuota) {
			defer wg.Done()
			q := fn(ctx)
			colMu.Lock()
			collected[p] = q
			colMu.Unlock()
		}(pool, probe)
	}
	wg.Wait()

	var alerts []PlanQuota
	m.mu.Lock()
	for pool, raw := range collected {
		var prevPtr *PlanQuota
		if prev, ok := m.quotas[pool]; ok {
			if prev.CheckedAt.After(now) {
				continue
			}
			prevPtr = &prev
		}
		merged := MergePlanQuota(prevPtr, raw, now, m.staleAfter)
		m.quotas[pool] = merged
		if w, ok := LimitingWindow(merged.Windows); ok && merged.Status == StatusOK {
			samples := m.samples[pool]
			for len(samples) > 0 && samples[0].at.Before(now.Add(-time.Hour)) {
				samples = samples[1:]
			}
			m.samples[pool] = append(samples, quotaSample{at: now, window: w})
		}
		if merged.Status != StatusUnconfigured {
			if merged.EffectiveUsedPct >= m.warnThreshold && !m.alerted[pool] {
				m.alerted[pool] = true
				alerts = append(alerts, merged)
			} else if merged.EffectiveUsedPct < m.rearmThreshold {
				m.alerted[pool] = false
			}
		}
	}
	snap := m.snapshotLocked(now)
	m.mu.Unlock()

	m.syncDownstream(ctx, snap, now)
	for _, a := range alerts {
		m.sendQuotaAlert(ctx, a)
	}
	return snap
}

// RecordLimitError intercepts a live 429 or quota-exhaustion error and immediately zeroes that pool until reset.
func (m *Manager) RecordLimitError(ctx context.Context, model, errText string) {
	pool := m.poolForModel(model)
	if !IsQuotaError(errText) || pool == "" {
		return
	}
	now := m.nowFn()
	until := LimitedUntilFrom(errText, now)

	m.mu.Lock()
	cur := m.quotas[pool]
	if cur.Pool == "" {
		cur.Pool, cur.Label, cur.Status = pool, PoolLabel(pool), StatusOK
	}
	cur.LimitedUntil, cur.CheckedAt = &until, now
	ComputeEffective(&cur, now)
	m.quotas[pool] = cur
	shouldAlert := !m.alerted[pool]
	m.alerted[pool] = true
	snap := m.snapshotLocked(now)
	m.mu.Unlock()

	m.syncDownstream(ctx, snap, now)
	if shouldAlert {
		m.sendQuotaAlert(ctx, cur)
	}
}

// Snapshot returns a deep copy of current pool quotas with effective values re-evaluated at current time.
func (m *Manager) Snapshot() map[string]PlanQuota {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snapshotLocked(m.nowFn())
}

// OrderedSnapshot returns configured pools sorted by their binding quota, tightest first.
func (m *Manager) OrderedSnapshot() []PlanQuota {
	snap := m.Snapshot()
	keys := slices.Sorted(maps.Keys(snap))
	out := make([]PlanQuota, len(keys))
	for i, k := range keys {
		out[i] = snap[k]
	}
	SortPools(out)
	return out
}

func (m *Manager) snapshotLocked(now time.Time) map[string]PlanQuota {
	out := make(map[string]PlanQuota, len(m.quotas))
	for k, v := range m.quotas {
		cp := v
		if len(v.Windows) > 0 {
			cp.Windows = append([]QuotaWindow(nil), v.Windows...)
		}
		if v.LimitedUntil != nil && !v.LimitedUntil.After(now) {
			cp.LimitedUntil = nil
		}
		if cp.LastOKAt != nil && now.Sub(*cp.LastOKAt) > m.staleAfter && cp.Status == StatusOK {
			cp.Status, cp.Stale = StatusStale, true
		}
		ComputeEffective(&cp, now)
		if w, ok := LimitingWindow(cp.Windows); ok && cp.Status == StatusOK && cp.LimitedUntil == nil {
			cp.BurnPctPerHour, cp.EmptyAt = sampleBurn(m.samples[k], w, now)
		}
		out[k] = cp
	}
	return out
}

func (m *Manager) syncDownstream(ctx context.Context, snap map[string]PlanQuota, now time.Time) {
	if m.onChange != nil {
		defer m.onChange()
	}
	if m.metrics != nil {
		for pool, q := range snap {
			if q.Status != StatusUnconfigured {
				m.metrics.ObserveQuota(pool, q.Status == StatusOK, q.Windows, q.EffectiveRemainingPct, q.NextResetAt)
			}
		}
	}
	if m.store == nil {
		return
	}
	tanks, err := m.store.ListTanks(ctx)
	if err != nil {
		return
	}
	for i := range tanks {
		q, ok := snap[m.poolForModel(tanks[i].LogicalModel)]
		if !ok || q.Status == StatusUnconfigured {
			continue
		}
		tanks[i].RemainingPct, tanks[i].ResetAt, _ = EffectiveForModel(q, tanks[i].LogicalModel, now)
		if err := m.store.UpsertTank(ctx, &tanks[i]); err != nil {
			m.logger.Warn("update tank quota failed", "tank", tanks[i].ID, "err", err)
		}
	}
}

func (m *Manager) sendQuotaAlert(ctx context.Context, q PlanQuota) {
	if m.notifier == nil {
		return
	}
	resetStr := "soon"
	if q.NextResetAt != nil {
		resetStr = q.NextResetAt.UTC().Format(time.RFC3339)
	}
	msg := fmt.Sprintf("%s reached %.0f%% used (%.0f%% remaining, resets %s).", q.Label, q.EffectiveUsedPct, q.EffectiveRemainingPct, resetStr)
	if err := m.notifier.Notify(ctx, "Pantheon Quota Alert: "+q.Label, msg, m.publicURL); err != nil {
		m.logger.Warn("quota pushover alert failed", "pool", q.Pool, "err", err)
	}
}
