package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

const defaultACPMaxIdleDaemons = 2

// ACPAdapter drives official unmodified ACP CLIs (such as agy acp, claude, codex)
// via coder/acp-go-sdk with a warm persistent daemon pool and attaches Pantheon's internal
// pantheon-codemode MCP server.
type ACPAdapter struct {
	Command string
	Args    []string
	MaxIdle int

	mu     sync.Mutex
	idle   []*acpDaemon
	closed bool
}

// NewACPAdapter creates an ACP engine adapter for the given CLI command.
func NewACPAdapter(command string, args ...string) *ACPAdapter {
	return &ACPAdapter{
		Command: command,
		Args:    args,
		MaxIdle: defaultACPMaxIdleDaemons,
	}
}

func (a *ACPAdapter) Name() string { return "acp" }

// Close shuts down all idle warm ACP daemon processes cleanly.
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
		killSubprocessGroup(d.cmd)
		select {
		case <-d.doneCh:
		case <-time.After(2 * time.Second):
		}
	})
}

type acpClientRouter struct {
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

func (r *acpClientRouter) CompleteElicitation(ctx context.Context, p acp.CompleteElicitationNotification) error {
	if c := r.getActive(); c != nil {
		return c.CompleteElicitation(ctx, p)
	}
	return nil
}

func (r *acpClientRouter) CreateElicitation(ctx context.Context, p acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	if c := r.getActive(); c != nil {
		return c.CreateElicitation(ctx, p)
	}
	return acp.CreateElicitationResponse{}, nil
}

func (r *acpClientRouter) ReadTextFile(ctx context.Context, p acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, fmt.Errorf("direct host file read disabled: use pantheon-codemode MCP")
}

func (r *acpClientRouter) WriteTextFile(ctx context.Context, p acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, fmt.Errorf("direct host file write disabled: use pantheon-codemode MCP")
}

func (r *acpClientRouter) RequestPermission(ctx context.Context, params acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	if c := r.getActive(); c != nil {
		return c.RequestPermission(ctx, params)
	}
	return (&acpTurnClient{}).RequestPermission(ctx, params)
}

func (r *acpClientRouter) CreateTerminal(ctx context.Context, p acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, fmt.Errorf("direct host terminal disabled: use worker sandbox")
}

func (r *acpClientRouter) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, nil
}

func (r *acpClientRouter) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, nil
}

func (r *acpClientRouter) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, nil
}

func (r *acpClientRouter) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, nil
}

func (r *acpClientRouter) SessionUpdate(ctx context.Context, params acp.SessionNotification) error {
	if c := r.getActive(); c != nil {
		return c.SessionUpdate(ctx, params)
	}
	return nil
}

type acpTurnClient struct {
	mu         sync.Mutex
	text       strings.Builder
	thinking   strings.Builder
	traces     []ToolTrace
	traceByID  map[string]int
	traceStart map[string]time.Time
	doneSent   map[string]bool
	onEvent    func(StreamEvent)
}

func (c *acpTurnClient) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

func (c *acpTurnClient) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, nil
}

func (c *acpTurnClient) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, fmt.Errorf("direct host file read disabled: use pantheon-codemode MCP")
}

func (c *acpTurnClient) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, fmt.Errorf("direct host file write disabled: use pantheon-codemode MCP")
}

func (c *acpTurnClient) RequestPermission(_ context.Context, params acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	title := ""
	if v, ok := params.ToolCall.Title.Value(); ok {
		title = strings.ToLower(v)
	}
	allowed := strings.Contains(title, "pantheon") ||
		strings.Contains(title, "discover_apis") ||
		strings.Contains(title, "execute_code")
	if allowed {
		for _, opt := range params.Options {
			if opt.Kind == acp.PermissionOptionKindAllowOnce || strings.Contains(strings.ToLower(string(opt.OptionId)), "allow") {
				return acp.RequestPermissionResponse{
					Outcome: acp.NewRequestPermissionOutcomeSelected(opt.OptionId),
				}, nil
			}
		}
		if len(params.Options) > 0 {
			return acp.RequestPermissionResponse{
				Outcome: acp.NewRequestPermissionOutcomeSelected(params.Options[0].OptionId),
			}, nil
		}
	}
	return acp.RequestPermissionResponse{
		Outcome: acp.NewRequestPermissionOutcomeCancelled(),
	}, nil
}

func (c *acpTurnClient) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, fmt.Errorf("direct host terminal disabled: use worker sandbox")
}

func (c *acpTurnClient) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, nil
}

func (c *acpTurnClient) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, nil
}

func (c *acpTurnClient) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, nil
}

func (c *acpTurnClient) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, nil
}

func cleanACPRawJSON(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	cp := make(json.RawMessage, len(trimmed))
	copy(cp, trimmed)
	return cp
}

func acpToolDisplayName(name *string, title string) string {
	if t := strings.TrimSpace(title); t != "" {
		return t
	}
	if name != nil {
		if n := strings.TrimSpace(*name); n != "" {
			return n
		}
	}
	return ""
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
		if err := json.Unmarshal(cleaned, &s); err == nil {
			return strings.TrimSpace(s)
		}
		return string(cleaned)
	}
	return ""
}

func (c *acpTurnClient) ensureTraceLocked(id, name string) (int, bool) {
	if c.traceByID == nil {
		c.traceByID = make(map[string]int)
	}
	if c.traceStart == nil {
		c.traceStart = make(map[string]time.Time)
	}
	if c.doneSent == nil {
		c.doneSent = make(map[string]bool)
	}
	if id != "" {
		if idx, ok := c.traceByID[id]; ok {
			if name != "" {
				c.traces[idx].Name = name
			}
			return idx, false
		}
	}
	if name == "" {
		name = "tool"
	}
	c.traces = append(c.traces, ToolTrace{
		ToolCallID: id,
		Name:       name,
	})
	idx := len(c.traces) - 1
	if id != "" {
		c.traceByID[id] = idx
		c.traceStart[id] = time.Now()
	}
	return idx, true
}

func (c *acpTurnClient) finishTraceLocked(idx int, id string, status acp.ToolCallStatus, out string) {
	if out == "" {
		if status == acp.ToolCallStatusFailed {
			out = "failed"
		} else {
			out = "done"
		}
	}
	c.traces[idx].Output = out
	c.traces[idx].IsError = status == acp.ToolCallStatusFailed
	if id != "" {
		if st, ok := c.traceStart[id]; ok && !st.IsZero() {
			dur := time.Since(st).Milliseconds()
			if dur <= 0 {
				dur = 1
			}
			c.traces[idx].DurationMs = dur
		}
	}
	if c.onEvent != nil && (id == "" || !c.doneSent[id]) {
		if id != "" {
			c.doneSent[id] = true
		}
		c.onEvent(StreamEvent{
			Type:       "tool_result",
			ToolCallID: id,
			ToolName:   c.traces[idx].Name,
			ToolResult: out,
		})
	}
}

func (c *acpTurnClient) SessionUpdate(_ context.Context, params acp.SessionNotification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := params.Update
	if u.AgentThoughtChunk != nil && u.AgentThoughtChunk.Content.Text != nil {
		txt := u.AgentThoughtChunk.Content.Text.Text
		if txt != "" {
			c.thinking.WriteString(txt)
			if c.onEvent != nil {
				c.onEvent(StreamEvent{Type: "thought_delta", Text: txt})
			}
		}
	}
	if u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil {
		txt := u.AgentMessageChunk.Content.Text.Text
		c.text.WriteString(txt)
		if c.onEvent != nil {
			c.onEvent(StreamEvent{Type: "text_delta", Text: txt})
		}
	}
	if u.ToolCall != nil {
		tc := u.ToolCall
		id := strings.TrimSpace(string(tc.ToolCallId))
		name := acpToolDisplayName(tc.Name, tc.Title)
		idx, created := c.ensureTraceLocked(id, name)
		argsUpdated := false
		if rawIn := cleanACPRawJSON(tc.RawInput); len(rawIn) > 0 {
			if string(c.traces[idx].Arguments) != string(rawIn) {
				c.traces[idx].Arguments = rawIn
				argsUpdated = true
			}
		}
		if c.onEvent != nil && (created || argsUpdated) {
			c.onEvent(StreamEvent{
				Type:       "tool_start",
				ToolCallID: id,
				ToolName:   c.traces[idx].Name,
				ToolArgs:   string(c.traces[idx].Arguments),
			})
		}
		if tc.Status == acp.ToolCallStatusCompleted || tc.Status == acp.ToolCallStatusFailed {
			out := extractACPToolOutput(tc.RawOutput, tc.Content)
			c.finishTraceLocked(idx, id, tc.Status, out)
		}
	}
	if u.ToolCallUpdate != nil {
		upd := u.ToolCallUpdate
		id := strings.TrimSpace(string(upd.ToolCallId))
		var name string
		if title, ok := upd.Title.Value(); ok && strings.TrimSpace(title) != "" {
			name = strings.TrimSpace(title)
		} else if n, ok := upd.Name.Value(); ok && strings.TrimSpace(n) != "" {
			name = strings.TrimSpace(n)
		}
		idx, created := c.ensureTraceLocked(id, name)
		argsUpdated := false
		if rawIn, ok := upd.RawInput.Value(); ok {
			if cleaned := cleanACPRawJSON(rawIn); len(cleaned) > 0 && string(c.traces[idx].Arguments) != string(cleaned) {
				c.traces[idx].Arguments = cleaned
				argsUpdated = true
			}
		}
		status, hasStatus := upd.Status.Value()
		isTerminal := hasStatus && (status == acp.ToolCallStatusCompleted || status == acp.ToolCallStatusFailed)
		if c.onEvent != nil && (created || (argsUpdated && !isTerminal)) {
			c.onEvent(StreamEvent{
				Type:       "tool_start",
				ToolCallID: id,
				ToolName:   c.traces[idx].Name,
				ToolArgs:   string(c.traces[idx].Arguments),
			})
		}
		if isTerminal {
			rawOut, _ := upd.RawOutput.Value()
			content, _ := upd.Content.Value()
			out := extractACPToolOutput(rawOut, content)
			c.finishTraceLocked(idx, id, status, out)
		}
	}
	return nil
}

func (a *ACPAdapter) spawnDaemon(ctx context.Context) (*acpDaemon, error) {
	cmd := exec.Command(a.Command, a.Args...)
	configureSubprocessGroup(cmd)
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
	d := &acpDaemon{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		router: router,
		conn:   conn,
		doneCh: doneCh,
	}
	if _, err := conn.Initialize(ctx, acp.InitializeRequest{
		ProtocolVersion: acp.ProtocolVersionNumber,
	}); err != nil {
		d.close()
		return nil, fmt.Errorf("acp initialize: %w", err)
	}
	return d, nil
}

func (a *ACPAdapter) checkoutDaemon(ctx context.Context) (*acpDaemon, bool, error) {
	a.mu.Lock()
	for len(a.idle) > 0 {
		last := len(a.idle) - 1
		d := a.idle[last]
		a.idle = a.idle[:last]
		if d != nil && d.alive() {
			a.mu.Unlock()
			return d, true, nil
		}
		if d != nil {
			go d.close()
		}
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

var errACPSessionBeforePrompt = errors.New("acp new session failed")

func (a *ACPAdapter) runTurnOnDaemon(ctx context.Context, d *acpDaemon, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	client := &acpTurnClient{onEvent: onEvent}
	d.router.SetActive(client)
	defer d.router.SetActive(nil)

	var mcpServers []acp.McpServer
	if req.MCPServerURL != "" {
		headers := []acp.HttpHeader{}
		if req.MCPToken != "" {
			headers = append(headers, acp.HttpHeader{
				Name:  "Authorization",
				Value: "Bearer " + req.MCPToken,
			})
		}
		mcpServers = append(mcpServers, acp.McpServer{
			Http: &acp.McpServerHttpInline{
				Name:    "pantheon-codemode",
				Type:    "http",
				Url:     req.MCPServerURL,
				Headers: headers,
			},
		})
	}

	cwd := req.WorkDir
	if cwd == "" {
		cwd = "/tmp"
	}
	sess, err := d.conn.NewSession(ctx, acp.NewSessionRequest{
		Cwd:        cwd,
		McpServers: mcpServers,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errACPSessionBeforePrompt, err)
	}

	if strings.TrimSpace(req.Model) != "" {
		_, _, bareModel := ResolveSubModel(req.Model)
		if bareModel != "" {
			_, _ = d.conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{
				ValueId: &acp.SetSessionConfigOptionValueId{
					SessionId: sess.SessionId,
					ConfigId:  "model",
					Value:     acp.SessionConfigValueId(bareModel),
				},
			})
		}
	}

	promptText := BuildCLIPrompt(req)

	promptResp, err := d.conn.Prompt(ctx, acp.PromptRequest{
		SessionId: sess.SessionId,
		Prompt:    buildACPPromptBlocks(promptText, req.Images),
	})
	if err != nil {
		return nil, fmt.Errorf("acp prompt: %w", err)
	}

	var inTok, cachedTok, outTok int
	if promptResp.Usage != nil {
		inTok = int(promptResp.Usage.InputTokens)
		outTok = int(promptResp.Usage.OutputTokens)
		if promptResp.Usage.CachedReadTokens != nil {
			cachedTok = int(*promptResp.Usage.CachedReadTokens)
		}
	}

	client.mu.Lock()
	defer client.mu.Unlock()
	return &TurnResult{
		Engine:       a.Name(),
		Model:        req.Model,
		Text:         client.text.String(),
		Thinking:     client.thinking.String(),
		ToolTraces:   client.traces,
		InputTokens:  inTok,
		CachedTokens: cachedTok,
		OutputTokens: outTok,
		Steps:        1 + len(client.traces),
	}, nil
}

// RunTurn runs one prompt turn on a warm persistent ACP daemon, respawning automatically on EOF or crash.
func (a *ACPAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	if strings.TrimSpace(a.Command) == "" {
		return nil, fmt.Errorf("acp adapter command is not configured")
	}
	d, reused, err := a.checkoutDaemon(ctx)
	if err != nil {
		return nil, err
	}

	res, err := a.runTurnOnDaemon(ctx, d, req, onEvent)
	if err != nil && reused && errors.Is(err, errACPSessionBeforePrompt) && ctx.Err() == nil {
		// Stale warm daemon died between turns: destroy it and respawn cleanly once.
		d.close()
		fresh, serr := a.spawnDaemon(ctx)
		if serr != nil {
			return nil, serr
		}
		d = fresh
		res, err = a.runTurnOnDaemon(ctx, d, req, onEvent)
	}
	if err != nil || ctx.Err() != nil {
		d.close()
		return nil, err
	}
	a.releaseDaemon(d)
	return res, nil
}

func buildACPPromptBlocks(promptText string, images []ImageAttachment) []acp.ContentBlock {
	blocks := make([]acp.ContentBlock, 0, 1+len(images))
	blocks = append(blocks, acp.TextBlock(promptText))
	for _, img := range images {
		if strings.TrimSpace(img.DataBase64) == "" || strings.TrimSpace(img.MimeType) == "" {
			continue
		}
		blocks = append(blocks, acp.ImageBlock(img.DataBase64, img.MimeType))
	}
	return blocks
}
