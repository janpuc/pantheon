package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// ACPAdapter drives official unmodified ACP CLIs (such as agy acp, claude, codex)
// via coder/acp-go-sdk and attaches Pantheon's internal pantheon-codemode MCP server.
type ACPAdapter struct {
	Command string
	Args    []string
}

// NewACPAdapter creates an ACP engine adapter for the given CLI command.
func NewACPAdapter(command string, args ...string) *ACPAdapter {
	return &ACPAdapter{
		Command: command,
		Args:    args,
	}
}

func (a *ACPAdapter) Name() string { return "acp" }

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

// RunTurn spawns the official ACP CLI over stdio, attaches pantheon-codemode MCP, and runs one prompt turn.
func (a *ACPAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	if strings.TrimSpace(a.Command) == "" {
		return nil, fmt.Errorf("acp adapter command is not configured")
	}
	cmd := exec.CommandContext(ctx, a.Command, a.Args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("acp stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start acp command %q: %w", a.Command, err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	client := &acpTurnClient{onEvent: onEvent}
	conn := acp.NewClientSideConnection(client, stdin, stdout)

	if _, err := conn.Initialize(ctx, acp.InitializeRequest{
		ProtocolVersion: acp.ProtocolVersionNumber,
	}); err != nil {
		return nil, fmt.Errorf("acp initialize: %w", err)
	}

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
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{
		Cwd:        cwd,
		McpServers: mcpServers,
	})
	if err != nil {
		return nil, fmt.Errorf("acp new session: %w", err)
	}

	if strings.TrimSpace(req.Model) != "" {
		_, _, bareModel := ResolveSubModel(req.Model)
		if bareModel != "" {
			_, _ = conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{
				ValueId: &acp.SetSessionConfigOptionValueId{
					SessionId: sess.SessionId,
					ConfigId:  "model",
					Value:     acp.SessionConfigValueId(bareModel),
				},
			})
		}
	}

	promptText := BuildCLIPrompt(req)

	promptResp, err := conn.Prompt(ctx, acp.PromptRequest{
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
