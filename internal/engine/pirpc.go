package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// PiRPCAdapter drives official `pi --mode rpc --no-builtin-tools --no-session`
// wired to Pantheon's internal pantheon-codemode MCP server via a temporary agent dir mcp.json.
type PiRPCAdapter struct {
	Binary       string
	BaseAgentDir string
	Args         []string
}

// NewPiRPCAdapter creates an adapter launching pi in headless RPC mode with built-in tools disabled.
func NewPiRPCAdapter(binary string, extraArgs ...string) *PiRPCAdapter {
	if binary == "" {
		binary = "pi"
	}
	args := append([]string{"--mode", "rpc", "--no-builtin-tools", "--no-session"}, extraArgs...)
	return &PiRPCAdapter{
		Binary:       binary,
		BaseAgentDir: os.Getenv("PI_CODING_AGENT_DIR"),
		Args:         args,
	}
}

func (p *PiRPCAdapter) Name() string { return "pi-rpc" }

// RunTurn sends a prompt over pi's JSON-lines RPC protocol and collects streamed text and tool traces.
func (p *PiRPCAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	args := make([]string, len(p.Args))
	copy(args, p.Args)
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}

	var agentDir string
	if req.MCPServerURL != "" {
		dir, err := os.MkdirTemp("", "pantheon-pi-agent-*")
		if err != nil {
			return nil, fmt.Errorf("create temp pi agent dir: %w", err)
		}
		agentDir = dir
		defer os.RemoveAll(agentDir)

		// Symlink auth and settings from the base agent dir when present so consumer logins carry over.
		if p.BaseAgentDir != "" {
			for _, name := range []string{"auth.json", "settings.json", "models.json", "credentials"} {
				src := filepath.Join(p.BaseAgentDir, name)
				if _, err := os.Stat(src); err == nil {
					_ = os.Symlink(src, filepath.Join(agentDir, name))
				}
			}
		}

		serverCfg := map[string]any{
			"url":       req.MCPServerURL,
			"transport": "streamable-http",
			"exposure":  "direct",
		}
		if req.MCPToken != "" {
			serverCfg["headers"] = map[string]string{
				"Authorization": "Bearer " + req.MCPToken,
			}
		}
		mcpCfg := map[string]any{
			"mcpServers": map[string]any{
				"pantheon-codemode": serverCfg,
			},
		}
		b, err := json.MarshalIndent(mcpCfg, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("marshal pi mcp.json: %w", err)
		}
		if err := os.WriteFile(filepath.Join(agentDir, "mcp.json"), b, 0o600); err != nil {
			return nil, fmt.Errorf("write pi mcp.json: %w", err)
		}
	}

	cmd := exec.CommandContext(ctx, p.Binary, args...)
	if agentDir != "" {
		cmd.Env = append(os.Environ(), "PI_CODING_AGENT_DIR="+agentDir)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("pi-rpc stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("pi-rpc stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start pi-rpc %q: %w", p.Binary, err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	promptText := req.UserPrompt
	if strings.TrimSpace(req.CompiledPacket) != "" {
		promptText = req.CompiledPacket + "\n\n---\n\n" + req.UserPrompt
	}
	rpcReq := map[string]any{
		"type":    "prompt",
		"message": promptText,
	}
	line, err := json.Marshal(rpcReq)
	if err != nil {
		return nil, err
	}
	if _, err := stdin.Write(append(line, '\n')); err != nil {
		return nil, fmt.Errorf("write pi-rpc prompt: %w", err)
	}

	var (
		text   strings.Builder
		traces []ToolTrace
	)
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		var ev struct {
			Type       string          `json:"type"`
			Delta      string          `json:"delta"`
			Text       string          `json:"text"`
			ToolCallID string          `json:"tool_call_id"`
			ToolName   string          `json:"tool_name"`
			Args       json.RawMessage `json:"args"`
			Result     string          `json:"result"`
			IsError    bool            `json:"is_error"`
			Error      string          `json:"error"`
		}
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "message_update", "text_delta":
			chunk := ev.Delta
			if chunk == "" {
				chunk = ev.Text
			}
			text.WriteString(chunk)
			if onEvent != nil && chunk != "" {
				onEvent(StreamEvent{Type: "text_delta", Text: chunk})
			}
		case "tool_execution_start":
			if onEvent != nil {
				onEvent(StreamEvent{
					Type:       "tool_start",
					ToolCallID: ev.ToolCallID,
					ToolName:   ev.ToolName,
					ToolArgs:   string(ev.Args),
				})
			}
		case "tool_execution_end":
			traces = append(traces, ToolTrace{
				Name:      ev.ToolName,
				Arguments: ev.Args,
				Output:    ev.Result,
				IsError:   ev.IsError,
			})
			if onEvent != nil {
				onEvent(StreamEvent{
					Type:       "tool_result",
					ToolCallID: ev.ToolCallID,
					ToolName:   ev.ToolName,
					ToolResult: ev.Result,
				})
			}
		case "error":
			return nil, fmt.Errorf("pi-rpc error: %s", ev.Error)
		case "agent_end":
			return &TurnResult{
				Engine:     p.Name(),
				Model:      req.Model,
				Text:       text.String(),
				ToolTraces: traces,
				Steps:      1 + len(traces),
			}, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read pi-rpc stdout: %w", err)
	}
	return &TurnResult{
		Engine:     p.Name(),
		Model:      req.Model,
		Text:       text.String(),
		ToolTraces: traces,
		Steps:      1 + len(traces),
	}, nil
}
