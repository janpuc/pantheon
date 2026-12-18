package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/telemetry"
)

type stepSpanKey struct{}

type stepSpanStatus struct {
	span   *telemetry.Span
	failed bool
}

func (m *Manager) saveAndEmitStep(ctx context.Context, eventType string, st *brain.RunStep) {
	if st == nil {
		return
	}
	if m.Brain != nil && m.Brain.Store != nil {
		if err := m.Brain.Store.UpsertRunStep(ctx, st); err != nil {
			return
		}
	}
	payload := map[string]any{
		"id": st.ID, "run_id": st.RunID, "project_id": st.ProjectID, "seq": st.Seq,
		"step_name": st.StepName, "phase": st.Phase, "status": st.Status, "role": st.Role,
		"model": st.Model, "route_reason": st.RouteReason, "summary": st.Summary,
		"files_touched": st.FilesTouched, "stdout_tail": st.StdoutTail, "stderr_tail": st.StderrTail,
		"thinking": st.Thinking, "output_tokens": st.OutputTokens, "attempt": st.Attempt,
		"detail": st.Detail, "wait_reason": st.WaitReason, "wait_ms": st.WaitMs,
		"tokens_per_sec": st.TokensPerSec, "elapsed_ms": st.ElapsedMs, "started_at": st.StartedAt,
	}
	if st.FinishedAt != nil {
		payload["finished_at"] = st.FinishedAt
	}
	m.emit(eventType, payload)
}

func (m *Manager) beginVisibleStep(ctx context.Context, runID, projectID string, seq int, stepName, phase, role, model, routeReason, summary string) *brain.RunStep {
	st := newVisibleStep(runID, projectID, seq, stepName, phase, role, model, routeReason, summary)
	m.saveAndEmitStep(ctx, "RUN_STEP_STARTED", st)
	return st
}

func newVisibleStep(runID, projectID string, seq int, stepName, phase, role, model, routeReason, summary string) *brain.RunStep {
	st := &brain.RunStep{
		ID: fmt.Sprintf("%s:%d", runID, seq), RunID: runID, ProjectID: projectID, Seq: seq, StepName: stepName,
		Phase: phase, Status: "running", Role: role, Model: model, RouteReason: routeReason, Summary: summary, StartedAt: time.Now().UTC(),
	}
	if phase == "generate" {
		_, _ = fmt.Sscanf(stepName, "generate_code_%d", &st.Attempt)
	}
	return st
}

func applyStepPatch(st *brain.RunStep, summary string, files []string, stdoutTail, stderrTail string) {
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
}

func (m *Manager) progressVisibleStep(ctx context.Context, st *brain.RunStep, summary string, files []string, stdoutTail, stderrTail string) {
	if st == nil {
		return
	}
	applyStepPatch(st, summary, files, stdoutTail, stderrTail)
	st.ElapsedMs = time.Since(st.StartedAt).Milliseconds()
	m.saveAndEmitStep(ctx, "RUN_STEP_PROGRESS", st)
}

func (m *Manager) finishVisibleStep(ctx context.Context, st *brain.RunStep, ok bool, summary string, files []string, stdoutTail, stderrTail string, tokSec float64) {
	if st == nil {
		return
	}
	now := time.Now().UTC()
	st.FinishedAt, st.ElapsedMs, st.Status = &now, now.Sub(st.StartedAt).Milliseconds(), "failed"
	if ok {
		st.Status = "done"
	}
	applyStepPatch(st, summary, files, stdoutTail, stderrTail)
	if trace, ok := ctx.Value(stepSpanKey{}).(*stepSpanStatus); ok {
		trace.failed = st.Status == "failed"
		trace.span.SetAttr("phase", st.Phase)
		trace.span.SetAttr("model", st.Model)
		trace.span.SetAttr("attempt", st.Attempt)
	}
	if st.Phase == "generate" && tokSec > 0 {
		st.TokensPerSec = tokSec
	}
	if st.Phase == "sandbox" && st.ElapsedMs > 2000 {
		st.WaitReason, st.WaitMs = "sandbox", st.ElapsedMs
	}
	m.saveAndEmitStep(ctx, "RUN_STEP_DONE", st)
}

// SteerRun queues an operator mid-run steering note that will be injected before the next code/retry step.
func (m *Manager) SteerRun(ctx context.Context, runID, message string) (*brain.RunSteer, error) {
	return m.SteerRunImmediate(ctx, runID, message, false)
}

// SteerRunImmediate queues a steering note and, when immediate is true, cancels the active
// in-flight code generation context so the worker restarts that iteration right away with the steer applied.
func (m *Manager) SteerRunImmediate(ctx context.Context, runID, message string, immediate bool) (*brain.RunSteer, error) {
	run, err := m.Brain.Store.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if run.Status != "queued" && run.Status != "running" {
		return nil, brain.ErrStateChanged
	}
	st, err := m.Brain.Store.AddRunSteer(ctx, run.ID, message)
	if err != nil {
		return nil, err
	}
	interrupted := false
	if immediate {
		interrupted = m.interruptInflightRun(run.ID)
	}
	m.emit("RUN_STEER_QUEUED", map[string]any{
		"run_id": run.ID, "project_id": run.ProjectID, "steer_id": st.ID,
		"message": st.Message, "immediate": immediate, "interrupted": interrupted,
	})
	return st, nil
}

// CancelRun first seals persisted state, then interrupts local and durable execution.
func (m *Manager) CancelRun(ctx context.Context, id, reason string) (*brain.Run, error) {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer stop()
	run, err := m.Brain.Store.CancelRun(ctx, id, reason)
	if run == nil || run.Status != "cancelled" {
		return run, err
	}
	in := RunInput{RunID: id, ProjectID: run.ProjectID, Origin: run.Origin}
	change, _ := m.Brain.Store.GetForgeChangeByRun(ctx, id)
	cardErr := m.recordRunOutcome(ctx, in, change, "failed", "", firstNonEmpty(run.StatusReason, "The build was cancelled."))
	m.interruptInflightRun(id)
	if m.inflight != nil {
		m.inflight.mu.Lock()
		cancel := m.inflight.runCancel[id]
		m.inflight.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
	if err := m.Brain.Store.EnsureRunCancellation(ctx, id); err != nil {
		return run, err
	}
	if err := m.cleanupCancelledRun(ctx, id); err != nil {
		return run, fmt.Errorf("Pantheon saved the cancellation and will retry cleanup: %w", err)
	}
	updated, err := m.Brain.Store.GetRun(ctx, id)
	return updated, errors.Join(err, cardErr)
}

func (m *Manager) registerRunContext(id string, cancel context.CancelFunc) {
	if m.inflight != nil {
		m.inflight.mu.Lock()
		m.inflight.runCancel[id] = cancel
		m.inflight.mu.Unlock()
	}
}

func (m *Manager) clearRunContext(id string) {
	if m.inflight != nil {
		m.inflight.mu.Lock()
		delete(m.inflight.runCancel, id)
		delete(m.inflight.interrupt, id)
		m.inflight.mu.Unlock()
	}
}

func (m *Manager) registerInflightRun(runID string, cancel context.CancelFunc) {
	if m.inflight == nil {
		return
	}
	m.inflight.mu.Lock()
	m.inflight.cancel[runID] = cancel
	m.inflight.mu.Unlock()
}

func (m *Manager) clearInflightRun(runID string) {
	if m.inflight == nil {
		return
	}
	m.inflight.mu.Lock()
	delete(m.inflight.cancel, runID)
	m.inflight.mu.Unlock()
}

func (m *Manager) interruptInflightRun(runID string) bool {
	if m.inflight == nil {
		return false
	}
	m.inflight.mu.Lock()
	cancel, ok := m.inflight.cancel[runID]
	if ok && cancel != nil {
		m.inflight.interrupt[runID] = true
		m.inflight.mu.Unlock()
		cancel()
		return true
	}
	m.inflight.mu.Unlock()
	return false
}

func (m *Manager) consumeSteerInterrupt(runID string) bool {
	if m.inflight == nil {
		return false
	}
	m.inflight.mu.Lock()
	defer m.inflight.mu.Unlock()
	if !m.inflight.interrupt[runID] {
		return false
	}
	delete(m.inflight.interrupt, runID)
	return true
}

type modelAttemptKey struct{}

type workflowCompletion struct {
	Text                                    string
	InputTokens, CachedTokens, OutputTokens int
	TTFTMs, DurationMs                      int64
	TokensPerSec                            float64
}

func makeCompletion(text string, inTok, cachedTok, outTok int, start, firstAt time.Time) *workflowCompletion {
	dur := time.Since(start)
	ttft := dur.Milliseconds()
	genDur := dur
	if !firstAt.IsZero() {
		ttft = firstAt.Sub(start).Milliseconds()
		if g := time.Since(firstAt); g >= 50*time.Millisecond {
			genDur = g
		}
	}
	if outTok <= 0 && len(text) > 0 {
		outTok = max(1, len(text)/4)
	}
	var tokSec float64
	if genDur.Seconds() >= 0.05 && outTok > 0 {
		rate := float64(outTok) / genDur.Seconds()
		if rate <= 500 {
			tokSec = rate
		}
	}
	return &workflowCompletion{Text: text, InputTokens: inTok, CachedTokens: cachedTok, OutputTokens: outTok, TTFTMs: ttft, DurationMs: dur.Milliseconds(), TokensPerSec: tokSec}
}

func (m *Manager) completeForWorkflow(ctx context.Context, model, role, sysPrompt, userPrompt string) (*workflowCompletion, error) {
	return m.completeForWorkflowWithLimit(ctx, model, role, sysPrompt, userPrompt, 0)
}

func (m *Manager) completeForWorkflowWithLimit(ctx context.Context, model, role, sysPrompt, userPrompt string, maxTokens int) (*workflowCompletion, error) {
	return m.completeForWorkflowStreamLimit(ctx, model, role, sysPrompt, userPrompt, maxTokens, nil)
}

func (m *Manager) completeForWorkflowStream(ctx context.Context, model, role, sysPrompt, userPrompt string, onEvent func(engine.StreamEvent)) (*workflowCompletion, error) {
	return m.completeForWorkflowStreamLimit(ctx, model, role, sysPrompt, userPrompt, 0, onEvent)
}

func (m *Manager) workflowAdapterForModel(model string) engine.EngineAdapter {
	if strings.HasPrefix(strings.ToLower(model), "sub/") && m.Engines != nil {
		subAdapter, _, _ := engine.ResolveSubModel(model)
		if adapter, err := m.Engines.Get(subAdapter); err == nil {
			return adapter
		}
	}
	if m.LLM != nil {
		return m.LLM
	}
	return nil
}

func (m *Manager) completeForWorkflowStreamLimit(ctx context.Context, model, role, sysPrompt, userPrompt string, maxTokens int, onEvent func(engine.StreamEvent)) (*workflowCompletion, error) {
	start := time.Now()
	attrs := map[string]any{"role": role, "model": model}
	if attempt, ok := ctx.Value(modelAttemptKey{}).(int); ok {
		attrs["attempt"] = attempt
	}
	ctx, sp := telemetry.StartSpan(ctx, "model.turn", attrs)
	traceScope, _ := telemetry.FromContext(ctx)
	turnReq := engine.TurnRequest{Model: model, Role: role, Effort: router.EffortForRole(router.Role(role)), CompiledPacket: sysPrompt, UserPrompt: userPrompt, MaxSteps: 1, MaxTokens: maxTokens, DisableTools: true, RunID: traceScope.RunID, ProjectID: traceScope.SpaceID}
	var firstAt time.Time
	wrapEvent := func(ev engine.StreamEvent) {
		if ev.Type == "text_delta" && ev.Text != "" && firstAt.IsZero() {
			firstAt = time.Now()
		}
		if onEvent != nil {
			onEvent(ev)
		}
	}

	adapter := m.workflowAdapterForModel(model)
	if adapter == nil {
		err := fmt.Errorf("LLM adapter not configured")
		sp.End(err)
		return nil, err
	}
	if onEvent == nil && adapter.Name() == "api" {
		wrapEvent = nil
	}
	res, err := adapter.RunTurn(ctx, turnReq, wrapEvent)
	if res == nil {
		res = &engine.TurnResult{}
	}
	if err == nil {
		err = engine.ModelFinishRefusal(res.FinishReason)
		if err == nil && strings.TrimSpace(res.Text) == "" {
			err = workFailure(errors.New("Model returned an empty response"))
		}
	}
	status, text := "ok", res.Text
	if err != nil {
		status, text = "error", ""
	}
	comp := makeCompletion(text, res.InputTokens, res.CachedTokens, res.OutputTokens, start, firstAt)
	if err != nil && firstAt.IsZero() {
		comp.TTFTMs = 0
	}
	sp.SetAttr("in_tok", comp.InputTokens)
	sp.SetAttr("cached_tok", comp.CachedTokens)
	sp.SetAttr("out_tok", comp.OutputTokens)
	sp.End(err)
	if m.Metrics != nil {
		m.Metrics.ObserveTurn(role, model, adapter.Name(), status, time.Since(start), time.Duration(comp.TTFTMs)*time.Millisecond, comp.InputTokens, comp.CachedTokens, comp.OutputTokens)
	}
	return comp, err
}

// streamFileKeyRe matches file path entries inside streaming JSON `"files": { "path/to/file.go": "..." }`.
var streamFileKeyRe = regexp.MustCompile(`"([A-Za-z0-9._/\-]+\.[A-Za-z0-9]+)"\s*:\s*"`)

// liveGenTracker parses streaming text_delta + thought_delta into throttled Glass-Cockpit RunStep updates.
type liveGenTracker struct {
	mu            sync.Mutex
	mgr           *Manager
	step          *brain.RunStep
	textBuf       strings.Builder
	thinkBuf      strings.Builder
	filesOrder    []string
	filesSeen     map[string]bool
	lastFlush     time.Time
	approxOutTok  int
	thoughtTokens int
	dirty         bool
	waitAt        time.Time
	waitReason    string
}

func newLiveGenTracker(mgr *Manager, step *brain.RunStep) *liveGenTracker {
	return &liveGenTracker{
		mgr:       mgr,
		step:      step,
		filesSeen: make(map[string]bool),
	}
}

func (lt *liveGenTracker) onEvent(ctx context.Context, ev engine.StreamEvent) {
	if lt == nil || lt.step == nil {
		return
	}
	lt.mu.Lock()
	defer lt.mu.Unlock()
	switch ev.Type {
	case "status":
		switch ev.Phase {
		case "queued", "quota_wait", "retry_wait":
			reason := "model_queue"
			if ev.Phase == "quota_wait" {
				reason = "quota"
			} else if ev.Phase == "retry_wait" {
				reason = "provider_retry"
			}
			if lt.waitAt.IsZero() || lt.waitReason != reason {
				lt.updateWait()
				lt.waitAt, lt.waitReason = time.Now(), reason
			}
			lt.step.Summary, lt.dirty = ev.Message, true
		case "model_slot", "quota_ready", "retry_ready":
			lt.updateWait()
			lt.waitAt = time.Time{}
			lt.step.Summary, lt.dirty = "Generating code", true
		}
	case "thought_progress":
		if ev.Tokens > lt.thoughtTokens {
			lt.thoughtTokens, lt.dirty = ev.Tokens, true
		}
	case "thought_delta":
		if ev.Text != "" {
			lt.thinkBuf.WriteString(ev.Text)
			lt.dirty = true
		}
	case "text_delta":
		if ev.Text != "" {
			lt.textBuf.WriteString(ev.Text)
			lt.approxOutTok = max(1, lt.textBuf.Len()/4)
			lt.dirty = true
			// Scan for newly started file keys in the JSON payload.
			raw := lt.textBuf.String()
			if idx := strings.Index(raw, `"files"`); idx >= 0 {
				matches := streamFileKeyRe.FindAllStringSubmatch(raw[idx:], -1)
				for _, m := range matches {
					if len(m) >= 2 && !forge.IsProcessFile(m[1]) && !lt.filesSeen[m[1]] {
						lt.filesSeen[m[1]] = true
						lt.filesOrder = append(lt.filesOrder, m[1])
					}
				}
			}
		}
	}
	if time.Since(lt.lastFlush) >= 250*time.Millisecond {
		lt.flushLocked(ctx)
	}
}

func (lt *liveGenTracker) flushLocked(ctx context.Context) {
	if !lt.dirty {
		return
	}
	lt.dirty = false
	lt.lastFlush = time.Now()
	if think := redact.RedactText(strings.TrimSpace(lt.thinkBuf.String())); think != "" {
		if len(think) > 240 {
			think = think[len(think)-240:]
		}
		lt.step.Thinking = think
	}
	lt.step.OutputTokens = lt.approxOutTok + max(lt.thoughtTokens, lt.thinkBuf.Len()/4)
	if strings.HasPrefix(lt.step.StepName, "agent_") && lt.textBuf.Len() > 0 {
		lt.step.StdoutTail = shortenAgentOutput(redact.RedactText(lt.textBuf.String()))
	}
	if lt.waitAt.IsZero() {
		if len(lt.filesOrder) > 0 {
			lt.step.FilesTouched = append([]string(nil), lt.filesOrder...)
			curFile := lt.filesOrder[len(lt.filesOrder)-1]
			lt.step.Summary = fmt.Sprintf("Generating %s (%d files)", curFile, len(lt.filesOrder))
		} else if lt.approxOutTok > 0 {
			lt.step.Summary = fmt.Sprintf("Streaming generation (%d tokens)", lt.step.OutputTokens)
		} else if lt.step.Thinking != "" || lt.thoughtTokens > 0 {
			lt.step.Summary = "Reasoning on implementation"
		}
	}
	lt.step.ElapsedMs = time.Since(lt.step.StartedAt).Milliseconds()
	lt.mgr.saveAndEmitStep(ctx, "RUN_STEP_PROGRESS", lt.step)
}

func (lt *liveGenTracker) start(ctx context.Context, cancelGeneration context.CancelFunc) func() {
	watchCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if lt.mgr.runStopped(watchCtx, lt.step.RunID) {
					cancelGeneration()
					return
				}
				lt.mu.Lock()
				lt.updateWait()
				lt.flushLocked(watchCtx)
				lt.mu.Unlock()
			case <-watchCtx.Done():
				return
			}
		}
	}()
	return func() {
		stop()
		<-done
		lt.mu.Lock()
		defer lt.mu.Unlock()
		lt.updateWait()
		lt.flushLocked(ctx)
	}
}

func (lt *liveGenTracker) updateWait() {
	if waited := time.Since(lt.waitAt); !lt.waitAt.IsZero() && waited > 2*time.Second {
		lt.step.WaitReason, lt.step.WaitMs = lt.waitReason, waited.Milliseconds()
		lt.dirty = true
	}
}

type stepStreamWriter struct {
	mu        sync.Mutex
	mgr       *Manager
	ctx       context.Context
	step      *brain.RunStep
	buf       strings.Builder
	lastFlush time.Time
}

func (w *stepStreamWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	w.buf.Write(p)
	if w.buf.Len() > 8000 {
		s := w.buf.String()
		w.buf.Reset()
		w.buf.WriteString(s[len(s)-4000:])
	}
	now := time.Now()
	shouldFlush := w.lastFlush.IsZero() || now.Sub(w.lastFlush) >= 250*time.Millisecond
	if shouldFlush {
		w.lastFlush = now
		w.step.StdoutTail = w.buf.String()
		w.step.ElapsedMs = time.Since(w.step.StartedAt).Milliseconds()
		snap := *w.step
		w.mu.Unlock()
		w.mgr.saveAndEmitStep(w.ctx, "RUN_STEP_PROGRESS", &snap)
		return len(p), nil
	}
	w.mu.Unlock()
	return len(p), nil
}

// AuditInboxCard runs an explicit, opt-in cross-family blocker audit on an Inbox card.
func (m *Manager) AuditInboxCard(ctx context.Context, taskID string) (*brain.AuditReport, *brain.Task, error) {
	task, err := m.loadInboxCardTask(ctx, taskID, "audit")
	if err != nil {
		return nil, nil, err
	}
	return m.auditBuild(ctx, task)
}

func (m *Manager) auditBuild(ctx context.Context, task *brain.Task) (*brain.AuditReport, *brain.Task, error) {
	avoidModel, runID := task.Card.Model, task.Card.RunID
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
	const sysPrompt = `You are a strict cross-family blocker auditor.
Report ONLY real blockers: security vulnerabilities, panics or crashes, broken builds or failing tests, or data loss risks.
Strictly ZERO style, naming, formatting, or readability nitpicks.
Return ONLY raw JSON with this exact schema:
{"clean": true, "summary": "one crisp sentence verdict", "blockers": []}
If there are zero real blockers, set "clean": true and "blockers": [].`

	start := time.Now()
	comp, err := m.completeForWorkflow(ctx, dec.Model, string(router.RoleReview), sysPrompt,
		fmt.Sprintf("Project: %s\nCard: %s\nCode model being audited: %s\n\nArtifact/Diff payload:\n%s", task.ProjectID, task.Title, avoidModel, bundleText))
	if err != nil {
		m.finishVisibleStep(ctx, step, false, "Audit failed: "+err.Error(), nil, "", err.Error(), 0)
		return nil, nil, err
	}
	var parsed struct {
		Clean    bool     `json:"clean"`
		Summary  string   `json:"summary"`
		Blockers []string `json:"blockers"`
	}
	if json.Unmarshal([]byte(extractJSONObject(comp.Text)), &parsed) != nil {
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
		Model: dec.Model, Role: string(router.RoleReview), RouteReason: dec.Reason,
		Summary: parsed.Summary, Blockers: parsed.Blockers, Clean: parsed.Clean,
		DurationMs: time.Since(start).Milliseconds(), CreatedAt: time.Now().UTC(),
	}
	task.Card.Audit = report
	if task.ID != "" {
		if err := m.Brain.Store.UpdateTask(ctx, task); err != nil {
			return nil, nil, err
		}
	}
	m.recordModelTelemetry(ctx, string(router.RoleReview), dec.Model, parsed.Clean, 1, comp.InputTokens, comp.CachedTokens, comp.OutputTokens, comp.TokensPerSec, comp.TTFTMs)
	m.finishVisibleStep(ctx, step, true, report.Summary, nil, strings.Join(report.Blockers, "\n"), "", comp.TokensPerSec)
	if task.ID != "" {
		m.emit("INBOX_UPDATED", map[string]any{"task_id": task.ID, "project_id": task.ProjectID, "audited": true, "clean": report.Clean})
	}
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
	var prevState, prevArt, prevNext string
	if proj.Resume != nil {
		prevState, prevArt, prevNext = proj.Resume.CurrentState, proj.Resume.LastVerifiedArtifact, proj.Resume.NextSuggestedAction
	}
	_ = m.Brain.Store.UpdateProjectResume(ctx, projectID, brain.ProjectResume{
		CurrentState:         firstNonEmpty(currentState, prevState, fmt.Sprintf("Project %s is in stage %s.", proj.Name, proj.Stage)),
		LastVerifiedArtifact: firstNonEmpty(lastVerified, prevArt),
		NextSuggestedAction:  firstNonEmpty(nextAction, prevNext, "Review open Inbox cards or start a focused build run."),
		UpdatedAt:            time.Now().UTC(),
	})
}
