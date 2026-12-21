package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/procgroup"
)

const defaultACPMaxIdleDaemons = 2

// ACPAdapter drives official unmodified ACP CLIs (such as agy acp, claude, codex)
// via coder/acp-go-sdk with a warm persistent daemon pool and pantheon-codemode MCP.
type ACPAdapter struct {
	Command string
	Args    []string
	MaxIdle int

	mu     sync.Mutex
	idle   []*acpDaemon
	closed bool
}

func NewACPAdapter(command string, args ...string) *ACPAdapter {
	return &ACPAdapter{Command: command, Args: args, MaxIdle: defaultACPMaxIdleDaemons}
}

func (a *ACPAdapter) Name() string { return "acp" }

func (a *ACPAdapter) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.closed = true
	daemons := a.idle
	a.idle = nil
	a.mu.Unlock()
	for _, d := range daemons {
		d.close()
	}
}

type acpDaemon struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	router    *acpClientRouter
	conn      *acp.ClientSideConnection
	doneCh    chan struct{}
	closeOnce sync.Once
	sessKey   string
	sessID    acp.SessionId
}

func (d *acpDaemon) alive() bool {
	if d == nil {
		return false
	}
	select {
	case <-d.doneCh:
		return false
	default:
		return true
	}
}

func (d *acpDaemon) close() {
	if d == nil {
		return
	}
	d.closeOnce.Do(func() {
		if d.router != nil {
			d.router.SetActive(nil)
		}
		if d.stdin != nil {
			_ = d.stdin.Close()
		}
		procgroup.Kill(d.cmd)
		select {
		case <-d.doneCh:
		case <-time.After(2 * time.Second):
		}
	})
}

// acpBaseClient supplies the shared disabled host-file/terminal/elicitation stubs for acp.Client.
type acpBaseClient struct{}

func (acpBaseClient) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}
func (acpBaseClient) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, nil
}
func (acpBaseClient) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, fmt.Errorf("direct host file read disabled: use pantheon-codemode MCP")
}
func (acpBaseClient) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, fmt.Errorf("direct host file write disabled: use pantheon-codemode MCP")
}
func (acpBaseClient) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, fmt.Errorf("direct host terminal disabled: use worker sandbox")
}
func (acpBaseClient) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, nil
}
func (acpBaseClient) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, nil
}
func (acpBaseClient) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, nil
}
func (acpBaseClient) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, nil
}

type acpClientRouter struct {
	acpBaseClient
	mu     sync.RWMutex
	active *acpTurnClient
}

func (r *acpClientRouter) SetActive(c *acpTurnClient) {
	r.mu.Lock()
	r.active = c
	r.mu.Unlock()
}

func (r *acpClientRouter) getActive() *acpTurnClient {
	r.mu.RLock()
	c := r.active
	r.mu.RUnlock()
	return c
}

func (r *acpClientRouter) RequestPermission(ctx context.Context, p acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	if c := r.getActive(); c != nil {
		return c.RequestPermission(ctx, p)
	}
	return (&acpTurnClient{}).RequestPermission(ctx, p)
}

func (r *acpClientRouter) SessionUpdate(ctx context.Context, p acp.SessionNotification) error {
	if c := r.getActive(); c != nil {
		return c.SessionUpdate(ctx, p)
	}
	return nil
}

type acpTurnClient struct {
	acpBaseClient
	mu         sync.Mutex
	text       strings.Builder
	thinking   strings.Builder
	traces     []ToolTrace
	traceByID  map[string]int
	traceStart map[string]time.Time
	doneSent   map[string]bool
	onEvent    func(StreamEvent)
	// forgeTools allows the run MCP Forge tools when the turn carries a run MCP server.
	forgeTools bool
}

func (c *acpTurnClient) hasOutput() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.Len() > 0 || c.thinking.Len() > 0 || len(c.traces) > 0
}

func (c *acpTurnClient) RequestPermission(_ context.Context, params acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	title, _ := params.ToolCall.Title.Value()
	if containsAny(strings.ToLower(title), "pantheon", "discover_apis", "execute_code") || c.forgeTools && isForgeToolTitle(title) {
		for _, opt := range params.Options {
			if opt.Kind == acp.PermissionOptionKindAllowOnce || strings.Contains(strings.ToLower(string(opt.OptionId)), "allow") {
				return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(opt.OptionId)}, nil
			}
		}
		if len(params.Options) > 0 {
			return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(params.Options[0].OptionId)}, nil
		}
	}
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
}

// carriesRunMCP reports whether the turn's MCP server is a run's Forge tool endpoint.
func carriesRunMCP(req TurnRequest) bool {
	u, err := url.Parse(req.MCPServerURL)
	return err == nil && strings.HasPrefix(u.Path, agenttools.RunMCPPathPrefix)
}

// isForgeToolTitle matches a title that is exactly a Forge tool name, optionally after a server
// prefix such as "mcp__server__" or "server: " or before a suffix such as " (server)".
// Builtin shell titles such as "npm run" stay denied.
func isForgeToolTitle(title string) bool {
	title = strings.TrimSpace(title)
	for _, name := range agenttools.ToolNames() {
		if title == name || strings.HasPrefix(title, name+" (") {
			return true
		}
		if prefix, ok := strings.CutSuffix(title, name); ok {
			for _, sep := range []string{"__", ": ", ":", "/", "."} {
				if strings.HasSuffix(prefix, sep) {
					return true
				}
			}
		}
	}
	return false
}

func cleanACPRawJSON(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return append(json.RawMessage(nil), trimmed...)
}

func extractACPToolOutput(rawOut json.RawMessage, content []acp.ToolCallContent) string {
	var parts []string
	for _, c := range content {
		if c.Content != nil && c.Content.Content.Text != nil {
			if txt := strings.TrimSpace(c.Content.Content.Text.Text); txt != "" {
				parts = append(parts, txt)
			}
		} else if c.Diff != nil && strings.TrimSpace(c.Diff.Path) != "" {
			parts = append(parts, "updated "+strings.TrimSpace(c.Diff.Path))
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	if cleaned := cleanACPRawJSON(rawOut); len(cleaned) > 0 {
		var s string
		if json.Unmarshal(cleaned, &s) == nil {
			return strings.TrimSpace(s)
		}
		return string(cleaned)
	}
	return ""
}

func (c *acpTurnClient) applyToolEventLocked(id, name string, rawIn json.RawMessage, hasStatus bool, status acp.ToolCallStatus, rawOut json.RawMessage, content []acp.ToolCallContent) {
	if c.traceByID == nil {
		c.traceByID, c.traceStart, c.doneSent = map[string]int{}, map[string]time.Time{}, map[string]bool{}
	}
	idx, created := -1, false
	if id != "" {
		if existing, ok := c.traceByID[id]; ok {
			idx = existing
			if name != "" {
				c.traces[idx].Name = name
			}
		}
	}
	if idx < 0 {
		created = true
		c.traces = append(c.traces, ToolTrace{ToolCallID: id, Name: firstNonEmpty(name, "tool")})
		idx = len(c.traces) - 1
		if id != "" {
			c.traceByID[id], c.traceStart[id] = idx, time.Now()
		}
	}

	argsUpdated := false
	if cleaned := stripHarnessToolArgs(cleanACPRawJSON(rawIn)); len(cleaned) > 0 && string(c.traces[idx].Arguments) != string(cleaned) {
		c.traces[idx].Arguments = cleaned
		argsUpdated = true
	}
	isTerminal := hasStatus && (status == acp.ToolCallStatusCompleted || status == acp.ToolCallStatusFailed)
	if created || (argsUpdated && !isTerminal) {
		emitEvent(c.onEvent, StreamEvent{Type: "tool_start", ToolCallID: id, ToolName: c.traces[idx].Name, ToolArgs: string(c.traces[idx].Arguments)})
	}
	if isTerminal {
		out := extractACPToolOutput(rawOut, content)
		if out == "" {
			if status == acp.ToolCallStatusFailed {
				out = "failed"
			} else {
				out = "done"
			}
		}
		c.traces[idx].Output, c.traces[idx].IsError = out, status == acp.ToolCallStatusFailed
		if id != "" {
			if st := c.traceStart[id]; !st.IsZero() {
				c.traces[idx].DurationMs = max(time.Since(st).Milliseconds(), 1)
			}
		}
		if id == "" || !c.doneSent[id] {
			if id != "" {
				c.doneSent[id] = true
			}
			emitEvent(c.onEvent, StreamEvent{Type: "tool_result", ToolCallID: id, ToolName: c.traces[idx].Name, ToolResult: out})
		}
	}
}

func (c *acpTurnClient) SessionUpdate(_ context.Context, params acp.SessionNotification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := params.Update
	if u.AgentThoughtChunk != nil && u.AgentThoughtChunk.Content.Text != nil && u.AgentThoughtChunk.Content.Text.Text != "" {
		txt := u.AgentThoughtChunk.Content.Text.Text
		c.thinking.WriteString(txt)
		emitEvent(c.onEvent, StreamEvent{Type: "thought_delta", Text: txt})
	}
	if u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil {
		txt := u.AgentMessageChunk.Content.Text.Text
		c.text.WriteString(txt)
		emitEvent(c.onEvent, StreamEvent{Type: "text_delta", Text: txt})
	}
	if tc := u.ToolCall; tc != nil {
		var name string
		if tc.Name != nil {
			name = strings.TrimSpace(*tc.Name)
		}
		c.applyToolEventLocked(strings.TrimSpace(string(tc.ToolCallId)), firstNonEmpty(strings.TrimSpace(tc.Title), name), tc.RawInput, true, tc.Status, tc.RawOutput, tc.Content)
	}
	if upd := u.ToolCallUpdate; upd != nil {
		title, _ := upd.Title.Value()
		nameVal, _ := upd.Name.Value()
		rawIn, _ := upd.RawInput.Value()
		status, hasStatus := upd.Status.Value()
		rawOut, _ := upd.RawOutput.Value()
		content, _ := upd.Content.Value()
		c.applyToolEventLocked(strings.TrimSpace(string(upd.ToolCallId)), firstNonEmpty(strings.TrimSpace(title), strings.TrimSpace(nameVal)), rawIn, hasStatus, status, rawOut, content)
	}
	return nil
}

func (a *ACPAdapter) spawnDaemon(ctx context.Context) (*acpDaemon, error) {
	cmd := exec.Command(a.Command, a.Args...)
	procgroup.Configure(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start acp command %q: %w", a.Command, err)
	}
	doneCh := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(doneCh)
	}()

	router := &acpClientRouter{}
	conn := acp.NewClientSideConnection(router, stdin, stdout)
	d := &acpDaemon{cmd: cmd, stdin: stdin, stdout: stdout, router: router, conn: conn, doneCh: doneCh}
	if _, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}); err != nil {
		d.close()
		return nil, fmt.Errorf("acp initialize: %w", err)
	}
	return d, nil
}

func acpSessionKey(req TurnRequest, cwd string) string {
	return strings.Join([]string{strings.TrimSpace(req.Model), req.MCPServerURL, req.MCPToken, cwd, strings.TrimSpace(req.ProjectID)}, "\x00")
}

func (a *ACPAdapter) checkoutDaemon(ctx context.Context, preferKey string) (*acpDaemon, bool, error) {
	a.mu.Lock()
	// Prefer an idle alive daemon already matching the target (model, MCP URL, cwd, project) key.
	pick := -1
	for i := len(a.idle) - 1; i >= 0; i-- {
		if d := a.idle[i]; d == nil || !d.alive() {
			if d != nil {
				go d.close()
			}
			a.idle = append(a.idle[:i], a.idle[i+1:]...)
			continue
		}
		if pick < 0 || a.idle[i].sessKey == preferKey {
			pick = i
			if a.idle[i].sessKey == preferKey {
				break
			}
		}
	}
	if pick >= 0 {
		d := a.idle[pick]
		a.idle = append(a.idle[:pick], a.idle[pick+1:]...)
		a.mu.Unlock()
		return d, true, nil
	}
	a.mu.Unlock()
	d, err := a.spawnDaemon(ctx)
	return d, false, err
}

func (a *ACPAdapter) releaseDaemon(d *acpDaemon) {
	if d == nil {
		return
	}
	d.router.SetActive(nil)
	if !d.alive() {
		d.close()
		return
	}
	maxIdle := a.MaxIdle
	if maxIdle <= 0 {
		maxIdle = defaultACPMaxIdleDaemons
	}
	a.mu.Lock()
	if a.closed || len(a.idle) >= maxIdle {
		a.mu.Unlock()
		d.close()
		return
	}
	a.idle = append(a.idle, d)
	a.mu.Unlock()
}

func (a *ACPAdapter) runTurnOnDaemon(ctx context.Context, d *acpDaemon, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, bool, error) {
	client := &acpTurnClient{onEvent: onEvent, forgeTools: carriesRunMCP(req)}
	d.router.SetActive(client)
	defer d.router.SetActive(nil)

	cwd := firstNonEmpty(req.WorkDir, "/tmp")
	key := acpSessionKey(req, cwd)

	// Safely reuse warm session only when model, MCP URL/token, cwd, and non-empty project match with no history override.
	reuseSession := d.sessID != "" && d.sessKey == key && strings.TrimSpace(req.ProjectID) != "" && len(req.History) == 0
	if !reuseSession {
		var mcpServers []acp.McpServer
		if req.MCPServerURL != "" {
			headers := []acp.HttpHeader{}
			if req.MCPToken != "" {
				headers = append(headers, acp.HttpHeader{Name: "Authorization", Value: "Bearer " + req.MCPToken})
			}
			mcpServers = append(mcpServers, acp.McpServer{
				Http: &acp.McpServerHttpInline{Name: "pantheon-codemode", Type: "http", Url: req.MCPServerURL, Headers: headers},
			})
		}
		sess, err := d.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: mcpServers})
		if err != nil {
			return nil, false, fmt.Errorf("acp new session failed: %w", err)
		}
		if strings.TrimSpace(req.Model) != "" {
			if _, _, bare := ResolveSubModel(req.Model); bare != "" {
				if _, err := d.conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{
					ValueId: &acp.SetSessionConfigOptionValueId{SessionId: sess.SessionId, ConfigId: "model", Value: acp.SessionConfigValueId(bare)},
				}); err != nil {
					return nil, false, fmt.Errorf("acp set model %q failed: %w", bare, err)
				}
			}
		}
		d.sessID, d.sessKey = sess.SessionId, key
	}

	promptResp, err := d.conn.Prompt(ctx, acp.PromptRequest{
		SessionId: d.sessID,
		Prompt:    buildACPPromptBlocks(BuildCLIPrompt(req), req.Images),
	})
	if err != nil {
		return nil, client.hasOutput(), fmt.Errorf("acp prompt: %w", err)
	}

	var inTok, cachedTok, outTok int
	if promptResp.Usage != nil {
		inTok, outTok = int(promptResp.Usage.InputTokens), int(promptResp.Usage.OutputTokens)
		if promptResp.Usage.CachedReadTokens != nil {
			cachedTok = int(*promptResp.Usage.CachedReadTokens)
		}
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	return &TurnResult{
		Engine: a.Name(), Model: req.Model, Text: client.text.String(), Thinking: client.thinking.String(),
		ToolTraces: client.traces, InputTokens: inTok, CachedTokens: cachedTok, OutputTokens: outTok, Steps: 1 + len(client.traces),
	}, true, nil
}

// RunTurn runs one prompt turn on a warm persistent ACP daemon, respawning automatically on EOF or crash.
func (a *ACPAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	if strings.TrimSpace(a.Command) == "" {
		return nil, fmt.Errorf("acp adapter command is not configured")
	}
	d, reused, err := a.checkoutDaemon(ctx, acpSessionKey(req, firstNonEmpty(req.WorkDir, "/tmp")))
	if err != nil {
		return nil, err
	}
	res, emitted, err := a.runTurnOnDaemon(ctx, d, req, onEvent)
	if err != nil && reused && !emitted && ctx.Err() == nil {
		d.close()
		fresh, serr := a.spawnDaemon(ctx)
		if serr != nil {
			return nil, serr
		}
		d = fresh
		res, _, err = a.runTurnOnDaemon(ctx, d, req, onEvent)
	}
	if err != nil || ctx.Err() != nil {
		d.close()
		return nil, err
	}
	a.releaseDaemon(d)
	return res, nil
}

func buildACPPromptBlocks(promptText string, images []ImageAttachment) []acp.ContentBlock {
	imgs := validImages(images)
	blocks := make([]acp.ContentBlock, 0, 1+len(imgs))
	blocks = append(blocks, acp.TextBlock(promptText))
	for _, img := range imgs {
		blocks = append(blocks, acp.ImageBlock(img.DataBase64, img.MimeType))
	}
	return blocks
}
