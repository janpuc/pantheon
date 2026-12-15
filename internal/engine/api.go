package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/codemode"
)

// ProviderEndpoint configures one direct upstream OpenAI-compatible provider (for example openai, openrouter, anthropic, ollama).
type ProviderEndpoint struct {
	BaseURL     string
	APIKey      string
	APIKeyEnv   string
	StripPrefix *bool
}

// APIAdapter speaks OpenAI-compatible HTTP (via gateway.llmUrl and/or direct providers:) with native 2-tool Code Mode loop.
type APIAdapter struct {
	BaseURL       string
	APIKey        string
	Providers     map[string]ProviderEndpoint
	CodeMode      *codemode.Engine
	HTTPClient    *http.Client
	RetryBackoffs []time.Duration // optional override for tests (defaults to 1s, 2.5s -> 3 total attempts)
}

func (a *APIAdapter) retryBackoffs() []time.Duration {
	if a.RetryBackoffs != nil {
		return a.RetryBackoffs
	}
	return defaultAPIBackoffs
}

// NewAPIAdapter creates an OpenAI-compatible engine adapter.
func NewAPIAdapter(baseURL, apiKey string, cm *codemode.Engine) *APIAdapter {
	return &APIAdapter{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		APIKey:     apiKey,
		CodeMode:   cm,
		HTTPClient: &http.Client{Timeout: 240 * time.Second},
	}
}

func defaultStripProviderPrefix(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "openrouter", "gateway", "litellm", "agentgateway":
		return false
	default:
		return true
	}
}

// ResolveEndpoint returns the target base URL, bearer key, and wire model ID for model.
// Direct providers matching "<provider>/<model>" take precedence over gateway.llmUrl.
func (a *APIAdapter) ResolveEndpoint(model string) (baseURL, apiKey, wireModel string) {
	m := strings.TrimSpace(model)
	if len(a.Providers) > 0 {
		if prefix, rest, ok := strings.Cut(m, "/"); ok {
			key := strings.ToLower(strings.TrimSpace(prefix))
			if prov, found := a.Providers[key]; found && strings.TrimSpace(prov.BaseURL) != "" {
				base := strings.TrimRight(strings.TrimSpace(prov.BaseURL), "/")
				tok := strings.TrimSpace(prov.APIKey)
				if tok == "" && strings.TrimSpace(prov.APIKeyEnv) != "" {
					tok = strings.TrimSpace(os.Getenv(strings.TrimSpace(prov.APIKeyEnv)))
				}
				strip := defaultStripProviderPrefix(key)
				if prov.StripPrefix != nil {
					strip = *prov.StripPrefix
				}
				outModel := m
				if strip && strings.TrimSpace(rest) != "" {
					outModel = strings.TrimSpace(rest)
				}
				return base, tok, outModel
			}
		}
	}
	return strings.TrimRight(strings.TrimSpace(a.BaseURL), "/"), strings.TrimSpace(a.APIKey), m
}

// CanRoute reports whether model can be routed to either a direct provider or gateway.llmUrl.
func (a *APIAdapter) CanRoute(model string) bool {
	if a == nil {
		return false
	}
	base, _, _ := a.ResolveEndpoint(model)
	return base != ""
}

func (a *APIAdapter) Name() string { return "api" }

// Complete performs a single non-tool chat completion call (used by RLM llm.query / llm.map).
// CompletionUsage holds token counts returned by a single gateway completion call.
type CompletionUsage struct {
	InputTokens  int `json:"input_tokens"`
	CachedTokens int `json:"cached_tokens"`
	OutputTokens int `json:"output_tokens"`
}

func (a *APIAdapter) Complete(ctx context.Context, model, systemPrompt, userPrompt string) (string, error) {
	text, _, err := a.CompleteWithUsage(ctx, model, systemPrompt, userPrompt)
	return text, err
}

// CompleteWithUsage performs a single chat completion and returns both text and token usage.
func (a *APIAdapter) CompleteWithUsage(ctx context.Context, model, systemPrompt, userPrompt string) (string, CompletionUsage, error) {
	if !a.CanRoute(model) {
		return "", CompletionUsage{}, fmt.Errorf("LLM gateway or direct provider base URL is not configured for model %s", model)
	}
	msgs := []Message{}
	if strings.TrimSpace(systemPrompt) != "" {
		msgs = append(msgs, Message{Role: "system", Content: systemPrompt})
	}
	msgs = append(msgs, Message{Role: "user", Content: userPrompt})
	resp, err := a.chatCompletion(ctx, model, msgs, false)
	if err != nil {
		return "", CompletionUsage{}, err
	}
	if len(resp.Choices) == 0 {
		return "", CompletionUsage{}, fmt.Errorf("empty completion choices from model %s", model)
	}
	usage := CompletionUsage{
		InputTokens:  resp.Usage.PromptTokens,
		CachedTokens: resp.Usage.PromptTokensDetails.CachedTokens,
		OutputTokens: resp.Usage.CompletionTokens,
	}
	return resp.Choices[0].Message.Content, usage, nil
}

// ErrCompletionsUnsupported indicates the upstream gateway does not expose /v1/completions (404/405/501).
var ErrCompletionsUnsupported = errors.New("completions endpoint unsupported")

// RawCompletionResult holds the text and finish reason from POST /v1/completions.
type RawCompletionResult struct {
	Text         string
	FinishReason string
}

// IsAnthropicModel reports whether model targets Anthropic Claude.
func IsAnthropicModel(model string) bool {
	lm := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lm, "anthropic/") || strings.Contains(lm, "claude")
}

// modelOmitsTemperature reports whether the upstream provider deprecates/rejects temperature
// (Anthropic Claude 5.5 family models reject the legacy temperature field).
func modelOmitsTemperature(model string) bool {
	lm := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lm, "claude") && (strings.Contains(lm, "5-5") || strings.Contains(lm, "5.5"))
}

// CompleteRaw calls POST <BaseURL>/completions for token-continuous inline prompt completion.
// Returns ErrCompletionsUnsupported on HTTP 404, 405, or 501 so callers can fall back cleanly.
func (a *APIAdapter) CompleteRaw(ctx context.Context, model, prompt string, maxTokens int, temperature float64, stop []string) (RawCompletionResult, error) {
	baseURL, apiKey, wireModel := a.ResolveEndpoint(model)
	if baseURL == "" {
		return RawCompletionResult{}, fmt.Errorf("LLM gateway or direct provider base URL is not configured")
	}
	if maxTokens <= 0 {
		maxTokens = 24
	}
	payload := map[string]any{
		"model":      wireModel,
		"prompt":     prompt,
		"max_tokens": maxTokens,
	}
	if !modelOmitsTemperature(model) {
		payload["temperature"] = temperature
	}
	if len(stop) > 0 {
		payload["stop"] = stop
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return RawCompletionResult{}, err
	}
	endpoint := baseURL + "/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return RawCompletionResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := a.HTTPClient.Do(req)
	if err != nil {
		return RawCompletionResult{}, fmt.Errorf("raw completion request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		return RawCompletionResult{}, ErrCompletionsUnsupported
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return RawCompletionResult{}, err
	}
	if resp.StatusCode >= 300 {
		return RawCompletionResult{}, fmt.Errorf("completions gateway status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Choices []struct {
			Text         string `json:"text"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return RawCompletionResult{}, fmt.Errorf("decode completions response: %w", err)
	}
	if len(out.Choices) == 0 {
		return RawCompletionResult{}, nil
	}
	return RawCompletionResult{
		Text:         out.Choices[0].Text,
		FinishReason: out.Choices[0].FinishReason,
	}, nil
}

// CompleteSuggest performs a low-latency, non-thinking completion call for inline ghost-text autocomplete.
func (a *APIAdapter) CompleteSuggest(ctx context.Context, model, systemPrompt, userPrompt string, maxTokens int, temperature float64) (string, error) {
	baseURL, apiKey, wireModel := a.ResolveEndpoint(model)
	if baseURL == "" {
		return "", fmt.Errorf("LLM gateway or direct provider base URL is not configured")
	}
	if maxTokens <= 0 {
		maxTokens = 20
	}
	msgs := []Message{}
	if strings.TrimSpace(systemPrompt) != "" {
		msgs = append(msgs, Message{Role: "system", Content: systemPrompt})
	}
	msgs = append(msgs, Message{Role: "user", Content: userPrompt})

	payload := map[string]any{
		"model":      wireModel,
		"messages":   msgs,
		"max_tokens": maxTokens,
	}
	if !modelOmitsTemperature(model) {
		payload["temperature"] = temperature
	}
	if !IsAnthropicModel(model) {
		payload["chat_template_kwargs"] = map[string]any{
			"enable_thinking": false,
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	endpoint := baseURL + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := a.HTTPClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("suggest request failed: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("suggest gateway status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out chatCompletionResp
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("decode suggest response: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", nil
	}
	return out.Choices[0].Message.Content, nil
}

// RunTurn runs the cache-stable 2-tool agent loop against the OpenAI-compatible gateway or direct provider.
func (a *APIAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	if !a.CanRoute(req.Model) {
		return nil, fmt.Errorf("LLM gateway or direct provider base URL is not configured for model %s", req.Model)
	}
	maxSteps := req.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 8
	}
	msgs := AssembleMessages(req)
	res := &TurnResult{
		Engine: a.Name(),
		Model:  req.Model,
	}

	var thinkingBuf strings.Builder

	for step := 1; step <= maxSteps; step++ {
		res.Steps = step
		var streamedText bool
		var streamedThought bool
		var comp *chatCompletionResp
		var err error
		if onEvent != nil {
			comp, streamedText, streamedThought, err = a.chatCompletionStream(ctx, req.Model, msgs, a.CodeMode != nil, func(delta string) {
				onEvent(StreamEvent{Type: "text_delta", Text: delta})
			}, func(thought string) {
				thinkingBuf.WriteString(thought)
				onEvent(StreamEvent{Type: "thought_delta", Text: thought})
			}, func(phase, msg string) {
				onEvent(StreamEvent{Type: "status", Phase: phase, Message: msg})
			})
		} else {
			comp, err = a.chatCompletion(ctx, req.Model, msgs, a.CodeMode != nil)
		}
		if err != nil {
			return res, err
		}
		res.InputTokens += comp.Usage.PromptTokens
		res.OutputTokens += comp.Usage.CompletionTokens
		res.CachedTokens += comp.Usage.PromptTokensDetails.CachedTokens

		if len(comp.Choices) == 0 {
			return res, fmt.Errorf("model %s returned zero choices", req.Model)
		}
		rawChoice := comp.Choices[0].Message
		if thought := rawChoice.thinkingText(); thought != "" && !streamedThought {
			thinkingBuf.WriteString(thought)
			if onEvent != nil {
				onEvent(StreamEvent{Type: "thought_delta", Text: thought})
			}
		}
		choice := rawChoice.toMessage()
		msgs = append(msgs, choice)

		if len(choice.ToolCalls) == 0 {
			res.Text = choice.Content
			res.Thinking = thinkingBuf.String()
			if onEvent != nil && choice.Content != "" && !streamedText {
				onEvent(StreamEvent{Type: "text_delta", Text: choice.Content})
			}
			return res, nil
		}

		for _, tc := range choice.ToolCalls {
			if onEvent != nil {
				onEvent(StreamEvent{
					Type:       "tool_start",
					ToolCallID: tc.ID,
					ToolName:   tc.Function.Name,
					ToolArgs:   tc.Function.Arguments,
				})
			}

			tStart := time.Now()
			out, isErr := a.dispatchTool(ctx, req, tc)
			durMs := time.Since(tStart).Milliseconds()
			res.ToolTraces = append(res.ToolTraces, ToolTrace{
				Name:       tc.Function.Name,
				Arguments:  json.RawMessage(tc.Function.Arguments),
				Output:     out,
				DurationMs: durMs,
				IsError:    isErr,
			})
			if onEvent != nil {
				onEvent(StreamEvent{
					Type:       "tool_result",
					ToolCallID: tc.ID,
					ToolName:   tc.Function.Name,
					ToolResult: out,
				})
			}
			msgs = append(msgs, Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
				Content:    out,
			})
		}
	}

	// If maxSteps was reached after tool calls, ask for a final summary without tools.
	var comp *chatCompletionResp
	var streamedFinal bool
	var streamedFinalThought bool
	var err error
	if onEvent != nil {
		comp, streamedFinal, streamedFinalThought, err = a.chatCompletionStream(ctx, req.Model, msgs, false, func(delta string) {
			onEvent(StreamEvent{Type: "text_delta", Text: delta})
		}, func(thought string) {
			thinkingBuf.WriteString(thought)
			onEvent(StreamEvent{Type: "thought_delta", Text: thought})
		}, func(phase, msg string) {
			onEvent(StreamEvent{Type: "status", Phase: phase, Message: msg})
		})
	} else {
		comp, err = a.chatCompletion(ctx, req.Model, msgs, false)
	}
	if err == nil && len(comp.Choices) > 0 {
		res.InputTokens += comp.Usage.PromptTokens
		res.OutputTokens += comp.Usage.CompletionTokens
		res.CachedTokens += comp.Usage.PromptTokensDetails.CachedTokens
		if thought := comp.Choices[0].Message.thinkingText(); thought != "" && !streamedFinalThought {
			thinkingBuf.WriteString(thought)
			if onEvent != nil {
				onEvent(StreamEvent{Type: "thought_delta", Text: thought})
			}
		}
		res.Text = comp.Choices[0].Message.Content
		if onEvent != nil && res.Text != "" && !streamedFinal {
			onEvent(StreamEvent{Type: "text_delta", Text: res.Text})
		}
	}
	res.Thinking = thinkingBuf.String()
	return res, nil
}

func (a *APIAdapter) dispatchTool(ctx context.Context, req TurnRequest, tc ToolCall) (string, bool) {
	if a.CodeMode == nil {
		return "code mode engine not configured", true
	}
	switch tc.Function.Name {
	case "discover_apis":
		var args struct {
			Query      string   `json:"query"`
			Namespaces []string `json:"namespaces"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			return fmt.Sprintf("invalid discover_apis arguments: %v", err), true
		}
		dts, err := a.CodeMode.DiscoverAPIs(ctx, args.Query, args.Namespaces)
		if err != nil {
			return err.Error(), true
		}
		return dts, false

	case "execute_code":
		var args struct {
			Code      string `json:"code"`
			TimeoutMs int    `json:"timeout_ms"`
		}
		if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
			return fmt.Sprintf("invalid execute_code arguments: %v", err), true
		}
		out, err := a.CodeMode.ExecuteCode(ctx, codemode.ExecRequest{
			Code:      args.Code,
			TimeoutMs: args.TimeoutMs,
			ProjectID: req.ProjectID,
			RunID:     req.RunID,
		})
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.Marshal(out)
		return string(b), false

	default:
		return fmt.Sprintf("unknown tool %q: only discover_apis and execute_code exist", tc.Function.Name), true
	}
}

type apiChoiceMessage struct {
	Role             string     `json:"role"`
	Content          string     `json:"content,omitempty"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	Reasoning        string     `json:"reasoning,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
	Name             string     `json:"name,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
}

func (m apiChoiceMessage) toMessage() Message {
	return Message{
		Role:       m.Role,
		Content:    m.Content,
		ToolCallID: m.ToolCallID,
		Name:       m.Name,
		ToolCalls:  m.ToolCalls,
	}
}

func (m apiChoiceMessage) thinkingText() string {
	if m.ReasoningContent != "" {
		return m.ReasoningContent
	}
	return m.Reasoning
}

type chatCompletionResp struct {
	Choices []struct {
		Message apiChoiceMessage `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
}

func (a *APIAdapter) codeModeToolsSchema() []map[string]any {
	nsDesc := "Optional MCP server names configured on the gateway"
	if a != nil && a.CodeMode != nil && a.CodeMode.MCP != nil {
		if servers := a.CodeMode.MCP.Servers(); len(servers) > 0 {
			nsDesc = fmt.Sprintf("Optional MCP server names configured on the gateway (%s)", strings.Join(servers, ", "))
		}
	}
	return []map[string]any{
		{
			"type": "function",
			"function": map[string]any{
				"name":        "discover_apis",
				"description": "Search connected MCP tool catalogs and crystallized recipes. Returns compact TypeScript .d.ts signatures.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{
							"type":        "string",
							"description": "Natural language search query for tools or recipes",
						},
						"namespaces": map[string]any{
							"type":        "array",
							"items":       map[string]any{"type": "string"},
							"description": nsDesc,
						},
					},
					"required": []string{"query"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "execute_code",
				"description": "Execute JavaScript or TypeScript inside an isolated QuickJS-WASM sandbox with mcp.<server>.<tool>(args), llm.query, llm.map, artifacts.read/write, recipes.*, and pantheon.* APIs.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"code": map[string]any{
							"type":        "string",
							"description": "JavaScript or TypeScript source code to run. Return a value or use console.log.",
						},
						"timeout_ms": map[string]any{
							"type":        "integer",
							"description": "Execution timeout in milliseconds (default 30000)",
						},
					},
					"required": []string{"code"},
				},
			},
		},
	}
}

func (a *APIAdapter) doChatRequestWithRetry(ctx context.Context, endpoint, apiKey string, body []byte, accept string, onStatus func(phase, msg string)) (*http.Response, error) {
	backoffs := a.retryBackoffs()
	maxAttempts := 1 + len(backoffs)

	for attempt := 0; attempt < maxAttempts; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		resp, err := a.HTTPClient.Do(req)
		if err == nil && resp.StatusCode < 300 {
			return resp, nil
		}

		var statusCode int
		var retryAfter time.Duration
		var callErr error
		if err != nil {
			callErr = fmt.Errorf("llm request failed: %w", err)
		} else {
			statusCode = resp.StatusCode
			retryAfter = ParseRetryAfter(resp.Header.Get("Retry-After"))
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			callErr = fmt.Errorf("llm gateway status %d: %s", statusCode, strings.TrimSpace(string(raw)))
		}

		ee := classifyErrorInternal(callErr, statusCode, retryAfter, false)
		if !ee.Retryable || ctx.Err() != nil || attempt >= maxAttempts-1 {
			return nil, ee
		}

		wait := JitteredDelay(backoffs[attempt])
		if ee.RetryAfter > wait {
			wait = minDuration(ee.RetryAfter, maxRetryAfterWait)
		}
		if onStatus != nil {
			onStatus("retrying", FormatRetryStatus("model provider", attempt+2, maxAttempts))
		}
		if sleepErr := SleepContext(ctx, wait); sleepErr != nil {
			return nil, ClassifyError(sleepErr, 0)
		}
	}
	return nil, ClassifyError(fmt.Errorf("model provider unavailable"), http.StatusServiceUnavailable)
}

func buildOpenAIWireMessages(msgs []Message) []any {
	out := make([]any, 0, len(msgs))
	for _, m := range msgs {
		if len(m.Images) == 0 {
			out = append(out, m)
			continue
		}
		parts := make([]map[string]any, 0, 1+len(m.Images))
		if m.Content != "" {
			parts = append(parts, map[string]any{
				"type": "text",
				"text": m.Content,
			})
		}
		for _, img := range m.Images {
			if strings.TrimSpace(img.DataBase64) == "" || strings.TrimSpace(img.MimeType) == "" {
				continue
			}
			parts = append(parts, map[string]any{
				"type": "image_url",
				"image_url": map[string]string{
					"url": fmt.Sprintf("data:%s;base64,%s", img.MimeType, img.DataBase64),
				},
			})
		}
		if len(parts) == 0 {
			out = append(out, m)
			continue
		}
		wire := map[string]any{
			"role":    m.Role,
			"content": parts,
		}
		if m.Name != "" {
			wire["name"] = m.Name
		}
		out = append(out, wire)
	}
	return out
}

func (a *APIAdapter) chatCompletion(ctx context.Context, model string, msgs []Message, includeTools bool) (*chatCompletionResp, error) {
	baseURL, apiKey, wireModel := a.ResolveEndpoint(model)
	if baseURL == "" {
		return nil, fmt.Errorf("LLM gateway or direct provider base URL is not configured for model %s", model)
	}
	payload := map[string]any{
		"model":    wireModel,
		"messages": buildOpenAIWireMessages(msgs),
	}
	if includeTools {
		payload["tools"] = a.codeModeToolsSchema()
		payload["tool_choice"] = "auto"
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	endpoint := baseURL + "/chat/completions"
	resp, err := a.doChatRequestWithRetry(ctx, endpoint, apiKey, body, "", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, ClassifyError(err, 0)
	}
	var out chatCompletionResp
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode llm response: %w", err)
	}
	return &out, nil
}

// chatCompletionStream requests an OpenAI SSE stream and emits live text and thought deltas as tokens arrive,
// falling back transparently to JSON decoding if the upstream returns application/json.
func (a *APIAdapter) chatCompletionStream(ctx context.Context, model string, msgs []Message, includeTools bool, onDelta func(string), onThought func(string), onStatus func(phase, msg string)) (*chatCompletionResp, bool, bool, error) {
	baseURL, apiKey, wireModel := a.ResolveEndpoint(model)
	if baseURL == "" {
		return nil, false, false, fmt.Errorf("LLM gateway or direct provider base URL is not configured for model %s", model)
	}
	payload := map[string]any{
		"model":          wireModel,
		"messages":       buildOpenAIWireMessages(msgs),
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if includeTools {
		payload["tools"] = a.codeModeToolsSchema()
		payload["tool_choice"] = "auto"
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, false, false, err
	}
	endpoint := baseURL + "/chat/completions"
	resp, err := a.doChatRequestWithRetry(ctx, endpoint, apiKey, body, "text/event-stream, application/json", onStatus)
	if err != nil {
		return nil, false, false, err
	}
	defer resp.Body.Close()

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ct, "text/event-stream") {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return nil, false, false, err
		}
		var out chatCompletionResp
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, false, false, fmt.Errorf("decode llm response: %w", err)
		}
		return &out, false, false, nil
	}

	var textBuf strings.Builder
	var thoughtBuf strings.Builder
	toolMap := make(map[int]*ToolCall)
	var out chatCompletionResp
	emittedAny := false
	emittedThought := false

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens        int `json:"prompt_tokens"`
				CompletionTokens    int `json:"completion_tokens"`
				PromptTokensDetails struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Usage != nil {
			out.Usage.PromptTokens = chunk.Usage.PromptTokens
			out.Usage.CompletionTokens = chunk.Usage.CompletionTokens
			out.Usage.PromptTokensDetails.CachedTokens = chunk.Usage.PromptTokensDetails.CachedTokens
		}
		for _, ch := range chunk.Choices {
			td := ch.Delta.ReasoningContent
			if td == "" {
				td = ch.Delta.Reasoning
			}
			if td != "" {
				thoughtBuf.WriteString(td)
				if onThought != nil {
					onThought(td)
					emittedThought = true
				}
			}
			if ch.Delta.Content != "" {
				textBuf.WriteString(ch.Delta.Content)
				if onDelta != nil {
					onDelta(ch.Delta.Content)
					emittedAny = true
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				acc, ok := toolMap[tc.Index]
				if !ok {
					acc = &ToolCall{Type: "function"}
					toolMap[tc.Index] = acc
				}
				if tc.ID != "" {
					acc.ID = tc.ID
				}
				if tc.Type != "" {
					acc.Type = tc.Type
				}
				if tc.Function.Name != "" {
					acc.Function.Name += tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					acc.Function.Arguments += tc.Function.Arguments
				}
			}
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return nil, emittedAny, emittedThought, fmt.Errorf("read llm stream: %w", err)
	}

	msg := apiChoiceMessage{
		Role:             "assistant",
		Content:          textBuf.String(),
		ReasoningContent: thoughtBuf.String(),
	}
	if len(toolMap) > 0 {
		idxs := make([]int, 0, len(toolMap))
		for idx := range toolMap {
			idxs = append(idxs, idx)
		}
		sort.Ints(idxs)
		for _, idx := range idxs {
			tc := toolMap[idx]
			if tc.ID == "" {
				tc.ID = fmt.Sprintf("call_%d", idx+1)
			}
			msg.ToolCalls = append(msg.ToolCalls, *tc)
		}
	}
	out.Choices = []struct {
		Message apiChoiceMessage `json:"message"`
	}{{Message: msg}}
	return &out, emittedAny, emittedThought, nil
}
