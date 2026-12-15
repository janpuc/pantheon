package main

import (
	"context"
	"crypto/hmac"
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

	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/usage"
)

var version = "v0.2.0"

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
	getACPAdapter := func(cmd string, args []string) *engine.ACPAdapter {
		key := cmd + "\x00" + strings.Join(args, "\x00")
		acpMu.Lock()
		defer acpMu.Unlock()
		if a, ok := acpAdapters[key]; ok {
			return a
		}
		a := engine.NewACPAdapter(cmd, args...)
		acpAdapters[key] = a
		return a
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

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
	})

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
		r.Body = http.MaxBytesReader(w, r.Body, 32<<20)
		var req engine.RemoteSubRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		var adapter engine.EngineAdapter
		switch req.Adapter {
		case "pi-rpc":
			bin := req.Command
			if bin == "" {
				bin = "pi"
			}
			a := engine.NewPiRPCAdapter(bin, req.Args...)
			a.BaseAgentDir = filepath.Join(homeDir, ".pi", "agent")
			adapter = a
		case "claude-cli":
			bin := req.Command
			if bin == "" {
				bin = "claude"
			}
			adapter = engine.NewClaudeCLIAdapter(bin, req.Args...)
		case "codex-cli":
			bin := req.Command
			if bin == "" {
				bin = "codex"
			}
			adapter = engine.NewCodexCLIAdapter(bin, homeDir, req.Args...)
		case "acp":
			cmd := req.Command
			args := req.Args
			if cmd == "" {
				cmd, args = resolveDefaultACP(req.Model)
			}
			adapter = getACPAdapter(cmd, args)
		default:
			writeErr(w, http.StatusBadRequest, fmt.Errorf("unsupported adapter %q", req.Adapter))
			return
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
			if err != nil {
				writeEv(engine.RemoteSubStreamEvent{Type: "error", Error: err.Error()})
				return
			}
			writeEv(engine.RemoteSubStreamEvent{Type: "result", Result: res})
			return
		}
		res, err := adapter.RunTurn(r.Context(), turnReq, nil)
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
		authPaths    []string
		authCheckCmd []string
		loginCmd     string
	}{
		{
			name:      "pi",
			adapter:   "pi-rpc",
			authPaths: []string{filepath.Join(homeDir, ".pi", "agent", "auth.json")},
			loginCmd:  "pantheon-login pi",
		},
		{
			name:    "claude",
			adapter: "claude-cli",
			authPaths: []string{
				filepath.Join(homeDir, ".claude", ".credentials.json"),
				filepath.Join(homeDir, ".claude.json"),
			},
			loginCmd: "pantheon-login claude",
		},
		{
			name:      "codex",
			adapter:   "codex-cli",
			authPaths: []string{filepath.Join(homeDir, ".codex", "auth.json")},
			loginCmd:  "pantheon-login codex",
		},
		{
			name:         "agy",
			adapter:      "acp",
			authCheckCmd: []string{"login", "--status"},
			authPaths: []string{
				filepath.Join(homeDir, ".config", "antigravity"),
				filepath.Join(homeDir, ".antigravity"),
			},
			loginCmd: "pantheon-login agy",
		},
	}

	out := make([]engine.SubCLIStatus, 0, len(specs))
	for _, s := range specs {
		st := engine.SubCLIStatus{
			Name:         s.name,
			Adapter:      s.adapter,
			LoginCommand: s.loginCmd,
		}
		if path, err := exec.LookPath(s.name); err == nil {
			st.Installed = true
			st.BinaryPath = path
			st.Version = quickVersion(path)
			if len(s.authCheckCmd) > 0 {
				sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				if err := exec.CommandContext(sctx, path, s.authCheckCmd...).Run(); err == nil {
					st.Authenticated = true
				}
				cancel()
			}
		}
		if !st.Authenticated {
			for _, ap := range s.authPaths {
				if info, err := os.Stat(ap); err == nil {
					if info.IsDir() {
						if entries, derr := os.ReadDir(ap); derr == nil && len(entries) > 0 {
							st.Authenticated = true
							break
						}
					} else if info.Size() > 2 {
						st.Authenticated = true
						break
					}
				}
			}
		}
		out = append(out, st)
	}
	return out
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

func envOr(k, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return fallback
}
