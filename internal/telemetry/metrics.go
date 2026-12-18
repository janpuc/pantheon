package telemetry

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics aggregates all Pantheon Prometheus collectors for both pantheond and pantheon-sub-runner.
type Metrics struct {
	TurnsTotal            *prometheus.CounterVec
	TurnDuration          *prometheus.HistogramVec
	TurnTTFT              *prometheus.HistogramVec
	TokensTotal           *prometheus.CounterVec
	QuotaPoolRemaining    *prometheus.GaugeVec
	QuotaPoolResetTS      *prometheus.GaugeVec
	QuotaProbeOK          *prometheus.GaugeVec
	WorkerRunsTotal       *prometheus.CounterVec
	WorkerRunsActive      prometheus.Gauge
	SandboxClaimSec       *prometheus.HistogramVec
	SandboxReadySec       *prometheus.HistogramVec
	ForgeChangesTotal     *prometheus.GaugeVec
	ForgeLandSec          prometheus.Histogram
	CodeModeExecSec       prometheus.Histogram
	CodeModeExecsTotal    *prometheus.CounterVec
	CodeModePoolReady     prometheus.Gauge
	RealtimeSubscribers   prometheus.Gauge
	InboxOpen             prometheus.Gauge
	HTTPRequestsTotal     *prometheus.CounterVec
	HTTPRequestSec        *prometheus.HistogramVec
	AgentRepeatGuardTotal *prometheus.CounterVec
}

// NewMetrics registers all Pantheon Prometheus metrics against reg (using prometheus.DefaultRegisterer if nil).
func NewMetrics(reg prometheus.Registerer) *Metrics {
	if reg == nil {
		reg = prometheus.DefaultRegisterer
	}
	m := &Metrics{
		TurnsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_turns_total",
			Help: "Total LLM turns executed by role, model, adapter, and status.",
		}, []string{"role", "model", "adapter", "status"}),
		TurnDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "pantheon_turn_duration_seconds",
			Help:    "End-to-end LLM turn duration in seconds.",
			Buckets: []float64{0.25, 0.5, 1, 2, 5, 10, 20, 45, 90, 180, 300},
		}, []string{"role", "model", "adapter"}),
		TurnTTFT: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "pantheon_turn_ttft_seconds",
			Help:    "Time to first token in seconds.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 15, 30},
		}, []string{"role", "model"}),
		TokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_tokens_total",
			Help: "Total tokens consumed by model and kind (input, cached, output).",
		}, []string{"model", "kind"}),
		QuotaPoolRemaining: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pantheon_quota_pool_remaining_pct",
			Help: "Live effective remaining quota percentage per subscription or provider pool.",
		}, []string{"pool"}),
		QuotaPoolResetTS: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pantheon_tank_reset_timestamp_seconds",
			Help: "Unix timestamp of next quota window reset per pool.",
		}, []string{"pool"}),
		QuotaProbeOK: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pantheon_quota_probe_ok",
			Help: "Whether the latest quota probe succeeded for a pool (1=ok, 0=error).",
		}, []string{"pool"}),
		WorkerRunsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_worker_runs_total",
			Help: "Total worker runs by driver, model, and final status.",
		}, []string{"driver", "model", "status"}),
		WorkerRunsActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "pantheon_worker_runs_active",
			Help: "Current number of active worker runs.",
		}),
		SandboxClaimSec: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "pantheon_sandbox_claim_duration_seconds",
			Help:    "Duration to claim or provision a worker sandbox in seconds.",
			Buckets: []float64{0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
		}, []string{"driver"}),
		SandboxReadySec: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "pantheon_sandbox_ready_duration_seconds",
			Help:    "Duration from the start of the workflow sandbox step until the sandbox can be used, in seconds.",
			Buckets: []float64{0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
		}, []string{"driver"}),
		ForgeChangesTotal: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "pantheon_forge_changes_total",
			Help: "Current count of Forge changes grouped by status.",
		}, []string{"status"}),
		ForgeLandSec: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "pantheon_forge_land_duration_seconds",
			Help:    "Duration of atomic Forge change landings in seconds.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10},
		}),
		CodeModeExecSec: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "pantheon_codemode_exec_duration_seconds",
			Help:    "Duration of QuickJS-WASM Code Mode script executions in seconds.",
			Buckets: []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 15, 30},
		}),
		CodeModeExecsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_codemode_exec_total",
			Help: "Total Code Mode script executions by outcome.",
		}, []string{"status"}),
		CodeModePoolReady: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "pantheon_codemode_pool_ready",
			Help: "Current number of warm QuickJS-WASM runtimes ready in the pool.",
		}),
		RealtimeSubscribers: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "pantheon_realtime_subscribers",
			Help: "Current number of connected realtime WebSocket pulse subscribers.",
		}),
		InboxOpen: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "pantheon_inbox_cards_open",
			Help: "Current number of open Inbox decision cards waiting for a decision.",
		}),
		HTTPRequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_http_requests_total",
			Help: "Total HTTP requests handled by method, normalized route, and status code.",
		}, []string{"method", "route", "status"}),
		HTTPRequestSec: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "pantheon_http_request_duration_seconds",
			Help:    "HTTP request latency in seconds by normalized route.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 15, 60},
		}, []string{"route"}),
		AgentRepeatGuardTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_agent_repeat_guard_total",
			Help: "Total agent calls intercepted by the repeat guard by kind (fail or verify).",
		}, []string{"kind"}),
	}

	collectors := []prometheus.Collector{
		m.TurnsTotal, m.TurnDuration, m.TurnTTFT, m.TokensTotal,
		m.QuotaPoolRemaining, m.QuotaPoolResetTS, m.QuotaProbeOK,
		m.WorkerRunsTotal, m.WorkerRunsActive, m.SandboxClaimSec, m.SandboxReadySec,
		m.ForgeChangesTotal, m.ForgeLandSec,
		m.CodeModeExecSec, m.CodeModeExecsTotal, m.CodeModePoolReady,
		m.RealtimeSubscribers, m.InboxOpen,
		m.HTTPRequestsTotal, m.HTTPRequestSec,
		m.AgentRepeatGuardTotal,
	}
	for _, col := range collectors {
		if err := reg.Register(col); err != nil {
			// Ignore AlreadyRegisteredError so tests or shared default registries remain idempotent.
			if _, ok := err.(prometheus.AlreadyRegisteredError); !ok {
				panic(err)
			}
		}
	}
	return m
}

// InitModel materializes the turn and token series without recording a turn.
func (m *Metrics) InitModel(roles []string, model, adapter, driver string) {
	if model == "" {
		return
	}
	adapter, driver = normLabel(adapter, "api"), normLabel(driver, "k8s-job")
	for _, role := range roles {
		for _, status := range []string{"ok", "error"} {
			m.TurnsTotal.WithLabelValues(role, model, adapter, status)
		}
		m.TurnDuration.WithLabelValues(role, model, adapter)
		m.TurnTTFT.WithLabelValues(role, model)
	}
	for _, kind := range []string{"input", "cached", "output"} {
		m.TokensTotal.WithLabelValues(model, kind)
	}
	for _, status := range []string{"succeeded", "failed"} {
		m.WorkerRunsTotal.WithLabelValues(driver, model, status)
	}
}

// InitHTTPRoute materializes dashboard series before any traffic reaches a registered route.
func (m *Metrics) InitHTTPRoute(method, path string) {
	route := NormalizeRoute(path)
	m.HTTPRequestSec.WithLabelValues(route)
	for _, status := range []int{200, 201, 202, 204, 400, 401, 403, 404, 409, 422, 429, 500, 502, 503, 504} {
		m.HTTPRequestsTotal.WithLabelValues(method, route, strconv.Itoa(status))
	}
}

// InitRuntime materializes series whose labels are independent of models.
// Quota pool gauges stay absent until the first successful reading so a dashboard
// never plots an empty pool before a probe answered.
func (m *Metrics) InitRuntime(driver string, forgeStates []string) {
	m.SandboxClaimSec.WithLabelValues(normLabel(driver, "k8s-job"))
	m.SandboxReadySec.WithLabelValues(normLabel(driver, "k8s-job"))
	for _, state := range forgeStates {
		m.ForgeChangesTotal.WithLabelValues(state)
	}
	for _, status := range []string{"ok", "error"} {
		m.CodeModeExecsTotal.WithLabelValues(status)
	}
	for _, kind := range []string{"fail", "verify"} {
		m.AgentRepeatGuardTotal.WithLabelValues(kind)
	}
}

// HandlerFor returns an http.Handler serving reg (or prometheus.DefaultGatherer if nil).
func HandlerFor(reg prometheus.Gatherer) http.Handler {
	if reg == nil {
		return promhttp.Handler()
	}
	return promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
}

// ObserveTurn records turn count, duration, TTFT, and input/cached/output tokens.
func (m *Metrics) ObserveTurn(role, model, adapter, status string, dur, ttft time.Duration, inTok, cachedTok, outTok int) {
	if m == nil {
		return
	}
	role = normLabel(role, "chat")
	model = normLabel(model, "unknown")
	adapter = normLabel(adapter, "api")
	status = normLabel(status, "ok")
	m.TurnsTotal.WithLabelValues(role, model, adapter, status).Inc()
	if dur > 0 {
		m.TurnDuration.WithLabelValues(role, model, adapter).Observe(dur.Seconds())
	}
	if ttft > 0 {
		m.TurnTTFT.WithLabelValues(role, model).Observe(ttft.Seconds())
	}
	if inTok > 0 {
		m.TokensTotal.WithLabelValues(model, "input").Add(float64(inTok))
	}
	if cachedTok > 0 {
		m.TokensTotal.WithLabelValues(model, "cached").Add(float64(cachedTok))
	}
	if outTok > 0 {
		m.TokensTotal.WithLabelValues(model, "output").Add(float64(outTok))
	}
}

// ObserveHTTP records HTTP request count and latency for a normalized route.
func (m *Metrics) ObserveHTTP(method, route string, status int, dur time.Duration) {
	if m == nil {
		return
	}
	route = NormalizeRoute(route)
	m.HTTPRequestsTotal.WithLabelValues(normLabel(method, "GET"), route, fmt.Sprintf("%d", status)).Inc()
	if dur >= 0 {
		m.HTTPRequestSec.WithLabelValues(route).Observe(dur.Seconds())
	}
}

// ObserveSandboxClaim records sandbox provisioning/claim latency.
func (m *Metrics) ObserveSandboxClaim(driver string, dur time.Duration) {
	if m == nil || dur <= 0 {
		return
	}
	m.SandboxClaimSec.WithLabelValues(normLabel(driver, "k8s-job")).Observe(dur.Seconds())
}

// ObserveSandboxReady records the end to end workflow sandbox step latency.
func (m *Metrics) ObserveSandboxReady(driver string, dur time.Duration) {
	if m != nil && dur >= 0 {
		m.SandboxReadySec.WithLabelValues(normLabel(driver, "k8s-job")).Observe(dur.Seconds())
	}
}

// ObserveWorkerRun records a terminal worker run outcome.
func (m *Metrics) ObserveWorkerRun(driver, model, status string) {
	if m == nil {
		return
	}
	m.WorkerRunsTotal.WithLabelValues(normLabel(driver, "k8s-job"), normLabel(model, "unknown"), normLabel(status, "unknown")).Inc()
}

// ObserveForgeLand records an atomic Forge landing duration.
func (m *Metrics) ObserveForgeLand(dur time.Duration) {
	if m == nil || dur < 0 {
		return
	}
	m.ForgeLandSec.Observe(dur.Seconds())
}

// ObserveAgentRepeatGuard records one agent call intercepted by the repeat guard.
func (m *Metrics) ObserveAgentRepeatGuard(kind string) {
	if m == nil {
		return
	}
	m.AgentRepeatGuardTotal.WithLabelValues(normLabel(kind, "fail")).Inc()
}

// ObserveCodeMode records QuickJS Code Mode execution latency and outcome.
func (m *Metrics) ObserveCodeMode(ok bool, dur time.Duration) {
	if m == nil {
		return
	}
	st := "ok"
	if !ok {
		st = "error"
	}
	m.CodeModeExecsTotal.WithLabelValues(st).Inc()
	if dur >= 0 {
		m.CodeModeExecSec.Observe(dur.Seconds())
	}
}

// NormalizeRoute collapses dynamic IDs in API paths to keep Prometheus cardinality strictly bounded.
func NormalizeRoute(path string) string {
	path = strings.TrimSpace(path)
	if path == "" || path == "/" {
		return "/"
	}
	if !strings.HasPrefix(path, "/api/") && !strings.HasPrefix(path, "/git/") && !strings.HasPrefix(path, "/mcp") && !strings.HasPrefix(path, "/preview/") {
		if path == "/healthz" || path == "/readyz" || path == "/metrics" {
			return path
		}
		return "/static"
	}
	parts := strings.Split(path, "/")
	for i := 1; i < len(parts); i++ {
		seg := parts[i]
		if seg == "" {
			continue
		}
		if i >= 4 && looksLikeID(seg) {
			parts[i] = "{id}"
		} else if i == 2 && parts[1] == "git" {
			parts[i] = "{space}"
		} else if i == 2 && parts[1] == "preview" {
			parts[i] = "{space}"
		}
	}
	return strings.Join(parts, "/")
}

func looksLikeID(seg string) bool {
	if len(seg) >= 20 {
		return true
	}
	if strings.HasPrefix(seg, "artifact:") || strings.HasPrefix(seg, "01") && len(seg) >= 12 {
		return true
	}
	// 64-char BLAKE3 or SHA256 hex digest.
	if len(seg) == 64 && isLowerHex(seg, 64) {
		return true
	}
	return false
}

func normLabel(v, fallback string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return fallback
	}
	return v
}
