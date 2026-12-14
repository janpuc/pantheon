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
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
)

type projectNotFoundError struct {
	id string
}

func (e projectNotFoundError) Error() string {
	return fmt.Sprintf("project %q not found", e.id)
}

func (e projectNotFoundError) Unwrap() error {
	return sql.ErrNoRows
}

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
	return HarvestPolicy{
		Enabled:              false,
		MinRemainingPct:      35,
		WindowBeforeResetMin: 90,
		MaxUsedCeilingPct:    85,
		MaxRunsPerPass:       1,
	}
}

// HarvestAction records one action taken during a spare-quota harvest pass.
type HarvestAction struct {
	Pool         string  `json:"pool"`
	RemainingPct float64 `json:"remaining_pct"`
	ResetInMin   int     `json:"reset_in_min"`
	Action       string  `json:"action"`
	ProjectID    string  `json:"project_id,omitempty"`
	RunID        string  `json:"run_id,omitempty"`
}

// GetHarvestPolicy loads the persisted Spare-Quota Harvesting policy from pantheon_meta.
func (m *Manager) GetHarvestPolicy(ctx context.Context) HarvestPolicy {
	pol := DefaultHarvestPolicy()
	if m.Brain == nil || m.Brain.Store == nil {
		return pol
	}
	raw, err := m.Brain.Store.GetMeta(ctx, "superpower_harvest_policy")
	if err != nil || strings.TrimSpace(raw) == "" {
		return pol
	}
	_ = json.Unmarshal([]byte(raw), &pol)
	if pol.MinRemainingPct <= 0 {
		pol.MinRemainingPct = 35
	}
	if pol.WindowBeforeResetMin <= 0 {
		pol.WindowBeforeResetMin = 90
	}
	if pol.MaxUsedCeilingPct <= 0 || pol.MaxUsedCeilingPct > 90 {
		pol.MaxUsedCeilingPct = 85
	}
	if pol.MaxRunsPerPass <= 0 {
		pol.MaxRunsPerPass = 1
	}
	return pol
}

// SaveHarvestPolicy persists the opt-in Spare-Quota Harvesting configuration.
func (m *Manager) SaveHarvestPolicy(ctx context.Context, pol HarvestPolicy) (HarvestPolicy, error) {
	if pol.MinRemainingPct <= 0 {
		pol.MinRemainingPct = 35
	}
	if pol.WindowBeforeResetMin <= 0 {
		pol.WindowBeforeResetMin = 90
	}
	if pol.MaxUsedCeilingPct <= 0 || pol.MaxUsedCeilingPct > 90 {
		pol.MaxUsedCeilingPct = 85
	}
	if pol.MaxRunsPerPass <= 0 {
		pol.MaxRunsPerPass = 1
	}
	b, _ := json.Marshal(pol)
	if err := m.Brain.Store.SetMeta(ctx, "superpower_harvest_policy", string(b)); err != nil {
		return pol, err
	}
	return pol, nil
}

// EvaluateWakeConditions checks all parked projects with a wake_condition and wakes any whose condition is satisfied.
// Supported wake_condition syntax:
//   - "after:<duration>" (e.g. "after:24h" since last_touched_at)
//   - "inbox_clear" (wakes when 0 open Inbox cards remain)
//   - "url:<https://...>" (wakes when public URL returns HTTP 2xx, SSRF-hardened)
//   - "always" (immediate wake on next sweep, useful for tests or manual triggers)
func (m *Manager) EvaluateWakeConditions(ctx context.Context, webClient *codemode.WebClient) ([]string, error) {
	projects, err := m.Brain.Store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	openInbox, _ := m.Brain.Store.ListInboxTasks(ctx, false)
	now := time.Now().UTC()

	var woken []string
	for _, p := range projects {
		if p.Stage != brain.StageParked || strings.TrimSpace(p.WakeCondition) == "" {
			continue
		}
		cond := strings.TrimSpace(p.WakeCondition)
		triggered := false
		reason := ""

		switch {
		case strings.EqualFold(cond, "always"):
			triggered = true
			reason = "Wake condition triggered."
		case strings.EqualFold(cond, "inbox_clear"):
			if len(openInbox) == 0 {
				triggered = true
				reason = "Inbox is clear."
			}
		case strings.HasPrefix(strings.ToLower(cond), "after:"):
			rawDur := strings.TrimSpace(cond[len("after:"):])
			if d, derr := time.ParseDuration(rawDur); derr == nil && d > 0 {
				if now.Sub(p.LastTouchedAt) >= d {
					triggered = true
					reason = fmt.Sprintf("Elapsed %s since last activity.", rawDur)
				}
			}
		case strings.HasPrefix(strings.ToLower(cond), "url:"):
			target := strings.TrimSpace(cond[len("url:"):])
			wc := webClient
			if wc == nil {
				wc = codemode.NewWebClient("")
			}
			if res, ferr := wc.Fetch(ctx, target, 256); ferr == nil && res.Status >= 200 && res.Status < 300 {
				triggered = true
				reason = fmt.Sprintf("Watched URL returned HTTP %d.", res.Status)
			}
		}

		if !triggered {
			continue
		}
		_ = m.Brain.Store.UpdateProjectStage(ctx, p.ID, brain.StageShaping, "")
		card := &brain.Task{
			ProjectID: p.ID,
			Title:     fmt.Sprintf("Watch & Wake: %s", p.Name),
			Brief:     fmt.Sprintf("Wake condition %q satisfied: %s", cond, reason),
			Kind:      brain.TaskKindMaintenance,
			Status:    brain.TaskStatusWaitingHuman,
			Priority:  18,
			Card: &brain.InboxCard{
				Summary: fmt.Sprintf("Parked project %s woke up (%s).", p.Name, reason),
				Body:    fmt.Sprintf("Condition: %s\n%s", cond, reason),
				Options: []brain.CardOption{
					{Key: "resume", Label: "Resume Project", Style: "primary"},
					{Key: "park", Label: "Park Again", Style: "secondary"},
				},
			},
		}
		_ = m.Brain.Store.CreateTask(ctx, card)
		m.RefreshProjectResume(ctx, p.ID,
			fmt.Sprintf("Woken automatically by Watch & Wake (%s).", cond),
			"",
			"Review the wake card in Inbox and resume work.",
		)
		m.emit("INBOX_UPDATED", map[string]any{"task_id": card.ID, "project_id": p.ID, "wake": true})
		if m.Notifier != nil {
			_ = m.Notifier.Notify(context.Background(), "Pantheon Wake: "+p.Name, reason, m.PublicURL)
		}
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
	chatDec := m.Router.ResolveRole(ctx, router.RoleChat, "", "", "")
	chatPool := poolForModel(chatDec.Model)

	now := time.Now().UTC()
	var eligible []HarvestAction
	for _, q := range quotas {
		if q.Status != usage.StatusOK || q.NextResetAt == nil {
			continue
		}
		// Never harvest from the pinned chat model's pool.
		if chatPool != "" && strings.EqualFold(q.Pool, chatPool) {
			continue
		}
		resetIn := int(q.NextResetAt.Sub(now).Minutes())
		if resetIn <= 0 || resetIn > pol.WindowBeforeResetMin {
			continue
		}
		if q.EffectiveRemainingPct < pol.MinRemainingPct {
			continue
		}
		if q.EffectiveUsedPct >= pol.MaxUsedCeilingPct {
			continue
		}
		eligible = append(eligible, HarvestAction{
			Pool:         q.Pool,
			RemainingPct: q.EffectiveRemainingPct,
			ResetInMin:   resetIn,
		})
	}
	if len(eligible) == 0 {
		return nil, nil
	}

	var actions []HarvestAction
	// 1. Run low-cost Brain AutoCompact across scopes if events are pending.
	if compactRes, err := m.Brain.AutoCompact(ctx, 8); err == nil && compactRes != nil && len(compactRes.ScopesCompacted) > 0 {
		act := eligible[0]
		act.Action = fmt.Sprintf("brain_autocompact (%d scopes, %d events)", len(compactRes.ScopesCompacted), compactRes.EventsCompiled)
		actions = append(actions, act)
	}

	// 2. Claim up to MaxRunsPerPass ready maintenance tasks for background execution.
	projects, _ := m.Brain.Store.ListProjects(ctx)
	launched := 0
	for _, p := range projects {
		if launched >= pol.MaxRunsPerPass {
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
			run, rerr := m.StartRun(ctx, RunInput{
				ProjectID: p.ID,
				TaskID:    t.ID,
				Title:     "Harvest: " + t.Title,
				Brief:     t.Brief,
				Role:      string(router.RoleCode),
			})
			if rerr == nil && run != nil {
				act := eligible[0]
				act.Action = "maintenance_run"
				act.ProjectID = p.ID
				act.RunID = run.ID
				actions = append(actions, act)
				launched++
				break
			}
		}
	}
	return actions, nil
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

func (m *Manager) resolveRaceArmEngine(ctx context.Context, projectID, model string) (string, string) {
	if m.Router != nil {
		dec := m.Router.ResolveRole(ctx, router.RoleCode, projectID, model, "")
		if dec.Tank != nil && strings.TrimSpace(dec.Tank.EngineAdapter) != "" {
			return dec.Tank.EngineAdapter, dec.Tank.ID
		}
	}
	if subAdapter, _, _ := engine.ResolveSubModel(model); subAdapter != "" {
		return subAdapter, ""
	}
	return "api", ""
}

// RunBestOf2Race executes two distinct models in parallel on the same brief and promotes
// the first passing verification verdict (with Scoreboard tracking and an Inbox Race summary card).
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
	modelA := strings.TrimSpace(in.ModelA)
	modelB := strings.TrimSpace(in.ModelB)
	if modelA == "" {
		modelA = m.Router.ResolveRole(ctx, router.RoleCode, in.ProjectID, "", "").Model
	}
	if modelB == "" {
		modelB = m.Router.ResolveRole(ctx, router.RoleReview, in.ProjectID, "", modelA).Model
	}
	if modelB == modelA {
		modelB = m.Router.ResolveRole(ctx, router.RoleDeep, in.ProjectID, "", modelA).Model
	}

	type armRes struct {
		run     *brain.Run
		verdict *brain.RunVerdict
		durMs   int64
		err     error
	}

	driver := "inline"
	if m.Runtime != nil {
		driver = m.Runtime.Driver()
	}

	runArm := func(label, model string) armRes {
		start := time.Now()
		runID := brain.NewID()
		armEngine, armTankID := m.resolveRaceArmEngine(ctx, in.ProjectID, model)
		runRec := &brain.Run{
			ID:           runID,
			ProjectID:    in.ProjectID,
			Engine:       armEngine,
			Role:         string(router.RoleCode),
			Model:        model,
			TankID:       armTankID,
			RouteReason:  "best-of-2 race (" + label + ")",
			WorkerDriver: driver,
			Status:       "running",
			Budget:       brain.DefaultRunBudget(),
			StartedAt:    start.UTC(),
		}
		_ = m.Brain.Store.UpsertRun(ctx, runRec)
		verdict, err := m.executeRunSteps(ctx, RunInput{
			RunID:       runID,
			ProjectID:   in.ProjectID,
			Title:       fmt.Sprintf("Race %s (%s): %s", label, model, in.Title),
			Brief:       in.Brief,
			Role:        string(router.RoleCode),
			Model:       model,
			RouteReason: "best-of-2 race (" + label + ")",
			RepoURL:     in.RepoURL,
			Branch:      in.Branch,
			Sensors:     in.Sensors,
			Budget:      brain.DefaultRunBudget(),
		}, nil)
		finalRun, _ := m.Brain.Store.GetRun(ctx, runID)
		if finalRun == nil {
			finalRun = runRec
		}
		return armRes{run: finalRun, verdict: verdict, durMs: time.Since(start).Milliseconds(), err: err}
	}

	var resA, resB armRes
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		resA = runArm("A", modelA)
	}()
	go func() {
		defer wg.Done()
		resB = runArm("B", modelB)
	}()
	wg.Wait()

	out := &RaceOutcome{
		RunA:        resA.run,
		RunB:        resB.run,
		VerdictA:    resA.verdict,
		VerdictB:    resB.verdict,
		DurationMsA: resA.durMs,
		DurationMsB: resB.durMs,
	}

	aPass := resA.verdict != nil && resA.verdict.Success
	bPass := resB.verdict != nil && resB.verdict.Success
	switch {
	case aPass && !bPass:
		out.WinnerModel, out.WinnerRunID = modelA, resA.run.ID
	case bPass && !aPass:
		out.WinnerModel, out.WinnerRunID = modelB, resB.run.ID
	case aPass && bPass:
		if resA.durMs <= resB.durMs {
			out.WinnerModel, out.WinnerRunID = modelA, resA.run.ID
		} else {
			out.WinnerModel, out.WinnerRunID = modelB, resB.run.ID
		}
	default:
		out.WinnerModel, out.WinnerRunID = "", ""
	}

	if out.WinnerModel != "" && (aPass || bPass) {
		_ = m.Brain.Store.RecordCompareWin(ctx, string(router.RoleCode), out.WinnerModel)
	}

	var raceCard *brain.Task
	if !aPass && !bPass {
		raceCard = &brain.Task{
			ProjectID: in.ProjectID,
			Title:     "Race failed (0/2 passed)",
			Brief:     in.Brief,
			Kind:      brain.TaskKindChallenger,
			Status:    brain.TaskStatusWaitingHuman,
			Priority:  14,
			Card: &brain.InboxCard{
				Summary: fmt.Sprintf("Both models failed verification (%s %s vs %s %s)", modelA, formatDurationShort(resA.durMs), modelB, formatDurationShort(resB.durMs)),
				RunID:   resA.run.ID,
				Role:    string(router.RoleCode),
				Options: []brain.CardOption{
					{Key: "retry", Label: "Retry", Style: "primary"},
					{Key: "park", Label: "Park", Style: "secondary"},
				},
			},
		}
	} else {
		winArt := ""
		if out.WinnerRunID == resA.run.ID && resA.verdict != nil {
			winArt = resA.verdict.ArtifactID
		} else if resB.verdict != nil {
			winArt = resB.verdict.ArtifactID
		}
		raceCard = &brain.Task{
			ProjectID: in.ProjectID,
			Title:     fmt.Sprintf("Winner: %s", out.WinnerModel),
			Brief:     in.Brief,
			Kind:      brain.TaskKindChallenger,
			Status:    brain.TaskStatusWaitingHuman,
			Priority:  14,
			Card: &brain.InboxCard{
				Summary:    fmt.Sprintf("Winner: %s (%s vs %s)", out.WinnerModel, formatDurationShort(resA.durMs), formatDurationShort(resB.durMs)),
				RunID:      out.WinnerRunID,
				ArtifactID: winArt,
				Role:       string(router.RoleCode),
				Model:      out.WinnerModel,
				Options: []brain.CardOption{
					{Key: "approve", Label: "Approve Winner", Style: "primary"},
					{Key: "park", Label: "Park", Style: "secondary"},
				},
			},
		}
	}
	if err := m.Brain.Store.CreateTask(ctx, raceCard); err == nil {
		out.CardID = raceCard.ID
	}
	m.emit("INBOX_UPDATED", map[string]any{"task_id": raceCard.ID, "project_id": in.ProjectID, "race": true})
	return out, nil
}

func formatDurationShort(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
}

func poolForModel(model string) string {
	lower := strings.ToLower(model)
	switch {
	case strings.HasPrefix(lower, "sub/agy/"), strings.HasPrefix(lower, "sub/google-ai-ultra/"):
		return "google"
	case strings.HasPrefix(lower, "sub/claude/"):
		return "claude"
	case strings.HasPrefix(lower, "sub/codex/"):
		return "chatgpt"
	case strings.HasPrefix(lower, "minimax/"):
		return "minimax"
	case strings.HasPrefix(lower, "opencode-go/"):
		return "opencode-go"
	default:
		return ""
	}
}
