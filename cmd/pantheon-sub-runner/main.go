package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/usage"
)

var version = "v0.2.0"

type subRunnerMetrics struct {
	turnsTotal   *prometheus.CounterVec
	turnDuration *prometheus.HistogramVec
	tokensTotal  *prometheus.CounterVec
	inflight     prometheus.Gauge
}

func newSubRunnerMetrics(reg prometheus.Registerer) *subRunnerMetrics {
	m := &subRunnerMetrics{
		turnsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_turns_total",
			Help: "Total subscription runner turns completed by role, model, adapter, and status.",
		}, []string{"role", "model", "adapter", "status"}),
		turnDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "pantheon_turn_duration_seconds",
			Help:    "Duration of subscription runner turns in seconds.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 40, 80, 160, 320},
		}, []string{"role", "model", "adapter"}),
		tokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "pantheon_tokens_total",
			Help: "Total tokens consumed by model and kind (input, cached, output).",
		}, []string{"model", "kind"}),
		inflight: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "pantheon_sub_runner_inflight",
			Help: "Number of currently in-flight /v1/turn requests.",
		}),
	}
	if reg != nil {
		reg.MustRegister(m.turnsTotal, m.turnDuration, m.tokensTotal, m.inflight)
	}
	return m
}

func (m *subRunnerMetrics) observeTurn(role, model, adapter, status string, dur time.Duration, inTok, cachedTok, outTok int) {
	if m == nil {
		return
	}
	m.turnsTotal.WithLabelValues(role, model, adapter, status).Inc()
	m.turnDuration.WithLabelValues(role, model, adapter).Observe(dur.Seconds())
	if inTok > 0 {
		m.tokensTotal.WithLabelValues(model, "input").Add(float64(inTok))
	}
	if cachedTok > 0 {
		m.tokensTotal.WithLabelValues(model, "cached").Add(float64(cachedTok))
	}
	if outTok > 0 {
		m.tokensTotal.WithLabelValues(model, "output").Add(float64(outTok))
	}
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Reap orphaned reparented zombie children when running as PID 1 inside container.
	startPID1ZombieReaper(ctx)

	var (
		acpMu       sync.Mutex
		acpAdapters = make(map[string]*engine.ACPAdapter)
	)
	getACPAdapter := func(cmd string, args []string) (*engine.ACPAdapter, bool) {
		key := cmd + "\x00" + strings.Join(args, "\x00")
		acpMu.Lock()
		defer acpMu.Unlock()
		if a, ok := acpAdapters[key]; ok {
			return a, true
		}
		a := engine.NewACPAdapter(cmd, args...)
		acpAdapters[key] = a
		return a, false
	}
	defer func() {
		acpMu.Lock()
		list := make([]*engine.ACPAdapter, 0, len(acpAdapters))
		for _, a := range acpAdapters {
			list = append(list, a)
		}
		acpAdapters = nil
		acpMu.Unlock()
		for _, a := range list {
			a.Close()
		}
	}()

	listenAddr := envOr("PANTHEON_SUB_RUNNER_ADDR", ":9090")
	authToken := strings.TrimSpace(os.Getenv("PANTHEON_SUB_RUNNER_TOKEN"))
	homeDir := envOr("HOME", "/home/pantheon")
	localBin := filepath.Join(homeDir, ".local", "bin")
	if curPath := os.Getenv("PATH"); !strings.Contains(curPath, localBin) {
		_ = os.Setenv("PATH", localBin+string(os.PathListSeparator)+curPath)
	}

	metrics := newSubRunnerMetrics(prometheus.DefaultRegisterer)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
	})
	mux.Handle("GET /metrics", promhttp.Handler())

	protected := http.NewServeMux()
	protected.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, engine.SubRunnerStatus{
			Enabled:   true,
			Reachable: true,
			CLIs:      probeCLIs(homeDir),
		})
	})

	protected.HandleFunc("GET /v1/usage", func(w http.ResponseWriter, r *http.Request) {
		scriptPath, sdkPath := usage.DefaultClaudePaths()
		quotas := usage.ProbeAllSubRunnerCLIs(r.Context(), scriptPath, sdkPath)
		writeJSON(w, http.StatusOK, map[string]any{"quotas": quotas})
	})

	protected.HandleFunc("POST /v1/turn", func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
		var req engine.RemoteSubRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			traceID, traceParent := resolveTraceContext(r.Header.Get("traceparent"), "")
			w.Header().Set("traceparent", traceParent)
			logger.Error("turn_error",
				"trace_id", traceID,
				"adapter", "",
				"model", "",
				"warm_reused", false,
				"duration_ms", time.Since(start).Milliseconds(),
				"in_tok", 0,
				"cached_tok", 0,
				"out_tok", 0,
				"steps", 0,
				"err", redact.RedactText(err.Error()),
			)
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		traceID, traceParent := resolveTraceContext(r.Header.Get("traceparent"), req.TraceParent)
		w.Header().Set("traceparent", traceParent)

		adapter, warmReused, err := resolveAdapter(req, homeDir, getACPAdapter)
		if err != nil {
			logger.Error("turn_error",
				"trace_id", traceID,
				"adapter", req.Adapter,
				"model", req.Model,
				"warm_reused", warmReused,
				"duration_ms", time.Since(start).Milliseconds(),
				"in_tok", 0,
				"cached_tok", 0,
				"out_tok", 0,
				"steps", 0,
				"err", redact.RedactText(err.Error()),
			)
			writeErr(w, http.StatusBadRequest, err)
			return
		}

		metrics.inflight.Inc()
		defer metrics.inflight.Dec()

		logger.Info("turn_start",
			"trace_id", traceID,
			"adapter", req.Adapter,
			"model", req.Model,
			"warm_reused", warmReused,
		)

		finishTurn := func(res *engine.TurnResult, turnErr error) {
			elapsed := time.Since(start)
			var inTok, cachedTok, outTok, steps int
			if res != nil {
				inTok, cachedTok, outTok, steps = res.InputTokens, res.CachedTokens, res.OutputTokens, res.Steps
			}
			role := strings.TrimSpace(req.Role)
			if res != nil && strings.TrimSpace(res.Role) != "" {
				role = strings.TrimSpace(res.Role)
			}
			if role == "" {
				role = "sub"
			}
			status := "ok"
			if turnErr != nil {
				status = "error"
			}
			metrics.observeTurn(role, req.Model, req.Adapter, status, elapsed, inTok, cachedTok, outTok)
			if turnErr != nil {
				logger.Error("turn_error",
					"trace_id", traceID,
					"adapter", req.Adapter,
					"model", req.Model,
					"warm_reused", warmReused,
					"duration_ms", elapsed.Milliseconds(),
					"in_tok", inTok,
					"cached_tok", cachedTok,
					"out_tok", outTok,
					"steps", steps,
					"err", redact.RedactText(turnErr.Error()),
				)
				return
			}
			logger.Info("turn_done",
				"trace_id", traceID,
				"adapter", req.Adapter,
				"model", req.Model,
				"warm_reused", warmReused,
				"duration_ms", elapsed.Milliseconds(),
				"in_tok", inTok,
				"cached_tok", cachedTok,
				"out_tok", outTok,
				"steps", steps,
				"err", "",
			)
		}

		turnReq := engine.TurnRequest{
			Model:             req.Model,
			Effort:            req.Effort,
			SystemPrompt:      req.SystemPrompt,
			CompiledPacket:    req.CompiledPacket,
			LocalSystemPrompt: req.LocalSystemPrompt,
			History:           req.History,
			UserPrompt:        req.UserPrompt,
			Images:            req.Images,
			MCPServerURL:      req.MCPServerURL,
			MCPToken:          req.MCPToken,
			WorkDir:           req.WorkDir,
		}
		if req.Stream {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			flusher, _ := w.(http.Flusher)
			var wmu sync.Mutex
			writeEv := func(ev engine.RemoteSubStreamEvent) {
				wmu.Lock()
				defer wmu.Unlock()
				_ = json.NewEncoder(w).Encode(ev)
				if flusher != nil {
					flusher.Flush()
				}
			}
			// Send lightweight 15s keepalive pings during long thinking/tool steps so idle stream deadlines never trip prematurely.
			keepaliveDone := make(chan struct{})
			go func() {
				ticker := time.NewTicker(15 * time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-ticker.C:
						writeEv(engine.RemoteSubStreamEvent{Type: "ping"})
					case <-keepaliveDone:
						return
					case <-r.Context().Done():
						return
					}
				}
			}()
			res, err := adapter.RunTurn(r.Context(), turnReq, func(ev engine.StreamEvent) {
				cp := ev
				writeEv(engine.RemoteSubStreamEvent{Type: "event", Event: &cp})
			})
			close(keepaliveDone)
			finishTurn(res, err)
			if err != nil {
				writeEv(engine.RemoteSubStreamEvent{Type: "error", Error: err.Error()})
				return
			}
			writeEv(engine.RemoteSubStreamEvent{Type: "result", Result: res})
			return
		}
		res, err := adapter.RunTurn(r.Context(), turnReq, nil)
		finishTurn(res, err)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	mux.Handle("/v1/", bearerMiddleware(authToken, protected))

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 15 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}()

	logger.Info("pantheon-sub-runner listening", "addr", listenAddr, "version", version, "home", homeDir)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "pantheon-sub-runner error: %v\n", err)
		os.Exit(1)
	}
}

func resolveAdapter(req engine.RemoteSubRequest, homeDir string, getACP func(string, []string) (*engine.ACPAdapter, bool)) (engine.EngineAdapter, bool, error) {
	switch req.Adapter {
	case "pi-rpc":
		a := engine.NewPiRPCAdapter(strOr(req.Command, "pi"), req.Args...)
		a.BaseAgentDir = filepath.Join(homeDir, ".pi", "agent")
		return a, false, nil
	case "claude-cli":
		return engine.NewClaudeCLIAdapter(strOr(req.Command, "claude"), req.Args...), false, nil
	case "codex-cli":
		return engine.NewCodexCLIAdapter(strOr(req.Command, "codex"), homeDir, req.Args...), false, nil
	case "acp":
		cmd, args := req.Command, req.Args
		if cmd == "" {
			cmd, args = resolveDefaultACP(req.Model)
		}
		a, reused := getACP(cmd, args)
		return a, reused, nil
	default:
		return nil, false, fmt.Errorf("unsupported adapter %q", req.Adapter)
	}
}

func resolveTraceContext(headerVal, bodyVal string) (traceID, traceParent string) {
	for _, candidate := range []string{headerVal, bodyVal} {
		if tid, tp, ok := parseTraceParent(candidate); ok {
			return tid, tp
		}
	}
	var tidBytes [16]byte
	var sidBytes [8]byte
	_, _ = rand.Read(tidBytes[:])
	_, _ = rand.Read(sidBytes[:])
	tid := hex.EncodeToString(tidBytes[:])
	sid := hex.EncodeToString(sidBytes[:])
	return tid, "00-" + tid + "-" + sid + "-01"
}

func parseTraceParent(raw string) (traceID, traceParent string, ok bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	parts := strings.Split(s, "-")
	if len(parts) != 4 {
		return "", "", false
	}
	ver, tid, sid, flags := parts[0], parts[1], parts[2], parts[3]
	if len(ver) != 2 || ver == "ff" || len(tid) != 32 || len(sid) != 16 || len(flags) != 2 {
		return "", "", false
	}
	if !isHexString(ver) || !isHexString(tid) || !isHexString(sid) || !isHexString(flags) {
		return "", "", false
	}
	if isAllZeroHex(tid) || isAllZeroHex(sid) {
		return "", "", false
	}
	return tid, ver + "-" + tid + "-" + sid + "-" + flags, true
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return len(s) > 0
}

func isAllZeroHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return false
		}
	}
	return true
}

func resolveDefaultACP(model string) (string, []string) {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "claude") && !strings.HasPrefix(m, "sub/agy/"):
		return "claude", []string{"--acp"}
	case (strings.Contains(m, "gpt") || strings.Contains(m, "codex")) && !strings.HasPrefix(m, "sub/agy/"):
		return "codex", []string{"acp"}
	default:
		return "agy", []string{"acp", "--disable-telemetry"}
	}
}

func probeCLIs(homeDir string) []engine.SubCLIStatus {
	specs := []struct {
		name         string
		adapter      string
		relAuthPaths []string
		authCheckCmd []string
	}{
		{"pi", "pi-rpc", []string{".pi/agent/auth.json"}, nil},
		{"claude", "claude-cli", []string{".claude/.credentials.json", ".claude.json"}, nil},
		{"codex", "codex-cli", []string{".codex/auth.json"}, nil},
		{"agy", "acp", []string{".config/antigravity", ".antigravity"}, []string{"login", "--status"}},
	}

	out := make([]engine.SubCLIStatus, 0, len(specs))
	for _, s := range specs {
		st := engine.SubCLIStatus{
			Name:         s.name,
			Adapter:      s.adapter,
			LoginCommand: "pantheon-login " + s.name,
		}
		if path, err := exec.LookPath(s.name); err == nil {
			st.Installed = true
			st.BinaryPath = path
			st.Version = quickVersion(path)
			if len(s.authCheckCmd) > 0 {
				sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				st.Authenticated = exec.CommandContext(sctx, path, s.authCheckCmd...).Run() == nil
				cancel()
			}
		}
		if !st.Authenticated {
			st.Authenticated = hasAuthPath(homeDir, s.relAuthPaths)
		}
		out = append(out, st)
	}
	return out
}

func hasAuthPath(homeDir string, relPaths []string) bool {
	for _, rel := range relPaths {
		ap := filepath.Join(homeDir, rel)
		info, err := os.Stat(ap)
		if err != nil {
			continue
		}
		if info.IsDir() {
			if entries, derr := os.ReadDir(ap); derr == nil && len(entries) > 0 {
				return true
			}
		} else if info.Size() > 2 {
			return true
		}
	}
	return false
}

func quickVersion(bin string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").CombinedOutput()
	if err != nil {
		return ""
	}
	line := strings.Split(strings.TrimSpace(string(out)), "\n")[0]
	if len(line) > 64 {
		line = line[:64]
	}
	return line
}

func bearerMiddleware(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" {
			got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			if !hmac.Equal([]byte(got), []byte(token)) {
				writeErr(w, http.StatusUnauthorized, fmt.Errorf("unauthorized"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]any{"error": err.Error()})
}

func strOr(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}

func envOr(k, fallback string) string {
	return strOr(strings.TrimSpace(os.Getenv(k)), fallback)
}
