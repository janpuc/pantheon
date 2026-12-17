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
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/telemetry"
	"github.com/janpuc/pantheon/internal/usage"
)

type projectNotFoundError struct{ id string }

func (e projectNotFoundError) Error() string { return fmt.Sprintf("project %q not found", e.id) }
func (e projectNotFoundError) Unwrap() error { return sql.ErrNoRows }

// HarvestPolicy configures opt-in Spare-Quota Harvesting when expiring quota windows still have unused headroom.
type HarvestPolicy struct {
	Enabled              bool    `json:"enabled"`
	MinRemainingPct      float64 `json:"min_remaining_pct"`
	WindowBeforeResetMin int     `json:"window_before_reset_min"`
	MaxUsedCeilingPct    float64 `json:"max_used_ceiling_pct"`
	MaxRunsPerPass       int     `json:"max_runs_per_pass"`
}

// DefaultHarvestPolicy keeps Spare-Quota Harvesting strictly opt-in (OFF by default) with safe ceilings.
func DefaultHarvestPolicy() HarvestPolicy {
	return HarvestPolicy{Enabled: false, MinRemainingPct: 35, WindowBeforeResetMin: 90, MaxUsedCeilingPct: 85, MaxRunsPerPass: 1}
}

func normalizeHarvestPolicy(pol HarvestPolicy) HarvestPolicy {
	d := DefaultHarvestPolicy()
	if pol.MinRemainingPct <= 0 {
		pol.MinRemainingPct = d.MinRemainingPct
	}
	if pol.WindowBeforeResetMin <= 0 {
		pol.WindowBeforeResetMin = d.WindowBeforeResetMin
	}
	if pol.MaxUsedCeilingPct <= 0 || pol.MaxUsedCeilingPct > 90 {
		pol.MaxUsedCeilingPct = d.MaxUsedCeilingPct
	}
	if pol.MaxRunsPerPass <= 0 {
		pol.MaxRunsPerPass = d.MaxRunsPerPass
	}
	return pol
}

// HarvestAction records one action taken during a spare-quota harvest pass.
type HarvestAction struct {
	Pool         string  `json:"pool"`
	Model        string  `json:"model,omitempty"`
	RemainingPct float64 `json:"remaining_pct"`
	ResetInMin   int     `json:"reset_in_min"`
	Action       string  `json:"action"`
	ProjectID    string  `json:"project_id,omitempty"`
	RunID        string  `json:"run_id,omitempty"`
}

// GetHarvestPolicy loads the persisted Spare-Quota Harvesting policy from pantheon_meta.
func (m *Manager) GetHarvestPolicy(ctx context.Context) HarvestPolicy {
	pol := DefaultHarvestPolicy()
	if m.Brain != nil && m.Brain.Store != nil {
		if raw, err := m.Brain.Store.GetMeta(ctx, "superpower_harvest_policy"); err == nil && strings.TrimSpace(raw) != "" {
			_ = json.Unmarshal([]byte(raw), &pol)
		}
	}
	return normalizeHarvestPolicy(pol)
}

// SaveHarvestPolicy persists the opt-in Spare-Quota Harvesting configuration.
func (m *Manager) SaveHarvestPolicy(ctx context.Context, pol HarvestPolicy) (HarvestPolicy, error) {
	pol = normalizeHarvestPolicy(pol)
	b, _ := json.Marshal(pol)
	return pol, m.Brain.Store.SetMeta(ctx, "superpower_harvest_policy", string(b))
}

// EvaluateWakeConditions checks all parked projects with a wake_condition and wakes any whose condition is satisfied.
func (m *Manager) EvaluateWakeConditions(ctx context.Context, webClient *codemode.WebClient) ([]string, error) {
	projects, err := m.Brain.Store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	openInbox, _ := m.Brain.Store.ListInboxTasks(ctx, false)
	now := time.Now().UTC()

	var woken []string
	for _, p := range projects {
		cond := strings.TrimSpace(p.WakeCondition)
		if p.Stage != brain.StageParked || cond == "" {
			continue
		}
		var reason string
		low := strings.ToLower(cond)
		switch {
		case low == "always":
			reason = "Wake condition triggered."
		case low == "inbox_clear" && len(openInbox) == 0:
			reason = "Inbox is clear."
		case strings.HasPrefix(low, "after:"):
			rawDur := strings.TrimSpace(cond[len("after:"):])
			if d, derr := time.ParseDuration(rawDur); derr == nil && d > 0 && now.Sub(p.LastTouchedAt) >= d {
				reason = fmt.Sprintf("Elapsed %s since last activity.", rawDur)
			}
		case strings.HasPrefix(low, "url:"):
			wc := webClient
			if wc == nil {
				wc = codemode.NewWebClient("")
			}
			if res, ferr := wc.Fetch(ctx, strings.TrimSpace(cond[len("url:"):]), 256); ferr == nil && res.Status >= 200 && res.Status < 300 {
				reason = fmt.Sprintf("Watched URL returned HTTP %d.", res.Status)
			}
		}
		if reason == "" {
			continue
		}
		_ = m.Brain.Store.UpdateProjectStage(ctx, p.ID, brain.StageShaping, "")
		card := newInboxTask(p.ID, "Watch & Wake: "+p.Name, fmt.Sprintf("Wake condition %q satisfied: %s", cond, reason), brain.TaskKindMaintenance, 18, &brain.InboxCard{
			Summary: fmt.Sprintf("Parked project %s woke up (%s).", p.Name, reason),
			Body:    fmt.Sprintf("Condition: %s\n%s", cond, reason),
			Options: []brain.CardOption{{Key: "resume", Label: "Resume Project", Style: "primary"}, {Key: "park", Label: "Park Again", Style: "secondary"}},
		})
		_ = m.Brain.Store.CreateTask(ctx, card)
		m.RefreshProjectResume(ctx, p.ID, fmt.Sprintf("Woken automatically by Watch & Wake (%s).", cond), "", "Review the wake card in Inbox and resume work.")
		m.emit("INBOX_UPDATED", map[string]any{"task_id": card.ID, "project_id": p.ID, "wake": true})
		m.notifyAsync("Pantheon Wake: "+p.Name, reason)
		woken = append(woken, p.ID)
	}
	return woken, nil
}

// RunSpareQuotaHarvest checks expiring quota pools for high unused headroom near reset and runs
// low-priority Brain compaction or queued maintenance tasks without ever touching pinned chat headroom.
func (m *Manager) RunSpareQuotaHarvest(ctx context.Context, quotas []usage.PlanQuota, force bool) ([]HarvestAction, error) {
	pol := m.GetHarvestPolicy(ctx)
	if !pol.Enabled && !force {
		return nil, nil
	}
	chatPool := usage.PoolForModel(m.Router.ResolveRole(ctx, router.RoleChat, "", "", "").Model)
	now := time.Now().UTC()
	var eligible []HarvestAction
	for _, q := range quotas {
		pool := strings.ToLower(strings.TrimSpace(q.Pool))
		if pool == "" || pool == "alibaba" || pool == "chatgpt" || pool == "claude" || !m.Router.IsPoolBackgroundAllowed(pool) {
			continue
		}
		if q.Status != usage.StatusOK || q.NextResetAt == nil || (chatPool != "" && strings.EqualFold(q.Pool, chatPool)) {
			continue
		}
		if w, ok := usage.LimitingWindow(q.Windows); ok && strings.Contains(strings.ToLower(w.Label), "5h") {
			continue
		}
		resetIn := int(q.NextResetAt.Sub(now).Minutes())
		if resetIn > 0 && resetIn <= pol.WindowBeforeResetMin && q.EffectiveRemainingPct >= pol.MinRemainingPct && q.EffectiveUsedPct < pol.MaxUsedCeilingPct {
			eligible = append(eligible, HarvestAction{Pool: q.Pool, Model: m.modelInSparePool(ctx, pool), RemainingPct: q.EffectiveRemainingPct, ResetInMin: resetIn})
		}
	}
	if len(eligible) == 0 {
		return nil, nil
	}

	var actions []HarvestAction
	if compactRes, err := m.Brain.AutoCompact(ctx, 8); err == nil && compactRes != nil && len(compactRes.ScopesCompacted) > 0 {
		act := eligible[0]
		act.Action = fmt.Sprintf("brain_autocompact (%d scopes, %d events)", len(compactRes.ScopesCompacted), compactRes.EventsCompiled)
		actions = append(actions, act)
	}

	var launchable []HarvestAction
	for _, act := range eligible {
		if act.Model != "" && m.Router.IsPoolBackgroundAllowed(act.Pool) {
			launchable = append(launchable, act)
		}
	}
	projects, _ := m.Brain.Store.ListProjects(ctx)
	launched := 0
	for _, p := range projects {
		if launched >= pol.MaxRunsPerPass || len(launchable) == 0 {
			break
		}
		tasks, err := m.Brain.Store.ListTasks(ctx, p.ID, brain.TaskStatusReady)
		if err != nil {
			continue
		}
		for _, t := range tasks {
			if t.Kind != brain.TaskKindMaintenance {
				continue
			}
			trigger := launchable[launched%len(launchable)]
			if run, rerr := m.StartRun(ctx, RunInput{ProjectID: p.ID, TaskID: t.ID, Title: "Harvest: " + t.Title, Brief: t.Brief, Role: string(router.RoleCode), Purpose: "harvest", Model: trigger.Model}); rerr == nil && run != nil {
				trigger.Action, trigger.ProjectID, trigger.RunID = "maintenance_run", p.ID, run.ID
				actions = append(actions, trigger)
				launched++
				break
			}
		}
	}
	return actions, nil
}

// modelInSparePool returns an enabled configured model bound to the exact pool so a
// harvest run consumes the expiring quota that triggered it.
func (m *Manager) modelInSparePool(ctx context.Context, pool string) string {
	if m.Router == nil {
		return ""
	}
	for _, mc := range m.Router.ModelsConfig() {
		if mc.IsEnabled() && strings.EqualFold(m.Router.PoolForModel(mc.LogicalModel()), pool) {
			return mc.LogicalModel()
		}
	}
	if m.Brain != nil && m.Brain.Store != nil {
		if tanks, err := m.Brain.Store.ListTanks(ctx); err == nil {
			for _, t := range tanks {
				if t.Enabled && strings.EqualFold(m.Router.PoolForModel(t.LogicalModel), pool) {
					return t.LogicalModel
				}
			}
		}
	}
	return ""
}

// RaceInput configures an explicit opt-in Best-of-2 parallel worker race.
type RaceInput struct {
	ProjectID string             `json:"project_id"`
	Title     string             `json:"title"`
	Brief     string             `json:"brief"`
	ModelA    string             `json:"model_a"`
	ModelB    string             `json:"model_b"`
	RepoURL   string             `json:"repo_url,omitempty"`
	Branch    string             `json:"branch,omitempty"`
	Sensors   []brain.SensorSpec `json:"sensors,omitempty"`
}

// RaceOutcome reports both parallel arms and the promoted winning run.
type RaceOutcome struct {
	WinnerModel string            `json:"winner_model"`
	WinnerRunID string            `json:"winner_run_id"`
	RunA        *brain.Run        `json:"run_a"`
	RunB        *brain.Run        `json:"run_b"`
	VerdictA    *brain.RunVerdict `json:"verdict_a,omitempty"`
	VerdictB    *brain.RunVerdict `json:"verdict_b,omitempty"`
	DurationMsA int64             `json:"duration_ms_a"`
	DurationMsB int64             `json:"duration_ms_b"`
	CardID      string            `json:"card_id,omitempty"`
}

// RunBestOf2Race executes two distinct models in parallel on the same brief and promotes the first passing verdict.
func (m *Manager) RunBestOf2Race(ctx context.Context, in RaceInput) (*RaceOutcome, error) {
	in.ProjectID = strings.TrimSpace(in.ProjectID)
	if in.ProjectID == "" || strings.TrimSpace(in.Brief) == "" {
		return nil, fmt.Errorf("project_id and brief are required")
	}
	if _, err := m.Brain.Store.GetProject(ctx, in.ProjectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, projectNotFoundError{id: in.ProjectID}
		}
		return nil, err
	}
	modelA := firstNonEmpty(in.ModelA, m.Router.ResolveRole(ctx, router.RoleCode, in.ProjectID, "", "").Model)
	modelB := firstNonEmpty(in.ModelB, m.Router.ResolveRole(ctx, router.RoleReview, in.ProjectID, "", modelA).Model)
	if modelB == modelA {
		modelB = m.Router.ResolveRole(ctx, router.RoleDeep, in.ProjectID, "", modelA).Model
	}

	type armRes struct {
		run     *brain.Run
		verdict *brain.RunVerdict
		durMs   int64
	}
	driver := m.driverName()
	runArm := func(label, model string) armRes {
		start, runID := time.Now(), brain.NewID()
		armEngine, armTankID := m.resolveEngineForModel(ctx, router.RoleCode, in.ProjectID, model)
		runRec := &brain.Run{
			ID: runID, ProjectID: in.ProjectID, Engine: armEngine, Role: string(router.RoleCode),
			Model: model, TankID: armTankID, RouteReason: "best-of-2 race (" + label + ")",
			WorkerDriver: driver, Status: "running", Budget: brain.DefaultRunBudget(), StartedAt: start.UTC(),
			TraceID: telemetry.NewTraceID(), Brief: in.Brief,
		}
		_ = m.Brain.Store.UpsertRun(ctx, runRec)
		verdict, _ := m.executeRunSteps(ctx, RunInput{
			RunID: runID, ProjectID: in.ProjectID, RaceArm: true, JournalVersion: reliabilityJournalVersion, TraceID: runRec.TraceID, Title: fmt.Sprintf("Race %s (%s): %s", label, model, in.Title),
			Brief: in.Brief, Role: string(router.RoleCode), Model: model, RouteReason: runRec.RouteReason,
			RepoURL: in.RepoURL, Branch: in.Branch, Sensors: in.Sensors, Budget: brain.DefaultRunBudget(),
		}, nil)
		finalRun, _ := m.Brain.Store.GetRun(ctx, runID)
		if finalRun == nil {
			finalRun = runRec
		}
		return armRes{run: finalRun, verdict: verdict, durMs: time.Since(start).Milliseconds()}
	}

	var resA, resB armRes
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); resA = runArm("A", modelA) }()
	go func() { defer wg.Done(); resB = runArm("B", modelB) }()
	wg.Wait()

	out := &RaceOutcome{RunA: resA.run, RunB: resB.run, VerdictA: resA.verdict, VerdictB: resB.verdict, DurationMsA: resA.durMs, DurationMsB: resB.durMs}
	aPass, bPass := resA.verdict != nil && resA.verdict.Success, resB.verdict != nil && resB.verdict.Success
	if aPass && (!bPass || resA.durMs <= resB.durMs) {
		out.WinnerModel, out.WinnerRunID = modelA, resA.run.ID
	} else if bPass {
		out.WinnerModel, out.WinnerRunID = modelB, resB.run.ID
	}
	if out.WinnerModel != "" {
		_ = m.Brain.Store.RecordCompareWin(ctx, string(router.RoleCode), out.WinnerModel)
	}

	if out.WinnerRunID != "" {
		winner := resA
		if out.WinnerRunID == resB.run.ID {
			winner = resB
		}
		win := RunInput{RunID: winner.run.ID, ProjectID: in.ProjectID, Title: in.Title, Role: winner.run.Role, Model: winner.run.Model}
		cardID, err := m.finalizeRun(ctx, win, winner.run.Steps, "", "", nil, nil, runUsage{}, winner.verdict)
		if err != nil {
			return out, err
		}
		out.CardID = cardID
		go m.followDeliveryCIInline(context.WithoutCancel(ctx), win)
	}
	return out, nil
}
