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

// buildCodeModeBatchPrompt lists the pantheon.* helpers once, grouped by what the user says.
// It is the only place the helper list lives. local.* shows only when this pane turned local access on.
func buildCodeModeBatchPrompt(hasLocalBridge bool) string {
	var b strings.Builder
	b.WriteString("Built-in APIs inside execute_code, no discover_apis needed:\n")
	b.WriteString("- Spaces: pantheon.createProject({id?, name, repo_url?, default_branch?, stage?}), listProjects(), getProject(id), deleteProject(id), readState(project?), whereWeAre(spaceId)\n")
	b.WriteString("- Work: pantheon.startRun(projectId, prompt, repoUrl?, opts?) changes files in a Space. Verified changes commit straight onto the Space's main branch without a land gate. Use undoChange(ref) if the user wants to revert one, and pushSpace(spaceId) when the user says push or ship to push accumulated commits to GitHub. When asked to build and go live, pass {live: true} in opts. The Agent deploys after committing and an already live Space updates after each commit. For existing code, call makeSpaceLive directly and report its URL. Once work is started, acknowledge it and end the turn. Do not schedule follow-ups or poll getRun. Cards update on their own. Use getRun(runId) only for an explicit status request. steerRun(runId, note, immediate?), cancelRun(runId, reason?), listChanges(opts?), undoChange(ref), pushSpace(spaceId?), syncSpace(spaceId?), tagSpace(spaceId, tag, message?), rescueRun(ref, opts?)\n")
	b.WriteString("- Navigation: when the user asks to go to a Space or see an Agent, call pantheon.navigate({space_id}) or pantheon.navigate({run_id}) with the resolved ID.\n")
	b.WriteString("- Space git, read only: pantheon.gitLog(spaceId, limit?), pantheon.gitShow(spaceId, ref), pantheon.gitRead(spaceId, path, ref?)\n")
	b.WriteString("- Flow: pantheon.makeSpaceLive(spaceId, opts?), addCheckedRule(spaceId, title, kind, spec), listRules(spaceId?), setRule(ruleId, enabled), addWatcher(spaceId, kind, opts?), listWatchers(spaceId?)\n")
	b.WriteString("- Message board: pantheon.post(note, about?) leaves a note for later runs. listNotes({scope?, author?, model?, limit?}) lists or audits notes by who and which model wrote them. recall(query, scope?, limit?) and recallAcrossProjects(query, limit?) search it. retain(claim) keeps a fact with a layer and confidence.\n")
	b.WriteString("- Questions: pantheon.ask(question, options, defaultOption) asks a preference or an ambiguity with two to nine options and goes on with the default. Use it instead of a question in prose when the answer is a pick.\n")
	b.WriteString("- Blocked: pantheon.listBlocked(spaceId?) shows open Blocked items and Questions waiting for the user. When the user answers in words, pantheon.answerBlocked(id, answer) passes it on. Approving an irreversible item takes {approve: true, reason} and the reason is the user's own words.\n")
	b.WriteString("- Irreversible actions only: pantheon.emitCard({project_id?, title, summary, body?, options?})\n")
	if hasLocalBridge {
		b.WriteString("- This machine: local.on(), local.off(), local.revert(path?), local.listDir(path?), local.readFile(path), local.batchRead([path, ...]), local.writeFile(path, content), local.batchWrite([{path, content, expected_sha256?}]), local.exec(cmd, {cwd?, timeout_ms?}?). They work only while access is on.\n")
	}
	b.WriteString("Batch related calls into one or two execute_code scripts. Never shell out to the pantheon CLI. Call pantheon.* directly.")
	return b.String()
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
	state := "This pane turned local access on"
	access := "- Access is on. When the user says \"stop using my files\" or the like, call local.off() and confirm in one short sentence.\n- \"undo that\" about a local edit is local.revert(path?), it restores the file from the revert journal.\n"
	if !lc.LocalOn {
		state = "This pane can reach the user's machine but local access is OFF"
		access = "- Access is off. \"Here\" means the folder below. When the user says here, names a file with @ or asks to use their files, call local.on() first and then do it. Say nothing about the switch beyond one short line.\n- Never touch their machine while access is off.\n"
	}
	access += "- \"Put it here\": read the file from the Space with pantheon.gitRead(spaceId, path) for text or pantheon.readArtifact(id).base64 for an image, then local.writeFile(path, content, {base64: true for binary}) in the folder. Agents never write to this machine. If local tools are missing, say \"your laptop is not connected\".\n"
	return fmt.Sprintf(`%s (platform: %s, shell: %s, folder: %s, git branch: %s).
%s- local.* acts on the user's machine, for what they asked in this pane. Agents and Spaces live on the server and never see this folder unless you attach files to the request.
- local.exec runs under POSIX /bin/sh -c with the user's login PATH. Write plain POSIX syntax (&&, ||, $?) and avoid fish-only constructs. Commands the user types with ! run in %s.
- To give an agent a local file, read it here and pass it with the request. To put an agent's file on this machine, wait for the agent to finish and write it here.
- Do not mention bridges, transports or daemons. Do not volunteer the folder or branch unless asked.

%s`, state, platform, shellDesc, firstNonEmptyStr(lc.PinnedDir, "(none)"), firstNonEmptyStr(lc.GitBranch, "none"), access, shellShort, buildCodeModeBatchPrompt(true))
}
