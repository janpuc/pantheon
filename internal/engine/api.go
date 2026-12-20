package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/modelinfo"

	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/httpclient"
	"github.com/janpuc/pantheon/internal/telemetry"
)

const (
	defaultAPIStreamIdleTimeout = 180 * time.Second
	defaultTurnMaxOutputTokens  = 32768
)

type ProviderEndpoint struct {
	BaseURL       string
	APIKey        string
	APIKeyEnv     string
	StripPrefix   *bool
	SessionHeader string
}

type APIModelOptions struct {
	ReasoningEffort string
	MaxOutputTokens int
}

// APIAdapter speaks OpenAI-compatible HTTP (gateway.llmUrl and/or direct providers) with native 2-tool Code Mode loop.
type APIAdapter struct {
	BaseURL         string
	APIKey          string
	Providers       map[string]ProviderEndpoint
	ModelOptions    map[string]APIModelOptions
	CodeMode        *codemode.Engine
	HTTPClient      *http.Client
	IdleReadTimeout time.Duration
	RetryBackoffs   []time.Duration
}

type CompletionUsage struct {
	InputTokens  int `json:"input_tokens"`
	CachedTokens int `json:"cached_tokens"`
	OutputTokens int `json:"output_tokens"`
}

var ErrCompletionsUnsupported = errors.New("completions endpoint unsupported")

type RawCompletionResult struct {
	Text         string
	FinishReason string
}

// NewAPIAdapter creates an OpenAI-compatible engine adapter with Timeout: 0 + tuned dial/header timeouts
// and an idle stream read deadline so long direct-API turns are never guillotined at a fixed cap.
func NewAPIAdapter(baseURL, apiKey string, cm *codemode.Engine) *APIAdapter {
	return &APIAdapter{
		BaseURL:         strings.TrimRight(baseURL, "/"),
		APIKey:          apiKey,
		CodeMode:        cm,
		HTTPClient:      httpclient.Stream(45 * time.Second),
		IdleReadTimeout: defaultAPIStreamIdleTimeout,
	}
}

func (a *APIAdapter) Name() string { return "api" }

func (a *APIAdapter) retryBackoffs() []time.Duration {
	if a.RetryBackoffs != nil {
		return a.RetryBackoffs
	}
	return defaultAPIBackoffs
}

func (a *APIAdapter) client() *http.Client {
	if a.HTTPClient != nil {
		return a.HTTPClient
	}
	return httpclient.Stream(45 * time.Second)
}

var providerSessionHeaders = map[string]string{
	"opencode-go": "x-opencode-session",
}

type providerSessionKey struct{}

// WithProviderSession shares a provider session across calls for a run or turn.
func WithProviderSession(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, providerSessionKey{}, id)
}

func (a *APIAdapter) providerSession(ctx context.Context, model string) (string, string) {
	prefix, _, hasPrefix := strings.Cut(model, "/")
	if !hasPrefix {
		return "", ""
	}
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	header := firstNonEmpty(a.Providers[prefix].SessionHeader, providerSessionHeaders[prefix])
	if header == "" {
		return "", ""
	}
	id, _ := ctx.Value(providerSessionKey{}).(string)
	if id == "" {
		id = rand.Text()
	}
	return header, id
}

func defaultStripProviderPrefix(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "openrouter", "gateway", "litellm", "agentgateway":
		return false
	default:
		return true
	}
}

func (a *APIAdapter) ResolveEndpoint(model string) (baseURL, apiKey, wireModel string) {
	m := strings.TrimSpace(model)
	if len(a.Providers) > 0 {
		if prefix, rest, ok := strings.Cut(m, "/"); ok {
			key := strings.ToLower(strings.TrimSpace(prefix))
			if prov, found := a.Providers[key]; found && strings.TrimSpace(prov.BaseURL) != "" {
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
				return strings.TrimRight(strings.TrimSpace(prov.BaseURL), "/"), tok, outModel
			}
		}
	}
	return strings.TrimRight(strings.TrimSpace(a.BaseURL), "/"), strings.TrimSpace(a.APIKey), m
}

func (a *APIAdapter) CanRoute(model string) bool {
	if a == nil {
		return false
	}
	base, _, _ := a.ResolveEndpoint(model)
	return base != ""
}

// IsAnthropicModel reports the anthropicWire trait the config gives the model.
func IsAnthropicModel(model string) bool { return modelinfo.TraitsOf(model).AnthropicWire }

func modelOmitsTemperature(model string) bool { return modelinfo.TraitsOf(model).OmitTemperature }

func (a *APIAdapter) Complete(ctx context.Context, model, systemPrompt, userPrompt string) (string, error) {
	text, _, err := a.CompleteWithUsage(ctx, model, systemPrompt, userPrompt)
	return text, err
}

func (a *APIAdapter) CompleteWithUsage(ctx context.Context, model, systemPrompt, userPrompt string) (string, CompletionUsage, error) {
	if !a.CanRoute(model) {
		return "", CompletionUsage{}, fmt.Errorf("LLM gateway or direct provider base URL is not configured for model %s", model)
	}
	var msgs []Message
	if strings.TrimSpace(systemPrompt) != "" {
		msgs = append(msgs, Message{Role: "system", Content: systemPrompt})
	}
	msgs = append(msgs, Message{Role: "user", Content: userPrompt})
	resp, err := a.chatCompletion(ctx, TurnRequest{Model: model}, msgs, false)
	var usage CompletionUsage
	if resp != nil {
		usage = CompletionUsage{
			InputTokens: resp.Usage.PromptTokens, CachedTokens: resp.Usage.PromptTokensDetails.CachedTokens, OutputTokens: resp.Usage.CompletionTokens,
		}
	}
	if err != nil {
		return "", usage, err
	}
	if len(resp.Choices) == 0 {
		return "", usage, emptyModelOutput("Model returned zero choices")
	}
	choice := resp.Choices[0]
	return choice.Message.Content, usage, choice.responseError()
}

func (a *APIAdapter) postOnce(ctx context.Context, model, endpoint, apiKey string, payload any, maxBytes int64) (int, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	if header, session := a.providerSession(ctx, model); header != "" {
		req.Header.Set(header, session)
	}
	resp, err := a.client().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	return resp.StatusCode, raw, err
}

func (a *APIAdapter) CompleteRaw(ctx context.Context, model, prompt string, maxTokens int, temperature float64, stop []string) (RawCompletionResult, error) {
	baseURL, apiKey, wireModel := a.ResolveEndpoint(model)
	if baseURL == "" {
		return RawCompletionResult{}, fmt.Errorf("LLM gateway or direct provider base URL is not configured")
	}
	if maxTokens <= 0 {
		maxTokens = 24
	}
	payload := map[string]any{"model": wireModel, "prompt": prompt, "max_tokens": maxTokens}
	if !modelOmitsTemperature(model) {
		payload["temperature"] = temperature
	}
	if len(stop) > 0 {
		payload["stop"] = stop
	}
	status, raw, err := a.postOnce(ctx, model, baseURL+"/completions", apiKey, payload, 256<<10)
	if err != nil {
		return RawCompletionResult{}, fmt.Errorf("raw completion request failed: %w", err)
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented {
		return RawCompletionResult{}, ErrCompletionsUnsupported
	}
	if status >= 300 {
		return RawCompletionResult{}, fmt.Errorf("completions gateway status %d: %s", status, strings.TrimSpace(string(raw)))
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
	return RawCompletionResult{Text: out.Choices[0].Text, FinishReason: out.Choices[0].FinishReason}, nil
}

func (a *APIAdapter) CompleteSuggest(ctx context.Context, model, systemPrompt, userPrompt string, maxTokens int, temperature float64) (string, error) {
	baseURL, apiKey, wireModel := a.ResolveEndpoint(model)
	if baseURL == "" {
		return "", fmt.Errorf("LLM gateway or direct provider base URL is not configured")
	}
	if maxTokens <= 0 {
		maxTokens = 20
	}
	var msgs []Message
	if strings.TrimSpace(systemPrompt) != "" {
		msgs = append(msgs, Message{Role: "system", Content: systemPrompt})
	}
	msgs = append(msgs, Message{Role: "user", Content: userPrompt})
	payload := map[string]any{"model": wireModel, "messages": msgs, "max_tokens": maxTokens}
	if !modelOmitsTemperature(model) {
		payload["temperature"] = temperature
	}
	if !IsAnthropicModel(model) {
		payload["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
	}
	status, raw, err := a.postOnce(ctx, model, baseURL+"/chat/completions", apiKey, payload, 256<<10)
	if err != nil {
		return "", fmt.Errorf("suggest request failed: %w", err)
	}
	if status >= 300 {
		return "", fmt.Errorf("suggest gateway status %d: %s", status, strings.TrimSpace(string(raw)))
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
	if req.RunID != "" {
		ctx = WithProviderSession(ctx, req.RunID)
	} else if ctx.Value(providerSessionKey{}) == nil {
		ctx = WithProviderSession(ctx, rand.Text())
	}
	maxSteps := req.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 8
	}
	msgs := AssembleMessages(req)
	res := &TurnResult{Engine: a.Name(), Model: req.Model}
	var thinkingBuf strings.Builder

	callStep := func(includeTools bool) (*chatCompletionResp, bool, bool, error) {
		if onEvent == nil {
			comp, err := a.chatCompletion(ctx, req, msgs, includeTools)
			return comp, false, false, err
		}
		return a.chatCompletionStream(ctx, req, msgs, includeTools,
			func(d string) { onEvent(StreamEvent{Type: "text_delta", Text: d}) },
			func(t string) { thinkingBuf.WriteString(t); onEvent(StreamEvent{Type: "thought_delta", Text: t}) },
			func(ph, m string) { onEvent(StreamEvent{Type: "status", Phase: ph, Message: m}) },
		)
	}
	recordUsageAndThought := func(comp *chatCompletionResp, streamedThought bool) {
		if comp == nil {
			return
		}
		res.InputTokens += comp.Usage.PromptTokens
		res.OutputTokens += comp.Usage.CompletionTokens
		res.CachedTokens += comp.Usage.PromptTokensDetails.CachedTokens
		if len(comp.Choices) > 0 {
			res.FinishReason = comp.Choices[0].FinishReason
			if thought := comp.Choices[0].Message.thinkingText(); thought != "" && !streamedThought {
				thinkingBuf.WriteString(thought)
				emitEvent(onEvent, StreamEvent{Type: "thought_delta", Text: thought})
			}
		}
	}

	for step := 1; step <= maxSteps; step++ {
		res.Steps = step
		comp, streamedText, streamedThought, err := callStep(!req.DisableTools && a.CodeMode != nil)
		recordUsageAndThought(comp, streamedThought)
		if err != nil {
			return res, err
		}
		if len(comp.Choices) == 0 {
			return res, emptyModelOutput("Model returned zero choices")
		}
		if err := comp.Choices[0].responseError(); err != nil {
			return res, err
		}
		choice := comp.Choices[0].Message.toMessage()
		msgs = append(msgs, choice)

		if req.DisableTools || len(choice.ToolCalls) == 0 {
			res.Text, res.Thinking = choice.Content, thinkingBuf.String()
			if strings.TrimSpace(choice.Content) == "" {
				return res, emptyModelOutput("Model returned an empty response")
			}
			if !streamedText {
				emitEvent(onEvent, StreamEvent{Type: "text_delta", Text: choice.Content})
			}
			return res, nil
		}
		for _, tc := range choice.ToolCalls {
			emitEvent(onEvent, StreamEvent{Type: "tool_start", ToolCallID: tc.ID, ToolName: tc.Function.Name, ToolArgs: tc.Function.Arguments})
			tStart := time.Now()
			out, isErr := a.dispatchTool(ctx, req, tc)
			out = codemode.LimitModelToolResult(out)
			res.ToolTraces = append(res.ToolTraces, ToolTrace{
				Name: tc.Function.Name, Arguments: json.RawMessage(tc.Function.Arguments),
				Output: out, DurationMs: time.Since(tStart).Milliseconds(), IsError: isErr,
			})
			emitEvent(onEvent, StreamEvent{Type: "tool_result", ToolCallID: tc.ID, ToolName: tc.Function.Name, ToolResult: out})
			msgs = append(msgs, Message{Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name, Content: out})
		}
	}

	comp, streamedFinal, streamedThought, err := callStep(false)
	recordUsageAndThought(comp, streamedThought)
	if err != nil {
		return res, err
	}
	if len(comp.Choices) == 0 {
		return res, emptyModelOutput("Model returned zero choices")
	}
	if err := comp.Choices[0].responseError(); err != nil {
		return res, err
	}
	res.Text, res.Thinking = comp.Choices[0].Message.Content, thinkingBuf.String()
	if strings.TrimSpace(res.Text) == "" {
		return res, emptyModelOutput("Model returned an empty response")
	}
	if !streamedFinal {
		emitEvent(onEvent, StreamEvent{Type: "text_delta", Text: res.Text})
	}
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
		out, err := a.CodeMode.ExecuteCode(ctx, codemode.ExecRequest{Code: args.Code, TimeoutMs: args.TimeoutMs, ProjectID: req.ProjectID, RunID: req.RunID, Model: req.Model})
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
	Refusal          string     `json:"refusal,omitempty"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	Reasoning        string     `json:"reasoning,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
	Name             string     `json:"name,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
}

func (m apiChoiceMessage) toMessage() Message {
	return Message{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID, Name: m.Name, ToolCalls: m.ToolCalls}
}

func (m apiChoiceMessage) thinkingText() string {
	return firstNonEmpty(m.ReasoningContent, m.Reasoning)
}

type chatUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

type chatChoice struct {
	Message      apiChoiceMessage `json:"message"`
	FinishReason string           `json:"finish_reason"`
}

func chatChoiceRefusal(finishReason, refusal string) error {
	if refusal != "" {
		return ModelFinishRefusal("refusal")
	}
	return ModelFinishRefusal(finishReason)
}

func (c chatChoice) responseError() error {
	if err := chatChoiceRefusal(c.FinishReason, c.Message.Refusal); err != nil {
		return err
	}
	if c.FinishReason == "length" && strings.TrimSpace(c.Message.Content) == "" {
		return &EngineError{Code: ErrCodeOutputLimit, Summary: "Model ran out of output budget while thinking"}
	}
	for _, call := range c.Message.ToolCalls {
		if strings.TrimSpace(call.Function.Name) == "" || (call.Type != "" && call.Type != "function") {
			return emptyModelOutput("Model returned an invalid tool call name or type")
		}
		args := strings.TrimSpace(call.Function.Arguments)
		if call.Function.Arguments != "" && (!strings.HasPrefix(args, "{") || !json.Valid([]byte(args))) {
			detail := fmt.Sprintf("Invalid arguments for tool %q: arguments must be a JSON object", call.Function.Name)
			return &EngineError{Code: ErrCodeWorkError, Summary: "Model returned invalid tool arguments", Detail: detail}
		}
	}
	return nil
}

func emptyModelOutput(summary string) *EngineError {
	return &EngineError{Code: ErrCodeWorkError, Summary: summary}
}

type chatCompletionResp struct {
	Choices []chatChoice    `json:"choices"`
	Usage   chatUsage       `json:"usage"`
	Error   json.RawMessage `json:"error"`
}

func (c *chatCompletionResp) decode(raw []byte) error {
	if err := json.Unmarshal(raw, c); err != nil {
		if failure := chatToolCallDecodeError(err); failure != nil {
			return failure
		}
		return fmt.Errorf("decode llm response: %w", err)
	}
	return chatResponseError(c.Error)
}

func chatToolCallDecodeError(err error) *EngineError {
	var field *json.UnmarshalTypeError
	if errors.As(err, &field) && strings.Contains("."+field.Field+".", ".tool_calls.") {
		return &EngineError{Code: ErrCodeWorkError, Summary: "Model returned malformed tool calls", Detail: err.Error(), Cause: err}
	}
	return nil
}

func chatResponseError(raw json.RawMessage) error {
	if len(raw) != 0 && string(raw) != "null" {
		return classifyChatError(fmt.Errorf("llm response error: %s", raw), raw, 0, 0)
	}
	return nil
}

func classifyChatError(err error, raw []byte, status int, retryAfter time.Duration) *EngineError {
	type errorFields struct{ Code, Type string }
	var body struct {
		errorFields
		Error errorFields `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)
	for _, code := range []string{body.Error.Code, body.Error.Type, body.Code, body.Type} {
		if refusal := modelRefusal(strings.ToLower(strings.TrimSpace(code))); refusal != nil {
			refusal.StatusCode, refusal.Detail, refusal.Cause = status, err.Error(), err
			return refusal
		}
	}
	return classifyErrorInternal(err, status, retryAfter, false)
}

func (a *APIAdapter) codeModeToolsSchema() []map[string]any {
	nsDesc := "Optional MCP server names configured on the gateway"
	if a != nil && a.CodeMode != nil && a.CodeMode.MCP != nil {
		if servers := a.CodeMode.MCP.Servers(); len(servers) > 0 {
			nsDesc = fmt.Sprintf("Optional MCP server names configured on the gateway (%s)", strings.Join(servers, ", "))
		}
	}
	return []map[string]any{
		{"type": "function", "function": map[string]any{
			"name": "discover_apis", "description": "Search connected MCP tool catalogs and crystallized recipes. Returns compact TypeScript .d.ts signatures.",
			"parameters": map[string]any{
				"type": "object", "required": []string{"query"},
				"properties": map[string]any{
					"query":      map[string]any{"type": "string", "description": "Natural language search query for tools or recipes"},
					"namespaces": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": nsDesc},
				},
			},
		}},
		{"type": "function", "function": map[string]any{
			"name": "execute_code", "description": "Execute JavaScript or TypeScript inside an isolated QuickJS-WASM sandbox with mcp.<server>.<tool>(args), llm.query, llm.map, artifacts.read/write, recipes.*, and pantheon.* APIs.",
			"parameters": map[string]any{
				"type": "object", "required": []string{"code"},
				"properties": map[string]any{
					"code":       map[string]any{"type": "string", "description": "JavaScript or TypeScript source code to run. Return a value or use console.log."},
					"timeout_ms": map[string]any{"type": "integer", "description": "Execution timeout in milliseconds (default 30000)"},
				},
			},
		}},
	}
}

func (a *APIAdapter) doChatRequestWithRetry(ctx context.Context, model, endpoint, apiKey string, body []byte, accept string, onStatus func(phase, msg string)) (*http.Response, error) {
	header, session := a.providerSession(ctx, model)
	attempt := 0
	return retryLoop(ctx, "model provider", a.retryBackoffs(), onStatus, func() (_ *http.Response, failure *EngineError, _ bool) {
		attempt++
		callCtx, span := telemetry.StartSpan(ctx, "model.request", map[string]any{"model": model, "request_attempt": attempt})
		defer func() {
			if failure != nil {
				span.SetAttr("status_code", failure.StatusCode)
				span.End(failure)
			} else {
				span.End(nil)
			}
		}()
		req, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, ClassifyError(err, 0), true
		}
		req.Header.Set("Content-Type", "application/json")
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		if header != "" {
			req.Header.Set(header, session)
		}
		resp, err := a.client().Do(req)
		if err == nil && resp.StatusCode < 300 {
			return resp, nil, false
		}
		if err != nil {
			return nil, classifyErrorInternal(fmt.Errorf("llm request failed: %w", err), 0, 0, false), false
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		callErr := fmt.Errorf("llm gateway status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		return nil, classifyChatError(callErr, raw, resp.StatusCode, ParseRetryAfter(resp.Header.Get("Retry-After"))), false
	})
}

func buildOpenAIWireMessages(msgs []Message) []any {
	out := make([]any, 0, len(msgs))
	for _, m := range msgs {
		imgs := validImages(m.Images)
		if len(imgs) == 0 {
			out = append(out, m)
			continue
		}
		parts := make([]map[string]any, 0, 1+len(imgs))
		if m.Content != "" {
			parts = append(parts, map[string]any{"type": "text", "text": m.Content})
		}
		for _, img := range imgs {
			parts = append(parts, map[string]any{
				"type":      "image_url",
				"image_url": map[string]string{"url": fmt.Sprintf("data:%s;base64,%s", img.MimeType, img.DataBase64)},
			})
		}
		wire := map[string]any{"role": m.Role, "content": parts}
		if m.Name != "" {
			wire["name"] = m.Name
		}
		out = append(out, wire)
	}
	return out
}

func (a *APIAdapter) buildChatPayload(req TurnRequest, wireModel string, msgs []Message, includeTools, stream bool) ([]byte, error) {
	payload := map[string]any{"model": wireModel, "messages": buildOpenAIWireMessages(msgs)}
	options := a.ModelOptions[strings.ToLower(strings.TrimSpace(req.Model))]
	effort := firstNonEmpty(options.ReasoningEffort, req.Effort)
	if req.Role == "fast" && effort != "none" {
		effort = "low"
	}
	switch effort {
	case "low", "medium", "high":
		payload["reasoning_effort"] = effort
	case "max":
		payload["reasoning_effort"] = "high"
	}
	maxOutput := options.MaxOutputTokens
	if req.MaxTokens > 0 && (maxOutput <= 0 || req.MaxTokens < maxOutput) {
		maxOutput = req.MaxTokens
	}
	if req.apiMaxOutputTokens > 0 {
		turnCap := req.apiMaxOutputTokens
		// Without an explicit per-model output limit, cap a single agent turn at 32768
		// tokens so a 200k run budget never triggers provider max_tokens range errors.
		if options.MaxOutputTokens <= 0 && turnCap > defaultTurnMaxOutputTokens {
			turnCap = defaultTurnMaxOutputTokens
		}
		if maxOutput <= 0 || turnCap < maxOutput {
			maxOutput = turnCap
		}
	}
	if maxOutput > 0 {
		payload["max_tokens"] = maxOutput
	}
	if stream {
		payload["stream"] = true
		payload["stream_options"] = map[string]any{"include_usage": true}
	}
	if includeTools {
		tools := req.apiTools
		if len(tools) == 0 {
			tools = a.codeModeToolsSchema()
		}
		payload["tools"] = tools
		payload["tool_choice"] = "auto"
	}
	return json.Marshal(payload)
}

func (a *APIAdapter) chatCompletion(ctx context.Context, req TurnRequest, msgs []Message, includeTools bool) (*chatCompletionResp, error) {
	model := req.Model
	baseURL, apiKey, wireModel := a.ResolveEndpoint(model)
	if baseURL == "" {
		return nil, fmt.Errorf("LLM gateway or direct provider base URL is not configured for model %s", model)
	}
	body, err := a.buildChatPayload(req, wireModel, msgs, includeTools, false)
	if err != nil {
		return nil, err
	}
	resp, err := a.doChatRequestWithRetry(ctx, model, baseURL+"/chat/completions", apiKey, body, "", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, ClassifyError(err, 0)
	}
	var out chatCompletionResp
	err = out.decode(raw)
	return &out, err
}

func (a *APIAdapter) chatCompletionStream(ctx context.Context, req TurnRequest, msgs []Message, includeTools bool, onDelta, onThought func(string), onStatus func(phase, msg string)) (*chatCompletionResp, bool, bool, error) {
	model := req.Model
	baseURL, apiKey, wireModel := a.ResolveEndpoint(model)
	if baseURL == "" {
		return nil, false, false, fmt.Errorf("LLM gateway or direct provider base URL is not configured for model %s", model)
	}
	body, err := a.buildChatPayload(req, wireModel, msgs, includeTools, true)
	if err != nil {
		return nil, false, false, err
	}
	resp, err := a.doChatRequestWithRetry(ctx, model, baseURL+"/chat/completions", apiKey, body, "text/event-stream, application/json", onStatus)
	if err != nil {
		return nil, false, false, err
	}
	defer resp.Body.Close()

	if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return nil, false, false, err
		}
		var out chatCompletionResp
		if err := out.decode(raw); err != nil {
			return &out, false, false, err
		}
		if err := ctx.Err(); err != nil {
			return &out, false, false, ClassifyError(err, 0)
		}
		return &out, false, false, nil
	}

	var textBuf, thoughtBuf strings.Builder
	var finishReason string
	toolMap := map[int]*ToolCall{}
	var out chatCompletionResp
	var firstErr error
	var firstErrAt time.Time
	// After an error, keep reading only briefly for trailing usage, so keepalives
	// cannot hold back the fallback until the idle timeout.
	stopAfterError := func() error {
		if firstErrAt.IsZero() {
			firstErrAt = time.Now()
		}
		return nil
	}
	emittedAny, emittedThought := false, false
	idleTimeout := a.IdleReadTimeout
	if idleTimeout <= 0 {
		idleTimeout = defaultAPIStreamIdleTimeout
	}

	timedOut, scanErr := scanLinesWithIdleTimeout(resp.Body, idleTimeout, func(line string) error {
		if firstErr != nil && time.Since(firstErrAt) > postErrorUsageDrain {
			return io.EOF
		}
		if !strings.HasPrefix(line, "data:") {
			return nil
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			return io.EOF
		}
		if data == "" {
			return nil
		}
		var chunk struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content          string `json:"content"`
					Refusal          string `json:"refusal"`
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
			Usage *chatUsage      `json:"usage"`
			Error json.RawMessage `json:"error"`
		}
		decodeErr := json.Unmarshal([]byte(data), &chunk)
		if chunk.Usage != nil {
			out.Usage = *chunk.Usage
		}
		if firstErr != nil {
			return nil
		}
		if decodeErr != nil {
			if failure := chatToolCallDecodeError(decodeErr); failure != nil {
				firstErr = failure
				return stopAfterError()
			}
			return nil
		}
		if firstErr = chatResponseError(chunk.Error); firstErr != nil {
			return stopAfterError()
		}
		for _, ch := range chunk.Choices {
			if ch.FinishReason != "" {
				finishReason = ch.FinishReason
			}
			if firstErr = chatChoiceRefusal(ch.FinishReason, ch.Delta.Refusal); firstErr != nil {
				return stopAfterError()
			}
			if td := firstNonEmpty(ch.Delta.ReasoningContent, ch.Delta.Reasoning); td != "" {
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
				acc.Function.Name += tc.Function.Name
				acc.Function.Arguments += tc.Function.Arguments
			}
		}
		return nil
	})
	out.Choices = []chatChoice{{FinishReason: finishReason}}
	if firstErr != nil {
		return &out, emittedAny, emittedThought, firstErr
	}
	if err := ctx.Err(); err != nil {
		return &out, emittedAny, emittedThought, ClassifyError(err, 0)
	}
	if timedOut {
		return &out, emittedAny, emittedThought, fmt.Errorf("llm stream idle timeout after %s", idleTimeout)
	}
	if scanErr != nil && scanErr != io.EOF {
		return &out, emittedAny, emittedThought, fmt.Errorf("read llm stream: %w", scanErr)
	}
	if finishReason == "" && scanErr != io.EOF {
		return &out, emittedAny, emittedThought, &EngineError{
			Code: ErrCodeUpstreamUnavailable, Summary: "Model stream ended before completion", Retryable: true,
		}
	}

	msg := apiChoiceMessage{Role: "assistant", Content: textBuf.String(), ReasoningContent: thoughtBuf.String()}
	if len(toolMap) > 0 {
		idxs := make([]int, 0, len(toolMap))
		for idx := range toolMap {
			idxs = append(idxs, idx)
		}
		sort.Ints(idxs)
		for _, idx := range idxs {
			tc := toolMap[idx]
			tc.ID = firstNonEmpty(tc.ID, fmt.Sprintf("call_%d", idx+1))
			msg.ToolCalls = append(msg.ToolCalls, *tc)
		}
	}
	out.Choices[0].Message = msg
	return &out, emittedAny, emittedThought, nil
}
