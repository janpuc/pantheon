package protocol

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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
	"github.com/janpuc/pantheon/internal/mcpserver"
	"github.com/janpuc/pantheon/internal/notify"
	"github.com/janpuc/pantheon/internal/router"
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

func NewBroker() *Broker {
	return &Broker{
		subscribers: make(map[chan AGUIEvent]struct{}),
	}
}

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
	ev := AGUIEvent{
		Type:      eventType,
		Timestamp: time.Now().UTC().UnixMilli(),
		Data:      data,
	}
	b.mu.RLock()
	for ch := range b.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
	b.mu.RUnlock()
}

// Metrics holds Prometheus observability counters and gauges.
type Metrics struct {
	HTTPRequests       *prometheus.CounterVec
	CodeModeExecs      *prometheus.CounterVec
	RunsTotal          *prometheus.CounterVec
	LLMTokens          *prometheus.CounterVec
	InboxOpen          prometheus.Gauge
	TankRemainingPct   *prometheus.GaugeVec
	TankResetTimestamp *prometheus.GaugeVec
	QuotaProbeOK       *prometheus.GaugeVec
}

func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		HTTPRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_http_requests_total",
			Help: "Total HTTP API requests handled by pantheond.",
		}, []string{"method", "path", "status"}),
		CodeModeExecs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_codemode_executions_total",
			Help: "Total QuickJS-WASM execute_code invocations.",
		}, []string{"outcome"}),
		RunsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_runs_total",
			Help: "Total worker runs dispatched.",
		}, []string{"driver", "status"}),
		LLMTokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_llm_tokens_total",
			Help: "Total LLM tokens consumed by model and kind.",
		}, []string{"model", "kind"}),
		InboxOpen: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "pantheon_inbox_cards_open",
			Help: "Current number of open human decision cards in Inbox.",
		}),
		TankRemainingPct: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pantheon_tank_remaining_pct",
			Help: "Remaining quota percentage for a subscription or flat-rate pool window.",
		}, []string{"pool", "window"}),
		TankResetTimestamp: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pantheon_tank_reset_timestamp_seconds",
			Help: "Unix timestamp when a pool quota window resets.",
		}, []string{"pool", "window"}),
		QuotaProbeOK: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pantheon_quota_probe_ok",
			Help: "1 when the last quota probe for a pool succeeded cleanly, 0 on parse_error or stale failure.",
		}, []string{"pool"}),
	}
	if reg != nil {
		reg.MustRegister(
			m.HTTPRequests, m.CodeModeExecs, m.RunsTotal, m.LLMTokens, m.InboxOpen,
			m.TankRemainingPct, m.TankResetTimestamp, m.QuotaProbeOK,
		)
	}
	return m
}

// ObserveQuota updates Prometheus tank quota and probe health gauges.
func (m *Metrics) ObserveQuota(pool string, ok bool, windows []usage.QuotaWindow, effectiveRem float64, nextReset *time.Time) {
	if m == nil {
		return
	}
	if ok {
		m.QuotaProbeOK.WithLabelValues(pool).Set(1)
	} else {
		m.QuotaProbeOK.WithLabelValues(pool).Set(0)
	}
	m.TankRemainingPct.WithLabelValues(pool, "effective").Set(effectiveRem)
	if nextReset != nil {
		m.TankResetTimestamp.WithLabelValues(pool, "effective").Set(float64(nextReset.Unix()))
	}
	for _, w := range windows {
		winLabel := w.Label
		if w.ModelScope != "" {
			winLabel = w.Label + ":" + w.ModelScope
		}
		m.TankRemainingPct.WithLabelValues(pool, winLabel).Set(w.RemainingPct)
		if w.ResetAt != nil {
			m.TankResetTimestamp.WithLabelValues(pool, winLabel).Set(float64(w.ResetAt.Unix()))
		}
	}
}

// EndpointInfo describes one registered HTTP API endpoint returned by GET /api/v1/endpoints.
type EndpointInfo struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Summary string `json:"summary"`
}

// Server serves the Pantheon HTTP API, AG-UI SSE stream, ACP JSON-RPC, internal MCP server, and embedded PWA.
type Server struct {
	Brain          *brain.Engine
	Router         *router.Router
	CodeMode       *codemode.Engine
	Engines        *engine.Registry
	Workflows      *workflow.Manager
	Auth           *auth.Authenticator
	Broker         *Broker
	Metrics        *Metrics
	Usage          *usage.Manager
	WebPush        *notify.WebPushNotifier
	PublicURL      string
	WebFS          fs.FS
	InternalMCP    string
	InternalMCPTok string
	SubRunnerURL   string
	SubRunnerToken string
	Namespace      string
	Version        string
	Logger         *slog.Logger
	LocalBridges   *LocalBridgeRegistry

	localBridgeOnce sync.Once
	upgrader        websocket.Upgrader
	endpoints  []EndpointInfo
	routeSpecs []apiRouteSpec

	speedMu    sync.RWMutex
	modelSpeed map[string]modelSpeedStat
}

type modelSpeedStat struct {
	Samples    int
	AvgTokSec  float64
	LastTokSec float64
	LastTTFTMs int64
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
	st.LastTokSec = tokSec
	st.LastTTFTMs = ttftMs
	s.modelSpeed[model] = st
}

func (s *Server) getModelSpeed(model string) (float64, int64) {
	s.speedMu.RLock()
	defer s.speedMu.RUnlock()
	if s.modelSpeed == nil {
		return 0, 0
	}
	st := s.modelSpeed[model]
	return st.AvgTokSec, st.LastTTFTMs
}

// Handler constructs the complete HTTP mux with auth middleware and static SPA fallback.
func (s *Server) Handler() http.Handler {
	if s.Logger == nil {
		s.Logger = slog.Default()
	}
	if s.Broker == nil {
		s.Broker = NewBroker()
	}
	s.upgrader = websocket.Upgrader{
		CheckOrigin: checkSameOriginWS,
	}

	mux := http.NewServeMux()
	var catalog []EndpointInfo
	var specs []apiRouteSpec
	reg := func(target *http.ServeMux, spec apiRouteSpec, fn http.HandlerFunc) {
		target.HandleFunc(spec.Method+" "+spec.Path, fn)
		catalog = append(catalog, EndpointInfo{Method: spec.Method, Path: spec.Path, Summary: spec.Summary})
		specs = append(specs, spec)
	}

	// Unauthenticated health, metrics, interactive API docs shell, and auth endpoints.
	mux.HandleFunc("GET /api/docs", s.handleAPIDocsHTML)
	reg(mux, apiRouteSpec{OperationID: "system.health", Tag: "system", Method: http.MethodGet, Path: "/healthz", Summary: "Server health and version check"}, s.handleHealthz)
	reg(mux, apiRouteSpec{OperationID: "system.ready", Tag: "system", Method: http.MethodGet, Path: "/readyz", Summary: "Server readiness check"}, s.handleReadyz)
	mux.Handle("GET /metrics", promhttp.Handler())
	reg(mux, apiRouteSpec{OperationID: "auth.me", Tag: "auth", Method: http.MethodGet, Path: "/api/v1/auth/me", Summary: "Current authentication state and mode"}, s.Auth.HandleAuthInfo)
	mux.HandleFunc("GET /api/v1/auth/oidc/login", s.Auth.HandleOIDCLogin)
	mux.HandleFunc("GET /api/v1/auth/oidc/callback", s.Auth.HandleOIDCCallback)
	reg(mux, apiRouteSpec{OperationID: "auth.logout", Tag: "auth", Method: http.MethodPost, Path: "/api/v1/auth/logout", Summary: "Clear current browser session"}, s.Auth.HandleLogout)

	// Internal pantheon-codemode StreamableHTTP MCP server (mounted at both /mcp and /mcp/codemode).
	// Mouth-only local bridge lookup: only interactive turns with an active local_session receive local.* tools.
	rawMCPHandler := mcpserver.HTTPHandler(s.CodeMode, s.Version)
	mcpHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sid := strings.TrimSpace(r.URL.Query().Get("local_session")); sid != "" {
			if br := s.localBridges().Get(sid); br != nil {
				r = r.WithContext(codemode.WithLocalBridge(r.Context(), br))
			}
		}
		rawMCPHandler.ServeHTTP(w, r)
	})
	mux.Handle("/mcp", s.Auth.Middleware(mcpHandler))
	mux.Handle("/mcp/codemode", s.Auth.Middleware(mcpHandler))

	// External Workspace StreamableHTTP MCP server (/mcp/workspace) with typed workspace tools + Code Mode.
	workspaceMCPHandler := mcpserver.WorkspaceHTTPHandler(s.CodeMode, &protocolWorkspaceBackend{srv: s}, s.Version)
	mux.Handle("/mcp/workspace", s.Auth.Middleware(workspaceMCPHandler))

	// Live sandboxed web artifact previews at /preview/{runID}/...
	previewMux := http.NewServeMux()
	previewMux.HandleFunc("GET /preview/{runID}/{path...}", s.handlePreviewRun)
	mux.Handle("/preview/", s.Auth.Middleware(previewMux))

	// Authenticated API mux.
	api := http.NewServeMux()
	reg(api, apiRouteSpec{OperationID: "system.openapi", Tag: "system", Method: http.MethodGet, Path: "/api/v1/openapi.json", Summary: "OpenAPI 3.1.0 JSON specification"}, s.handleOpenAPISpec)
	reg(api, apiRouteSpec{OperationID: "system.endpoints", Tag: "system", Method: http.MethodGet, Path: "/api/v1/endpoints", Summary: "List all registered HTTP API endpoints"}, s.handleListEndpoints)
	reg(api, apiRouteSpec{OperationID: "status.get", Tag: "status", Method: http.MethodGet, Path: "/api/v1/status", Summary: "Control plane status, voice, quotas, runs, and counts"}, s.handleStatus)
	reg(api, apiRouteSpec{OperationID: "auth.subscriptions", Tag: "auth", Method: http.MethodGet, Path: "/api/v1/auth/subscriptions", Summary: "Subscription CLI runner reachability and login status"}, s.handleSubscriptions)

	reg(api, apiRouteSpec{OperationID: "projects.list", Tag: "projects", Method: http.MethodGet, Path: "/api/v1/projects", Summary: "List all projects"}, s.handleListProjects)
	reg(api, apiRouteSpec{OperationID: "projects.create", Tag: "projects", Method: http.MethodPost, Path: "/api/v1/projects", Summary: "Create or update a project", Body: []apiParamSpec{
		{Name: "id", Type: "string", Description: "Unique project slug", Required: true},
		{Name: "name", Type: "string", Description: "Display name"},
		{Name: "stage", Type: "string", Description: "Lifecycle stage (spark, shaping, building, shipping, maintaining, parked)"},
		{Name: "repo_url", Type: "string", Description: "Primary Git repository URL"},
		{Name: "default_branch", Type: "string", Description: "Default Git branch"},
		{Name: "wake_condition", Type: "string", Description: "Optional wake condition when parked"},
	}}, s.handleCreateProject)
	reg(api, apiRouteSpec{OperationID: "projects.get", Tag: "projects", Method: http.MethodGet, Path: "/api/v1/projects/{id}", Summary: "Get project details, runs, tasks, and context"}, s.handleGetProject)
	reg(api, apiRouteSpec{OperationID: "projects.delete", Tag: "projects", Method: http.MethodDelete, Path: "/api/v1/projects/{id}", Summary: "Delete a project and its tasks, runs, and claims"}, s.handleDeleteProject)
	reg(api, apiRouteSpec{OperationID: "projects.stage", Tag: "projects", Method: http.MethodPost, Path: "/api/v1/projects/{id}/stage", Summary: "Transition project lifecycle stage or wake condition", Body: []apiParamSpec{
		{Name: "stage", Type: "string", Description: "Target lifecycle stage", Required: true},
		{Name: "wake_condition", Type: "string", Description: "Optional wake trigger (after:24h, inbox_clear, url:...)"},
	}}, s.handleTransitionStage)
	reg(api, apiRouteSpec{OperationID: "projects.compile", Tag: "projects", Method: http.MethodPost, Path: "/api/v1/projects/{id}/compile", Summary: "Compile project memory context"}, s.handleCompileProject)
	reg(api, apiRouteSpec{OperationID: "projects.repos", Tag: "projects", Method: http.MethodPut, Path: "/api/v1/projects/{id}/repos", Summary: "Update linked Git repositories for a project", Body: []apiParamSpec{
		{Name: "repos", Type: "array", Description: "Array of repository objects ({name, url, default_branch, role})", Required: true},
	}}, s.handleUpdateProjectRepos)
	reg(api, apiRouteSpec{OperationID: "projects.split", Tag: "projects", Method: http.MethodPost, Path: "/api/v1/projects/{id}/split", Summary: "Split a project into two projects transactionally", Body: []apiParamSpec{
		{Name: "new_project_id", Type: "string", Description: "New project slug", Required: true},
		{Name: "new_name", Type: "string", Description: "Display name for new project"},
		{Name: "repo_urls", Type: "array", Description: "Repo URLs to move to the new project"},
		{Name: "task_ids", Type: "array", Description: "Task IDs to move"},
		{Name: "claim_ids", Type: "array", Description: "Memory claim IDs to move"},
	}}, s.handleSplitProject)

	reg(api, apiRouteSpec{OperationID: "sparks.create", Tag: "sparks", Method: http.MethodPost, Path: "/api/v1/sparks", Summary: "Capture a spark and optionally start a build", Body: []apiParamSpec{
		{Name: "idea", Type: "string", Description: "Idea description and constraints", Required: true},
		{Name: "title", Type: "string", Description: "Optional short project title"},
		{Name: "auto_build", Type: "boolean", Description: "Immediately dispatch a worker build run"},
	}}, s.handleCreateSpark)

	reg(api, apiRouteSpec{OperationID: "inbox.list", Tag: "inbox", Method: http.MethodGet, Path: "/api/v1/inbox", Summary: "List open Inbox decision cards"}, s.handleListInbox)
	reg(api, apiRouteSpec{OperationID: "inbox.decide", Tag: "inbox", Method: http.MethodPost, Path: "/api/v1/inbox/{id}/decide", Summary: "Resolve an Inbox card (approve, iterate, or park)", Body: []apiParamSpec{
		{Name: "choice", Type: "string", Description: "Decision choice (approve, iterate, park, retry)", Required: true},
		{Name: "notes", Type: "string", Description: "Optional feedback or iteration instructions"},
		{Name: "ship_pr", Type: "boolean", Description: "Also open a GitHub pull request on approval"},
		{Name: "repo_url", Type: "string", Description: "Optional repository URL override"},
		{Name: "base_branch", Type: "string", Description: "Target base branch"},
		{Name: "branch_name", Type: "string", Description: "Head branch name"},
		{Name: "draft", Type: "boolean", Description: "Open pull request as draft"},
	}}, s.handleDecideInbox)
	reg(api, apiRouteSpec{OperationID: "inbox.audit", Tag: "inbox", Method: http.MethodPost, Path: "/api/v1/inbox/{id}/audit", Summary: "Run opt-in cross-family blocker audit on a card"}, s.handleAuditInbox)
	reg(api, apiRouteSpec{OperationID: "inbox.ship", Tag: "inbox", Method: http.MethodPost, Path: "/api/v1/inbox/{id}/ship", Summary: "Scan for secrets and open a GitHub pull request", Body: []apiParamSpec{
		{Name: "repo_url", Type: "string", Description: "Override GitHub repository URL"},
		{Name: "base_branch", Type: "string", Description: "Base branch (default main)"},
		{Name: "branch_name", Type: "string", Description: "Head branch name"},
		{Name: "title", Type: "string", Description: "Pull request title"},
		{Name: "draft", Type: "boolean", Description: "Open pull request as draft"},
	}}, s.handleShipInbox)

	reg(api, apiRouteSpec{OperationID: "push.key", Tag: "push", Method: http.MethodGet, Path: "/api/v1/push/vapid-public-key", Summary: "Get Web Push public key and subscription count"}, s.handleGetVAPIDPublicKey)
	reg(api, apiRouteSpec{OperationID: "push.subscribe", Tag: "push", Method: http.MethodPost, Path: "/api/v1/push/subscribe", Summary: "Register a browser Web Push subscription", Body: []apiParamSpec{
		{Name: "endpoint", Type: "string", Description: "Push endpoint URL", Required: true},
	}}, s.handlePushSubscribe)
	reg(api, apiRouteSpec{OperationID: "push.unsubscribe", Tag: "push", Method: http.MethodDelete, Path: "/api/v1/push/subscribe", Summary: "Remove a browser Web Push subscription", Query: []apiParamSpec{
		{Name: "endpoint", Type: "string", Description: "Push endpoint URL to remove", Required: true},
	}}, s.handlePushUnsubscribe)
	reg(api, apiRouteSpec{OperationID: "push.test", Tag: "push", Method: http.MethodPost, Path: "/api/v1/push/test", Summary: "Send a test push notification to registered devices"}, s.handlePushTest)

	reg(api, apiRouteSpec{OperationID: "stream.events", Tag: "stream", Method: http.MethodGet, Path: "/api/v1/stream/events", Summary: "List recent Stream events", Query: []apiParamSpec{
		{Name: "session_id", Type: "string", Description: "Session ID (default 'default')"},
		{Name: "project_id", Type: "string", Description: "Optional project ID filter"},
		{Name: "limit", Type: "integer", Description: "Maximum events to return"},
	}}, s.handleListEvents)
	reg(api, apiRouteSpec{OperationID: "stream.chat", Tag: "stream", Method: http.MethodPost, Path: "/api/v1/stream/chat", Summary: "Send a Stream prompt or quick question", Body: []apiParamSpec{
		{Name: "message", Type: "string", Description: "Prompt text", Required: true},
		{Name: "project_id", Type: "string", Description: "Optional project context"},
		{Name: "model", Type: "string", Description: "Optional explicit model override"},
		{Name: "fork", Type: "boolean", Description: "Run as quick question without saving to thread"},
		{Name: "local_context", Type: "object", Description: "Optional local workspace metadata and @referenced files"},
	}}, s.handleChat)
	reg(api, apiRouteSpec{OperationID: "stream.undo", Tag: "stream", Method: http.MethodPost, Path: "/api/v1/stream/undo", Summary: "Undo the last Stream turn", Body: []apiParamSpec{
		{Name: "session_id", Type: "string", Description: "Session ID"},
		{Name: "project_id", Type: "string", Description: "Optional project ID"},
	}}, s.handleUndoLastTurn)
	reg(api, apiRouteSpec{OperationID: "stream.suggest", Tag: "stream", Method: http.MethodPost, Path: "/api/v1/stream/suggest", Summary: "Suggest inline ghost-text completion for the Stream composer", Body: []apiParamSpec{
		{Name: "project_id", Type: "string", Description: "Optional mounted project ID for hot context"},
		{Name: "prefix", Type: "string", Description: "Current composer text before the cursor", Required: true},
		{Name: "local_dir", Type: "string", Description: "Optional short path or basename of pinned local workspace"},
		{Name: "git_branch", Type: "string", Description: "Optional active git branch in the pinned local workspace"},
		{Name: "recent_files", Type: "array", Description: "Optional list of up to 6 recently referenced or edited filenames"},
		{Name: "last_local_cmd", Type: "string", Description: "Optional summary of the most recent local command, exit code, and output snippet"},
		{Name: "mode", Type: "string", Description: "Optional composer mode: normal, question, command, or next_step"},
	}}, s.handleSuggestStream)
	reg(api, apiRouteSpec{OperationID: "micro.classify_cmd", Tag: "micro", Method: http.MethodPost, Path: "/api/v1/micro/classify-cmd", Summary: "Classify shell command risk level and produce a concise human gloss", Body: []apiParamSpec{
		{Name: "command", Type: "string", Description: "Shell command to classify", Required: true},
		{Name: "cwd", Type: "string", Description: "Optional working directory"},
	}}, s.handleMicroClassifyCmd)
	reg(api, apiRouteSpec{OperationID: "micro.triage_output", Tag: "micro", Method: http.MethodPost, Path: "/api/v1/micro/triage-output", Summary: "Summarize the root cause of a failed local command in 12 words or fewer", Body: []apiParamSpec{
		{Name: "command", Type: "string", Description: "Shell command that failed", Required: true},
		{Name: "exit_code", Type: "integer", Description: "Non-zero exit code"},
		{Name: "output", Type: "string", Description: "Combined command output", Required: true},
	}}, s.handleMicroTriageOutput)
	reg(api, apiRouteSpec{OperationID: "micro.tab_title", Tag: "micro", Method: http.MethodPost, Path: "/api/v1/micro/tab-title", Summary: "Generate a concise 2 to 4 word semantic terminal tab title", Body: []apiParamSpec{
		{Name: "prompt", Type: "string", Description: "User prompt"},
		{Name: "reply_snippet", Type: "string", Description: "Assistant reply snippet"},
		{Name: "project", Type: "string", Description: "Optional mounted project ID"},
	}}, s.handleMicroTabTitle)
	reg(api, apiRouteSpec{OperationID: "stream.promote", Tag: "stream", Method: http.MethodPost, Path: "/api/v1/stream/promote", Summary: "Promote an ephemeral Side-Peek exchange into the main Stream", Body: []apiParamSpec{
		{Name: "session_id", Type: "string", Description: "Session ID (default 'default')"},
		{Name: "project_id", Type: "string", Description: "Optional mounted project ID"},
		{Name: "question", Type: "string", Description: "Single turn question (optional if turns array is supplied)"},
		{Name: "answer", Type: "string", Description: "Single turn answer (optional if turns array is supplied)"},
		{Name: "model", Type: "string", Description: "Optional model ID"},
		{Name: "role", Type: "string", Description: "Optional work role"},
		{Name: "turns", Type: "array", Description: "Ordered list of {question, answer, model, role} Side-Peek turns to append"},
	}}, s.handlePromotePeek)
	reg(api, apiRouteSpec{OperationID: "stream.local_cmd", Tag: "stream", Method: http.MethodPost, Path: "/api/v1/stream/local-cmd", Summary: "Record a local shell command and output in Stream history for the Mouth", Body: []apiParamSpec{
		{Name: "session_id", Type: "string", Description: "Session ID (default 'default')"},
		{Name: "project_id", Type: "string", Description: "Optional mounted project ID"},
		{Name: "command", Type: "string", Description: "Shell command executed locally", Required: true},
		{Name: "cwd", Type: "string", Description: "Local working directory"},
		{Name: "exit_code", Type: "integer", Description: "Process exit status code"},
		{Name: "duration_ms", Type: "integer", Description: "Execution duration in milliseconds"},
		{Name: "output", Type: "string", Description: "Combined stdout/stderr output (capped at 32 KiB)"},
		{Name: "truncated", Type: "boolean", Description: "Whether output was truncated"},
	}}, s.handleLocalCmd)
	api.HandleFunc("GET /api/v1/local/bridge", s.handleLocalBridge)
	reg(api, apiRouteSpec{OperationID: "models.compare", Tag: "models", Method: http.MethodPost, Path: "/api/v1/stream/compare", Summary: "Compare two models side by side", Body: []apiParamSpec{
		{Name: "message", Type: "string", Description: "Prompt to compare", Required: true},
		{Name: "model_a", Type: "string", Description: "First model ID", Required: true},
		{Name: "model_b", Type: "string", Description: "Second model ID", Required: true},
		{Name: "project_id", Type: "string", Description: "Optional project context"},
	}}, s.handleCompareModels)
	reg(api, apiRouteSpec{OperationID: "models.vote", Tag: "models", Method: http.MethodPost, Path: "/api/v1/compare/vote", Summary: "Record a winner vote for an A/B model comparison", Body: []apiParamSpec{
		{Name: "model", Type: "string", Description: "Winning model ID", Required: true},
		{Name: "role", Type: "string", Description: "Work role (chat, code, fast, deep, review)"},
	}}, s.handleCompareVote)
	reg(api, apiRouteSpec{OperationID: "stream.agui", Tag: "stream", Method: http.MethodGet, Path: "/api/v1/agui/stream", Summary: "Subscribe to live server-sent events"}, s.handleAGUIStream)

	reg(api, apiRouteSpec{OperationID: "runs.list", Tag: "runs", Method: http.MethodGet, Path: "/api/v1/runs", Summary: "List worker runs", Query: []apiParamSpec{
		{Name: "project_id", Type: "string", Description: "Optional project ID filter"},
		{Name: "limit", Type: "integer", Description: "Maximum runs to return"},
	}}, s.handleListRuns)
	reg(api, apiRouteSpec{OperationID: "runs.start", Tag: "runs", Method: http.MethodPost, Path: "/api/v1/runs", Summary: "Start a durable worker run", Body: []apiParamSpec{
		{Name: "project_id", Type: "string", Description: "Target project slug", Required: true},
		{Name: "brief", Type: "string", Description: "Build brief and acceptance criteria", Required: true},
		{Name: "role", Type: "string", Description: "Work role (code or deep)"},
		{Name: "model", Type: "string", Description: "Optional explicit model override"},
		{Name: "request_audit", Type: "boolean", Description: "Run opt-in cross-family blocker audit after checks"},
		{Name: "repo_url", Type: "string", Description: "Optional Git repository URL to clone"},
		{Name: "branch", Type: "string", Description: "Optional Git branch name"},
	}}, s.handleStartRun)
	reg(api, apiRouteSpec{OperationID: "runs.race", Tag: "runs", Method: http.MethodPost, Path: "/api/v1/runs/race", Summary: "Race two models in parallel worker runs", Body: []apiParamSpec{
		{Name: "project_id", Type: "string", Description: "Target project slug", Required: true},
		{Name: "brief", Type: "string", Description: "Build brief", Required: true},
		{Name: "title", Type: "string", Description: "Optional race title"},
		{Name: "model_a", Type: "string", Description: "First model ID"},
		{Name: "model_b", Type: "string", Description: "Second model ID"},
		{Name: "repo_url", Type: "string", Description: "Optional Git repository URL"},
		{Name: "branch", Type: "string", Description: "Optional Git branch"},
	}}, s.handleStartRace)
	reg(api, apiRouteSpec{OperationID: "runs.get", Tag: "runs", Method: http.MethodGet, Path: "/api/v1/runs/{id}", Summary: "Get worker run status and verdict"}, s.handleGetRun)
	reg(api, apiRouteSpec{OperationID: "runs.steps", Tag: "runs", Method: http.MethodGet, Path: "/api/v1/runs/{id}/steps", Summary: "Get live Step Rail and steering notes for a run"}, s.handleGetRunSteps)
	reg(api, apiRouteSpec{OperationID: "runs.steer", Tag: "runs", Method: http.MethodPost, Path: "/api/v1/runs/{id}/steer", Summary: "Inject a mid-run steering note into an active run", Body: []apiParamSpec{
		{Name: "message", Type: "string", Description: "Steering instruction for the active worker", Required: true},
	}}, s.handleSteerRun)
	reg(api, apiRouteSpec{OperationID: "runs.cancel", Tag: "runs", Method: http.MethodPost, Path: "/api/v1/runs/{id}/cancel", Summary: "Cancel an active worker run"}, s.handleCancelRun)

	reg(api, apiRouteSpec{OperationID: "models.policy", Tag: "models", Method: http.MethodGet, Path: "/api/v1/policy", Summary: "Get 5-role model routing policy", Query: []apiParamSpec{
		{Name: "project_id", Type: "string", Description: "Optional project ID to resolve overrides for"},
	}}, s.handleGetPolicy)
	reg(api, apiRouteSpec{OperationID: "models.policy-set", Tag: "models", Method: http.MethodPut, Path: "/api/v1/policy", Summary: "Save a global or per-project model role override", Body: []apiParamSpec{
		{Name: "role", Type: "string", Description: "Work role (chat, code, fast, deep, review)", Required: true},
		{Name: "primary_model", Type: "string", Description: "Primary model ID", Required: true},
		{Name: "scope", Type: "string", Description: "Policy scope (global or project:<id>)"},
		{Name: "project_id", Type: "string", Description: "Project slug shortcut for scope"},
		{Name: "fallbacks", Type: "array", Description: "Ordered fallback model IDs"},
		{Name: "enabled", Type: "boolean", Description: "Whether this role policy is enabled"},
	}}, s.handleSavePolicy)
	reg(api, apiRouteSpec{OperationID: "models.policy-delete", Tag: "models", Method: http.MethodDelete, Path: "/api/v1/policy", Summary: "Delete a model role override", Query: []apiParamSpec{
		{Name: "scope", Type: "string", Description: "Policy scope (global or project:<id>)"},
		{Name: "project_id", Type: "string", Description: "Project slug shortcut for scope"},
		{Name: "role", Type: "string", Description: "Work role to reset", Required: true},
	}}, s.handleDeletePolicy)
	reg(api, apiRouteSpec{OperationID: "models.scoreboard", Tag: "models", Method: http.MethodGet, Path: "/api/v1/scoreboard", Summary: "Get personal model scoreboard and savings"}, s.handleGetScoreboard)

	reg(api, apiRouteSpec{OperationID: "sandbox.discover", Tag: "sandbox", Method: http.MethodPost, Path: "/api/v1/codemode/discover", Summary: "Discover available sandbox APIs and tools", Body: []apiParamSpec{
		{Name: "query", Type: "string", Description: "Optional keyword filter"},
	}}, s.handleDiscoverAPIs)
	reg(api, apiRouteSpec{OperationID: "sandbox.execute", Tag: "sandbox", Method: http.MethodPost, Path: "/api/v1/codemode/execute", Summary: "Execute a sandboxed script directly", Body: []apiParamSpec{
		{Name: "code", Type: "string", Description: "JavaScript code to run in the isolated sandbox", Required: true},
	}}, s.handleExecuteCode)

	reg(api, apiRouteSpec{OperationID: "artifacts.list", Tag: "artifacts", Method: http.MethodGet, Path: "/api/v1/artifacts", Summary: "List stored artifacts", Query: []apiParamSpec{
		{Name: "project_id", Type: "string", Description: "Optional project ID filter"},
		{Name: "limit", Type: "integer", Description: "Maximum artifacts to return"},
	}}, s.handleListArtifacts)
	reg(api, apiRouteSpec{OperationID: "artifacts.upload", Tag: "artifacts", Method: http.MethodPost, Path: "/api/v1/artifacts", Summary: "Upload a local file as an artifact"}, s.handleUploadArtifact)
	reg(api, apiRouteSpec{OperationID: "artifacts.get", Tag: "artifacts", Method: http.MethodGet, Path: "/api/v1/artifacts/{id}", Summary: "Inspect artifact metadata or verified bundle"}, s.handleGetArtifact)
	reg(api, apiRouteSpec{OperationID: "artifacts.download", Tag: "artifacts", Method: http.MethodGet, Path: "/api/v1/artifacts/{id}/download", Summary: "Download raw artifact file content"}, s.handleDownloadArtifact)

	reg(api, apiRouteSpec{OperationID: "models.quotas", Tag: "models", Method: http.MethodGet, Path: "/api/v1/tanks", Summary: "List configured models, quota pools, and spend"}, s.handleListTanks)
	reg(api, apiRouteSpec{OperationID: "models.select", Tag: "models", Method: http.MethodPost, Path: "/api/v1/tanks/select", Summary: "Select foreground chat model", Body: []apiParamSpec{
		{Name: "model", Type: "string", Description: "Logical model ID", Required: true},
	}}, s.handleSelectModel)
	reg(api, apiRouteSpec{OperationID: "models.refresh", Tag: "models", Method: http.MethodPost, Path: "/api/v1/tanks/refresh", Summary: "Trigger on-demand refresh of all quota probes"}, s.handleRefreshTanks)

	reg(api, apiRouteSpec{OperationID: "models.evaluations", Tag: "models", Method: http.MethodGet, Path: "/api/v1/evaluations", Summary: "List recorded model evaluations"}, s.handleListEvaluations)
	reg(api, apiRouteSpec{OperationID: "models.evaluate", Tag: "models", Method: http.MethodPost, Path: "/api/v1/evaluations", Summary: "Record a model evaluation"}, s.handleCreateEvaluation)

	reg(api, apiRouteSpec{OperationID: "brain.claims", Tag: "brain", Method: http.MethodGet, Path: "/api/v1/brain/claims", Summary: "List stored memory claims", Query: []apiParamSpec{
		{Name: "scope", Type: "string", Description: "Optional scope filter (global or project:<id>)"},
		{Name: "limit", Type: "integer", Description: "Maximum claims to return"},
	}}, s.handleListClaims)
	reg(api, apiRouteSpec{OperationID: "brain.retain", Tag: "brain", Method: http.MethodPost, Path: "/api/v1/brain/retain", Summary: "Store a new durable memory claim", Body: []apiParamSpec{
		{Name: "statement", Type: "string", Description: "Claim statement to retain", Required: true},
		{Name: "scope", Type: "string", Description: "Scope (global or project:<id>)"},
		{Name: "layer", Type: "string", Description: "Memory layer (fact, decision, constraint, preference)"},
		{Name: "confidence", Type: "number", Description: "Confidence score from 0 to 1"},
	}}, s.handleRetainClaim)
	reg(api, apiRouteSpec{OperationID: "brain.recall", Tag: "brain", Method: http.MethodPost, Path: "/api/v1/brain/recall", Summary: "Hybrid lexical and semantic memory recall", Body: []apiParamSpec{
		{Name: "query", Type: "string", Description: "Search query", Required: true},
		{Name: "scope", Type: "string", Description: "Optional scope filter"},
		{Name: "limit", Type: "integer", Description: "Maximum results"},
	}}, s.handleRecallClaims)
	reg(api, apiRouteSpec{OperationID: "brain.claim-status", Tag: "brain", Method: http.MethodPost, Path: "/api/v1/brain/claims/{id}/status", Summary: "Update or supersede a memory claim", Body: []apiParamSpec{
		{Name: "status", Type: "string", Description: "New claim status (active, superseded, archived)", Required: true},
	}}, s.handleUpdateClaimStatus)
	reg(api, apiRouteSpec{OperationID: "brain.reflect", Tag: "brain", Method: http.MethodPost, Path: "/api/v1/brain/reflect", Summary: "Refresh project memory context", Body: []apiParamSpec{
		{Name: "project_id", Type: "string", Description: "Project slug"},
		{Name: "scope", Type: "string", Description: "Optional scope"},
	}}, s.handleReflectBrain)
	reg(api, apiRouteSpec{OperationID: "brain.reindex", Tag: "brain", Method: http.MethodPost, Path: "/api/v1/brain/reindex", Summary: "Re-embed all active Brain claims using the configured embedding model", Body: []apiParamSpec{
		{Name: "scope", Type: "string", Description: "Optional scope filter (global or project:<id>)"},
	}}, s.handleReindexBrain)
	reg(api, apiRouteSpec{OperationID: "brain.compact", Tag: "brain", Method: http.MethodPost, Path: "/api/v1/brain/compact", Summary: "Compact older stream history into memory claims", Body: []apiParamSpec{
		{Name: "project_id", Type: "string", Description: "Project slug"},
		{Name: "session_id", Type: "string", Description: "Session ID"},
	}}, s.handleBrainCompact)

	reg(api, apiRouteSpec{OperationID: "wake.decay", Tag: "wake", Method: http.MethodPost, Path: "/api/v1/momentum/decay-check", Summary: "Evaluate project inactivity decay rules"}, s.handleDecayCheck)
	reg(api, apiRouteSpec{OperationID: "wake.check", Tag: "wake", Method: http.MethodPost, Path: "/api/v1/superpowers/wake-check", Summary: "Evaluate wake conditions on parked projects"}, s.handleWakeCheck)
	reg(api, apiRouteSpec{OperationID: "harvest.get", Tag: "harvest", Method: http.MethodGet, Path: "/api/v1/superpowers/harvest", Summary: "Get opt-in spare-quota harvest policy"}, s.handleGetHarvestPolicy)
	reg(api, apiRouteSpec{OperationID: "harvest.set", Tag: "harvest", Method: http.MethodPut, Path: "/api/v1/superpowers/harvest", Summary: "Update opt-in spare-quota harvest policy", Body: []apiParamSpec{
		{Name: "enabled", Type: "boolean", Description: "Enable or disable spare-quota harvesting"},
		{Name: "min_remaining_pct", Type: "number", Description: "Minimum remaining quota percentage"},
		{Name: "window_before_reset_min", Type: "integer", Description: "Minutes before reset window"},
		{Name: "max_used_ceiling_pct", Type: "number", Description: "Maximum used ceiling percentage"},
		{Name: "max_runs_per_pass", Type: "integer", Description: "Max maintenance tasks per pass"},
	}}, s.handleSaveHarvestPolicy)
	reg(api, apiRouteSpec{OperationID: "harvest.run", Tag: "harvest", Method: http.MethodPost, Path: "/api/v1/superpowers/harvest/run", Summary: "Run spare-quota maintenance tasks", Query: []apiParamSpec{
		{Name: "force", Type: "boolean", Description: "Force run even outside reset window"},
	}}, s.handleRunHarvest)

	reg(api, apiRouteSpec{OperationID: "acp.call", Tag: "acp", Method: http.MethodPost, Path: "/api/v1/acp", Summary: "JSON-RPC Agent Client Protocol over HTTP"}, s.handleACPHTTP)
	reg(api, apiRouteSpec{OperationID: "acp.ws", Tag: "acp", Method: http.MethodGet, Path: "/api/v1/acp/ws", Summary: "JSON-RPC Agent Client Protocol over WebSocket"}, s.handleACPWS)

	s.endpoints = catalog
	s.routeSpecs = specs
	mux.Handle("/api/v1/", s.Auth.Middleware(api))

	// Embedded PWA SPA fallback.
	if s.WebFS != nil {
		fileServer := http.FileServer(http.FS(s.WebFS))
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/")
			if path == "" {
				path = "index.html"
			}
			if f, err := s.WebFS.Open(path); err == nil {
				_ = f.Close()
				fileServer.ServeHTTP(w, r)
				return
			}
			// SPA fallback to index.html for client-side routes.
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

	return s.securityHeaders(s.instrument(mux))
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if strings.HasPrefix(r.URL.Path, "/preview/") {
			h.Set("X-Frame-Options", "SAMEORIGIN")
		} else {
			h.Set("X-Frame-Options", "DENY")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rw, r)
		if s.Metrics != nil {
			s.Metrics.HTTPRequests.WithLabelValues(r.Method, normalizeMetricPath(r.URL.Path), fmt.Sprintf("%d", rw.status)).Inc()
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sr *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := sr.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("hijack unsupported")
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": s.Version})
}

func (s *Server) handleListEndpoints(w http.ResponseWriter, _ *http.Request) {
	out := make([]EndpointInfo, len(s.endpoints))
	copy(out, s.endpoints)
	writeJSON(w, http.StatusOK, map[string]any{
		"endpoints": out,
		"count":     len(out),
	})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if err := s.Brain.Store.Ping(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "degraded", "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "ready",
		"database_driver": s.Brain.Store.Driver(),
		"restate_enabled": s.Workflows.RestateEnabled(),
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projects, _ := s.Brain.Store.ListProjects(ctx)
	inbox, _ := s.Brain.Store.ListInboxTasks(ctx, false)
	runs, _ := s.Brain.Store.ListRuns(ctx, "", 10)
	tanks, _ := s.Brain.Store.ListTanks(ctx)
	if s.Metrics != nil {
		s.Metrics.InboxOpen.Set(float64(len(inbox)))
	}
	var mcpServers []string
	if s.CodeMode != nil && s.CodeMode.MCP != nil {
		mcpServers = s.CodeMode.MCP.Servers()
	}
	activeRuns := 0
	for _, run := range runs {
		if run.Status == "running" || run.Status == "queued" {
			activeRuns++
		}
	}
	subRunner := engine.FetchSubRunnerStatus(ctx, s.SubRunnerURL, s.SubRunnerToken)
	enrichedTanks, quotas := s.enrichTanksWithQuotas(tanks)
	usageLedger := s.enrichedTankUsage(ctx)
	policies, _ := s.Router.EffectivePolicies(ctx, "")
	activeSteps := s.activeRunStepMap(ctx, runs)
	ns := strings.TrimSpace(s.Namespace)
	if ns == "" {
		ns = "pantheon"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":             s.Version,
		"namespace":           ns,
		"database_driver":     s.Brain.Store.Driver(),
		"restate_enabled":     s.Workflows.RestateEnabled(),
		"foreground_model":    s.Router.ForegroundModel(),
		"status_line":         s.Router.StatusLine(ctx),
		"tanks":               enrichedTanks,
		"quotas":              quotas,
		"usage":               usageLedger,
		"policies":            policies,
		"mcp_servers":         mcpServers,
		"project_count":       len(projects),
		"inbox_open_count":    len(inbox),
		"active_runs":         activeRuns,
		"active_run_steps":    activeSteps,
		"recent_runs":         runs,
		"subscription_runner": subRunner,
	})
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := s.Brain.Store.ListProjects(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if projects == nil {
		projects = []brain.Project{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": projects})
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var p brain.Project
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(p.ID) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("project id is required"))
		return
	}
	if p.Name == "" {
		p.Name = p.ID
	}
	if err := s.Brain.Store.UpsertProject(r.Context(), &p); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "project", "project_id": p.ID})
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	proj, err := s.Brain.Store.GetProject(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("project %q not found", id))
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	tasks, _ := s.Brain.Store.ListTasks(r.Context(), id, "")
	if tasks == nil {
		tasks = []brain.Task{}
	}
	claims, _ := s.Brain.Store.ListClaims(r.Context(), "project:"+id, true)
	if claims == nil {
		claims = []brain.Claim{}
	}
	runs, _ := s.Brain.Store.ListRuns(r.Context(), id, 15)
	if runs == nil {
		runs = []brain.Run{}
	}
	recipes, _ := s.Brain.Store.ListRecipes(r.Context(), true)
	if recipes == nil {
		recipes = []brain.Recipe{}
	}
	compiled, _ := s.Brain.Store.GetCompiledContext(r.Context(), "project:"+id)
	policies, _ := s.Router.EffectivePolicies(r.Context(), id)
	if policies == nil {
		policies = []router.PolicyView{}
	}
	proj.Resume = s.buildFallbackProjectResume(r.Context(), proj, runs, tasks)

	writeJSON(w, http.StatusOK, map[string]any{
		"project":          proj,
		"tasks":            tasks,
		"claims":           claims,
		"runs":             runs,
		"recipes":          recipes,
		"compiled_context": compiled,
		"policies":         policies,
	})
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.Brain.Store.DeleteProject(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("project %q not found", id))
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "project", "project_id": id, "deleted": true})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (s *Server) handleTransitionStage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req workflow.StageInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	proj, err := s.Workflows.TransitionProjectStage(r.Context(), id, req.Stage, req.WakeCondition)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("project %q not found", id))
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "project", "project_id": id, "stage": proj.Stage})
	writeJSON(w, http.StatusOK, proj)
}

func (s *Server) handleCompileProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cc, err := s.Workflows.CompileProjectContext(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, cc)
}

func (s *Server) handleCreateSpark(w http.ResponseWriter, r *http.Request) {
	var req workflow.SparkInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.Idea) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("idea is required"))
		return
	}
	task, err := s.Workflows.SubmitSpark(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	var run *brain.Run
	if req.AutoBuild {
		run, _ = s.Workflows.StartRun(r.Context(), workflow.RunInput{
			ProjectID: task.ProjectID,
			TaskID:    task.ID,
			Title:     "MVP Build: " + task.ProjectID,
			Brief:     req.Idea,
		})
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"task": task,
		"run":  run,
	})
}

func (s *Server) handleListInbox(w http.ResponseWriter, r *http.Request) {
	includeAll := r.URL.Query().Get("all") == "true"
	cards, err := s.Brain.Store.ListInboxTasks(r.Context(), includeAll)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if cards == nil {
		cards = []brain.Task{}
	}
	if s.Metrics != nil && !includeAll {
		s.Metrics.InboxOpen.Set(float64(len(cards)))
	}
	writeJSON(w, http.StatusOK, map[string]any{"cards": cards})
}

func (s *Server) handleDecideInbox(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Choice     string `json:"choice"`
		Notes      string `json:"notes"`
		ShipPR     bool   `json:"ship_pr"`
		RepoURL    string `json:"repo_url"`
		BaseBranch string `json:"base_branch"`
		BranchName string `json:"branch_name"`
		Draft      bool   `json:"draft"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.ShipPR && strings.EqualFold(req.Choice, "approve") {
		shipRes, task, err := s.Workflows.ShipInboxCard(r.Context(), id, workflow.ShipCardOptions{
			RepoURL:    req.RepoURL,
			BaseBranch: req.BaseBranch,
			BranchName: req.BranchName,
			Draft:      req.Draft,
		})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) && task == nil {
				writeErr(w, http.StatusNotFound, fmt.Errorf("inbox card %q not found", id))
				return
			}
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": err.Error(), "ship": shipRes, "task": task})
			return
		}
		if shipRes.DryRun {
			task, _ = s.Workflows.ResolveHumanGate(r.Context(), id, req.Choice, req.Notes)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"task": task,
			"ship": shipRes,
		})
		return
	}
	task, err := s.Workflows.ResolveHumanGate(r.Context(), id, req.Choice, req.Notes)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("inbox card %q not found", id))
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	// If user selected "build" on a Spark card, dispatch a build run automatically.
	var triggeredRun *brain.Run
	if task.Kind == brain.TaskKindSpark && strings.EqualFold(req.Choice, "build") {
		triggeredRun, _ = s.Workflows.StartRun(r.Context(), workflow.RunInput{
			ProjectID: task.ProjectID,
			TaskID:    task.ID,
			Title:     "MVP Build: " + task.ProjectID,
			Brief:     task.Brief,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"task": task,
		"run":  triggeredRun,
	})
}

func (s *Server) handleListEvents(w http.ResponseWriter, r *http.Request) {
	sessionID := r.URL.Query().Get("session_id")
	if sessionID == "" {
		sessionID = "default"
	}
	projectID := r.URL.Query().Get("project_id")
	events, err := s.Brain.Store.ListEvents(r.Context(), sessionID, projectID, 60)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if events == nil {
		events = []brain.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

type localContextFile struct {
	Path       string `json:"path"`
	ArtifactID string `json:"artifact_id"`
	SHA256     string `json:"sha256,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
}

type localContext struct {
	SessionID       string             `json:"session_id,omitempty"`
	PinnedDir       string             `json:"pinned_dir,omitempty"`
	OS              string             `json:"os,omitempty"`
	Arch            string             `json:"arch,omitempty"`
	Shell           string             `json:"shell,omitempty"`
	ShellBin        string             `json:"shell_bin,omitempty"`
	GitBranch       string             `json:"git_branch,omitempty"`
	BridgeConnected bool               `json:"bridge_connected,omitempty"`
	Files           []localContextFile `json:"files,omitempty"`
}

type chatRequest struct {
	SessionID    string        `json:"session_id"`
	ProjectID    string        `json:"project_id"`
	Message      string        `json:"message"`
	Role         string        `json:"role"`        // chat (default, strictly pinned), deep (/deep)
	Model        string        `json:"model"`
	Engine       string        `json:"engine"`
	Fork         bool          `json:"fork"`        // ? disposable 1-turn side-fork
	Stream       bool          `json:"stream"`      // true -> SSE streaming response with live deltas and tok/s
	Attachments  []string      `json:"attachments"` // artifact://<ulid> IDs attached to this turn
	LocalContext *localContext `json:"local_context,omitempty"`
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	var req chatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("message is required"))
		return
	}
	if req.SessionID == "" {
		req.SessionID = "default"
	}
	// Handle ? prefix as disposable 1-turn side-fork.
	if strings.HasPrefix(strings.TrimSpace(req.Message), "? ") {
		req.Fork = true
		req.Message = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Message), "?"))
	}
	// Handle /deep prefix as explicit RoleDeep reasoning turn.
	if strings.HasPrefix(strings.TrimSpace(req.Message), "/deep ") {
		req.Role = string(router.RoleDeep)
		req.Message = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Message), "/deep"))
	}

	wantsSSE := req.Stream || strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream")
	if wantsSSE {
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeErr(w, http.StatusInternalServerError, fmt.Errorf("streaming unsupported"))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()

		var wmu sync.Mutex
		sendSSE := func(event string, payload any) {
			wmu.Lock()
			defer wmu.Unlock()
			b, _ := json.Marshal(payload)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
			flusher.Flush()
		}
		res, err := s.runMouthTurnWithObserver(r.Context(), req, sendSSE)
		if err != nil {
			ee := engine.ClassifyError(err, 0)
			sendSSE("error", map[string]any{
				"error":     ee.Summary,
				"code":      ee.Code,
				"detail":    ee.Detail,
				"retryable": ee.Retryable,
			})
			return
		}
		sendSSE("done", res)
		return
	}

	res, err := s.runMouthTurn(r.Context(), req)
	if err != nil {
		ee := engine.ClassifyError(err, 0)
		status := http.StatusBadGateway
		if ee.StatusCode >= 400 && ee.StatusCode < 600 {
			status = ee.StatusCode
		}
		writeJSON(w, status, map[string]any{
			"error":     ee.Summary,
			"code":      ee.Code,
			"detail":    ee.Detail,
			"retryable": ee.Retryable,
		})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) runMouthTurn(ctx context.Context, req chatRequest) (*engine.TurnResult, error) {
	return s.runMouthTurnWithObserver(ctx, req, nil)
}

func (s *Server) runMouthTurnWithObserver(ctx context.Context, req chatRequest, emit func(event string, payload any)) (*engine.TurnResult, error) {
	workRole := router.RoleChat
	if strings.TrimSpace(req.Role) != "" {
		workRole = router.NormalizeRole(router.Role(req.Role))
	}
	dec := s.Router.ResolveRole(ctx, workRole, req.ProjectID, req.Model, "")
	primaryModel := dec.Model
	model := primaryModel

	resolveAdapterFor := func(candModel string, useReqEngine bool) (engine.EngineAdapter, error) {
		en := ""
		if useReqEngine && req.Engine != "" {
			en = req.Engine
		} else if useReqEngine && dec.Tank != nil && dec.Tank.EngineAdapter != "" {
			en = dec.Tank.EngineAdapter
		} else if subAdapter, _, _ := engine.ResolveSubModel(candModel); subAdapter != "" {
			en = subAdapter
		} else {
			en = "api"
		}
		ad, gerr := s.Engines.Get(en)
		if gerr != nil {
			ad, gerr = s.Engines.Get("api")
			if gerr != nil {
				return nil, gerr
			}
		}
		return ad, nil
	}

	adapter, err := resolveAdapterFor(primaryModel, true)
	if err != nil {
		return nil, err
	}

	candidateModels := []string{primaryModel}
	if strings.TrimSpace(req.Model) == "" && s.Router != nil {
		if policies, perr := s.Router.EffectivePolicies(ctx, req.ProjectID); perr == nil {
			seenCand := map[string]bool{primaryModel: true}
			for _, pol := range policies {
				if pol.Role != workRole {
					continue
				}
				for _, fb := range pol.Fallbacks {
					fb = strings.TrimSpace(fb)
					if fb != "" && !seenCand[fb] {
						seenCand[fb] = true
						candidateModels = append(candidateModels, fb)
					}
				}
				break
			}
		}
	}

	// Build cache-stable compiled packet without polluting main WAL on side-forks.
	scope := "global"
	if req.ProjectID != "" {
		scope = "project:" + req.ProjectID
	}
	var packet string
	if cc, err := s.Brain.Store.GetCompiledContext(ctx, scope); err == nil && cc != nil {
		packet = cc.PacketMarkdown
	}

	var recalledClaims []string
	if s.Brain != nil && strings.TrimSpace(req.Message) != "" {
		recallCtx, cancelRecall := context.WithTimeout(ctx, 1500*time.Millisecond)
		claims, rerr := s.Brain.Recall(recallCtx, scope, req.Message, 5)
		cancelRecall()
		if rerr == nil && len(claims) > 0 {
			seen := make(map[string]bool, len(claims))
			var extraPacket []string
			for _, c := range claims {
				if c.Status != "" && c.Status != brain.ClaimActive {
					continue
				}
				minScore := 0.35
				if req.ProjectID != "" && c.Scope == scope {
					minScore = 0.25
				}
				if c.Score < minScore {
					continue
				}
				stmt := strings.TrimSpace(router.RedactSecrets(c.Statement))
				if stmt == "" || seen[stmt] {
					continue
				}
				seen[stmt] = true
				shortStmt := truncateUTF8Bytes(strings.ReplaceAll(strings.ReplaceAll(stmt, "\r", ""), "\n", " "), 240)
				recalledClaims = append(recalledClaims, shortStmt)
				if !strings.Contains(packet, stmt) {
					extraPacket = append(extraPacket, "- "+shortStmt)
				}
				if len(recalledClaims) >= 5 {
					break
				}
			}
			if len(extraPacket) > 0 {
				memBlock := "<recalled_memories>\n" + strings.Join(extraPacket, "\n") + "\n</recalled_memories>"
				if packet != "" {
					packet = packet + "\n\n" + memBlock
				} else {
					packet = memBlock
				}
			}
		}
	}

	var history []engine.Message
	if !req.Fork {
		past, _ := s.Brain.Store.ListEvents(ctx, req.SessionID, req.ProjectID, 12)
		for _, ev := range past {
			switch ev.Kind {
			case brain.EventUserMsg, brain.EventAssistantMsg:
				var p struct {
					Text string `json:"text"`
				}
				_ = json.Unmarshal(ev.Payload, &p)
				if p.Text == "" {
					continue
				}
				if ev.Kind == brain.EventUserMsg {
					history = append(history, engine.Message{Role: "user", Content: p.Text})
				} else {
					history = append(history, engine.Message{Role: "assistant", Content: p.Text})
				}
			case brain.EventLocalCmd:
				var lc struct {
					Command    string `json:"command"`
					Cwd        string `json:"cwd"`
					ExitCode   int    `json:"exit_code"`
					DurationMs int64  `json:"duration_ms"`
					Output     string `json:"output"`
				}
				if err := json.Unmarshal(ev.Payload, &lc); err == nil && lc.Command != "" {
					var sb strings.Builder
					fmt.Fprintf(&sb, "[Local command run by user in %s]\n$ %s\nexit=%d (%dms)", lc.Cwd, lc.Command, lc.ExitCode, lc.DurationMs)
					if strings.TrimSpace(lc.Output) != "" {
						fmt.Fprintf(&sb, "\n%s", lc.Output)
					}
					history = append(history, engine.Message{Role: "user", Content: sb.String()})
				}
			}
		}
	}

	turnID := brain.NewID()
	s.Broker.Publish("RUN_STARTED", map[string]any{
		"turn_id":    turnID,
		"session_id": req.SessionID,
		"project_id": req.ProjectID,
		"model":      model,
		"fork":       req.Fork,
	})

	// Resolve any user-attached artifact metadata and local_context files so every engine sees explicit context.
	var resolvedAttachments []brain.Artifact
	seenAttachIDs := make(map[string]bool)
	effectivePrompt := req.Message
	var contextBlocks []string

	if req.LocalContext != nil {
		if req.LocalContext.PinnedDir != "" {
			var metaParts []string
			metaParts = append(metaParts, "dir="+req.LocalContext.PinnedDir)
			if req.LocalContext.OS != "" || req.LocalContext.Arch != "" {
				metaParts = append(metaParts, "platform="+strings.Trim(req.LocalContext.OS+"/"+req.LocalContext.Arch, "/"))
			}
			if req.LocalContext.GitBranch != "" {
				metaParts = append(metaParts, "branch="+req.LocalContext.GitBranch)
			}
			if req.LocalContext.Shell != "" {
				metaParts = append(metaParts, "shell="+req.LocalContext.Shell)
			}
			contextBlocks = append(contextBlocks, fmt.Sprintf("<local_workspace %s />", strings.Join(metaParts, " ")))
		}
		const maxInlineFileBytes = 32 * 1024
		const maxInlineTotalBytes = 96 * 1024
		totalInlined := 0
		for _, lf := range req.LocalContext.Files {
			if strings.TrimSpace(lf.ArtifactID) == "" {
				continue
			}
			if !seenAttachIDs[lf.ArtifactID] {
				if meta, merr := s.Brain.Store.GetArtifactMeta(ctx, lf.ArtifactID); merr == nil && meta != nil {
					resolvedAttachments = append(resolvedAttachments, *meta)
					seenAttachIDs[lf.ArtifactID] = true
				}
			}
			_, rawData, rerr := s.Brain.Store.ReadArtifact(ctx, lf.ArtifactID, 0, maxInlineFileBytes+1)
			isSmallUTF8 := rerr == nil && len(rawData) <= maxInlineFileBytes &&
				totalInlined+len(rawData) <= maxInlineTotalBytes &&
				utf8.Valid(rawData) && !bytes.ContainsRune(rawData, 0)
			if isSmallUTF8 {
				totalInlined += len(rawData)
				contextBlocks = append(contextBlocks, fmt.Sprintf("<local_file path=%q artifact_id=%q>\n%s\n</local_file>", lf.Path, lf.ArtifactID, string(rawData)))
			} else {
				contextBlocks = append(contextBlocks, fmt.Sprintf("<local_file path=%q artifact_id=%q size_bytes=%d note=\"use pantheon.readArtifact to inspect\" />", lf.Path, lf.ArtifactID, lf.SizeBytes))
			}
		}
	}

	if len(req.Attachments) > 0 {
		var hdrs []string
		for _, rawID := range req.Attachments {
			if seenAttachIDs[rawID] {
				continue
			}
			if a, aerr := s.Brain.Store.GetArtifactMeta(ctx, rawID); aerr == nil && a != nil {
				resolvedAttachments = append(resolvedAttachments, *a)
				seenAttachIDs[rawID] = true
				hdrs = append(hdrs, fmt.Sprintf("User attached: %s (%s, %s, %s, download: %s)",
					a.Filename, a.ContentType, humanBytes(a.SizeBytes), a.ID, a.DownloadURL))
			}
		}
		if len(hdrs) > 0 {
			contextBlocks = append(contextBlocks, strings.Join(hdrs, "\n"))
		}
	}
	var localFiles []localContextFile
	if req.LocalContext != nil {
		localFiles = req.LocalContext.Files
	}
	hydratedImages := hydrateImageAttachments(ctx, s.Brain.Store, req.Message, req.Attachments, localFiles)
	if imgHdr := formatImageAttachmentHeader(hydratedImages); imgHdr != "" {
		contextBlocks = append(contextBlocks, imgHdr)
	}
	if len(contextBlocks) > 0 {
		effectivePrompt = strings.Join(contextBlocks, "\n\n") + "\n\n" + req.Message
	}

	if !req.Fork {
		up, _ := json.Marshal(map[string]any{
			"text":        req.Message,
			"model":       model,
			"attachments": resolvedAttachments,
		})
		_ = s.Brain.Store.AppendEvent(ctx, &brain.Event{
			SessionID: req.SessionID,
			ProjectID: req.ProjectID,
			Kind:      brain.EventUserMsg,
			Payload:   up,
		})
	}

	msgID := brain.NewID()
	s.Broker.Publish("TEXT_MESSAGE_START", map[string]any{"message_id": msgID, "role": "assistant", "project_id": req.ProjectID})

	turnStart := time.Now()
	var firstTokenAt time.Time
	var streamedChars int
	var streamedThinking strings.Builder
	if emit != nil {
		startPayload := map[string]any{
			"turn_id":       turnID,
			"message_id":    msgID,
			"role":          string(dec.Role),
			"model":         model,
			"route_reason":  dec.Reason,
			"quota_warning": dec.QuotaWarning,
			"engine":        adapter.Name(),
			"project_id":    req.ProjectID,
			"fork":          req.Fork,
		}
		if len(recalledClaims) > 0 {
			startPayload["recalled_claims"] = recalledClaims
		}
		emit("start", startPayload)
	}

	// Mouth-only local bridge wiring: bind local.* tools and Remote-vs-Local boundary ONLY when an active bridge is connected.
	turnCtx := ctx
	mcpURL := s.InternalMCP
	localSysPrompt := ""
	if req.LocalContext != nil && strings.TrimSpace(req.LocalContext.SessionID) != "" {
		sid := strings.TrimSpace(req.LocalContext.SessionID)
		if bridge := s.localBridges().Get(sid); bridge != nil {
			turnCtx = codemode.WithLocalBridge(ctx, bridge)
			localSysPrompt = buildRemoteVsLocalSystemPrompt(req.LocalContext)
			if mcpURL != "" {
				sep := "?"
				if strings.Contains(mcpURL, "?") {
					sep = "&"
				}
				mcpURL = mcpURL + sep + "local_session=" + url.QueryEscape(sid)
			}
		}
	}

	var res *engine.TurnResult
	var fallbackFrom string
	for candIdx, candModel := range candidateModels {
		candAdapter := adapter
		if candIdx > 0 {
			nextAdapter, aerr := resolveAdapterFor(candModel, false)
			if aerr != nil {
				continue
			}
			candAdapter = nextAdapter
			if emit != nil {
				emit("status", map[string]any{
					"phase":   "fallback",
					"message": fmt.Sprintf("Switching to fallback %s", candModel),
					"model":   candModel,
					"from":    primaryModel,
				})
			}
		}

		candPacket := packet
		candSysPrompt := engine.DefaultMouthCLIGuidance
		if localSysPrompt == "" {
			candSysPrompt = engine.DefaultMouthCLIGuidance + "\n\n" + buildCodeModeBatchPrompt(false)
			if candAdapter.Name() == "api" {
				if candPacket != "" {
					candPacket = buildCodeModeBatchPrompt(false) + "\n\n" + candPacket
				} else {
					candPacket = buildCodeModeBatchPrompt(false)
				}
			}
		}

		emittedAnyOutput := false
		res, err = candAdapter.RunTurn(turnCtx, engine.TurnRequest{
			Model:             candModel,
			Effort:            dec.Effort,
			SystemPrompt:      candSysPrompt,
			CompiledPacket:    candPacket,
			LocalSystemPrompt: localSysPrompt,
			History:           history,
			UserPrompt:        effectivePrompt,
			Images:            hydratedImages,
			MaxSteps:          8,
			ProjectID:         req.ProjectID,
			MCPServerURL:      mcpURL,
			MCPToken:          s.InternalMCPTok,
		}, func(ev engine.StreamEvent) {
			switch ev.Type {
			case "status":
				if emit != nil && strings.TrimSpace(ev.Message) != "" {
					phase := ev.Phase
					if phase == "" {
						phase = "retrying"
					}
					emit("status", map[string]any{
						"phase":   phase,
						"message": ev.Message,
						"model":   candModel,
					})
				}
			case "thought_delta":
				if ev.Text != "" {
					emittedAnyOutput = true
					streamedThinking.WriteString(ev.Text)
					s.Broker.Publish("THINKING_DELTA", map[string]any{"message_id": msgID, "delta": ev.Text})
					if emit != nil {
						emit("thought", map[string]any{"text": ev.Text})
					}
				}
			case "text_delta":
				if ev.Text != "" {
					emittedAnyOutput = true
					if firstTokenAt.IsZero() {
						firstTokenAt = time.Now()
					}
				}
				streamedChars += len(ev.Text)
				s.Broker.Publish("TEXT_MESSAGE_CONTENT", map[string]any{"message_id": msgID, "delta": ev.Text})
				if emit != nil {
					elapsed := time.Since(turnStart)
					var ttftMs int64
					if !firstTokenAt.IsZero() {
						ttftMs = firstTokenAt.Sub(turnStart).Milliseconds()
					}
					approxTok := streamedChars / 4
					if approxTok < 1 && streamedChars > 0 {
						approxTok = 1
					}
					genDur := time.Since(firstTokenAt).Seconds()
					var tokSec float64
					if genDur > 0.05 && approxTok > 0 {
						tokSec = float64(approxTok) / genDur
					}
					emit("delta", map[string]any{
						"text":          ev.Text,
						"ttft_ms":       ttftMs,
						"elapsed_ms":    elapsed.Milliseconds(),
						"approx_tokens": approxTok,
						"tok_per_sec":   tokSec,
					})
				}
			case "tool_start":
				emittedAnyOutput = true
				s.Broker.Publish("TOOL_CALL_START", map[string]any{"tool_call_id": ev.ToolCallID, "tool_name": ev.ToolName, "args": ev.ToolArgs})
				if emit != nil {
					emit("tool_start", map[string]any{"tool_call_id": ev.ToolCallID, "tool_name": ev.ToolName, "args": ev.ToolArgs})
				}
			case "tool_result":
				emittedAnyOutput = true
				s.Broker.Publish("TOOL_CALL_RESULT", map[string]any{"tool_call_id": ev.ToolCallID, "tool_name": ev.ToolName, "result": ev.ToolResult})
				if emit != nil {
					emit("tool_result", map[string]any{"tool_call_id": ev.ToolCallID, "tool_name": ev.ToolName, "result": ev.ToolResult})
				}
			}
		})
		if err == nil {
			model = candModel
			if candIdx > 0 {
				fallbackFrom = primaryModel
			}
			break
		}

		ee := engine.ClassifyError(err, 0)
		if s.Usage != nil && usage.IsQuotaError(ee.Detail) {
			s.Usage.RecordLimitError(ctx, candModel, ee.Detail)
		}
		canFallback := !emittedAnyOutput && ee.Retryable && ctx.Err() == nil && candIdx+1 < len(candidateModels)
		if canFallback {
			continue
		}
		s.Broker.Publish("RUN_ERROR", map[string]any{
			"turn_id":   turnID,
			"error":     ee.Summary,
			"code":      ee.Code,
			"detail":    ee.Detail,
			"retryable": ee.Retryable,
		})
		return nil, ee
	}
	if err != nil || res == nil {
		ee := engine.ClassifyError(err, 0)
		if ee == nil {
			ee = engine.ClassifyError(fmt.Errorf("no healthy model candidate available"), http.StatusServiceUnavailable)
		}
		return nil, ee
	}

	totalDur := time.Since(turnStart)
	res.DurationMs = totalDur.Milliseconds()
	if !firstTokenAt.IsZero() {
		res.TTFTMs = firstTokenAt.Sub(turnStart).Milliseconds()
	} else {
		res.TTFTMs = res.DurationMs
	}
	outTok := res.OutputTokens
	if outTok <= 0 && len(res.Text) > 0 {
		outTok = len(res.Text) / 4
		if outTok < 1 {
			outTok = 1
		}
	}
	genSecs := totalDur.Seconds()
	if !firstTokenAt.IsZero() {
		if d := time.Since(firstTokenAt).Seconds(); d > 0.05 {
			genSecs = d
		}
	}
	if genSecs > 0 && outTok > 0 {
		res.TokensPerSec = float64(outTok) / genSecs
		s.recordModelSpeed(model, res.TokensPerSec, res.TTFTMs)
	}

	s.Broker.Publish("TEXT_MESSAGE_END", map[string]any{"message_id": msgID})
	s.Broker.Publish("RUN_FINISHED", map[string]any{"turn_id": turnID, "model": model, "steps": res.Steps})

	if s.Metrics != nil {
		s.Metrics.LLMTokens.WithLabelValues(model, "input").Add(float64(res.InputTokens))
		s.Metrics.LLMTokens.WithLabelValues(model, "cached").Add(float64(res.CachedTokens))
		s.Metrics.LLMTokens.WithLabelValues(model, "output").Add(float64(res.OutputTokens))
	}
	costUSD := router.EstimateCostUSD(model, res.InputTokens, res.CachedTokens, res.OutputTokens)
	listUSD := router.EstimateListCostUSD(model, res.InputTokens, res.CachedTokens, res.OutputTokens)
	routeReason := dec.Reason
	if fallbackFrom != "" {
		res.FallbackFrom = fallbackFrom
		routeReason = fmt.Sprintf("fallback from %s", fallbackFrom)
	}
	res.CostUSD = costUSD
	res.Role = string(dec.Role)
	res.Model = model
	res.RouteReason = routeReason
	res.QuotaWarning = dec.QuotaWarning
	_ = s.Brain.Store.RecordTankUsage(ctx, model, res.InputTokens, res.CachedTokens, res.OutputTokens, costUSD)
	_ = s.Brain.Store.RecordScoreboardSample(ctx, brain.ScoreboardSample{
		Role:           string(dec.Role),
		Model:          model,
		Passed:         true,
		Steps:          max(1, res.Steps),
		TokPerSec:      res.TokensPerSec,
		TTFTMs:         res.TTFTMs,
		ActualSpendUSD: costUSD,
		ListValueUSD:   listUSD,
	})

	if strings.TrimSpace(res.Thinking) == "" && streamedThinking.Len() > 0 {
		res.Thinking = streamedThinking.String()
	}
	if res.Thinking != "" {
		res.Thinking = truncateUTF8Bytes(router.RedactSecrets(res.Thinking), 16*1024)
	}
	if len(recalledClaims) > 0 {
		res.RecalledClaims = recalledClaims
	}

	if !req.Fork {
		payloadMap := map[string]any{
			"text":           router.RedactSecrets(res.Text),
			"role":           string(dec.Role),
			"model":          model,
			"route_reason":   routeReason,
			"quota_warning":  dec.QuotaWarning,
			"engine":         res.Engine,
			"input_tokens":   res.InputTokens,
			"cached_tokens":  res.CachedTokens,
			"output_tokens":  res.OutputTokens,
			"cost_usd":       costUSD,
			"ttft_ms":        res.TTFTMs,
			"duration_ms":    res.DurationMs,
			"tokens_per_sec": res.TokensPerSec,
			"tool_traces":    res.ToolTraces,
		}
		if res.Thinking != "" {
			payloadMap["thinking"] = res.Thinking
		}
		if len(res.RecalledClaims) > 0 {
			payloadMap["recalled_claims"] = res.RecalledClaims
		}
		ap, _ := json.Marshal(payloadMap)
		_ = s.Brain.Store.AppendEvent(ctx, &brain.Event{
			SessionID: req.SessionID,
			ProjectID: req.ProjectID,
			Kind:      brain.EventAssistantMsg,
			Payload:   ap,
		})
		if req.ProjectID != "" {
			_ = s.Brain.Store.TouchProject(ctx, req.ProjectID)
		}
		// Invisible background context hygiene: when active Stream prompt size exceeds ~65% of budget,
		// silently distill older turns into durable Brain claims and refresh the <12k CompiledContext packet.
		streamChars := len(packet) + len(res.Text) + len(req.Message)
		for _, h := range history {
			streamChars += len(h.Content)
		}
		if res.InputTokens > 16000 || streamChars > 20000 {
			go func() {
				bgCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				_, _ = s.Brain.AutoCompact(bgCtx, 4)
			}()
		}
	}
	return res, nil
}

func (s *Server) handleAGUIStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := s.Broker.Subscribe()
	defer s.Broker.Unsubscribe(ch)

	// Send initial hello event.
	initEv := AGUIEvent{
		Type:      "STATE_SNAPSHOT",
		Timestamp: time.Now().UTC().UnixMilli(),
		Data: map[string]any{
			"foreground_model": s.Router.ForegroundModel(),
			"status_line":      s.Router.StatusLine(r.Context()),
		},
	}
	b, _ := json.Marshal(initEv)
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", initEv.Type, b)
	flusher.Flush()

	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case ev := <-ch:
			data, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			flusher.Flush()
		}
	}
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	runs, err := s.Brain.Store.ListRuns(r.Context(), r.URL.Query().Get("project_id"), 30)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if runs == nil {
		runs = []brain.Run{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleStartRun(w http.ResponseWriter, r *http.Request) {
	var in workflow.RunInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(in.ProjectID) == "" || strings.TrimSpace(in.Brief) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("project_id and brief are required"))
		return
	}
	run, err := s.Workflows.StartRun(r.Context(), in)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if s.Metrics != nil {
		s.Metrics.RunsTotal.WithLabelValues(run.WorkerDriver, run.Status).Inc()
	}
	writeJSON(w, http.StatusAccepted, run)
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	run, err := s.Brain.Store.GetRun(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("run %q not found", id))
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	steps, _ := s.Brain.Store.ListRunSteps(r.Context(), run.ID)
	steers, _ := s.Brain.Store.ListRunSteers(r.Context(), run.ID)
	if steps == nil {
		steps = []brain.RunStep{}
	}
	if steers == nil {
		steers = []brain.RunSteer{}
	}
	writeJSON(w, http.StatusOK, struct {
		*brain.Run
		RunSteps  []brain.RunStep  `json:"run_steps"`
		RunSteers []brain.RunSteer `json:"run_steers"`
	}{
		Run:       run,
		RunSteps:  steps,
		RunSteers: steers,
	})
}

func (s *Server) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	run, err := s.Brain.Store.CancelRun(r.Context(), id, req.Reason)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("run %q not found", id))
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if s.Workflows != nil && run.RestateInvocationID != "" {
		_ = s.Workflows.CancelInvocation(r.Context(), run.RestateInvocationID)
	}
	s.Broker.Publish("RUN_FINISHED", map[string]any{"run_id": run.ID, "project_id": run.ProjectID, "status": run.Status})
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleDiscoverAPIs(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query      string   `json:"query"`
		Namespaces []string `json:"namespaces"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	dts, err := s.CodeMode.DiscoverAPIs(r.Context(), req.Query, req.Namespaces)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"declarations": dts})
}

func (s *Server) handleExecuteCode(w http.ResponseWriter, r *http.Request) {
	var req codemode.ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.CodeMode.ExecuteCode(r.Context(), req)
	if err != nil {
		if s.Metrics != nil {
			s.Metrics.CodeModeExecs.WithLabelValues("error").Inc()
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if s.Metrics != nil {
		s.Metrics.CodeModeExecs.WithLabelValues("ok").Inc()
	}
	writeJSON(w, http.StatusOK, res)
}

const maxArtifactUploadBytes = 50 << 20 // 50 MiB

func (s *Server) handleUploadArtifact(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxArtifactUploadBytes+1024*1024)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("parse multipart form (max 50 MiB): %w", err))
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("form field 'file' is required: %w", err))
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxArtifactUploadBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("read uploaded file: %w", err))
		return
	}
	if int64(len(data)) > maxArtifactUploadBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Errorf("file exceeds 50 MiB upload limit"))
		return
	}

	filename := header.Filename
	if override := strings.TrimSpace(r.FormValue("filename")); override != "" {
		filename = override
	}
	contentType := strings.TrimSpace(r.FormValue("content_type"))
	if contentType == "" {
		contentType = strings.TrimSpace(header.Header.Get("Content-Type"))
	}
	if contentType == "" || contentType == "application/octet-stream" {
		if ext := filepath.Ext(filename); ext != "" {
			if guessed := mime.TypeByExtension(ext); guessed != "" {
				contentType = guessed
			}
		}
	}
	if contentType == "" {
		contentType = http.DetectContentType(data)
	}
	projectID := strings.TrimSpace(r.FormValue("project_id"))
	runID := strings.TrimSpace(r.FormValue("run_id"))

	art, err := s.Brain.Store.SaveFileArtifact(r.Context(), projectID, runID, filename, contentType, data)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, art)
}

func (s *Server) handleListArtifacts(w http.ResponseWriter, r *http.Request) {
	projectID := r.URL.Query().Get("project_id")
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	items, err := s.Brain.Store.ListArtifacts(r.Context(), projectID, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if items == nil {
		items = []brain.Artifact{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"artifacts": items})
}

func sanitizeArtifactFilename(name string) string {
	s := strings.ReplaceAll(name, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	s = strings.ReplaceAll(s, `\`, "/")
	s = filepath.Base(s)
	s = strings.NewReplacer("\r", "", "\n", "", `"`, "_", `\`, "_", "/", "_").Replace(s)
	s = strings.TrimSpace(s)
	if s == "" || s == "." || s == ".." {
		return "artifact.bin"
	}
	return s
}

func isActiveWebMIME(mimeType string) bool {
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	if parsed, _, err := mime.ParseMediaType(mt); err == nil && parsed != "" {
		mt = strings.ToLower(parsed)
	} else if idx := strings.IndexByte(mt, ';'); idx >= 0 {
		mt = strings.TrimSpace(mt[:idx])
	}
	switch mt {
	case "text/html", "image/svg+xml", "application/xhtml+xml":
		return true
	default:
		return false
	}
}

func (s *Server) handleGetArtifact(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	art, data, err := s.Brain.Store.ReadArtifact(r.Context(), id, 0, 0)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, os.ErrNotExist) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("artifact %q not found", id))
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	ctype := strings.TrimSpace(art.MimeType)
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Pantheon-Artifact-SHA256", art.SHA256)
	w.Header().Set("X-Pantheon-Artifact-Filename", sanitizeArtifactFilename(art.Filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleDownloadArtifact(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	art, data, err := s.Brain.Store.ReadArtifact(r.Context(), id, 0, 0)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, os.ErrNotExist) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("artifact %q not found", id))
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	ctype := strings.TrimSpace(art.MimeType)
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	disp := "attachment"
	if r.URL.Query().Get("inline") == "1" && !isActiveWebMIME(ctype) {
		disp = "inline"
	}
	safeName := sanitizeArtifactFilename(art.Filename)
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename="%s"`, disp, safeName))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Pantheon-Artifact-SHA256", art.SHA256)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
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

// EnrichedTank augments a persisted brain.Tank with live quota windows, probe status, and rolling speed.
type EnrichedTank struct {
	brain.Tank
	Pool         string              `json:"pool,omitempty"`
	ProbeStatus  usage.QuotaStatus   `json:"probe_status,omitempty"`
	Stale        bool                `json:"stale,omitempty"`
	Windows      []usage.QuotaWindow `json:"windows,omitempty"`
	QuotaNote    string              `json:"quota_note,omitempty"`
	AvgTokPerSec float64             `json:"avg_tok_per_sec,omitempty"`
	LastTTFTMs   int64               `json:"last_ttft_ms,omitempty"`
}

// EnrichedTankUsage adds estimated API list-price value and subscription savings to TankUsage.
type EnrichedTankUsage struct {
	brain.TankUsage
	ListCostUSD float64 `json:"list_cost_usd"`
	SavedUSD    float64 `json:"saved_usd"`
}

func (s *Server) enrichTanksWithQuotas(tanks []brain.Tank) ([]EnrichedTank, []usage.PlanQuota) {
	now := time.Now().UTC()
	var snap map[string]usage.PlanQuota
	var ordered []usage.PlanQuota
	if s.Usage != nil {
		snap = s.Usage.Snapshot()
		ordered = s.Usage.OrderedSnapshot()
	}
	if ordered == nil {
		ordered = []usage.PlanQuota{}
	}
	out := make([]EnrichedTank, 0, len(tanks))
	for _, t := range tanks {
		avgTokSec, lastTTFT := s.getModelSpeed(t.LogicalModel)
		et := EnrichedTank{
			Tank:         t,
			Pool:         usage.PoolForModel(t.LogicalModel),
			QuotaNote:    usage.QuotaNoteForModel(t.LogicalModel),
			AvgTokPerSec: avgTokSec,
			LastTTFTMs:   lastTTFT,
		}
		if et.Pool != "" && snap != nil {
			if pq, ok := snap[et.Pool]; ok && pq.Status != usage.StatusUnconfigured {
				rem, resetAt, wins := usage.EffectiveForModel(pq, t.LogicalModel, now)
				et.RemainingPct = rem
				et.ResetAt = resetAt
				et.ProbeStatus = pq.Status
				et.Stale = pq.Stale
				et.Windows = wins
			}
		}
		out = append(out, et)
	}
	return out, ordered
}

func (s *Server) enrichedTankUsage(ctx context.Context) []EnrichedTankUsage {
	raw, _ := s.Brain.Store.ListTankUsage(ctx)
	out := make([]EnrichedTankUsage, 0, len(raw))
	for _, u := range raw {
		listUSD := router.EstimateListCostUSD(u.LogicalModel, int(u.InputTokens), int(u.CachedTokens), int(u.OutputTokens))
		saved := listUSD - u.CostUSD
		if saved < 0 {
			saved = 0
		}
		out = append(out, EnrichedTankUsage{
			TankUsage:   u,
			ListCostUSD: listUSD,
			SavedUSD:    saved,
		})
	}
	return out
}

func (s *Server) handleListTanks(w http.ResponseWriter, r *http.Request) {
	tanks, err := s.Brain.Store.ListTanks(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	enriched, quotas := s.enrichTanksWithQuotas(tanks)
	usageLedger := s.enrichedTankUsage(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"foreground_model": s.Router.ForegroundModel(),
		"status_line":      s.Router.StatusLine(r.Context()),
		"tanks":            enriched,
		"quotas":           quotas,
		"usage":            usageLedger,
	})
}

func (s *Server) handleRefreshTanks(w http.ResponseWriter, r *http.Request) {
	if s.Usage != nil {
		s.Usage.Refresh(r.Context())
	}
	tanks, err := s.Brain.Store.ListTanks(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	enriched, quotas := s.enrichTanksWithQuotas(tanks)
	usageLedger := s.enrichedTankUsage(r.Context())
	s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "quotas"})
	writeJSON(w, http.StatusOK, map[string]any{
		"foreground_model": s.Router.ForegroundModel(),
		"status_line":      s.Router.StatusLine(r.Context()),
		"tanks":            enriched,
		"quotas":           quotas,
		"usage":            usageLedger,
	})
}

func (s *Server) handleSubscriptions(w http.ResponseWriter, r *http.Request) {
	st := engine.FetchSubRunnerStatus(r.Context(), s.SubRunnerURL, s.SubRunnerToken)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleCompareModels(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProjectID string `json:"project_id"`
		Message   string `json:"message"`
		ModelA    string `json:"model_a"`
		ModelB    string `json:"model_b"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.Message) == "" || strings.TrimSpace(req.ModelA) == "" || strings.TrimSpace(req.ModelB) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("message, model_a, and model_b are required"))
		return
	}

	type sideRes struct {
		Model      string             `json:"model"`
		Text       string             `json:"text"`
		DurationMs int64              `json:"duration_ms"`
		Tokens     int                `json:"tokens"`
		CostUSD    float64            `json:"cost_usd"`
		ToolTraces []engine.ToolTrace `json:"tool_traces,omitempty"`
		Error      string             `json:"error,omitempty"`
	}

	runOne := func(model string) sideRes {
		start := time.Now()
		res, err := s.runMouthTurn(r.Context(), chatRequest{
			SessionID: "compare",
			ProjectID: req.ProjectID,
			Message:   req.Message,
			Model:     model,
			Fork:      true,
		})
		out := sideRes{Model: model, DurationMs: time.Since(start).Milliseconds()}
		if err != nil {
			out.Error = err.Error()
			return out
		}
		out.Text = res.Text
		out.Tokens = res.InputTokens + res.OutputTokens
		out.CostUSD = router.EstimateCostUSD(model, res.InputTokens, res.CachedTokens, res.OutputTokens)
		out.ToolTraces = res.ToolTraces
		return out
	}

	var resA, resB sideRes
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); resA = runOne(req.ModelA) }()
	go func() { defer wg.Done(); resB = runOne(req.ModelB) }()
	wg.Wait()

	writeJSON(w, http.StatusOK, map[string]any{
		"prompt": req.Message,
		"a":      resA,
		"b":      resB,
	})
}

func (s *Server) handleListEvaluations(w http.ResponseWriter, r *http.Request) {
	evals, err := s.Brain.Store.ListEvaluations(r.Context(), r.URL.Query().Get("project_id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if evals == nil {
		evals = []brain.Evaluation{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"evaluations": evals})
}

func (s *Server) handleCreateEvaluation(w http.ResponseWriter, r *http.Request) {
	var e brain.Evaluation
	if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if e.ProjectID == "" {
		e.ProjectID = "global"
	}
	if err := s.Brain.Store.CreateEvaluation(r.Context(), &e); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, e)
}

func (s *Server) handleListClaims(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	activeOnly := r.URL.Query().Get("all") != "true"
	claims, err := s.Brain.Store.ListClaims(r.Context(), scope, activeOnly)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if claims == nil {
		claims = []brain.Claim{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"claims": claims})
}

func (s *Server) handleRetainClaim(w http.ResponseWriter, r *http.Request) {
	var c brain.Claim
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(c.Statement) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("statement is required"))
		return
	}
	if err := s.Brain.Retain(r.Context(), &c); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"claim":          c,
		"embedded":       len(c.Embedding) > 0,
		"embedding_dims": len(c.Embedding),
	})
}

func (s *Server) handleRecallClaims(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scope string `json:"scope"`
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	claims, err := s.Brain.Recall(r.Context(), req.Scope, req.Query, req.Limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if claims == nil {
		claims = []brain.Claim{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"claims": claims})
}

func (s *Server) handleUpdateClaimStatus(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Status brain.ClaimStatus `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Status == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("status is required"))
		return
	}
	if err := s.Brain.Store.UpdateClaimStatus(r.Context(), id, req.Status); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "status": req.Status})
}

func (s *Server) handleReflectBrain(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProjectID string `json:"project_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	cc, err := s.Workflows.CompileProjectContext(r.Context(), req.ProjectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, cc)
}

func (s *Server) handleReindexBrain(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scope string `json:"scope"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	res, err := s.Brain.Reindex(r.Context(), req.Scope)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDecayCheck(w http.ResponseWriter, r *http.Request) {
	created, err := s.Workflows.TriggerDecayCheck(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"decay_cards_created": created})
}

func (s *Server) handleSelectModel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Model) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("model is required"))
		return
	}
	s.Router.SetForegroundModel(req.Model)
	_, _ = s.Router.SavePolicy(r.Context(), "global", router.RoleChat, req.Model, nil, true)
	s.Broker.Publish("STATE_DELTA", map[string]any{
		"foreground_model": s.Router.ForegroundModel(),
		"status_line":      s.Router.StatusLine(r.Context()),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"foreground_model": s.Router.ForegroundModel(),
		"status_line":      s.Router.StatusLine(r.Context()),
	})
}

// --- ACP JSON-RPC 2.0 endpoint (HTTP POST & WebSocket) for Rex CLI and IDEs ---

type jsonRPCReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type jsonRPCResp struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id"`
	Result  any    `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (s *Server) dispatchACP(ctx context.Context, req jsonRPCReq) jsonRPCResp {
	resp := jsonRPCResp{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": 1,
			"agentInfo": map[string]any{
				"name":    "pantheond",
				"version": s.Version,
			},
			"agentCapabilities": map[string]any{
				"promptCapabilities": map[string]any{"embeddedContext": true},
			},
		}
	case "session/new":
		resp.Result = map[string]any{"sessionId": brain.NewID()}
	case "session/prompt":
		var params struct {
			SessionID string `json:"sessionId"`
			ProjectID string `json:"projectId"`
			Fork      bool   `json:"fork"`
			Model     string `json:"model"`
			Prompt    []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"prompt"`
		}
		_ = json.Unmarshal(req.Params, &params)
		var parts []string
		for _, p := range params.Prompt {
			if p.Text != "" {
				parts = append(parts, p.Text)
			}
		}
		turnRes, err := s.runMouthTurn(ctx, chatRequest{
			SessionID: params.SessionID,
			ProjectID: params.ProjectID,
			Message:   strings.Join(parts, "\n"),
			Model:     params.Model,
			Fork:      params.Fork,
		})
		if err != nil {
			resp.Error = &struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}{Code: -32000, Message: err.Error()}
			return resp
		}
		resp.Result = map[string]any{
			"stopReason":  "end_turn",
			"text":        turnRes.Text,
			"model":       turnRes.Model,
			"tool_traces": turnRes.ToolTraces,
		}
	default:
		resp.Error = &struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}{Code: -32601, Message: "method not found: " + req.Method}
	}
	return resp
}

func (s *Server) handleACPHTTP(w http.ResponseWriter, r *http.Request) {
	var req jsonRPCReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, s.dispatchACP(r.Context(), req))
}

func (s *Server) handleACPWS(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	for {
		var req jsonRPCReq
		if err := conn.ReadJSON(&req); err != nil {
			return
		}
		if err := conn.WriteJSON(s.dispatchACP(r.Context(), req)); err != nil {
			return
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeDomainError(w, code, err)
}

func normalizeMetricPath(p string) string {
	switch {
	case strings.HasPrefix(p, "/api/v1/projects/"):
		return "/api/v1/projects/:id"
	case strings.HasPrefix(p, "/api/v1/runs/"):
		return "/api/v1/runs/:id"
	case strings.HasPrefix(p, "/api/v1/inbox/"):
		return "/api/v1/inbox/:id"
	case strings.HasPrefix(p, "/api/v1/artifacts/"):
		return "/api/v1/artifacts/:id"
	default:
		return p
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
