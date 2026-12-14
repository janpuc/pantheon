package usage

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/notify"
)

// MetricsSink exports normalized quota readings to Prometheus gauges without creating a package cycle.
type MetricsSink interface {
	ObserveQuota(pool string, ok bool, windows []QuotaWindow, effectiveRem float64, nextReset *time.Time)
}

// Manager coordinates periodic and on-demand quota probes, fault-isolated caching,
// reactive rate-limit fallback, tank table updates, Prometheus gauges, and Pushover hysteresis.
type Manager struct {
	mu             sync.RWMutex
	store          *brain.Store
	notifier       notify.Notifier
	publicURL      string
	metrics        MetricsSink
	logger         *slog.Logger
	subRunnerURL   string
	subRunnerToken string
	minimaxKey     string
	opencodeKey    string
	httpClient     *http.Client
	staleAfter     time.Duration
	warnThreshold  float64
	rearmThreshold float64
	nowFn          func() time.Time

	// Optional injectable probe functions for deterministic testing.
	fetchSubFn      func(ctx context.Context) (map[string]PlanQuota, error)
	probeMinimaxFn  func(ctx context.Context) PlanQuota
	probeOpencodeFn func(ctx context.Context) PlanQuota

	quotas  map[string]PlanQuota
	alerted map[string]bool
}

// Config configures the quota Manager.
type Config struct {
	Store          *brain.Store
	Notifier       notify.Notifier
	PublicURL      string
	Metrics        MetricsSink
	Logger         *slog.Logger
	SubRunnerURL   string
	SubRunnerToken string
	MinimaxAPIKey  string
	OpencodeAPIKey string
	StaleAfter     time.Duration
}

// NewManager creates a schema-drift-resilient quota probe manager.
func NewManager(cfg Config) *Manager {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = 20 * time.Minute
	}
	m := &Manager{
		store:          cfg.Store,
		notifier:       cfg.Notifier,
		publicURL:      cfg.PublicURL,
		metrics:        cfg.Metrics,
		logger:         cfg.Logger,
		subRunnerURL:   cfg.SubRunnerURL,
		subRunnerToken: cfg.SubRunnerToken,
		minimaxKey:     cfg.MinimaxAPIKey,
		opencodeKey:    cfg.OpencodeAPIKey,
		httpClient:     &http.Client{Timeout: 35 * time.Second},
		staleAfter:     cfg.StaleAfter,
		warnThreshold:  85.0,
		rearmThreshold: 75.0,
		nowFn:          func() time.Time { return time.Now().UTC() },
		quotas:         make(map[string]PlanQuota),
		alerted:        make(map[string]bool),
	}
	m.fetchSubFn = func(ctx context.Context) (map[string]PlanQuota, error) {
		return FetchSubRunnerUsage(ctx, m.subRunnerURL, m.subRunnerToken, m.httpClient)
	}
	m.probeMinimaxFn = func(ctx context.Context) PlanQuota {
		return ProbeMinimax(ctx, m.minimaxKey, m.httpClient)
	}
	m.probeOpencodeFn = func(ctx context.Context) PlanQuota {
		return ProbeOpencodeGo(ctx, m.opencodeKey, m.httpClient)
	}
	return m
}

// Refresh executes all configured probes in parallel with strict fault isolation and updates tanks + metrics.
func (m *Manager) Refresh(ctx context.Context) map[string]PlanQuota {
	now := m.nowFn()
	collected := make(map[string]PlanQuota)
	var colMu sync.Mutex
	var wg sync.WaitGroup

	if m.subRunnerURL != "" || m.fetchSubFn != nil {
		if m.subRunnerURL != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				subQuotas, err := m.fetchSubFn(ctx)
				colMu.Lock()
				defer colMu.Unlock()
				if err != nil {
					m.logger.Warn("sub-runner usage fetch failed", "err", err)
					for _, pool := range []string{"google", "chatgpt", "claude"} {
						collected[pool] = PlanQuota{
							Pool:      pool,
							Label:     PoolLabel(pool),
							Status:    StatusStale,
							Error:     err.Error(),
							CheckedAt: now,
						}
					}
					return
				}
				for pool, q := range subQuotas {
					if q.Pool == "" {
						q.Pool = pool
					}
					collected[pool] = q
				}
			}()
		}
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		q := m.probeMinimaxFn(ctx)
		colMu.Lock()
		collected["minimax"] = q
		colMu.Unlock()
	}()
	go func() {
		defer wg.Done()
		q := m.probeOpencodeFn(ctx)
		colMu.Lock()
		collected["opencode-go"] = q
		colMu.Unlock()
	}()
	wg.Wait()

	var alerts []PlanQuota

	m.mu.Lock()
	for pool, raw := range collected {
		var prevPtr *PlanQuota
		if prev, ok := m.quotas[pool]; ok {
			cp := prev
			prevPtr = &cp
		}
		merged := MergePlanQuota(prevPtr, raw, now, m.staleAfter)
		m.quotas[pool] = merged

		if merged.Status != StatusUnconfigured {
			// Evaluate Pushover hysteresis: fire once at >=85% used, re-arm below 75%.
			used := merged.EffectiveUsedPct
			if used >= m.warnThreshold && !m.alerted[pool] {
				m.alerted[pool] = true
				alerts = append(alerts, merged)
			} else if used < m.rearmThreshold {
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
	if !IsQuotaError(errText) {
		return
	}
	pool := PoolForModel(model)
	if pool == "" {
		return
	}
	now := m.nowFn()
	until := LimitedUntilFrom(errText, now)

	m.mu.Lock()
	cur := m.quotas[pool]
	if cur.Pool == "" {
		cur.Pool = pool
		cur.Label = PoolLabel(pool)
		cur.Status = StatusOK
	}
	cur.LimitedUntil = &until
	cur.CheckedAt = now
	ComputeEffective(&cur, now)
	m.quotas[pool] = cur
	shouldAlert := !m.alerted[pool]
	if shouldAlert {
		m.alerted[pool] = true
	}
	snap := m.snapshotLocked(now)
	m.mu.Unlock()

	m.syncDownstream(ctx, snap, now)
	if shouldAlert {
		m.sendQuotaAlert(ctx, cur)
	}
}

// Snapshot returns a deep copy of current pool quotas with effective values re-evaluated at current time.
func (m *Manager) Snapshot() map[string]PlanQuota {
	now := m.nowFn()
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snapshotLocked(now)
}

// OrderedSnapshot returns configured pools sorted deterministically by pool name.
func (m *Manager) OrderedSnapshot() []PlanQuota {
	snap := m.Snapshot()
	keys := make([]string, 0, len(snap))
	for k := range snap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]PlanQuota, 0, len(keys))
	for _, k := range keys {
		out = append(out, snap[k])
	}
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
			cp.Status = StatusStale
			cp.Stale = true
		}
		ComputeEffective(&cp, now)
		out[k] = cp
	}
	return out
}

func (m *Manager) syncDownstream(ctx context.Context, snap map[string]PlanQuota, now time.Time) {
	if m.metrics != nil {
		for pool, q := range snap {
			if q.Status == StatusUnconfigured {
				continue
			}
			m.metrics.ObserveQuota(pool, q.Status == StatusOK, q.Windows, q.EffectiveRemainingPct, q.NextResetAt)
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
		pool := PoolForModel(tanks[i].LogicalModel)
		if pool == "" {
			continue
		}
		q, ok := snap[pool]
		if !ok || q.Status == StatusUnconfigured {
			continue
		}
		rem, resetAt, _ := EffectiveForModel(q, tanks[i].LogicalModel, now)
		tanks[i].RemainingPct = rem
		tanks[i].ResetAt = resetAt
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
	title := fmt.Sprintf("Pantheon Quota Alert: %s", q.Label)
	msg := fmt.Sprintf("%s reached %.0f%% used (%.0f%% remaining, resets %s).", q.Label, q.EffectiveUsedPct, q.EffectiveRemainingPct, resetStr)
	if err := m.notifier.Notify(ctx, title, msg, m.publicURL); err != nil {
		m.logger.Warn("quota pushover alert failed", "pool", q.Pool, "err", err)
	}
}
