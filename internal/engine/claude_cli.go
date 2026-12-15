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

// ClaudeCLIAdapter drives the official Claude Code CLI (`claude -p`) with strict MCP config
// pointing exclusively to Pantheon's internal pantheon-codemode MCP server.
type ClaudeCLIAdapter struct {
	Binary string
	Args   []string
}

// NewClaudeCLIAdapter creates an adapter launching the official claude CLI in non-interactive JSON mode.
func NewClaudeCLIAdapter(binary string, extraArgs ...string) *ClaudeCLIAdapter {
	if binary == "" {
		binary = "claude"
	}
	return &ClaudeCLIAdapter{
		Binary: binary,
		Args:   extraArgs,
	}
}

func (c *ClaudeCLIAdapter) Name() string { return "claude-cli" }

func buildClaudeStreamJSONInput(promptText string, images []ImageAttachment) ([]byte, error) {
	content := make([]map[string]any, 0, 1+len(images))
	if promptText != "" {
		content = append(content, map[string]any{
			"type": "text",
			"text": promptText,
		})
	}
	for _, img := range images {
		if strings.TrimSpace(img.DataBase64) == "" || strings.TrimSpace(img.MimeType) == "" {
			continue
		}
		content = append(content, map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": img.MimeType,
				"data":       img.DataBase64,
			},
		})
	}
	msg := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": content,
		},
	}
	return json.Marshal(msg)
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
		stdinPayload, err = buildClaudeStreamJSONInput(promptText, req.Images)
		if err != nil {
			return nil, fmt.Errorf("marshal claude stream-json input: %w", err)
		}
		args = []string{
			"-p",
			"--input-format", "stream-json",
			"--output-format", "stream-json",
			"--verbose",
			"--no-session-persistence",
		}
	} else {
		// Put the prompt directly after -p BEFORE --tools "" so --tools does not swallow the prompt.
		args = []string{
			"-p", promptText,
			"--output-format", "json",
			"--no-session-persistence",
		}
	}

	if req.MCPServerURL != "" {
		serverCfg := map[string]any{
			"type": "http",
			"url":  req.MCPServerURL,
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
			return nil, fmt.Errorf("marshal claude mcp.json: %w", err)
		}
		mcpPath := filepath.Join(tmpDir, "mcp.json")
		if err := os.WriteFile(mcpPath, b, 0o600); err != nil {
			return nil, fmt.Errorf("write claude mcp.json: %w", err)
		}
		args = append(args,
			"--strict-mcp-config",
			"--mcp-config", mcpPath,
			"--tools", "",
			"--allowedTools", "mcp__pantheon-codemode__discover_apis,mcp__pantheon-codemode__execute_code",
			"--permission-mode", "bypassPermissions",
		)
	}

	if strings.TrimSpace(req.Model) != "" {
		_, _, bareModel := ResolveSubModel(req.Model)
		if bareModel != "" {
			args = append(args, "--model", bareModel)
		}
	}
	if eff := strings.ToLower(strings.TrimSpace(req.Effort)); eff == "low" || eff == "medium" || eff == "high" || eff == "max" {
		args = append(args, "--effort", eff)
	}
	args = append(args, c.Args...)

	cmd := exec.CommandContext(ctx, c.Binary, args...)
	configureSubprocessGroup(cmd)
	cmd.Cancel = func() error {
		killSubprocessGroup(cmd)
		return nil
	}
	if req.WorkDir != "" {
		cmd.Dir = req.WorkDir
	}
	if useStreamJSON {
		cmd.Stdin = bytes.NewReader(append(stdinPayload, '\n'))
	} else {
		cmd.Stdin = strings.NewReader("")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("claude-cli failed (%w): stdout=%s stderr=%s", err, strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String()))
	}

	raw := strings.TrimSpace(stdout.String())
	if raw == "" {
		return nil, fmt.Errorf("claude-cli returned empty output: stderr=%s", strings.TrimSpace(stderr.String()))
	}

	type claudeResult struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		IsError   bool   `json:"is_error"`
		NumTurns  int    `json:"num_turns"`
		Result    string `json:"result"`
		Thinking  string `json:"thinking"`
		Reasoning string `json:"reasoning"`
		Usage     struct {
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

	var resp claudeResult
	var streamedThinking strings.Builder
	var fallbackAssistantText strings.Builder
	if useStreamJSON {
		foundResult := false
		scanner := bufio.NewScanner(strings.NewReader(raw))
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || !strings.HasPrefix(line, "{") {
				continue
			}
			var head struct {
				Type    string `json:"type"`
				Message *struct {
					Content []struct {
						Type     string `json:"type"`
						Text     string `json:"text"`
						Thinking string `json:"thinking"`
					} `json:"content"`
				} `json:"message"`
			}
			if err := json.Unmarshal([]byte(line), &head); err != nil {
				continue
			}
			switch head.Type {
			case "assistant":
				if head.Message != nil {
					for _, blk := range head.Message.Content {
						if blk.Type == "thinking" && blk.Thinking != "" {
							streamedThinking.WriteString(blk.Thinking)
						} else if blk.Type == "text" && blk.Text != "" {
							fallbackAssistantText.WriteString(blk.Text)
						}
					}
				}
			case "result":
				if err := json.Unmarshal([]byte(line), &resp); err == nil {
					foundResult = true
				}
			}
		}
		if !foundResult {
			if err := json.Unmarshal([]byte(raw), &resp); err != nil {
				return nil, fmt.Errorf("parse claude-cli stream-json output: %w (raw=%s)", err, raw)
			}
		}
		if resp.Result == "" && fallbackAssistantText.Len() > 0 {
			resp.Result = fallbackAssistantText.String()
		}
	} else {
		if err := json.Unmarshal([]byte(raw), &resp); err != nil {
			return nil, fmt.Errorf("parse claude-cli JSON output: %w (raw=%s)", err, raw)
		}
	}
	if resp.IsError {
		return nil, fmt.Errorf("claude-cli error (%s): %s", resp.Subtype, resp.Result)
	}

	inTok := resp.Usage.InputTokens + resp.Usage.CacheReadInputTokens + resp.Usage.CacheCreationInputTokens
	cachedTok := resp.Usage.CacheReadInputTokens
	outTok := resp.Usage.OutputTokens
	if inTok == 0 && outTok == 0 {
		for _, mu := range resp.ModelUsage {
			inTok += mu.InputTokens + mu.CacheReadInputTokens + mu.CacheCreationInputTokens
			cachedTok += mu.CacheReadInputTokens
			outTok += mu.OutputTokens
		}
	}

	thought := strings.TrimSpace(resp.Thinking)
	if thought == "" {
		thought = strings.TrimSpace(resp.Reasoning)
	}
	if thought == "" {
		thought = strings.TrimSpace(streamedThinking.String())
	}
	steps := resp.NumTurns
	if steps <= 0 {
		steps = 1
	}
	if onEvent != nil && thought != "" {
		onEvent(StreamEvent{Type: "thought_delta", Text: thought})
	}
	if onEvent != nil && resp.Result != "" {
		onEvent(StreamEvent{Type: "text_delta", Text: resp.Result})
	}
	return &TurnResult{
		Engine:       c.Name(),
		Model:        req.Model,
		Text:         resp.Result,
		Thinking:     thought,
		InputTokens:  inTok,
		CachedTokens: cachedTok,
		OutputTokens: outTok,
		Steps:        steps,
	}, nil
}
