package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/telemetry"
)

func (m *Manager) saveAndEmitStep(ctx context.Context, eventType string, st *brain.RunStep) {
	if st == nil {
		return
	}
	if m.Brain != nil && m.Brain.Store != nil {
		_ = m.Brain.Store.UpsertRunStep(ctx, st)
	}
	payload := map[string]any{
		"id": st.ID, "run_id": st.RunID, "project_id": st.ProjectID, "seq": st.Seq,
		"step_name": st.StepName, "phase": st.Phase, "status": st.Status, "role": st.Role,
		"model": st.Model, "route_reason": st.RouteReason, "summary": st.Summary,
		"files_touched": st.FilesTouched, "stdout_tail": st.StdoutTail, "stderr_tail": st.StderrTail,
		"thinking": st.Thinking, "output_tokens": st.OutputTokens,
		"tokens_per_sec": st.TokensPerSec, "elapsed_ms": st.ElapsedMs, "started_at": st.StartedAt,
	}
	if st.FinishedAt != nil {
		payload["finished_at"] = st.FinishedAt
	}
	m.emit(eventType, payload)
}

func (m *Manager) beginVisibleStep(ctx context.Context, runID, projectID string, seq int, stepName, phase, role, model, routeReason, summary string) *brain.RunStep {
	st := &brain.RunStep{
		ID: brain.NewID(), RunID: runID, ProjectID: projectID, Seq: seq, StepName: stepName,
		Phase: phase, Status: "running", Role: role, Model: model, RouteReason: routeReason, Summary: summary, StartedAt: time.Now().UTC(),
	}
	m.saveAndEmitStep(ctx, "RUN_STEP_STARTED", st)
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
	if tokSec > 0 {
		st.TokensPerSec = tokSec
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
	estOut := outTok
	if estOut <= 0 && len(text) > 0 {
		estOut = max(1, len(text)/4)
	}
	var tokSec float64
	if genDur.Seconds() >= 0.05 && estOut > 0 {
		rate := float64(estOut) / genDur.Seconds()
		if rate <= 500 {
			tokSec = rate
		}
	}
	return &workflowCompletion{Text: text, InputTokens: inTok, CachedTokens: cachedTok, OutputTokens: outTok, TTFTMs: ttft, DurationMs: dur.Milliseconds(), TokensPerSec: tokSec}
}

func (m *Manager) completeForWorkflow(ctx context.Context, model, role, sysPrompt, userPrompt string) (*workflowCompletion, error) {
	return m.completeForWorkflowStream(ctx, model, role, sysPrompt, userPrompt, nil)
}

func (m *Manager) completeForWorkflowStream(ctx context.Context, model, role, sysPrompt, userPrompt string, onEvent func(engine.StreamEvent)) (*workflowCompletion, error) {
	start := time.Now()
	adapterName := "api"
	ctx, sp := telemetry.StartSpan(ctx, "model.turn", map[string]any{
		"role":  role,
		"model": model,
	})
	var firstAt time.Time
	wrapEvent := func(ev engine.StreamEvent) {
		if ev.Type == "text_delta" && ev.Text != "" && firstAt.IsZero() {
			firstAt = time.Now()
		}
		if onEvent != nil {
			onEvent(ev)
		}
	}

	if strings.HasPrefix(strings.ToLower(model), "sub/") && m.Engines != nil {
		subAdapter, _, _ := engine.ResolveSubModel(model)
		adapterName = subAdapter
		if adapter, err := m.Engines.Get(subAdapter); err == nil {
			res, err := adapter.RunTurn(ctx, engine.TurnRequest{
				Model: model, Effort: router.EffortForRole(router.Role(role)), CompiledPacket: sysPrompt, UserPrompt: userPrompt, MaxSteps: 1,
			}, wrapEvent)
			if err != nil {
				sp.End(err)
				if m.Metrics != nil {
					m.Metrics.ObserveTurn(role, model, adapterName, "error", time.Since(start), 0, 0, 0, 0)
				}
				return nil, err
			}
			comp := makeCompletion(res.Text, res.InputTokens, res.CachedTokens, res.OutputTokens, start, firstAt)
			sp.SetAttr("in_tok", comp.InputTokens)
			sp.SetAttr("cached_tok", comp.CachedTokens)
			sp.SetAttr("out_tok", comp.OutputTokens)
			sp.End(nil)
			if m.Metrics != nil {
				m.Metrics.ObserveTurn(role, model, adapterName, "ok", time.Since(start), time.Duration(comp.TTFTMs)*time.Millisecond, comp.InputTokens, comp.CachedTokens, comp.OutputTokens)
			}
			return comp, nil
		}
	}
	if m.LLM == nil {
		err := fmt.Errorf("LLM adapter not configured")
		sp.End(err)
		return nil, err
	}
	if onEvent != nil {
		res, err := m.LLM.RunTurn(ctx, engine.TurnRequest{
			Model: model, Effort: router.EffortForRole(router.Role(role)), CompiledPacket: sysPrompt, UserPrompt: userPrompt, MaxSteps: 1,
		}, wrapEvent)
		if err == nil && strings.TrimSpace(res.Text) != "" {
			comp := makeCompletion(res.Text, res.InputTokens, res.CachedTokens, res.OutputTokens, start, firstAt)
			sp.SetAttr("in_tok", comp.InputTokens)
			sp.SetAttr("cached_tok", comp.CachedTokens)
			sp.SetAttr("out_tok", comp.OutputTokens)
			sp.End(nil)
			if m.Metrics != nil {
				m.Metrics.ObserveTurn(role, model, adapterName, "ok", time.Since(start), time.Duration(comp.TTFTMs)*time.Millisecond, comp.InputTokens, comp.CachedTokens, comp.OutputTokens)
			}
			return comp, nil
		}
		if err != nil && ctx.Err() != nil {
			sp.End(err)
			return nil, err
		}
	}
	raw, u, err := m.LLM.CompleteWithUsage(ctx, model, sysPrompt, userPrompt)
	if err != nil {
		sp.End(err)
		if m.Metrics != nil {
			m.Metrics.ObserveTurn(role, model, adapterName, "error", time.Since(start), 0, 0, 0, 0)
		}
		return nil, err
	}
	comp := makeCompletion(raw, u.InputTokens, u.CachedTokens, u.OutputTokens, start, firstAt)
	sp.SetAttr("in_tok", comp.InputTokens)
	sp.SetAttr("cached_tok", comp.CachedTokens)
	sp.SetAttr("out_tok", comp.OutputTokens)
	sp.End(nil)
	if m.Metrics != nil {
		m.Metrics.ObserveTurn(role, model, adapterName, "ok", time.Since(start), time.Duration(comp.TTFTMs)*time.Millisecond, comp.InputTokens, comp.CachedTokens, comp.OutputTokens)
	}
	return comp, nil
}

// streamFileKeyRe matches file path entries inside streaming JSON `"files": { "path/to/file.go": "..." }`.
var streamFileKeyRe = regexp.MustCompile(`"([A-Za-z0-9._/\-]+\.[A-Za-z0-9]+)"\s*:\s*"`)

// liveGenTracker parses streaming text_delta + thought_delta into throttled Glass-Cockpit RunStep updates.
type liveGenTracker struct {
	mu           sync.Mutex
	mgr          *Manager
	step         *brain.RunStep
	textBuf      strings.Builder
	thinkBuf     strings.Builder
	filesOrder   []string
	filesSeen    map[string]bool
	lastFlush    time.Time
	approxOutTok int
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
	changed := false
	switch ev.Type {
	case "thought_delta":
		if ev.Text != "" {
			lt.thinkBuf.WriteString(ev.Text)
			changed = true
		}
	case "text_delta":
		if ev.Text != "" {
			lt.textBuf.WriteString(ev.Text)
			lt.approxOutTok = max(1, lt.textBuf.Len()/4)
			changed = true
			// Scan for newly started file keys in the JSON payload.
			raw := lt.textBuf.String()
			if idx := strings.Index(raw, `"files"`); idx >= 0 {
				matches := streamFileKeyRe.FindAllStringSubmatch(raw[idx:], -1)
				for _, m := range matches {
					if len(m) >= 2 && !lt.filesSeen[m[1]] {
						lt.filesSeen[m[1]] = true
						lt.filesOrder = append(lt.filesOrder, m[1])
					}
				}
			}
		}
	}
	now := time.Now()
	if !changed || (!lt.lastFlush.IsZero() && now.Sub(lt.lastFlush) < 250*time.Millisecond) {
		lt.mu.Unlock()
		return
	}
	lt.lastFlush = now
	if think := strings.TrimSpace(lt.thinkBuf.String()); think != "" {
		if len(think) > 240 {
			think = think[len(think)-240:]
		}
		lt.step.Thinking = think
	}
	if len(lt.filesOrder) > 0 {
		lt.step.FilesTouched = append([]string(nil), lt.filesOrder...)
		curFile := lt.filesOrder[len(lt.filesOrder)-1]
		lt.step.Summary = fmt.Sprintf("Writing %s (%d file(s))", curFile, len(lt.filesOrder))
	} else if lt.approxOutTok > 0 {
		lt.step.Summary = fmt.Sprintf("Streaming generation (%d tok)", lt.approxOutTok)
	} else if lt.step.Thinking != "" {
		lt.step.Summary = "Reasoning on implementation"
	}
	lt.step.OutputTokens = lt.approxOutTok
	lt.step.ElapsedMs = time.Since(lt.step.StartedAt).Milliseconds()
	snap := *lt.step
	lt.mu.Unlock()

	lt.mgr.saveAndEmitStep(ctx, "RUN_STEP_PROGRESS", &snap)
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
	if err := m.Brain.Store.UpdateTask(ctx, task); err != nil {
		return nil, nil, err
	}
	m.recordModelTelemetry(ctx, string(router.RoleReview), dec.Model, parsed.Clean, 1, comp.InputTokens, comp.CachedTokens, comp.OutputTokens, comp.TokensPerSec, comp.TTFTMs)
	m.finishVisibleStep(ctx, step, true, report.Summary, nil, strings.Join(report.Blockers, "\n"), "", comp.TokensPerSec)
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
