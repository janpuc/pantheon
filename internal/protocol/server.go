package protocol

import (
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/fabric"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/mcpserver"
	"github.com/janpuc/pantheon/internal/notify"
	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/spotlight"
	"github.com/janpuc/pantheon/internal/telemetry"
	"github.com/janpuc/pantheon/internal/usage"
	"github.com/janpuc/pantheon/internal/workflow"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// AGUIEvent is an AG-UI protocol server-sent event payload.
type AGUIEvent struct {
	Type      string         `json:"type"`
	Timestamp int64          `json:"timestamp"`
	Data      map[string]any `json:"data,omitempty"`
}

// Broker fans out live AG-UI SSE events to all connected PWA and CLI clients.
type Broker struct {
	mu          sync.RWMutex
	subscribers map[chan AGUIEvent]struct{}
}

func NewBroker() *Broker { return &Broker{subscribers: make(map[chan AGUIEvent]struct{})} }

func (b *Broker) Subscribe() chan AGUIEvent {
	ch := make(chan AGUIEvent, 64)
	b.mu.Lock()
	b.subscribers[ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

func (b *Broker) Unsubscribe(ch chan AGUIEvent) {
	b.mu.Lock()
	delete(b.subscribers, ch)
	b.mu.Unlock()
	close(ch)
}

func (b *Broker) Publish(eventType string, data map[string]any) {
	ev := AGUIEvent{Type: eventType, Timestamp: time.Now().UTC().UnixMilli(), Data: data}
	b.mu.RLock()
	for ch := range b.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
	b.mu.RUnlock()
}

// Metrics holds Prometheus observability counters, histograms, and gauges.
type Metrics struct {
	Telemetry                                          *telemetry.Metrics
	HTTPRequests, CodeModeExecs, RunsTotal, LLMTokens  *prometheus.CounterVec
	InboxOpen                                          prometheus.Gauge
	TankRemainingPct, TankResetTimestamp, QuotaProbeOK *prometheus.GaugeVec
}

func NewMetrics(reg prometheus.Registerer) *Metrics {
	tm := telemetry.NewMetrics(reg)
	c := func(n, h string, l ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: n, Help: h}, l)
	}
	g := func(n, h string, l ...string) *prometheus.GaugeVec {
		return prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: n, Help: h}, l)
	}
	m := &Metrics{
		Telemetry:          tm,
		HTTPRequests:       tm.HTTPRequestsTotal,
		CodeModeExecs:      c("pantheon_codemode_executions_total", "Total QuickJS-WASM execute_code invocations.", "outcome"),
		RunsTotal:          c("pantheon_runs_total", "Total worker runs dispatched.", "driver", "status"),
		LLMTokens:          c("pantheon_llm_tokens_total", "Total LLM tokens consumed by model and kind.", "model", "kind"),
		InboxOpen:          tm.InboxOpen,
		TankRemainingPct:   g("pantheon_tank_remaining_pct", "Remaining quota percentage for a subscription or flat-rate pool window.", "pool", "window"),
		TankResetTimestamp: g("pantheon_tank_reset_window_timestamp_seconds", "Unix timestamp when a pool quota window resets.", "pool", "window"),
		QuotaProbeOK:       tm.QuotaProbeOK,
	}
	if reg != nil {
		for _, col := range []prometheus.Collector{m.CodeModeExecs, m.RunsTotal, m.LLMTokens, m.TankRemainingPct, m.TankResetTimestamp} {
			if err := reg.Register(col); err != nil {
				if _, ok := err.(prometheus.AlreadyRegisteredError); !ok {
					panic(err)
				}
			}
		}
	}
	return m
}

func (m *Metrics) ObserveQuota(pool string, ok bool, windows []usage.QuotaWindow, effectiveRem float64, nextReset *time.Time) {
	if m == nil {
		return
	}
	v := 0.0
	if ok {
		v = 1
	}
	m.QuotaProbeOK.WithLabelValues(pool).Set(v)
	if m.Telemetry != nil {
		m.Telemetry.QuotaPoolRemaining.WithLabelValues(pool).Set(effectiveRem)
		m.Telemetry.QuotaPoolResetTS.WithLabelValues(pool).Set(resetTimestamp(nextReset))
	}
	setWin := func(label string, rem float64, reset *time.Time) {
		m.TankRemainingPct.WithLabelValues(pool, label).Set(rem)
		m.TankResetTimestamp.WithLabelValues(pool, label).Set(resetTimestamp(reset))
	}
	setWin("effective", effectiveRem, nextReset)
	for _, w := range windows {
		lbl := w.Label
		if w.ModelScope != "" {
			lbl += ":" + w.ModelScope
		}
		setWin(lbl, w.RemainingPct, w.ResetAt)
	}
}

func resetTimestamp(reset *time.Time) float64 {
	if reset == nil {
		return 0
	}
	return float64(reset.Unix())
}

// EndpointInfo describes one registered HTTP API endpoint returned by GET /api/v1/endpoints.
type EndpointInfo struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Summary string `json:"summary"`
}

// StorePushAdapter bridges brain.Store to notify.PushSubscriptionStore without circular imports.
type StorePushAdapter struct{ Store *brain.Store }

func (a StorePushAdapter) ListPushSubscriptions(ctx context.Context) ([]notify.PushSubscription, error) {
	recs, err := a.Store.ListPushSubscriptionRecords(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]notify.PushSubscription, len(recs))
	for i, r := range recs {
		out[i] = notify.PushSubscription{ID: r.ID, Endpoint: r.Endpoint, P256DH: r.P256DH, Auth: r.Auth, UserAgent: r.UserAgent, CreatedAt: r.CreatedAt}
	}
	return out, nil
}

func (a StorePushAdapter) DeletePushSubscription(ctx context.Context, endpoint string) error {
	return a.Store.DeletePushSubscription(ctx, endpoint)
}

// Server serves the Pantheon HTTP API, AG-UI SSE stream, ACP JSON-RPC, internal MCP server, and embedded PWA.
type Server struct {
	Brain                                                                *brain.Engine
	Router                                                               *router.Router
	CodeMode                                                             *codemode.Engine
	Engines                                                              *engine.Registry
	Workflows                                                            *workflow.Manager
	Spotlight                                                            spotlight.Scorer
	Forge                                                                *forge.Manager
	Blobs                                                                *fabric.BlobStore
	WebAuthn                                                             *auth.WebAuthnManager
	Auth                                                                 *auth.Authenticator
	Broker                                                               *Broker
	Metrics                                                              *Metrics
	Usage                                                                *usage.Manager
	WebPush                                                              *notify.WebPushNotifier
	WebFS                                                                fs.FS
	Logger                                                               *slog.Logger
	LocalBridges                                                         *LocalBridgeRegistry
	PublicURL, InternalMCP, InternalMCPTok, SubRunnerURL, SubRunnerToken string
	BuildKitHost, Namespace, Version                                     string
	RemoteWorkersEnabled                                                 bool
	RemoteWorkerTokens                                                   map[string]string

	status                 statusCache
	statusSectionOverrides statusSectionFns
	DefaultTimezone        string
	clientZones            sync.Map
	mouthTurns             sync.Map
	mouthBinding           mouthBindingState
	localBridgeOnce        sync.Once
	forgeOnce              sync.Once
	blobsOnce              sync.Once
	webauthnOnce           sync.Once
	realtimeOnce           sync.Once
	realtimeStartOnce      sync.Once
	realtimeHub            *RealtimeHub
	upgrader               websocket.Upgrader
	routeSpecs             []apiRouteSpec
	speedMu                sync.RWMutex
	modelSpeed             map[string]modelSpeedStat
}

type modelSpeedStat struct {
	Samples               int
	AvgTokSec, LastTokSec float64
	LastTTFTMs            int64
}

func (s *Server) recordModelSpeed(model string, tokSec float64, ttftMs int64) {
	if model == "" || tokSec <= 0 {
		return
	}
	s.speedMu.Lock()
	defer s.speedMu.Unlock()
	if s.modelSpeed == nil {
		s.modelSpeed = make(map[string]modelSpeedStat)
	}
	st := s.modelSpeed[model]
	st.Samples++
	if st.Samples == 1 {
		st.AvgTokSec = tokSec
	} else {
		st.AvgTokSec = st.AvgTokSec*0.7 + tokSec*0.3
	}
	st.LastTokSec, st.LastTTFTMs = tokSec, ttftMs
	s.modelSpeed[model] = st
}

func (s *Server) getModelSpeed(model string) (float64, int64) {
	s.speedMu.RLock()
	defer s.speedMu.RUnlock()
	st := s.modelSpeed[model]
	return st.AvgTokSec, st.LastTTFTMs
}

type routeDef struct {
	op, pat, summary string
	fn               http.HandlerFunc
	q, b             []apiParamSpec
}

// Handler constructs the complete HTTP mux with auth, gzip, immutable asset caching, and SPA fallback.
func (s *Server) Handler() http.Handler {
	if s.Logger == nil {
		s.Logger = slog.Default()
	}
	if s.Broker == nil {
		s.Broker = NewBroker()
	}
	s.Realtime()
	s.upgrader = websocket.Upgrader{CheckOrigin: checkSameOriginWS}

	mux, api := http.NewServeMux(), http.NewServeMux()
	mux.HandleFunc("GET /api/docs", s.handleAPIDocsHTML)
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /api/v1/auth/oidc/login", s.Auth.HandleOIDCLogin)
	mux.HandleFunc("GET /api/v1/auth/oidc/callback", s.Auth.HandleOIDCCallback)

	rawMCP := mcpserver.HTTPHandler(s.CodeMode, s.Version)
	mcpHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sid := strings.TrimSpace(r.URL.Query().Get("local_session")); sid != "" {
			if br := s.localBridges().Get(sid); br != nil {
				r = r.WithContext(codemode.WithLocalBridge(r.Context(), br))
			}
		}
		if key := r.URL.Query().Get(mouthBindingParam); key != "" {
			r = r.WithContext(s.observeMouthDispatches(r.Context(), key))
		}
		rawMCP.ServeHTTP(w, r)
	})
	mux.Handle("/mcp", s.Auth.Middleware(mcpHandler))
	mux.Handle("/mcp/codemode", s.Auth.Middleware(mcpHandler))
	mux.Handle("/mcp/workspace", s.Auth.Middleware(mcpserver.WorkspaceHTTPHandler(s.CodeMode, &protocolWorkspaceBackend{srv: s}, s.Version)))
	if s.Workflows != nil {
		mux.Handle("/mcp/run/{run_id}", s.Workflows.RunMCPHandler())
	}

	previewMux := http.NewServeMux()
	previewMux.HandleFunc("/preview/{runID}/{path...}", s.handlePreviewRun)
	mux.Handle("/preview/", s.Auth.Middleware(previewMux))
	if fm := s.forge(); fm != nil {
		mux.Handle("/git/", s.deployGitHandler(fm.SmartHTTPHandler()))
	}
	api.HandleFunc("GET /api/v1/local/bridge", s.handleLocalBridge)

	ps := parseParams
	pubRoutes := []routeDef{
		{"system.health", "GET /healthz", "Server health and version check", ep(http.StatusOK, func(_ *http.Request) (any, error) { return map[string]any{"status": "ok", "version": s.Version}, nil }), nil, nil},
		{"system.ready", "GET /readyz", "Server readiness check", s.handleReadyz, nil, nil},
		{"auth.me", "GET /api/v1/auth/me", "Current authentication state and mode", s.Auth.HandleAuthInfo, nil, nil},
		{"auth.logout", "POST /api/v1/auth/logout", "Clear current browser session", s.Auth.HandleLogout, nil, nil},
		{"auth.passkey-login-begin", "POST /api/v1/auth/passkey/login/begin", "Begin WebAuthn Passkey assertion challenge (with PRF salt)", s.handlePasskeyLoginBegin(), nil, nil},
		{"auth.passkey-login-finish", "POST /api/v1/auth/passkey/login/finish", "Verify WebAuthn Passkey assertion and issue session cookie", s.handlePasskeyLoginFinish, nil, nil},
	}
	apiRoutes := []routeDef{
		{"system.openapi", "GET /api/v1/openapi.json", "OpenAPI 3.1.0 JSON specification", s.handleOpenAPISpec, nil, nil},
		{"system.endpoints", "GET /api/v1/endpoints", "List all registered HTTP API endpoints", ep(http.StatusOK, func(_ *http.Request) (any, error) {
			out := make([]EndpointInfo, len(s.routeSpecs))
			for i, rt := range s.routeSpecs {
				out[i] = EndpointInfo{Method: rt.Method, Path: rt.Path, Summary: rt.Summary}
			}
			return map[string]any{"endpoints": out, "count": len(out)}, nil
		}), nil, nil},
		{"status.get", "GET /api/v1/status", "Control plane status, voice, quotas, runs, and counts", ep(http.StatusOK, func(r *http.Request) (any, error) { return s.statusPayloadForRequest(r), nil }), ps("all|boolean|Include unconfigured and untiered models", "session_id|Stream session", "project_id|Space for the context meter"), nil},
		{"auth.subscriptions", "GET /api/v1/auth/subscriptions", "Subscription CLI runner reachability and login status", ep(http.StatusOK, func(r *http.Request) (any, error) {
			return engine.FetchSubRunnerStatus(r.Context(), s.SubRunnerURL, s.SubRunnerToken), nil
		}), nil, nil},

		{"projects.list", "GET /api/v1/projects", "List all projects", listEP("projects", func(r *http.Request) ([]brain.Project, error) { return s.listProjectsWithNextAction(r.Context()) }), nil, nil},
		{"projects.create", "POST /api/v1/projects", "Create or update a project", s.handleCreateProject(), nil, ps("id*|Unique project slug", "name|Display name", "stage|Space lifecycle stage (idea, building, live, parked)", "repo_url|Primary Git repository URL", "default_branch|Default Git branch", "delivery|Verified change delivery (manual, land, publish, deploy, auto, or review)", "delivery_exclude_paths|array|Glob or prefix paths excluded from publish and deploy", "live_check|object|Revision-bound live check {kind, target, timeout_sec}", "wake_condition|Optional wake condition when parked")},
		{"projects.get", "GET /api/v1/projects/{id}", "Get project details, runs, tasks, and context", ep(http.StatusOK, func(r *http.Request) (any, error) {
			id := r.PathValue("id")
			v, err := s.loadProjectDetail(r.Context(), id, true)
			return v, wrapNotFound(err, "project", id, http.StatusInternalServerError)
		}), nil, nil},
		{"projects.delete", "DELETE /api/v1/projects/{id}", "Delete a project and its tasks, runs, and claims", s.handleDeleteProject(), nil, nil},
		{"projects.stage", "POST /api/v1/projects/{id}/stage", "Transition project lifecycle stage or wake condition", s.handleTransitionStage(), nil, ps("stage*|Target Space stage (idea, building, live, parked)", "wake_condition|Optional wake trigger such as after:24h")},
		{"projects.compile", "POST /api/v1/projects/{id}/compile", "Compile project memory context", ep(http.StatusOK, func(r *http.Request) (any, error) {
			return s.Workflows.CompileProjectContext(r.Context(), r.PathValue("id"))
		}), nil, nil},
		{"projects.patch", "PATCH /api/v1/projects/{id}", "Update Space metadata, stage, and MCP route allowlist fields", s.handlePatchProject(), nil, ps("name|Display name", "repo_url|Primary Git repository URL", "default_branch|Default Git branch", "stage|Space lifecycle stage (idea, building, live, parked)", "allowed_mcp_routes|array|MCP gateway route names allowed in this Space", "mcp_routes_configured|boolean|Whether the allowlist is enforced (empty list denies all)")},
		{"projects.mcp-routes", "PUT /api/v1/projects/{id}/mcp-routes", "Set the per-Space MCP route allowlist", s.handleUpdateProjectMCPRoutes(), nil, ps("allowed_mcp_routes|array|MCP gateway route names allowed in this Space", "routes|array|Alias for allowed_mcp_routes", "mcp_routes_configured|boolean|Whether the allowlist is enforced (empty list denies all)")},
		{"projects.delivery", "PUT /api/v1/projects/{id}/delivery", "Set verified change delivery mode, path exclusions, and live check", s.handleUpdateProjectDelivery(), nil, ps("delivery|manual, land, publish, deploy, auto, or review", "delivery_exclude_paths|array|Glob or prefix paths excluded from publish and deploy", "live_check|object|Revision-bound live check {kind, target, timeout_sec}")},
		{"projects.repos", "PUT /api/v1/projects/{id}/repos", "Update linked Git repositories for a project", s.handleUpdateProjectRepos(), nil, ps("repos*|array|Array of repository objects ({name, url, default_branch, role})")},
		{"projects.split", "POST /api/v1/projects/{id}/split", "Split a project into two projects transactionally", s.handleSplitProject(), nil, ps("new_project_id*|New project slug", "new_name|Display name for new project", "repo_urls|array|Repo URLs to move to the new project", "task_ids|array|Task IDs to move", "claim_ids|array|Memory claim IDs to move")},
		{"sparks.create", "POST /api/v1/sparks", "Capture a spark and optionally start a build", s.handleCreateSpark(), nil, ps("idea*|Idea description and constraints", "title|Optional short project title", "auto_build|boolean|Immediately dispatch a worker build run")},

		{"push.key", "GET /api/v1/push/vapid-public-key", "Get Web Push public key and subscription count", s.handleGetVAPIDPublicKey, nil, nil},
		{"push.subscribe", "POST /api/v1/push/subscribe", "Register a browser Web Push subscription", s.handlePushSubscribe(), nil, ps("endpoint*|Push endpoint URL")},
		{"push.unsubscribe", "DELETE /api/v1/push/subscribe", "Remove a browser Web Push subscription", s.handlePushUnsubscribe(), ps("endpoint*|Push endpoint URL to remove"), nil},
		{"push.test", "POST /api/v1/push/test", "Send a test push notification to registered devices", s.handlePushTest(), nil, nil},

		{"snapshot.get", "GET /api/v1/snapshot", "Get v2 state snapshot with event watermark", s.handleV2Snapshot(), nil, nil},
		{"events.stream", "GET /api/v1/events", "Replay commit-ordered events and stream live SSE updates", s.handleEventsV2(), ps("after|integer|Last committed event seq to resume after", "space_id|Optional Space ID filter", "agent_id|Optional Agent ID filter"), nil},
		{"agents.list", "GET /api/v1/agents", "List active and historical Agents with readable names, previews, and latest step summary", s.handleListAgentsV2(), ps("space_id|Optional Space ID filter", "status|Optional Agent status filter", "limit|integer|Maximum Agents to return"), nil},
		{"agents.get", "GET /api/v1/agents/{id}", "Get one Agent with events, steps, previews, and result by ID or readable name", s.handleGetAgentV2(), ps("space_id|Optional Space ID scope for readable name lookup"), nil},
		{"agents.steer", "POST /api/v1/agents/{id}/steer", "Queue a mid-flight steering message for an active Agent", s.handleSteerAgentV2(), ps("space_id|Optional Space ID scope for readable name lookup"), ps("message*|Steering instruction for the Agent", "immediate|boolean|Interrupt the in-flight turn and apply steering at once")},
		{"agents.stop", "POST /api/v1/agents/{id}/stop", "Stop an active Agent and cancel its worker run", s.handleStopAgentV2(), ps("space_id|Optional Space ID scope for readable name lookup"), ps("reason|Optional reason for stopping the Agent")},
		{"blocked.answer", "POST /api/v1/blocked/{id}/answer", "Close an open Blocked item with Jan's answer", s.handleAnswerBlockedV2(), nil, ps("answer|string|Answer value or arbitrary JSON payload")},
		{"sketches.create", "POST /api/v1/sketches", "Start a throwaway Sketch Agent with a living Preview and hold for reaction", s.handleStartSketch(), nil, ps("prompt*|Sketch idea or artifact request", "model|Optional explicit model override", "kind|Preview kind: static or dynamic")},
		{"sketches.list", "GET /api/v1/sketches", "List throwaway Sketches with their Preview state", s.handleListSketches(), nil, nil},
		{"sketches.iterate", "POST /api/v1/sketches/{id}/iterate", "Run a follow-up Sketch iteration and update its living Preview", s.handleIterateSketch(), nil, ps("message*|Follow-up change or reaction for the Sketch")},
		{"sketches.promote", "POST /api/v1/sketches/{id}/promote", "Promote a Sketch transactionally into a real Space with an initial landed commit", s.handlePromoteSketch(), nil, ps("space_id|Optional target Space slug", "name|Optional Space display name", "stage|Optional initial Space stage")},
		{"sketches.discard", "DELETE /api/v1/sketches/{id}", "Expire a Sketch Preview and mark the Sketch discarded", s.handleDiscardSketch(), nil, nil},
		{"arenas.create", "POST /api/v1/arenas", "Start a 2 to 3 way creative Arena across distinct model families", s.handleStartArena(), nil, ps("space_id*|Target Space slug", "prompt*|Creative prompt for all Arena variants", "models|array|Optional explicit model IDs", "count|integer|Number of variants from 2 to 3")},
		{"arenas.get", "GET /api/v1/arenas/{id}", "Get Arena variants, Previews, and pick or remix state", s.handleGetArena(), nil, nil},
		{"arenas.pick", "POST /api/v1/arenas/{id}/pick", "Pick a winning Arena variant or launch a remix Agent from source variants", s.handlePickArena(), nil, ps("winner_agent_id|Winning variant Agent ID, readable name, or label", "remix_prompt|Plain-language remix instruction across source variants", "source_agent_ids|array|Optional variant Agent IDs to feed the remix Agent")},
		{"guard.override", "POST /api/v1/guard/override", "Grant a single-use scoped override for one exact hard-denied command", s.handleGrantGuardOverride(), nil, ps("space_id|Space ID for the audit event", "agent_id|Agent ID that owns the blocked command", "blocked_id|Optional irreversible Blocked item to close", "command*|Exact blocked shell command", "rule|Hard-deny rule name", "reason*|Jan's reason for the single-use override")},

		{"stream.events", "GET /api/v1/stream/events", "List recent Stream events", listEP("events", func(r *http.Request) ([]brain.Event, error) {
			return s.Brain.Store.ListEvents(r.Context(), r.URL.Query().Get("project_id"), 60)
		}), ps("project_id|Space ID, empty for the global Stream", "limit|integer|Maximum events to return"), nil},
		{"stream.chat", "POST /api/v1/stream/chat", "Send a Stream prompt or quick question", s.handleChat, nil, ps("message*|Prompt text", "project_id|Optional project context", "model|Optional explicit model override", "timezone|IANA time zone for this session", "fork|boolean|Run as quick question without saving to thread", "local_context|object|Optional local workspace metadata and @referenced files")},
		{"stream.undo", "POST /api/v1/stream/undo", "Undo the last Stream turn", s.handleUndoLastTurn(), nil, ps("session_id|Session ID", "project_id|Optional project ID")},
		{"stream.compact", "POST /api/v1/stream/compact", "Select relevant earlier Stream turns verbatim against a follow-up query", s.handleSpotlightCompact(), nil, ps("project_id|Optional Space ID", "query*|Follow-up query to rank earlier turns against", "target_tokens|integer|Target token budget for kept turns")},
		{"spotlight.score", "POST /api/v1/spotlight/score", "Score lines or items against a query using Pantheon Spotlight", s.handleSpotlightScore(), nil, ps("query*|Query or intent", "items*|array|Lines or items to score", "source|Optional source label", "thinking|Optional depth hint")},
		{"stream.suggest", "POST /api/v1/stream/suggest", "Suggest inline ghost-text completion for the Stream composer", s.handleSuggestStream(), nil, ps("project_id|Optional mounted project ID for hot context", "prefix*|Current composer text before the cursor", "local_dir|Optional short path or basename of pinned local workspace", "git_branch|Optional active git branch in the pinned local workspace", "recent_files|array|Optional list of up to 6 recently referenced or edited filenames", "last_local_cmd|Optional summary of the most recent local command, exit code, and output snippet", "mode|Optional composer mode: normal, question, or command")},
		{"micro.classify_cmd", "POST /api/v1/micro/classify-cmd", "Classify shell command risk level and produce a concise human gloss", s.handleMicroClassifyCmd(), nil, ps("command*|Shell command to classify", "cwd|Optional working directory")},
		{"micro.tab_title", "POST /api/v1/micro/tab-title", "Generate a concise 2 to 4 word semantic terminal tab title", s.handleMicroTabTitle(), nil, ps("prompt|User prompt", "reply_snippet|Assistant reply snippet", "project|Optional mounted project ID")},
		{"stream.promote", "POST /api/v1/stream/promote", "Promote an ephemeral Side-Peek exchange into the main Stream", s.handlePromotePeek(), nil, ps("session_id|Session ID (default 'default')", "project_id|Optional mounted project ID", "question|Single turn question (optional if turns array is supplied)", "answer|Single turn answer (optional if turns array is supplied)", "model|Optional model ID", "role|Optional work role", "turns|array|Ordered list of {question, answer, model, role} Side-Peek turns to append")},
		{"stream.local_cmd", "POST /api/v1/stream/local-cmd", "Record a local shell command and output in Stream history for the Mouth", s.handleLocalCmd(), nil, ps("session_id|Session ID (default 'default')", "project_id|Optional mounted project ID", "command*|Shell command executed locally", "cwd|Local working directory", "exit_code|integer|Process exit status code", "duration_ms|integer|Execution duration in milliseconds", "output|Combined stdout/stderr output (capped at 32 KiB)", "truncated|boolean|Whether output was truncated")},
		{"models.compare", "POST /api/v1/stream/compare", "Compare two models side by side", s.handleCompareModels(), nil, ps("message*|Prompt to compare", "model_a*|First model ID", "model_b*|Second model ID", "project_id|Optional project context")},
		{"models.vote", "POST /api/v1/compare/vote", "Record a winner vote for an A/B model comparison", s.handleCompareVote(), nil, ps("model*|Winning model ID", "role|Work role (chat, code, fast, deep, review)")},
		{"stream.agui", "GET /api/v1/agui/stream", "Subscribe to live server-sent events", s.handleAGUIStream, nil, nil},
		{"realtime.stream", "GET /api/v1/realtime", "Subscribe to realtime state-change pulse events", s.handleRealtime, nil, nil},

		{"runs.list", "GET /api/v1/runs", "List worker runs", listEP("runs", func(r *http.Request) ([]brain.Run, error) {
			return s.Brain.Store.ListRuns(r.Context(), r.URL.Query().Get("project_id"), 30)
		}), ps("project_id|Optional project ID filter", "limit|integer|Maximum runs to return"), nil},
		{"runs.start", "POST /api/v1/runs", "Start a durable worker run", s.handleStartRun(), nil, ps("project_id*|Target project slug", "brief*|Build brief and acceptance criteria", "role|Work role (code or deep)", "model|Optional explicit model override", "request_audit|boolean|Run opt-in cross-family blocker audit after checks", "repo_url|Optional Git repository URL to clone", "branch|Optional Git branch name", "mode|Worker mode override (auto, agent or bundle)", "live|boolean|Deploy the Space after the change lands", "budget|object|Per-run overrides: max_steps, max_wall_sec, max_tokens, max_input_tokens, max_cost_usd")},
		{"runs.race", "POST /api/v1/runs/race", "Race two models in parallel worker runs", s.handleStartRace(), nil, ps("project_id*|Target project slug", "brief*|Build brief", "title|Optional race title", "model_a|First model ID", "model_b|Second model ID", "repo_url|Optional Git repository URL", "branch|Optional Git branch")},
		{"runs.get", "GET /api/v1/runs/{id}", "Get worker run status and verdict", s.handleGetRun(), nil, nil},
		{"runs.outcome", "GET /api/v1/runs/{id}/outcome", "Get a compact run outcome card computed from existing run, step, Forge, and tool-call rows", s.handleGetRunOutcome(), nil, nil},
		{"runs.steps", "GET /api/v1/runs/{id}/steps", "Get live Step Rail and steering notes for a run", s.handleGetRunSteps(), nil, nil},
		{"runs.trace", "GET /api/v1/runs/{id}/trace", "Get distributed trace waterfall spans for a worker run", s.handleGetRunTrace(), ps("limit|integer|Maximum spans to return"), nil},
		{"runs.steer", "POST /api/v1/runs/{id}/steer", "Inject a mid-run steering note into an active run", s.handleSteerRun(), nil, ps("message*|Steering instruction for the active worker", "immediate|boolean|Cancel in-flight generation and apply steering immediately")},
		{"runs.cancel", "POST /api/v1/runs/{id}/cancel", "Cancel an active worker run", s.handleCancelRun(), nil, nil},
		{"traces.get", "GET /api/v1/traces/{trace_id}", "Get distributed trace waterfall spans by W3C trace ID", s.handleGetTrace(), ps("limit|integer|Maximum spans to return"), nil},

		{"forge.list", "GET /api/v1/forge/changes", "List changes", s.handleListForgeChanges(), ps("space_id|Optional Space ID filter", "status|Optional status filter (forging, gate, ready, landed, abandoned, conflict)", "limit|integer|Maximum changes to return"), nil},
		{"forge.get", "GET /api/v1/forge/changes/{id}", "Get details, structural diff, and preview metadata for a Forge change", s.handleGetForgeChange(), ps("space_id|Space for an unqualified change number"), nil},
		{"forge.sync", "POST /api/v1/forge/changes", "Create or synchronize a living Forge change node", s.handleSyncForgeChange(), nil, ps("space_id*|Target Space slug", "title*|Short change title", "summary|Change summary", "status|Change status (forging, gate, ready, conflict)", "parent_ids|array|Parent change or commit IDs", "files|object|Map of relative file paths to contents", "preview_url|Optional live preview URL", "screenshot_artifact_id|Optional screenshot artifact ID")},
		{"forge.land", "POST /api/v1/forge/changes/{id}/land", "Land a Forge change directly onto the Space main branch and refresh SCIP symbols", s.handleLandForgeChange(), ps("space_id|Space for an unqualified change number"), nil},
		{"forge.undo", "POST /api/v1/forge/changes/{id}/undo", "Undo a landing with a revert commit for a mirrored Space or reset local-only main", s.handleUndoForgeChange(), ps("space_id|Space for an unqualified change number"), nil},
		{"forge.abandon", "POST /api/v1/forge/changes/{id}/abandon", "Mark a Forge change as abandoned", s.handleAbandonForgeChange(), ps("space_id|Space for an unqualified change number"), nil},
		{"forge.resolve", "POST /api/v1/forge/changes/{id}/resolve", "Resolve a conflicted change", s.handleResolveForgeChange(), ps("space_id|Space for an unqualified change number"), ps("notes|Optional resolution notes")},
		{"forge.decide", "POST /api/v1/forge/changes/{id}/decide", "Approve, retry or decline a Forge decision", s.handleDecideForgeChange(), ps("space_id|Space for an unqualified change number"), ps("choice|Forge decision")},
		{"forge.retry", "POST /api/v1/forge/changes/{id}/retry", "Start a new run for a failed or abandoned change", s.handleRetryForgeChange(), ps("space_id|Space for an unqualified change number"), ps("model|Optional configured model")},
		{"forge.restore", "POST /api/v1/forge/changes/{id}/restore", "Restore an abandoned change when no live run was cancelled", s.handleRestoreForgeChange(), ps("space_id|Space for an unqualified change number"), nil},
		{"forge.freeze", "POST /api/v1/forge/changes/{id}/freeze", "Freeze a Forge change into a BLAKE3 workspace checkpoint", s.handleFreezeForgeChange(), ps("space_id|Space for an unqualified change number"), ps("step_num|integer|Optional step number for checkpoint metadata")},
		{"forge.resume", "POST /api/v1/forge/changes/{id}/resume", "Resume a frozen Forge change from its latest checkpoint", s.handleResumeForgeChange(), ps("space_id|Space for an unqualified change number"), nil},
		{"forge.checkpoints", "GET /api/v1/forge/changes/{id}/checkpoints", "List saved freeze-time checkpoints for a Forge change", s.handleListForgeCheckpoints(), ps("space_id|Space for an unqualified change number", "limit|integer|Maximum checkpoints to return"), nil},
		{"forge.fork", "POST /api/v1/forge/changes/{id}/fork", "Fork a new sibling diamond change from any historical step or model", s.handleForkForgeChange(), ps("space_id|Space for an unqualified change number"), ps("step_num|integer|Step number to fork from", "model|Optional model override for the forked change", "title|Optional title for the forked change", "prompt_note|Optional steering note for the fork")},
		{"forge.delivery-events", "GET /api/v1/forge/changes/{id}/delivery-events", "List delivery, CI, repair and revert events", s.handleForgeDeliveryEvents(), ps("space_id|Space for an unqualified change number"), nil},
		{"forge.xray", "GET /api/v1/forge/changes/{id}/xray", "List kernel and worker X-Ray security telemetry events for a Forge change", s.handleGetForgeXRay(), ps("space_id|Space for an unqualified change number", "limit|integer|Maximum X-Ray events to return"), nil},
		{"spaces.symbols", "GET /api/v1/spaces/{id}/symbols", "Search indexed SCIP and AST symbols and callers for a Space", s.handleSearchSpaceSymbols(), ps("q|Symbol, file, or signature search query", "limit|integer|Maximum symbols to return"), nil},
		{"lessons.space", "GET /api/v1/spaces/{id}/lessons", "List evidence-gated lessons with evidence counts and the rendered block", s.handleListSpaceLessons(), nil, nil},
		{"lessons.status", "POST /api/v1/lessons/{id}/status", "Adopt or retire a lesson as a human action", s.handleSetLessonStatus(), nil, ps("status*|Lesson status (adopted or retired)")},
		{"spaces.resume", "GET /api/v1/spaces/{id}/resume", "Get the deterministic Where-We-Are resume card for a Space", s.handleSpaceResume(), nil, nil},
		{"spaces.make-live", "POST /api/v1/spaces/{id}/make-live", "Deploy and verify the landed app from Space source", s.handleSpaceMakeLive(), nil, ps("slug|DNS label starting with a letter, up to 41 characters", "dry_run|boolean|Render manifests without committing or applying")},
		{"spaces.unlive", "DELETE /api/v1/spaces/{id}/live", "Remove the Space app and its persistent data", s.handleSpaceUnlive(), nil, nil},

		{"rules.list", "GET /api/v1/rules", "List executable Brain checked rules", s.handleListRules(), ps("space_id|Optional Space ID filter"), nil},
		{"rules.create", "POST /api/v1/rules", "Create one executable Brain checked rule", s.handleCreateRule(), nil, ps("space_id|Space ID scope or empty for global", "title*|Rule title", "kind*|regex_forbid, regex_require, path_forbid, or command", "spec*|object|Executable rule spec with pattern, patterns, paths, or command")},
		{"rules.patch", "PATCH /api/v1/rules/{id}", "Enable or disable a checked rule for instant undo", s.handlePatchRule(), nil, ps("enabled*|boolean|Whether the rule is enabled")},
		{"rules.delete", "DELETE /api/v1/rules/{id}", "Delete a checked rule", s.handleDeleteRule(), nil, nil},

		{"watchers.list", "GET /api/v1/watchers", "List bounded self-tending watchers", s.handleListWatchers(), ps("space_id|Optional Space ID filter"), nil},
		{"watchers.create", "POST /api/v1/watchers", "Create or update a bounded self-tending watcher", s.handleCreateWatcher(), nil, ps("space_id|Space ID", "kind*|Watcher kind: ci, live, schedule, deps, logs, or upstream", "config|object|Watcher configuration such as url, target, command, or prompt", "every_sec|integer|Polling interval in seconds", "cooldown_sec|integer|Cooldown between bounded tend attempts", "max_attempts|integer|Maximum tend attempts before one Blocked item", "enabled|boolean|Whether the watcher is enabled")},
		{"watchers.delete", "DELETE /api/v1/watchers/{id}", "Delete a watcher", s.handleDeleteWatcher(), nil, nil},
		{"watchers.run", "POST /api/v1/watchers/{id}/run", "Evaluate one watcher immediately", s.handleRunWatcher(), nil, nil},
		{"incidents.list", "GET /api/v1/incidents", "List coalesced watcher incidents", s.handleListIncidents(), ps("space_id|Optional Space ID filter"), nil},

		{"cook.start", "POST /api/v1/cook", "Run bounded Overnight Cook iterations and emit one Morning Reveal", s.handleStartCook(), nil, ps("space_id*|Target Space slug", "goal|Overnight cook goal", "until_at|RFC3339 stop time", "max_pool_used_pct|number|Pool used percentage ceiling, default 40", "max_runs|integer|Maximum bounded iterations, default 3")},
		{"reveal.latest", "GET /api/v1/reveal/latest", "Read the latest Morning Reveal from the ordered event log", s.handleLatestReveal(), ps("space_id|Optional Space ID filter"), nil},

		{"rsi.metrics", "GET /api/v1/rsi/metrics", "Read honest RSI friction and outcome metrics from the event log", s.handleRSIMetrics(), ps("since|RFC3339 timestamp or duration such as 24h"), nil},
		{"myth.scout", "POST /api/v1/myth/scout", "Run one low-priority Myth Hunter scout and tuck at most one discovery into the next reveal", s.handleMythScout(), nil, nil},
		{"remote-workers.enqueue", "POST /api/v1/remote-workers/jobs", "Enqueue a Mac or remote worker job that streams into an Agent row", s.guardRemoteWorkers(s.handleEnqueueRemoteJob()), nil, ps("worker_name|Remote worker name, default hermes", "agent_id|Agent row ID to stream into", "space_id|Space ID for the job", "repo|Repository directory name under the worker builds dir", "commit_rev|Git commit revision for the checked-out repo", "script_path*|Relative executable script path inside the repo", "args|array|String arguments passed directly to the executable", "args_json|array|JSON array alias for args")},
		{"remote-workers.list", "GET /api/v1/remote-workers/jobs", "List queued, running, and completed remote worker jobs", s.guardRemoteWorkers(s.handleListRemoteJobs()), ps("worker_name|Optional worker name filter", "status|Optional status filter", "limit|integer|Maximum jobs to return"), nil},
		{"remote-workers.claim", "POST /api/v1/remote-workers/{name}/claim", "Atomically claim the oldest queued job for a named remote worker", s.guardRemoteWorkers(s.handleClaimRemoteJob()), nil, nil},
		{"remote-workers.complete", "POST /api/v1/remote-workers/jobs/{id}/complete", "Complete a claimed remote job with exit code and output", s.guardRemoteWorkers(s.handleCompleteRemoteJob()), nil, ps("exit_code|integer|Process exit code", "output|Combined command output", "worker_name|Worker that claimed the job", "claim_token|Claim token returned by claim")},

		{"fabric.blob-put", "PUT /api/v1/blobs", "Upload a content-addressed BLAKE3 blob with automatic deduplication", s.handlePutBlob(), nil, nil},
		{"fabric.blob-head", "HEAD /api/v1/blobs/{hash}", "Check existence and size of a BLAKE3 blob for instant deduplication", s.handleHeadBlob, nil, nil},
		{"fabric.blob-get", "GET /api/v1/blobs/{hash}", "Download a BLAKE3 blob with Range, ETag, and X-Blake3 verification", s.handleGetBlob, nil, nil},

		{"sync.snapshot", "GET /api/v1/sync/snapshot", "Fetch an ETag-versioned snapshot for 0ms offline-first PWA hydration", s.handleSyncSnapshot, ps("session_id|Session ID", "project_id|Optional Space ID filter"), nil},

		{"auth.passkey-register-begin", "POST /api/v1/auth/passkey/register/begin", "Begin WebAuthn Passkey registration ceremony (with PRF extension)", s.handlePasskeyRegisterBegin(), nil, ps("name|Optional passkey device label")},
		{"auth.passkey-register-finish", "POST /api/v1/auth/passkey/register/finish", "Verify WebAuthn Passkey attestation and store credential", s.handlePasskeyRegisterFinish(), nil, nil},
		{"auth.passkey-list", "GET /api/v1/auth/passkey/credentials", "List registered WebAuthn Passkey credentials", s.handleListPasskeys(), nil, nil},
		{"auth.passkey-delete", "DELETE /api/v1/auth/passkey/credentials/{id}", "Delete a registered WebAuthn Passkey credential", s.handleDeletePasskey(), nil, nil},

		{"models.policy", "GET /api/v1/policy", "Get 5-role model routing policy", ep(http.StatusOK, func(r *http.Request) (any, error) {
			pid := strings.TrimSpace(r.URL.Query().Get("project_id"))
			pols, err := s.Router.EffectivePolicies(r.Context(), pid)
			s.addCostHints(pols, s.quotaSnapshot())
			return map[string]any{"scope": firstNonEmptyStr(resolvePolicyScope("", pid), "global"), "policies": pols}, err
		}), ps("project_id|Optional project ID to resolve overrides for"), nil},
		{"models.policy-set", "PUT /api/v1/policy", "Save a global or per-project model role override", s.handleSavePolicy(), nil, ps("role*|Work role (chat, code, fast, deep, review)", "primary_model*|Primary model ID", "scope|Policy scope (global or project:<id>)", "project_id|Project slug shortcut for scope", "fallbacks|array|Ordered fallback model IDs", "enabled|boolean|Whether this role policy is enabled")},
		{"models.policy-delete", "DELETE /api/v1/policy", "Delete a model role override", s.handleDeletePolicy(), ps("scope|Policy scope (global or project:<id>)", "project_id|Project slug shortcut for scope", "role*|Work role to reset"), nil},
		{"models.scoreboard", "GET /api/v1/scoreboard", "Get personal model scoreboard and savings", s.handleGetScoreboard(), nil, nil},

		{"sandbox.discover", "POST /api/v1/codemode/discover", "Discover available sandbox APIs and tools", ep(http.StatusOK, func(r *http.Request) (any, error) {
			req := decodeOptionalJSON[struct {
				Query      string
				Namespaces []string
			}](r)
			dts, err := s.CodeMode.DiscoverAPIs(r.Context(), req.Query, req.Namespaces)
			return map[string]any{"declarations": dts}, wrapErr(http.StatusBadGateway, err)
		}), nil, ps("query|Optional keyword filter")},
		{"sandbox.execute", "POST /api/v1/codemode/execute", "Execute a sandboxed script directly", s.handleExecuteCode(), nil, ps("code*|JavaScript code to run in the isolated sandbox")},

		{"artifacts.list", "GET /api/v1/artifacts", "List stored artifacts", listEP("artifacts", func(r *http.Request) ([]brain.Artifact, error) {
			return s.Brain.Store.ListArtifacts(r.Context(), r.URL.Query().Get("project_id"), parseLimitQuery(r, 50))
		}), ps("project_id|Optional project ID filter", "limit|integer|Maximum artifacts to return"), nil},
		{"artifacts.upload", "POST /api/v1/artifacts", "Upload a local file as an artifact", s.handleUploadArtifact(), nil, nil},
		{"artifacts.get", "GET /api/v1/artifacts/{id}", "Inspect artifact metadata or verified bundle", func(w http.ResponseWriter, r *http.Request) { s.serveArtifact(w, r, false) }, nil, nil},
		{"artifacts.download", "GET /api/v1/artifacts/{id}/download", "Download raw artifact file content", func(w http.ResponseWriter, r *http.Request) { s.serveArtifact(w, r, true) }, nil, nil},

		{"models.quotas", "GET /api/v1/tanks", "List configured models, quota pools, and spend", s.tanksSnapshotHandler(false), ps("all|boolean|Include unconfigured and untiered models"), nil},
		{"models.select", "POST /api/v1/tanks/select", "Select foreground chat model", s.handleSelectModel(), nil, ps("model*|Logical model ID")},
		{"models.refresh", "POST /api/v1/tanks/refresh", "Trigger on-demand refresh of all quota probes", s.tanksSnapshotHandler(true), nil, nil},
		{"models.evaluations", "GET /api/v1/evaluations", "List recorded model evaluations", listEP("evaluations", func(r *http.Request) ([]brain.Evaluation, error) {
			return s.Brain.Store.ListEvaluations(r.Context(), r.URL.Query().Get("project_id"))
		}), nil, nil},
		{"models.evaluate", "POST /api/v1/evaluations", "Record a model evaluation", s.handleCreateEvaluation(), nil, nil},

		{"brain.claims", "GET /api/v1/brain/claims", "List stored message board notes", listEP("claims", func(r *http.Request) ([]brain.Claim, error) {
			q := r.URL.Query()
			limit, _ := strconv.Atoi(q.Get("limit"))
			return s.Brain.Store.ListClaimsFiltered(r.Context(), brain.ClaimFilter{
				Scope:      q.Get("scope"),
				Author:     q.Get("author"),
				Model:      q.Get("model"),
				ActiveOnly: q.Get("all") != "true",
				Limit:      limit,
			})
		}), ps("scope|Optional scope filter (global or project:<id>)", "author|Filter by note author", "model|Filter by exact model that wrote the note", "limit|integer|Maximum notes to return"), nil},
		{"brain.retain", "POST /api/v1/brain/retain", "Store a new durable memory claim", s.handleRetainClaim(), nil, ps("statement*|Claim statement to retain", "scope|Scope (global or project:<id>)", "layer|Memory layer (fact, decision, constraint, preference)", "confidence|number|Confidence score from 0 to 1")},
		{"brain.recall", "POST /api/v1/brain/recall", "Hybrid lexical and semantic memory recall", s.handleRecallClaims(), nil, ps("query*|Search query", "scope|Optional scope filter", "limit|integer|Maximum results")},
		{"brain.claim-status", "POST /api/v1/brain/claims/{id}/status", "Update or supersede a memory claim", s.handleUpdateClaimStatus(), nil, ps("status*|New claim status (active, superseded, archived)")},
		{"brain.reflect", "POST /api/v1/brain/reflect", "Refresh project memory context", s.handleReflectBrain(), nil, ps("project_id|Project slug", "scope|Optional scope")},
		{"brain.reindex", "POST /api/v1/brain/reindex", "Re-embed all active Brain claims using the configured embedding model", s.handleReindexBrain(), nil, ps("scope|Optional scope filter (global or project:<id>)")},
		{"brain.compact", "POST /api/v1/brain/compact", "Compact older stream history into memory claims", s.handleBrainCompact(), nil, ps("project_id|Project slug", "session_id|Session ID")},

		{"wake.decay", "POST /api/v1/momentum/decay-check", "Quietly park idle Building Spaces after 14 days without nagging cards", ep(http.StatusOK, func(r *http.Request) (any, error) {
			n, err := s.Workflows.RunGentleMomentumCheck(r.Context())
			return map[string]any{"parked_spaces": n, "decay_cards_created": 0}, err
		}), nil, nil},
		{"wake.check", "POST /api/v1/superpowers/wake-check", "Evaluate wake conditions on parked projects", ep(http.StatusOK, func(r *http.Request) (any, error) {
			woken, err := s.Workflows.EvaluateWakeConditions(r.Context(), s.CodeMode.Web)
			woken = nonNil(woken)
			return map[string]any{"woken_projects": woken, "count": len(woken)}, err
		}), nil, nil},
		{"harvest.get", "GET /api/v1/superpowers/harvest", "Get opt-in spare-quota harvest policy", ep(http.StatusOK, func(r *http.Request) (any, error) {
			return map[string]any{"policy": s.Workflows.GetHarvestPolicy(r.Context())}, nil
		}), nil, nil},
		{"harvest.set", "PUT /api/v1/superpowers/harvest", "Update opt-in spare-quota harvest policy", jsonEP(http.StatusOK, func(r *http.Request, req workflow.HarvestPolicy) (any, error) {
			saved, err := s.Workflows.SaveHarvestPolicy(r.Context(), req)
			return map[string]any{"policy": saved}, err
		}), nil, ps("enabled|boolean|Enable or disable spare-quota harvesting", "min_remaining_pct|number|Minimum remaining quota percentage", "window_before_reset_min|integer|Minutes before reset window", "max_used_ceiling_pct|number|Maximum used ceiling percentage", "max_runs_per_pass|integer|Max maintenance tasks per pass")},
		{"harvest.run", "POST /api/v1/superpowers/harvest/run", "Run spare-quota maintenance tasks", s.handleRunHarvest(), ps("force|boolean|Force run even outside reset window"), nil},

		{"acp.call", "POST /api/v1/acp", "JSON-RPC Agent Client Protocol over HTTP", jsonEP(http.StatusOK, func(r *http.Request, req jsonRPCReq) (any, error) { return s.dispatchACP(r.Context(), req), nil }), nil, nil},
		{"acp.ws", "GET /api/v1/acp/ws", "JSON-RPC Agent Client Protocol over WebSocket", s.handleACPWS, nil, nil},
	}

	s.routeSpecs = make([]apiRouteSpec, 0, len(pubRoutes)+len(apiRoutes))
	register := func(target *http.ServeMux, defs []routeDef) {
		for _, rt := range defs {
			target.HandleFunc(rt.pat, rt.fn)
			method, path, _ := strings.Cut(rt.pat, " ")
			tag, _, _ := strings.Cut(rt.op, ".")
			s.routeSpecs = append(s.routeSpecs, apiRouteSpec{OperationID: rt.op, Tag: tag, Method: method, Path: path, Summary: rt.summary, Query: rt.q, Body: rt.b})
		}
	}
	register(mux, pubRoutes)
	register(api, apiRoutes)
	if s.Metrics != nil && s.Metrics.Telemetry != nil {
		for _, rt := range s.routeSpecs {
			s.Metrics.Telemetry.InitHTTPRoute(rt.Method, rt.Path)
		}
	}
	mux.Handle("/api/v1/", s.Auth.Middleware(api))
	if s.CodeMode != nil {
		s.CodeMode.APIGet = agentPantheonGET(api)
	}

	// Embedded PWA SPA fallback with immutable caching on Vite hashed /assets/* bundles.
	if s.WebFS != nil {
		fileServer := http.FileServer(http.FS(s.WebFS))
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			p := firstNonEmptyStr(strings.TrimPrefix(r.URL.Path, "/"), "index.html")
			if f, err := s.WebFS.Open(p); err == nil {
				_ = f.Close()
				if strings.HasPrefix(r.URL.Path, "/assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			fileServer.ServeHTTP(w, r2)
		})
	} else {
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("pantheond is running"))
		})
	}
	return s.wrapMiddleware(mux)
}

var gzipWriterPool = sync.Pool{New: func() any { w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression); return w }}

func isCompressibleContentType(ct string) bool {
	base, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(ct)), ";")
	switch strings.TrimSpace(base) {
	case "application/json", "text/html", "text/css", "application/javascript", "text/javascript", "image/svg+xml", "text/plain":
		return true
	}
	return false
}

// respWriter unifies HTTP status recording and pooled gzip compression (strictly skipping SSE and WebSockets).
type respWriter struct {
	http.ResponseWriter
	status                    int
	allowGzip, decided, useGz bool
	gz                        *gzip.Writer
}

func (rw *respWriter) WriteHeader(code int) {
	if !rw.decided {
		rw.decided, rw.status = true, code
		h := rw.Header()
		if rw.allowGzip && code != http.StatusNoContent && code != http.StatusNotModified &&
			h.Get("Content-Encoding") == "" && isCompressibleContentType(h.Get("Content-Type")) {
			rw.useGz = true
			h.Del("Content-Length")
			h.Set("Content-Encoding", "gzip")
			h.Add("Vary", "Accept-Encoding")
			rw.gz = gzipWriterPool.Get().(*gzip.Writer)
			rw.gz.Reset(rw.ResponseWriter)
		}
	}
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *respWriter) Write(p []byte) (int, error) {
	if !rw.decided {
		if rw.Header().Get("Content-Type") == "" {
			rw.Header().Set("Content-Type", http.DetectContentType(p))
		}
		rw.WriteHeader(http.StatusOK)
	}
	if rw.useGz {
		return rw.gz.Write(p)
	}
	return rw.ResponseWriter.Write(p)
}

func (rw *respWriter) Flush() {
	if rw.useGz && rw.gz != nil {
		_ = rw.gz.Flush()
	}
	if f, ok := rw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (rw *respWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := rw.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("hijack unsupported")
}

func (rw *respWriter) Unwrap() http.ResponseWriter { return rw.ResponseWriter }

func (rw *respWriter) close() {
	if rw.gz != nil {
		_ = rw.gz.Close()
		gzipWriterPool.Put(rw.gz)
		rw.gz = nil
	}
}

func (s *Server) wrapMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		tc := telemetry.ExtractOrNewTrace(r)
		r = r.WithContext(telemetry.WithTraceContext(r.Context(), tc))

		h := w.Header()
		if tp := tc.FormatTraceParent(); tp != "" {
			h.Set("traceparent", tp)
		}
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if strings.HasPrefix(r.URL.Path, "/preview/") {
			h.Set("X-Frame-Options", "SAMEORIGIN")
		} else {
			h.Set("X-Frame-Options", "DENY")
		}
		allowGzip := r.Header.Get("Upgrade") == "" &&
			strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") &&
			!strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream") &&
			!strings.HasPrefix(r.URL.Path, "/git/") &&
			!strings.HasPrefix(r.URL.Path, "/api/v1/blobs") &&
			r.URL.Path != "/api/v1/agui/stream" &&
			r.URL.Path != "/api/v1/realtime" &&
			r.URL.Path != "/api/v1/events"
		rw := &respWriter{ResponseWriter: w, status: http.StatusOK, allowGzip: allowGzip}
		defer rw.close()
		next.ServeHTTP(rw, r)
		dur := time.Since(start)
		if s.Metrics != nil && s.Metrics.Telemetry != nil {
			s.Metrics.Telemetry.ObserveHTTP(r.Method, r.URL.Path, rw.status, dur)
		} else if s.Metrics != nil {
			s.Metrics.HTTPRequests.WithLabelValues(r.Method, normalizeMetricPath(r.URL.Path), strconv.Itoa(rw.status)).Inc()
		}
		if r.URL.Path != "/healthz" && r.URL.Path != "/readyz" && r.URL.Path != "/metrics" &&
			r.URL.Path != "/api/v1/realtime" && r.URL.Path != "/api/v1/agui/stream" && r.URL.Path != "/api/v1/events" {
			if rw.status >= 500 {
				s.Logger.Error("http_request", "trace_id", tc.TraceID, "method", r.Method, "path", redact.RedactText(r.URL.Path), "status", rw.status, "duration_ms", dur.Milliseconds())
			} else if rw.status >= 400 {
				s.Logger.Warn("http_request", "trace_id", tc.TraceID, "method", r.Method, "path", redact.RedactText(r.URL.Path), "status", rw.status, "duration_ms", dur.Milliseconds())
			} else if dur >= time.Second {
				s.Logger.Info("http_request", "trace_id", tc.TraceID, "method", r.Method, "path", redact.RedactText(r.URL.Path), "status", rw.status, "duration_ms", dur.Milliseconds())
			}
		}
	})
}

// --- Shared generic handler & concurrency helpers ---

func runParallel(fns ...func()) {
	var wg sync.WaitGroup
	wg.Add(len(fns))
	for _, fn := range fns {
		go func() { defer wg.Done(); fn() }()
	}
	wg.Wait()
}

type httpErr struct {
	code int
	err  error
}

func (e httpErr) Error() string { return e.err.Error() }
func (e httpErr) Unwrap() error { return e.err }

func errStatus(code int, format string, args ...any) error {
	return httpErr{code, fmt.Errorf(format, args...)}
}

func wrapErr(code int, err error) error {
	if err == nil {
		return nil
	}
	return httpErr{code, err}
}

func wrapNotFound(err error, kind, id string, fallback int) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return errStatus(http.StatusNotFound, "%s %q not found", kind, id)
	}
	return httpErr{fallback, err}
}

func writeEP(w http.ResponseWriter, okCode int, v any, err error) {
	if err != nil {
		code := http.StatusInternalServerError
		if he, ok := errors.AsType[httpErr](err); ok {
			code, err = he.code, he.err
		}
		writeDomainError(w, code, err)
		return
	}
	writeJSON(w, okCode, v)
}

func ep(okCode int, fn func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { v, err := fn(r); writeEP(w, okCode, v, err) }
}

func jsonEP[Req any](okCode int, fn func(*http.Request, Req) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if req, ok := decodeJSON[Req](w, r); ok {
			v, err := fn(r, req)
			writeEP(w, okCode, v, err)
		}
	}
}

func listEP[T any](key string, fn func(*http.Request) ([]T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		items, err := fn(r)
		writeEP(w, http.StatusOK, map[string]any{key: nonNil(items)}, err)
	}
}

func decodeJSON[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
	var v T
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		writeDomainError(w, http.StatusBadRequest, err)
		return v, false
	}
	return v, true
}

func decodeOptionalJSON[T any](r *http.Request) T {
	var v T
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&v)
	}
	return v
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) appendEventJSON(ctx context.Context, sessionID, projectID string, kind brain.EventKind, data map[string]any) (*brain.Event, error) {
	b, _ := json.Marshal(data)
	ev := &brain.Event{SessionID: sessionID, ProjectID: projectID, Kind: kind, Payload: b}
	return ev, s.Brain.Store.AppendEvent(ctx, ev)
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// --- System & ACP handlers ---

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if err := s.Brain.Store.Ping(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "degraded", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "database_driver": s.Brain.Store.Driver()})
}

type jsonRPCReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type jsonRPCResp struct {
	JSONRPC string        `json:"jsonrpc"`
	ID      any           `json:"id"`
	Result  any           `json:"result,omitempty"`
	Error   *jsonRPCError `json:"error,omitempty"`
}

func (s *Server) dispatchACP(ctx context.Context, req jsonRPCReq) jsonRPCResp {
	resp := jsonRPCResp{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": 1, "agentInfo": map[string]any{"name": "pantheond", "version": s.Version},
			"agentCapabilities": map[string]any{"promptCapabilities": map[string]any{"embeddedContext": true}},
		}
	case "session/new":
		resp.Result = map[string]any{"sessionId": brain.NewID()}
	case "session/prompt":
		var params struct {
			SessionID, ProjectID, Model string
			Fork                        bool
			Prompt                      []struct{ Type, Text string }
		}
		_ = json.Unmarshal(req.Params, &params)
		var parts []string
		for _, p := range params.Prompt {
			if p.Text != "" {
				parts = append(parts, p.Text)
			}
		}
		turnRes, err := s.runMouthTurnWithObserver(ctx, chatRequest{
			SessionID: params.SessionID, ProjectID: params.ProjectID,
			Message: strings.Join(parts, "\n"), Model: params.Model, Fork: params.Fork,
		}, nil)
		if err != nil {
			resp.Error = &jsonRPCError{Code: -32000, Message: err.Error()}
			return resp
		}
		resp.Result = map[string]any{"stopReason": "end_turn", "text": turnRes.Text, "model": turnRes.Model, "tool_traces": turnRes.ToolTraces}
	default:
		resp.Error = &jsonRPCError{Code: -32601, Message: "method not found: " + req.Method}
	}
	return resp
}

func (s *Server) handleACPWS(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	for {
		var req jsonRPCReq
		if conn.ReadJSON(&req) != nil || conn.WriteJSON(s.dispatchACP(r.Context(), req)) != nil {
			return
		}
	}
}

func normalizeMetricPath(p string) string {
	for _, pref := range []string{"/api/v1/projects/", "/api/v1/runs/", "/api/v1/artifacts/"} {
		if strings.HasPrefix(p, pref) {
			return pref + ":id"
		}
	}
	return p
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	b := []byte(s[:maxBytes])
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return string(b)
}
