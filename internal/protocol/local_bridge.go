package protocol

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
)

const (
	localBridgePingPeriod = 25 * time.Second
	localBridgePongWait   = 65 * time.Second
	localBridgeWriteWait  = 10 * time.Second
	localBridgeMaxOutput  = 32 * 1024
)

type bridgeEnvelope struct {
	Type   string         `json:"type"` // call | cancel | result
	CallID string         `json:"call_id"`
	Method string         `json:"method,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
	OK     bool           `json:"ok,omitempty"`
	Result any            `json:"result,omitempty"`
	Error  string         `json:"error,omitempty"`
}

// LocalBridgeRegistry holds ephemeral Mouth-only WebSocket bridges keyed by client session_id.
// Bridges are strictly in-memory and removed automatically on disconnect.
type LocalBridgeRegistry struct {
	mu      sync.RWMutex
	bridges map[string]*wsLocalBridge
}

func NewLocalBridgeRegistry() *LocalBridgeRegistry {
	return &LocalBridgeRegistry{
		bridges: make(map[string]*wsLocalBridge),
	}
}

func (r *LocalBridgeRegistry) Register(sessionID string, b *wsLocalBridge) {
	if r == nil || strings.TrimSpace(sessionID) == "" || b == nil {
		return
	}
	r.mu.Lock()
	old := r.bridges[sessionID]
	r.bridges[sessionID] = b
	r.mu.Unlock()
	if old != nil && old != b {
		old.close()
	}
}

func (r *LocalBridgeRegistry) Unregister(sessionID string, b *wsLocalBridge) {
	if r == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	r.mu.Lock()
	if cur, ok := r.bridges[sessionID]; ok && (b == nil || cur == b) {
		delete(r.bridges, sessionID)
	}
	r.mu.Unlock()
}

func (r *LocalBridgeRegistry) Get(sessionID string) codemode.LocalBridge {
	if r == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	r.mu.RLock()
	b := r.bridges[sessionID]
	r.mu.RUnlock()
	if b == nil || b.isClosed() {
		return nil
	}
	return b
}

func (r *LocalBridgeRegistry) Has(sessionID string) bool {
	return r.Get(sessionID) != nil
}

type wsLocalBridge struct {
	sessionID string
	shell     string
	shellBin  string
	conn      *websocket.Conn

	writeMu sync.Mutex
	pendMu  sync.Mutex
	pending map[string]chan codemode.LocalToolResponse
	closed  bool
	done    chan struct{}
}

func newWSLocalBridge(sessionID, shell, shellBin string, conn *websocket.Conn) *wsLocalBridge {
	return &wsLocalBridge{
		sessionID: sessionID,
		shell:     strings.TrimSpace(shell),
		shellBin:  strings.TrimSpace(shellBin),
		conn:      conn,
		pending:   make(map[string]chan codemode.LocalToolResponse),
		done:      make(chan struct{}),
	}
}

func (b *wsLocalBridge) isClosed() bool {
	b.pendMu.Lock()
	defer b.pendMu.Unlock()
	return b.closed
}

func (b *wsLocalBridge) writeJSON(v any) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	_ = b.conn.SetWriteDeadline(time.Now().Add(localBridgeWriteWait))
	return b.conn.WriteJSON(v)
}

func (b *wsLocalBridge) writePing() error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	_ = b.conn.SetWriteDeadline(time.Now().Add(localBridgeWriteWait))
	return b.conn.WriteMessage(websocket.PingMessage, nil)
}

func (b *wsLocalBridge) close() {
	b.pendMu.Lock()
	if b.closed {
		b.pendMu.Unlock()
		return
	}
	b.closed = true
	pending := b.pending
	b.pending = make(map[string]chan codemode.LocalToolResponse)
	close(b.done)
	b.pendMu.Unlock()

	for callID, ch := range pending {
		select {
		case ch <- codemode.LocalToolResponse{CallID: callID, OK: false, Error: "local bridge disconnected"}:
		default:
		}
		close(ch)
	}
	_ = b.conn.Close()
}

// Call dispatches one local.* RPC call over the reverse WebSocket and forwards ctx cancellation.
func (b *wsLocalBridge) Call(ctx context.Context, req codemode.LocalToolRequest) (codemode.LocalToolResponse, error) {
	if req.CallID == "" {
		req.CallID = brain.NewID()
	}
	resCh := make(chan codemode.LocalToolResponse, 1)

	b.pendMu.Lock()
	if b.closed {
		b.pendMu.Unlock()
		return codemode.LocalToolResponse{}, fmt.Errorf("local bridge disconnected")
	}
	b.pending[req.CallID] = resCh
	b.pendMu.Unlock()

	cleanup := func() {
		b.pendMu.Lock()
		delete(b.pending, req.CallID)
		b.pendMu.Unlock()
	}

	if err := b.writeJSON(bridgeEnvelope{
		Type:   "call",
		CallID: req.CallID,
		Method: req.Method,
		Args:   req.Args,
	}); err != nil {
		cleanup()
		b.close()
		return codemode.LocalToolResponse{}, fmt.Errorf("local bridge send failed: %w", err)
	}

	select {
	case resp, ok := <-resCh:
		cleanup()
		if !ok {
			return codemode.LocalToolResponse{}, fmt.Errorf("local bridge disconnected")
		}
		return resp, nil
	case <-b.done:
		cleanup()
		return codemode.LocalToolResponse{}, fmt.Errorf("local bridge disconnected")
	case <-ctx.Done():
		cleanup()
		_ = b.writeJSON(bridgeEnvelope{
			Type:   "cancel",
			CallID: req.CallID,
		})
		return codemode.LocalToolResponse{}, ctx.Err()
	}
}

func (b *wsLocalBridge) serve(reg *LocalBridgeRegistry) {
	defer func() {
		reg.Unregister(b.sessionID, b)
		b.close()
	}()

	b.conn.SetReadLimit(8 << 20)
	_ = b.conn.SetReadDeadline(time.Now().Add(localBridgePongWait))
	b.conn.SetPongHandler(func(string) error {
		_ = b.conn.SetReadDeadline(time.Now().Add(localBridgePongWait))
		return nil
	})

	// Keepalive pings keep Cloudflare / Envoy idle WebSocket connections healthy.
	go func() {
		ticker := time.NewTicker(localBridgePingPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := b.writePing(); err != nil {
					b.close()
					return
				}
			case <-b.done:
				return
			}
		}
	}()

	for {
		var env bridgeEnvelope
		if err := b.conn.ReadJSON(&env); err != nil {
			return
		}
		_ = b.conn.SetReadDeadline(time.Now().Add(localBridgePongWait))
		if env.Type != "result" || env.CallID == "" {
			continue
		}
		b.pendMu.Lock()
		ch, ok := b.pending[env.CallID]
		if ok {
			delete(b.pending, env.CallID)
		}
		b.pendMu.Unlock()
		if ok {
			select {
			case ch <- codemode.LocalToolResponse{
				CallID: env.CallID,
				OK:     env.OK,
				Result: env.Result,
				Error:  env.Error,
			}:
			default:
			}
		}
	}
}

func checkSameOriginWS(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

var localBridgeUpgrader = websocket.Upgrader{
	ReadBufferSize:  8192,
	WriteBufferSize: 8192,
	CheckOrigin:     checkSameOriginWS,
}

func (s *Server) localBridges() *LocalBridgeRegistry {
	s.localBridgeOnce.Do(func() {
		if s.LocalBridges == nil {
			s.LocalBridges = NewLocalBridgeRegistry()
		}
	})
	return s.LocalBridges
}

// handleLocalBridge upgrades an authenticated TUI client into an ephemeral reverse WebSocket bridge.
func (s *Server) handleLocalBridge(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if sessionID == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("session_id query parameter is required"))
		return
	}
	shell := strings.TrimSpace(r.URL.Query().Get("shell"))
	shellBin := strings.TrimSpace(r.URL.Query().Get("shell_bin"))
	conn, err := localBridgeUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	reg := s.localBridges()
	bridge := newWSLocalBridge(sessionID, shell, shellBin, conn)
	reg.Register(sessionID, bridge)
	bridge.serve(reg)
}

type localCmdRequest struct {
	SessionID  string `json:"session_id"`
	ProjectID  string `json:"project_id"`
	Command    string `json:"command"`
	Cwd        string `json:"cwd,omitempty"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Output     string `json:"output,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

// handleLocalCmd records a user-initiated ! local shell command and output into Stream history
// so the Mouth sees it cleanly on the very next turn without triggering a wasted LLM call.
func (s *Server) handleLocalCmd(w http.ResponseWriter, r *http.Request) {
	var req localCmdRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	req.Command = strings.TrimSpace(req.Command)
	if req.Command == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("command is required"))
		return
	}
	if req.SessionID == "" {
		req.SessionID = "default"
	}
	if len(req.Output) > localBridgeMaxOutput {
		req.Output = req.Output[:localBridgeMaxOutput]
		req.Truncated = true
	}

	payload, _ := json.Marshal(map[string]any{
		"command":     req.Command,
		"cwd":         req.Cwd,
		"exit_code":   req.ExitCode,
		"duration_ms": req.DurationMs,
		"output":      req.Output,
		"truncated":   req.Truncated,
	})
	ev := &brain.Event{
		SessionID: req.SessionID,
		ProjectID: req.ProjectID,
		Kind:      brain.EventLocalCmd,
		Payload:   payload,
	}
	if err := s.Brain.Store.AppendEvent(r.Context(), ev); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":         ev.ID,
		"recorded":   true,
		"project_id": req.ProjectID,
	})
}

func shellSyntaxReminder(shellShort string) string {
	name := strings.TrimSpace(shellShort)
	if name == "" {
		name = "sh"
	}
	return fmt.Sprintf("Agent local.exec commands execute via fast non-interactive POSIX /bin/sh -c with the user's login PATH (always write clean POSIX sh syntax such as &&, ||, $?, VAR=val; avoid fish-only constructs like $status or set). User-typed ! commands continue to run in %s.", name)
}

func buildCodeModeBatchPrompt(hasLocalBridge bool) string {
	var b strings.Builder
	b.WriteString("Remote-First & Cluster-First Law:\n")
	b.WriteString("- Pantheon is a 100% remote-first, device-agnostic Kubernetes-native workspace. Projects live exclusively on the cluster (Brain, Git/workspace, worker runs, artifacts) and are never tied to local machine directories.\n")
	b.WriteString("- By default, all project creation, scaffolding, code generation, builds, and tests MUST execute on the remote Kubernetes cluster using pantheon.createProject + pantheon.startRun(project_id, prompt, repo_url) durable Restate worker Jobs, or cluster mcp.* tools.\n")
	if hasLocalBridge {
		b.WriteString("- Local workstation tools (local.*) are secondary and strictly an ephemeral session staging shelf on this device for explicit user in/out requests, never the project's canonical home. Default to cluster worker runs (pantheon.startRun) for project builds and scaffolding unless the user explicitly asks to inspect, edit, or move files on their local machine.\n")
	}
	b.WriteString("\nBuilt-in Code Mode APIs (inside execute_code, no discover_apis needed):\n")
	b.WriteString("- pantheon.createProject({id?, name, repo_url?, default_branch?, stage?})\n")
	b.WriteString("- pantheon.listProjects(), pantheon.getProject(id), pantheon.deleteProject(id)\n")
	b.WriteString("- pantheon.recall(query, scope?, limit?), pantheon.retain(statement, scope?, layer?, confidence?)\n")
	b.WriteString("- pantheon.readState(project?), pantheon.startRun(projectId, prompt, repoUrl?), pantheon.emitCard({project_id?, title, summary, body?, options?})\n")
	if hasLocalBridge {
		b.WriteString("- local.listDir(path?), local.readFile(path), local.batchRead([path, ...])\n")
		b.WriteString("- local.writeFile(path, content), local.batchWrite([{path, content, expected_sha256?}])\n")
		b.WriteString("- local.exec(cmd, {cwd?, timeout_ms?}?)\n")
	}
	b.WriteString("Batch Execution Protocol:\n")
	b.WriteString("- Skip discover_apis for the built-in pantheon.* and local.* APIs listed above; only call discover_apis for external mcp.* cluster tools.\n")
	b.WriteString("- Never shell out to the pantheon CLI to manage projects, memory, or cards; call pantheon.* directly in execute_code.\n")
	if hasLocalBridge {
		b.WriteString("- For cluster work, batch pantheon.createProject + pantheon.startRun + pantheon.retain in one execute_code script. When the user explicitly requests local staging shelf edits, batch multi-file reads (local.batchRead), multi-file writes (local.batchWrite), chained verification (local.exec(\"go mod tidy && go test -race ./...\")), and pantheon.retain into 1 to 2 execute_code scripts rather than 1 tool call per file.")
	} else {
		b.WriteString("- Batch related pantheon.* (createProject, startRun, retain) and mcp.* operations into 1 to 2 execute_code scripts rather than chaining single-operation tool calls.")
	}
	return b.String()
}

func buildRemoteVsLocalSystemPrompt(lc *localContext) string {
	if lc == nil {
		return ""
	}
	platform := strings.Trim(lc.OS+"/"+lc.Arch, "/")
	if platform == "" {
		platform = "unknown"
	}
	shellShort := strings.TrimSpace(lc.Shell)
	if shellShort == "" {
		shellShort = "sh"
	}
	shellDesc := shellShort
	if bin := strings.TrimSpace(lc.ShellBin); bin != "" && bin != shellShort {
		shellDesc = fmt.Sprintf("%s (%s)", shellShort, bin)
	}
	pinned := lc.PinnedDir
	if pinned == "" {
		pinned = "(none)"
	}
	branch := lc.GitBranch
	if branch == "" {
		branch = "none"
	}
	return fmt.Sprintf(`Remote-vs-Local Boundary (Internal Guidance):
- Cluster tools (mcp.*, pantheon.*, durable Restate worker runs via pantheon.startRun) execute on the remote Kubernetes cluster and are the canonical home for all projects, builds, scaffolding, and tests.
- Local tools (local.readFile, local.batchRead, local.listDir, local.writeFile, local.batchWrite, local.exec) operate strictly on an ephemeral session staging shelf on the user's current device (platform: %s, user shell: %s, session dir: %s, git branch: %s). Treat it purely as a temporary local in/out shelf for explicit user requests, never the project's canonical home.
- %s
- Never confuse temporary local workstation paths with remote cluster pods or worker sandboxes.
- Never mention 'local bridge', 'ephemeral bridge', 'pantheond', or internal transport plumbing to the user, and do not volunteer that the local directory or git branch is active unless the user specifically asks.

%s`, platform, shellDesc, pinned, branch, shellSyntaxReminder(shellShort), buildCodeModeBatchPrompt(true))
}
