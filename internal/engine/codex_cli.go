package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// CodexCLIAdapter drives the official OpenAI Codex CLI (`codex exec --json`) in read-only sandbox mode
// with pantheon-codemode configured as an approved StreamableHTTP MCP server in a temporary CODEX_HOME.
type CodexCLIAdapter struct {
	Binary   string
	BaseHome string
	Args     []string
}

// NewCodexCLIAdapter creates an adapter launching the official codex CLI in non-interactive JSONL mode.
func NewCodexCLIAdapter(binary, baseHome string, extraArgs ...string) *CodexCLIAdapter {
	if binary == "" {
		binary = "codex"
	}
	if baseHome == "" {
		baseHome = os.Getenv("HOME")
	}
	return &CodexCLIAdapter{
		Binary:   binary,
		BaseHome: baseHome,
		Args:     extraArgs,
	}
}

func (c *CodexCLIAdapter) Name() string { return "codex-cli" }

func (c *CodexCLIAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	promptText := BuildCLIPrompt(req)

	// Create temp CODEX_HOME under BaseHome (outside /tmp) so Codex helper binaries and symlinks work cleanly.
	parentDir := c.BaseHome
	if parentDir == "" {
		parentDir = os.TempDir()
	}
	codexHome, err := os.MkdirTemp(parentDir, ".codex-run-*")
	if err != nil {
		codexHome, err = os.MkdirTemp("", "pantheon-codex-*")
		if err != nil {
			return nil, fmt.Errorf("create temp codex home: %w", err)
		}
	}
	defer os.RemoveAll(codexHome)

	if c.BaseHome != "" {
		authSrc := filepath.Join(c.BaseHome, ".codex", "auth.json")
		if _, err := os.Stat(authSrc); err == nil {
			_ = os.Symlink(authSrc, filepath.Join(codexHome, "auth.json"))
		}
	}

	if req.MCPServerURL != "" {
		var toml strings.Builder
		toml.WriteString("[mcp_servers.pantheon-codemode]\n")
		toml.WriteString(fmt.Sprintf("url = %q\n", req.MCPServerURL))
		if req.MCPToken != "" {
			toml.WriteString("bearer_token_env_var = \"PANTHEON_MCP_TOKEN\"\n")
		}
		toml.WriteString("\n[mcp_servers.pantheon-codemode.tools.discover_apis]\napproval_mode = \"approve\"\n")
		toml.WriteString("\n[mcp_servers.pantheon-codemode.tools.execute_code]\napproval_mode = \"approve\"\n")
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(toml.String()), 0o600); err != nil {
			return nil, fmt.Errorf("write codex config.toml: %w", err)
		}
	}

	args := []string{
		"exec",
		"--json",
		"--skip-git-repo-check",
		"--sandbox", "read-only",
		"--config", `approval_policy="never"`,
	}
	if strings.TrimSpace(req.Model) != "" {
		_, _, bareModel := ResolveSubModel(req.Model)
		if bareModel != "" {
			args = append(args, "--model", bareModel)
		}
	}
	if eff := strings.ToLower(strings.TrimSpace(req.Effort)); eff == "low" || eff == "medium" || eff == "high" || eff == "max" {
		if eff == "max" {
			eff = "high"
		}
		args = append(args, "--config", fmt.Sprintf("model_reasoning_effort=%q", eff))
	}
	if len(req.Images) > 0 {
		imgDir, imgPaths, imgErr := writeCodexTempImages(req.Images)
		if imgErr != nil {
			return nil, fmt.Errorf("prepare codex image attachments: %w", imgErr)
		}
		if imgDir != "" {
			defer os.RemoveAll(imgDir)
		}
		for _, p := range imgPaths {
			args = append(args, "-i", p)
		}
	}
	args = append(args, c.Args...)
	args = append(args, promptText)

	cmd := exec.CommandContext(ctx, c.Binary, args...)
	configureSubprocessGroup(cmd)
	cmd.Cancel = func() error {
		killSubprocessGroup(cmd)
		return nil
	}
	env := append(os.Environ(), "CODEX_HOME="+codexHome)
	if req.MCPToken != "" {
		env = append(env, "PANTHEON_MCP_TOKEN="+req.MCPToken)
	}
	cmd.Env = env
	if req.WorkDir != "" {
		cmd.Dir = req.WorkDir
	}
	cmd.Stdin = strings.NewReader("")

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("codex-cli stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start codex-cli %q: %w", c.Binary, err)
	}

	var (
		finalText    string
		lastMsgText  string
		thinking     strings.Builder
		traces       []ToolTrace
		inputTokens  int
		cachedTokens int
		outputTokens int
	)

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" || !strings.HasPrefix(raw, "{") {
			continue
		}
		var ev struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
			Item  *struct {
				ID        string          `json:"id"`
				Type      string          `json:"type"`
				Text      string          `json:"text"`
				Thinking  string          `json:"thinking"`
				Summary   []struct {
					Text string `json:"text"`
				} `json:"summary"`
				Phase     string          `json:"phase"`
				Server    string          `json:"server"`
				Tool      string          `json:"tool"`
				Arguments json.RawMessage `json:"arguments"`
				Status    string          `json:"status"`
				Error     *struct {
					Message string `json:"message"`
				} `json:"error"`
				Result *struct {
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			} `json:"item"`
			Usage *struct {
				InputTokens       int `json:"input_tokens"`
				CachedInputTokens int `json:"cached_input_tokens"`
				OutputTokens      int `json:"output_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "reasoning_delta", "thinking_delta", "thought_delta":
			if ev.Delta != "" {
				thinking.WriteString(ev.Delta)
				if onEvent != nil {
					onEvent(StreamEvent{Type: "thought_delta", Text: ev.Delta})
				}
			}
		case "item.started":
			if ev.Item != nil && ev.Item.Type == "mcp_tool_call" && onEvent != nil {
				onEvent(StreamEvent{
					Type:       "tool_start",
					ToolCallID: ev.Item.ID,
					ToolName:   ev.Item.Tool,
					ToolArgs:   string(ev.Item.Arguments),
				})
			}
		case "item.completed":
			if ev.Item == nil {
				continue
			}
			switch ev.Item.Type {
			case "reasoning", "thinking":
				chunk := ev.Item.Text
				if chunk == "" {
					chunk = ev.Item.Thinking
				}
				if chunk == "" && len(ev.Item.Summary) > 0 {
					var sp []string
					for _, s := range ev.Item.Summary {
						if strings.TrimSpace(s.Text) != "" {
							sp = append(sp, s.Text)
						}
					}
					chunk = strings.Join(sp, "\n")
				}
				if chunk != "" {
					if thinking.Len() > 0 {
						thinking.WriteString("\n")
					}
					thinking.WriteString(chunk)
					if onEvent != nil {
						onEvent(StreamEvent{Type: "thought_delta", Text: chunk})
					}
				}
			case "agent_message":
				if ev.Item.Text != "" {
					lastMsgText = ev.Item.Text
					if ev.Item.Phase == "final_answer" {
						finalText = ev.Item.Text
					}
				}
			case "mcp_tool_call":
				var outParts []string
				if ev.Item.Result != nil {
					for _, c := range ev.Item.Result.Content {
						if c.Text != "" {
							outParts = append(outParts, c.Text)
						}
					}
				}
				isErr := ev.Item.Error != nil || ev.Item.Status == "failed"
				outStr := strings.Join(outParts, "\n")
				if ev.Item.Error != nil && ev.Item.Error.Message != "" {
					outStr = ev.Item.Error.Message
				}
				toolName := ev.Item.Tool
				if ev.Item.Server != "" {
					toolName = "mcp__" + strings.ReplaceAll(ev.Item.Server, "-", "_") + "__" + ev.Item.Tool
				}
				traces = append(traces, ToolTrace{
					Name:      toolName,
					Arguments: ev.Item.Arguments,
					Output:    outStr,
					IsError:   isErr,
				})
				if onEvent != nil {
					onEvent(StreamEvent{
						Type:       "tool_result",
						ToolCallID: ev.Item.ID,
						ToolName:   toolName,
						ToolResult: outStr,
					})
				}
			}
		case "turn.completed":
			if ev.Usage != nil {
				inputTokens += ev.Usage.InputTokens
				cachedTokens += ev.Usage.CachedInputTokens
				outputTokens += ev.Usage.OutputTokens
			}
		}
	}
	scanErr := scanner.Err()
	waitErr := cmd.Wait()
	if scanErr != nil {
		return nil, fmt.Errorf("read codex-cli stdout: %w", scanErr)
	}
	if finalText == "" {
		finalText = lastMsgText
	}
	if waitErr != nil && finalText == "" {
		return nil, fmt.Errorf("codex-cli failed (%w): %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	if onEvent != nil && finalText != "" {
		onEvent(StreamEvent{Type: "text_delta", Text: finalText})
	}
	return &TurnResult{
		Engine:       c.Name(),
		Model:        req.Model,
		Text:         finalText,
		Thinking:     thinking.String(),
		ToolTraces:   traces,
		InputTokens:  inputTokens,
		CachedTokens: cachedTokens,
		OutputTokens: outputTokens,
		Steps:        1 + len(traces),
	}, nil
}

func imageExtensionForMIME(mime string) string {
	switch strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0])) {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".bin"
	}
}

func writeCodexTempImages(images []ImageAttachment) (string, []string, error) {
	if len(images) == 0 {
		return "", nil, nil
	}
	tmpDir, err := os.MkdirTemp("", "pantheon-codex-img-*")
	if err != nil {
		return "", nil, err
	}
	var paths []string
	for i, img := range images {
		if strings.TrimSpace(img.DataBase64) == "" {
			continue
		}
		raw, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(img.DataBase64))
		if derr != nil || len(raw) == 0 {
			continue
		}
		ext := imageExtensionForMIME(img.MimeType)
		p := filepath.Join(tmpDir, fmt.Sprintf("img-%02d%s", i+1, ext))
		if werr := os.WriteFile(p, raw, 0o600); werr != nil {
			_ = os.RemoveAll(tmpDir)
			return "", nil, werr
		}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		_ = os.RemoveAll(tmpDir)
		return "", nil, nil
	}
	return tmpDir, paths, nil
}
