package protocol

import (
	"context"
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
	Type   string         `json:"type"`
	CallID string         `json:"call_id"`
	Method string         `json:"method,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
	OK     bool           `json:"ok,omitempty"`
	Result any            `json:"result,omitempty"`
	Error  string         `json:"error,omitempty"`
}

// LocalBridgeRegistry holds ephemeral Mouth-only WebSocket bridges keyed by client session_id.
type LocalBridgeRegistry struct {
	mu      sync.RWMutex
	bridges map[string]*wsLocalBridge
}

func NewLocalBridgeRegistry() *LocalBridgeRegistry {
	return &LocalBridgeRegistry{bridges: make(map[string]*wsLocalBridge)}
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

func (r *LocalBridgeRegistry) Has(sessionID string) bool { return r.Get(sessionID) != nil }

type wsLocalBridge struct {
	sessionID, shell, shellBin string
	conn                       *websocket.Conn
	writeMu, pendMu            sync.Mutex
	pending                    map[string]chan codemode.LocalToolResponse
	closed                     bool
	done                       chan struct{}
}

func newWSLocalBridge(sessionID, shell, shellBin string, conn *websocket.Conn) *wsLocalBridge {
	return &wsLocalBridge{
		sessionID: sessionID, shell: strings.TrimSpace(shell), shellBin: strings.TrimSpace(shellBin),
		conn: conn, pending: make(map[string]chan codemode.LocalToolResponse), done: make(chan struct{}),
	}
}

func (b *wsLocalBridge) isClosed() bool {
	b.pendMu.Lock()
	defer b.pendMu.Unlock()
	return b.closed
}

func (b *wsLocalBridge) writeLocked(fn func() error) error {
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	_ = b.conn.SetWriteDeadline(time.Now().Add(localBridgeWriteWait))
	return fn()
}

func (b *wsLocalBridge) writeJSON(v any) error {
	return b.writeLocked(func() error { return b.conn.WriteJSON(v) })
}

func (b *wsLocalBridge) close() {
	b.pendMu.Lock()
	if b.closed {
		b.pendMu.Unlock()
		return
	}
	pending := b.pending
	b.closed, b.pending = true, make(map[string]chan codemode.LocalToolResponse)
	close(b.done)
	b.pendMu.Unlock()
	for callID, ch := range pending {
		select {
		case ch <- codemode.LocalToolResponse{CallID: callID, Error: "local bridge disconnected"}:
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
	defer func() { b.pendMu.Lock(); delete(b.pending, req.CallID); b.pendMu.Unlock() }()

	if err := b.writeJSON(bridgeEnvelope{Type: "call", CallID: req.CallID, Method: req.Method, Args: req.Args}); err != nil {
		b.close()
		return codemode.LocalToolResponse{}, fmt.Errorf("local bridge send failed: %w", err)
	}
	select {
	case resp, ok := <-resCh:
		if !ok {
			return codemode.LocalToolResponse{}, fmt.Errorf("local bridge disconnected")
		}
		return resp, nil
	case <-b.done:
		return codemode.LocalToolResponse{}, fmt.Errorf("local bridge disconnected")
	case <-ctx.Done():
		_ = b.writeJSON(bridgeEnvelope{Type: "cancel", CallID: req.CallID})
		return codemode.LocalToolResponse{}, ctx.Err()
	}
}

func (b *wsLocalBridge) serve(reg *LocalBridgeRegistry) {
	defer func() { reg.Unregister(b.sessionID, b); b.close() }()
	b.conn.SetReadLimit(8 << 20)
	bumpRead := func() { _ = b.conn.SetReadDeadline(time.Now().Add(localBridgePongWait)) }
	bumpRead()
	b.conn.SetPongHandler(func(string) error { bumpRead(); return nil })
	go func() {
		ticker := time.NewTicker(localBridgePingPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if b.writeLocked(func() error { return b.conn.WriteMessage(websocket.PingMessage, nil) }) != nil {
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
		if b.conn.ReadJSON(&env) != nil {
			return
		}
		bumpRead()
		if env.Type != "result" || env.CallID == "" {
			continue
		}
		b.pendMu.Lock()
		ch, ok := b.pending[env.CallID]
		delete(b.pending, env.CallID)
		b.pendMu.Unlock()
		if ok {
			select {
			case ch <- codemode.LocalToolResponse{CallID: env.CallID, OK: env.OK, Result: env.Result, Error: env.Error}:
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
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

var localBridgeUpgrader = websocket.Upgrader{ReadBufferSize: 8192, WriteBufferSize: 8192, CheckOrigin: checkSameOriginWS}

func (s *Server) localBridges() *LocalBridgeRegistry {
	s.localBridgeOnce.Do(func() {
		if s.LocalBridges == nil {
			s.LocalBridges = NewLocalBridgeRegistry()
		}
	})
	return s.LocalBridges
}

func (s *Server) handleLocalBridge(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if sessionID == "" {
		writeDomainError(w, http.StatusBadRequest, fmt.Errorf("session_id query parameter is required"))
		return
	}
	if conn, err := localBridgeUpgrader.Upgrade(w, r, nil); err == nil {
		reg := s.localBridges()
		bridge := newWSLocalBridge(sessionID, r.URL.Query().Get("shell"), r.URL.Query().Get("shell_bin"), conn)
		reg.Register(sessionID, bridge)
		bridge.serve(reg)
	}
}

func (s *Server) handleLocalCmd() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		SessionID  string `json:"session_id"`
		ProjectID  string `json:"project_id"`
		Command    string `json:"command"`
		Cwd        string `json:"cwd,omitempty"`
		ExitCode   int    `json:"exit_code"`
		DurationMs int64  `json:"duration_ms,omitempty"`
		Output     string `json:"output,omitempty"`
		Truncated  bool   `json:"truncated,omitempty"`
	}) (any, error) {
		if req.Command = strings.TrimSpace(req.Command); req.Command == "" {
			return nil, errStatus(http.StatusBadRequest, "command is required")
		}
		req.SessionID = firstNonEmptyStr(req.SessionID, "default")
		if len(req.Output) > localBridgeMaxOutput {
			req.Output, req.Truncated = req.Output[:localBridgeMaxOutput], true
		}
		ev, err := s.appendEventJSON(r.Context(), req.SessionID, req.ProjectID, brain.EventLocalCmd, map[string]any{
			"command": req.Command, "cwd": req.Cwd, "exit_code": req.ExitCode,
			"duration_ms": req.DurationMs, "output": req.Output, "truncated": req.Truncated,
		})
		return map[string]any{"id": ev.ID, "recorded": true, "project_id": req.ProjectID}, err
	})
}

func buildCodeModeBatchPrompt(hasLocalBridge bool) string {
	localNote, localAPIs, batchRule := "", "", "- Batch related pantheon.* (createProject, startRun, retain) and mcp.* operations into 1 to 2 execute_code scripts rather than chaining single-operation tool calls."
	if hasLocalBridge {
		localNote = "- Local workstation tools (local.*) are secondary and strictly an ephemeral session staging shelf on this device for explicit user in/out requests, never the project's canonical home. Default to cluster worker runs (pantheon.startRun) for project builds and scaffolding unless the user explicitly asks to inspect, edit, or move files on their local machine.\n"
		localAPIs = "- local.listDir(path?), local.readFile(path), local.batchRead([path, ...])\n- local.writeFile(path, content), local.batchWrite([{path, content, expected_sha256?}])\n- local.exec(cmd, {cwd?, timeout_ms?}?)\n"
		batchRule = `- For cluster work, batch pantheon.createProject + pantheon.startRun + pantheon.retain in one execute_code script. When the user explicitly requests local staging shelf edits, batch multi-file reads (local.batchRead), multi-file writes (local.batchWrite), chained verification (local.exec("go mod tidy && go test -race ./...")), and pantheon.retain into 1 to 2 execute_code scripts rather than 1 tool call per file.`
	}
	return "Remote-First & Cluster-First Law:\n" +
		"- Pantheon is a 100% remote-first, device-agnostic Kubernetes-native workspace. Projects live exclusively on the cluster (Brain, Git/workspace, worker runs, artifacts) and are never tied to local machine directories.\n" +
		"- By default, all project creation, scaffolding, code generation, builds, and tests MUST execute on the remote Kubernetes cluster using durable worker jobs or cluster mcp.* tools. Use pantheon.startRun(project_id, prompt, repo_url) only when the user asks to change Space files. Answer questions, thinking, planning, reviews and research directly.\n" +
		localNote +
		"\nBuilt-in Code Mode APIs (inside execute_code, no discover_apis needed):\n" +
		"- pantheon.createProject({id?, name, repo_url?, default_branch?, stage?})\n" +
		"- pantheon.listProjects(), pantheon.getProject(id), pantheon.deleteProject(id)\n" +
		"- pantheon.recall(query, scope?, limit?), pantheon.retain(statement, scope?, layer?, confidence?)\n" +
		"- pantheon.readState(project?), pantheon.startRun(projectId, prompt, repoUrl?), pantheon.listDecisions()\n" +
		"- Play surfaces: pantheon.startSketch(prompt, opts?), pantheon.promoteSketch(id, opts?), pantheon.startArena(prompt, opts?), pantheon.pickArena(id, opts?). Use startSketch for casual sketch requests and startArena for parallel model variants instead of a full Space build. Use pickArena for picks and remixes such as mixing B's layout with A's speed and promoteSketch to make a Sketch a Space.\n" +
		"- Flow surfaces: pantheon.startCook(spaceId, goal, opts?) for overnight cooking such as 'cook this until 07:30, keep spare pools below 40%', pantheon.makeSpaceLive(spaceId, opts?) for 'make this live', pantheon.addCheckedRule(spaceId, title, kind, spec) for standing rules such as 'always enforce no semicolons here', pantheon.addWatcher(spaceId, kind, opts?) and pantheon.listWatchers(spaceId?) for tending, and pantheon.whereWeAre(spaceId) for resume. Call these directly without asking for confirmation.\n" +
		"- Stop a Forge run with pantheon.cancelRun(runId, reason?). Never suggest kubectl or Restate admin calls for this.\n" +
		"- Inspect Space Git with pantheon.gitLog(spaceId, limit?), pantheon.gitShow(spaceId, ref), and pantheon.gitRead(spaceId, path, ref?). These tools are read only.\n" +
		"- Ask about an irreversible action with pantheon.emitCard({project_id?, title, summary, body?, options?}).\n" +
		localAPIs +
		"Batch Execution Protocol:\n" +
		"- Skip discover_apis for the built-in pantheon.* and local.* APIs listed above; only call discover_apis for external mcp.* cluster tools.\n" +
		"- Never shell out to the pantheon CLI to manage projects, memory, or cards; call pantheon.* directly in execute_code.\n" +
		batchRule
}

func buildRemoteVsLocalSystemPrompt(lc *localContext) string {
	if lc == nil {
		return ""
	}
	platform, shellShort := firstNonEmptyStr(strings.Trim(lc.OS+"/"+lc.Arch, "/"), "unknown"), firstNonEmptyStr(lc.Shell, "sh")
	shellDesc := shellShort
	if bin := strings.TrimSpace(lc.ShellBin); bin != "" && bin != shellShort {
		shellDesc = fmt.Sprintf("%s (%s)", shellShort, bin)
	}
	return fmt.Sprintf(`Remote-vs-Local Boundary (Internal Guidance):
- Cluster tools (mcp.*, pantheon.*, durable Restate worker runs via pantheon.startRun) execute on the remote Kubernetes cluster and are the canonical home for all projects, builds, scaffolding, and tests.
- Local tools (local.readFile, local.batchRead, local.listDir, local.writeFile, local.batchWrite, local.exec) operate strictly on an ephemeral session staging shelf on the user's current device (platform: %s, user shell: %s, session dir: %s, git branch: %s). Treat it purely as a temporary local in/out shelf for explicit user requests, never the project's canonical home.
- Agent local.exec commands execute via fast non-interactive POSIX /bin/sh -c with the user's login PATH (always write clean POSIX sh syntax such as &&, ||, $?, VAR=val; avoid fish-only constructs like $status or set). User-typed ! commands continue to run in %s.
- Never confuse temporary local workstation paths with remote cluster pods or worker sandboxes.
- Never mention 'local bridge', 'ephemeral bridge', 'pantheond', or internal transport plumbing to the user, and do not volunteer that the local directory or git branch is active unless the user specifically asks.

%s`, platform, shellDesc, firstNonEmptyStr(lc.PinnedDir, "(none)"), firstNonEmptyStr(lc.GitBranch, "none"), shellShort, buildCodeModeBatchPrompt(true))
}
