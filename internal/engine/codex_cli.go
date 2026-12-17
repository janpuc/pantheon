package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/janpuc/pantheon/internal/agenttools"
)

// CodexCLIAdapter drives the official OpenAI Codex CLI (`codex exec --json`) in read-only sandbox mode
// with pantheon-codemode configured as an approved StreamableHTTP MCP server in a temporary CODEX_HOME.
type CodexCLIAdapter struct {
	Binary   string
	BaseHome string
	Args     []string
}

func NewCodexCLIAdapter(binary, baseHome string, extraArgs ...string) *CodexCLIAdapter {
	return &CodexCLIAdapter{
		Binary:   firstNonEmpty(binary, "codex"),
		BaseHome: firstNonEmpty(baseHome, os.Getenv("HOME")),
		Args:     extraArgs,
	}
}

func (c *CodexCLIAdapter) Name() string { return "codex-cli" }

// codexMCPConfig approves the Code Mode tools and every Forge tool on the Pantheon MCP server.
// Builtin shell and file tools stay behind the read-only sandbox.
func codexMCPConfig(req TurnRequest) string {
	var toml strings.Builder
	fmt.Fprintf(&toml, "[mcp_servers.pantheon-codemode]\nurl = %q\n", req.MCPServerURL)
	if req.MCPToken != "" {
		toml.WriteString("bearer_token_env_var = \"PANTHEON_MCP_TOKEN\"\n")
	}
	for _, tool := range append([]string{"discover_apis", "execute_code"}, agenttools.ToolNames()...) {
		fmt.Fprintf(&toml, "\n[mcp_servers.pantheon-codemode.tools.%s]\napproval_mode = \"approve\"\n", tool)
	}
	return toml.String()
}

func (c *CodexCLIAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	promptText := BuildCLIPrompt(req)
	parentDir := firstNonEmpty(c.BaseHome, os.TempDir())
	codexHome, err := os.MkdirTemp(parentDir, ".codex-run-*")
	if err != nil {
		if codexHome, err = os.MkdirTemp("", "pantheon-codex-*"); err != nil {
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
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(codexMCPConfig(req)), 0o600); err != nil {
			return nil, fmt.Errorf("write codex config.toml: %w", err)
		}
	}

	args := []string{"exec", "--json", "--skip-git-repo-check", "--sandbox", "read-only", "--config", `approval_policy="never"`}
	if strings.TrimSpace(req.Model) != "" {
		if _, _, bare := ResolveSubModel(req.Model); bare != "" {
			args = append(args, "--model", bare)
		}
	}
	if eff := normalizeEffort(req.Effort); eff != "" {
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
	args = append(append(args, c.Args...), promptText)

	extraEnv := []string{"CODEX_HOME=" + codexHome}
	if req.MCPToken != "" {
		extraEnv = append(extraEnv, "PANTHEON_MCP_TOKEN="+req.MCPToken)
	}
	cmd := newSubprocessCmd(ctx, c.Binary, args, req.WorkDir, extraEnv...)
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

	var finalText, lastMsgText string
	var thinking strings.Builder
	var traces []ToolTrace
	var inputTokens, cachedTokens, outputTokens int

	scanErr := scanLines(stdout, func(raw string) error {
		if !strings.HasPrefix(raw, "{") {
			return nil
		}
		var ev struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
			Item  *struct {
				ID, Type, Text, Thinking, Phase, Server, Tool, Status string
				Summary                                               []struct{ Text string } `json:"summary"`
				Arguments                                             json.RawMessage         `json:"arguments"`
				Error                                                 *struct{ Message string }
				Result                                                *struct {
					Content []struct{ Type, Text string } `json:"content"`
				}
			} `json:"item"`
			Usage *struct {
				InputTokens       int `json:"input_tokens"`
				CachedInputTokens int `json:"cached_input_tokens"`
				OutputTokens      int `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(raw), &ev) != nil {
			return nil
		}
		switch ev.Type {
		case "reasoning_delta", "thinking_delta", "thought_delta":
			if ev.Delta != "" {
				thinking.WriteString(ev.Delta)
				emitEvent(onEvent, StreamEvent{Type: "thought_delta", Text: ev.Delta})
			}
		case "item.started":
			if ev.Item != nil && ev.Item.Type == "mcp_tool_call" {
				emitEvent(onEvent, StreamEvent{Type: "tool_start", ToolCallID: ev.Item.ID, ToolName: ev.Item.Tool, ToolArgs: string(ev.Item.Arguments)})
			}
		case "item.completed":
			if ev.Item == nil {
				return nil
			}
			switch ev.Item.Type {
			case "reasoning", "thinking":
				chunk := firstNonEmpty(ev.Item.Text, ev.Item.Thinking)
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
						thinking.WriteByte('\n')
					}
					thinking.WriteString(chunk)
					emitEvent(onEvent, StreamEvent{Type: "thought_delta", Text: chunk})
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
					for _, rc := range ev.Item.Result.Content {
						if rc.Text != "" {
							outParts = append(outParts, rc.Text)
						}
					}
				}
				outStr := strings.Join(outParts, "\n")
				if ev.Item.Error != nil && ev.Item.Error.Message != "" {
					outStr = ev.Item.Error.Message
				}
				toolName := ev.Item.Tool
				if ev.Item.Server != "" {
					toolName = "mcp__" + strings.ReplaceAll(ev.Item.Server, "-", "_") + "__" + ev.Item.Tool
				}
				traces = append(traces, ToolTrace{Name: toolName, Arguments: ev.Item.Arguments, Output: outStr, IsError: ev.Item.Error != nil || ev.Item.Status == "failed"})
				emitEvent(onEvent, StreamEvent{Type: "tool_result", ToolCallID: ev.Item.ID, ToolName: toolName, ToolResult: outStr})
			}
		case "turn.completed":
			if ev.Usage != nil {
				inputTokens += ev.Usage.InputTokens
				cachedTokens += ev.Usage.CachedInputTokens
				outputTokens += ev.Usage.OutputTokens
			}
		}
		return nil
	})
	waitErr := cmd.Wait()
	if scanErr != nil {
		return nil, fmt.Errorf("read codex-cli stdout: %w", scanErr)
	}
	finalText = firstNonEmpty(finalText, lastMsgText)
	if waitErr != nil && finalText == "" {
		return nil, fmt.Errorf("codex-cli failed (%w): %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	if finalText != "" {
		emitEvent(onEvent, StreamEvent{Type: "text_delta", Text: finalText})
	}
	return &TurnResult{
		Engine: c.Name(), Model: req.Model, Text: finalText, Thinking: thinking.String(),
		ToolTraces: traces, InputTokens: inputTokens, CachedTokens: cachedTokens, OutputTokens: outputTokens, Steps: 1 + len(traces),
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
		p := filepath.Join(tmpDir, fmt.Sprintf("img-%02d%s", i+1, imageExtensionForMIME(img.MimeType)))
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
