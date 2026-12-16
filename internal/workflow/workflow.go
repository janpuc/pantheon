package workflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/gitship"
	"github.com/janpuc/pantheon/internal/harness"
	"github.com/janpuc/pantheon/internal/httpclient"
	"github.com/janpuc/pantheon/internal/notify"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/sandboxsec"
	"github.com/janpuc/pantheon/internal/telemetry"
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
	Brain              *brain.Engine
	Router             *router.Router
	LLM                *engine.APIAdapter
	Engines            *engine.Registry
	Runtime            runtime.WorkerRuntime
	RestateIngress     string
	RestateAdmin       string
	SelfEndpoint       string
	Namespace          string
	WorkerImage        string
	Publish            EventPublisher
	Notifier           notify.Notifier
	Shipper            *gitship.Shipper
	Forge              *forge.Manager
	XRay               *sandboxsec.XRayRecorder
	Metrics            *telemetry.Metrics
	GlobalImageVolumes []runtime.ToolchainVolume
	BuildKitHost       string
	UseLandlock        bool
	PublicURL          string
	Logger             *slog.Logger

	ingressClient *ingress.Client
	inflight      *inflightRegistry
}

type inflightRegistry struct {
	mu        sync.Mutex
	cancel    map[string]context.CancelFunc
	interrupt map[string]bool
}

// NewManager configures Restate durable workflows and ingress client.
func NewManager(m Manager) *Manager {
	if m.Logger == nil {
		m.Logger = slog.Default()
	}
	if m.RestateIngress != "" {
		m.ingressClient = ingress.NewClient(strings.TrimRight(m.RestateIngress, "/"))
	}
	if m.inflight == nil {
		m.inflight = &inflightRegistry{
			cancel:    make(map[string]context.CancelFunc),
			interrupt: make(map[string]bool),
		}
	}
	return &m
}

// RestateEnabled returns true when an external or bundled Restate runtime is configured.
func (m *Manager) RestateEnabled() bool { return m.ingressClient != nil }

func (m *Manager) driverName() string {
	if m.Runtime != nil {
		return m.Runtime.Driver()
	}
	return "inline"
}

// DriverName exposes the active worker runtime driver name.
func (m *Manager) DriverName() string { return m.driverName() }

func (m *Manager) notifyAsync(title, message string) {
	if m.Notifier != nil {
		_ = m.Notifier.Notify(context.Background(), title, message, m.PublicURL)
	}
}

func (m *Manager) execSh(ctx context.Context, h runtime.SandboxHandle, timeout time.Duration, script string) (runtime.ExecResult, error) {
	return m.Runtime.Exec(ctx, h, []string{"sh", "-c", script}, runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: timeout})
}

func tryRestate[T any](m *Manager, label string, remote func() (T, error), local func() (T, error)) (T, error) {
	if m.ingressClient != nil {
		if v, err := remote(); err == nil {
			return v, nil
		} else {
			m.Logger.Warn("restate "+label+" fallback", "err", err)
		}
	}
	return local()
}

func (m *Manager) resolveProjectRepo(ctx context.Context, projectID, repoURL, branch string) (string, string) {
	if repoURL != "" && branch != "" {
		return repoURL, branch
	}
	proj, err := m.Brain.Store.GetProject(ctx, projectID)
	if err != nil || proj == nil {
		return repoURL, branch
	}
	var mURL, mBranch string
	if len(proj.Manifest.Repos) > 0 {
		mURL, mBranch = proj.Manifest.Repos[0].URL, proj.Manifest.Repos[0].DefaultBranch
	}
	return firstNonEmpty(repoURL, proj.RepoURL, mURL), firstNonEmpty(branch, proj.DefaultBranch, mBranch)
}

func (m *Manager) resolveEngineForModel(ctx context.Context, role router.Role, projectID, model string) (string, string) {
	if m.Router != nil {
		dec := m.Router.ResolveRole(ctx, role, projectID, model, "")
		if dec.Tank != nil && strings.TrimSpace(dec.Tank.EngineAdapter) != "" {
			return dec.Tank.EngineAdapter, dec.Tank.ID
		}
	}
	if subAdapter, _, _ := engine.ResolveSubModel(model); subAdapter != "" {
		return subAdapter, ""
	}
	return "api", ""
}

func (m *Manager) recordModelTelemetry(ctx context.Context, role, model string, passed bool, steps, inTok, cachedTok, outTok int, tokSec float64, ttftMs int64) {
	if model == "" {
		return
	}
	costUSD := router.EstimateCostUSD(model, inTok, cachedTok, outTok)
	listUSD := router.EstimateListCostUSD(model, inTok, cachedTok, outTok)
	if inTok > 0 || outTok > 0 {
		_ = m.Brain.Store.RecordTankUsage(ctx, model, inTok, cachedTok, outTok, costUSD)
	}
	_ = m.Brain.Store.RecordScoreboardSample(ctx, brain.ScoreboardSample{
		Role: firstNonEmpty(role, string(router.RoleCode)), Model: model, Passed: passed, Steps: steps,
		TokPerSec: tokSec, TTFTMs: ttftMs, ActualSpendUSD: costUSD, ListValueUSD: listUSD,
	})
}

// BuildRestateServer creates the Restate HTTP/2 server with ProjectObject, RunWorkflow, HumanGateWorkflow, and MomentumScheduler bound.
func (m *Manager) BuildRestateServer() *restateserver.Restate {
	projectObj := restate.NewObject("ProjectObject").
		Handler("TransitionStage", restate.NewObjectHandler(func(ctx restate.ObjectContext, in StageInput) (*brain.Project, error) {
			pid := restate.Key(ctx)
			return restate.Run(ctx, func(rctx restate.RunContext) (*brain.Project, error) {
				if err := m.Brain.Store.UpdateProjectStage(rctx, pid, in.Stage, in.WakeCondition); err != nil {
					return nil, err
				}
				return m.Brain.Store.GetProject(rctx, pid)
			})
		})).
		Handler("CompileContext", restate.NewObjectHandler(func(ctx restate.ObjectContext, _ restate.Void) (*brain.CompiledContext, error) {
			pid := restate.Key(ctx)
			return restate.Run(ctx, func(rctx restate.RunContext) (*brain.CompiledContext, error) { return m.Brain.Reflect(rctx, pid) })
		})).
		Handler("Touch", restate.NewObjectHandler(func(ctx restate.ObjectContext, _ restate.Void) (restate.Void, error) {
			pid := restate.Key(ctx)
			_, err := restate.Run(ctx, func(rctx restate.RunContext) (restate.Void, error) {
				return restate.Void{}, m.Brain.Store.TouchProject(rctx, pid)
			})
			return restate.Void{}, err
		}))

	runWf := restate.NewWorkflow("RunWorkflow", restate.WithInactivityTimeout(5*time.Minute), restate.WithAbortTimeout(5*time.Minute)).
		Handler("Run", restate.NewWorkflowHandler(func(ctx restate.WorkflowContext, in RunInput) (*brain.RunVerdict, error) {
			if in.RunID == "" {
				in.RunID = restate.Key(ctx)
			}
			restate.Set(ctx, "status", RunStatus{RunID: in.RunID, ProjectID: in.ProjectID, Status: "running"})
			verdict, err := m.executeDurableRun(ctx, in)
			finalStatus, artID := "succeeded", ""
			if err != nil || (verdict != nil && !verdict.Success) {
				finalStatus = "failed"
			}
			if verdict != nil {
				artID = verdict.ArtifactID
			}
			restate.Set(ctx, "status", RunStatus{RunID: in.RunID, ProjectID: in.ProjectID, Status: finalStatus, ArtifactID: artID, Verdict: verdict})
			return verdict, err
		})).
		Handler("Status", restate.NewWorkflowSharedHandler(func(ctx restate.WorkflowSharedContext, _ restate.Void) (RunStatus, error) {
			return restate.Get[RunStatus](ctx, "status")
		}))

	gateWf := restate.NewWorkflow("HumanGateWorkflow").
		Handler("Run", restate.NewWorkflowHandler(func(ctx restate.WorkflowContext, in HumanGateInput) (HumanDecision, error) {
			gateID := restate.Key(ctx)
			in.TaskID = firstNonEmpty(in.TaskID, gateID)
			if _, err := restate.Run(ctx, func(rctx restate.RunContext) (restate.Void, error) {
				return restate.Void{}, m.Brain.Store.CreateTask(rctx, &brain.Task{
					ID: in.TaskID, ProjectID: in.ProjectID, Title: in.Title, Brief: in.Summary,
					Kind: brain.TaskKindHumanGate, Status: brain.TaskStatusWaitingHuman, Priority: 10, RestateAwakeableID: gateID,
					Card: &brain.InboxCard{Summary: in.Summary, Body: in.Body, Options: in.Options},
				})
			}); err != nil {
				return HumanDecision{}, err
			}
			m.emit("INBOX_UPDATED", map[string]any{"task_id": in.TaskID, "project_id": in.ProjectID})
			m.notifyAsync("Pantheon Gate: "+in.Title, in.Summary)
			decision, err := restate.Promise[HumanDecision](ctx, "decision").Result()
			if err != nil {
				return HumanDecision{}, err
			}
			_, _ = restate.Run(ctx, func(rctx restate.RunContext) (restate.Void, error) {
				if t, gerr := m.Brain.Store.GetTask(rctx, in.TaskID); gerr == nil {
					t.Status = brain.TaskStatusDone
					if t.Card != nil {
						t.Card.ChosenOption, t.Card.DecisionNotes = decision.Choice, decision.Notes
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

	momentum := restate.NewService("MomentumScheduler").
		Handler("ProcessSpark", restate.NewServiceHandler(func(ctx restate.Context, in SparkInput) (*brain.Task, error) {
			return restate.Run(ctx, func(rctx restate.RunContext) (*brain.Task, error) { return m.runSparkSpike(rctx, in) })
		})).
		Handler("DecayCheck", restate.NewServiceHandler(func(ctx restate.Context, _ restate.Void) (int, error) {
			return restate.Run(ctx, func(rctx restate.RunContext) (int, error) { return m.checkProjectDecay(rctx) })
		}))

	return restateserver.NewRestate().Bind(projectObj).Bind(runWf).Bind(gateWf).Bind(momentum)
}

// CancelInvocation requests cancellation of an active Restate invocation via the Admin API.
func (m *Manager) CancelInvocation(ctx context.Context, invocationID string) error {
	if m.RestateAdmin == "" || strings.TrimSpace(invocationID) == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, strings.TrimRight(m.RestateAdmin, "/")+"/invocations/"+invocationID+"?mode=cancel", nil)
	if err != nil {
		return err
	}
	resp, err := httpclient.New(8 * time.Second).Do(req)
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
	client := httpclient.New(8 * time.Second)
	endpoint := strings.TrimRight(m.RestateAdmin, "/") + "/deployments"
	payload, _ := json.Marshal(map[string]any{"uri": m.SelfEndpoint, "force": true})
	for attempt := 1; ctx.Err() == nil; attempt++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		if resp, err := client.Do(req); err == nil {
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
	in.RunID = firstNonEmpty(in.RunID, brain.NewID())
	if in.Budget.MaxSteps <= 0 {
		in.Budget = brain.DefaultRunBudget()
	}
	in.Role = firstNonEmpty(in.Role, string(router.RoleCode))
	dec := m.Router.ResolveRole(ctx, router.Role(in.Role), in.ProjectID, in.Model, "")
	in.Role, in.Model, in.RouteReason = string(dec.Role), dec.Model, firstNonEmpty(in.RouteReason, dec.Reason)
	runEngine, tankID := m.resolveEngineForModel(ctx, dec.Role, in.ProjectID, in.Model)
	if _, err := m.Brain.Store.GetProject(ctx, in.ProjectID); err != nil {
		_ = m.Brain.Store.UpsertProject(ctx, &brain.Project{ID: in.ProjectID, Name: in.ProjectID, Stage: brain.StageBuilding})
	} else {
		_ = m.Brain.Store.UpdateProjectStage(ctx, in.ProjectID, brain.StageBuilding, "")
	}

	run := &brain.Run{
		ID: in.RunID, TaskID: in.TaskID, ProjectID: in.ProjectID, Engine: runEngine, TankID: tankID,
		Role: in.Role, Model: in.Model, RouteReason: in.RouteReason, WorkerDriver: m.driverName(),
		Status: "queued", Budget: in.Budget, StartedAt: time.Now().UTC(),
	}
	if err := m.Brain.Store.UpsertRun(ctx, run); err != nil {
		return nil, err
	}
	if m.Forge != nil {
		_, _ = m.Forge.EnsureRepo(ctx, in.ProjectID)
	}
	changeTitle := forge.SanitizeChangeTitle(firstNonEmpty(in.Title, in.Brief), "Worker change for "+in.ProjectID)
	var parentIDs []string
	if m.Forge != nil {
		if head, err := m.Forge.HeadCommit(ctx, in.ProjectID); err == nil && head != "" {
			parentIDs = []string{head}
		}
	}
	_ = m.Brain.Store.UpsertForgeChange(ctx, &brain.ForgeChange{
		ID:        "chg-" + run.ID,
		SpaceID:   in.ProjectID,
		ChangeID:  strings.ToLower(run.ID[:min(12, len(run.ID))]),
		ParentIDs: parentIDs,
		RunID:     run.ID,
		Title:     changeTitle,
		Summary:   strings.TrimSpace(in.Brief),
		Status:    brain.ForgeStatusForging,
	})
	if m.ingressClient != nil {
		if resp, err := ingress.WorkflowSend[RunInput](m.ingressClient, "RunWorkflow", in.RunID, "Run").Send(ctx, in); err == nil {
			run.RestateInvocationID, run.Status = resp.Id(), "running"
			_ = m.Brain.Store.UpsertRun(ctx, run)
			m.emit("RUN_STARTED", map[string]any{"run_id": run.ID, "project_id": run.ProjectID, "restate_id": run.RestateInvocationID})
			return run, nil
		} else {
			m.Logger.Warn("restate RunWorkflow send failed, falling back to async execution", "err", err)
		}
	}
	run.Status = "running"
	_ = m.Brain.Store.UpsertRun(ctx, run)
	go func() { _, _ = m.executeRunSteps(context.Background(), in, nil) }()
	return run, nil
}

// TransitionProjectStage invokes ProjectObject.TransitionStage via Restate when enabled.
func (m *Manager) TransitionProjectStage(ctx context.Context, projectID string, stage brain.ProjectStage, wake string) (*brain.Project, error) {
	return tryRestate(m, "ProjectObject",
		func() (*brain.Project, error) {
			return ingress.Object[StageInput, *brain.Project](m.ingressClient, "ProjectObject", projectID, "TransitionStage").Request(ctx, StageInput{Stage: stage, WakeCondition: wake})
		},
		func() (*brain.Project, error) {
			if err := m.Brain.Store.UpdateProjectStage(ctx, projectID, stage, wake); err != nil {
				return nil, err
			}
			return m.Brain.Store.GetProject(ctx, projectID)
		},
	)
}

// CompileProjectContext invokes ProjectObject.CompileContext via Restate when enabled.
func (m *Manager) CompileProjectContext(ctx context.Context, projectID string) (*brain.CompiledContext, error) {
	cc, err := tryRestate(m, "CompileContext",
		func() (*brain.CompiledContext, error) {
			return ingress.Object[restate.Void, *brain.CompiledContext](m.ingressClient, "ProjectObject", projectID, "CompileContext").Request(ctx, restate.Void{})
		},
		func() (*brain.CompiledContext, error) { return m.Brain.Reflect(ctx, projectID) },
	)
	if err == nil && cc != nil {
		m.RefreshProjectResume(ctx, projectID, fmt.Sprintf("Updated project memory (%d tokens).", cc.TokenCount), "", "")
	}
	return cc, err
}

// SubmitSpark invokes MomentumScheduler.ProcessSpark via Restate when enabled.
func (m *Manager) SubmitSpark(ctx context.Context, in SparkInput) (*brain.Task, error) {
	return tryRestate(m, "ProcessSpark",
		func() (*brain.Task, error) {
			return ingress.Service[SparkInput, *brain.Task](m.ingressClient, "MomentumScheduler", "ProcessSpark").Request(ctx, in)
		},
		func() (*brain.Task, error) { return m.runSparkSpike(ctx, in) },
	)
}

// TriggerDecayCheck invokes MomentumScheduler.DecayCheck via Restate when enabled.
func (m *Manager) TriggerDecayCheck(ctx context.Context) (int, error) {
	return tryRestate(m, "DecayCheck",
		func() (int, error) {
			return ingress.Service[restate.Void, int](m.ingressClient, "MomentumScheduler", "DecayCheck").Request(ctx, restate.Void{})
		},
		func() (int, error) { return m.checkProjectDecay(ctx) },
	)
}

// ResolveHumanGate resolves a waiting decision card (via Restate Promise if bound, plus direct DB update).
func (m *Manager) ResolveHumanGate(ctx context.Context, taskID, choice, notes string) (*brain.Task, error) {
	task, err := m.Brain.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if m.ingressClient != nil && task.RestateAwakeableID != "" {
		_, _ = ingress.Workflow[HumanDecision, restate.Void](m.ingressClient, "HumanGateWorkflow", task.RestateAwakeableID, "Resolve").Request(ctx, HumanDecision{Choice: choice, Notes: notes})
	}
	task.Status = brain.TaskStatusDone
	if task.Card != nil {
		task.Card.ChosenOption, task.Card.DecisionNotes = choice, notes
	}
	if err := m.Brain.Store.UpdateTask(ctx, task); err != nil {
		return nil, err
	}
	payload, _ := json.Marshal(map[string]any{"task_id": task.ID, "choice": choice, "notes": notes})
	_ = m.Brain.Store.AppendEvent(ctx, &brain.Event{SessionID: "default", ProjectID: task.ProjectID, Kind: brain.EventCardDecision, Payload: payload})
	m.emit("INBOX_UPDATED", map[string]any{"task_id": task.ID, "choice": choice, "resolved": true})
	return task, nil
}

func (m *Manager) executeDurableRun(wctx restate.WorkflowContext, in RunInput) (*brain.RunVerdict, error) {
	return m.executeRunSteps(wctx, in, func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		return restate.Run(wctx, func(rctx restate.RunContext) ([]byte, error) { return fn(rctx) }, restate.WithName(name))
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

type sensorStepResult struct {
	OK        bool                  `json:"ok"`
	Verdicts  []brain.SensorVerdict `json:"verdicts"`
	DiffStat  string                `json:"diff_stat,omitempty"`
	DiffPatch string                `json:"diff_patch,omitempty"`
}

type runUsage struct {
	InputTokens, CachedTokens, OutputTokens int
	CostUSD, ListValueUSD, TokensPerSec     float64
	TTFTMs                                  int64
}

func (m *Manager) writeFilesToSandbox(ctx context.Context, h runtime.SandboxHandle, files map[string]string) error {
	for relPath, content := range files {
		clean := filepath.Clean(relPath)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			continue
		}
		fullPath := filepath.Join(h.WorkDir, clean)
		script := fmt.Sprintf("mkdir -p %q && printf '%%s' %q | base64 -d > %q", filepath.Dir(fullPath), base64.StdEncoding.EncodeToString([]byte(content)), fullPath)
		if res, err := m.execSh(ctx, h, 30*time.Second, script); err != nil {
			return fmt.Errorf("write %s failed (%w): stdout=%q stderr=%q", relPath, err, res.Stdout, res.Stderr)
		}
	}
	return nil
}

func runStepJSON[T any](runStep stepRunner, name string, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	b, err := runStep(name, func(sctx context.Context) ([]byte, error) {
		v, err := fn(sctx)
		if err != nil {
			return nil, err
		}
		return json.Marshal(v)
	})
	if err != nil || len(b) == 0 {
		return zero, err
	}
	var out T
	_ = json.Unmarshal(b, &out)
	return out, nil
}

func (m *Manager) loadInboxCardTask(ctx context.Context, taskID, verb string) (*brain.Task, error) {
	task, err := m.Brain.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task.Card == nil {
		return nil, fmt.Errorf("task %s has no inbox card to %s", taskID, verb)
	}
	return task, nil
}

func formatSensorStatus(v brain.SensorVerdict) string {
	if v.Passed {
		return "PASS"
	}
	return fmt.Sprintf("FAIL (exit %d)", v.ExitCode)
}

func newInboxTask(projectID, title, brief string, kind brain.TaskKind, priority int, card *brain.InboxCard) *brain.Task {
	return &brain.Task{ProjectID: projectID, Title: title, Brief: brief, Kind: kind, Status: brain.TaskStatusWaitingHuman, Priority: priority, Card: card}
}

func (m *Manager) executeRunSteps(ctx context.Context, in RunInput, step stepRunner) (*brain.RunVerdict, error) {
	ctx = telemetry.WithScope(ctx, in.RunID, in.ProjectID)
	ctx, runSpan := telemetry.StartSpan(ctx, "worker.run", map[string]any{
		"run_id":   in.RunID,
		"space_id": in.ProjectID,
		"role":     in.Role,
		"model":    in.Model,
		"driver":   m.driverName(),
	})
	if m.Metrics != nil {
		m.Metrics.WorkerRunsActive.Inc()
		defer m.Metrics.WorkerRunsActive.Dec()
	}
	runStart := time.Now()
	m.Logger.Info("worker_run_start",
		"trace_id", telemetry.TraceIDFromContext(ctx),
		"run_id", in.RunID,
		"space_id", in.ProjectID,
		"role", in.Role,
		"model", in.Model,
		"driver", m.driverName(),
	)
	runStep := func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		if step != nil {
			return step(name, fn)
		}
		return fn(ctx)
	}
	stepSeq := 0
	nextSeq := func() int { stepSeq++; return stepSeq }

	sandboxSeq := nextSeq()
	handle, err := runStepJSON(runStep, "create_sandbox", func(sctx context.Context) (runtime.SandboxHandle, error) {
		st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, sandboxSeq, "create_sandbox", "sandbox", in.Role, in.Model, in.RouteReason, "Provisioning isolated worker sandbox")
		if m.Runtime == nil {
			m.finishVisibleStep(sctx, st, false, "Worker runtime is not configured", nil, "", "worker runtime is not configured", 0)
			return runtime.SandboxHandle{}, fmt.Errorf("worker runtime is not configured")
		}
		var requestedTC []string
		if proj, perr := m.Brain.Store.GetProject(sctx, in.ProjectID); perr == nil && proj != nil {
			requestedTC = proj.Manifest.Toolchains
		}
		h, cerr := m.Runtime.Create(sctx, runtime.SandboxSpec{
			RunID:        in.RunID,
			ProjectID:    in.ProjectID,
			Namespace:    m.Namespace,
			Image:        m.WorkerImage,
			MaxWallSec:   int64(in.Budget.MaxWallSec),
			ImageVolumes: runtime.SelectToolchains(m.GlobalImageVolumes, requestedTC),
			BuildKitHost: m.BuildKitHost,
			UseLandlock:  m.UseLandlock,
		})
		if cerr != nil {
			m.finishVisibleStep(sctx, st, false, "Failed to provision sandbox", nil, "", cerr.Error(), 0)
			return runtime.SandboxHandle{}, cerr
		}
		if m.Metrics != nil {
			m.Metrics.ObserveSandboxClaim(h.Driver, time.Duration(h.ClaimMs)*time.Millisecond)
		}
		m.Logger.Info("worker_step_done",
			"trace_id", telemetry.TraceIDFromContext(sctx),
			"run_id", in.RunID,
			"space_id", in.ProjectID,
			"step", sandboxSeq,
			"phase", "sandbox",
			"model", in.Model,
			"claim_ms", h.ClaimMs,
			"duration_ms", time.Since(st.StartedAt).Milliseconds(),
		)
		detail := fmt.Sprintf("driver=%s claim_ms=%d landlock=%v", h.Driver, h.ClaimMs, h.LandlockActive)
		if m.XRay != nil {
			_ = m.XRay.RecordExec(sctx, "chg-"+in.RunID, in.RunID, h.Driver, firstNonEmpty(h.PodName, h.ID), detail)
		}
		m.finishVisibleStep(sctx, st, true, fmt.Sprintf("Sandbox ready (%s, %dms)", h.Driver, h.ClaimMs), nil, "", "", 0)
		return h, nil
	})
	if err != nil {
		verdict := &brain.RunVerdict{Success: false, Summary: "Failed to create worker sandbox", Error: err.Error()}
		_, _ = runStep("finalize_create_error", func(sctx context.Context) ([]byte, error) {
			m.finalizeRun(sctx, in, 1, "", "", nil, runUsage{}, verdict)
			return nil, nil
		})
		if m.Metrics != nil {
			m.Metrics.ObserveWorkerRun(m.driverName(), in.Model, "failed")
		}
		runSpan.End(err)
		return verdict, nil
	}

	var repoOutline string
	in.RepoURL, in.Branch = m.resolveProjectRepo(ctx, in.ProjectID, in.RepoURL, in.Branch)
	if in.RepoURL != "" {
		branch, cloneSeq := firstNonEmpty(in.Branch, "main"), nextSeq()
		outlineBytes, _ := runStep("clone_git_workspace", func(sctx context.Context) ([]byte, error) {
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, cloneSeq, "clone_git_workspace", "plan", in.Role, in.Model, in.RouteReason, fmt.Sprintf("Cloning %s (%s)", in.RepoURL, branch))
			if m.XRay != nil {
				_ = m.XRay.RecordNet(sctx, "chg-"+in.RunID, in.RunID, in.RepoURL, "git clone "+branch)
			}
			cloneCmd := []string{"sh", "-c", fmt.Sprintf("git -c safe.directory='*' clone --depth 1 --branch %q %q /workspace 2>&1 || git -c safe.directory='*' clone --depth 1 %q /workspace 2>&1", branch, in.RepoURL, in.RepoURL)}
			if res, cerr := m.Runtime.Exec(sctx, handle, cloneCmd, runtime.ExecOpts{WorkDir: "/tmp", Timeout: 90 * time.Second}); cerr != nil {
				m.finishVisibleStep(sctx, st, false, "Git clone failed", nil, res.Stdout, res.Stderr, 0)
				return nil, fmt.Errorf("git clone %s failed (%w): %s %s", in.RepoURL, cerr, res.Stdout, res.Stderr)
			}
			outRes, _ := m.execSh(sctx, handle, 30*time.Second, "code-intel outline /workspace 2>/dev/null | head -c 2400 || ls -la /workspace")
			wc := harness.ExtractWorkspaceContext(sctx, m.Runtime, handle)
			harness.SyncToBrain(sctx, m.Brain, in.ProjectID, wc)
			parts := []string{strings.TrimSpace(outRes.Stdout)}
			if wc.Rules != "" {
				parts = append(parts, "Repository instructions (AGENTS.md / CLAUDE.md auto-synced):\n"+wc.Rules)
			}
			if idx := wc.SkillIndex(); idx != "" {
				parts = append(parts, idx)
			}
			m.finishVisibleStep(sctx, st, true, "Cloned repo, synced workspace rules, and extracted outline", nil, outRes.Stdout, outRes.Stderr, 0)
			return []byte(strings.TrimSpace(strings.Join(parts, "\n\n"))), nil
		})
		repoOutline = string(outlineBytes)
	}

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
				if _, eerr := m.execSh(sctx, handle, 30*time.Second, fmt.Sprintf("printf '%%s' %q | base64 -d > %q", base64.StdEncoding.EncodeToString(data), dest)); eerr == nil {
					lines = append(lines, fmt.Sprintf("- %s (%s, %d bytes, %s)", dest, art.ContentType, art.SizeBytes, art.ID))
				}
			}
			return []byte(strings.Join(lines, "\n")), nil
		})
		if len(inputListBytes) > 0 {
			repoOutline = strings.TrimSpace(repoOutline + "\n\nMaterialized input files (write downloadable output files to /workspace/.pantheon/outputs/):\n" + string(inputListBytes))
		}
	}

	sensors, autoSensors := in.Sensors, len(in.Sensors) == 0
	maxIter := in.Budget.MaxSteps
	if maxIter <= 0 || maxIter > 4 {
		maxIter = 3
	}
	breaker := runtime.NewLoopBreaker(in.Budget.MaxStrikes)

	var (
		lastError, diffStat, diffPatch string
		lastBundle                     generatedBundle
		lastVerdict                    []brain.SensorVerdict
		allPassed, loopBroken          bool
		stepsUsed                      int
		totalIn, totalCached, totalOut int
		lastTokSec                     float64
		lastTTFTMs                     int64
		activeRole                     = firstNonEmpty(in.Role, string(router.RoleCode))
		activeModel, activeReason      = in.Model, in.RouteReason
		steerHistory                   []string
	)

	steerInterrupts := 0
	for iter := 1; iter <= maxIter; iter++ {
		stepsUsed = iter
		// Only allocate a step sequence number when pending steers actually exist (fixes 1 -> 3 skipped numbering).
		if newMsgs, _ := runStepJSON(runStep, fmt.Sprintf("consume_steers_%d", iter), func(sctx context.Context) ([]string, error) {
			pending, err := m.Brain.Store.ConsumePendingRunSteers(sctx, in.RunID, fmt.Sprintf("generate_code_%d", iter))
			if err != nil || len(pending) == 0 {
				return nil, nil
			}
			steerSeq := nextSeq()
			msgs := make([]string, len(pending))
			for i, p := range pending {
				msgs[i] = p.Message
			}
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, steerSeq, fmt.Sprintf("apply_steer_%d", iter), "steering", activeRole, activeModel, activeReason, fmt.Sprintf("Applying %d operator steering note(s)", len(msgs)))
			m.finishVisibleStep(sctx, st, true, "Applied operator steering: "+strings.Join(msgs, " | "), nil, strings.Join(msgs, "\n"), "", 0)
			return msgs, nil
		}); len(newMsgs) > 0 {
			steerHistory = append(steerHistory, newMsgs...)
		}

		// Strike-2 retry routing governed by declarative roles.escalateToFrontier (gate | never | auto).
		if iter >= 2 && lastError != "" && activeRole != string(router.RoleDeep) && m.Router != nil {
			escMode := m.Router.RolesConfig().EffectiveFrontierEscalation()
			if rot, _ := runStepJSON(runStep, fmt.Sprintf("rotate_workhorse_%d", iter), func(sctx context.Context) (map[string]string, error) {
				if escMode == "auto" {
					dec := m.Router.ResolveRole(sctx, router.RoleDeep, in.ProjectID, "", "")
					if dec.Model != "" && dec.Model != activeModel {
						return map[string]string{
							"role":   string(router.RoleDeep),
							"model":  dec.Model,
							"reason": "strike-2 frontier escalation (auto)",
						}, nil
					}
				}
				var candidates []string
				if pols, err := m.Router.EffectivePolicies(sctx, in.ProjectID); err == nil {
					for _, p := range pols {
						if p.Role == router.RoleCode {
							if p.PrimaryModel != "" && !m.Router.IsFrontier(p.PrimaryModel) {
								candidates = append(candidates, p.PrimaryModel)
							}
							for _, fb := range p.Fallbacks {
								if !m.Router.IsFrontier(fb) {
									candidates = append(candidates, fb)
								}
							}
							break
						}
					}
				}
				nextModel := router.NextCrossFamilyFallback(activeModel, candidates)
				if nextModel == "" {
					dec := m.Router.ResolveRole(sctx, router.RoleCode, in.ProjectID, "", activeModel)
					if dec.Model != "" && dec.Model != activeModel && !m.Router.IsFrontier(dec.Model) {
						nextModel = dec.Model
					}
				}
				if nextModel == "" {
					return nil, nil
				}
				return map[string]string{
					"role":   string(router.RoleCode),
					"model":  nextModel,
					"reason": "strike-2 cross-family workhorse retry",
				}, nil
			}); rot["model"] != "" {
				activeRole, activeModel, activeReason = rot["role"], rot["model"], rot["reason"]
			}
		}

		codeSeq := nextSeq()
		bundle, berr := runStepJSON(runStep, fmt.Sprintf("generate_code_%d", iter), func(sctx context.Context) (generatedBundle, error) {
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, codeSeq, fmt.Sprintf("generate_code_%d", iter), "code", activeRole, activeModel, activeReason, fmt.Sprintf("Generating code (attempt %d)", iter))
			genCtx, genCancel := context.WithCancel(sctx)
			m.registerInflightRun(in.RunID, genCancel)
			defer func() {
				m.clearInflightRun(in.RunID)
				genCancel()
			}()
			tracker := newLiveGenTracker(m, st)
			runCopy := in
			runCopy.Role, runCopy.Model, runCopy.RouteReason = activeRole, activeModel, activeReason
			b, err := m.generateProjectFilesStream(genCtx, runCopy, repoOutline, lastError, steerHistory, func(ev engine.StreamEvent) {
				tracker.onEvent(sctx, ev)
			})
			if err != nil {
				msg := "Code generation failed"
				if m.consumeSteerInterrupt(in.RunID) {
					msg = "Interrupted for immediate operator steer"
					m.finishVisibleStep(sctx, st, true, msg, st.FilesTouched, "", "", 0)
					return generatedBundle{}, errSteerInterrupted
				}
				m.finishVisibleStep(sctx, st, false, msg, st.FilesTouched, "", err.Error(), 0)
				return generatedBundle{}, err
			}
			b.Role, b.Model, b.RouteReason = activeRole, activeModel, activeReason
			st.OutputTokens = b.OutputTokens
			m.finishVisibleStep(sctx, st, true, b.Summary, mapKeys(b.Files), "", "", b.TokensPerSec)
			m.Logger.Info("worker_step_done",
				"trace_id", telemetry.TraceIDFromContext(sctx),
				"run_id", in.RunID,
				"space_id", in.ProjectID,
				"step", codeSeq,
				"phase", "code",
				"model", activeModel,
				"duration_ms", time.Since(st.StartedAt).Milliseconds(),
				"out_tok", b.OutputTokens,
			)
			return *b, nil
		})
		if berr != nil {
			if strings.Contains(berr.Error(), errSteerInterrupted.Error()) && steerInterrupts < 2 {
				steerInterrupts++
				iter--
				continue
			}
			ee := engine.ClassifyError(berr, 0)
			lastError = ee.Summary
			if tripped, _ := breaker.Record(lastError, ""); tripped || (!ee.Retryable && (ee.Code == engine.ErrCodeAuthExpired || ee.Code == engine.ErrCodeInvalidRequest || ee.Code == engine.ErrCodeCancelled)) {
				loopBroken = true
				break
			}
			continue
		}
		lastBundle = bundle
		totalIn, totalCached, totalOut = totalIn+lastBundle.InputTokens, totalCached+lastBundle.CachedTokens, totalOut+lastBundle.OutputTokens
		if lastBundle.TokensPerSec > 0 {
			lastTokSec = lastBundle.TokensPerSec
		}
		if lastBundle.TTFTMs > 0 {
			lastTTFTMs = lastBundle.TTFTMs
		}
		if len(lastBundle.Sensors) > 0 && len(in.Sensors) == 0 {
			sensors, autoSensors = lastBundle.Sensors, false
		}

		verifySeq := nextSeq()
		sr, serr := runStepJSON(runStep, fmt.Sprintf("write_and_verify_%d", iter), func(sctx context.Context) (sensorStepResult, error) {
			files, activeSensors := mapKeys(lastBundle.Files), sensors
			if autoSensors || len(activeSensors) == 0 {
				activeSensors = runtime.DetectWorkspaceAutoSensors(sctx, m.Runtime, handle, lastBundle.Files)
			}
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, verifySeq, fmt.Sprintf("write_and_verify_%d", iter), "verify", activeRole, activeModel, activeReason, fmt.Sprintf("Writing %d files and running %d sensor(s)", len(files), len(activeSensors)))
			if err := m.writeFilesToSandbox(sctx, handle, lastBundle.Files); err != nil {
				if recreated, cerr := m.Runtime.Create(sctx, runtime.SandboxSpec{
					RunID: fmt.Sprintf("%s-r%d", in.RunID, iter), ProjectID: in.ProjectID, Namespace: m.Namespace, Image: m.WorkerImage, MaxWallSec: int64(in.Budget.MaxWallSec),
				}); cerr == nil {
					handle = recreated
					err = m.writeFilesToSandbox(sctx, handle, lastBundle.Files)
				}
				if err != nil {
					m.finishVisibleStep(sctx, st, false, "Failed writing files into sandbox", files, "", err.Error(), 0)
					return sensorStepResult{}, err
				}
			}
			if _, hasGoMod := lastBundle.Files["go.mod"]; hasGoMod {
				m.progressVisibleStep(sctx, st, "Running go mod tidy", files, "", "")
				sw := &stepStreamWriter{mgr: m, ctx: sctx, step: st}
				if serr := m.Runtime.StreamExec(sctx, handle, []string{"sh", "-c", "cd " + handle.WorkDir + " && go mod tidy 2>&1"}, sw); serr != nil {
					_, _ = m.Runtime.Exec(sctx, handle, []string{"go", "mod", "tidy"}, runtime.ExecOpts{WorkDir: handle.WorkDir, Timeout: 60 * time.Second})
				}
			}
			var verdicts []brain.SensorVerdict
			ok := true
			var liveOut strings.Builder
			for idx, sensor := range activeSensors {
				m.progressVisibleStep(sctx, st, fmt.Sprintf("Running sensor %d/%d: %s", idx+1, len(activeSensors), sensor.Name), files, liveOut.String(), "")
				sv, sok := runtime.RunSensors(sctx, m.Runtime, handle, []brain.SensorSpec{sensor})
				verdicts = append(verdicts, sv...)
				if !sok {
					ok = false
				}
				for _, v := range sv {
					fmt.Fprintf(&liveOut, "[%s] %s (%dms)\n%s\n", formatSensorStatus(v), v.Name, v.DurationMs, strings.TrimSpace(v.Output))
				}
				m.progressVisibleStep(sctx, st, fmt.Sprintf("Finished sensor %d/%d: %s", idx+1, len(activeSensors), sensor.Name), files, liveOut.String(), "")
			}
			if m.XRay != nil {
				for _, f := range files {
					_ = m.XRay.RecordFile(sctx, "chg-"+in.RunID, in.RunID, f, "write")
				}
				for _, v := range verdicts {
					if v.ExitCode == 126 {
						_ = m.XRay.RecordBlocked(sctx, "chg-"+in.RunID, in.RunID, "worker", v.Name, v.Name, v.Output)
					} else {
						_ = m.XRay.RecordExec(sctx, "chg-"+in.RunID, in.RunID, v.Name, handle.WorkDir, fmt.Sprintf("exit=%d %dms", v.ExitCode, v.DurationMs))
					}
				}
			}
			var dStat, dPatch string
			if in.RepoURL != "" {
				_, _ = m.execSh(sctx, handle, 15*time.Second, "git -c safe.directory='*' add -N . 2>/dev/null || true")
				stRes, _ := m.execSh(sctx, handle, 15*time.Second, "git -c safe.directory='*' diff --stat; git -c safe.directory='*' status -s")
				ptRes, _ := m.execSh(sctx, handle, 15*time.Second, "git -c safe.directory='*' diff | head -c 32768")
				dStat, dPatch = strings.TrimSpace(stRes.Stdout), ptRes.Stdout
			}
			var outParts []string
			for _, v := range verdicts {
				outParts = append(outParts, fmt.Sprintf("[%s] %s (%dms)\n%s", formatSensorStatus(v), v.Name, v.DurationMs, strings.TrimSpace(v.Output)))
			}
			tail := strings.Join(outParts, "\n")
			if ok {
				m.finishVisibleStep(sctx, st, true, fmt.Sprintf("All %d verification sensor(s) passed", len(verdicts)), files, tail, "", 0)
			} else {
				m.finishVisibleStep(sctx, st, false, "Verification sensor(s) failed", files, "", tail, 0)
			}
			return sensorStepResult{OK: ok, Verdicts: verdicts, DiffStat: dStat, DiffPatch: dPatch}, nil
		})
		if serr != nil {
			lastError = serr.Error()
			if tripped, _ := breaker.Record(lastError, ""); tripped {
				loopBroken = true
				break
			}
			continue
		}
		lastVerdict, diffStat, diffPatch = sr.Verdicts, sr.DiffStat, sr.DiffPatch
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

	finSeq := nextSeq()
	finalVerdict, _ := runStepJSON(runStep, "finalize_and_emit_card", func(sctx context.Context) (brain.RunVerdict, error) {
		st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, finSeq, "finalize_and_emit_card", "finalize", activeRole, activeModel, activeReason, "Collecting artifacts and emitting Inbox card")
		outputArtifacts := m.collectSandboxOutputs(sctx, handle, in.ProjectID, in.RunID)
		var artID string
		if len(lastBundle.Files) > 0 {
			bundleDump, _ := json.MarshalIndent(map[string]any{
				"run_id": in.RunID, "project_id": in.ProjectID, "repo_url": in.RepoURL, "branch": in.Branch,
				"summary": lastBundle.Summary, "diff_stat": diffStat, "diff_patch": diffPatch, "files": lastBundle.Files, "sensors": lastVerdict,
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
		verdict := brain.RunVerdict{
			Success: allPassed, Summary: summary, ArtifactID: artID, OutputArtifacts: outputArtifacts,
			FilesCreated: mapKeys(lastBundle.Files), Sensors: lastVerdict, LoopBroken: loopBroken, Error: lastError,
		}
		inFinal := in
		inFinal.Role, inFinal.Model, inFinal.RouteReason = activeRole, activeModel, activeReason
		u := runUsage{
			InputTokens: totalIn, CachedTokens: totalCached, OutputTokens: totalOut,
			CostUSD:      router.EstimateCostUSD(activeModel, totalIn, totalCached, totalOut),
			ListValueUSD: router.EstimateListCostUSD(activeModel, totalIn, totalCached, totalOut),
			TokensPerSec: lastTokSec, TTFTMs: lastTTFTMs,
		}
		if cardID := m.finalizeRun(sctx, inFinal, stepsUsed, diffStat, diffPatch, lastBundle.Files, u, &verdict); in.RequestAudit && cardID != "" {
			_, _, _ = m.AuditInboxCard(sctx, cardID)
		}
		m.finishVisibleStep(sctx, st, allPassed, summary, verdict.FilesCreated, "", lastError, lastTokSec)
		return verdict, nil
	})
	_, _ = runStep("destroy_sandbox", func(sctx context.Context) ([]byte, error) { return nil, m.Runtime.Destroy(sctx, handle) })
	finalStatus := "failed"
	if finalVerdict.Success {
		finalStatus = "succeeded"
	}
	if m.Metrics != nil {
		m.Metrics.ObserveWorkerRun(m.driverName(), activeModel, finalStatus)
	}
	m.Logger.Info("worker_run_done",
		"trace_id", telemetry.TraceIDFromContext(ctx),
		"run_id", in.RunID,
		"space_id", in.ProjectID,
		"model", activeModel,
		"status", finalStatus,
		"steps", stepsUsed,
		"duration_ms", time.Since(runStart).Milliseconds(),
	)
	runSpan.SetAttr("status", finalStatus)
	runSpan.End(nil)
	return &finalVerdict, nil
}

func (m *Manager) collectSandboxOutputs(ctx context.Context, handle runtime.SandboxHandle, projectID, runID string) []brain.Artifact {
	outDir := filepath.Join(handle.WorkDir, ".pantheon", "outputs")
	listRes, lerr := m.execSh(ctx, handle, 15*time.Second, fmt.Sprintf("test -d %q && find %q -maxdepth 2 -type f | sort || true", outDir, outDir))
	if lerr != nil {
		return nil
	}
	var out []brain.Artifact
	for fpath := range strings.SplitSeq(strings.TrimSpace(listRes.Stdout), "\n") {
		if fpath = strings.TrimSpace(fpath); fpath == "" {
			continue
		}
		b64Res, rerr := m.execSh(ctx, handle, 20*time.Second, fmt.Sprintf("base64 %q | tr -d '\\n'", fpath))
		rawData, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(b64Res.Stdout))
		if rerr != nil || derr != nil || len(rawData) == 0 {
			continue
		}
		fname := filepath.Base(fpath)
		ctype := firstNonEmpty(mime.TypeByExtension(filepath.Ext(fname)), http.DetectContentType(rawData))
		if art, aerr := m.Brain.Store.SaveFileArtifact(ctx, projectID, runID, fname, ctype, rawData); aerr == nil {
			out = append(out, *art)
		}
	}
	return out
}

func (m *Manager) finalizeRun(ctx context.Context, in RunInput, steps int, diffStat, diffPatch string, bundleFiles map[string]string, u runUsage, verdict *brain.RunVerdict) string {
	now, status := time.Now().UTC(), "failed"
	if verdict.Success {
		status = "succeeded"
	}
	if run, err := m.Brain.Store.GetRun(ctx, in.RunID); err == nil {
		run.Role, run.Model, run.RouteReason, run.Status, run.Steps = in.Role, in.Model, in.RouteReason, status, steps
		run.InputTokens, run.CachedTokens, run.OutputTokens, run.CostUSD = u.InputTokens, u.CachedTokens, u.OutputTokens, u.CostUSD
		run.Verdict, run.FinishedAt = verdict, &now
		_ = m.Brain.Store.UpsertRun(ctx, run)
	}
	m.recordModelTelemetry(ctx, in.Role, in.Model, verdict.Success, steps, u.InputTokens, u.CachedTokens, u.OutputTokens, u.TokensPerSec, u.TTFTMs)

	title := in.Title
	options := []brain.CardOption{{Key: "retry", Label: "Retry Run", Style: "primary"}, {Key: "park", Label: "Park", Style: "secondary"}}
	if verdict.Success {
		title = firstNonEmpty(title, "Verified build ready: "+in.ProjectID)
		options = []brain.CardOption{{Key: "approve", Label: "Approve & Ship", Style: "primary"}, {Key: "iterate", Label: "Request Changes", Style: "secondary"}, {Key: "park", Label: "Park Project", Style: "secondary"}}
	} else {
		title = firstNonEmpty(title, "Build blocked: "+in.ProjectID)
	}
	diffSummary := diffStat
	if diffSummary == "" && len(verdict.FilesCreated) > 0 {
		if len(verdict.FilesCreated) == 1 {
			diffSummary = "1 file updated"
		} else {
			diffSummary = fmt.Sprintf("%d files updated", len(verdict.FilesCreated))
		}
	}
	cardTask := newInboxTask(in.ProjectID, title, verdict.Summary, brain.TaskKindHumanGate, 15, &brain.InboxCard{
		Summary: verdict.Summary, FilesCreated: verdict.FilesCreated, RunID: in.RunID,
		ArtifactID: verdict.ArtifactID, Artifacts: verdict.OutputArtifacts, DiffSummary: diffSummary,
		Role: in.Role, Model: in.Model, RouteReason: in.RouteReason, Sensors: verdict.Sensors, Options: options,
	})
	_ = m.Brain.Store.CreateTask(ctx, cardTask)
	if verdict.Success {
		_ = m.Brain.Store.UpdateProjectStage(ctx, in.ProjectID, brain.StageShipping, "")
		m.retainVerifiedClaim(ctx, in.ProjectID, verdict)
		m.RefreshProjectResume(ctx, in.ProjectID, fmt.Sprintf("Build verified (%d/%d checks passed) via %s.", len(verdict.Sensors), len(verdict.Sensors), in.Model), verdict.ArtifactID, "Approve & Ship the open Inbox card or run an optional cross-family Audit.")
	} else {
		m.RefreshProjectResume(ctx, in.ProjectID, fmt.Sprintf("Latest build failed after %d step(s): %s", steps, verdict.Summary), verdict.ArtifactID, "Inspect the Step Rail logs and retry or steer the next build.")
	}
	m.finalizeForgeChange(ctx, in, diffPatch, bundleFiles, verdict)
	m.emit("RUN_FINISHED", map[string]any{"run_id": in.RunID, "project_id": in.ProjectID, "role": in.Role, "model": in.Model, "route_reason": in.RouteReason, "success": verdict.Success, "artifact_id": verdict.ArtifactID, "card_id": cardTask.ID})
	m.emit("INBOX_UPDATED", map[string]any{"task_id": cardTask.ID, "project_id": in.ProjectID})
	m.notifyAsync(title, verdict.Summary)
	return cardTask.ID
}

func (m *Manager) finalizeForgeChange(ctx context.Context, in RunInput, diffPatch string, bundleFiles map[string]string, verdict *brain.RunVerdict) {
	if m.Brain == nil || m.Brain.Store == nil {
		return
	}
	ch, err := m.Brain.Store.GetForgeChangeByRun(ctx, in.RunID)
	if err != nil || ch == nil {
		ch = &brain.ForgeChange{
			ID:       "chg-" + in.RunID,
			SpaceID:  in.ProjectID,
			ChangeID: strings.ToLower(in.RunID[:min(12, len(in.RunID))]),
			RunID:    in.RunID,
			Title:    forge.SanitizeChangeTitle(firstNonEmpty(in.Title, in.Brief), "Worker change for "+in.ProjectID),
		}
	} else {
		ch.Title = forge.SanitizeChangeTitle(ch.Title, "Worker change for "+in.ProjectID)
	}
	ch.Summary = verdict.Summary
	if verdict.Success {
		ch.Status = brain.ForgeStatusReady
	} else {
		ch.Status = brain.ForgeStatusGate
		escMode := "gate"
		deepModel := ""
		if m.Router != nil {
			rc := m.Router.RolesConfig()
			escMode = rc.EffectiveFrontierEscalation()
			deepModel = rc.Deep.Primary
		}
		if in.Role != string(router.RoleDeep) && escMode == "gate" && !strings.Contains(strings.ToLower(ch.Summary), "frontier") {
			gateNote := "Workhorse attempts failed. Approve escalation to Frontier tier?"
			if deepModel != "" {
				gateNote = fmt.Sprintf("Workhorse attempts failed. Approve escalation to Frontier tier (%s)?", deepModel)
			}
			if strings.TrimSpace(ch.Summary) == "" {
				ch.Summary = gateNote
			} else {
				ch.Summary = gateNote + " (" + strings.TrimSpace(ch.Summary) + ")"
			}
		}
	}
	if len(bundleFiles) > 0 {
		ch.Files = maps.Clone(bundleFiles)
		var before map[string]string
		if m.Forge != nil {
			if headFiles, ferr := m.Forge.ReadHeadFiles(ctx, in.ProjectID); ferr == nil {
				before = make(map[string]string, len(bundleFiles))
				for k := range bundleFiles {
					if orig, ok := headFiles[k]; ok {
						before[k] = orig
					}
				}
			}
		}
		sd := forge.ComputeStructuralDiff(ctx, before, bundleFiles)
		ch.BehaviorChanged = sd.BehaviorChanged
		ch.DiffAST = sd.DiffAST
		ch.DiffText = firstNonEmpty(sd.DiffText, diffPatch)
		ch.Additions = sd.Additions
		ch.Deletions = sd.Deletions
		for k := range bundleFiles {
			low := strings.ToLower(k)
			if strings.HasSuffix(low, ".html") || strings.HasSuffix(low, ".htm") {
				ch.PreviewURL = "/preview/" + ch.ID + "/"
				break
			}
		}
	} else if strings.TrimSpace(diffPatch) != "" {
		ch.DiffText = diffPatch
	}
	for _, art := range verdict.OutputArtifacts {
		if strings.HasPrefix(strings.ToLower(art.ContentType), "image/") || strings.HasPrefix(strings.ToLower(art.MimeType), "image/") {
			ch.ScreenshotArtifactID = art.ID
			break
		}
	}
	_ = m.Brain.Store.UpsertForgeChange(ctx, ch)
}

func (m *Manager) retainVerifiedClaim(ctx context.Context, projectID string, verdict *brain.RunVerdict) {
	projLabel := projectID
	if p, err := m.Brain.Store.GetProject(ctx, projectID); err == nil && p != nil {
		projLabel = firstNonEmpty(p.Name, projLabel)
	}
	var checkNames []string
	for _, s := range verdict.Sensors {
		if s.Name != "" {
			checkNames = append(checkNames, s.Name)
		}
	}
	checkDesc := firstNonEmpty(strings.Join(checkNames, ", "), "all checks")
	fileDesc := ""
	if n := len(verdict.FilesCreated); n > 0 {
		fileDesc = fmt.Sprintf(" (%d files: %s)", n, strings.Join(verdict.FilesCreated[:min(n, 5)], ", "))
	}
	summaryClean := strings.TrimRight(strings.TrimSpace(verdict.Summary), ".")
	stmt := fmt.Sprintf("%s verified via %s%s.", projLabel, checkDesc, fileDesc)
	if summaryClean != "" && !strings.HasPrefix(summaryClean, "Verified worker build for ") {
		if len(summaryClean) > 180 {
			summaryClean = strings.TrimSpace(summaryClean[:180])
		}
		stmt = fmt.Sprintf("%s: %s (verified via %s%s).", projLabel, summaryClean, checkDesc, fileDesc)
	}
	scope := "project:" + projectID
	if existing, err := m.Brain.Store.ListClaims(ctx, scope, true); err == nil {
		for _, ex := range existing {
			if ex.Layer != brain.LayerExperience || strings.EqualFold(strings.TrimSpace(ex.Statement), stmt) {
				continue
			}
			low := strings.ToLower(ex.Statement)
			if strings.Contains(low, "verification sensors") || strings.Contains(low, " passed ") || strings.Contains(low, "verified via ") {
				_ = m.Brain.Store.UpdateClaimStatus(ctx, ex.ID, brain.ClaimSuperseded)
			}
		}
	}
	_ = m.Brain.Retain(ctx, &brain.Claim{Scope: scope, Layer: brain.LayerExperience, Statement: stmt, Confidence: 0.95})
}

var errSteerInterrupted = fmt.Errorf("steer_interrupted")

func (m *Manager) generateProjectFiles(ctx context.Context, in RunInput, repoOutline, previousError string, steers []string) (*generatedBundle, error) {
	return m.generateProjectFilesStream(ctx, in, repoOutline, previousError, steers, nil)
}

func (m *Manager) generateProjectFilesStream(ctx context.Context, in RunInput, repoOutline, previousError string, steers []string, onEvent func(engine.StreamEvent)) (*generatedBundle, error) {
	const sysPrompt = `You are a senior Go software engineer inside an isolated build sandbox.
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
- The worker container also bundles jj (Jujutsu), ast-grep (sg), and difftastic (difft). Prefer anonymous jj revisions and structural AST edits over fragile text patches.
- Always specify "require modernc.org/sqlite v1.64.0" in go.mod if using SQLite. Do NOT require CGO or gcc. Use modernc.org/sqlite (driver name "sqlite") or standard library only.
- Ensure every file compiles cleanly and all unit tests in go test -v ./... pass on the first run.`

	var up strings.Builder
	fmt.Fprintf(&up, "Project: %s\nBrief: %s\n", in.ProjectID, in.Brief)
	if symCtx := forge.BuildSymbolContext(ctx, m.Brain.Store, in.ProjectID, in.Brief, 12); symCtx != "" {
		fmt.Fprintf(&up, "\nIndexed Space symbols (SCIP/AST):\n%s\n", symCtx)
	}
	if repoOutline != "" {
		fmt.Fprintf(&up, "\nExisting repository outline from code-intel:\n%s\n", repoOutline)
	}
	if len(steers) > 0 {
		up.WriteString("\nHigh-priority live operator steering instructions (must be followed):\n")
		for i, s := range steers {
			fmt.Fprintf(&up, "%d. %s\n", i+1, s)
		}
	}
	if previousError != "" {
		fmt.Fprintf(&up, "\nThe previous attempt failed verification with this output. Fix all errors:\n%s\n", previousError)
	}
	comp, err := m.completeForWorkflowStream(ctx, in.Model, in.Role, sysPrompt, up.String(), onEvent)
	if err != nil {
		return nil, err
	}
	var bundle generatedBundle
	if err := json.Unmarshal([]byte(extractJSONObject(comp.Text)), &bundle); err != nil {
		return nil, fmt.Errorf("parse generated file bundle JSON: %w", err)
	}
	if len(bundle.Files) == 0 {
		return nil, fmt.Errorf("model returned zero files in bundle")
	}
	bundle.InputTokens, bundle.CachedTokens, bundle.OutputTokens, bundle.TokensPerSec, bundle.TTFTMs = comp.InputTokens, comp.CachedTokens, comp.OutputTokens, comp.TokensPerSec, comp.TTFTMs
	return &bundle, nil
}

func (m *Manager) runSparkSpike(ctx context.Context, in SparkInput) (*brain.Task, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" && strings.TrimSpace(in.Idea) != "" && m.Router != nil && (m.LLM != nil || m.Engines != nil) {
		micro := m.Router.ResolveMicroTask(ctx)
		mctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		comp, err := m.completeForWorkflow(mctx, micro.Model, string(router.RoleFast),
			"Generate a plain 2 to 5 word project title for this idea. Return only the title with no punctuation or quotes.", in.Idea)
		cancel()
		if err == nil {
			if cand := strings.TrimSpace(strings.Split(strings.Trim(comp.Text, "\"'` \n\r"), "\n")[0]); cand != "" && len(cand) <= 64 {
				title = cand
			}
		}
	}
	projID := firstNonEmpty(in.ProjectID, slugify(title), "spark-"+strings.ToLower(brain.NewID()[:8]))
	title = firstNonEmpty(title, projID)
	_ = m.Brain.Store.UpsertProject(ctx, &brain.Project{ID: projID, Name: title, Stage: brain.StageSpark})

	dec := m.Router.ResolveRole(ctx, router.RoleFast, projID, "", "")
	st := m.beginVisibleStep(ctx, "spark-"+brain.NewID(), projID, 1, "spark_spike", "spark", string(dec.Role), dec.Model, dec.Reason, "Drafting 4-bullet technical spark spike")
	spikeSummary := "Spark captured: " + in.Idea
	if m.LLM != nil || m.Engines != nil {
		comp, err := m.completeForWorkflow(ctx, dec.Model, string(router.RoleFast),
			"Write a crisp 4-bullet technical spike (scope, existing OSS check, MVP architecture, verification sensor) in plain prose without em dashes or semicolons.",
			fmt.Sprintf("Project: %s\nIdea: %s", title, in.Idea))
		if err == nil && strings.TrimSpace(comp.Text) != "" {
			spikeSummary = strings.TrimSpace(comp.Text)
			m.recordModelTelemetry(ctx, string(router.RoleFast), dec.Model, true, 1, comp.InputTokens, comp.CachedTokens, comp.OutputTokens, comp.TokensPerSec, comp.TTFTMs)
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

	task := newInboxTask(projID, "Spark: "+title, in.Idea, brain.TaskKindSpark, 20, &brain.InboxCard{
		Summary: in.Idea, Body: spikeSummary, Role: string(dec.Role), Model: dec.Model, RouteReason: dec.Reason,
		Options: []brain.CardOption{{Key: "build", Label: "Build MVP", Style: "primary"}, {Key: "park", Label: "Park", Style: "secondary"}, {Key: "kill", Label: "Kill", Style: "danger"}},
	})
	if err := m.Brain.Store.CreateTask(ctx, task); err != nil {
		return nil, err
	}
	m.RefreshProjectResume(ctx, projID, "Spark captured: "+in.Idea, "", "Review the Spark card in Inbox and click Build MVP or Park.")
	m.emit("INBOX_UPDATED", map[string]any{"task_id": task.ID, "project_id": projID, "kind": "spark"})
	return task, nil
}

func (m *Manager) checkProjectDecay(ctx context.Context) (int, error) {
	projects, err := m.Brain.Store.ListProjects(ctx)
	if err != nil {
		return 0, err
	}
	cutoff, created := time.Now().UTC().Add(-7*24*time.Hour), 0
	for _, p := range projects {
		if p.Stage == brain.StageParked || p.Stage == brain.StageArchived || p.Stage == brain.StageMaintaining || !p.LastTouchedAt.Before(cutoff) {
			continue
		}
		if m.Brain.Store.CreateTask(ctx, newInboxTask(p.ID, "7-Day Decay Guard: "+p.Name,
			fmt.Sprintf("Project %s has been idle since %s.", p.Name, p.LastTouchedAt.Format(time.DateOnly)),
			brain.TaskKindMaintenance, 30, &brain.InboxCard{
				Summary: fmt.Sprintf("No activity for 7+ days on %s (%s).", p.Name, p.Stage),
				Options: []brain.CardOption{{Key: "resume", Label: "Resume", Style: "primary"}, {Key: "park", Label: "Park with Wake Condition", Style: "secondary"}, {Key: "archive", Label: "Archive", Style: "danger"}},
			})) == nil {
			created++
		}
	}
	return created, nil
}

func (m *Manager) emit(eventType string, payload map[string]any) {
	if m.Publish != nil {
		m.Publish(eventType, payload)
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func extractJSONObject(s string) string {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "```json"), "```"), "```"))
	if start, end := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}'); start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}

func mapKeys(m map[string]string) []string { return slices.Sorted(maps.Keys(m)) }

func slugify(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if b.Len() > 0 && b.String()[b.Len()-1] != '-' {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 32 {
		out = strings.TrimRight(out[:32], "-")
	}
	return out
}
