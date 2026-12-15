package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/gitship"
	"github.com/janpuc/pantheon/internal/notify"
	"github.com/janpuc/pantheon/internal/protocol"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/serverconfig"
	"github.com/janpuc/pantheon/internal/usage"
	"github.com/janpuc/pantheon/internal/workflow"
	"github.com/janpuc/pantheon/web"
	"github.com/prometheus/client_golang/prometheus"
)

var version = "v0.1.0"

// roleLLMCaller bridges Code Mode llm.query / llm.map calls to the Tank Router + APIAdapter.
type roleLLMCaller struct {
	router *router.Router
	api    *engine.APIAdapter
}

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
	dec := r.router.ResolveRole(ctx, rt, "", "", "")
	model := dec.Model
	userMsg := prompt
	if strings.TrimSpace(text) != "" {
		userMsg = prompt + "\n\nInput:\n" + text
	}
	return r.api.Complete(ctx, model, "Respond concisely and accurately based strictly on the provided input.", userMsg)
}

type workflowRunStarter struct {
	wf *workflow.Manager
}

func (w *workflowRunStarter) StartRun(ctx context.Context, projectID, prompt, repoURL string) (*brain.Run, error) {
	return w.wf.StartRun(ctx, workflow.RunInput{
		ProjectID: projectID,
		Brief:     prompt,
		RepoURL:   repoURL,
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
	dbDSN := envOr("PANTHEON_DB_DSN", "/data/pantheon.db")
	artifactDir := envOr("PANTHEON_ARTIFACT_DIR", "/data/artifacts")
	podNamespace := envOr("POD_NAMESPACE", "pantheon")

	llmURL := envOr("PANTHEON_LLM_URL", "")
	mcpBaseURL := envOr("PANTHEON_MCP_BASE_URL", "")
	gatewayKey := os.Getenv("PANTHEON_GATEWAY_API_KEY")
	mcpRoutesRaw := os.Getenv("PANTHEON_MCP_ROUTES")
	foregroundModel := os.Getenv("PANTHEON_DEFAULT_MODEL")
	configPath := os.Getenv("PANTHEON_CONFIG")
	rolesJSON := os.Getenv("PANTHEON_ROLES_JSON")

	srvCfg, cfgErr := serverconfig.Load(configPath)
	if cfgErr != nil {
		logger.Warn("failed to load PANTHEON_CONFIG", "path", configPath, "err", cfgErr)
		srvCfg = serverconfig.ApplyEnv(serverconfig.Config{}, os.Getenv)
	}
	embedURL := srvCfg.Brain.EmbedURL
	embedModel := srvCfg.Brain.EmbedModel
	rerankURL := srvCfg.Brain.RerankURL
	rerankModel := srvCfg.Brain.RerankModel

	restateIngress := os.Getenv("PANTHEON_RESTATE_INGRESS_URL")
	restateAdmin := os.Getenv("PANTHEON_RESTATE_ADMIN_URL")
	restateSelf := envOr("PANTHEON_RESTATE_SELF_URL", "http://pantheon:9080")

	workerDriver := envOr("PANTHEON_WORKER_DRIVER", "k8s-job")
	workerNS := envOr("PANTHEON_WORKER_NAMESPACE", envOr("POD_NAMESPACE", "default"))
	workerImage := envOr("PANTHEON_WORKER_IMAGE", "ghcr.io/janpuc/pantheon-worker:"+version)
	openshellAddr := os.Getenv("PANTHEON_OPENSHELL_ADDR")
	openshellToken := os.Getenv("PANTHEON_OPENSHELL_TOKEN")
	openshellTLSDir := os.Getenv("PANTHEON_OPENSHELL_TLS_DIR")

	store, err := brain.OpenStore(ctx, dbDriver, dbDSN, artifactDir)
	if err != nil {
		logger.Error("failed to open brain store", "driver", dbDriver, "err", err)
		os.Exit(1)
	}
	defer store.Close()

	brainEngine := brain.NewEngine(store, embedURL, rerankURL)
	brainEngine.EmbedModel = embedModel
	brainEngine.EmbedAPIKey = srvCfg.Brain.EmbedAPIKey
	brainEngine.EmbedQueryPrefix = srvCfg.Brain.EmbedQueryPrefix
	brainEngine.EmbedDocumentPrefix = srvCfg.Brain.EmbedDocumentPrefix
	brainEngine.EmbedDimensions = srvCfg.Brain.EmbedDimensions
	brainEngine.RerankModel = rerankModel
	brainEngine.RerankAPIKey = srvCfg.Brain.RerankAPIKey
	tankRouter := router.New(store, foregroundModel)
	if configPath != "" && cfgErr == nil {
		tankRouter.SetRolesConfig(srvCfg.Roles)
		logger.Info("loaded declarative server config", "path", configPath, "chat", srvCfg.Roles.Chat.Primary, "code", srvCfg.Roles.Code.Primary, "fast", srvCfg.Roles.Fast.Primary, "deep", srvCfg.Roles.Deep.Primary, "micro_task", srvCfg.Roles.MicroTask, "micro_task_fallback", srvCfg.Roles.MicroTaskFallback, "embed_model", embedModel, "rerank_model", rerankModel, "providers", len(srvCfg.Providers))
	} else if rolesJSON != "" {
		rc, err := router.LoadRolesConfigJSON(rolesJSON)
		if err != nil {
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
	if mcpBaseURL != "" {
		gwMCP := codemode.NewGatewayMCPClient(mcpBaseURL, gatewayKey, splitCSV(mcpRoutesRaw))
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
	if len(srvCfg.Providers) > 0 {
		apiAdapter.Providers = make(map[string]engine.ProviderEndpoint, len(srvCfg.Providers))
		for name, p := range srvCfg.Providers {
			apiAdapter.Providers[name] = engine.ProviderEndpoint{
				BaseURL:     p.BaseURL,
				APIKey:      p.APIKey,
				APIKeyEnv:   p.APIKeyEnv,
				StripPrefix: p.StripPrefix,
			}
		}
	}
	cmEngine := codemode.NewEngine(brainEngine, mcpClient, &roleLLMCaller{
		router: tankRouter,
		api:    apiAdapter,
	})
	cmEngine.WarmPool()
	defer cmEngine.Close()
	apiAdapter.CodeMode = cmEngine

	acpCmd := os.Getenv("PANTHEON_ACP_CMD")
	acpArgs := strings.Fields(os.Getenv("PANTHEON_ACP_ARGS"))
	piBin := envOr("PANTHEON_PI_BIN", "pi")
	claudeBin := envOr("PANTHEON_CLAUDE_BIN", "claude")
	codexBin := envOr("PANTHEON_CODEX_BIN", "codex")
	subRunnerURL := strings.TrimSpace(os.Getenv("PANTHEON_SUB_RUNNER_URL"))
	subRunnerToken := strings.TrimSpace(os.Getenv("PANTHEON_SUB_RUNNER_TOKEN"))
	var acpAdapter engine.EngineAdapter = engine.NewACPAdapter(acpCmd, acpArgs...)
	var piAdapter engine.EngineAdapter = engine.NewPiRPCAdapter(piBin)
	var claudeAdapter engine.EngineAdapter = engine.NewClaudeCLIAdapter(claudeBin)
	var codexAdapter engine.EngineAdapter = engine.NewCodexCLIAdapter(codexBin, os.Getenv("HOME"))
	if subRunnerURL != "" {
		acpAdapter = engine.NewRemoteSubAdapter("acp", subRunnerURL, subRunnerToken, acpCmd, acpArgs...)
		piAdapter = engine.NewRemoteSubAdapter("pi-rpc", subRunnerURL, subRunnerToken, piBin)
		claudeAdapter = engine.NewRemoteSubAdapter("claude-cli", subRunnerURL, subRunnerToken, claudeBin)
		codexAdapter = engine.NewRemoteSubAdapter("codex-cli", subRunnerURL, subRunnerToken, codexBin)
		if subModels := splitCSV(os.Getenv("PANTHEON_SUB_MODELS")); len(subModels) > 0 {
			if err := tankRouter.SeedSubscriptionTanks(ctx, subRunnerURL, subModels); err != nil {
				logger.Warn("failed to seed subscription tanks", "err", err)
			}
		}
	}
	engines := engine.NewRegistry(
		apiAdapter,
		acpAdapter,
		piAdapter,
		claudeAdapter,
		codexAdapter,
	)

	var workerRT runtime.WorkerRuntime
	switch workerDriver {
	case "openshell":
		osRT, err := runtime.NewOpenShellRuntimeWithTLS(openshellAddr, openshellToken, openshellTLSDir, workerNS, workerImage)
		if err != nil {
			logger.Warn("openshell driver init failed, falling back to local runtime", "err", err)
			workerRT = &runtime.LocalRuntime{}
		} else {
			workerRT = osRT
		}
	case "k8s-job":
		kRT, err := runtime.NewK8sJobRuntime(workerNS, workerImage)
		if err != nil {
			logger.Warn("k8s-job driver init failed (not in cluster?), falling back to local runtime", "err", err)
			workerRT = &runtime.LocalRuntime{}
		} else {
			kRT.ToolCachePVC = os.Getenv("PANTHEON_WORKER_TOOL_CACHE_PVC")
			workerRT = kRT
		}
	default:
		workerRT = &runtime.LocalRuntime{}
	}

	pushover := notify.NewPushover(os.Getenv("PANTHEON_PUSHOVER_TOKEN"), os.Getenv("PANTHEON_PUSHOVER_USER"))
	publicURL := strings.TrimSpace(os.Getenv("PANTHEON_PUBLIC_URL"))
	vapidKeys := loadOrInitVAPIDKeys(ctx, store, publicURL, logger)
	var webPush *notify.WebPushNotifier
	if vapidKeys.PublicKey != "" && vapidKeys.PrivateKey != "" {
		webPush = notify.NewWebPushNotifier(vapidKeys, protocol.StorePushAdapter{Store: store})
	}
	notifier := notify.NewMultiNotifier(pushover, webPush)
	shipper := gitship.NewShipperWithConfig(
		os.Getenv("PANTHEON_GITHUB_TOKEN"),
		srvCfg.Git.Provider,
		srvCfg.Git.Host,
		srvCfg.Git.APIBase,
	)

	broker := protocol.NewBroker()
	wfManager := workflow.NewManager(workflow.Manager{
		Brain:          brainEngine,
		Router:         tankRouter,
		LLM:            apiAdapter,
		Engines:        engines,
		Runtime:        workerRT,
		RestateIngress: restateIngress,
		RestateAdmin:   restateAdmin,
		SelfEndpoint:   restateSelf,
		Namespace:      workerNS,
		WorkerImage:    workerImage,
		Publish:        broker.Publish,
		Notifier:       notifier,
		Shipper:        shipper,
		PublicURL:      publicURL,
		Logger:         logger,
	})
	cmEngine.Runs = &workflowRunStarter{wf: wfManager}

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
	usageMgr := usage.NewManager(usage.Config{
		Store:          store,
		Notifier:       notifier,
		PublicURL:      publicURL,
		Metrics:        metrics,
		Logger:         logger,
		SubRunnerURL:   subRunnerURL,
		SubRunnerToken: subRunnerToken,
		MinimaxAPIKey:  os.Getenv("PANTHEON_MINIMAX_API_KEY"),
		OpencodeAPIKey: os.Getenv("PANTHEON_OPENCODE_API_KEY"),
	})

	srv := &protocol.Server{
		Brain:          brainEngine,
		Router:         tankRouter,
		CodeMode:       cmEngine,
		Engines:        engines,
		Workflows:      wfManager,
		Auth:           authenticator,
		Broker:         broker,
		Metrics:        metrics,
		Usage:          usageMgr,
		WebPush:        webPush,
		PublicURL:      publicURL,
		WebFS:          webAssets,
		InternalMCP:    envOr("PANTHEON_INTERNAL_MCP_URL", "http://127.0.0.1:8080/mcp"),
		InternalMCPTok: os.Getenv("PANTHEON_AUTH_TOKEN"),
		SubRunnerURL:   subRunnerURL,
		SubRunnerToken: subRunnerToken,
		Namespace:      podNamespace,
		Version:        version,
		Logger:         logger,
	}

	// Background quota probe loop (default every 5 minutes, non-blocking, zero paid prompts).
	quotaRefreshMins := 5
	if raw := strings.TrimSpace(os.Getenv("PANTHEON_QUOTA_REFRESH_MINUTES")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			quotaRefreshMins = n
		}
	}
	go func() {
		// Short initial delay so pantheon-sub-runner is ready on co-deployed rollouts.
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		initCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
		usageMgr.Refresh(initCtx)
		cancel()

		ticker := time.NewTicker(time.Duration(quotaRefreshMins) * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				qctx, qcancel := context.WithTimeout(ctx, 40*time.Second)
				usageMgr.Refresh(qctx)
				qcancel()
			}
		}
	}()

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
	if n, err := store.ReconcileStaleRuns(ctx, 20*time.Minute); err != nil {
		logger.Warn("startup stale run reconciliation failed", "err", err)
	} else if n > 0 {
		logger.Info("reconciled stale runs on startup", "count", n)
	}
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
				n, err := store.ReconcileStaleRuns(rctx, 20*time.Minute)
				cancel()
				if err != nil {
					logger.Warn("periodic stale run reconciliation failed", "err", err)
				} else if n > 0 {
					logger.Info("reconciled stale runs", "count", n)
				}
			}
		}
	}()

	// Invisible background Brain auto-compaction (every 15 minutes when uncompiled WAL >= 24).
	go func() {
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cctx, cancel := context.WithTimeout(ctx, 25*time.Second)
				res, err := brainEngine.AutoCompact(cctx, brain.DefaultAutoCompactThreshold)
				cancel()
				if err != nil {
					logger.Warn("background brain auto-compact failed", "err", err)
				} else if res != nil && len(res.ScopesCompacted) > 0 {
					logger.Info("background brain auto-compacted", "scopes", res.ScopesCompacted, "events", res.EventsCompiled)
				}
			}
		}
	}()

	// Periodic Watch & Wake + opt-in Spare-Quota Harvesting loop (every 10 minutes).
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				wctx, cancel := context.WithTimeout(ctx, 25*time.Second)
				if woken, err := wfManager.EvaluateWakeConditions(wctx, cmEngine.Web); err == nil && len(woken) > 0 {
					logger.Info("watch and wake triggered projects", "projects", woken)
				}
				var quotaList []usage.PlanQuota
				for _, q := range usageMgr.Snapshot() {
					quotaList = append(quotaList, q)
				}
				if actions, err := wfManager.RunSpareQuotaHarvest(wctx, quotaList, false); err == nil && len(actions) > 0 {
					logger.Info("spare-quota harvest executed", "count", len(actions))
				}
				cancel()
			}
		}
	}()

	// Periodic 7-Day Decay Guard check (every 6 hours via MomentumScheduler).
	go func() {
		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
				n, err := wfManager.TriggerDecayCheck(dctx)
				cancel()
				if err != nil {
					logger.Warn("periodic decay check failed", "err", err)
				} else if n > 0 {
					logger.Info("periodic decay check emitted cards", "count", n)
				}
			}
		}
	}()

	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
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

func loadOrInitVAPIDKeys(ctx context.Context, store *brain.Store, publicURL string, logger *slog.Logger) notify.VAPIDKeys {
	subject := strings.TrimSpace(os.Getenv("PANTHEON_VAPID_SUBJECT"))
	if subject == "" {
		if strings.HasPrefix(publicURL, "https://") {
			subject = publicURL
		} else {
			subject = "mailto:pantheon@localhost"
		}
	}
	if pub := strings.TrimSpace(os.Getenv("PANTHEON_VAPID_PUBLIC_KEY")); pub != "" {
		if priv := strings.TrimSpace(os.Getenv("PANTHEON_VAPID_PRIVATE_KEY")); priv != "" {
			return notify.VAPIDKeys{PublicKey: pub, PrivateKey: priv, Subject: subject}
		}
	}
	pub, _ := store.GetMeta(ctx, "vapid_public_key")
	priv, _ := store.GetMeta(ctx, "vapid_private_key")
	if pub != "" && priv != "" {
		return notify.VAPIDKeys{PublicKey: pub, PrivateKey: priv, Subject: subject}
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

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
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
