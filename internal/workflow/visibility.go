package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
)

func (m *Manager) emitStepEvent(eventType string, st *brain.RunStep) {
	if st == nil {
		return
	}
	payload := map[string]any{
		"id":             st.ID,
		"run_id":         st.RunID,
		"project_id":     st.ProjectID,
		"seq":            st.Seq,
		"step_name":      st.StepName,
		"phase":          st.Phase,
		"status":         st.Status,
		"role":           st.Role,
		"model":          st.Model,
		"route_reason":   st.RouteReason,
		"summary":        st.Summary,
		"files_touched":  st.FilesTouched,
		"stdout_tail":    st.StdoutTail,
		"stderr_tail":    st.StderrTail,
		"tokens_per_sec": st.TokensPerSec,
		"elapsed_ms":     st.ElapsedMs,
		"started_at":     st.StartedAt,
	}
	if st.FinishedAt != nil {
		payload["finished_at"] = st.FinishedAt
	}
	m.emit(eventType, payload)
}

func (m *Manager) beginVisibleStep(ctx context.Context, runID, projectID string, seq int, stepName, phase, role, model, routeReason, summary string) *brain.RunStep {
	st := &brain.RunStep{
		ID:          brain.NewID(),
		RunID:       runID,
		ProjectID:   projectID,
		Seq:         seq,
		StepName:    stepName,
		Phase:       phase,
		Status:      "running",
		Role:        role,
		Model:       model,
		RouteReason: routeReason,
		Summary:     summary,
		StartedAt:   time.Now().UTC(),
	}
	if m.Brain != nil && m.Brain.Store != nil {
		_ = m.Brain.Store.UpsertRunStep(ctx, st)
	}
	m.emitStepEvent("RUN_STEP_STARTED", st)
	return st
}

func (m *Manager) progressVisibleStep(ctx context.Context, st *brain.RunStep, summary string, files []string, stdoutTail, stderrTail string) {
	if st == nil {
		return
	}
	if summary != "" {
		st.Summary = summary
	}
	if len(files) > 0 {
		st.FilesTouched = files
	}
	if stdoutTail != "" {
		st.StdoutTail = stdoutTail
	}
	if stderrTail != "" {
		st.StderrTail = stderrTail
	}
	st.ElapsedMs = time.Since(st.StartedAt).Milliseconds()
	if m.Brain != nil && m.Brain.Store != nil {
		_ = m.Brain.Store.UpsertRunStep(ctx, st)
	}
	m.emitStepEvent("RUN_STEP_PROGRESS", st)
}

func (m *Manager) finishVisibleStep(ctx context.Context, st *brain.RunStep, ok bool, summary string, files []string, stdoutTail, stderrTail string, tokSec float64) {
	if st == nil {
		return
	}
	now := time.Now().UTC()
	st.FinishedAt = &now
	st.ElapsedMs = now.Sub(st.StartedAt).Milliseconds()
	if ok {
		st.Status = "done"
	} else {
		st.Status = "failed"
	}
	if summary != "" {
		st.Summary = summary
	}
	if len(files) > 0 {
		st.FilesTouched = files
	}
	if stdoutTail != "" {
		st.StdoutTail = stdoutTail
	}
	if stderrTail != "" {
		st.StderrTail = stderrTail
	}
	if tokSec > 0 {
		st.TokensPerSec = tokSec
	}
	if m.Brain != nil && m.Brain.Store != nil {
		_ = m.Brain.Store.UpsertRunStep(ctx, st)
	}
	m.emitStepEvent("RUN_STEP_DONE", st)
}

// SteerRun queues an operator mid-run steering note that will be injected before the next code/retry step.
func (m *Manager) SteerRun(ctx context.Context, runID, message string) (*brain.RunSteer, error) {
	run, err := m.Brain.Store.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	st, err := m.Brain.Store.AddRunSteer(ctx, run.ID, message)
	if err != nil {
		return nil, err
	}
	step := &brain.RunStep{
		ID:          brain.NewID(),
		RunID:       run.ID,
		ProjectID:   run.ProjectID,
		Seq:         90,
		StepName:    "steer_queued",
		Phase:       "steering",
		Status:      "running",
		Summary:     "Queued operator steering: " + st.Message,
		StartedAt:   st.CreatedAt,
		ElapsedMs:   0,
	}
	_ = m.Brain.Store.UpsertRunStep(ctx, step)
	m.emitStepEvent("RUN_STEP_PROGRESS", step)
	m.emit("RUN_STEER_QUEUED", map[string]any{
		"run_id":     run.ID,
		"project_id": run.ProjectID,
		"steer_id":   st.ID,
		"message":    st.Message,
	})
	return st, nil
}

type workflowCompletion struct {
	Text         string
	InputTokens  int
	CachedTokens int
	OutputTokens int
	TTFTMs       int64
	DurationMs   int64
	TokensPerSec float64
}

// completeForWorkflow dispatches a workflow LLM call to either APIAdapter or the appropriate
// subscription EngineAdapter (for sub/* models), returning grounded text, token usage, and speed metrics.
func (m *Manager) completeForWorkflow(ctx context.Context, model, role, sysPrompt, userPrompt string) (*workflowCompletion, error) {
	start := time.Now()
	effort := router.EffortForRole(router.Role(role))
	if strings.HasPrefix(strings.ToLower(model), "sub/") && m.Engines != nil {
		subAdapter, _, _ := engine.ResolveSubModel(model)
		if adapter, err := m.Engines.Get(subAdapter); err == nil {
			var firstAt time.Time
			res, err := adapter.RunTurn(ctx, engine.TurnRequest{
				Model:          model,
				Effort:         effort,
				CompiledPacket: sysPrompt,
				UserPrompt:     userPrompt,
				MaxSteps:       1,
			}, func(ev engine.StreamEvent) {
				if ev.Type == "text_delta" && ev.Text != "" && firstAt.IsZero() {
					firstAt = time.Now()
				}
			})
			if err != nil {
				return nil, err
			}
			dur := time.Since(start)
			ttft := dur.Milliseconds()
			if !firstAt.IsZero() {
				ttft = firstAt.Sub(start).Milliseconds()
			}
			outTok := res.OutputTokens
			if outTok <= 0 && len(res.Text) > 0 {
				outTok = max(1, len(res.Text)/4)
			}
			tokSec := 0.0
			if dur.Seconds() > 0 && outTok > 0 {
				tokSec = float64(outTok) / dur.Seconds()
			}
			return &workflowCompletion{
				Text:         res.Text,
				InputTokens:  res.InputTokens,
				CachedTokens: res.CachedTokens,
				OutputTokens: res.OutputTokens,
				TTFTMs:       ttft,
				DurationMs:   dur.Milliseconds(),
				TokensPerSec: tokSec,
			}, nil
		}
	}

	if m.LLM == nil {
		return nil, fmt.Errorf("LLM adapter not configured")
	}
	raw, usage, err := m.LLM.CompleteWithUsage(ctx, model, sysPrompt, userPrompt)
	if err != nil {
		return nil, err
	}
	dur := time.Since(start)
	outTok := usage.OutputTokens
	if outTok <= 0 && len(raw) > 0 {
		outTok = max(1, len(raw)/4)
	}
	tokSec := 0.0
	if dur.Seconds() > 0 && outTok > 0 {
		tokSec = float64(outTok) / dur.Seconds()
	}
	return &workflowCompletion{
		Text:         raw,
		InputTokens:  usage.InputTokens,
		CachedTokens: usage.CachedTokens,
		OutputTokens: usage.OutputTokens,
		TTFTMs:       dur.Milliseconds(),
		DurationMs:   dur.Milliseconds(),
		TokensPerSec: tokSec,
	}, nil
}

// AuditInboxCard runs an explicit, opt-in cross-family blocker audit on an Inbox card.
// It is NEVER invoked automatically unless requested and NEVER blocks Approve & Ship.
func (m *Manager) AuditInboxCard(ctx context.Context, taskID string) (*brain.AuditReport, *brain.Task, error) {
	task, err := m.Brain.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	if task.Card == nil {
		return nil, nil, fmt.Errorf("task %s has no inbox card to audit", taskID)
	}

	avoidModel := task.Card.Model
	runID := task.Card.RunID
	if avoidModel == "" && runID != "" {
		if run, rerr := m.Brain.Store.GetRun(ctx, runID); rerr == nil && run != nil {
			avoidModel = run.Model
		}
	}
	dec := m.Router.ResolveRole(ctx, router.RoleReview, task.ProjectID, "", avoidModel)

	var step *brain.RunStep
	if runID != "" {
		step = m.beginVisibleStep(ctx, runID, task.ProjectID, 95, "opt_in_audit", "audit", string(router.RoleReview), dec.Model, dec.Reason, "Running opt-in cross-family blocker audit")
	}

	var bundleText string
	if task.Card.ArtifactID != "" {
		if _, data, aerr := m.Brain.Store.ReadArtifact(ctx, task.Card.ArtifactID, 0, 24000); aerr == nil && len(data) > 0 {
			bundleText = string(data)
		}
	}
	if bundleText == "" {
		bundleText = fmt.Sprintf("Summary: %s\nDiff: %s\nBody:\n%s", task.Card.Summary, task.Card.DiffSummary, task.Card.Body)
	}

	sysPrompt := `You are a strict cross-family blocker auditor.
Report ONLY real blockers: security vulnerabilities, panics or crashes, broken builds or failing tests, or data loss risks.
Strictly ZERO style, naming, formatting, or readability nitpicks.
Return ONLY raw JSON with this exact schema:
{
  "clean": true,
  "summary": "one crisp sentence verdict",
  "blockers": []
}
If there are zero real blockers, set "clean": true and "blockers": [].`

	userPrompt := fmt.Sprintf("Project: %s\nCard: %s\nCode model being audited: %s\n\nArtifact/Diff payload:\n%s",
		task.ProjectID, task.Title, avoidModel, bundleText)

	start := time.Now()
	comp, err := m.completeForWorkflow(ctx, dec.Model, string(router.RoleReview), sysPrompt, userPrompt)
	if err != nil {
		if step != nil {
			m.finishVisibleStep(ctx, step, false, "Audit failed: "+err.Error(), nil, "", err.Error(), 0)
		}
		return nil, nil, err
	}

	var parsed struct {
		Clean    bool     `json:"clean"`
		Summary  string   `json:"summary"`
		Blockers []string `json:"blockers"`
	}
	cleaned := extractJSONObject(comp.Text)
	if jerr := json.Unmarshal([]byte(cleaned), &parsed); jerr != nil {
		parsed.Clean = !strings.Contains(strings.ToLower(comp.Text), "blocker")
		parsed.Summary = strings.TrimSpace(comp.Text)
		if len(parsed.Summary) > 240 {
			parsed.Summary = parsed.Summary[:240]
		}
	}
	if len(parsed.Blockers) == 0 {
		parsed.Clean = true
	}
	if parsed.Summary == "" {
		if parsed.Clean {
			parsed.Summary = "No real blockers found."
		} else {
			parsed.Summary = fmt.Sprintf("Found %d potential blocker(s).", len(parsed.Blockers))
		}
	}

	report := &brain.AuditReport{
		Model:       dec.Model,
		Role:        string(router.RoleReview),
		RouteReason: dec.Reason,
		Summary:     parsed.Summary,
		Blockers:    parsed.Blockers,
		Clean:       parsed.Clean,
		DurationMs:  time.Since(start).Milliseconds(),
		CreatedAt:   time.Now().UTC(),
	}
	task.Card.Audit = report
	if err := m.Brain.Store.UpdateTask(ctx, task); err != nil {
		return nil, nil, err
	}

	costUSD := router.EstimateCostUSD(dec.Model, comp.InputTokens, comp.CachedTokens, comp.OutputTokens)
	listUSD := router.EstimateListCostUSD(dec.Model, comp.InputTokens, comp.CachedTokens, comp.OutputTokens)
	_ = m.Brain.Store.RecordTankUsage(ctx, dec.Model, comp.InputTokens, comp.CachedTokens, comp.OutputTokens, costUSD)
	_ = m.Brain.Store.RecordScoreboardSample(ctx, brain.ScoreboardSample{
		Role:           string(router.RoleReview),
		Model:          dec.Model,
		Passed:         parsed.Clean,
		Steps:          1,
		TokPerSec:      comp.TokensPerSec,
		TTFTMs:         comp.TTFTMs,
		ActualSpendUSD: costUSD,
		ListValueUSD:   listUSD,
	})
	if step != nil {
		m.finishVisibleStep(ctx, step, true, report.Summary, nil, strings.Join(report.Blockers, "\n"), "", comp.TokensPerSec)
	}
	m.emit("INBOX_UPDATED", map[string]any{"task_id": task.ID, "project_id": task.ProjectID, "audited": true, "clean": report.Clean})
	return report, task, nil
}

// RefreshProjectResume updates the 3-bullet "Where we left off" Resume Header on a project.
func (m *Manager) RefreshProjectResume(ctx context.Context, projectID, currentState, lastVerified, nextAction string) {
	if m.Brain == nil || m.Brain.Store == nil || strings.TrimSpace(projectID) == "" {
		return
	}
	proj, err := m.Brain.Store.GetProject(ctx, projectID)
	if err != nil || proj == nil {
		return
	}
	res := brain.ProjectResume{
		CurrentState:         currentState,
		LastVerifiedArtifact: lastVerified,
		NextSuggestedAction:  nextAction,
		UpdatedAt:            time.Now().UTC(),
	}
	if proj.Resume != nil {
		if res.CurrentState == "" {
			res.CurrentState = proj.Resume.CurrentState
		}
		if res.LastVerifiedArtifact == "" {
			res.LastVerifiedArtifact = proj.Resume.LastVerifiedArtifact
		}
		if res.NextSuggestedAction == "" {
			res.NextSuggestedAction = proj.Resume.NextSuggestedAction
		}
	}
	if res.CurrentState == "" {
		res.CurrentState = fmt.Sprintf("Project %s is in stage %s.", proj.Name, proj.Stage)
	}
	if res.NextSuggestedAction == "" {
		res.NextSuggestedAction = "Review open Inbox cards or start a focused build run."
	}
	_ = m.Brain.Store.UpdateProjectResume(ctx, projectID, res)
}
