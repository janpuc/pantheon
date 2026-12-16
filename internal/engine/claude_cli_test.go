package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/procgroup"
)

func mockClaudeCLI(t *testing.T, body string) *ClaudeCLIAdapter {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mock-claude.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(StopClaudeStandby)
	return NewClaudeCLIAdapter(path)
}

func TestClaudeCLIStreamsDeltasToolsAndLastContext(t *testing.T) {
	t.Setenv("PANTHEON_CLAUDE_WARM_STANDBY", "0")
	a := mockClaudeCLI(t, `read -r line
printf '%s\n' '{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":20}}}}'
printf '%s\n' '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"","estimated_tokens":7}}}'
printf '%s\n' '{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"tool_use","id":"tool-1","name":"lookup","input":{}}}}'
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool-1","name":"lookup","input":{"key":"demo"}}]}}'
printf '%s\n' '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tool-1","content":[{"type":"text","text":"found"}]}]}}'
printf '%s\n' '{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":30,"cache_read_input_tokens":8,"cache_creation_input_tokens":2}}}}'
printf '%s\n' '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Found "}}}'
while [ ! -f first-delta-seen ]; do sleep 0.02; done
printf '%s\n' '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"it"}}}'
printf '%s\n' '{"type":"assistant","message":{"usage":{"input_tokens":999},"content":[{"type":"text","text":"Found it"}]}}'
printf '%s\n' '{"type":"result","result":"Found it","num_turns":2,"usage":{"input_tokens":50,"cache_read_input_tokens":8,"cache_creation_input_tokens":2,"output_tokens":10}}'
`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	var events []StreamEvent
	res, err := a.RunTurn(ctx, TurnRequest{WorkDir: dir, UserPrompt: "Find it"}, func(e StreamEvent) {
		events = append(events, e)
		if e.Type == "text_delta" && e.Text == "Found " {
			if err := os.WriteFile(filepath.Join(dir, "first-delta-seen"), nil, 0o600); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "Found it" || res.Thinking != "" || res.ContextTokens != 40 || res.InputTokens != 60 || res.Steps != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(res.ToolTraces) != 1 || res.ToolTraces[0].Name != "lookup" || string(res.ToolTraces[0].Arguments) != `{"key":"demo"}` || res.ToolTraces[0].Output != "found" {
		t.Fatalf("unexpected tool traces: %+v", res.ToolTraces)
	}
	var kinds, deltas []string
	for _, ev := range events {
		kinds = append(kinds, ev.Type)
		if ev.Type == "text_delta" {
			deltas = append(deltas, ev.Text)
		}
	}
	if !slices.Equal(kinds, []string{"thought_progress", "tool_start", "tool_start", "tool_result", "text_delta", "text_delta"}) || events[0].Tokens != 7 || !slices.Equal(deltas, []string{"Found ", "it"}) {
		t.Fatalf("unexpected events: %+v", events)
	}
}

func TestClaudeCLIStandbyReuseDeadFallbackAndDisable(t *testing.T) {
	t.Setenv("PANTHEON_CLAUDE_WARM_STANDBY", "1")
	a := mockClaudeCLI(t, `read -r line
printf '%s\n' '{"type":"result","result":"ok"}'
`)
	req := TurnRequest{UserPrompt: "Reply"}
	turn := func(warm bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		res, err := a.RunTurn(ctx, req, nil)
		if err != nil || res.WarmReused != warm || res.Text != "ok" {
			t.Fatalf("want warm=%v, got %+v: %v", warm, res, err)
		}
	}
	standby := func() *claudeProc {
		claudeWarm.mu.Lock()
		defer claudeWarm.mu.Unlock()
		return claudeWarm.standby[a.spec(req).key()]
	}
	turn(false)
	turn(true)
	dead := standby()
	if dead == nil {
		t.Fatal("no replacement standby")
	}
	procgroup.Kill(dead.cmd)
	<-dead.done
	turn(false)
	StopClaudeStandby()
	t.Setenv("PANTHEON_CLAUDE_WARM_STANDBY", "0")
	turn(false)
	turn(false)
	if standby() != nil {
		t.Fatal("created a disabled standby")
	}
}

func TestClaudeCLICancelKillsBlockedInput(t *testing.T) {
	t.Setenv("PANTHEON_CLAUDE_WARM_STANDBY", "0")
	a := mockClaudeCLI(t, "exec sleep 30\n")
	ctx, cancel := context.WithCancel(t.Context())
	timer := time.AfterFunc(100*time.Millisecond, cancel)
	defer timer.Stop()
	defer cancel()
	start := time.Now()
	_, err := a.RunTurn(ctx, TurnRequest{UserPrompt: strings.Repeat("a", 1<<20)}, nil)
	if !errors.Is(err, context.Canceled) || time.Since(start) > 3*time.Second {
		t.Fatalf("cancel did not stop the process: elapsed=%v err=%v", time.Since(start), err)
	}
}

func TestClaudeCLIStopsOnAnOversizedLine(t *testing.T) {
	t.Setenv("PANTHEON_CLAUDE_WARM_STANDBY", "0")
	a := mockClaudeCLI(t, `read -r line
head -c 5242880 /dev/zero | tr '\0' 'a'
printf '\n'
sleep 30
`)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	start := time.Now()
	_, err := a.RunTurn(ctx, TurnRequest{UserPrompt: "Reply"}, nil)
	if err == nil {
		t.Fatal("expected the turn to fail")
	}
	if !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("unexpected error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the runner waited for the oversized line: %v", elapsed)
	}
}
