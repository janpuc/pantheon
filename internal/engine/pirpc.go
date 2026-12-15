package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ResolveSubModel splits a Pantheon subscription model ID (sub/<cli-or-provider>/<model>)
// into its engine adapter name, optional provider flag, and bare CLI model ID.
func ResolveSubModel(model string) (adapter, provider, rawModel string) {
	m := strings.TrimSpace(model)
	if !strings.HasPrefix(m, "sub/") {
		return "", "", m
	}
	rest := strings.TrimPrefix(m, "sub/")
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) < 2 {
		return "", "", m
	}
	head, tail := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	switch strings.ToLower(head) {
	case "claude":
		return "claude-cli", "", tail
	case "codex":
		return "codex-cli", "", tail
	case "agy":
		return "acp", "", tail
	default:
		return "pi-rpc", head, tail
	}
}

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

// RunTurn sends a prompt over pi's JSON-lines RPC protocol and collects streamed text, tool traces, and token usage.
func (p *PiRPCAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	args := make([]string, len(p.Args))
	copy(args, p.Args)

	if strings.TrimSpace(req.Model) != "" {
		_, provider, bareModel := ResolveSubModel(req.Model)
		if provider != "" && bareModel != "" {
			args = append(args, "--provider", provider, "--model", bareModel)
		} else if idx := strings.Index(req.Model, "/"); idx > 0 && !strings.HasPrefix(req.Model, "sub/") {
			args = append(args, "--provider", req.Model[:idx], "--model", req.Model[idx+1:])
		} else {
			args = append(args, "--model", bareModel)
		}
	}

	if eff := strings.ToLower(strings.TrimSpace(req.Effort)); eff == "low" || eff == "medium" || eff == "high" || eff == "max" {
		args = append(args, "--thinking", eff)
	}

	var agentDir string
	if req.MCPServerURL != "" {
		dir, err := os.MkdirTemp("", "pantheon-pi-agent-*")
		if err != nil {
			return nil, fmt.Errorf("create temp pi agent dir: %w", err)
		}
		agentDir = dir
		defer os.RemoveAll(agentDir)

		// Symlink auth, settings, and model catalogs from the base agent dir so consumer logins carry over.
		if p.BaseAgentDir != "" {
			for _, name := range []string{"auth.json", "settings.json", "models.json", "models-store.json", "credentials"} {
				src := filepath.Join(p.BaseAgentDir, name)
				if _, err := os.Stat(src); err == nil {
					_ = os.Symlink(src, filepath.Join(agentDir, name))
				}
			}
		}

		serverCfg := map[string]any{
			"url":      req.MCPServerURL,
			"exposure": "direct",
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
	configureSubprocessGroup(cmd)
	if agentDir != "" {
		cmd.Env = append(os.Environ(), "PI_CODING_AGENT_DIR="+agentDir)
	}
	if req.WorkDir != "" {
		cmd.Dir = req.WorkDir
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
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
		killSubprocessGroup(cmd)
		_ = cmd.Wait()
	}()

	promptText := BuildCLIPrompt(req)
	rpcReq := buildPiRPCPromptPayload(promptText, req.Images)
	line, err := json.Marshal(rpcReq)
	if err != nil {
		return nil, err
	}
	if _, err := stdin.Write(append(line, '\n')); err != nil {
		return nil, fmt.Errorf("write pi-rpc prompt: %w", err)
	}

	var (
		text          strings.Builder
		thinking      strings.Builder
		traces        []ToolTrace
		traceIdxByID  = map[string]int{}
		toolArgsByID  = map[string]json.RawMessage{}
		inputTokens   int
		cachedTokens  int
		outputTokens  int
	)

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		var ev struct {
			Type                  string          `json:"type"`
			Delta                 string          `json:"delta"`
			Text                  string          `json:"text"`
			Thinking              string          `json:"thinking"`
			Reasoning             string          `json:"reasoning"`
			ToolCallID            string          `json:"tool_call_id"`
			ToolCallIDCamel       string          `json:"toolCallId"`
			ToolName              string          `json:"tool_name"`
			ToolNameCamel         string          `json:"toolName"`
			Args                  json.RawMessage `json:"args"`
			Result                json.RawMessage `json:"result"`
			IsError               bool            `json:"is_error"`
			IsErrorCamel          bool            `json:"isError"`
			Error                 string          `json:"error"`
			AssistantMessageEvent *struct {
				Type     string `json:"type"`
				Delta    string `json:"delta"`
				Thinking string `json:"thinking"`
			} `json:"assistantMessageEvent"`
			Message *struct {
				Role       string          `json:"role"`
				ToolCallID string          `json:"toolCallId"`
				ToolName   string          `json:"toolName"`
				IsError    bool            `json:"isError"`
				Content    json.RawMessage `json:"content"`
				Usage      *struct {
					Input     int `json:"input"`
					Output    int `json:"output"`
					CacheRead int `json:"cacheRead"`
				} `json:"usage"`
			} `json:"message"`
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			continue
		}
		type contentBlock struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			Thinking  string          `json:"thinking"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		parseBlocks := func(rawContent json.RawMessage) []contentBlock {
			trimmed := bytes.TrimSpace(rawContent)
			if len(trimmed) == 0 {
				return nil
			}
			if trimmed[0] == '[' {
				var blocks []contentBlock
				_ = json.Unmarshal(trimmed, &blocks)
				return blocks
			}
			if trimmed[0] == '"' {
				var s string
				if err := json.Unmarshal(trimmed, &s); err == nil && s != "" {
					return []contentBlock{{Type: "text", Text: s}}
				}
			}
			return nil
		}
		tcID := ev.ToolCallID
		if tcID == "" {
			tcID = ev.ToolCallIDCamel
		}
		tcName := ev.ToolName
		if tcName == "" {
			tcName = ev.ToolNameCamel
		}
		tcErr := ev.IsError || ev.IsErrorCamel
		upsertTrace := func(id, name string, args json.RawMessage, out string, isErr bool) {
			if id != "" {
				if idx, ok := traceIdxByID[id]; ok {
					if name != "" {
						traces[idx].Name = name
					}
					if len(args) > 0 {
						traces[idx].Arguments = args
					}
					if out != "" {
						traces[idx].Output = out
					}
					traces[idx].IsError = isErr
					return
				}
				traceIdxByID[id] = len(traces)
			}
			traces = append(traces, ToolTrace{
				Name:      name,
				Arguments: args,
				Output:    out,
				IsError:   isErr,
			})
		}
		switch ev.Type {
		case "thinking_delta", "thought_delta", "reasoning_delta":
			chunk := ev.Delta
			if chunk == "" {
				chunk = ev.Thinking
			}
			if chunk == "" {
				chunk = ev.Reasoning
			}
			if chunk == "" {
				chunk = ev.Text
			}
			if chunk != "" {
				thinking.WriteString(chunk)
				if onEvent != nil {
					onEvent(StreamEvent{Type: "thought_delta", Text: chunk})
				}
			}
		case "message_update", "text_delta":
			if ev.AssistantMessageEvent != nil && (ev.AssistantMessageEvent.Type == "thinking_delta" || ev.AssistantMessageEvent.Type == "thought_delta" || ev.AssistantMessageEvent.Type == "reasoning_delta") {
				tchunk := ev.AssistantMessageEvent.Delta
				if tchunk == "" {
					tchunk = ev.AssistantMessageEvent.Thinking
				}
				if tchunk != "" {
					thinking.WriteString(tchunk)
					if onEvent != nil {
						onEvent(StreamEvent{Type: "thought_delta", Text: tchunk})
					}
				}
				break
			}
			chunk := ev.Delta
			if chunk == "" {
				chunk = ev.Text
			}
			if chunk == "" && ev.AssistantMessageEvent != nil && ev.AssistantMessageEvent.Type == "text_delta" {
				chunk = ev.AssistantMessageEvent.Delta
			}
			if chunk != "" {
				text.WriteString(chunk)
				if onEvent != nil {
					onEvent(StreamEvent{Type: "text_delta", Text: chunk})
				}
			}
		case "tool_execution_start":
			if tcID != "" && len(ev.Args) > 0 {
				toolArgsByID[tcID] = ev.Args
			}
			if onEvent != nil {
				onEvent(StreamEvent{
					Type:       "tool_start",
					ToolCallID: tcID,
					ToolName:   tcName,
					ToolArgs:   string(ev.Args),
				})
			}
		case "tool_execution_end":
			argsRaw := ev.Args
			if len(argsRaw) == 0 && tcID != "" {
				argsRaw = toolArgsByID[tcID]
			}
			outStr := ""
			if len(ev.Result) > 0 {
				var s string
				if err := json.Unmarshal(ev.Result, &s); err == nil {
					outStr = s
				} else {
					outStr = string(ev.Result)
				}
			}
			upsertTrace(tcID, tcName, argsRaw, outStr, tcErr)
			if onEvent != nil {
				onEvent(StreamEvent{
					Type:       "tool_result",
					ToolCallID: tcID,
					ToolName:   tcName,
					ToolResult: outStr,
				})
			}
		case "message_end":
			if ev.Message != nil && ev.Message.Role == "toolResult" {
				var outParts []string
				for _, c := range parseBlocks(ev.Message.Content) {
					if c.Text != "" {
						outParts = append(outParts, c.Text)
					}
				}
				outStr := strings.Join(outParts, "\n")
				upsertTrace(ev.Message.ToolCallID, ev.Message.ToolName, toolArgsByID[ev.Message.ToolCallID], outStr, ev.Message.IsError)
				if onEvent != nil {
					onEvent(StreamEvent{
						Type:       "tool_result",
						ToolCallID: ev.Message.ToolCallID,
						ToolName:   ev.Message.ToolName,
						ToolResult: outStr,
					})
				}
			}
		case "turn_end":
			if ev.Message != nil && ev.Message.Role == "assistant" {
				if ev.Message.Usage != nil {
					inputTokens += ev.Message.Usage.Input
					cachedTokens += ev.Message.Usage.CacheRead
					outputTokens += ev.Message.Usage.Output
				}
				for _, c := range parseBlocks(ev.Message.Content) {
					if thinking.Len() == 0 && (c.Type == "thinking" || c.Type == "reasoning") {
						tc := c.Thinking
						if tc == "" {
							tc = c.Text
						}
						if tc != "" {
							thinking.WriteString(tc)
							if onEvent != nil {
								onEvent(StreamEvent{Type: "thought_delta", Text: tc})
							}
						}
					}
					if c.Type == "toolCall" && c.ID != "" && len(c.Arguments) > 0 {
						toolArgsByID[c.ID] = c.Arguments
						// Backfill already recorded trace if message_end arrived before turn_end.
						for i := range traces {
							if traces[i].Name == c.Name && len(traces[i].Arguments) == 0 {
								traces[i].Arguments = c.Arguments
							}
						}
					}
				}
			}
		case "error":
			return nil, fmt.Errorf("pi-rpc error: %s", ev.Error)
		case "agent_end", "agent_settled":
			if text.Len() == 0 || thinking.Len() == 0 {
				for i := len(ev.Messages) - 1; i >= 0; i-- {
					if ev.Messages[i].Role == "assistant" {
						needText := text.Len() == 0
						needThink := thinking.Len() == 0
						for _, c := range parseBlocks(ev.Messages[i].Content) {
							if needText && c.Type == "text" && c.Text != "" {
								text.WriteString(c.Text)
							}
							if needThink && (c.Type == "thinking" || c.Type == "reasoning") {
								tc := c.Thinking
								if tc == "" {
									tc = c.Text
								}
								if tc != "" {
									thinking.WriteString(tc)
								}
							}
						}
						if text.Len() > 0 {
							break
						}
					}
				}
			}
			return &TurnResult{
				Engine:       p.Name(),
				Model:        req.Model,
				Text:         text.String(),
				Thinking:     thinking.String(),
				ToolTraces:   traces,
				InputTokens:  inputTokens,
				CachedTokens: cachedTokens,
				OutputTokens: outputTokens,
				Steps:        1 + len(traces),
			}, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read pi-rpc stdout: %w", err)
	}
	if text.Len() == 0 && len(traces) == 0 && stderr.Len() > 0 {
		return nil, fmt.Errorf("pi-rpc exited with no output: %s", strings.TrimSpace(stderr.String()))
	}
	return &TurnResult{
		Engine:       p.Name(),
		Model:        req.Model,
		Text:         text.String(),
		Thinking:     thinking.String(),
		ToolTraces:   traces,
		InputTokens:  inputTokens,
		CachedTokens: cachedTokens,
		OutputTokens: outputTokens,
		Steps:        1 + len(traces),
	}, nil
}

func buildPiRPCPromptPayload(promptText string, images []ImageAttachment) map[string]any {
	rpcReq := map[string]any{
		"type":    "prompt",
		"message": promptText,
	}
	if len(images) > 0 {
		imgList := make([]map[string]any, 0, len(images))
		for _, img := range images {
			if strings.TrimSpace(img.DataBase64) == "" || strings.TrimSpace(img.MimeType) == "" {
				continue
			}
			imgList = append(imgList, map[string]any{
				"type":     "image",
				"data":     img.DataBase64,
				"mimeType": img.MimeType,
			})
		}
		if len(imgList) > 0 {
			rpcReq["images"] = imgList
		}
	}
	return rpcReq
}
