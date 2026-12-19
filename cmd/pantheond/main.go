package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/ssh"
	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/fabric"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/notify"
	"github.com/janpuc/pantheon/internal/protocol"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/sandboxsec"
	"github.com/janpuc/pantheon/internal/serverconfig"
	"github.com/janpuc/pantheon/internal/sshserver"
	"github.com/janpuc/pantheon/internal/telemetry"
	"github.com/janpuc/pantheon/internal/tui"
	"github.com/janpuc/pantheon/internal/usage"
	"github.com/janpuc/pantheon/internal/workflow"
	"github.com/janpuc/pantheon/web"
	"github.com/prometheus/client_golang/prometheus"
)

var version = "v0.1.0"

// roleLLMCaller bridges Code Mode llm.query / llm.map calls to the Tank Router. API models go
// through the APIAdapter and sub/ models through the subscription engine registry. After a
// failure the next model of the role policy answers, at most three models per query.
type roleLLMCaller struct {
	router  *router.Router
	api     *engine.APIAdapter
	engines *engine.Registry
}

const roleLLMSystemPrompt = "Respond concisely and accurately based strictly on the provided input."

func (r *roleLLMCaller) Query(ctx context.Context, role, prompt, text string) (string, error) {
	var rt router.Role
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "chat":
		rt = router.RoleChat
	case "deep":
		rt = router.RoleDeep
	case "smart", "builder", "code":
		rt = router.RoleCode
	default:
		// RLM llm.map and fast queries default to RoleFast (cloud flash first, local fallback).
		rt = router.RoleFast
	}
	userMsg := prompt
	if strings.TrimSpace(text) != "" {
		userMsg = prompt + "\n\nInput:\n" + text
	}
	candidates := []string{r.router.ResolveRole(ctx, rt, "", "", "").Model}
	if policies, err := r.router.EffectivePolicies(ctx, ""); err == nil {
		for _, p := range policies {
			if p.Role == rt && p.Enabled {
				candidates = append(candidates, p.PrimaryModel)
				candidates = append(candidates, p.Fallbacks...)
			}
		}
	}
	tried := map[string]bool{}
	var lastErr error
	for _, model := range candidates {
		key := strings.ToLower(strings.TrimSpace(model))
		if key == "" || tried[key] {
			continue
		}
		if len(tried) == 3 {
			break
		}
		tried[key] = true
		out, err := r.complete(ctx, rt, model, userMsg)
		if err == nil {
			return out, nil
		}
		if ctx.Err() != nil {
			return "", err
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no model is available for role %s", rt)
	}
	return "", lastErr
}

// Ask answers with one exact model and does not fall back, so a comparison is honest.
func (r *roleLLMCaller) Ask(ctx context.Context, model, prompt, text string) (string, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return "", fmt.Errorf("llm.ask needs a model")
	}
	userMsg := prompt
	if strings.TrimSpace(text) != "" {
		userMsg = prompt + "\n\nInput:\n" + text
	}
	return r.complete(ctx, router.RoleChat, model, userMsg)
}

func (r *roleLLMCaller) complete(ctx context.Context, rt router.Role, model, userMsg string) (string, error) {
	if strings.HasPrefix(strings.ToLower(model), "sub/") {
		if r.engines == nil {
			return "", fmt.Errorf("subscription engines are not ready for %s", model)
		}
		name, _, _ := engine.ResolveSubModel(model)
		adapter, err := r.engines.Get(name)
		if err != nil {
			return "", err
		}
		res, err := adapter.RunTurn(ctx, engine.TurnRequest{
			Model: model, Role: string(rt), SystemPrompt: roleLLMSystemPrompt, UserPrompt: userMsg, DisableTools: true,
		}, func(engine.StreamEvent) {})
		if err != nil {
			return "", err
		}
		return res.Text, nil
	}
	return r.api.Complete(ctx, model, roleLLMSystemPrompt, userMsg)
}

type workflowRunStarter struct {
	wf *workflow.Manager
}

func (w *workflowRunStarter) StartRun(ctx context.Context, projectID, prompt, repoURL string, budget brain.RunBudget) (*brain.Run, error) {
	return w.wf.StartRun(ctx, workflow.RunInput{
		ProjectID: projectID,
		Brief:     prompt,
		RepoURL:   repoURL,
		Budget:    budget,
		Origin:    codemode.RunOriginFromContext(ctx),
	})
}

func (w *workflowRunStarter) StartForkRun(ctx context.Context, req codemode.ForkRunRequest) (*brain.Run, error) {
	in := workflow.RunInput{
		ProjectID:      req.ProjectID,
		Brief:          req.Prompt,
		RepoURL:        req.RepoURL,
		Budget:         req.Budget,
		Origin:         codemode.RunOriginFromContext(ctx),
		ParentID:       req.ParentRunID,
		MCPRoutePolicy: req.MCPRoutePolicy,
	}
	if req.InheritedPurpose != "" {
		in.Purpose = req.InheritedPurpose
	}
	return w.wf.StartRun(ctx, in)
}

func (w *workflowRunStarter) CancelRun(ctx context.Context, runID, reason string) (*brain.Run, error) {
	return w.wf.CancelRun(ctx, runID, reason)
}

type workflowPlayAdapter struct {
	wf *workflow.Manager
}

func (a *workflowPlayAdapter) StartSketch(ctx context.Context, in codemode.SketchInput) (any, error) {
	return a.wf.StartSketch(ctx, workflow.SketchInput{Prompt: in.Prompt, Model: in.Model, Kind: in.Kind})
}

func (a *workflowPlayAdapter) PromoteSketch(ctx context.Context, sketchID string, in codemode.PromoteSketchInput) (any, error) {
	return a.wf.PromoteSketch(ctx, sketchID, workflow.PromoteSketchInput{
		SpaceID: in.SpaceID, Name: in.Name, Stage: brain.ProjectStage(in.Stage),
	})
}

func (a *workflowPlayAdapter) StartArena(ctx context.Context, in codemode.ArenaInput) (any, error) {
	return a.wf.StartArena(ctx, workflow.ArenaInput{
		SpaceID: in.SpaceID, Prompt: in.Prompt, Models: in.Models, Count: in.Count,
	})
}

func (a *workflowPlayAdapter) PickArena(ctx context.Context, arenaID string, in codemode.ArenaPickInput) (any, error) {
	return a.wf.PickArena(ctx, arenaID, workflow.ArenaPickInput{
		WinnerAgentID: in.WinnerAgentID, RemixPrompt: in.RemixPrompt, SourceAgentIDs: in.SourceAgentIDs,
	})
}

type workflowFlowAdapter struct {
	wf *workflow.Manager
}

func (a *workflowFlowAdapter) StartOvernightCook(ctx context.Context, in codemode.CookInput) (any, error) {
	return a.wf.StartOvernightCook(ctx, workflow.CookInput{
		SpaceID: in.SpaceID, Goal: in.Goal, UntilAt: in.UntilAt, MaxPoolUsedPct: in.MaxPoolUsedPct, MaxRuns: in.MaxRuns,
	})
}

func (a *workflowFlowAdapter) MakeSpaceLive(ctx context.Context, in codemode.MakeLiveInput) (any, error) {
	return a.wf.MakeSpaceLive(ctx, workflow.MakeLiveInput{
		SpaceID: in.SpaceID, Slug: in.Slug, DryRun: in.DryRun,
	})
}

func main() {
	for _, arg := range os.Args[1:] {
		if arg == "--dump-openapi" || arg == "-dump-openapi" {
			srv := &protocol.Server{Version: version}
			_ = srv.Handler()
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(srv.BuildOpenAPISpec()); err != nil {
				fmt.Fprintf(os.Stderr, "dump openapi: %v\n", err)
				os.Exit(1)
			}
			return
		}
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	listenAddr := envOr("PANTHEON_LISTEN_ADDR", ":8080")
	restateListenAddr := envOr("PANTHEON_RESTATE_LISTEN_ADDR", ":9080")
	dbDriver := brain.Driver(envOr("PANTHEON_DB_DRIVER", "sqlite"))
	podNamespace := envOr("POD_NAMESPACE", "pantheon")
	llmURL := envTrim("PANTHEON_LLM_URL")
	gatewayKey := os.Getenv("PANTHEON_GATEWAY_API_KEY")
	configPath := os.Getenv("PANTHEON_CONFIG")

	srvCfg, cfgErr := serverconfig.Load(configPath)
	if cfgErr != nil {
		logger.Warn("failed to load PANTHEON_CONFIG", "path", configPath, "err", cfgErr)
		srvCfg = serverconfig.ApplyEnv(serverconfig.Config{}, os.Getenv)
	}

	restateAdmin := os.Getenv("PANTHEON_RESTATE_ADMIN_URL")
	workerNS := envOr("PANTHEON_WORKER_NAMESPACE", envOr("POD_NAMESPACE", "default"))
	workerImage := envOr("PANTHEON_WORKER_IMAGE", "ghcr.io/janpuc/pantheon-worker:"+version)

	dbDSN := envOr("PANTHEON_DB_DSN", "/data/pantheon.db")
	artifactDir := envOr("PANTHEON_ARTIFACT_DIR", "/data/artifacts")
	store, err := brain.OpenStore(ctx, dbDriver, dbDSN, artifactDir)
	if err != nil {
		logger.Error("failed to open brain store", "driver", dbDriver, "err", err)
		os.Exit(1)
	}
	defer store.Close()

	brainEngine := brain.NewEngine(store, srvCfg.Brain.EmbedURL, srvCfg.Brain.RerankURL)
	brainEngine.EmbedModel = srvCfg.Brain.EmbedModel
	brainEngine.EmbedAPIKey = srvCfg.Brain.EmbedAPIKey
	brainEngine.EmbedQueryPrefix = srvCfg.Brain.EmbedQueryPrefix
	brainEngine.EmbedDocumentPrefix = srvCfg.Brain.EmbedDocumentPrefix
	brainEngine.EmbedDimensions = srvCfg.Brain.EmbedDimensions
	brainEngine.RerankModel = srvCfg.Brain.RerankModel
	brainEngine.RerankAPIKey = srvCfg.Brain.RerankAPIKey

	subRunnerURL := envTrim("PANTHEON_SUB_RUNNER_URL")
	subRunnerToken := envTrim("PANTHEON_SUB_RUNNER_TOKEN")

	tankRouter := router.New(store, os.Getenv("PANTHEON_DEFAULT_MODEL"))
	if configPath != "" && cfgErr == nil {
		tankRouter.SetRolesConfig(srvCfg.Roles)
		if err := tankRouter.SeedConfiguredModels(ctx, llmURL, subRunnerURL, srvCfg.Models); err != nil {
			logger.Warn("failed to seed configured models catalog", "err", err)
		}
		logger.Info("loaded declarative server config", "path", configPath, "models", len(srvCfg.Models), "chat", srvCfg.Roles.Chat.Primary, "code", srvCfg.Roles.Code.Primary, "fast", srvCfg.Roles.Fast.Primary, "deep", srvCfg.Roles.Deep.Primary, "escalate_to_frontier", srvCfg.Roles.EffectiveFrontierEscalation(), "micro_task", srvCfg.Roles.MicroTask, "micro_task_fallback", srvCfg.Roles.MicroTaskFallback, "embed_model", srvCfg.Brain.EmbedModel, "rerank_model", srvCfg.Brain.RerankModel, "providers", len(srvCfg.Providers))
	} else if rolesJSON := os.Getenv("PANTHEON_ROLES_JSON"); rolesJSON != "" {
		if rc, err := router.LoadRolesConfigJSON(rolesJSON); err != nil {
			logger.Warn("failed to parse PANTHEON_ROLES_JSON", "err", err)
		} else {
			tankRouter.SetRolesConfig(rc)
			logger.Info("loaded declarative roles config from PANTHEON_ROLES_JSON")
		}
	}
	if err := tankRouter.SeedDefaultTanks(ctx, llmURL, splitCSV(os.Getenv("PANTHEON_MODELS"))); err != nil {
		logger.Warn("failed to seed default tanks", "err", err)
	}

	var mcpClient codemode.MCPClient
	if mcpBaseURL := envTrim("PANTHEON_MCP_BASE_URL"); mcpBaseURL != "" {
		gwMCP := codemode.NewGatewayMCPClient(mcpBaseURL, gatewayKey, splitCSV(os.Getenv("PANTHEON_MCP_ROUTES")))
		mcpClient = gwMCP
		go func() {
			rctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := gwMCP.RefreshCatalog(rctx); err != nil {
				logger.Warn("initial MCP catalog refresh had errors", "err", err)
			} else {
				logger.Info("MCP catalog refreshed", "servers", gwMCP.Servers())
			}
		}()
	}

	apiAdapter := engine.NewAPIAdapter(llmURL, gatewayKey, nil)
	apiAdapter.ModelOptions = make(map[string]engine.APIModelOptions)
	for _, model := range tankRouter.ModelsConfig() {
		apiAdapter.ModelOptions[strings.ToLower(model.LogicalModel())] = engine.APIModelOptions{
			ReasoningEffort: model.ReasoningEffort,
			MaxOutputTokens: model.MaxOutputTokens,
		}
	}
	if len(srvCfg.Providers) > 0 {
		apiAdapter.Providers = make(map[string]engine.ProviderEndpoint, len(srvCfg.Providers))
		for name, p := range srvCfg.Providers {
			apiAdapter.Providers[name] = engine.ProviderEndpoint{
				BaseURL:       p.BaseURL,
				APIKey:        p.APIKey,
				APIKeyEnv:     p.APIKeyEnv,
				StripPrefix:   p.StripPrefix,
				SessionHeader: p.SessionHeader,
			}
		}
	}
	llmCaller := &roleLLMCaller{router: tankRouter, api: apiAdapter}
	cmEngine := codemode.NewEngine(brainEngine, mcpClient, llmCaller)
	cmEngine.WarmPool()
	defer cmEngine.Close()
	apiAdapter.CodeMode = cmEngine

	engines := initEngineRegistry(ctx, apiAdapter, tankRouter, subRunnerURL, subRunnerToken, logger)
	llmCaller.engines = engines
	imageVolumes := runtime.ParseImageVolumes(os.Getenv("PANTHEON_WORKER_IMAGE_VOLUMES"))
	buildKitHost := envTrim("PANTHEON_BUILDKIT_HOST")
	useLandlock := !strings.EqualFold(envTrim("PANTHEON_WORKER_LANDLOCK"), "false")
	workerRT := initWorkerRuntime(envOr("PANTHEON_WORKER_DRIVER", "k8s-job"), workerNS, workerImage, imageVolumes, buildKitHost, useLandlock, logger)

	pushover := notify.NewPushover(os.Getenv("PANTHEON_PUSHOVER_TOKEN"), os.Getenv("PANTHEON_PUSHOVER_USER"))
	publicURL := envTrim("PANTHEON_PUBLIC_URL")
	vapidKeys := loadOrInitVAPIDKeys(ctx, store, publicURL, logger)
	var webPush *notify.WebPushNotifier
	if vapidKeys.PublicKey != "" && vapidKeys.PrivateKey != "" {
		webPush = notify.NewWebPushNotifier(vapidKeys, protocol.StorePushAdapter{Store: store})
	}
	notifier := notify.NewMultiNotifier(pushover, webPush)

	broker := protocol.NewBroker()
	forgeMgr := forge.NewManager(store, envOr("PANTHEON_REPOS_DIR", filepath.Join(filepath.Dir(artifactDir), "repos")), os.Getenv("PANTHEON_GITHUB_TOKEN"), logger)
	xrayRec := sandboxsec.NewXRayRecorder(store)
	if tetLog, tetEP := envTrim("PANTHEON_TETRAGON_LOG"), envTrim("PANTHEON_TETRAGON_ENDPOINT"); tetLog != "" || tetEP != "" {
		ing := sandboxsec.NewTetragonIngestor(store, sandboxsec.TetragonIngestorConfig{
			LogPath:  tetLog,
			Endpoint: tetEP,
			OnError:  func(err error) { logger.Warn("tetragon ingestor error", "err", err) },
		})
		ing.Start(ctx)
	}
	internalMCP := envOr("PANTHEON_INTERNAL_MCP_URL", "http://127.0.0.1:8080/mcp")
	liveApps, err := initLiveApps(ctx, store, strings.TrimSuffix(internalMCP, "/mcp"))
	if err != nil {
		logger.Error("failed to initialize live apps", "err", err)
		os.Exit(1)
	}
	agentMCPSecret := envOr("PANTHEON_SESSION_KEY", envOr("PANTHEON_AUTH_TOKEN", envOr("PANTHEON_OIDC_CLIENT_SECRET", subRunnerToken)))
	wfManager := workflow.NewManager(workflow.Manager{
		WorkerMode:          srvCfg.Worker.Mode,
		WorkerBudget:        srvCfg.Worker.Budget,
		AgentBudget:         srvCfg.Worker.AgentBudget,
		MaxAgentInputTokens: srvCfg.Worker.MaxInputTokens,
		AgentMCPURL:         internalMCP,
		AgentMCPSecret:      agentMCPSecret,
		AgentTelemetry:      mcpClient,
		Brain:               brainEngine,
		Router:              tankRouter,
		LLM:                 apiAdapter,
		Engines:             engines,
		CodeMode:            cmEngine,
		Runtime:             workerRT,
		RestateIngress:      os.Getenv("PANTHEON_RESTATE_INGRESS_URL"),
		RestateAdmin:        restateAdmin,
		SelfEndpoint:        envOr("PANTHEON_RESTATE_SELF_URL", "http://pantheon:9080"),
		Namespace:           workerNS,
		WorkerImage:         workerImage,
		Publish:             broker.Publish,
		Notifier:            notifier,
		Forge:               forgeMgr,
		XRay:                xrayRec,
		GlobalImageVolumes:  imageVolumes,
		BuildKitHost:        buildKitHost,
		LiveApps:            liveApps,
		UseLandlock:         useLandlock,
		PublicURL:           publicURL,
		Logger:              logger,
	})
	cmEngine.Runs = &workflowRunStarter{wf: wfManager}
	cmEngine.Forge = &forgeCodeModeAdapter{Manager: forgeMgr}
	cmEngine.Play = &workflowPlayAdapter{wf: wfManager}
	cmEngine.Flow = &workflowFlowAdapter{wf: wfManager}

	authenticator, err := auth.New(ctx, auth.Config{
		Mode:         os.Getenv("PANTHEON_AUTH_MODE"),
		BearerToken:  os.Getenv("PANTHEON_AUTH_TOKEN"),
		IssuerURL:    os.Getenv("PANTHEON_OIDC_ISSUER"),
		ClientID:     os.Getenv("PANTHEON_OIDC_CLIENT_ID"),
		ClientSecret: os.Getenv("PANTHEON_OIDC_CLIENT_SECRET"),
		RedirectURL:  os.Getenv("PANTHEON_OIDC_REDIRECT_URL"),
		SessionKey:   os.Getenv("PANTHEON_SESSION_KEY"),
	})
	if err != nil {
		logger.Error("failed to initialize auth", "err", err)
		os.Exit(1)
	}

	webAssets, err := web.Assets()
	if err != nil {
		logger.Warn("embedded web assets unavailable", "err", err)
	}

	metrics := protocol.NewMetrics(prometheus.DefaultRegisterer)
	engine.TraceParentFromContext = telemetry.TraceParentFromContext
	tracer := telemetry.NewTracer(telemetry.TracerConfig{
		Service:      "pantheond",
		Sink:         protocol.StoreSpanSink{Store: store},
		OTLPEndpoint: envTrim("OTEL_EXPORTER_OTLP_ENDPOINT"),
		Logger:       logger,
	})
	telemetry.SetDefaultTracer(tracer)
	defer tracer.Close()
	wfManager.Metrics = metrics.Telemetry
	usageMgr := usage.NewManager(usage.Config{
		Store:          store,
		PoolForModel:   tankRouter.PoolForModel,
		OnChange:       func() { broker.Publish("STATE_DELTA", map[string]any{"entity": "quotas"}) },
		Notifier:       notifier,
		PublicURL:      publicURL,
		Metrics:        metrics,
		Logger:         logger,
		SubRunnerURL:   subRunnerURL,
		SubRunnerToken: subRunnerToken,
		MinimaxAPIKey:  os.Getenv("PANTHEON_MINIMAX_API_KEY"),
		OpencodeAPIKey: os.Getenv("PANTHEON_OPENCODE_API_KEY"),
	})

	tankRouter.SetQuotaLookup(func(pool string) (usage.PlanQuota, bool) {
		q, ok := usageMgr.Snapshot()[pool]
		return q, ok
	})

	blobsDir := envOr("PANTHEON_BLOBS_DIR", filepath.Join(filepath.Dir(artifactDir), "blobs"))
	blobStore, bErr := fabric.NewBlobStore(blobsDir, fabric.IrohConfig{})
	if bErr != nil {
		logger.Warn("failed to initialize BLAKE3 blob store", "dir", blobsDir, "err", bErr)
	}
	wfManager.Blobs = blobStore

	srv := &protocol.Server{
		Brain:           brainEngine,
		Router:          tankRouter,
		CodeMode:        cmEngine,
		Engines:         engines,
		Workflows:       wfManager,
		Forge:           forgeMgr,
		Blobs:           blobStore,
		WebAuthn:        auth.NewWebAuthnManager(),
		Auth:            authenticator,
		Broker:          broker,
		Metrics:         metrics,
		Usage:           usageMgr,
		WebPush:         webPush,
		PublicURL:       publicURL,
		WebFS:           webAssets,
		InternalMCP:     internalMCP,
		InternalMCPTok:  os.Getenv("PANTHEON_AUTH_TOKEN"),
		SubRunnerURL:    subRunnerURL,
		SubRunnerToken:  subRunnerToken,
		BuildKitHost:    buildKitHost,
		DefaultTimezone: srvCfg.DefaultTimezone,
		Namespace:       podNamespace,
		Version:         version,
		Logger:          logger,
	}
	srv.StartRealtime(ctx, dbDSN)
	initDashboardMetrics(metrics.Telemetry, tankRouter, wfManager.DriverName(),
		append(splitCSV(os.Getenv("PANTHEON_MODELS")), splitCSV(os.Getenv("PANTHEON_SUB_MODELS"))...))
	srv.StartStatusRefresh(ctx)

	// Background quota probe loop (default every 5 minutes, non-blocking, zero paid prompts).
	quotaInterval := time.Duration(envIntOr("PANTHEON_QUOTA_REFRESH_MINUTES", 5)) * time.Minute
	runPeriodic(ctx, quotaInterval, 40*time.Second, 3*time.Second, func(qctx context.Context) {
		usageMgr.Refresh(qctx)
	})

	// Periodic trace span retention pruning (default 7 days / 10k rows) and Code Mode pool gauge update.
	traceRetentionDays := envIntOr("PANTHEON_TRACE_RETENTION_DAYS", 7)
	runPeriodic(ctx, 1*time.Hour, 30*time.Second, 20*time.Second, func(pctx context.Context) {
		_ = store.PruneTraceSpans(pctx, time.Duration(traceRetentionDays)*24*time.Hour, 10000)
	})
	if metrics.Telemetry != nil {
		metrics.Telemetry.CodeModePoolReady.Set(2)
	}

	httpHandler := srv.Handler()

	// Start Restate service endpoint on :9080 and self-register with Restate Admin API.
	restateSrv := wfManager.BuildRestateServer()
	go func() {
		logger.Info("starting restate endpoint", "addr", restateListenAddr)
		if err := restateSrv.Start(ctx, restateListenAddr); err != nil && ctx.Err() == nil {
			logger.Error("restate server stopped", "err", err)
		}
	}()
	if restateAdmin != "" {
		go wfManager.RegisterWithRestate(ctx)
	}

	// Reconcile any stale runs left in running/queued across restarts, then periodically every 10 minutes.
	reconcileStale := func(rctx context.Context, phase string) {
		if n, err := store.ReconcileStaleRuns(rctx, 20*time.Minute); err != nil {
			logger.Warn(phase+" stale run reconciliation failed", "err", err)
		} else if n > 0 {
			logger.Info("reconciled stale runs", "phase", phase, "count", n)
		}
		if _, err := store.ReconcileForgeTasks(rctx, logger); err != nil {
			logger.Warn("could not reconcile Forge tasks", "phase", phase, "err", err)
		}
		if err := store.BackfillForgeShortIDs(rctx); err != nil {
			logger.Warn("could not fill the Forge short ids", "phase", phase, "err", err)
		}
		if err := store.BackfillForgeFileCounts(rctx); err != nil {
			logger.Warn("could not fill the Forge file counts", "phase", phase, "err", err)
		}
	}
	reconcileStale(ctx, "startup")
	runPeriodic(ctx, 10*time.Minute, 15*time.Second, 0, func(rctx context.Context) {
		reconcileStale(rctx, "periodic")
	})

	runPeriodic(ctx, 15*time.Second, 12*time.Second, 0, func(rctx context.Context) {
		if err := wfManager.ReconcileRunCancellations(rctx); err != nil {
			logger.Warn("could not reconcile run cleanup", "err", err)
		}
	})
	// Reclaim expired 60-second agent leases every 30 seconds and surface agent.stalled events.
	runPeriodic(ctx, 30*time.Second, 15*time.Second, 0, func(rctx context.Context) {
		reclaimed, ambiguous, err := store.ReclaimExpiredLeases(rctx, "pantheond-lease-reclaimer", 60*time.Second)
		if err != nil {
			logger.Warn("lease reclaimer failed", "err", err)
			return
		}
		if len(reclaimed) == 0 {
			return
		}
		ambiguousByAgent := make(map[string]int, len(reclaimed))
		for _, tc := range ambiguous {
			ambiguousByAgent[tc.AgentID]++
		}
		for _, ag := range reclaimed {
			data, _ := json.Marshal(map[string]any{
				"agent": ag, "agent_id": ag.ID, "space_id": ag.SpaceID,
				"reclaimed_by": "pantheond-lease-reclaimer", "ambiguous_calls": ambiguousByAgent[ag.ID],
				"reclaimed_at": time.Now().UTC(),
			})
			if _, err := store.AppendOrderedEvent(rctx, brain.OrderedEventInput{
				SpaceID: ag.SpaceID, AgentID: ag.ID, Kind: brain.EventAgentStalled, Data: data,
			}); err != nil {
				logger.Warn("could not emit agent.stalled event", "agent_id", ag.ID, "err", err)
			}
		}
		logger.Info("reclaimed expired agent leases", "count", len(reclaimed), "ambiguous_calls", len(ambiguous))
	})

	// Preview expiry janitor (every 5 minutes): expire stale Previews and destroy held sandboxes.
	runPeriodic(ctx, 5*time.Minute, 30*time.Second, 20*time.Second, func(pctx context.Context) {
		expired, err := store.ExpireStalePreviews(pctx, func(dctx context.Context, raw json.RawMessage) error {
			var h runtime.SandboxHandle
			if uerr := json.Unmarshal(raw, &h); uerr != nil {
				return uerr
			}
			h.HoldForPreview = false
			return workerRT.Destroy(dctx, h)
		})
		if len(expired) > 0 {
			logger.Info("expired stale previews", "count", len(expired))
		}
		if err != nil {
			logger.Warn("preview expiry janitor failed", "err", err)
		}
	})

	// Invisible background Brain auto-compaction (every 15 minutes when uncompiled WAL >= 24).
	runPeriodic(ctx, 15*time.Minute, 25*time.Second, 0, func(cctx context.Context) {
		if res, err := brainEngine.AutoCompact(cctx, brain.DefaultAutoCompactThreshold); err != nil {
			logger.Warn("background brain auto-compact failed", "err", err)
		} else if res != nil && len(res.ScopesCompacted) > 0 {
			logger.Info("background brain auto-compacted", "scopes", res.ScopesCompacted, "events", res.EventsCompiled)
		}
	})

	// Periodic Watch & Wake + opt-in Spare-Quota Harvesting loop (every 10 minutes).
	runPeriodic(ctx, 10*time.Minute, 25*time.Second, 0, func(wctx context.Context) {
		if woken, err := wfManager.EvaluateWakeConditions(wctx, cmEngine.Web); err == nil && len(woken) > 0 {
			logger.Info("watch and wake triggered projects", "projects", woken)
		}
		snap := usageMgr.Snapshot()
		quotaList := make([]usage.PlanQuota, 0, len(snap))
		for _, q := range snap {
			quotaList = append(quotaList, q)
		}
		if actions, err := wfManager.RunSpareQuotaHarvest(wctx, quotaList, false); err == nil && len(actions) > 0 {
			logger.Info("spare-quota harvest executed", "count", len(actions))
		}
	})

	// Bounded self-tending watchers tick every 5 minutes.
	runPeriodic(ctx, 5*time.Minute, 30*time.Second, 0, func(wctx context.Context) {
		results, err := wfManager.RunDueWatchers(wctx, time.Now().UTC())
		if err != nil {
			logger.Warn("periodic watcher tick failed", "err", err)
			return
		}
		fired := 0
		for _, result := range results {
			if result.Action == "fired" {
				fired++
			}
		}
		if fired > 0 {
			logger.Info("watchers fired bounded tend agents", "count", fired)
		}
	})

	// Low-priority nightly Myth Hunter scout uses spare background quota and tucks one discovery into the next reveal.
	runPeriodic(ctx, 24*time.Hour, 30*time.Second, 5*time.Minute, func(mctx context.Context) {
		discovery, err := wfManager.ScoutMyth(mctx)
		if err != nil {
			logger.Warn("myth hunter scout failed", "err", err)
			return
		}
		if discovery != nil {
			logger.Info("myth hunter discovered a signal", "kind", discovery.Kind, "title", discovery.Title)
		}
	})

	// Gentle 14-day momentum parks idle Building Spaces quietly every 6 hours.
	runPeriodic(ctx, 6*time.Hour, 30*time.Second, 0, func(dctx context.Context) {
		if n, err := wfManager.RunGentleMomentumCheck(dctx); err != nil {
			logger.Warn("periodic gentle momentum check failed", "err", err)
		} else if n > 0 {
			logger.Info("gentle momentum quietly parked idle spaces", "count", n)
		}
	})

	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           httpHandler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	var sshSrv *sshserver.Server
	if sshAddr := envTrim("PANTHEON_SSH_ADDR"); sshAddr != "" {
		_, httpPort, err := net.SplitHostPort(listenAddr)
		if err != nil || httpPort == "" {
			httpPort = "8080"
		}
		internalBaseURL := "http://127.0.0.1:" + httpPort
		internalToken := os.Getenv("PANTHEON_AUTH_TOKEN")
		var sshErr error
		sshSrv, sshErr = sshserver.New(sshserver.Config{
			Addr:               sshAddr,
			HostKeyPath:        envOr("PANTHEON_SSH_HOST_KEY_PATH", "/data/ssh_host_ed25519_key"),
			AuthorizedKeys:     os.Getenv("PANTHEON_SSH_AUTHORIZED_KEYS"),
			AuthorizedKeysFile: envTrim("PANTHEON_SSH_AUTHORIZED_KEYS_FILE"),
			Logger:             logger,
			GitHandler: func(sess ssh.Session, service, repoPath string) error {
				return forgeMgr.ServeSSHGit(sess.Context(), sess, service, repoPath)
			},
			ModelFactory: func(_ ssh.Session, renderer *lipgloss.Renderer) tea.Model {
				return tui.NewSSHModel(tui.RunOptions{
					BaseURL:      internalBaseURL,
					Token:        internalToken,
					Theme:        "dark",
					Autocomplete: true,
					UI:           config.DefaultUIConfig(),
				}, renderer)
			},
		})
		if sshErr != nil {
			logger.Error("failed to initialize embedded SSH TUI server", "addr", sshAddr, "err", sshErr)
		} else if startErr := sshSrv.Start(); startErr != nil {
			logger.Error("failed to start embedded SSH TUI server", "addr", sshAddr, "err", startErr)
			sshSrv = nil
		}
	}

	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if sshSrv != nil {
			_ = sshSrv.Shutdown(shCtx)
		}
		_ = httpSrv.Shutdown(shCtx)
	}()

	logger.Info("pantheond listening",
		"addr", listenAddr,
		"version", version,
		"db_driver", dbDriver,
		"worker_driver", workerRT.Driver(),
		"auth_mode", authenticator.Mode(),
		"restate_enabled", wfManager.RestateEnabled(),
	)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "pantheond error: %v\n", err)
		os.Exit(1)
	}
}

func initEngineRegistry(ctx context.Context, apiAdapter *engine.APIAdapter, tankRouter *router.Router, subRunnerURL, subRunnerToken string, logger *slog.Logger) *engine.Registry {
	acpCmd := os.Getenv("PANTHEON_ACP_CMD")
	acpArgs := strings.Fields(os.Getenv("PANTHEON_ACP_ARGS"))
	piBin := envOr("PANTHEON_PI_BIN", "pi")
	claudeBin := envOr("PANTHEON_CLAUDE_BIN", "claude")
	codexBin := envOr("PANTHEON_CODEX_BIN", "codex")

	if subRunnerURL != "" {
		if subModels := splitCSV(os.Getenv("PANTHEON_SUB_MODELS")); len(subModels) > 0 {
			if err := tankRouter.SeedSubscriptionTanks(ctx, subRunnerURL, subModels); err != nil {
				logger.Warn("failed to seed subscription tanks", "err", err)
			}
		}
		return engine.NewRegistry(
			apiAdapter,
			engine.NewRemoteSubAdapter("acp", subRunnerURL, subRunnerToken, acpCmd, acpArgs...),
			engine.NewRemoteSubAdapter("pi-rpc", subRunnerURL, subRunnerToken, piBin),
			engine.NewRemoteSubAdapter("claude-cli", subRunnerURL, subRunnerToken, claudeBin),
			engine.NewRemoteSubAdapter("codex-cli", subRunnerURL, subRunnerToken, codexBin),
		)
	}
	return engine.NewRegistry(
		apiAdapter,
		engine.NewACPAdapter(acpCmd, acpArgs...),
		engine.NewPiRPCAdapter(piBin),
		engine.NewClaudeCLIAdapter(claudeBin),
		engine.NewCodexCLIAdapter(codexBin, os.Getenv("HOME")),
	)
}

func initWorkerRuntime(driver, ns, image string, imageVolumes []runtime.ToolchainVolume, buildKitHost string, useLandlock bool, logger *slog.Logger) runtime.WorkerRuntime {
	newK8sFallback := func() *runtime.K8sJobRuntime {
		kRT, err := runtime.NewK8sJobRuntime(ns, image)
		if err != nil {
			logger.Warn("k8s-job driver init failed (not in cluster?), falling back to local runtime", "err", err)
			return nil
		}
		kRT.ToolCachePVC = os.Getenv("PANTHEON_WORKER_TOOL_CACHE_PVC")
		kRT.ImageVolumes = imageVolumes
		kRT.BuildKitHost = buildKitHost
		kRT.UseLandlock = useLandlock
		return kRT
	}
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "agent-sandbox":
		fb := newK8sFallback()
		sb, err := runtime.NewAgentSandboxDriver(runtime.AgentSandboxConfig{
			Namespace:    ns,
			WarmPoolName: envOr("PANTHEON_SANDBOX_WARMPOOL", "pantheon-workers"),
			TemplateName: envTrim("PANTHEON_SANDBOX_TEMPLATE"),
			ImageVolumes: imageVolumes,
			BuildKitHost: buildKitHost,
			UseLandlock:  useLandlock,
			Fallback:     fb,
		})
		if err != nil {
			logger.Warn("agent-sandbox driver init failed, falling back", "err", err)
			if fb != nil {
				return fb
			}
			return &runtime.LocalRuntime{}
		}
		return sb
	case "k8s-job":
		if fb := newK8sFallback(); fb != nil {
			return fb
		}
	}
	return &runtime.LocalRuntime{}
}

func runPeriodic(ctx context.Context, interval, timeout, initialDelay time.Duration, fn func(context.Context)) {
	go func() {
		runOnce := func() {
			tctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			fn(tctx)
		}
		if initialDelay > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(initialDelay):
			}
			runOnce()
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runOnce()
			}
		}
	}()
}

func loadOrInitVAPIDKeys(ctx context.Context, store *brain.Store, publicURL string, logger *slog.Logger) notify.VAPIDKeys {
	subject := envTrim("PANTHEON_VAPID_SUBJECT")
	if subject == "" {
		if strings.HasPrefix(publicURL, "https://") {
			subject = publicURL
		} else {
			subject = "mailto:pantheon@localhost"
		}
	}
	if pub, priv := envTrim("PANTHEON_VAPID_PUBLIC_KEY"), envTrim("PANTHEON_VAPID_PRIVATE_KEY"); pub != "" && priv != "" {
		return notify.VAPIDKeys{PublicKey: pub, PrivateKey: priv, Subject: subject}
	}
	if pub, _ := store.GetMeta(ctx, "vapid_public_key"); pub != "" {
		if priv, _ := store.GetMeta(ctx, "vapid_private_key"); priv != "" {
			return notify.VAPIDKeys{PublicKey: pub, PrivateKey: priv, Subject: subject}
		}
	}
	keys, err := notify.GenerateVAPIDKeys(subject)
	if err != nil {
		logger.Warn("failed to generate VAPID keys", "err", err)
		return notify.VAPIDKeys{}
	}
	_ = store.SetMeta(ctx, "vapid_public_key", keys.PublicKey)
	_ = store.SetMeta(ctx, "vapid_private_key", keys.PrivateKey)
	logger.Info("generated persistent VAPID keypair for native Web Push")
	return keys
}

func envTrim(key string) string { return strings.TrimSpace(os.Getenv(key)) }

func envOr(key, fallback string) string {
	if v := envTrim(key); v != "" {
		return v
	}
	return fallback
}

func envIntOr(key string, fallback int) int {
	if raw := envTrim(key); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

type forgeCodeModeAdapter struct {
	*forge.Manager
}

func (a *forgeCodeModeAdapter) LandChange(ctx context.Context, changeID string) (any, error) {
	return a.Manager.LandChange(ctx, changeID)
}

func (a *forgeCodeModeAdapter) UndoChange(ctx context.Context, changeID string) (any, error) {
	return a.Manager.UndoChange(ctx, changeID)
}
