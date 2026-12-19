package engine

import (
	"context"
	"strings"
	"testing"
)

func TestPiRPCSurfacesAssistantStopReasonError(t *testing.T) {
	// Fake pi binary that emits an assistant error message followed by agent_settled,
	// matching real pi --mode rpc behavior when OAuth refresh or provider quota fails.
	adapter := &PiRPCAdapter{
		Binary: "sh",
		Args: []string{"-c", `read -r _; printf '%s\n' \
'{"type":"response","command":"prompt","success":true}' \
'{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"OAuth refresh failed for google-ai-ultra"}}' \
'{"type":"turn_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"OAuth refresh failed for google-ai-ultra"}}' \
'{"type":"agent_settled","aborted":false}'`},
	}
	res, err := adapter.RunTurn(context.Background(), TurnRequest{UserPrompt: "say ok"}, nil)
	if err == nil || !strings.Contains(err.Error(), "OAuth refresh failed for google-ai-ultra") {
		t.Fatalf("expected pi-rpc OAuth error, got res=%+v err=%v", res, err)
	}
}

func TestPiRPCFailsOnSilentEmptyResponse(t *testing.T) {
	adapter := &PiRPCAdapter{
		Binary: "sh",
		Args:    []string{"-c", `read -r _; printf '%s\n' '{"type":"agent_settled","aborted":false}'`},
	}
	res, err := adapter.RunTurn(context.Background(), TurnRequest{UserPrompt: "say ok"}, nil)
	if err == nil || !strings.Contains(err.Error(), "empty response") {
		t.Fatalf("expected empty response error, got res=%+v err=%v", res, err)
	}
}
