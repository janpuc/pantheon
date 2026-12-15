package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// ClaudeCLIAdapter drives the official Claude Code CLI (`claude -p`) with strict MCP config
// pointing exclusively to Pantheon's internal pantheon-codemode MCP server.
type ClaudeCLIAdapter struct {
	Binary string
	Args   []string
}

func NewClaudeCLIAdapter(binary string, extraArgs ...string) *ClaudeCLIAdapter {
	return &ClaudeCLIAdapter{Binary: firstNonEmpty(binary, "claude"), Args: extraArgs}
}

func (c *ClaudeCLIAdapter) Name() string { return "claude-cli" }

func buildClaudeStreamJSONInput(promptText string, images []ImageAttachment) ([]byte, error) {
	content := make([]map[string]any, 0, 1+len(images))
	if promptText != "" {
		content = append(content, map[string]any{"type": "text", "text": promptText})
	}
	for _, img := range validImages(images) {
		content = append(content, map[string]any{
			"type":   "image",
			"source": map[string]any{"type": "base64", "media_type": img.MimeType, "data": img.DataBase64},
		})
	}
	return json.Marshal(map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": content},
	})
}

func (c *ClaudeCLIAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	promptText := BuildCLIPrompt(req)
	tmpDir, err := os.MkdirTemp("", "pantheon-claude-*")
	if err != nil {
		return nil, fmt.Errorf("create temp claude dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	useStreamJSON := len(req.Images) > 0
	var stdinPayload []byte
	var args []string
	if useStreamJSON {
		if stdinPayload, err = buildClaudeStreamJSONInput(promptText, req.Images); err != nil {
			return nil, fmt.Errorf("marshal claude stream-json input: %w", err)
		}
		args = []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--no-session-persistence"}
	} else {
		args = []string{"-p", promptText, "--output-format", "json", "--no-session-persistence"}
	}

	if req.MCPServerURL != "" {
		mcpPath, err := writeMCPJSON(tmpDir, map[string]any{"type": "http", "url": req.MCPServerURL}, req.MCPToken)
		if err != nil {
			return nil, fmt.Errorf("write claude mcp.json: %w", err)
		}
		args = append(args,
			"--strict-mcp-config", "--mcp-config", mcpPath, "--tools", "",
			"--allowedTools", "mcp__pantheon-codemode__discover_apis,mcp__pantheon-codemode__execute_code",
			"--permission-mode", "bypassPermissions",
		)
	}
	if strings.TrimSpace(req.Model) != "" {
		if _, _, bare := ResolveSubModel(req.Model); bare != "" {
			args = append(args, "--model", bare)
		}
	}
	if eff := normalizeEffort(req.Effort); eff != "" {
		args = append(args, "--effort", eff)
	}
	args = append(args, c.Args...)

	cmd := newSubprocessCmd(ctx, c.Binary, args, req.WorkDir)
	if useStreamJSON {
		cmd.Stdin = bytes.NewReader(append(stdinPayload, '\n'))
	} else {
		cmd.Stdin = strings.NewReader("")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("claude-cli failed (%w): stdout=%s stderr=%s", err, strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()))
	}
	raw := strings.TrimSpace(stdout.String())
	if raw == "" {
		return nil, fmt.Errorf("claude-cli returned empty output: stderr=%s", strings.TrimSpace(stderr.String()))
	}

	var resp struct {
		Type, Subtype, Result, Thinking, Reasoning string
		IsError                                    bool `json:"is_error"`
		NumTurns                                   int  `json:"num_turns"`
		Usage                                      struct {
			InputTokens              int `json:"input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			OutputTokens             int `json:"output_tokens"`
		} `json:"usage"`
		ModelUsage map[string]struct {
			InputTokens              int `json:"inputTokens"`
			OutputTokens             int `json:"outputTokens"`
			CacheReadInputTokens     int `json:"cacheReadInputTokens"`
			CacheCreationInputTokens int `json:"cacheCreationInputTokens"`
		} `json:"modelUsage"`
	}
	var streamedThinking, fallbackText strings.Builder
	if useStreamJSON {
		foundResult := false
		_ = scanLines(strings.NewReader(raw), func(line string) error {
			if !strings.HasPrefix(line, "{") {
				return nil
			}
			var head struct {
				Type    string `json:"type"`
				Message *struct {
					Content []struct{ Type, Text, Thinking string } `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal([]byte(line), &head) != nil {
				return nil
			}
			switch head.Type {
			case "assistant":
				if head.Message != nil {
					for _, blk := range head.Message.Content {
						if blk.Type == "thinking" {
							streamedThinking.WriteString(blk.Thinking)
						} else if blk.Type == "text" {
							fallbackText.WriteString(blk.Text)
						}
					}
				}
			case "result":
				if json.Unmarshal([]byte(line), &resp) == nil {
					foundResult = true
				}
			}
			return nil
		})
		if !foundResult {
			if err := json.Unmarshal([]byte(raw), &resp); err != nil {
				return nil, fmt.Errorf("parse claude-cli stream-json output: %w (raw=%s)", err, raw)
			}
		}
		if resp.Result == "" {
			resp.Result = fallbackText.String()
		}
	} else if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		return nil, fmt.Errorf("parse claude-cli JSON output: %w (raw=%s)", err, raw)
	}
	if resp.IsError {
		return nil, fmt.Errorf("claude-cli error (%s): %s", resp.Subtype, resp.Result)
	}

	inTok := resp.Usage.InputTokens + resp.Usage.CacheReadInputTokens + resp.Usage.CacheCreationInputTokens
	cachedTok, outTok := resp.Usage.CacheReadInputTokens, resp.Usage.OutputTokens
	if inTok == 0 && outTok == 0 {
		for _, mu := range resp.ModelUsage {
			inTok += mu.InputTokens + mu.CacheReadInputTokens + mu.CacheCreationInputTokens
			cachedTok += mu.CacheReadInputTokens
			outTok += mu.OutputTokens
		}
	}
	thought := firstNonEmpty(strings.TrimSpace(resp.Thinking), strings.TrimSpace(resp.Reasoning), strings.TrimSpace(streamedThinking.String()))
	if thought != "" {
		emitEvent(onEvent, StreamEvent{Type: "thought_delta", Text: thought})
	}
	if resp.Result != "" {
		emitEvent(onEvent, StreamEvent{Type: "text_delta", Text: resp.Result})
	}
	return &TurnResult{
		Engine: c.Name(), Model: req.Model, Text: resp.Result, Thinking: thought,
		InputTokens: inTok, CachedTokens: cachedTok, OutputTokens: outTok, Steps: max(resp.NumTurns, 1),
	}, nil
}
