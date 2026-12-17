package workflow

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/gitship"
	"github.com/janpuc/pantheon/internal/harness"
	"github.com/janpuc/pantheon/internal/httpclient"
	"github.com/janpuc/pantheon/internal/notify"
	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/sandboxsec"
	"github.com/janpuc/pantheon/internal/serverconfig"
	"github.com/janpuc/pantheon/internal/telemetry"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"
	restateserver "github.com/restatedev/sdk-go/server"
)

const (
	reliabilityJournalVersion   = 2
	agentJournalVersion         = 3
	agentRecoveryJournalVersion = 4
	agentBudgetJournalVersion   = 5
	deliveryJournalVersion      = 6
)

var ErrInvalidWorkerMode = errors.New("mode must be auto, agent or bundle")

// RunInput starts a durable worker build/verification run.
type RunInput struct {
	// JournalVersion selects the step sequence for an invocation across replays.
	JournalVersion  int                     `json:"journal_version,omitempty"`
	RunID           string                  `json:"run_id"`
	ProjectID       string                  `json:"project_id"`
	TaskID          string                  `json:"task_id,omitempty"`
	Title           string                  `json:"title,omitempty"`
	Brief           string                  `json:"brief"`
	Role            string                  `json:"role,omitempty"`
	Model           string                  `json:"model,omitempty"`
	RouteReason     string                  `json:"route_reason,omitempty"`
	RequestAudit    bool                    `json:"request_audit,omitempty"`
	RepoURL         string                  `json:"repo_url,omitempty"`
	Branch          string                  `json:"branch,omitempty"`
	BaseCommit      string                  `json:"base_commit,omitempty"`
	RetryOf         string                  `json:"retry_of,omitempty"`
	TraceID         string                  `json:"trace_id,omitempty"`
	Attachments     []string                `json:"attachments,omitempty"`
	Sensors         []brain.SensorSpec      `json:"sensors,omitempty"`
	Budget          brain.RunBudget         `json:"budget,omitempty"`
	RaceArm         bool                    `json:"race_arm,omitempty"`
	CIRepairOf      string                  `json:"ci_repair_of,omitempty"`
	Origin          *brain.RunOrigin        `json:"origin,omitempty"`
	AutoAgentBudget *brain.RunBudget        `json:"auto_agent_budget,omitempty"`
	Mode            serverconfig.WorkerMode `json:"mode,omitempty"`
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
	Brain               *brain.Engine
	Router              *router.Router
	LLM                 *engine.APIAdapter
	Engines             *engine.Registry
	Runtime             runtime.WorkerRuntime
	RestateIngress      string
	RestateAdmin        string
	SelfEndpoint        string
	Namespace           string
	WorkerImage         string
	Publish             EventPublisher
	Notifier            notify.Notifier
	Shipper             *gitship.Shipper
	Forge               *forge.Manager
	XRay                *sandboxsec.XRayRecorder
	Metrics             *telemetry.Metrics
	GlobalImageVolumes  []runtime.ToolchainVolume
	BuildKitHost        string
	UseLandlock         bool
	PublicURL           string
	WorkerMode          serverconfig.WorkerMode
	WorkerBudget        serverconfig.WorkerBudget
	AgentBudget         serverconfig.WorkerBudget
	MaxAgentInputTokens int
	AgentMCPURL         string
	AgentMCPSecret      string
	AgentTelemetry      codemode.MCPClient
	PantheonGET         func(context.Context, string) (string, error)
	CheckCommitCI       func(context.Context, string, string) (CIResult, error)
	CIPollInterval      time.Duration
	CIWatchTimeout      time.Duration
	Logger              *slog.Logger

	ingressClient *ingress.Client
	inflight      *inflightRegistry
	agentMCP      *agentMCPRegistry
}

type inflightRegistry struct {
	mu        sync.Mutex
	cancel    map[string]context.CancelFunc
	runCancel map[string]context.CancelFunc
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
			runCancel: make(map[string]context.CancelFunc),
			interrupt: make(map[string]bool),
		}
	}
	m.agentMCP = newAgentMCPRegistry(m.AgentMCPSecret)
	m.AgentMCPSecret = ""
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

	runWf := restate.NewWorkflow("RunWorkflow", restate.WithInactivityTimeout(agentSubscriptionTimeout+5*time.Minute), restate.WithAbortTimeout(5*time.Minute)).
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
			if err == nil && verdict != nil && verdict.Success && in.JournalVersion >= deliveryJournalVersion {
				err = m.followDeliveryCI(in, durableRunStep(ctx), func(delay time.Duration) error { return restate.Sleep(ctx, delay) })
			}
			return verdict, durableRunError(err)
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
	if strings.TrimSpace(invocationID) == "" {
		return nil
	}
	if m.RestateAdmin == "" {
		return fmt.Errorf("Restate administration is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, strings.TrimRight(m.RestateAdmin, "/")+"/invocations/"+url.PathEscape(invocationID)+"?mode=kill", nil)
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
	in.JournalVersion = deliveryJournalVersion
	in.AutoAgentBudget = nil
	if in.Mode == "" {
		in.Mode = m.WorkerMode
		if in.Mode == "" {
			in.Mode = serverconfig.WorkerModeAuto
		}
	}
	if !in.Mode.Valid() {
		return nil, ErrInvalidWorkerMode
	}
	in.RunID = firstNonEmpty(in.RunID, brain.NewID())
	if in.Mode == serverconfig.WorkerModeAuto {
		agentBudget := m.resolveRunBudget(serverconfig.WorkerModeAgent, in.Budget)
		in.AutoAgentBudget = &agentBudget
	}
	in.Budget = m.resolveRunBudget(in.Mode, in.Budget)
	in.Role = firstNonEmpty(in.Role, string(router.RoleCode))
	dec := m.Router.ResolveRole(ctx, router.Role(in.Role), in.ProjectID, in.Model, "")
	in.Role, in.Model, in.RouteReason = string(dec.Role), dec.Model, firstNonEmpty(in.RouteReason, dec.Reason)
	runEngine, tankID := m.resolveEngineForModel(ctx, dec.Role, in.ProjectID, in.Model)
	if _, err := m.Brain.Store.GetProject(ctx, in.ProjectID); err != nil {
		_ = m.Brain.Store.UpsertProject(ctx, &brain.Project{ID: in.ProjectID, Name: in.ProjectID, Stage: brain.StageBuilding})
	} else {
		_ = m.Brain.Store.UpdateProjectStage(ctx, in.ProjectID, brain.StageBuilding, "")
	}

	in.TraceID = telemetry.NewTraceID()
	run := &brain.Run{
		TraceID: in.TraceID,
		ID:      in.RunID, TaskID: in.TaskID, ProjectID: in.ProjectID, Engine: runEngine, TankID: tankID,
		Role: in.Role, Model: in.Model, RouteReason: in.RouteReason, WorkerDriver: m.driverName(),
		Status: "queued", Brief: in.Brief, Budget: in.Budget, Mode: string(in.Mode), StartedAt: time.Now().UTC(), Origin: in.Origin,
	}
	if err := m.Brain.Store.ReserveQueuedRun(ctx, run); err != nil {
		return nil, err
	}
	run, err := m.Brain.Store.GetRun(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	if run.Status != "queued" {
		return run, nil
	}
	in.TraceID = run.TraceID
	if m.Forge != nil {
		_, _ = m.Forge.EnsureRepo(ctx, in.ProjectID)
	}
	in.Title = fallbackTitle(in)
	in.RepoURL, in.Branch = m.resolveProjectRepo(ctx, in.ProjectID, in.RepoURL, in.Branch)
	var parentIDs []string
	if m.Forge != nil {
		if head, err := m.Forge.HeadCommit(ctx, in.ProjectID); err == nil && head != "" {
			parentIDs = []string{head}
			if in.RepoURL == "" && in.BaseCommit == "" {
				in.BaseCommit = head
			}
		}
	}
	if err := m.Brain.Store.SaveForgeChange(ctx, &brain.ForgeChange{
		ID:        "chg-" + run.ID,
		SpaceID:   in.ProjectID,
		ChangeID:  strings.ToLower(run.ID[:min(12, len(run.ID))]),
		ParentIDs: parentIDs,
		RunID:     run.ID,
		Title:     in.Title,
		Brief:     in.Brief,
		RetryOf:   in.RetryOf,
		Status:    brain.ForgeStatusForging,
	}, brain.ForgeStatusForging); errors.Is(err, brain.ErrStateChanged) {
		return m.Brain.Store.GetRun(ctx, run.ID)
	} else if err != nil {
		return nil, err
	}
	go m.retitleChange(context.WithoutCancel(ctx), "chg-"+in.RunID, in)
	if m.ingressClient != nil {
		payload, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		saved, err := m.Brain.Store.RecordRunDispatch(ctx, run.ID, string(payload))
		if errors.Is(err, brain.ErrStateChanged) {
			return m.Brain.Store.GetRun(ctx, run.ID)
		}
		if err != nil {
			return nil, err
		}
		dispatchCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer stop()
		run, err = m.sendRecordedRun(dispatchCtx, run.ID, saved)
		if err != nil {
			return nil, err
		}
		if run.Status == "cancelled" {
			return run, m.cleanupCancelledRun(dispatchCtx, run.ID)
		}
		m.emit("RUN_STARTED", map[string]any{"run_id": run.ID, "project_id": run.ProjectID, "restate_id": run.RestateInvocationID})
		return run, nil
	}
	if err := m.Brain.Store.ActivateQueuedRun(ctx, run.ID, ""); errors.Is(err, brain.ErrStateChanged) {
		return m.Brain.Store.GetRun(ctx, run.ID)
	} else if err != nil {
		return nil, err
	}
	run.Status = "running"
	go func() {
		ctx := context.Background()
		if verdict, err := m.executeRunSteps(ctx, in, nil); err == nil && verdict != nil && verdict.Success {
			m.followDeliveryCIInline(ctx, in)
		}
	}()
	return run, nil
}

func (m *Manager) sendRecordedRun(ctx context.Context, id, payload string) (*brain.Run, error) {
	if m.ingressClient == nil {
		return nil, errors.New("Restate ingress is not configured")
	}
	var input RunInput
	if err := json.Unmarshal([]byte(payload), &input); err != nil {
		return nil, err
	}
	response, err := ingress.WorkflowSend[RunInput](m.ingressClient, "RunWorkflow", id, "Run").Send(ctx, input)
	if err != nil {
		return nil, err
	}
	if response.Id() == "" {
		return nil, errors.New("Restate did not return an invocation ID")
	}
	if err := m.Brain.Store.RecordRunInvocation(ctx, id, response.Id()); err != nil {
		return nil, err
	}
	return m.Brain.Store.GetRun(ctx, id)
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
	return m.executeRunSteps(wctx, in, durableRunStep(wctx))
}

func durableRunStep(wctx restate.WorkflowContext) stepRunner {
	return func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		return restate.Run(wctx, func(rctx restate.RunContext) ([]byte, error) {
			out, err := fn(rctx)
			return out, durableRunError(err)
		}, restate.WithName(name))
	}
}

func durableRunError(err error) error {
	if isRunStopError(err) && !restate.IsTerminalError(err) {
		return restate.ToTerminalError(err)
	}
	return err
}

func isRunStopError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, errRunGone) || errors.Is(err, sql.ErrNoRows) || restate.IsTerminalError(err)
}

type stepRunner func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error)

var errLegacySteerInterrupted = errors.New("steer_interrupted")

type generatedBundle struct {
	Summary       string              `json:"summary"`
	Files         map[string]string   `json:"files"`
	Sensors       []brain.SensorSpec  `json:"sensors,omitempty"`
	InputTokens   int                 `json:"input_tokens,omitempty"`
	CachedTokens  int                 `json:"cached_tokens,omitempty"`
	OutputTokens  int                 `json:"output_tokens,omitempty"`
	TokensPerSec  float64             `json:"tokens_per_sec,omitempty"`
	TTFTMs        int64               `json:"ttft_ms,omitempty"`
	Role          string              `json:"role,omitempty"`
	Model         string              `json:"model,omitempty"`
	RouteReason   string              `json:"route_reason,omitempty"`
	Failure       *engine.EngineError `json:"failure,omitempty"`
	Interrupted   bool                `json:"interrupted,omitempty"`
	DeletedFiles  []string            `json:"deleted_files,omitempty"`
	DiffPatch     string              `json:"diff_patch,omitempty"`
	BudgetStopped bool                `json:"budget_stopped,omitempty"`
	BudgetHit     string              `json:"budget_hit,omitempty"`
	// PublishRejection lists the Forge publish checks the agent change failed.
	PublishRejection string `json:"publish_rejection,omitempty"`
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

func (m *Manager) writeFilesToSandbox(ctx context.Context, h runtime.SandboxHandle, files map[string]string, onWrite func(string)) error {
	for _, relPath := range mapKeys(files) {
		if err := ctx.Err(); err != nil {
			return err
		}
		clean := filepath.Clean(relPath)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) || clean == "." || forge.IsProcessFile(clean) {
			continue
		}
		fullPath := filepath.Join(h.WorkDir, clean)
		cmd := []string{"sh", "-c", `mkdir -p "$1" && cat > "$2"`, "_", filepath.Dir(fullPath), fullPath}
		opts := runtime.ExecOpts{WorkDir: h.WorkDir, Timeout: 30 * time.Second, Stdin: strings.NewReader(files[relPath])}
		if res, err := m.Runtime.Exec(ctx, h, cmd, opts); err != nil || res.ExitCode != 0 {
			return fmt.Errorf("write %s failed (exit %d): %s %s %v", relPath, res.ExitCode, res.Stdout, res.Stderr, err)
		}
		if onWrite != nil {
			onWrite(relPath)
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
	err = json.Unmarshal(b, &out)
	return out, err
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
	if v.Status == "skipped" {
		return "SKIPPED"
	}
	if v.Passed {
		return "PASS"
	}
	return fmt.Sprintf("FAIL (exit %d)", v.ExitCode)
}

func newInboxTask(projectID, title, brief string, kind brain.TaskKind, priority int, card *brain.InboxCard) *brain.Task {
	return &brain.Task{ProjectID: projectID, Title: title, Brief: brief, Kind: kind, Status: brain.TaskStatusWaitingHuman, Priority: priority, Card: card}
}

func (m *Manager) executeRunSteps(ctx context.Context, in RunInput, step stepRunner) (runVerdict *brain.RunVerdict, runErr error) {
	if in.TraceID != "" {
		ctx = telemetry.WithTraceContext(ctx, telemetry.TraceContext{TraceID: in.TraceID, Flags: "01"})
	}
	ctx = telemetry.WithScope(ctx, in.RunID, in.ProjectID)
	ctx, runSpan := telemetry.StartSpan(ctx, "worker.run", map[string]any{
		"run_id":   in.RunID,
		"space_id": in.ProjectID,
		"role":     in.Role,
		"model":    in.Model,
		"driver":   m.driverName(),
	})
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m.registerRunContext(in.RunID, cancel)
	defer m.clearRunContext(in.RunID)
	traceCtx, _ := telemetry.FromContext(ctx)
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
	legacyJournal := in.JournalVersion == 0
	reliableJournal := in.JournalVersion >= reliabilityJournalVersion
	var startedAt, deadline time.Time
	if step == nil {
		step = func(_ string, fn func(context.Context) ([]byte, error)) ([]byte, error) { return fn(ctx) }
	}
	runStep := func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		guarded := func(sctx context.Context) ([]byte, error) {
			sctx, stop := context.WithCancel(sctx)
			unwatch := context.AfterFunc(ctx, stop)
			defer stop()
			defer unwatch()
			sctx = engine.WithProviderSession(telemetry.WithTraceContext(sctx, traceCtx), in.RunID)
			if name != "destroy_sandbox" && name != "finalize_wall_budget" {
				if err := m.runStopError(sctx, in.RunID); err != nil {
					return nil, err
				}
			}
			if strings.HasPrefix(name, "generate_code_") || strings.HasPrefix(name, "agent_") || strings.HasPrefix(name, "write_and_verify_") || name == "create_sandbox" || name == "checkout_forge_main" || name == "clone_git_workspace" || strings.HasPrefix(name, "finalize_") {
				sctx, span := telemetry.StartSpan(sctx, "worker.step", map[string]any{"step": name})
				status := stepSpanStatus{span: span}
				out, err := fn(context.WithValue(sctx, stepSpanKey{}, &status))
				if err == nil && status.failed {
					span.End(errors.New("Worker step failed"))
				} else {
					span.End(err)
				}
				return out, err
			}
			return fn(sctx)
		}
		if !deadline.IsZero() && name != "destroy_sandbox" && name != "finalize_wall_budget" {
			return m.runBudgetedStep(step, name, in.RunID, deadline, guarded)
		}
		return step(name, guarded)
	}
	if in.Origin != nil {
		if _, err := runStep("post_run_start", func(sctx context.Context) ([]byte, error) {
			return nil, m.recordRunStart(sctx, in)
		}); err != nil {
			return nil, err
		}
	}
	sandboxMaxWallSec := int64(in.Budget.MaxWallSec)
	if in.AutoAgentBudget != nil {
		sandboxMaxWallSec = max(sandboxMaxWallSec, int64(in.AutoAgentBudget.MaxWallSec))
	}
	if reliableJournal && sandboxMaxWallSec > 0 {
		start, err := runStepJSON(runStep, "run_started_at", func(sctx context.Context) (time.Time, error) {
			run, err := m.getWorkflowRun(sctx, in.RunID)
			if err != nil {
				return time.Time{}, err
			}
			return run.StartedAt, nil
		})
		if err != nil {
			runSpan.End(err)
			return nil, err
		}
		startedAt = start
		deadline = startedAt.Add(time.Duration(sandboxMaxWallSec) * time.Second)
	}
	stepSeq := 0
	nextSeq := func() int { stepSeq++; return stepSeq }
	var handle runtime.SandboxHandle
	var agent agentConversation
	agentPrepared := false
	activeRole, activeModel, activeReason := firstNonEmpty(in.Role, string(router.RoleCode)), in.Model, in.RouteReason
	totalIn, totalCached, totalOut := 0, 0, 0
	destroyed := false
	destroySandbox := func() {
		if handle.ID != "" {
			_, err := runStep("destroy_sandbox", func(sctx context.Context) ([]byte, error) { return nil, m.Runtime.Destroy(sctx, handle) })
			destroyed = err == nil
		}
	}
	defer func() {
		if !destroyed && handle.ID != "" && (isRunStopError(runErr) || ctx.Err() != nil || m.runStopped(context.WithoutCancel(ctx), in.RunID)) {
			cleanupCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer stop()
			_ = m.Runtime.Destroy(cleanupCtx, handle)
		}
	}()
	defer func() {
		if !errors.Is(runErr, errWallBudgetExceeded) {
			return
		}
		in.Role, in.Model, in.RouteReason = activeRole, activeModel, activeReason
		usage := runUsage{InputTokens: totalIn, CachedTokens: totalCached, OutputTokens: totalOut}
		verdict, err := runStepJSON(runStep, "finalize_wall_budget", func(sctx context.Context) (brain.RunVerdict, error) {
			verdict, err := m.finalizeWallBudget(sctx, in, usage, handle, agent.Base, agentPrepared, stepSeq)
			if err == nil {
				change, _ := m.Brain.Store.GetForgeChangeByRun(sctx, in.RunID)
				err = m.recordRunOutcome(sctx, in, change, "failed", "", verdict.Summary)
			}
			return verdict, err
		})
		if err != nil {
			runErr = err
			runSpan.End(err)
			return
		}
		destroySandbox()
		if m.Metrics != nil {
			m.Metrics.ObserveWorkerRun(m.driverName(), activeModel, "timed_out")
		}
		runSpan.SetAttr("status", "timed_out")
		runSpan.End(errWallBudgetExceeded)
		runVerdict, runErr = &verdict, nil
	}()

	if in.JournalVersion >= agentRecoveryJournalVersion && in.Mode != serverconfig.WorkerModeBundle && sandboxMaxWallSec > 0 {
		// Keep the job alive past the generation deadline so verification can run on a stopped checkout.
		sandboxMaxWallSec += int64(agentWallRecoveryTimeout / time.Second)
	}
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
			MaxWallSec:   sandboxMaxWallSec,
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
			m.Metrics.ObserveSandboxReady(h.Driver, time.Since(st.StartedAt))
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
		if m.XRay != nil {
			_ = m.XRay.RecordSandbox(sctx, "chg-"+in.RunID, in.RunID, h.LandlockActive)
		}
		m.finishVisibleStep(sctx, st, true, fmt.Sprintf("Sandbox ready (%s, %dms)", h.Driver, h.ClaimMs), nil, "", "", 0)
		return h, nil
	})
	if err != nil {
		if errors.Is(err, errWallBudgetExceeded) {
			return nil, err
		}
		if isRunStopError(err) {
			runSpan.End(err)
			return nil, err
		}
		verdict := &brain.RunVerdict{Success: false, Summary: "Failed to create worker sandbox", Detail: err.Error()}
		if _, finErr := runStep("finalize_create_error", func(sctx context.Context) ([]byte, error) {
			_, err := m.finalizeRun(sctx, in, 1, "", "", nil, nil, runUsage{}, verdict)
			return nil, err
		}); finErr != nil {
			runSpan.End(finErr)
			return nil, finErr
		}
		if m.Metrics != nil {
			m.Metrics.ObserveWorkerRun(m.driverName(), in.Model, "failed")
		}
		runSpan.End(err)
		return verdict, nil
	}

	var repo workerCheckout
	checkoutFailure := func(detail string) (*brain.RunVerdict, error) {
		verdict := &brain.RunVerdict{Summary: "Pantheon could not load the Space code. No files were changed.", Detail: detail}
		if _, err := runStep("finalize_checkout_error", func(sctx context.Context) ([]byte, error) {
			_, err := m.finalizeRun(sctx, in, stepSeq, "", "", nil, nil, runUsage{}, verdict)
			return nil, err
		}); err != nil {
			runSpan.End(err)
			return nil, err
		}
		destroySandbox()
		runSpan.End(fmt.Errorf("Space checkout failed"))
		return verdict, nil
	}
	if !reliableJournal {
		in.RepoURL, in.Branch = m.resolveProjectRepo(ctx, in.ProjectID, in.RepoURL, in.Branch)
	}
	if reliableJournal || (!legacyJournal && in.RepoURL == "" && m.Forge != nil) {
		checkout, err := runStepJSON(runStep, "checkout_forge_main", func(sctx context.Context) (workerCheckout, error) {
			checkoutIn := in
			if reliableJournal {
				checkoutIn.RepoURL, checkoutIn.Branch = m.resolveProjectRepo(sctx, in.ProjectID, in.RepoURL, in.Branch)
			}
			result, err := m.checkoutForgeMain(sctx, handle, checkoutIn)
			if err != nil {
				result.Detail = err.Error()
			}
			return result, nil
		})
		if errors.Is(err, errWallBudgetExceeded) || isRunStopError(err) {
			return nil, err
		}
		if err != nil {
			return checkoutFailure(err.Error())
		}
		repo = checkout
		if reliableJournal {
			in.RepoURL, in.Branch = repo.RepoURL, repo.Branch
		}
		if repo.Detail != "" && (!reliableJournal || !repo.Unavailable || in.RepoURL == "") {
			return checkoutFailure(repo.Detail)
		}
		in.BaseCommit = repo.Commit
	}
	if reliableJournal && in.RepoURL != "" && repo.Unavailable {
		cloneSeq := nextSeq()
		cloned, err := runStepJSON(runStep, "clone_git_workspace", func(sctx context.Context) (workerCheckout, error) {
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, cloneSeq, "clone_git_workspace", "sandbox", in.Role, in.Model, in.RouteReason, "Cloning repository because Forge checkout is unavailable")
			if m.XRay != nil {
				_ = m.XRay.RecordNet(sctx, "chg-"+in.RunID, in.RunID, in.RepoURL, "git clone "+in.Branch)
			}
			result, err := m.cloneWorkerRepo(sctx, handle, in)
			if err != nil {
				result.Detail = err.Error()
			}
			summary := "Loaded the pinned repository clone"
			if err != nil {
				summary = "Failed to load the pinned repository clone"
			}
			m.finishVisibleStep(sctx, st, err == nil, summary, nil, "", result.Detail, 0)
			return result, nil
		})
		if err != nil {
			return nil, err
		}
		if cloned.Detail != "" {
			return checkoutFailure(cloned.Detail)
		}
		repo, in.BaseCommit = cloned, cloned.Commit
	}
	if !reliableJournal && in.RepoURL != "" {
		branch, cloneSeq := firstNonEmpty(in.Branch, "main"), nextSeq()
		outlineBytes, cloneErr := runStep("clone_git_workspace", func(sctx context.Context) ([]byte, error) {
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, cloneSeq, "clone_git_workspace", "sandbox", in.Role, in.Model, in.RouteReason, fmt.Sprintf("Cloning %s (%s)", in.RepoURL, branch))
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
		if errors.Is(cloneErr, errWallBudgetExceeded) || isRunStopError(cloneErr) {
			return nil, cloneErr
		}
		repo.Outline = string(outlineBytes)
		repo.Existing = true
	}

	var agentInputs string
	if len(in.Attachments) > 0 {
		inputListBytes, inputErr := runStep("materialize_inputs", func(sctx context.Context) ([]byte, error) {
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
		if errors.Is(inputErr, errWallBudgetExceeded) || isRunStopError(inputErr) {
			return nil, inputErr
		}
		agentInputs = string(inputListBytes)
		if len(inputListBytes) > 0 {
			repo.Outline = strings.TrimSpace(repo.Outline + "\n\nMaterialized input files (write downloadable output files to /workspace/.pantheon/outputs/):\n" + string(inputListBytes))
		}
	}

	useAgent := false
	if in.JournalVersion >= agentJournalVersion {
		mode, err := runStepJSON(runStep, "select_worker_mode", func(sctx context.Context) (serverconfig.WorkerMode, error) {
			mode := selectWorkerMode(in.Mode, repo)
			var err error
			if in.JournalVersion >= agentBudgetJournalVersion {
				err = m.Brain.Store.SetRunModeAndBudget(sctx, in.RunID, string(mode), selectedRunBudget(in, mode))
			} else {
				err = m.Brain.Store.SetRunMode(sctx, in.RunID, string(mode))
			}
			if err != nil {
				if stopErr := m.runStopError(sctx, in.RunID); stopErr != nil {
					return "", stopErr
				}
				return "", err
			}
			return mode, nil
		})
		if err != nil {
			return nil, err
		}
		in.Mode, useAgent = mode, mode == serverconfig.WorkerModeAgent
		if in.JournalVersion >= agentBudgetJournalVersion {
			in.Budget = selectedRunBudget(in, mode)
			if !startedAt.IsZero() {
				deadline = startedAt.Add(time.Duration(in.Budget.MaxWallSec) * time.Second)
			}
		}
		if useAgent {
			type preparation struct {
				preparedAgent
				Detail string `json:"detail,omitempty"`
			}
			prepared, err := runStepJSON(runStep, "agent_prepare", func(sctx context.Context) (preparation, error) {
				a, err := m.prepareAgent(sctx, handle, in, repo, agentInputs)
				if err != nil && sctx.Err() != nil {
					return preparation{}, sctx.Err()
				}
				var detail string
				if err != nil {
					detail = redact.RedactText(err.Error())
				}
				return preparation{preparedAgent: a, Detail: detail}, nil
			})
			if err != nil {
				return nil, err
			}
			if prepared.Detail != "" {
				return checkoutFailure(prepared.Detail)
			}
			agent.preparedAgent = prepared.preparedAgent
			agent.appendUser(prepared.Brief)
			agentPrepared = in.JournalVersion >= agentRecoveryJournalVersion
		}
	}

	sensors := in.Sensors
	maxIter := in.Budget.MaxSteps
	if in.JournalVersion >= agentBudgetJournalVersion {
		if useAgent {
			maxIter = defaultBundleAttempts
		}
	} else if maxIter <= 0 || maxIter > 4 {
		maxIter = defaultBundleAttempts
	}
	breaker := runtime.NewLoopBreaker(in.Budget.MaxStrikes)

	var (
		lastError, lastDetail, diffStat, diffPatch string
		lastBundle                                 generatedBundle
		lastVerdict                                []brain.SensorVerdict
		sandboxWritten                             map[string]string
		allPassed, loopBroken                      bool
		lastTokSec                                 float64
		lastTTFTMs                                 int64
		budgetHit                                  string
		steerHistory                               []string
		repairFeedback                             string
	)

	const maxModelFailovers = 4
	steerInterrupts, attempt, failovers, rotatedAt := 0, 0, 0, 0
	failedModels := make(map[string]bool)
	var nextModel string
	for iter := 1; iter <= maxIter; iter++ {
		if !reliableJournal {
			if err := m.runStopError(ctx, in.RunID); err != nil {
				runSpan.End(err)
				return nil, err
			}
		}
		attempt++
		previousModel := activeModel
		if nextModel != "" {
			activeModel, activeReason = nextModel, "Previous model refused the request"
			if reliableJournal {
				activeReason = "Previous model failed generation"
			}
		}
		stepAttempt := attempt
		if legacyJournal {
			stepAttempt = iter
		}
		genName, consumeName := fmt.Sprintf("generate_code_%d", stepAttempt), fmt.Sprintf("consume_steers_%d", stepAttempt)
		var steerWaitMs int64
		if legacyJournal {
			messages, _ := runStepJSON(runStep, consumeName, func(sctx context.Context) ([]string, error) {
				pending, err := m.Brain.Store.ConsumePendingRunSteers(sctx, in.RunID, genName)
				if err != nil || len(pending) == 0 {
					return nil, nil
				}
				msgs := make([]string, len(pending))
				for i, p := range pending {
					msgs[i] = p.Message
				}
				return msgs, nil
			})
			if len(messages) > 0 {
				nextSeq()
			}
			steerHistory = append(steerHistory, messages...)
		} else {
			steers, err := runStepJSON(runStep, consumeName, func(sctx context.Context) ([]brain.RunSteer, error) {
				return m.Brain.Store.ConsumePendingRunSteers(sctx, in.RunID, genName)
			})
			if err != nil && (reliableJournal || isRunStopError(err)) {
				return nil, err
			}
			for _, steer := range steers {
				steerHistory = append(steerHistory, steer.Message)
				if steer.AppliedAt != nil {
					steerWaitMs = max(steerWaitMs, steer.AppliedAt.Sub(steer.CreatedAt).Milliseconds())
				}
			}
		}

		// Strike-2 retry routing governed by declarative roles.escalateToFrontier (gate | never | auto).
		if nextModel == "" && iter >= 2 && lastError != "" && activeRole != string(router.RoleDeep) && m.Router != nil && (!reliableJournal || rotatedAt != iter) {
			rot, err := runStepJSON(runStep, fmt.Sprintf("rotate_workhorse_%d", iter), func(sctx context.Context) (map[string]string, error) {
				if m.Router.RolesConfig().EffectiveFrontierEscalation() != "never" {
					dec := m.Router.ResolveRole(sctx, router.RoleDeep, in.ProjectID, "", "")
					if dec.Model != "" && dec.Model != activeModel && (!reliableJournal || !failedModels[strings.ToLower(dec.Model)]) {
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
				var blocked map[string]bool
				if reliableJournal {
					blocked = failedModels
				}
				nextModel := router.NextCrossFamilyFallback(activeModel, candidates, blocked)
				if nextModel == "" {
					dec := m.Router.ResolveRole(sctx, router.RoleCode, in.ProjectID, "", activeModel)
					if dec.Model != "" && dec.Model != activeModel && !m.Router.IsFrontier(dec.Model) {
						nextModel = dec.Model
					}
				}
				if nextModel == "" || failedModels[strings.ToLower(nextModel)] {
					return nil, nil
				}
				return map[string]string{
					"role":   string(router.RoleCode),
					"model":  nextModel,
					"reason": "strike-2 cross-family workhorse retry",
				}, nil
			})
			if err != nil && (reliableJournal || isRunStopError(err)) {
				runSpan.End(err)
				return nil, err
			}
			rotatedAt = iter
			if rot["model"] != "" {
				activeRole, activeModel, activeReason = rot["role"], rot["model"], rot["reason"]
			}
		}

		if in.Origin != nil && previousModel != activeModel {
			if _, err := runStep(fmt.Sprintf("post_run_fork_%d", attempt), func(sctx context.Context) ([]byte, error) {
				fork := in
				fork.Model = activeModel
				return nil, m.recordRunFork(sctx, fork, "failover", attempt, "")
			}); err != nil {
				return nil, err
			}
		}
		nextModel = ""
		var codeSeq int
		generateBundle := func(sctx context.Context) (generatedBundle, error) {
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, codeSeq, genName, "generate", activeRole, activeModel, activeReason, fmt.Sprintf("Generating code (attempt %d)", attempt))
			if steerWaitMs > 2000 {
				st.WaitReason, st.WaitMs = "steer", steerWaitMs
				m.saveAndEmitStep(sctx, "RUN_STEP_PROGRESS", st)
			}
			genParent := context.WithValue(sctx, modelAttemptKey{}, attempt)
			if !deadline.IsZero() {
				var cancelDeadline context.CancelFunc
				genParent, cancelDeadline = context.WithDeadline(genParent, deadline)
				defer cancelDeadline()
			}
			genCtx, genCancel := context.WithTimeout(genParent, genAttemptTimeout)
			m.registerInflightRun(in.RunID, genCancel)
			defer func() {
				m.clearInflightRun(in.RunID)
				genCancel()
			}()
			tracker := newLiveGenTracker(m, st)
			stopTracker := tracker.start(sctx, genCancel)
			runCopy := in
			runCopy.Role, runCopy.Model, runCopy.RouteReason = activeRole, activeModel, activeReason
			feedback := lastError
			if repairFeedback != "" {
				feedback = strings.TrimSpace(lastError + "\n" + repairFeedback)
			}
			b, err := m.generateProjectFilesStream(genCtx, handle, runCopy, repo, feedback, steerHistory, func(ev engine.StreamEvent) {
				tracker.onEvent(sctx, ev)
			})
			stopTracker()
			if stopErr := m.runStopError(sctx, in.RunID); stopErr != nil {
				return generatedBundle{}, stopErr
			}
			if err != nil {
				if m.consumeSteerInterrupt(in.RunID) {
					m.finishVisibleStep(sctx, st, true, "Interrupted for immediate operator steer", nil, "", "", 0)
					if legacyJournal {
						return generatedBundle{}, errLegacySteerInterrupted
					}
					if b == nil {
						b = &generatedBundle{}
					}
					b.Interrupted = true
					return *b, nil
				}
				if legacyJournal {
					m.finishVisibleStep(sctx, st, false, "Code generation failed", nil, "", err.Error(), 0)
					return generatedBundle{}, err
				}
				ee := engine.ClassifyError(err, 0)
				outcome := "Pantheon could not generate files"
				if !reliableJournal && (ee.RefusedModel() || ee.Code == engine.ErrCodeTimeout) && m.nextConfiguredModel(sctx, in.ProjectID, activeRole, activeModel, failedModels, false) != "" {
					outcome = "Pantheon switched to the next model"
				}
				ee = ee.WithModelOutcome(activeModel, outcome)
				if errors.Is(err, errNoChangedFiles) {
					ee.Summary = "The model did not change any product files. No verification ran."
				} else if errors.Is(err, errInvalidBundle) {
					ee.Summary = "Pantheon could not read the generated file bundle. No verification ran."
					if reliableJournal {
						ee.Summary = redact.RedactText(err.Error()) + ". No verification ran."
					}
				}
				if b == nil {
					b = &generatedBundle{}
				}
				b.Files, b.Failure = nil, ee
				if b.OutputTokens > 0 {
					st.OutputTokens = b.OutputTokens
				}
				st.FilesTouched, st.Detail = nil, ee.Detail
				m.finishVisibleStep(sctx, st, false, ee.Summary, nil, "", "", 0)
				return *b, nil
			}
			b.Role, b.Model, b.RouteReason = activeRole, activeModel, activeReason
			if b.OutputTokens > 0 {
				st.OutputTokens = b.OutputTokens
			}
			m.finishVisibleStep(sctx, st, true, b.Summary, mapKeys(b.Files), "", "", b.TokensPerSec)
			m.Logger.Info("worker_step_done",
				"trace_id", telemetry.TraceIDFromContext(sctx),
				"run_id", in.RunID,
				"space_id", in.ProjectID,
				"step", codeSeq,
				"phase", "generate",
				"model", activeModel,
				"duration_ms", time.Since(st.StartedAt).Milliseconds(),
				"out_tok", b.OutputTokens,
			)
			return *b, nil
		}
		var bundle generatedBundle
		var berr error
		if useAgent {
			agent.appendFeedback(lastError, repairFeedback, steerHistory)
			repairFeedback = ""
			runCopy := in
			runCopy.Role, runCopy.Model, runCopy.RouteReason = activeRole, activeModel, activeReason
			var wrapAt time.Time
			if !deadline.IsZero() {
				wrapAt = deadline.Add(-deadline.Sub(startedAt) / 4)
			}
			bundle, berr = m.runAgentAttempt(runStep, nextSeq, runCopy, handle, &agent, attempt, engine.CompletionUsage{
				InputTokens: totalIn, CachedTokens: totalCached, OutputTokens: totalOut,
			}, wrapAt)
		} else {
			codeSeq = nextSeq()
			bundle, berr = runStepJSON(runStep, genName, generateBundle)
		}
		totalIn, totalCached, totalOut = totalIn+bundle.InputTokens, totalCached+bundle.CachedTokens, totalOut+bundle.OutputTokens
		if berr != nil && (reliableJournal || isRunStopError(berr)) {
			return nil, berr
		}
		interrupted := bundle.Interrupted || (legacyJournal && berr != nil && strings.Contains(berr.Error(), errLegacySteerInterrupted.Error()))
		if interrupted && steerInterrupts < 2 {
			steerInterrupts++
			iter--
			continue
		}
		if bundle.BudgetHit != "" {
			budgetHit, lastError, lastDetail = bundle.BudgetHit, bundle.Failure.Summary, bundle.Failure.Detail
			if len(bundle.Files)+len(bundle.DeletedFiles) == 0 {
				lastBundle, lastVerdict, diffStat, diffPatch = bundle, nil, "", ""
				break
			}
		} else if bundle.Interrupted || berr != nil || bundle.Failure != nil {
			ee := bundle.Failure
			if ee == nil {
				if berr == nil {
					berr = context.Canceled
				}
				ee = engine.ClassifyError(berr, 0)
			}
			lastError, lastDetail = ee.Summary, ee.Detail
			if bundle.BudgetStopped {
				break
			}
			if reliableJournal && bundle.Failure != nil && ee.Code != engine.ErrCodeCancelled {
				failedModels[strings.ToLower(activeModel)] = true
				next, err := runStepJSON(runStep, fmt.Sprintf("failover_model_%d", attempt), func(sctx context.Context) (string, error) {
					if failovers >= maxModelFailovers {
						return "", nil
					}
					return m.nextConfiguredModel(sctx, in.ProjectID, activeRole, activeModel, failedModels, true), nil
				})
				if err != nil {
					runSpan.End(err)
					return nil, err
				}
				if next == "" {
					break
				}
				failovers++
				nextModel = next
				iter--
				continue
			}
			if !reliableJournal && !legacyJournal && (ee.RefusedModel() || ee.Code == engine.ErrCodeTimeout) {
				if next, _ := runStepJSON(runStep, fmt.Sprintf("refused_model_%d", attempt), func(sctx context.Context) (string, error) {
					return m.nextConfiguredModel(sctx, in.ProjectID, activeRole, activeModel, failedModels, false), nil
				}); next != "" {
					failedModels[strings.ToLower(activeModel)], nextModel = true, next
					iter--
					continue
				}
				break
			}
			tripped, _ := breaker.Record(lastError, "")
			stop := ee.Code == engine.ErrCodeCancelled
			if legacyJournal {
				stop = !ee.Retryable && (stop || ee.Code == engine.ErrCodeAuthExpired || ee.Code == engine.ErrCodeInvalidRequest)
			}
			if tripped || stop {
				loopBroken = true
				break
			}
			continue
		}
		lastBundle = bundle
		if lastBundle.TokensPerSec > 0 {
			lastTokSec = lastBundle.TokensPerSec
		}
		if lastBundle.TTFTMs > 0 {
			lastTTFTMs = lastBundle.TTFTMs
		}

		if lastBundle.PublishRejection != "" && budgetHit == "" {
			// A publish rejection is fixable in the same checkout. Feed it back
			// like failing sensors instead of discarding the agent's work.
			lastVerdict, diffStat, diffPatch = nil, "", lastBundle.DiffPatch
			lastError, lastDetail = "Forge cannot publish the change.", lastBundle.PublishRejection
			repairFeedback = "Forge cannot publish the change. Fix these files in the same checkout:\n" + lastBundle.PublishRejection
			if tripped, _ := breaker.Record(lastError, lastBundle.PublishRejection); tripped && iter > 1 {
				loopBroken = true
				break
			}
			continue
		}
		if legacyJournal && len(lastBundle.Sensors) > 0 && len(in.Sensors) == 0 {
			sensors = lastBundle.Sensors
		}
		verifySeq := nextSeq()
		sr, serr := runStepJSON(runStep, fmt.Sprintf("write_and_verify_%d", iter), func(sctx context.Context) (sensorStepResult, error) {
			files := lastBundle.changedPaths()
			var activeSensors []brain.SensorSpec
			if useAgent {
				activeSensors = m.agentSensors(sctx, sensors, handle, agent.Base)
			} else {
				activeSensors = m.workerSensors(sctx, sensors, handle, lastBundle.Files)
			}
			heading := fmt.Sprintf("Writing %d files and running %d sensor(s)", len(files), len(activeSensors))
			if useAgent {
				heading = fmt.Sprintf("Verifying %d changed files with %d sensor(s)", len(files), len(activeSensors))
			}
			st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, verifySeq, fmt.Sprintf("write_and_verify_%d", iter), "verify", activeRole, activeModel, activeReason, heading)
			if !useAgent {
				var onWrite func(string)
				if m.XRay != nil {
					onWrite = func(path string) { _ = m.XRay.RecordFile(sctx, "chg-"+in.RunID, in.RunID, path, "write") }
				}
				// Restore the pinned base so the sensors see only the files of this attempt.
				if err := m.restoreWorkerBase(sctx, handle, in.ProjectID, repo, sandboxWritten); err != nil {
					m.finishVisibleStep(sctx, st, false, "Failed restoring the Space code into the sandbox", files, "", err.Error(), 0)
					return sensorStepResult{}, err
				}
				if err := m.writeFilesToSandbox(sctx, handle, lastBundle.Files, onWrite); err != nil {
					if err := m.runStopError(sctx, in.RunID); err != nil {
						return sensorStepResult{}, err
					}
					if repo.Cloned {
						m.finishVisibleStep(sctx, st, false, "Failed writing files into the pinned clone", files, "", err.Error(), 0)
						return sensorStepResult{}, err
					}
					if recreated, cerr := m.Runtime.Create(sctx, runtime.SandboxSpec{
						RunID: fmt.Sprintf("%s-r%d", in.RunID, iter), ProjectID: in.ProjectID, Namespace: m.Namespace, Image: m.WorkerImage, MaxWallSec: int64(in.Budget.MaxWallSec),
					}); cerr == nil {
						handle = recreated
						if in.BaseCommit != "" {
							err = m.installForgeTree(sctx, handle, in.ProjectID, in.BaseCommit)
						} else {
							err = nil
						}
						if err == nil {
							err = m.writeFilesToSandbox(sctx, handle, lastBundle.Files, onWrite)
						}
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
			}
			verdicts, ok, tail := m.verifyWorkerChange(sctx, in, handle, st, files, activeSensors)
			dStat, dPatch := "", lastBundle.DiffPatch
			if !useAgent && (repo.Cloned || (!reliableJournal && in.RepoURL != "")) {
				const codeOnly = ` -- . ':(exclude,glob)**/FORGE_CHANGE.md' ':(exclude,glob)**/FORGE_REVIEW.md' ':(exclude).pantheon'`
				_, _ = m.execSh(sctx, handle, 15*time.Second, "git -c safe.directory='*' add -N"+codeOnly)
				stRes, _ := m.execSh(sctx, handle, 15*time.Second, "git -c safe.directory='*' diff --stat"+codeOnly)
				ptRes, _ := m.execSh(sctx, handle, 15*time.Second, "git -c safe.directory='*' diff"+codeOnly+" | head -c 32768")
				dStat, dPatch = strings.TrimSpace(stRes.Stdout), ptRes.Stdout
			}
			m.finishWorkerVerification(sctx, st, ok, verdicts, files, tail)
			return sensorStepResult{OK: ok, Verdicts: verdicts, DiffStat: dStat, DiffPatch: dPatch}, nil
		})
		if serr != nil {
			if errors.Is(serr, errWallBudgetExceeded) {
				return nil, serr
			}
			if isRunStopError(serr) {
				runSpan.End(serr)
				return nil, serr
			}
			if budgetHit != "" {
				lastDetail = redact.RedactText(serr.Error())
				break
			}
			lastError = serr.Error()
			if tripped, _ := breaker.Record(lastError, ""); tripped && (!reliableJournal || iter > 1) {
				loopBroken = true
				break
			}
			continue
		}
		sandboxWritten = lastBundle.Files
		lastVerdict, diffStat, diffPatch = sr.Verdicts, sr.DiffStat, sr.DiffPatch
		var errParts []string
		for _, v := range sr.Verdicts {
			if !v.Passed {
				errParts = append(errParts, fmt.Sprintf("%s (exit %d): %s", v.Name, v.ExitCode, v.Output))
			}
		}
		if budgetHit != "" {
			// No repair turn is left. A stopped change succeeds only when a
			// sensor really passed, none failed and Forge can publish every file.
			allPassed = sr.OK && lastBundle.PublishRejection == "" &&
				slices.ContainsFunc(sr.Verdicts, func(v brain.SensorVerdict) bool { return v.Passed && v.Status != "skipped" })
			if len(errParts) > 0 {
				lastDetail = strings.Join(errParts, "\n")
			}
			break
		}
		if sr.OK {
			allPassed = true
			break
		}
		lastError, lastDetail = "Verification sensors failed.", strings.Join(errParts, "\n")
		if legacyJournal {
			lastError = lastDetail
		} else if reliableJournal {
			repairFeedback = lastDetail
		}
		if tripped, _ := breaker.Record(lastError, strings.Join(lastBundle.changedPaths(), ",")); tripped && (!reliableJournal || iter > 1) {
			loopBroken = true
			break
		}
	}

	if !reliableJournal {
		if err := m.runStopError(ctx, in.RunID); err != nil {
			runSpan.End(err)
			return nil, err
		}
	}
	finSeq := nextSeq()
	finalVerdict, finishErr := runStepJSON(runStep, "finalize_and_emit_card", func(sctx context.Context) (brain.RunVerdict, error) {
		st := m.beginVisibleStep(sctx, in.RunID, in.ProjectID, finSeq, "finalize_and_emit_card", "finish", activeRole, activeModel, activeReason, "Saving the build result")
		run, err := m.getWorkflowRun(sctx, in.RunID)
		if err != nil {
			return brain.RunVerdict{}, err
		}
		var artID string
		var outputArtifacts []brain.Artifact
		if finalizedRunVerdict(run) {
			artID, outputArtifacts = run.Verdict.ArtifactID, run.Verdict.OutputArtifacts
		} else {
			outputArtifacts, err = m.collectSandboxOutputs(sctx, handle, in.ProjectID, in.RunID)
			if err != nil {
				return brain.RunVerdict{}, err
			}
		}
		if !finalizedRunVerdict(run) && len(lastBundle.Files)+len(lastBundle.DeletedFiles) > 0 {
			artifact := map[string]any{
				"run_id": in.RunID, "project_id": in.ProjectID, "repo_url": in.RepoURL, "branch": in.Branch,
				"summary": lastBundle.Summary, "diff_stat": diffStat, "diff_patch": diffPatch, "files": lastBundle.Files, "sensors": lastVerdict,
			}
			if len(lastBundle.DeletedFiles) > 0 {
				artifact["deleted_files"] = lastBundle.DeletedFiles
			}
			bundleDump, _ := json.MarshalIndent(artifact, "", "  ")
			art, err := m.Brain.Store.SaveRunOutputArtifact(sctx, in.ProjectID, in.RunID, "bundle", in.ProjectID+"-bundle.json", "application/json", bundleDump)
			if err != nil {
				return brain.RunVerdict{}, err
			}
			artID = art.ID
		}
		summary := verifiedBuildSummary(lastBundle.Summary, len(lastBundle.Files)+len(lastBundle.DeletedFiles), lastVerdict)
		if budgetHit != "" {
			summary = budgetStopSummary(budgetHit, agentTurnLimit(in)) + " Verification passed."
		}
		if !allPassed {
			summary = firstNonEmpty(lastError, "Pantheon could not finish this build.")
		}
		verdict := brain.RunVerdict{
			Success: allPassed, Summary: summary, ArtifactID: artID, OutputArtifacts: outputArtifacts,
			FilesCreated: mapKeys(lastBundle.Files), Sensors: lastVerdict, LoopBroken: loopBroken, BudgetHit: budgetHit,
			PublishRejection: lastBundle.PublishRejection,
		}
		if !allPassed {
			verdict.Error, verdict.Detail = summary, lastDetail
			activeSensors := in.Sensors
			if len(verdict.Sensors) == 0 {
				if len(activeSensors) == 0 {
					activeSensors = runtime.DetectWorkspaceAutoSensors(sctx, m.Runtime, handle, lastBundle.Files)
				}
				for _, sensor := range activeSensors {
					verdict.Sensors = append(verdict.Sensors, brain.SensorVerdict{Name: sensor.Name, Status: "skipped", Reason: "Generation did not produce files to verify."})
				}
			}
		}
		inFinal := in
		inFinal.Role, inFinal.Model, inFinal.RouteReason = activeRole, activeModel, activeReason
		u := runUsage{
			InputTokens: totalIn, CachedTokens: totalCached, OutputTokens: totalOut,
			CostUSD:      router.EstimateCostUSD(activeModel, totalIn, totalCached, totalOut),
			ListValueUSD: router.EstimateListCostUSD(activeModel, totalIn, totalCached, totalOut),
			TokensPerSec: lastTokSec, TTFTMs: lastTTFTMs,
		}
		m.finishVisibleStep(sctx, st, allPassed, summary, nil, "", "", 0)
		cardID, err := m.finalizeRun(sctx, inFinal, finSeq, diffStat, diffPatch, lastBundle.Files, lastBundle.DeletedFiles, u, &verdict)
		if err != nil {
			return brain.RunVerdict{}, err
		}
		if in.RequestAudit && cardID != "" {
			_, _, _ = m.AuditInboxCard(sctx, cardID)
		}
		return verdict, nil
	})
	if finishErr != nil {
		runSpan.End(finishErr)
		return nil, finishErr
	}
	destroySandbox()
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
		"steps", finSeq,
		"duration_ms", time.Since(runStart).Milliseconds(),
	)
	runSpan.SetAttr("status", finalStatus)
	runSpan.End(nil)
	return &finalVerdict, nil
}

func (m *Manager) verifyWorkerChange(sctx context.Context, in RunInput, handle runtime.SandboxHandle, st *brain.RunStep, files []string, activeSensors []brain.SensorSpec) ([]brain.SensorVerdict, bool, string) {
	var verdicts []brain.SensorVerdict
	if len(activeSensors) == 0 {
		verdicts = skippedWorkerSensors()
	}
	ok := true
	var liveOut strings.Builder
	for idx, sensor := range activeSensors {
		m.progressVisibleStep(sctx, st, fmt.Sprintf("Running sensor %d/%d: %s", idx+1, len(activeSensors), sensor.Name), files, liveOut.String(), "")
		sensorCtx, span := telemetry.StartSpan(sctx, "worker.sensor", map[string]any{"sensor": sensor.Name})
		sv, sok := runtime.RunSensors(sensorCtx, m.Runtime, handle, []brain.SensorSpec{sensor})
		span.SetAttr("passed", sok)
		if sok {
			span.End(nil)
		} else {
			span.End(fmt.Errorf("Sensor failed"))
		}
		verdicts = append(verdicts, sv...)
		if !sok {
			ok = false
		}
		for _, v := range sv {
			fmt.Fprintf(&liveOut, "[%s] %s (%dms)\n%s\n", formatSensorStatus(v), v.Name, v.DurationMs, strings.TrimSpace(v.Output))
			if m.XRay != nil {
				if v.ExitCode == 126 {
					_ = m.XRay.RecordBlocked(sctx, "chg-"+in.RunID, in.RunID, "worker", v.Name, v.Name, v.Output)
				} else if !v.StartedAt.IsZero() && len(sensor.Command) > 0 {
					_ = m.XRay.RecordExecAt(sctx, "chg-"+in.RunID, in.RunID, sensor.Command[0], firstNonEmpty(sensor.Workdir, handle.WorkDir), fmt.Sprintf("%s exit=%d duration_ms=%d", v.Name, v.ExitCode, v.DurationMs), v.StartedAt)
				}
			}
		}
		m.progressVisibleStep(sctx, st, fmt.Sprintf("Finished sensor %d/%d: %s", idx+1, len(activeSensors), sensor.Name), files, liveOut.String(), "")
	}
	var outParts []string
	for _, v := range verdicts {
		outParts = append(outParts, fmt.Sprintf("[%s] %s (%dms)\n%s", formatSensorStatus(v), v.Name, v.DurationMs, strings.TrimSpace(v.Output)))
	}
	return verdicts, ok, strings.Join(outParts, "\n")
}

func (m *Manager) finishWorkerVerification(ctx context.Context, st *brain.RunStep, ok bool, verdicts []brain.SensorVerdict, files []string, tail string) {
	if ok {
		m.finishVisibleStep(ctx, st, true, summarizeSensors(verdicts), files, tail, "", 0)
	} else {
		m.finishVisibleStep(ctx, st, false, "Verification sensor(s) failed", files, "", tail, 0)
	}
}

func (m *Manager) collectSandboxOutputs(ctx context.Context, handle runtime.SandboxHandle, projectID, runID string) ([]brain.Artifact, error) {
	outDir := filepath.Join(handle.WorkDir, ".pantheon", "outputs")
	listRes, lerr := m.execSh(ctx, handle, 15*time.Second, fmt.Sprintf("test -d %q && find %q -maxdepth 2 -type f | sort || true", outDir, outDir))
	if lerr != nil {
		return nil, nil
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
		slot := "file:" + strings.TrimPrefix(fpath, outDir+string(filepath.Separator))
		art, err := m.Brain.Store.SaveRunOutputArtifact(ctx, projectID, runID, slot, fname, ctype, rawData)
		if err != nil {
			return nil, err
		}
		out = append(out, *art)
	}
	return out, nil
}

func (m *Manager) getWorkflowRun(ctx context.Context, id string) (*brain.Run, error) {
	run, err := m.Brain.Store.GetRun(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errRunGone
	}
	return run, err
}

func finalizedRunVerdict(run *brain.Run) bool {
	return run.Verdict != nil && (run.Status == "succeeded" || run.Status == "failed")
}

// Finalization advances the run and change, then delivers or queues review.
// Each write can already be committed when Restate retries the step.
func (m *Manager) finalizeRun(ctx context.Context, in RunInput, steps int, diffStat, diffPatch string, bundleFiles map[string]string, deletedFiles []string, u runUsage, verdict *brain.RunVerdict) (string, error) {
	run, err := m.getWorkflowRun(ctx, in.RunID)
	if err != nil {
		return "", err
	}
	if run.Status == "cancelled" || run.Status == "timed_out" {
		return "", context.Canceled
	}
	if finalizedRunVerdict(run) {
		*verdict = *run.Verdict
	} else {
		if !verdict.Success {
			verdict.Error = redact.RedactText(firstNonEmpty(verdict.Error, verdict.Summary, "Pantheon could not finish this build."))
		}
		now, status := time.Now().UTC(), "failed"
		if verdict.Success {
			status = "succeeded"
		}
		run.Role, run.Model, run.RouteReason, run.Status, run.Steps = in.Role, in.Model, in.RouteReason, status, steps
		run.InputTokens, run.CachedTokens, run.OutputTokens, run.CostUSD = u.InputTokens, u.CachedTokens, u.OutputTokens, u.CostUSD
		run.Verdict, run.FinishedAt, run.StatusChangedAt = verdict, &now, &now
		if !verdict.Success {
			run.StatusReason, run.StatusActor = verdict.Summary, "system"
		}
		if err := m.Brain.Store.FinalizeRun(ctx, run); err != nil {
			if errors.Is(err, brain.ErrStateChanged) {
				if stopErr := m.runStopError(ctx, in.RunID); stopErr != nil {
					return "", stopErr
				}
			}
			return "", err
		}
		m.recordModelTelemetry(ctx, in.Role, in.Model, verdict.Success, steps, u.InputTokens, u.CachedTokens, u.OutputTokens, u.TokensPerSec, u.TTFTMs)
	}

	ch, err := m.finalizeForgeChange(ctx, in, diffPatch, bundleFiles, deletedFiles, verdict)
	if err != nil {
		return "", err
	}
	project, err := m.Brain.Store.GetProject(ctx, in.ProjectID)
	if err != nil {
		return "", err
	}
	if in.RaceArm {
		return "", nil
	}
	cardID := ""
	next := "Inspect the failed draft or retry the build."
	state := "failed"
	reason := firstNonEmpty(ch.StatusReason, verdict.Error, verdict.Summary)
	if !verdict.Success && verdict.PublishRejection == "" && verdict.BudgetHit == "" {
		var failed []string
		for _, sensor := range verdict.Sensors {
			if sensor.Status == "failed" && sensor.Name != "" {
				failed = append(failed, sensor.Name)
			}
		}
		if len(failed) > 0 {
			reason = "Verification failed for " + strings.Join(failed, ", ")
		}
	}
	if verdict.Success {
		state, reason = "ready", ""
		next = "Review and land the change in Forge."
		if project.Delivery == brain.DeliveryAuto || in.CIRepairOf != "" {
			if in.RequestAudit && ch.Status == brain.ForgeStatusReady {
				_, _, _ = m.auditBuild(ctx, &brain.Task{ProjectID: in.ProjectID, Title: ch.Title, Card: &brain.InboxCard{
					RunID: in.RunID, Model: in.Model, Summary: verdict.Summary, ArtifactID: verdict.ArtifactID, DiffSummary: diffStat, Body: ch.DiffText,
				}})
			}
			ch, reason, err = m.deliverChange(ctx, ch, in)
			if err != nil {
				return "", err
			}
			if reason != "" {
				state = "failed"
				next = "Inspect the draft to see why it could not be delivered."
			} else if ch.Status == brain.ForgeStatusLanded {
				state = "delivered"
				next = "View or undo the delivered change in history."
			}
		}
	}
	diffSummary := diffStat
	if diffSummary == "" && (len(ch.Files)+len(ch.DeletedFiles) > 0 || ch.Additions+ch.Deletions > 0) {
		diffSummary = ch.DiffStat()
	}
	if project.Delivery == brain.DeliveryReview && in.CIRepairOf == "" && ch.Status == brain.ForgeStatusReady {
		cardTask := newInboxTask(in.ProjectID, firstNonEmpty(in.Title, "Change ready for Forge: "+in.ProjectID), verdict.Summary, brain.TaskKindHumanGate, 15, &brain.InboxCard{
			Summary: verdict.Summary, FilesCreated: verdict.FilesCreated, RunID: in.RunID,
			ArtifactID: verdict.ArtifactID, Artifacts: verdict.OutputArtifacts, DiffSummary: diffSummary,
			Role: in.Role, Model: in.Model, RouteReason: in.RouteReason, Sensors: verdict.Sensors,
			Options: []brain.CardOption{{Key: "approve", Label: "Land", Style: "primary"}, {Key: "iterate", Label: "Retry", Style: "secondary"}, {Key: "park", Label: "Decline", Style: "secondary"}},
		})
		cardTask.ID, cardTask.ClaimedByRunID = "review-"+in.RunID, in.RunID
		if err := m.Brain.Store.CreateForgeDecisionTask(ctx, ch.ID, cardTask); err == nil {
			cardID = cardTask.ID
		} else if !errors.Is(err, brain.ErrStateChanged) {
			return "", err
		}
	}
	if err := m.recordRunOutcome(ctx, in, ch, state, diffSummary, reason); err != nil {
		return "", err
	}
	if verdict.Success {
		if err := m.Brain.Store.UpdateProjectStage(ctx, in.ProjectID, brain.StageShipping, ""); err != nil {
			return "", err
		}
		m.retainVerifiedClaim(ctx, in.ProjectID, verdict)
	}
	m.RefreshProjectResume(ctx, in.ProjectID, firstNonEmpty(reason, summarizeSensors(verdict.Sensors)), verdict.ArtifactID, next)
	m.emit("RUN_FINISHED", map[string]any{"run_id": in.RunID, "project_id": in.ProjectID, "role": in.Role, "model": in.Model, "route_reason": in.RouteReason, "success": verdict.Success, "artifact_id": verdict.ArtifactID, "card_id": cardID})
	if cardID != "" {
		m.emit("INBOX_UPDATED", map[string]any{"task_id": cardID, "project_id": in.ProjectID})
	}
	m.notifyAsync(ch.QualifiedDisplayID()+": "+ch.Title, firstNonEmpty(reason, verdict.Summary))
	return cardID, nil
}

func (m *Manager) finalizeForgeChange(ctx context.Context, in RunInput, diffPatch string, bundleFiles map[string]string, deletedFiles []string, verdict *brain.RunVerdict) (*brain.ForgeChange, error) {
	ch, err := m.Brain.Store.GetForgeChangeByRun(ctx, in.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		ch = &brain.ForgeChange{
			ID:       "chg-" + in.RunID,
			SpaceID:  in.ProjectID,
			ChangeID: strings.ToLower(in.RunID[:min(12, len(in.RunID))]),
			RunID:    in.RunID,
			Title:    forge.SanitizeChangeTitle(firstNonEmpty(in.Title, in.Brief), "Worker change for "+in.ProjectID),
			Brief:    in.Brief,
		}
	} else if err != nil {
		return nil, err
	} else if ch.Status != brain.ForgeStatusForging {
		return ch, nil
	}
	if in.BaseCommit != "" {
		ch.ParentIDs = []string{in.BaseCommit}
	}
	ch.Summary = verdict.Summary
	changedAt := time.Now().UTC()
	ch.Status, ch.StatusChangedAt = brain.ForgeStatusReady, &changedAt
	if !verdict.Success {
		ch.Status, ch.StatusReason, ch.StatusActor = brain.ForgeStatusFailed, firstNonEmpty(verdict.Error, verdict.Summary), "system"
		if verdict.PublishRejection != "" {
			ch.StatusReason = strings.TrimRight(verdict.Summary, ".") + " and " + verdict.PublishRejection
		}
	}
	if len(bundleFiles)+len(deletedFiles) > 0 {
		ch.Files, ch.DeletedFiles = maps.Clone(bundleFiles), slices.Clone(deletedFiles)
		paths := append(mapKeys(bundleFiles), deletedFiles...)
		var before map[string]string
		if m.Forge != nil {
			var headFiles map[string]string
			var ferr error
			if in.BaseCommit != "" {
				headFiles, ferr = m.Forge.ReadCommitPaths(ctx, in.ProjectID, in.BaseCommit, paths)
			} else {
				headFiles, ferr = m.Forge.ReadHeadFiles(ctx, in.ProjectID)
			}
			if ferr == nil {
				before = make(map[string]string, len(paths))
				for _, k := range paths {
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
		if in.Mode == serverconfig.WorkerModeAgent && diffPatch != "" {
			ch.DiffText = diffPatch
		}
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
	if err := m.Brain.Store.SaveForgeChange(ctx, ch, brain.ForgeStatusForging); err != nil {
		return nil, err
	}
	return ch, nil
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
	// A stop note describes the run, not the work, so it stays out of the claim.
	if summaryClean != "" && verdict.BudgetHit == "" && !strings.HasPrefix(summaryClean, "Verified worker build for ") {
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

func (m *Manager) generateProjectFilesStream(ctx context.Context, h runtime.SandboxHandle, in RunInput, repo workerCheckout, previousError string, steers []string, onEvent func(engine.StreamEvent)) (*generatedBundle, error) {
	sysPrompt := `You are a senior Go software engineer inside an isolated build sandbox.
Return only a single raw JSON object with the keys "summary" and "files". The summary describes the code changes in one sentence. The files object maps paths relative to the repository root to the complete new content of each file.
Return only product files you changed. Do not write Forge review drafts or files under .pantheon. Do not describe verification or landing status.`
	if repo.Existing {
		sysPrompt += `
This repository already exists. Edit only what the brief needs and use the exact paths in the repository outline. Never emit go.mod or go.sum unless the brief requires dependency changes. Preserve the existing module declaration.`
		if repo.ModulePath != "" {
			sysPrompt += "\nThe repository's Go module path is " + repo.ModulePath + "."
		}
	} else {
		sysPrompt += `
For example, a new empty Space can use {"summary":"Add the Go entry point","files":{"go.mod":"module example.com/app\n\ngo 1.24\n","main.go":"package main\n\nfunc main() {}\n"}}.
The sandbox has Go and the pure Go SQLite module modernc.org/sqlite v1.64.0 pre-cached. If using SQLite, require that version in go.mod and use the driver name sqlite without CGO.`
	}

	var up strings.Builder
	fmt.Fprintf(&up, "Project: %s\nBrief: %s\n", in.ProjectID, in.Brief)
	if symCtx := forge.BuildSymbolContext(ctx, m.Brain.Store, in.ProjectID, in.Brief, 12); symCtx != "" {
		fmt.Fprintf(&up, "\nIndexed Space symbols (SCIP/AST):\n%s\n", symCtx)
	}
	if repo.Outline != "" {
		fmt.Fprintf(&up, "\nRepository context:\n%s\n", repo.Outline)
	}
	if len(steers) > 0 {
		up.WriteString("\nHigh-priority live operator steering instructions (must be followed):\n")
		for i, s := range steers {
			fmt.Fprintf(&up, "%d. %s\n", i+1, s)
		}
	}
	if previousError != "" {
		fmt.Fprintf(&up, "\nThe previous attempt failed. Use this information to address the cause:\n%s\n", previousError)
	}
	comp, err := m.completeForWorkflowStream(ctx, in.Model, in.Role, sysPrompt, up.String(), onEvent)
	var bundle generatedBundle
	if comp != nil {
		bundle.InputTokens, bundle.CachedTokens, bundle.OutputTokens, bundle.TokensPerSec, bundle.TTFTMs = comp.InputTokens, comp.CachedTokens, comp.OutputTokens, comp.TokensPerSec, comp.TTFTMs
	}
	if err != nil {
		return &bundle, err
	}
	var generated struct {
		Summary string             `json:"summary"`
		Files   map[string]string  `json:"files"`
		Sensors []brain.SensorSpec `json:"sensors,omitempty"`
	}
	if err := json.Unmarshal([]byte(extractJSONObject(comp.Text)), &generated); err != nil {
		return &bundle, fmt.Errorf("%w: %w", errInvalidBundle, err)
	}
	bundle.Summary, bundle.Files, bundle.Sensors = generated.Summary, generated.Files, generated.Sensors
	files := make(map[string]string, len(bundle.Files))
	for p, content := range bundle.Files {
		path, ok := forge.ProductPath(p)
		if !ok {
			continue
		}
		if _, exists := files[path]; exists {
			return &bundle, fmt.Errorf("%w: two entries target %q", errInvalidBundle, path)
		}
		files[path] = content
	}
	bundle.Files = files
	if repo.Commit != "" {
		base, err := m.readWorkerBase(ctx, h, in.ProjectID, repo, mapKeys(bundle.Files))
		if err != nil {
			return &bundle, err
		}
		if in.JournalVersion >= reliabilityJournalVersion {
			if err := validateProtectedPaths(in.Brief, base, bundle.Files); err != nil {
				return &bundle, err
			}
		}
		for path, generated := range bundle.Files {
			if prior, exists := base[path]; exists && generated == prior {
				delete(bundle.Files, path)
			}
		}
	}
	if len(bundle.Files) == 0 {
		return &bundle, errNoChangedFiles
	}
	var rejections []string
	for _, path := range mapKeys(bundle.Files) {
		content := bundle.Files[path]
		if err := agentPublishCheck(path, content); err != nil {
			rejections = append(rejections, err.Error())
			if forge.IsSecretPath(path) {
				delete(bundle.Files, path)
			} else {
				bundle.Files[path] = redact.RedactText(content)
			}
		}
	}
	bundle.PublishRejection = strings.Join(rejections, "\n")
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

func mapKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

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
