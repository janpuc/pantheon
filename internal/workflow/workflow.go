package workflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/gitship"
	"github.com/janpuc/pantheon/internal/harness"
	"github.com/janpuc/pantheon/internal/notify"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"
	restateserver "github.com/restatedev/sdk-go/server"
)

// RunInput starts a durable worker build/verification run.
type RunInput struct {
	RunID        string             `json:"run_id"`
	ProjectID    string             `json:"project_id"`
	TaskID       string             `json:"task_id,omitempty"`
	Title        string             `json:"title,omitempty"`
	Brief        string             `json:"brief"`
	Role         string             `json:"role,omitempty"`
	Model        string             `json:"model,omitempty"`
	RouteReason  string             `json:"route_reason,omitempty"`
	RequestAudit bool               `json:"request_audit,omitempty"`
	RepoURL      string             `json:"repo_url,omitempty"`
	Branch       string             `json:"branch,omitempty"`
	Attachments  []string           `json:"attachments,omitempty"`
	Sensors      []brain.SensorSpec `json:"sensors,omitempty"`
	Budget       brain.RunBudget    `json:"budget,omitempty"`
}

// RunStatus reports durable progress from Restate workflow state (strictly deterministic across replays).
type RunStatus struct {
	RunID      string            `json:"run_id"`
	ProjectID  string            `json:"project_id"`
	Status     string            `json:"status"`
	Steps      int               `json:"steps"`
	ArtifactID string            `json:"artifact_id,omitempty"`
	Verdict    *brain.RunVerdict `json:"verdict,omitempty"`
}

// StageInput transitions a project through ProjectObject.
type StageInput struct {
	Stage         brain.ProjectStage `json:"stage"`
	WakeCondition string             `json:"wake_condition,omitempty"`
}

// HumanGateInput creates a durable human decision gate waiting at 0 MB RAM.
type HumanGateInput struct {
	TaskID    string             `json:"task_id"`
	ProjectID string             `json:"project_id"`
	Title     string             `json:"title"`
	Summary   string             `json:"summary"`
	Body      string             `json:"body,omitempty"`
	Options   []brain.CardOption `json:"options"`
}

// HumanDecision resolves a waiting HumanGateWorkflow.
type HumanDecision struct {
	Choice string `json:"choice"`
	Notes  string `json:"notes,omitempty"`
}

// SparkInput kicks off the Spark-to-Prototype pipeline.
type SparkInput struct {
	ProjectID string `json:"project_id"`
	Title     string `json:"title"`
	Idea      string `json:"idea"`
	AutoBuild bool   `json:"auto_build,omitempty"`
}

// EventPublisher notifies connected AG-UI SSE clients when runs or inbox cards change.
type EventPublisher func(eventType string, payload map[string]any)

// Manager owns Restate durable service bindings, ingress invocation, and fallback execution.
type Manager struct {
	Brain          *brain.Engine
	Router         *router.Router
	LLM            *engine.APIAdapter
	Engines        *engine.Registry
	Runtime        runtime.WorkerRuntime
	RestateIngress string // e.g. http://pantheon-restate:8080
	RestateAdmin   string // e.g. http://pantheon-restate:9070
	SelfEndpoint   string // e.g. http://pantheon:9080
	Namespace      string
	WorkerImage    string
	Publish        EventPublisher
	Notifier       notify.Notifier
	Shipper        *gitship.Shipper
	PublicURL      string
	Logger         *slog.Logger

	ingressClient *ingress.Client
}

// NewManager configures Restate durable workflows and ingress client.
func NewManager(m Manager) *Manager {
	if m.Logger == nil {
		m.Logger = slog.Default()
	}
	if m.RestateIngress != "" {
		m.ingressClient = ingress.NewClient(strings.TrimRight(m.RestateIngress, "/"))
	}
	return &m
}

// RestateEnabled returns true when an external or bundled Restate runtime is configured.
func (m *Manager) RestateEnabled() bool {
	return m.ingressClient != nil
}

// BuildRestateServer creates the Restate HTTP/2 server with ProjectObject, RunWorkflow,
// HumanGateWorkflow, and MomentumScheduler bound.
func (m *Manager) BuildRestateServer() *restateserver.Restate {
	srv := restateserver.NewRestate()

	// 1. ProjectObject Virtual Object (single-writer per project_id).
	projectObj := restate.NewObject("ProjectObject").
		Handler("TransitionStage", restate.NewObjectHandler(func(ctx restate.ObjectContext, in StageInput) (*brain.Project, error) {
			projectID := restate.Key(ctx)
			return restate.Run(ctx, func(rctx restate.RunContext) (*brain.Project, error) {
				if err := m.Brain.Store.UpdateProjectStage(rctx, projectID, in.Stage, in.WakeCondition); err != nil {
					return nil, err
				}
				return m.Brain.Store.GetProject(rctx, projectID)
			})
		})).
		Handler("CompileContext", restate.NewObjectHandler(func(ctx restate.ObjectContext, _ restate.Void) (*brain.CompiledContext, error) {
			projectID := restate.Key(ctx)
			return restate.Run(ctx, func(rctx restate.RunContext) (*brain.CompiledContext, error) {
				return m.Brain.Reflect(rctx, projectID)
			})
		})).
		Handler("Touch", restate.NewObjectHandler(func(ctx restate.ObjectContext, _ restate.Void) (restate.Void, error) {
			projectID := restate.Key(ctx)
			_, err := restate.Run(ctx, func(rctx restate.RunContext) (restate.Void, error) {
				return restate.Void{}, m.Brain.Store.TouchProject(rctx, projectID)
			})
			return restate.Void{}, err
		}))

	// 2. RunWorkflow (durable journaled worker sandbox execution + verification sensors).
	runWf := restate.NewWorkflow("RunWorkflow",
		restate.WithInactivityTimeout(5*time.Minute),
		restate.WithAbortTimeout(5*time.Minute),
	).
		Handler("Run", restate.NewWorkflowHandler(func(ctx restate.WorkflowContext, in RunInput) (*brain.RunVerdict, error) {
			runID := restate.Key(ctx)
			if in.RunID == "" {
				in.RunID = runID
			}
			restate.Set(ctx, "status", RunStatus{
				RunID:     in.RunID,
				ProjectID: in.ProjectID,
				Status:    "running",
			})

			verdict, err := m.executeDurableRun(ctx, in)
			finalStatus := "succeeded"
			if err != nil || (verdict != nil && !verdict.Success) {
				finalStatus = "failed"
			}
			artID := ""
			if verdict != nil {
				artID = verdict.ArtifactID
			}
			restate.Set(ctx, "status", RunStatus{
				RunID:      in.RunID,
				ProjectID:  in.ProjectID,
				Status:     finalStatus,
				ArtifactID: artID,
				Verdict:    verdict,
			})
			return verdict, err
		})).
		Handler("Status", restate.NewWorkflowSharedHandler(func(ctx restate.WorkflowSharedContext, _ restate.Void) (RunStatus, error) {
			return restate.Get[RunStatus](ctx, "status")
		}))

	// 3. HumanGateWorkflow (0-RAM durable Awakeable/Promise waiting for human decision).
	gateWf := restate.NewWorkflow("HumanGateWorkflow").
		Handler("Run", restate.NewWorkflowHandler(func(ctx restate.WorkflowContext, in HumanGateInput) (HumanDecision, error) {
			gateID := restate.Key(ctx)
			if in.TaskID == "" {
				in.TaskID = gateID
			}
			_, err := restate.Run(ctx, func(rctx restate.RunContext) (restate.Void, error) {
				t := &brain.Task{
					ID:                 in.TaskID,
					ProjectID:          in.ProjectID,
					Title:              in.Title,
					Brief:              in.Summary,
					Kind:               brain.TaskKindHumanGate,
					Status:             brain.TaskStatusWaitingHuman,
					Priority:           10,
					RestateAwakeableID: gateID,
					Card: &brain.InboxCard{
						Summary: in.Summary,
						Body:    in.Body,
						Options: in.Options,
					},
				}
				return restate.Void{}, m.Brain.Store.CreateTask(rctx, t)
			})
			if err != nil {
				return HumanDecision{}, err
			}
			m.emit("INBOX_UPDATED", map[string]any{"task_id": in.TaskID, "project_id": in.ProjectID})
			if m.Notifier != nil {
				_ = m.Notifier.Notify(context.Background(), "Pantheon Gate: "+in.Title, in.Summary, m.PublicURL)
			}

			// Suspend at 0 MB RAM until Resolve() is invoked by PWA or CLI.
			decision, err := restate.Promise[HumanDecision](ctx, "decision").Result()
			if err != nil {
				return HumanDecision{}, err
			}
			_, _ = restate.Run(ctx, func(rctx restate.RunContext) (restate.Void, error) {
				if t, gerr := m.Brain.Store.GetTask(rctx, in.TaskID); gerr == nil {
					t.Status = brain.TaskStatusDone
					if t.Card != nil {
						t.Card.ChosenOption = decision.Choice
						t.Card.DecisionNotes = decision.Notes
					}
					_ = m.Brain.Store.UpdateTask(rctx, t)
				}
				return restate.Void{}, nil
			})
			m.emit("INBOX_UPDATED", map[string]any{"task_id": in.TaskID, "resolved": true, "choice": decision.Choice})
			return decision, nil
		})).
		Handler("Resolve", restate.NewWorkflowSharedHandler(func(ctx restate.WorkflowSharedContext, dec HumanDecision) (restate.Void, error) {
			return restate.Void{}, restate.Promise[HumanDecision](ctx, "decision").Resolve(dec)
		}))

	// 4. MomentumScheduler (Spark spike + 7-Day Decay Guard).
	momentum := restate.NewService("MomentumScheduler").
		Handler("ProcessSpark", restate.NewServiceHandler(func(ctx restate.Context, in SparkInput) (*brain.Task, error) {
			return restate.Run(ctx, func(rctx restate.RunContext) (*brain.Task, error) {
				return m.runSparkSpike(rctx, in)
			})
		})).
		Handler("DecayCheck", restate.NewServiceHandler(func(ctx restate.Context, _ restate.Void) (int, error) {
			return restate.Run(ctx, func(rctx restate.RunContext) (int, error) {
				return m.checkProjectDecay(rctx)
			})
		}))

	return srv.Bind(projectObj).Bind(runWf).Bind(gateWf).Bind(momentum)
}

// RegisterWithRestate registers this pantheond endpoint with Restate Admin API (with retry).
// CancelInvocation requests cancellation of an active Restate invocation via the Admin API.
func (m *Manager) CancelInvocation(ctx context.Context, invocationID string) error {
	if m.RestateAdmin == "" || strings.TrimSpace(invocationID) == "" {
		return nil
	}
	url := strings.TrimRight(m.RestateAdmin, "/") + "/invocations/" + invocationID + "?mode=cancel"
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotFound {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("restate cancel %s status %d: %s", invocationID, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// RegisterWithRestate notifies the Restate admin endpoint of pantheond's HTTP/2 service port.
func (m *Manager) RegisterWithRestate(ctx context.Context) {
	if m.RestateAdmin == "" || m.SelfEndpoint == "" {
		return
	}
	client := &http.Client{Timeout: 8 * time.Second}
	url := strings.TrimRight(m.RestateAdmin, "/") + "/deployments"
	payload, _ := json.Marshal(map[string]any{
		"uri":   m.SelfEndpoint,
		"force": true,
	})

	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				m.Logger.Info("registered pantheon services with restate", "uri", m.SelfEndpoint, "status", resp.StatusCode)
				return
			}
			m.Logger.Warn("restate deployment registration returned non-2xx", "attempt", attempt, "status", resp.StatusCode, "body", string(body))
		} else {
			m.Logger.Warn("waiting for restate admin API", "attempt", attempt, "err", err)
		}
		wait := 3 * time.Second
		if attempt > 15 {
			wait = 15 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// StartRun dispatches a RunWorkflow durably via Restate (or direct goroutine fallback if Restate is disabled).
func (m *Manager) StartRun(ctx context.Context, in RunInput) (*brain.Run, error) {
	if in.RunID == "" {
		in.RunID = brain.NewID()
	}
	if in.Budget.MaxSteps <= 0 {
		in.Budget = brain.DefaultRunBudget()
	}
	if in.Role == "" {
		in.Role = string(router.RoleCode)
	}
	dec := m.Router.ResolveRole(ctx, router.Role(in.Role), in.ProjectID, in.Model, "")
	in.Role = string(dec.Role)
	in.Model = dec.Model
	if in.RouteReason == "" {
		in.RouteReason = dec.Reason
	}
	runEngine := "api"
	tankID := ""
	if dec.Tank != nil {
		runEngine = dec.Tank.EngineAdapter
		tankID = dec.Tank.ID
	} else if subAdapter, _, _ := engine.ResolveSubModel(in.Model); subAdapter != "" {
		runEngine = subAdapter
	}

	driver := "inline"
	if m.Runtime != nil {
		driver = m.Runtime.Driver()
	}

	// Ensure project exists.
	if _, err := m.Brain.Store.GetProject(ctx, in.ProjectID); err != nil {
		_ = m.Brain.Store.UpsertProject(ctx, &brain.Project{
			ID:    in.ProjectID,
			Name:  in.ProjectID,
			Stage: brain.StageBuilding,
		})
	} else {
		_ = m.Brain.Store.UpdateProjectStage(ctx, in.ProjectID, brain.StageBuilding, "")
	}

	run := &brain.Run{
		ID:           in.RunID,
		TaskID:       in.TaskID,
		ProjectID:    in.ProjectID,
		Engine:       runEngine,
		TankID:       tankID,
		Role:         in.Role,
		Model:        in.Model,
		RouteReason:  in.RouteReason,
		WorkerDriver: driver,
		Status:       "queued",
		Budget:       in.Budget,
		StartedAt:    time.Now().UTC(),
	}
	if err := m.Brain.Store.UpsertRun(ctx, run); err != nil {
		return nil, err
	}

	if m.ingressClient != nil {
		resp, err := ingress.WorkflowSend[RunInput](m.ingressClient, "RunWorkflow", in.RunID, "Run").Send(ctx, in)
		if err != nil {
			m.Logger.Warn("restate RunWorkflow send failed, falling back to async execution", "err", err)
		} else {
			run.RestateInvocationID = resp.Id()
			run.Status = "running"
			_ = m.Brain.Store.UpsertRun(ctx, run)
			m.emit("RUN_STARTED", map[string]any{"run_id": run.ID, "project_id": run.ProjectID, "restate_id": run.RestateInvocationID})
			return run, nil
		}
	}

	// Fallback if Restate is disabled or unreachable.
	run.Status = "running"
	_ = m.Brain.Store.UpsertRun(ctx, run)
	go func() {
		_, _ = m.executeRunSteps(context.Background(), in, nil)
	}()
	return run, nil
}

// TransitionProjectStage invokes ProjectObject.TransitionStage via Restate when enabled.
func (m *Manager) TransitionProjectStage(ctx context.Context, projectID string, stage brain.ProjectStage, wake string) (*brain.Project, error) {
	if m.ingressClient != nil {
		proj, err := ingress.Object[StageInput, *brain.Project](m.ingressClient, "ProjectObject", projectID, "TransitionStage").Request(ctx, StageInput{
			Stage:         stage,
			WakeCondition: wake,
		})
		if err == nil {
			return proj, nil
		}
		m.Logger.Warn("restate ProjectObject fallback", "err", err)
	}
	if err := m.Brain.Store.UpdateProjectStage(ctx, projectID, stage, wake); err != nil {
		return nil, err
	}
	return m.Brain.Store.GetProject(ctx, projectID)
}

// CompileProjectContext invokes ProjectObject.CompileContext via Restate when enabled.
func (m *Manager) CompileProjectContext(ctx context.Context, projectID string) (*brain.CompiledContext, error) {
	var cc *brain.CompiledContext
	var err error
	if m.ingressClient != nil {
		cc, err = ingress.Object[restate.Void, *brain.CompiledContext](m.ingressClient, "ProjectObject", projectID, "CompileContext").Request(ctx, restate.Void{})
		if err != nil {
			m.Logger.Warn("restate CompileContext fallback", "err", err)
			cc, err = m.Brain.Reflect(ctx, projectID)
		}
	} else {
		cc, err = m.Brain.Reflect(ctx, projectID)
	}
	if err == nil && cc != nil {
		m.RefreshProjectResume(ctx, projectID, fmt.Sprintf("Updated project memory (%d tokens).", cc.TokenCount), "", "")
	}
	return cc, err
}

// SubmitSpark invokes MomentumScheduler.ProcessSpark via Restate when enabled.
func (m *Manager) SubmitSpark(ctx context.Context, in SparkInput) (*brain.Task, error) {
	if m.ingressClient != nil {
		task, err := ingress.Service[SparkInput, *brain.Task](m.ingressClient, "MomentumScheduler", "ProcessSpark").Request(ctx, in)
		if err == nil {
			return task, nil
		}
		m.Logger.Warn("restate ProcessSpark fallback", "err", err)
	}
	return m.runSparkSpike(ctx, in)
}

// TriggerDecayCheck invokes MomentumScheduler.DecayCheck via Restate when enabled.
func (m *Manager) TriggerDecayCheck(ctx context.Context) (int, error) {
	if m.ingressClient != nil {
		n, err := ingress.Service[restate.Void, int](m.ingressClient, "MomentumScheduler", "DecayCheck").Request(ctx, restate.Void{})
		if err == nil {
			return n, nil
		}
		m.Logger.Warn("restate DecayCheck fallback", "err", err)
	}
	return m.checkProjectDecay(ctx)
}

// ResolveHumanGate resolves a waiting decision card (via Restate Promise if bound, plus direct DB update).
func (m *Manager) ResolveHumanGate(ctx context.Context, taskID, choice, notes string) (*brain.Task, error) {
	task, err := m.Brain.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if m.ingressClient != nil && task.RestateAwakeableID != "" {
		_, _ = ingress.Workflow[HumanDecision, restate.Void](m.ingressClient, "HumanGateWorkflow", task.RestateAwakeableID, "Resolve").Request(ctx, HumanDecision{
			Choice: choice,
			Notes:  notes,
		})
	}
	task.Status = brain.TaskStatusDone
	if task.Card != nil {
		task.Card.ChosenOption = choice
		task.Card.DecisionNotes = notes
	}
	if err := m.Brain.Store.UpdateTask(ctx, task); err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{"task_id": task.ID, "choice": choice, "notes": notes})
	_ = m.Brain.Store.AppendEvent(ctx, &brain.Event{
		SessionID: "default",
		ProjectID: task.ProjectID,
		Kind:      brain.EventCardDecision,
		Payload:   payload,
	})
	m.emit("INBOX_UPDATED", map[string]any{"task_id": task.ID, "choice": choice, "resolved": true})
	return task, nil
}

// executeDurableRun wraps each worker phase inside restate.Run so restarts replay completed steps cleanly.
func (m *Manager) executeDurableRun(wctx restate.WorkflowContext, in RunInput) (*brain.RunVerdict, error) {
	return m.executeRunSteps(wctx, in, func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		return restate.Run(wctx, func(rctx restate.RunContext) ([]byte, error) {
			return fn(rctx)
		}, restate.WithName(name))
	})
}

type stepRunner func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error)

type generatedBundle struct {
	Summary      string             `json:"summary"`
	Files        map[string]string  `json:"files"`
	Sensors      []brain.SensorSpec `json:"sensors,omitempty"`
	InputTokens  int                `json:"input_tokens,omitempty"`
	CachedTokens int                `json:"cached_tokens,omitempty"`
	OutputTokens int                `json:"output_tokens,omitempty"`
	TokensPerSec float64            `json:"tokens_per_sec,omitempty"`
	TTFTMs       int64              `json:"ttft_ms,omitempty"`
	Role         string             `json:"role,omitempty"`
	Model        string             `json:"model,omitempty"`
	RouteReason  string             `json:"route_reason,omitempty"`
}

type runUsage struct {
	InputTokens  int
	CachedTokens int
	OutputTokens int
	CostUSD      float64
	ListValueUSD float64
	TokensPerSec float64
	TTFTMs       int64
}

func (m *Manager) executeRunSteps(ctx context.Context, in RunInput, step stepRunner) (*brain.RunVerdict, error) {
	runStep := func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		if step != nil {
			return step(name, fn)
		}
		return fn(ctx)
	}

	stepSeq := 0
	nextSeq := func() int {
		stepSeq++
		return stepSeq
	}

	// Step 1: Provision isolated worker sandbox.
	sandboxSeq := nextSeq()
	handleBytes, err := runStep("create_sandbox", func(sctx context.Context) ([]byte, error) {
		st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, sandboxSeq, "create_sandbox", "sandbox", in.Role, in.Model, in.RouteReason, "Provisioning isolated worker sandbox")
		if m.Runtime == nil {
			m.finishVisibleStep(sctx, st, false, "Worker runtime is not configured", nil, "", "worker runtime is not configured", 0)
			return nil, fmt.Errorf("worker runtime is not configured")
		}
		h, err := m.Runtime.Create(sctx, runtime.SandboxSpec{
			RunID:      in.RunID,
			ProjectID:  in.ProjectID,
			Namespace:  m.Namespace,
			Image:      m.WorkerImage,
			MaxWallSec: int64(in.Budget.MaxWallSec),
		})
		if err != nil {
			m.finishVisibleStep(sctx, st, false, "Failed to provision sandbox", nil, "", err.Error(), 0)
			return nil, err
		}
		m.finishVisibleStep(sctx, st, true, fmt.Sprintf("Sandbox ready (%s)", h.Driver), nil, "", "", 0)
		return json.Marshal(h)
	})
	if err != nil {
		verdict := &brain.RunVerdict{Success: false, Summary: "Failed to create worker sandbox", Error: err.Error()}
		_, _ = runStep("finalize_create_error", func(sctx context.Context) ([]byte, error) {
			m.finalizeRun(sctx, in, 1, "", runUsage{}, verdict)
			return nil, nil
		})
		return verdict, nil
	}
	var handle runtime.SandboxHandle
	_ = json.Unmarshal(handleBytes, &handle)

	// Optional Git workspace mode: clone repo, sync AGENTS.md/SKILL.md, and gather code-intel outline.
	var repoOutline string
	if in.RepoURL == "" {
		if proj, perr := m.Brain.Store.GetProject(ctx, in.ProjectID); perr == nil && proj != nil {
			if proj.RepoURL != "" {
				in.RepoURL = proj.RepoURL
				if in.Branch == "" {
					in.Branch = proj.DefaultBranch
				}
			} else if len(proj.Manifest.Repos) > 0 {
				in.RepoURL = proj.Manifest.Repos[0].URL
				if in.Branch == "" {
					in.Branch = proj.Manifest.Repos[0].DefaultBranch
				}
			}
		}
	}
	if in.RepoURL != "" {
		branch := in.Branch
		if branch == "" {
			branch = "main"
		}
		cloneSeq := nextSeq()
		outlineBytes, _ := runStep("clone_git_workspace", func(sctx context.Context) ([]byte, error) {
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, cloneSeq, "clone_git_workspace", "plan", in.Role, in.Model, in.RouteReason, fmt.Sprintf("Cloning %s (%s)", in.RepoURL, branch))
			cloneCmd := []string{"sh", "-c", fmt.Sprintf("git -c safe.directory='*' clone --depth 1 --branch %q %q /workspace 2>&1 || git -c safe.directory='*' clone --depth 1 %q /workspace 2>&1", branch, in.RepoURL, in.RepoURL)}
			if res, cerr := m.Runtime.Exec(sctx, handle, cloneCmd, runtime.ExecOpts{WorkDir: "/tmp", Timeout: 90 * time.Second}); cerr != nil {
				m.finishVisibleStep(sctx, st, false, "Git clone failed", nil, res.Stdout, res.Stderr, 0)
				return nil, fmt.Errorf("git clone %s failed (%w): %s %s", in.RepoURL, cerr, res.Stdout, res.Stderr)
			}
			outRes, _ := m.Runtime.Exec(sctx, handle, []string{"sh", "-c", "code-intel outline /workspace 2>/dev/null | head -c 2400 || ls -la /workspace"}, runtime.ExecOpts{WorkDir: handle.WorkDir, Timeout: 30 * time.Second})
			wc := harness.ExtractWorkspaceContext(sctx, m.Runtime, handle)
			harness.SyncToBrain(sctx, m.Brain, in.ProjectID, wc)
			combined := strings.TrimSpace(outRes.Stdout)
			if wc.Rules != "" {
				combined = strings.TrimSpace(combined + "\n\nRepository instructions (AGENTS.md / CLAUDE.md auto-synced):\n" + wc.Rules)
			}
			if idx := wc.SkillIndex(); idx != "" {
				combined = strings.TrimSpace(combined + "\n\n" + idx)
			}
			m.finishVisibleStep(sctx, st, true, "Cloned repo, synced workspace rules, and extracted outline", nil, outRes.Stdout, outRes.Stderr, 0)
			return []byte(combined), nil
		})
		repoOutline = string(outlineBytes)
	}

	// Materialize any RunInput.Attachments into /workspace/.pantheon/inputs/<filename> and prepare outputs dir.
	if len(in.Attachments) > 0 {
		inputListBytes, _ := runStep("materialize_inputs", func(sctx context.Context) ([]byte, error) {
			var lines []string
			_, _ = m.Runtime.Exec(sctx, handle, []string{"mkdir", "-p", filepath.Join(handle.WorkDir, ".pantheon", "inputs"), filepath.Join(handle.WorkDir, ".pantheon", "outputs")}, runtime.ExecOpts{WorkDir: handle.WorkDir, Timeout: 15 * time.Second})
			for _, rawID := range in.Attachments {
				art, data, aerr := m.Brain.Store.ReadArtifact(sctx, rawID, 0, 0)
				if aerr != nil || art == nil {
					continue
				}
				fname := filepath.Base(art.Filename)
				if fname == "" || fname == "." || fname == "/" {
					fname = strings.TrimPrefix(art.ID, "artifact://")
				}
				dest := filepath.Join(handle.WorkDir, ".pantheon", "inputs", fname)
				b64 := base64.StdEncoding.EncodeToString(data)
				cmd := []string{"sh", "-c", fmt.Sprintf("printf '%%s' %q | base64 -d > %q", b64, dest)}
				if _, eerr := m.Runtime.Exec(sctx, handle, cmd, runtime.ExecOpts{WorkDir: handle.WorkDir, Timeout: 30 * time.Second}); eerr == nil {
					lines = append(lines, fmt.Sprintf("- %s (%s, %d bytes, %s)", dest, art.ContentType, art.SizeBytes, art.ID))
				}
			}
			return []byte(strings.Join(lines, "\n")), nil
		})
		if len(inputListBytes) > 0 {
			repoOutline = strings.TrimSpace(repoOutline + "\n\nMaterialized input files (write downloadable output files to /workspace/.pantheon/outputs/):\n" + string(inputListBytes))
		}
	}

	sensors := in.Sensors
	autoSensors := len(sensors) == 0

	maxIter := in.Budget.MaxSteps
	if maxIter <= 0 || maxIter > 4 {
		maxIter = 3
	}
	breaker := runtime.NewLoopBreaker(in.Budget.MaxStrikes)

	var (
		lastError    string
		lastBundle   generatedBundle
		lastVerdict  []brain.SensorVerdict
		diffStat     string
		diffPatch    string
		allPassed    bool
		loopBroken   bool
		stepsUsed    int
		totalIn      int
		totalCached  int
		totalOut     int
		lastTokSec   float64
		lastTTFTMs   int64
		activeRole   = in.Role
		activeModel  = in.Model
		activeReason = in.RouteReason
		steerHistory []string
	)
	if activeRole == "" {
		activeRole = string(router.RoleCode)
	}

	for iter := 1; iter <= maxIter; iter++ {
		stepsUsed = iter

		// Consume any live mid-run operator steering messages before code generation/retry.
		steerSeq := nextSeq()
		steerBytes, _ := runStep(fmt.Sprintf("consume_steers_%d", iter), func(sctx context.Context) ([]byte, error) {
			pending, err := m.Brain.Store.ConsumePendingRunSteers(sctx, in.RunID, fmt.Sprintf("generate_code_%d", iter))
			if err != nil || len(pending) == 0 {
				return nil, nil
			}
			var msgs []string
			for _, p := range pending {
				msgs = append(msgs, p.Message)
			}
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, steerSeq, fmt.Sprintf("apply_steer_%d", iter), "steering", activeRole, activeModel, activeReason, fmt.Sprintf("Applying %d operator steering note(s)", len(msgs)))
			m.finishVisibleStep(sctx, st, true, "Injected operator steering: "+strings.Join(msgs, " | "), nil, strings.Join(msgs, "\n"), "", 0)
			return json.Marshal(msgs)
		})
		if len(steerBytes) > 0 {
			var newMsgs []string
			if json.Unmarshal(steerBytes, &newMsgs) == nil && len(newMsgs) > 0 {
				steerHistory = append(steerHistory, newMsgs...)
			}
		}

		// Automatic Loop-Breaker strike-2 escalation: switch to RoleDeep on retry >= 2.
		iterRole := activeRole
		iterModel := activeModel
		iterReason := activeReason
		if iter >= 2 && lastError != "" && iterRole != string(router.RoleDeep) {
			escBytes, _ := runStep(fmt.Sprintf("escalate_deep_%d", iter), func(sctx context.Context) ([]byte, error) {
				dec := m.Router.ResolveRole(sctx, router.RoleDeep, in.ProjectID, "", "")
				return json.Marshal(map[string]string{
					"role":   string(dec.Role),
					"model":  dec.Model,
					"reason": "strike-2 escalation (" + dec.Reason + ")",
				})
			})
			var esc map[string]string
			if json.Unmarshal(escBytes, &esc) == nil && esc["model"] != "" {
				iterRole = esc["role"]
				iterModel = esc["model"]
				iterReason = esc["reason"]
				activeRole = iterRole
				activeModel = iterModel
				activeReason = iterReason
			}
		}

		// Step 2.N: Generate or refine project files via LLM.
		codeSeq := nextSeq()
		bundleBytes, berr := runStep(fmt.Sprintf("generate_code_%d", iter), func(sctx context.Context) ([]byte, error) {
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, codeSeq, fmt.Sprintf("generate_code_%d", iter), "code", iterRole, iterModel, iterReason, fmt.Sprintf("Generating code (attempt %d)", iter))
			runCopy := in
			runCopy.Role = iterRole
			runCopy.Model = iterModel
			runCopy.RouteReason = iterReason
			b, err := m.generateProjectFiles(sctx, runCopy, repoOutline, lastError, steerHistory)
			if err != nil {
				m.finishVisibleStep(sctx, st, false, "Code generation failed", nil, "", err.Error(), 0)
				return nil, err
			}
			b.Role = iterRole
			b.Model = iterModel
			b.RouteReason = iterReason
			files := mapKeys(b.Files)
			m.finishVisibleStep(sctx, st, true, b.Summary, files, "", "", b.TokensPerSec)
			return json.Marshal(b)
		})
		if berr != nil {
			ee := engine.ClassifyError(berr, 0)
			lastError = ee.Summary
			// Fail fast on non-retryable terminal errors (expired login, invalid request, canceled)
			// so the Inbox card gets a crisp human summary instead of burning retry loops.
			if !ee.Retryable && (ee.Code == engine.ErrCodeAuthExpired || ee.Code == engine.ErrCodeInvalidRequest || ee.Code == engine.ErrCodeCancelled) {
				loopBroken = true
				break
			}
			if tripped, _ := breaker.Record(lastError, ""); tripped {
				loopBroken = true
				break
			}
			continue
		}
		_ = json.Unmarshal(bundleBytes, &lastBundle)
		totalIn += lastBundle.InputTokens
		totalCached += lastBundle.CachedTokens
		totalOut += lastBundle.OutputTokens
		if lastBundle.TokensPerSec > 0 {
			lastTokSec = lastBundle.TokensPerSec
		}
		if lastBundle.TTFTMs > 0 {
			lastTTFTMs = lastBundle.TTFTMs
		}
		if len(lastBundle.Sensors) > 0 && len(in.Sensors) == 0 {
			sensors = lastBundle.Sensors
			autoSensors = false
		}

		// Step 3.N: Materialize files inside sandbox and execute deterministic verification sensors.
		verifySeq := nextSeq()
		sensorBytes, serr := runStep(fmt.Sprintf("write_and_verify_%d", iter), func(sctx context.Context) ([]byte, error) {
			files := mapKeys(lastBundle.Files)
			activeSensors := sensors
			if autoSensors || len(activeSensors) == 0 {
				activeSensors = runtime.DetectWorkspaceAutoSensors(sctx, m.Runtime, handle, lastBundle.Files)
			}
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, verifySeq, fmt.Sprintf("write_and_verify_%d", iter), "verify", iterRole, iterModel, iterReason, fmt.Sprintf("Writing %d files and running %d sensor(s)", len(files), len(activeSensors)))
			writeFiles := func(h runtime.SandboxHandle) error {
				for relPath, content := range lastBundle.Files {
					clean := filepath.Clean(relPath)
					if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
						continue
					}
					fullPath := filepath.Join(h.WorkDir, clean)
					dir := filepath.Dir(fullPath)
					b64 := base64.StdEncoding.EncodeToString([]byte(content))
					cmd := []string{"sh", "-c", fmt.Sprintf("mkdir -p %q && printf '%%s' %q | base64 -d > %q", dir, b64, fullPath)}
					if res, eerr := m.Runtime.Exec(sctx, h, cmd, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second}); eerr != nil {
						return fmt.Errorf("write %s failed (%w): stdout=%q stderr=%q", relPath, eerr, res.Stdout, res.Stderr)
					}
				}
				return nil
			}
			if err := writeFiles(handle); err != nil {
				// If the worker pod was evicted or terminated across replay, recreate a fresh sandbox once.
				if recreated, cerr := m.Runtime.Create(sctx, runtime.SandboxSpec{
					RunID:      in.RunID + fmt.Sprintf("-r%d", iter),
					ProjectID:  in.ProjectID,
					Namespace:  m.Namespace,
					Image:      m.WorkerImage,
					MaxWallSec: int64(in.Budget.MaxWallSec),
				}); cerr == nil {
					handle = recreated
					if err2 := writeFiles(handle); err2 != nil {
						m.finishVisibleStep(sctx, st, false, "Failed writing files into sandbox", files, "", err2.Error(), 0)
						return nil, err2
					}
				} else {
					m.finishVisibleStep(sctx, st, false, "Failed writing files into sandbox", files, "", err.Error(), 0)
					return nil, err
				}
			}
			// Run go mod tidy if go.mod exists and go.sum is absent.
			if _, hasGoMod := lastBundle.Files["go.mod"]; hasGoMod {
				m.progressVisibleStep(sctx, st, "Running go mod tidy and verification sensors", files, "", "")
				_, _ = m.Runtime.Exec(sctx, handle, []string{"go", "mod", "tidy"}, runtime.ExecOpts{WorkDir: handle.WorkDir, Timeout: 60 * time.Second})
			}
			verdicts, ok := runtime.RunSensors(sctx, m.Runtime, handle, activeSensors)
			var dStat, dPatch string
			if in.RepoURL != "" {
				_, _ = m.Runtime.Exec(sctx, handle, []string{"sh", "-c", "git -c safe.directory='*' add -N . 2>/dev/null || true"}, runtime.ExecOpts{WorkDir: handle.WorkDir, Timeout: 15 * time.Second})
				stRes, _ := m.Runtime.Exec(sctx, handle, []string{"sh", "-c", "git -c safe.directory='*' diff --stat; git -c safe.directory='*' status -s"}, runtime.ExecOpts{WorkDir: handle.WorkDir, Timeout: 15 * time.Second})
				dStat = strings.TrimSpace(stRes.Stdout)
				ptRes, _ := m.Runtime.Exec(sctx, handle, []string{"sh", "-c", "git -c safe.directory='*' diff | head -c 32768"}, runtime.ExecOpts{WorkDir: handle.WorkDir, Timeout: 15 * time.Second})
				dPatch = ptRes.Stdout
			}
			var outParts []string
			for _, v := range verdicts {
				statusLabel := "PASS"
				if !v.Passed {
					statusLabel = fmt.Sprintf("FAIL (exit %d)", v.ExitCode)
				}
				outParts = append(outParts, fmt.Sprintf("[%s] %s (%dms)\n%s", statusLabel, v.Name, v.DurationMs, strings.TrimSpace(v.Output)))
			}
			tail := strings.Join(outParts, "\n")
			summary := fmt.Sprintf("All %d verification sensor(s) passed", len(verdicts))
			if !ok {
				summary = "Verification sensor(s) failed"
			}
			if ok {
				m.finishVisibleStep(sctx, st, true, summary, files, tail, "", 0)
			} else {
				m.finishVisibleStep(sctx, st, false, summary, files, "", tail, 0)
			}
			return json.Marshal(struct {
				OK        bool                  `json:"ok"`
				Verdicts  []brain.SensorVerdict `json:"verdicts"`
				DiffStat  string                `json:"diff_stat,omitempty"`
				DiffPatch string                `json:"diff_patch,omitempty"`
			}{OK: ok, Verdicts: verdicts, DiffStat: dStat, DiffPatch: dPatch})
		})
		if serr != nil {
			lastError = serr.Error()
			if tripped, _ := breaker.Record(lastError, ""); tripped {
				loopBroken = true
				break
			}
			continue
		}
		var sr struct {
			OK        bool                  `json:"ok"`
			Verdicts  []brain.SensorVerdict `json:"verdicts"`
			DiffStat  string                `json:"diff_stat,omitempty"`
			DiffPatch string                `json:"diff_patch,omitempty"`
		}
		_ = json.Unmarshal(sensorBytes, &sr)
		lastVerdict = sr.Verdicts
		diffStat = sr.DiffStat
		diffPatch = sr.DiffPatch
		if sr.OK {
			allPassed = true
			break
		}
		var errParts []string
		for _, v := range sr.Verdicts {
			if !v.Passed {
				errParts = append(errParts, fmt.Sprintf("%s (exit %d): %s", v.Name, v.ExitCode, v.Output))
			}
		}
		lastError = strings.Join(errParts, "\n")
		if tripped, _ := breaker.Record(lastError, strings.Join(mapKeys(lastBundle.Files), ",")); tripped {
			loopBroken = true
			break
		}
	}

	// Step 4: Collect any output files written to /workspace/.pantheon/outputs/, persist verified bundle, emit card, then destroy sandbox.
	finSeq := nextSeq()
	verdictBytes, _ := runStep("finalize_and_emit_card", func(sctx context.Context) ([]byte, error) {
		st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, finSeq, "finalize_and_emit_card", "finalize", activeRole, activeModel, activeReason, "Collecting artifacts and emitting Inbox card")
		var outputArtifacts []brain.Artifact
		outDir := filepath.Join(handle.WorkDir, ".pantheon", "outputs")
		if listRes, lerr := m.Runtime.Exec(sctx, handle, []string{"sh", "-c", fmt.Sprintf("test -d %q && find %q -maxdepth 2 -type f | sort || true", outDir, outDir)}, runtime.ExecOpts{WorkDir: handle.WorkDir, Timeout: 15 * time.Second}); lerr == nil {
			for _, fpath := range strings.Split(strings.TrimSpace(listRes.Stdout), "\n") {
				fpath = strings.TrimSpace(fpath)
				if fpath == "" {
					continue
				}
				b64Res, rerr := m.Runtime.Exec(sctx, handle, []string{"sh", "-c", fmt.Sprintf("base64 %q | tr -d '\\n'", fpath)}, runtime.ExecOpts{WorkDir: handle.WorkDir, Timeout: 20 * time.Second})
				if rerr != nil || strings.TrimSpace(b64Res.Stdout) == "" {
					continue
				}
				rawData, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(b64Res.Stdout))
				if derr != nil {
					continue
				}
				fname := filepath.Base(fpath)
				ctype := mime.TypeByExtension(filepath.Ext(fname))
				if ctype == "" {
					ctype = http.DetectContentType(rawData)
				}
				if art, aerr := m.Brain.Store.SaveFileArtifact(sctx, in.ProjectID, in.RunID, fname, ctype, rawData); aerr == nil {
					outputArtifacts = append(outputArtifacts, *art)
				}
			}
		}

		var artID string
		if len(lastBundle.Files) > 0 {
			bundleDump, _ := json.MarshalIndent(map[string]any{
				"run_id":     in.RunID,
				"project_id": in.ProjectID,
				"repo_url":   in.RepoURL,
				"branch":     in.Branch,
				"summary":    lastBundle.Summary,
				"diff_stat":  diffStat,
				"diff_patch": diffPatch,
				"files":      lastBundle.Files,
				"sensors":    lastVerdict,
			}, "", "  ")
			if art, aerr := m.Brain.Store.SaveFileArtifact(sctx, in.ProjectID, in.RunID, in.ProjectID+"-bundle.json", "application/json", bundleDump); aerr == nil {
				artID = art.ID
			}
		}

		summary := lastBundle.Summary
		if summary == "" {
			if allPassed {
				summary = fmt.Sprintf("Verified worker build for %s (%d files)", in.ProjectID, len(lastBundle.Files))
			} else {
				summary = fmt.Sprintf("Worker build failed verification for %s", in.ProjectID)
			}
		}

		verdict := &brain.RunVerdict{
			Success:         allPassed,
			Summary:         summary,
			ArtifactID:      artID,
			OutputArtifacts: outputArtifacts,
			FilesCreated:    mapKeys(lastBundle.Files),
			Sensors:         lastVerdict,
			LoopBroken:      loopBroken,
			Error:           lastError,
		}
		inFinal := in
		inFinal.Role = activeRole
		inFinal.Model = activeModel
		inFinal.RouteReason = activeReason
		usage := runUsage{
			InputTokens:  totalIn,
			CachedTokens: totalCached,
			OutputTokens: totalOut,
			CostUSD:      router.EstimateCostUSD(activeModel, totalIn, totalCached, totalOut),
			ListValueUSD: router.EstimateListCostUSD(activeModel, totalIn, totalCached, totalOut),
			TokensPerSec: lastTokSec,
			TTFTMs:       lastTTFTMs,
		}
		cardID := m.finalizeRun(sctx, inFinal, stepsUsed, diffStat, usage, verdict)
		if in.RequestAudit && cardID != "" {
			_, _, _ = m.AuditInboxCard(sctx, cardID)
		}
		m.finishVisibleStep(sctx, st, allPassed, summary, verdict.FilesCreated, "", lastError, lastTokSec)
		return json.Marshal(verdict)
	})

	_, _ = runStep("destroy_sandbox", func(sctx context.Context) ([]byte, error) {
		return nil, m.Runtime.Destroy(sctx, handle)
	})

	var finalVerdict brain.RunVerdict
	_ = json.Unmarshal(verdictBytes, &finalVerdict)
	return &finalVerdict, nil
}

func (m *Manager) finalizeRun(ctx context.Context, in RunInput, steps int, diffStat string, usage runUsage, verdict *brain.RunVerdict) string {
	now := time.Now().UTC()
	status := "succeeded"
	if !verdict.Success {
		status = "failed"
	}
	if run, err := m.Brain.Store.GetRun(ctx, in.RunID); err == nil {
		run.Role = in.Role
		run.Model = in.Model
		run.RouteReason = in.RouteReason
		run.Status = status
		run.Steps = steps
		run.InputTokens = usage.InputTokens
		run.CachedTokens = usage.CachedTokens
		run.OutputTokens = usage.OutputTokens
		run.CostUSD = usage.CostUSD
		run.Verdict = verdict
		run.FinishedAt = &now
		_ = m.Brain.Store.UpsertRun(ctx, run)
	}
	if in.Model != "" && (usage.InputTokens > 0 || usage.OutputTokens > 0) {
		_ = m.Brain.Store.RecordTankUsage(ctx, in.Model, usage.InputTokens, usage.CachedTokens, usage.OutputTokens, usage.CostUSD)
	}
	if in.Model != "" {
		role := in.Role
		if role == "" {
			role = string(router.RoleCode)
		}
		listUSD := usage.ListValueUSD
		if listUSD == 0 && (usage.InputTokens > 0 || usage.OutputTokens > 0) {
			listUSD = router.EstimateListCostUSD(in.Model, usage.InputTokens, usage.CachedTokens, usage.OutputTokens)
		}
		_ = m.Brain.Store.RecordScoreboardSample(ctx, brain.ScoreboardSample{
			Role:           role,
			Model:          in.Model,
			Passed:         verdict.Success,
			Steps:          steps,
			TokPerSec:      usage.TokensPerSec,
			TTFTMs:         usage.TTFTMs,
			ActualSpendUSD: usage.CostUSD,
			ListValueUSD:   listUSD,
		})
	}

	// Emit Artifact Card or Blocker Card to Inbox.
	title := in.Title
	if title == "" {
		if verdict.Success {
			title = fmt.Sprintf("Verified build ready: %s", in.ProjectID)
		} else {
			title = fmt.Sprintf("Build blocked: %s", in.ProjectID)
		}
	}
	options := []brain.CardOption{
		{Key: "approve", Label: "Approve & Ship", Style: "primary"},
		{Key: "iterate", Label: "Request Changes", Style: "secondary"},
		{Key: "park", Label: "Park Project", Style: "secondary"},
	}
	if !verdict.Success {
		options = []brain.CardOption{
			{Key: "retry", Label: "Retry Run", Style: "primary"},
			{Key: "park", Label: "Park", Style: "secondary"},
		}
	}
	diffSummary := ""
	if diffStat != "" {
		diffSummary = diffStat
	} else if len(verdict.FilesCreated) > 0 {
		if len(verdict.FilesCreated) == 1 {
			diffSummary = "1 file updated"
		} else {
			diffSummary = fmt.Sprintf("%d files updated", len(verdict.FilesCreated))
		}
	}
	cardTask := &brain.Task{
		ProjectID: in.ProjectID,
		Title:     title,
		Brief:     verdict.Summary,
		Kind:      brain.TaskKindHumanGate,
		Status:    brain.TaskStatusWaitingHuman,
		Priority:  15,
		Card: &brain.InboxCard{
			Summary:      verdict.Summary,
			FilesCreated: verdict.FilesCreated,
			RunID:        in.RunID,
			ArtifactID:   verdict.ArtifactID,
			Artifacts:    verdict.OutputArtifacts,
			DiffSummary:  diffSummary,
			Role:         in.Role,
			Model:        in.Model,
			RouteReason:  in.RouteReason,
			Sensors:      verdict.Sensors,
			Options:      options,
		},
	}
	_ = m.Brain.Store.CreateTask(ctx, cardTask)
	if verdict.Success {
		_ = m.Brain.Store.UpdateProjectStage(ctx, in.ProjectID, brain.StageShipping, "")
		projLabel := in.ProjectID
		if p, err := m.Brain.Store.GetProject(ctx, in.ProjectID); err == nil && p != nil && strings.TrimSpace(p.Name) != "" {
			projLabel = p.Name
		}
		var checkNames []string
		for _, s := range verdict.Sensors {
			if s.Name != "" {
				checkNames = append(checkNames, s.Name)
			}
		}
		checkDesc := "all checks"
		if len(checkNames) > 0 {
			checkDesc = strings.Join(checkNames, ", ")
		}
		fileDesc := ""
		if len(verdict.FilesCreated) > 0 {
			shown := verdict.FilesCreated
			if len(shown) > 5 {
				shown = shown[:5]
			}
			fileDesc = fmt.Sprintf(" (%d files: %s)", len(verdict.FilesCreated), strings.Join(shown, ", "))
		}
		summaryClean := strings.TrimSpace(verdict.Summary)
		var outcomeStatement string
		if summaryClean != "" && !strings.HasPrefix(summaryClean, "Verified worker build for ") {
			if len(summaryClean) > 180 {
				summaryClean = strings.TrimSpace(summaryClean[:180])
			}
			summaryClean = strings.TrimRight(summaryClean, ".")
			outcomeStatement = fmt.Sprintf("%s: %s (verified via %s%s).", projLabel, summaryClean, checkDesc, fileDesc)
		} else {
			outcomeStatement = fmt.Sprintf("%s verified via %s%s.", projLabel, checkDesc, fileDesc)
		}
		scope := "project:" + in.ProjectID
		if existingClaims, err := m.Brain.Store.ListClaims(ctx, scope, true); err == nil {
			for _, ex := range existingClaims {
				if ex.Layer != brain.LayerExperience {
					continue
				}
				if strings.EqualFold(strings.TrimSpace(ex.Statement), outcomeStatement) {
					continue
				}
				lower := strings.ToLower(ex.Statement)
				if strings.Contains(lower, "verification sensors") ||
					strings.Contains(lower, " passed ") ||
					strings.Contains(lower, "verified via ") {
					_ = m.Brain.Store.UpdateClaimStatus(ctx, ex.ID, brain.ClaimSuperseded)
				}
			}
		}
		_ = m.Brain.Retain(ctx, &brain.Claim{
			Scope:      scope,
			Layer:      brain.LayerExperience,
			Statement:  outcomeStatement,
			Confidence: 0.95,
		})
		m.RefreshProjectResume(ctx, in.ProjectID,
			fmt.Sprintf("Build verified (%d/%d checks passed) via %s.", len(verdict.Sensors), len(verdict.Sensors), in.Model),
			verdict.ArtifactID,
			"Approve & Ship the open Inbox card or run an optional cross-family Audit.",
		)
	} else {
		m.RefreshProjectResume(ctx, in.ProjectID,
			fmt.Sprintf("Latest build failed after %d step(s): %s", steps, verdict.Summary),
			verdict.ArtifactID,
			"Inspect the Step Rail logs and retry or steer the next build.",
		)
	}
	m.emit("RUN_FINISHED", map[string]any{
		"run_id":       in.RunID,
		"project_id":   in.ProjectID,
		"role":         in.Role,
		"model":        in.Model,
		"route_reason": in.RouteReason,
		"success":      verdict.Success,
		"artifact_id":  verdict.ArtifactID,
		"card_id":      cardTask.ID,
	})
	m.emit("INBOX_UPDATED", map[string]any{"task_id": cardTask.ID, "project_id": in.ProjectID})
	if m.Notifier != nil {
		_ = m.Notifier.Notify(context.Background(), title, verdict.Summary, m.PublicURL)
	}
	return cardTask.ID
}

func (m *Manager) generateProjectFiles(ctx context.Context, in RunInput, repoOutline, previousError string, steers []string) (*generatedBundle, error) {
	sysPrompt := `You are a senior Go software engineer inside an isolated build sandbox.
Return ONLY a single raw JSON object (no markdown fences, no commentary) with this exact schema:
{
  "summary": "one sentence summary of what was built",
  "files": {
    "go.mod": "module example.com/app\n\ngo 1.24\n...",
    "main.go": "...",
    "main_test.go": "..."
  }
}
Important sandbox constraints:
- The container has Go installed and pre-cached module modernc.org/sqlite v1.64.0 (pure Go SQLite, CGO_ENABLED=0 compatible).
- Always specify "require modernc.org/sqlite v1.64.0" in go.mod if using SQLite. Do NOT require CGO or gcc. Use modernc.org/sqlite (driver name "sqlite") or standard library only.
- Ensure every file compiles cleanly and all unit tests in go test -v ./... pass on the first run.`

	userPrompt := fmt.Sprintf("Project: %s\nBrief: %s\n", in.ProjectID, in.Brief)
	if repoOutline != "" {
		userPrompt += fmt.Sprintf("\nExisting repository outline from code-intel:\n%s\n", repoOutline)
	}
	if len(steers) > 0 {
		userPrompt += "\nHigh-priority live operator steering instructions (must be followed):\n"
		for i, s := range steers {
			userPrompt += fmt.Sprintf("%d. %s\n", i+1, s)
		}
	}
	if previousError != "" {
		userPrompt += fmt.Sprintf("\nThe previous attempt failed verification with this output. Fix all errors:\n%s\n", previousError)
	}

	comp, err := m.completeForWorkflow(ctx, in.Model, in.Role, sysPrompt, userPrompt)
	if err != nil {
		return nil, err
	}
	cleaned := extractJSONObject(comp.Text)
	var bundle generatedBundle
	if err := json.Unmarshal([]byte(cleaned), &bundle); err != nil {
		return nil, fmt.Errorf("parse generated file bundle JSON: %w", err)
	}
	if len(bundle.Files) == 0 {
		return nil, fmt.Errorf("model returned zero files in bundle")
	}
	bundle.InputTokens = comp.InputTokens
	bundle.CachedTokens = comp.CachedTokens
	bundle.OutputTokens = comp.OutputTokens
	bundle.TokensPerSec = comp.TokensPerSec
	bundle.TTFTMs = comp.TTFTMs
	return &bundle, nil
}

func (m *Manager) runSparkSpike(ctx context.Context, in SparkInput) (*brain.Task, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" && strings.TrimSpace(in.Idea) != "" && m.Router != nil && (m.LLM != nil || m.Engines != nil) {
		micro := m.Router.ResolveMicroTask(ctx)
		microCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		comp, err := m.completeForWorkflow(microCtx, micro.Model, string(router.RoleFast),
			"Generate a plain 2 to 5 word project title for this idea. Return only the title with no punctuation or quotes.",
			in.Idea,
		)
		cancel()
		if err == nil {
			cand := strings.TrimSpace(strings.Split(strings.Trim(comp.Text, "\"'` \n\r"), "\n")[0])
			if cand != "" && len(cand) <= 64 {
				title = cand
			}
		}
	}
	projID := in.ProjectID
	if projID == "" {
		projID = slugify(title)
	}
	if projID == "" {
		projID = "spark-" + strings.ToLower(brain.NewID()[:8])
	}
	if title == "" {
		title = projID
	}
	_ = m.Brain.Store.UpsertProject(ctx, &brain.Project{
		ID:    projID,
		Name:  title,
		Stage: brain.StageSpark,
	})

	sparkRunID := "spark-" + brain.NewID()
	dec := m.Router.ResolveRole(ctx, router.RoleFast, projID, "", "")
	st := m.beginVisibleStep(ctx, sparkRunID, projID, 1, "spark_spike", "spark", string(dec.Role), dec.Model, dec.Reason, "Drafting 4-bullet technical spark spike")

	spikeSummary := fmt.Sprintf("Spark captured: %s", in.Idea)
	if m.LLM != nil || m.Engines != nil {
		comp, err := m.completeForWorkflow(ctx, dec.Model, string(router.RoleFast),
			"Write a crisp 4-bullet technical spike (scope, existing OSS check, MVP architecture, verification sensor) in plain prose without em dashes or semicolons.",
			fmt.Sprintf("Project: %s\nIdea: %s", title, in.Idea),
		)
		if err == nil && strings.TrimSpace(comp.Text) != "" {
			spikeSummary = strings.TrimSpace(comp.Text)
			costUSD := router.EstimateCostUSD(dec.Model, comp.InputTokens, comp.CachedTokens, comp.OutputTokens)
			listUSD := router.EstimateListCostUSD(dec.Model, comp.InputTokens, comp.CachedTokens, comp.OutputTokens)
			_ = m.Brain.Store.RecordTankUsage(ctx, dec.Model, comp.InputTokens, comp.CachedTokens, comp.OutputTokens, costUSD)
			_ = m.Brain.Store.RecordScoreboardSample(ctx, brain.ScoreboardSample{
				Role:           string(router.RoleFast),
				Model:          dec.Model,
				Passed:         true,
				Steps:          1,
				TokPerSec:      comp.TokensPerSec,
				TTFTMs:         comp.TTFTMs,
				ActualSpendUSD: costUSD,
				ListValueUSD:   listUSD,
			})
			m.finishVisibleStep(ctx, st, true, "Spark spike drafted", nil, spikeSummary, "", comp.TokensPerSec)
		} else {
			errText := ""
			if err != nil {
				errText = err.Error()
			}
			m.finishVisibleStep(ctx, st, true, "Spark captured without LLM spike", nil, "", errText, 0)
		}
	} else {
		m.finishVisibleStep(ctx, st, true, "Spark captured", nil, "", "", 0)
	}

	task := &brain.Task{
		ProjectID: projID,
		Title:     "Spark: " + title,
		Brief:     in.Idea,
		Kind:      brain.TaskKindSpark,
		Status:    brain.TaskStatusWaitingHuman,
		Priority:  20,
		Card: &brain.InboxCard{
			Summary:     in.Idea,
			Body:        spikeSummary,
			Role:        string(dec.Role),
			Model:       dec.Model,
			RouteReason: dec.Reason,
			Options: []brain.CardOption{
				{Key: "build", Label: "Build MVP", Style: "primary"},
				{Key: "park", Label: "Park", Style: "secondary"},
				{Key: "kill", Label: "Kill", Style: "danger"},
			},
		},
	}
	if err := m.Brain.Store.CreateTask(ctx, task); err != nil {
		return nil, err
	}
	m.RefreshProjectResume(ctx, projID,
		fmt.Sprintf("Spark captured: %s", in.Idea),
		"",
		"Review the Spark card in Inbox and click Build MVP or Park.",
	)
	m.emit("INBOX_UPDATED", map[string]any{"task_id": task.ID, "project_id": projID, "kind": "spark"})
	return task, nil
}

func (m *Manager) checkProjectDecay(ctx context.Context) (int, error) {
	projects, err := m.Brain.Store.ListProjects(ctx)
	if err != nil {
		return 0, err
	}
	cutoff := time.Now().UTC().Add(-7 * 24 * time.Hour)
	created := 0
	for _, p := range projects {
		if p.Stage == brain.StageParked || p.Stage == brain.StageArchived || p.Stage == brain.StageMaintaining {
			continue
		}
		if p.LastTouchedAt.Before(cutoff) {
			t := &brain.Task{
				ProjectID: p.ID,
				Title:     fmt.Sprintf("7-Day Decay Guard: %s", p.Name),
				Brief:     fmt.Sprintf("Project %s has been idle since %s.", p.Name, p.LastTouchedAt.Format(time.DateOnly)),
				Kind:      brain.TaskKindMaintenance,
				Status:    brain.TaskStatusWaitingHuman,
				Priority:  30,
				Card: &brain.InboxCard{
					Summary: fmt.Sprintf("No activity for 7+ days on %s (%s).", p.Name, p.Stage),
					Options: []brain.CardOption{
						{Key: "resume", Label: "Resume", Style: "primary"},
						{Key: "park", Label: "Park with Wake Condition", Style: "secondary"},
						{Key: "archive", Label: "Archive", Style: "danger"},
					},
				},
			}
			if err := m.Brain.Store.CreateTask(ctx, t); err == nil {
				created++
			}
		}
	}
	return created, nil
}

func (m *Manager) emit(eventType string, payload map[string]any) {
	if m.Publish != nil {
		m.Publish(eventType, payload)
	}
}

func extractJSONObject(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	s = strings.TrimSpace(s)
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}

func mapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if b.Len() > 0 {
			last := b.String()[b.Len()-1]
			if last != '-' {
				b.WriteByte('-')
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 32 {
		out = strings.TrimRight(out[:32], "-")
	}
	return out
}
