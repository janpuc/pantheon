//go:build e2e

package engine

import (
	"context"
	"encoding/json"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

func TestACPTurnClientToolCallAndUpdateLifecycle(t *testing.T) {
	ctx := context.Background()
	var events []StreamEvent
	client := &acpTurnClient{
		onEvent: func(ev StreamEvent) {
			events = append(events, ev)
		},
	}

	// 1. Initial ToolCall with RawInput creates trace and emits tool_start with ToolCallID + ToolArgs.
	callID := acp.ToolCallId("call-1")
	rawArgs := json.RawMessage(`{"code":"return mcp.flux.status();"}`)
	if err := client.SessionUpdate(ctx, acp.SessionNotification{
		Update: acp.SessionUpdate{
			ToolCall: &acp.SessionUpdateToolCall{
				ToolCallId: callID,
				Title:      "execute_code",
				RawInput:   rawArgs,
				Status:     acp.ToolCallStatusInProgress,
			},
		},
	}); err != nil {
		t.Fatalf("SessionUpdate ToolCall: %v", err)
	}

	// 2. Duplicate ToolCall with same ToolCallId updates in-place without adding a second trace.
	if err := client.SessionUpdate(ctx, acp.SessionNotification{
		Update: acp.SessionUpdate{
			ToolCall: &acp.SessionUpdateToolCall{
				ToolCallId: callID,
				Title:      "execute_code",
				RawInput:   rawArgs,
				Status:     acp.ToolCallStatusInProgress,
			},
		},
	}); err != nil {
		t.Fatalf("duplicate SessionUpdate ToolCall: %v", err)
	}
	if len(client.traces) != 1 {
		t.Fatalf("expected 1 deduplicated trace, got %d", len(client.traces))
	}

	// 3. ToolCallUpdate with refined RawInput updates args in-place and emits updated tool_start.
	refinedArgs := json.RawMessage(`{"code":"return local.readFile('go.mod');"}`)
	if err := client.SessionUpdate(ctx, acp.SessionNotification{
		Update: acp.SessionUpdate{
			ToolCallUpdate: &acp.SessionToolCallUpdate{
				ToolCallId: callID,
				RawInput:   acp.PatchSet(refinedArgs),
				Status:     acp.PatchSet(acp.ToolCallStatusInProgress),
			},
		},
	}); err != nil {
		t.Fatalf("SessionUpdate ToolCallUpdate in_progress: %v", err)
	}

	// 4. ToolCallUpdate with completed status + RawOutput sets Output, DurationMs, and emits tool_result once.
	rawOut := json.RawMessage(`"module github.com/janpuc/pantheon"`)
	if err := client.SessionUpdate(ctx, acp.SessionNotification{
		Update: acp.SessionUpdate{
			ToolCallUpdate: &acp.SessionToolCallUpdate{
				ToolCallId: callID,
				Status:     acp.PatchSet(acp.ToolCallStatusCompleted),
				RawOutput:  acp.PatchSet(rawOut),
			},
		},
	}); err != nil {
		t.Fatalf("SessionUpdate ToolCallUpdate completed: %v", err)
	}

	// Repeated completed notification must NOT emit duplicate tool_result.
	if err := client.SessionUpdate(ctx, acp.SessionNotification{
		Update: acp.SessionUpdate{
			ToolCallUpdate: &acp.SessionToolCallUpdate{
				ToolCallId: callID,
				Status:     acp.PatchSet(acp.ToolCallStatusCompleted),
				RawOutput:  acp.PatchSet(rawOut),
			},
		},
	}); err != nil {
		t.Fatalf("repeat completed SessionUpdate: %v", err)
	}

	if len(client.traces) != 1 {
		t.Fatalf("expected still 1 trace after updates, got %d", len(client.traces))
	}
	tr := client.traces[0]
	if tr.ToolCallID != "call-1" || string(tr.Arguments) != string(refinedArgs) {
		t.Fatalf("unexpected trace args/id: %+v", tr)
	}
	if tr.Output != "module github.com/janpuc/pantheon" || tr.DurationMs <= 0 {
		t.Fatalf("expected completed trace output and positive duration, got %+v", tr)
	}

	var startCount, resultCount int
	var lastResult StreamEvent
	for _, ev := range events {
		if ev.Type == "tool_start" {
			startCount++
		}
		if ev.Type == "tool_result" {
			resultCount++
			lastResult = ev
		}
	}
	if startCount != 2 || resultCount != 1 {
		t.Fatalf("expected 2 tool_start (initial + refined args) and 1 tool_result, got start=%d result=%d events=%+v", startCount, resultCount, events)
	}
	if lastResult.ToolCallID != "call-1" || lastResult.ToolResult != "module github.com/janpuc/pantheon" {
		t.Fatalf("unexpected tool_result event: %+v", lastResult)
	}
}
