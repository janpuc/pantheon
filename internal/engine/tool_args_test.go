package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

func TestACPToolCallDropsHarnessOnlyArguments(t *testing.T) {
	var events []StreamEvent
	client := &acpTurnClient{onEvent: func(ev StreamEvent) { events = append(events, ev) }}
	raw := json.RawMessage(`{"CommandLine":"grep -rn foo .","WaitMsBeforeAsync":5000,"NotificationTimeoutSeconds":30,"toolSummary":"Search discovered APIs"}`)
	if err := client.SessionUpdate(context.Background(), acp.SessionNotification{Update: acp.SessionUpdate{
		ToolCall: &acp.SessionUpdateToolCall{ToolCallId: "call-1", Title: "grep -rn foo .", RawInput: raw, Status: acp.ToolCallStatusInProgress},
	}}); err != nil {
		t.Fatalf("SessionUpdate: %v", err)
	}
	if len(client.traces) != 1 {
		t.Fatalf("expected one trace, got %d", len(client.traces))
	}
	var args map[string]any
	if err := json.Unmarshal(client.traces[0].Arguments, &args); err != nil {
		t.Fatalf("arguments are not an object: %v", err)
	}
	for _, key := range []string{"WaitMsBeforeAsync", "NotificationTimeoutSeconds"} {
		if _, ok := args[key]; ok {
			t.Errorf("harness key %s stayed in the trace arguments %s", key, client.traces[0].Arguments)
		}
	}
	if args["CommandLine"] != "grep -rn foo ." || args["toolSummary"] != "Search discovered APIs" {
		t.Errorf("meaningful arguments were lost: %s", client.traces[0].Arguments)
	}
	if len(events) == 0 || events[0].Type != "tool_start" || strings.Contains(events[0].ToolArgs, "WaitMsBeforeAsync") {
		t.Errorf("tool_start should carry the cleaned arguments, got %+v", events)
	}
}

func TestStripHarnessToolArgsKeepsOtherShapes(t *testing.T) {
	for _, raw := range []string{`{"code":"return 1"}`, `["a"]`, `"text"`, ``} {
		if got := string(stripHarnessToolArgs(json.RawMessage(raw))); got != raw {
			t.Errorf("stripHarnessToolArgs(%q) = %q, want it unchanged", raw, got)
		}
	}
	if !IsHarnessToolArgKey("waitmsbeforeasync") || IsHarnessToolArgKey("CommandLine") {
		t.Errorf("IsHarnessToolArgKey should match harness keys case insensitively and nothing else")
	}
}
