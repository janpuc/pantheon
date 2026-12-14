package codemode

import "context"

// LocalToolRequest is one Mouth-only tool call forwarded over the ephemeral local bridge.
type LocalToolRequest struct {
	CallID string         `json:"call_id"`
	Method string         `json:"method"` // readFile | listDir | writeFile | exec
	Args   map[string]any `json:"args,omitempty"`
}

// LocalToolResponse is the client reply returned over the ephemeral local bridge.
type LocalToolResponse struct {
	CallID string `json:"call_id"`
	OK     bool   `json:"ok"`
	Result any    `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

// LocalBridge executes Mouth-only local.* operations on the user's connected workstation.
// Background workers and Restate workflows NEVER receive a LocalBridge.
type LocalBridge interface {
	Call(ctx context.Context, req LocalToolRequest) (LocalToolResponse, error)
}

type localBridgeCtxKey struct{}

// WithLocalBridge attaches a Mouth-only LocalBridge to ctx for the lifetime of an interactive turn.
func WithLocalBridge(ctx context.Context, bridge LocalBridge) context.Context {
	if bridge == nil {
		return ctx
	}
	return context.WithValue(ctx, localBridgeCtxKey{}, bridge)
}

// LocalBridgeFromContext returns the active Mouth-only LocalBridge if one is attached to ctx.
func LocalBridgeFromContext(ctx context.Context) LocalBridge {
	if ctx == nil {
		return nil
	}
	b, _ := ctx.Value(localBridgeCtxKey{}).(LocalBridge)
	return b
}
