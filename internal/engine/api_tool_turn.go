package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

type APIToolTurn struct {
	Message      Message         `json:"message"`
	FinishReason string          `json:"finish_reason,omitempty"`
	Usage        CompletionUsage `json:"usage"`
}

// CompleteToolTurn requests one assistant message without dispatching tools.
func (a *APIAdapter) CompleteToolTurn(ctx context.Context, req TurnRequest, tools []map[string]any, maxOutput int, onEvent func(StreamEvent)) (APIToolTurn, error) {
	if req.RunID != "" {
		ctx = WithProviderSession(ctx, req.RunID)
	}
	req.apiTools, req.apiMaxOutputTokens = tools, maxOutput
	msgs := AssembleMessages(req)
	var comp *chatCompletionResp
	var err error
	var streamedText, streamedThought bool
	if onEvent == nil {
		comp, err = a.chatCompletion(ctx, req, msgs, len(tools) != 0)
	} else {
		comp, streamedText, streamedThought, err = a.chatCompletionStream(ctx, req, msgs, len(tools) != 0,
			func(text string) { onEvent(StreamEvent{Type: "text_delta", Text: text}) },
			func(text string) { onEvent(StreamEvent{Type: "thought_delta", Text: text}) },
			func(phase, msg string) { onEvent(StreamEvent{Type: "status", Phase: phase, Message: msg}) },
		)
	}
	var out APIToolTurn
	if comp != nil {
		out.Usage.InputTokens = comp.Usage.PromptTokens
		out.Usage.CachedTokens = comp.Usage.PromptTokensDetails.CachedTokens
		out.Usage.OutputTokens = comp.Usage.CompletionTokens
	}
	if err != nil {
		return out, err
	}
	if len(comp.Choices) == 0 {
		return out, emptyModelOutput("Model returned zero choices")
	}
	choice := comp.Choices[0]
	out.FinishReason = choice.FinishReason
	if err := choice.responseError(); err != nil {
		return out, err
	}
	if choice.FinishReason == "length" {
		return out, &EngineError{Code: ErrCodeOutputLimit, Summary: "Model ran out of output budget during the agent turn"}
	}
	out.Message = choice.Message.toMessage()
	out.Message.Role = "assistant"
	for i := range out.Message.ToolCalls {
		call := &out.Message.ToolCalls[i]
		call.ID = firstNonEmpty(call.ID, fmt.Sprintf("call_%d", i+1))
		call.Type = firstNonEmpty(call.Type, "function")
		args := strings.TrimSpace(call.Function.Arguments)
		if call.Function.Arguments != "" && (!strings.HasPrefix(args, "{") || !json.Valid([]byte(args))) {
			detail := fmt.Sprintf("Invalid arguments for tool %q: arguments must be a JSON object", call.Function.Name)
			return out, &EngineError{Code: ErrCodeWorkError, Summary: "Model returned invalid tool arguments", Detail: detail}
		}
	}
	if !streamedThought && choice.Message.thinkingText() != "" {
		emitEvent(onEvent, StreamEvent{Type: "thought_delta", Text: choice.Message.thinkingText()})
	}
	if !streamedText && out.Message.Content != "" {
		emitEvent(onEvent, StreamEvent{Type: "text_delta", Text: out.Message.Content})
	}
	if len(out.Message.ToolCalls) == 0 && strings.TrimSpace(out.Message.Content) == "" {
		return out, emptyModelOutput("Model returned an empty response")
	}
	return out, nil
}
