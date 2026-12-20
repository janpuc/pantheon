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
		Args:   []string{"-c", `read -r _; printf '%s\n' '{"type":"agent_settled","aborted":false}'`},
	}
	res, err := adapter.RunTurn(context.Background(), TurnRequest{UserPrompt: "say ok"}, nil)
	if err == nil || !strings.Contains(err.Error(), "empty response") {
		t.Fatalf("expected empty response error, got res=%+v err=%v", res, err)
	}
}

func TestPiRPCResponseContentCounts(t *testing.T) {
	for _, tc := range []struct {
		name    string
		events  string
		wantErr bool
		text    string
		thought string
	}{
		{
			name:    "thinking only is a response",
			events:  `{"type":"turn_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"weighing options"}]}}` + "\n" + `{"type":"agent_settled","aborted":false}`,
			thought: "weighing options",
		},
		{
			name:   "text only is a response",
			events: `{"type":"message_update","text":"done"}` + "\n" + `{"type":"agent_settled","aborted":false}`,
			text:   "done",
		},
		{
			name:    "fully empty is still rejected",
			events:  `{"type":"agent_settled","aborted":false}`,
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := &PiRPCAdapter{
				Binary: "sh",
				Args:   []string{"-c", `read -r _; printf '%s\n' ` + shellSingleQuote(tc.events)},
			}
			res, err := adapter.RunTurn(context.Background(), TurnRequest{UserPrompt: "say ok"}, nil)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "empty response") {
					t.Fatalf("expected empty response error, got res=%+v err=%v", res, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Text != tc.text || res.Thinking != tc.thought {
				t.Fatalf("got text %q thinking %q, want text %q thinking %q", res.Text, res.Thinking, tc.text, tc.thought)
			}
		})
	}
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
