package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/janpuc/pantheon/internal/procgroup"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// ResolveSubModel splits a Pantheon subscription model ID (sub/<cli-or-provider>/<model>)
// into its engine adapter name, optional provider flag, and bare CLI model ID.
func ResolveSubModel(model string) (adapter, provider, rawModel string) {
	m := strings.TrimSpace(model)
	if !strings.HasPrefix(m, "sub/") {
		return "", "", m
	}
	head, tail, ok := strings.Cut(strings.TrimPrefix(m, "sub/"), "/")
	if !ok {
		return "", "", m
	}
	head, tail = strings.TrimSpace(head), strings.TrimSpace(tail)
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

func NewPiRPCAdapter(binary string, extraArgs ...string) *PiRPCAdapter {
	return &PiRPCAdapter{
		Binary:       firstNonEmpty(binary, "pi"),
		BaseAgentDir: os.Getenv("PI_CODING_AGENT_DIR"),
		Args:         append([]string{"--mode", "rpc", "--no-builtin-tools", "--no-session"}, extraArgs...),
	}
}

func (p *PiRPCAdapter) Name() string { return "pi-rpc" }

type piContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func parsePiBlocks(rawContent json.RawMessage) []piContentBlock {
	trimmed := bytes.TrimSpace(rawContent)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '[' {
		var blocks []piContentBlock
		_ = json.Unmarshal(trimmed, &blocks)
		return blocks
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil && s != "" {
			return []piContentBlock{{Type: "text", Text: s}}
		}
	}
	return nil
}

func (p *PiRPCAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	args := append([]string(nil), p.Args...)
	if strings.TrimSpace(req.Model) != "" {
		_, provider, bareModel := ResolveSubModel(req.Model)
		if provider != "" && bareModel != "" {
			args = append(args, "--provider", provider, "--model", bareModel)
		} else if prov, mod, ok := strings.Cut(req.Model, "/"); ok && prov != "" && !strings.HasPrefix(req.Model, "sub/") {
			args = append(args, "--provider", prov, "--model", mod)
		} else {
			args = append(args, "--model", bareModel)
		}
	}
	if eff := normalizeEffort(req.Effort); eff != "" {
		args = append(args, "--thinking", eff)
	}

	var extraEnv []string
	if req.MCPServerURL != "" {
		agentDir, err := os.MkdirTemp("", "pantheon-pi-agent-*")
		if err != nil {
			return nil, fmt.Errorf("create temp pi agent dir: %w", err)
		}
		defer os.RemoveAll(agentDir)
		if p.BaseAgentDir != "" {
			for _, name := range []string{"auth.json", "settings.json", "models.json", "models-store.json", "credentials"} {
				if src := filepath.Join(p.BaseAgentDir, name); func() bool { _, err := os.Stat(src); return err == nil }() {
					_ = os.Symlink(src, filepath.Join(agentDir, name))
				}
			}
		}
		if _, err := writeMCPJSON(agentDir, map[string]any{"url": req.MCPServerURL, "exposure": "direct"}, req.MCPToken); err != nil {
			return nil, fmt.Errorf("write pi mcp.json: %w", err)
		}
		extraEnv = append(extraEnv, "PI_CODING_AGENT_DIR="+agentDir)
	}

	cmd := newSubprocessCmd(ctx, p.Binary, args, req.WorkDir, extraEnv...)
	var stderr lockedBuffer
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
		procgroup.Kill(cmd)
		_ = cmd.Wait()
	}()

	line, err := json.Marshal(buildPiRPCPromptPayload(BuildCLIPrompt(req), req.Images))
	if err != nil {
		return nil, err
	}
	if _, err := stdin.Write(append(line, '\n')); err != nil {
		return nil, fmt.Errorf("write pi-rpc prompt: %w", err)
	}

	var (
		text, thinking                   strings.Builder
		traces                           []ToolTrace
		traceIdxByID                     = map[string]int{}
		toolArgsByID                     = map[string]json.RawMessage{}
		inputTokens, cachedTokens, outTk int
		rpcErr                           error
	)
	upsertTrace := func(id, name string, rawArgs json.RawMessage, out string, isErr bool) {
		if id != "" {
			if idx, ok := traceIdxByID[id]; ok {
				if name != "" {
					traces[idx].Name = name
				}
				if len(rawArgs) > 0 {
					traces[idx].Arguments = rawArgs
				}
				if out != "" {
					traces[idx].Output = out
				}
				traces[idx].IsError = isErr
				return
			}
			traceIdxByID[id] = len(traces)
		}
		traces = append(traces, ToolTrace{Name: name, Arguments: rawArgs, Output: out, IsError: isErr})
	}

	scanErr := scanLines(stdout, func(raw string) error {
		if raw == "" {
			return nil
		}
		var ev struct {
			Type, Delta, Text, Thinking, Reasoning, Error string
			ToolCallID                                    string                                  `json:"tool_call_id"`
			ToolCallIDCamel                               string                                  `json:"toolCallId"`
			ToolName                                      string                                  `json:"tool_name"`
			ToolNameCamel                                 string                                  `json:"toolName"`
			Args                                          json.RawMessage                         `json:"args"`
			Result                                        json.RawMessage                         `json:"result"`
			IsError                                       bool                                    `json:"is_error"`
			IsErrorCamel                                  bool                                    `json:"isError"`
			AssistantMessageEvent                         *struct{ Type, Delta, Thinking string } `json:"assistantMessageEvent"`
			Message                                       *struct {
				Role, ToolCallID, ToolName string
				StopReason                 string          `json:"stopReason"`
				ErrorMessage               string          `json:"errorMessage"`
				IsError                    bool            `json:"isError"`
				Content                    json.RawMessage `json:"content"`
				Usage                      *struct {
					Input     int `json:"input"`
					Output    int `json:"output"`
					CacheRead int `json:"cacheRead"`
				} `json:"usage"`
			} `json:"message"`
			Messages []struct {
				Role         string          `json:"role"`
				StopReason   string          `json:"stopReason"`
				ErrorMessage string          `json:"errorMessage"`
				Content      json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		if json.Unmarshal([]byte(raw), &ev) != nil {
			return nil
		}
		tcID, tcName, tcErr := firstNonEmpty(ev.ToolCallID, ev.ToolCallIDCamel), firstNonEmpty(ev.ToolName, ev.ToolNameCamel), ev.IsError || ev.IsErrorCamel
		switch ev.Type {
		case "thinking_delta", "thought_delta", "reasoning_delta":
			if chunk := firstNonEmpty(ev.Delta, ev.Thinking, ev.Reasoning, ev.Text); chunk != "" {
				thinking.WriteString(chunk)
				emitEvent(onEvent, StreamEvent{Type: "thought_delta", Text: chunk})
			}
		case "message_update", "text_delta":
			if ev.AssistantMessageEvent != nil && (ev.AssistantMessageEvent.Type == "thinking_delta" || ev.AssistantMessageEvent.Type == "thought_delta" || ev.AssistantMessageEvent.Type == "reasoning_delta") {
				if tchunk := firstNonEmpty(ev.AssistantMessageEvent.Delta, ev.AssistantMessageEvent.Thinking); tchunk != "" {
					thinking.WriteString(tchunk)
					emitEvent(onEvent, StreamEvent{Type: "thought_delta", Text: tchunk})
				}
				return nil
			}
			chunk := firstNonEmpty(ev.Delta, ev.Text)
			if chunk == "" && ev.AssistantMessageEvent != nil && ev.AssistantMessageEvent.Type == "text_delta" {
				chunk = ev.AssistantMessageEvent.Delta
			}
			if chunk != "" {
				text.WriteString(chunk)
				emitEvent(onEvent, StreamEvent{Type: "text_delta", Text: chunk})
			}
		case "tool_execution_start":
			if tcID != "" && len(ev.Args) > 0 {
				toolArgsByID[tcID] = ev.Args
			}
			emitEvent(onEvent, StreamEvent{Type: "tool_start", ToolCallID: tcID, ToolName: tcName, ToolArgs: string(ev.Args)})
		case "tool_execution_end":
			argsRaw := ev.Args
			if len(argsRaw) == 0 && tcID != "" {
				argsRaw = toolArgsByID[tcID]
			}
			outStr := ""
			if len(ev.Result) > 0 {
				var s string
				if json.Unmarshal(ev.Result, &s) == nil {
					outStr = s
				} else {
					outStr = string(ev.Result)
				}
			}
			upsertTrace(tcID, tcName, argsRaw, outStr, tcErr)
			emitEvent(onEvent, StreamEvent{Type: "tool_result", ToolCallID: tcID, ToolName: tcName, ToolResult: outStr})
		case "message_end":
			if ev.Message != nil && ev.Message.Role == "assistant" && (strings.EqualFold(ev.Message.StopReason, "error") || strings.TrimSpace(ev.Message.ErrorMessage) != "") {
				rpcErr = fmt.Errorf("pi-rpc error: %s", firstNonEmpty(strings.TrimSpace(ev.Message.ErrorMessage), "assistant returned error"))
				return errStopScan
			}
			if ev.Message != nil && ev.Message.Role == "toolResult" {
				var outParts []string
				for _, c := range parsePiBlocks(ev.Message.Content) {
					if c.Text != "" {
						outParts = append(outParts, c.Text)
					}
				}
				outStr := strings.Join(outParts, "\n")
				upsertTrace(ev.Message.ToolCallID, ev.Message.ToolName, toolArgsByID[ev.Message.ToolCallID], outStr, ev.Message.IsError)
				emitEvent(onEvent, StreamEvent{Type: "tool_result", ToolCallID: ev.Message.ToolCallID, ToolName: ev.Message.ToolName, ToolResult: outStr})
			}
		case "turn_end":
			if ev.Message != nil && ev.Message.Role == "assistant" {
				if strings.EqualFold(ev.Message.StopReason, "error") || strings.TrimSpace(ev.Message.ErrorMessage) != "" {
					rpcErr = fmt.Errorf("pi-rpc error: %s", firstNonEmpty(strings.TrimSpace(ev.Message.ErrorMessage), "assistant returned error"))
					return errStopScan
				}
				if ev.Message.Usage != nil {
					inputTokens += ev.Message.Usage.Input
					cachedTokens += ev.Message.Usage.CacheRead
					outTk += ev.Message.Usage.Output
				}
				for _, c := range parsePiBlocks(ev.Message.Content) {
					if thinking.Len() == 0 && (c.Type == "thinking" || c.Type == "reasoning") {
						if tc := firstNonEmpty(c.Thinking, c.Text); tc != "" {
							thinking.WriteString(tc)
							emitEvent(onEvent, StreamEvent{Type: "thought_delta", Text: tc})
						}
					}
					if c.Type == "toolCall" && c.ID != "" && len(c.Arguments) > 0 {
						toolArgsByID[c.ID] = c.Arguments
						for i := range traces {
							if traces[i].Name == c.Name && len(traces[i].Arguments) == 0 {
								traces[i].Arguments = c.Arguments
							}
						}
					}
				}
			}
		case "error":
			rpcErr = fmt.Errorf("pi-rpc error: %s", ev.Error)
			return errStopScan
		case "agent_end", "agent_settled":
			if text.Len() == 0 || thinking.Len() == 0 {
				for i := len(ev.Messages) - 1; i >= 0; i-- {
					if ev.Messages[i].Role != "assistant" {
						continue
					}
					if strings.EqualFold(ev.Messages[i].StopReason, "error") || strings.TrimSpace(ev.Messages[i].ErrorMessage) != "" {
						rpcErr = fmt.Errorf("pi-rpc error: %s", firstNonEmpty(strings.TrimSpace(ev.Messages[i].ErrorMessage), "assistant returned error"))
						return errStopScan
					}
					needText, needThink := text.Len() == 0, thinking.Len() == 0
					for _, c := range parsePiBlocks(ev.Messages[i].Content) {
						if needText && c.Type == "text" {
							text.WriteString(c.Text)
						}
						if needThink && (c.Type == "thinking" || c.Type == "reasoning") {
							thinking.WriteString(firstNonEmpty(c.Thinking, c.Text))
						}
					}
					if text.Len() > 0 {
						break
					}
				}
			}
			return errStopScan
		}
		return nil
	})
	if rpcErr != nil {
		return nil, rpcErr
	}
	if scanErr != nil && !errors.Is(scanErr, errStopScan) {
		return nil, fmt.Errorf("read pi-rpc stdout: %w", scanErr)
	}
	if text.Len() == 0 && thinking.Len() == 0 && len(traces) == 0 {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("pi-rpc exited with no output: %s", msg)
		}
		return nil, fmt.Errorf("pi-rpc returned an empty response")
	}
	return &TurnResult{
		Engine: p.Name(), Model: req.Model, Text: text.String(), Thinking: thinking.String(),
		ToolTraces: traces, InputTokens: inputTokens, CachedTokens: cachedTokens, OutputTokens: outTk, Steps: 1 + len(traces),
	}, nil
}

func buildPiRPCPromptPayload(promptText string, images []ImageAttachment) map[string]any {
	rpcReq := map[string]any{"type": "prompt", "message": promptText}
	if imgs := validImages(images); len(imgs) > 0 {
		imgList := make([]map[string]any, len(imgs))
		for i, img := range imgs {
			imgList[i] = map[string]any{"type": "image", "data": img.DataBase64, "mimeType": img.MimeType}
		}
		rpcReq["images"] = imgList
	}
	return rpcReq
}
