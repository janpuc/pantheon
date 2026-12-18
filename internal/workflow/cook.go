package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
)

const (
	defaultCookMaxRuns    = 3
	defaultCookMaxPoolPct = 40.0
	cookPollInterval      = 500 * time.Millisecond
)

// CookInput configures one bounded Overnight Cook invocation.
type CookInput struct {
	SpaceID        string    `json:"space_id"`
	Goal           string    `json:"goal"`
	UntilAt        time.Time `json:"until_at,omitempty"`
	MaxPoolUsedPct float64   `json:"max_pool_used_pct,omitempty"`
	MaxRuns        int       `json:"max_runs,omitempty"`
}

// CookQuotaSpent summarizes tokens, cost, and pool usage for one Morning Reveal.
type CookQuotaSpent struct {
	InputTokens  int                `json:"input_tokens"`
	OutputTokens int                `json:"output_tokens"`
	Tokens       int                `json:"tokens"`
	CostUSD      float64            `json:"cost_usd"`
	PoolUsedPct  map[string]float64 `json:"pool_used_pct,omitempty"`
}

// MorningReveal is the single calm summary card for overnight work.
type MorningReveal struct {
	SpaceID       string         `json:"space_id,omitempty"`
	Goal          string         `json:"goal,omitempty"`
	Shipped       []string       `json:"shipped"`
	Previews      []string       `json:"previews"`
	RolledBack    []string       `json:"rolled_back"`
	ParkedNotes   []string       `json:"parked_notes"`
	QuotaSpent    CookQuotaSpent `json:"quota_spent"`
	MythDiscovery string         `json:"myth_discovery"`
	Myth          *MythDiscovery `json:"myth,omitempty"`
	Summary       string         `json:"summary"`
	GeneratedAt   time.Time      `json:"generated_at"`
}

type cookIterationRequest struct {
	SpaceID   string
	Goal      string
	Iteration int
	Model     string
	Pool      string
}

type cookIterationOutcome struct {
	RunID        string
	Shipped      string
	Preview      string
	RolledBack   string
	InputTokens  int
	OutputTokens int
	CostUSD      float64
}

func defaultCookReveal(input string) string {
	return firstNonEmpty(strings.TrimSpace(input), "General overnight improvement")
}

// StartOvernightCook runs bounded sequential background cook iterations and emits one Morning Reveal.
func (m *Manager) StartOvernightCook(ctx context.Context, in CookInput) (*MorningReveal, error) {
	if m.Brain == nil || m.Brain.Store == nil {
		return nil, fmt.Errorf("brain store is not configured")
	}
	spaceID := strings.TrimSpace(in.SpaceID)
	if spaceID == "" {
		return nil, fmt.Errorf("space_id is required")
	}
	if _, err := m.Brain.Store.GetProject(ctx, spaceID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	maxRuns := in.MaxRuns
	if maxRuns <= 0 {
		maxRuns = defaultCookMaxRuns
	}
	if maxRuns > 24 {
		maxRuns = 24
	}
	maxPoolPct := in.MaxPoolUsedPct
	if maxPoolPct <= 0 {
		maxPoolPct = defaultCookMaxPoolPct
	}
	if maxPoolPct > 100 {
		maxPoolPct = 100
	}
	goal := defaultCookReveal(in.Goal)

	model, err := m.resolveBackgroundModel(ctx, "cook", spaceID)
	if err != nil {
		return nil, err
	}
	pool := strings.ToLower(strings.TrimSpace(m.Router.PoolForModel(model)))
	initialQuota, err := m.knownCookQuota(pool)
	if err != nil {
		return nil, err
	}

	reveal := &MorningReveal{
		SpaceID: spaceID, Goal: goal,
		Shipped: []string{}, Previews: []string{}, RolledBack: []string{}, ParkedNotes: []string{},
		QuotaSpent:  CookQuotaSpent{PoolUsedPct: map[string]float64{}},
		GeneratedAt: time.Now().UTC(),
	}
	if notices, nerr := m.consumeParkNotices(ctx); nerr == nil {
		for _, notice := range notices {
			if note := strings.TrimSpace(notice.Note); note != "" {
				reveal.ParkedNotes = append(reveal.ParkedNotes, note)
			}
		}
	}
	stoppedAtCeiling := false
	if initialQuota.EffectiveUsedPct >= maxPoolPct {
		stoppedAtCeiling = true
		reveal.ParkedNotes = append(reveal.ParkedNotes, fmt.Sprintf("Cook skipped because %s quota is already at %.0f%% used (cap %.0f%%).", pool, initialQuota.EffectiveUsedPct, maxPoolPct))
	}
	for n := 0; n < maxRuns && !stoppedAtCeiling; n++ {
		if ctx.Err() != nil {
			break
		}
		if !in.UntilAt.IsZero() && !time.Now().UTC().Before(in.UntilAt.UTC()) {
			break
		}
		req := cookIterationRequest{SpaceID: spaceID, Goal: goal, Iteration: n + 1, Model: model, Pool: pool}
		outcome, iterErr := m.runCookIteration(ctx, req, maxPoolPct, &stoppedAtCeiling)
		if iterErr != nil {
			if strings.TrimSpace(outcome.RolledBack) == "" {
				outcome.RolledBack = iterErr.Error()
			}
			reveal.RolledBack = append(reveal.RolledBack, outcome.RolledBack)
			break
		}
		if strings.TrimSpace(outcome.Shipped) != "" {
			reveal.Shipped = append(reveal.Shipped, strings.TrimSpace(outcome.Shipped))
		}
		if strings.TrimSpace(outcome.Preview) != "" {
			reveal.Previews = append(reveal.Previews, strings.TrimSpace(outcome.Preview))
		}
		if strings.TrimSpace(outcome.RolledBack) != "" {
			reveal.RolledBack = append(reveal.RolledBack, strings.TrimSpace(outcome.RolledBack))
		}
		reveal.QuotaSpent.InputTokens += outcome.InputTokens
		reveal.QuotaSpent.OutputTokens += outcome.OutputTokens
		reveal.QuotaSpent.Tokens += outcome.InputTokens + outcome.OutputTokens
		reveal.QuotaSpent.CostUSD += outcome.CostUSD
	}
	if stoppedAtCeiling {
		note := fmt.Sprintf("Cook stopped at the %.0f%% pool quota ceiling.", maxPoolPct)
		found := false
		for _, existing := range reveal.ParkedNotes {
			if existing == note {
				found = true
				break
			}
		}
		if !found {
			reveal.ParkedNotes = append(reveal.ParkedNotes, note)
		}
	}
	if finalQuota, qerr := m.knownCookQuota(pool); qerr == nil {
		delta := finalQuota.EffectiveUsedPct - initialQuota.EffectiveUsedPct
		if delta > 0 {
			reveal.QuotaSpent.PoolUsedPct[pool] = delta
		}
	}
	if len(reveal.QuotaSpent.PoolUsedPct) == 0 {
		reveal.QuotaSpent.PoolUsedPct = nil
	}
	reveal.MythDiscovery, reveal.Myth = m.consumeMythDiscovery(ctx)
	reveal.GeneratedAt = time.Now().UTC()
	reveal.Summary = morningRevealSummary(reveal)
	raw, err := json.Marshal(reveal)
	if err != nil {
		return nil, err
	}
	if _, err := m.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{
		SpaceID: spaceID, Kind: brain.EventMsgReveal, Data: raw,
	}); err != nil {
		return nil, err
	}
	if m.Notifier != nil {
		_ = m.Notifier.Notify(context.Background(), "Morning Reveal", reveal.Summary, m.PublicURL)
	}
	m.emit("STATE_DELTA", map[string]any{"entity": "reveal", "space_id": spaceID})
	return reveal, nil
}

func (m *Manager) knownCookQuota(pool string) (usage.PlanQuota, error) {
	if m.Router == nil {
		return usage.PlanQuota{}, fmt.Errorf("router is not configured")
	}
	q, ok := m.Router.LookupQuota(pool)
	if !ok {
		return usage.PlanQuota{}, fmt.Errorf("quota unknown for pool %s, no cook work started", pool)
	}
	if q.Status != usage.StatusOK || q.Stale {
		return usage.PlanQuota{}, fmt.Errorf("quota for pool %s is not healthy, no cook work started", pool)
	}
	return q, nil
}

func (m *Manager) runCookIteration(ctx context.Context, req cookIterationRequest, maxPoolPct float64, stoppedAtCeiling *bool) (cookIterationOutcome, error) {
	if m.cookMu == nil {
		m.cookMu = &sync.Mutex{}
	}
	m.cookMu.Lock()
	defer m.cookMu.Unlock()
	q, err := m.knownCookQuota(req.Pool)
	if err != nil {
		return cookIterationOutcome{}, err
	}
	if q.EffectiveUsedPct >= maxPoolPct {
		*stoppedAtCeiling = true
		return cookIterationOutcome{}, nil
	}
	if m.cookStep != nil {
		return m.cookStep(ctx, req)
	}
	model, err := m.resolveBackgroundModel(ctx, "cook", req.SpaceID)
	if err != nil {
		return cookIterationOutcome{}, err
	}
	req.Model = model
	return m.defaultCookIteration(ctx, req)
}

func (m *Manager) defaultCookIteration(ctx context.Context, req cookIterationRequest) (cookIterationOutcome, error) {
	title := fmt.Sprintf("Cook iteration %d: %s", req.Iteration, req.SpaceID)
	brief := fmt.Sprintf("Overnight Cook iteration %d for %s.\nGoal: %s\nMake one bounded improvement, verify it with sensors, and land it or leave a living Preview. Keep the diff minimal and stop when verified.", req.Iteration, req.SpaceID, req.Goal)
	run, err := m.StartRun(ctx, RunInput{
		ProjectID: req.SpaceID, Title: title, Brief: brief,
		Role: string(router.RoleCode), Purpose: "cook", Model: req.Model,
	})
	if err != nil {
		return cookIterationOutcome{}, err
	}
	ticker := time.NewTicker(cookPollInterval)
	defer ticker.Stop()
	for {
		current, gerr := m.Brain.Store.GetRun(ctx, run.ID)
		if gerr != nil {
			return cookIterationOutcome{}, gerr
		}
		switch current.Status {
		case "queued", "running":
		case "succeeded", "failed", "cancelled", "timed_out":
			return m.cookOutcomeFromRun(ctx, current), nil
		default:
			return m.cookOutcomeFromRun(ctx, current), nil
		}
		select {
		case <-ctx.Done():
			return cookIterationOutcome{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (m *Manager) cookOutcomeFromRun(ctx context.Context, run *brain.Run) cookIterationOutcome {
	outcome := cookIterationOutcome{
		RunID: run.ID, InputTokens: run.InputTokens, OutputTokens: run.OutputTokens, CostUSD: run.CostUSD,
	}
	verdictSummary := ""
	if run.Verdict != nil {
		verdictSummary = run.Verdict.Summary
	}
	ch, err := m.Brain.Store.GetForgeChangeByRun(ctx, run.ID)
	if err == nil && ch != nil {
		if ch.PreviewURL != "" {
			outcome.Preview = ch.PreviewURL
		}
		if ch.Status == brain.ForgeStatusLanded && run.Status == "succeeded" {
			outcome.Shipped = firstNonEmpty(ch.Summary, ch.Title, verdictSummary)
		} else if run.Status != "succeeded" {
			outcome.RolledBack = firstNonEmpty(ch.StatusReason, run.StatusReason, run.Error, run.Status)
		}
	}
	if previews, perr := m.Brain.Store.ListPreviewsForAgent(ctx, run.ID); perr == nil {
		now := time.Now().UTC()
		for _, p := range previews {
			if p.IsActive(now) && strings.TrimSpace(p.URL) != "" {
				outcome.Preview = p.URL
				break
			}
		}
	}
	if run.Status != "succeeded" && outcome.RolledBack == "" {
		outcome.RolledBack = firstNonEmpty(run.StatusReason, run.Error, run.Status)
	}
	if run.Status == "succeeded" && outcome.Shipped == "" && outcome.Preview == "" {
		outcome.Shipped = firstNonEmpty(verdictSummary, run.Brief)
	}
	return outcome
}

func (m *Manager) cookMythDiscovery(ctx context.Context) string {
	raw, err := m.Brain.Store.GetMeta(ctx, "myth_discovery_latest")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(raw)
}

func morningRevealSummary(reveal *MorningReveal) string {
	summary := fmt.Sprintf("Morning Reveal for %s: %d shipped, %d previews, %d rolled back.",
		firstNonEmpty(reveal.SpaceID, "Space"), len(reveal.Shipped), len(reveal.Previews), len(reveal.RolledBack))
	if reveal.QuotaSpent.Tokens > 0 {
		summary += fmt.Sprintf(" Spent %d tokens.", reveal.QuotaSpent.Tokens)
	}
	if len(reveal.ParkedNotes) > 0 {
		summary += fmt.Sprintf(" %d parked notes.", len(reveal.ParkedNotes))
	}
	if reveal.MythDiscovery != "" {
		summary += " One myth discovery is tucked in."
	}
	return summary
}

// LatestMorningReveal reads the latest msg.reveal event for a Space from the ordered event log.
func (m *Manager) LatestMorningReveal(ctx context.Context, spaceID string) (*MorningReveal, error) {
	if m.Brain == nil || m.Brain.Store == nil {
		return nil, fmt.Errorf("brain store is not configured")
	}
	events, err := m.listSpaceEventsAll(ctx, strings.TrimSpace(spaceID))
	if err != nil {
		return nil, err
	}
	var latest *MorningReveal
	for _, ev := range events {
		if ev.Kind != brain.EventMsgReveal {
			continue
		}
		var reveal MorningReveal
		if err := json.Unmarshal(ev.Data, &reveal); err != nil {
			continue
		}
		copy := reveal
		latest = &copy
	}
	if latest == nil {
		return nil, sql.ErrNoRows
	}
	return latest, nil
}
