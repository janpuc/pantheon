//go:build e2e

package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestACPWarmDaemonReuseAndCrashRecovery(t *testing.T) {
	tmp := t.TempDir()
	initCountFile := filepath.Join(tmp, "init-count.txt")
	pidFile := filepath.Join(tmp, "pid.txt")
	script := filepath.Join(tmp, "mock-warm-acp.sh")

	// Mock persistent ACP stdio JSON-RPC server supporting multiple turns per process and simulated crash.
	body := `#!/bin/sh
printf '%s\n' "$$" > "` + pidFile + `"
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      echo "init" >> "` + initCountFile + `"
      printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1,"agentCapabilities":{}}}\n' "$id"
      ;;
    *'"method":"session/new"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"sessionId":"sess-%s"}}\n' "$id" "$$"
      ;;
    *'"method":"session/set_config_option"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id"
      ;;
    *'"method":"session/prompt"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"sess-%s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"pid=%s"}}}}\n' "$$" "$$"
      printf '{"jsonrpc":"2.0","id":%s,"result":{"stopReason":"end_turn"}}\n' "$id"
      ;;
  esac
done
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write mock acp: %v", err)
	}

	adapter := NewACPAdapter(script)
	defer adapter.Close()

	ctx := context.Background()
	res1, err := adapter.RunTurn(ctx, TurnRequest{UserPrompt: "turn 1"}, nil)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	res2, err := adapter.RunTurn(ctx, TurnRequest{UserPrompt: "turn 2"}, nil)
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if res1.Text == "" || res1.Text != res2.Text {
		t.Fatalf("expected warm daemon reuse across turns (same PID), got turn1=%q turn2=%q", res1.Text, res2.Text)
	}
	initBytes, _ := os.ReadFile(initCountFile)
	initCount := len(strings.Fields(string(initBytes)))
	if initCount != 1 {
		t.Fatalf("expected strictly 1 initialize call across 2 warm turns, got %d", initCount)
	}

	// Simulate daemon crash while idle: kill PID externally and confirm Turn 3 respawns cleanly.
	pidBytes, _ := os.ReadFile(pidFile)
	oldPID, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil || oldPID <= 0 {
		t.Fatalf("invalid pid %q: %v", string(pidBytes), err)
	}
	if proc, perr := os.FindProcess(oldPID); perr == nil {
		_ = proc.Kill()
	}
	time.Sleep(80 * time.Millisecond)

	res3, err := adapter.RunTurn(ctx, TurnRequest{UserPrompt: "turn 3 after crash"}, nil)
	if err != nil {
		t.Fatalf("turn 3 after crash: %v", err)
	}
	if res3.Text == "" || res3.Text == res1.Text {
		t.Fatalf("expected fresh respawned PID after crash, got old=%q new=%q", res1.Text, res3.Text)
	}
}

func TestRemoteSubAdapterNoHard300sTimeoutAndIdlePingKeepalive(t *testing.T) {
	// 1. Default adapter has Timeout == 0 (no 300s wall-clock guillotine).
	def := NewRemoteSubAdapter("acp", "http://127.0.0.1:9090", "", "")
	if def.HTTPClient.Timeout != 0 {
		t.Fatalf("expected RemoteSubAdapter HTTPClient.Timeout == 0, got %s", def.HTTPClient.Timeout)
	}

	// 2. Keepalive pings reset IdleReadTimeout so long active turns survive beyond IdleReadTimeout.
	pingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		for i := 0; i < 4; i++ {
			time.Sleep(35 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(RemoteSubStreamEvent{Type: "ping"})
			if fl != nil {
				fl.Flush()
			}
		}
		_ = json.NewEncoder(w).Encode(RemoteSubStreamEvent{
			Type:   "result",
			Result: &TurnResult{Engine: "acp", Text: "survived long turn"},
		})
		if fl != nil {
			fl.Flush()
		}
	}))
	defer pingSrv.Close()

	adapter := NewRemoteSubAdapter("acp", pingSrv.URL, "", "")
	adapter.IdleReadTimeout = 90 * time.Millisecond
	adapter.RetryBackoffs = []time.Duration{}
	res, err := adapter.RunTurn(context.Background(), TurnRequest{UserPrompt: "long task"}, func(StreamEvent) {})
	if err != nil {
		t.Fatalf("expected ping keepalives to keep stream alive past IdleReadTimeout, got err=%v", err)
	}
	if res.Text != "survived long turn" {
		t.Fatalf("unexpected reply: %q", res.Text)
	}

	// 3. Truly stalled stream with zero bytes/pings trips IdleReadTimeout cleanly.
	hangDone := make(chan struct{})
	hangSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		select {
		case <-hangDone:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(hangDone)
		hangSrv.Close()
	}()

	hangAdapter := NewRemoteSubAdapter("acp", hangSrv.URL, "", "")
	hangAdapter.IdleReadTimeout = 80 * time.Millisecond
	hangAdapter.RetryBackoffs = []time.Duration{}
	_, err = hangAdapter.RunTurn(context.Background(), TurnRequest{UserPrompt: "hung"}, func(StreamEvent) {})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "timed out") {
		t.Fatalf("expected idle timeout error on stalled stream, got %v", err)
	}
}

func TestAPIAdapterNoHard240sTimeoutAndIdleStreamDeadline(t *testing.T) {
	def := NewAPIAdapter("http://127.0.0.1:9090", "", nil)
	if def.HTTPClient.Timeout != 0 {
		t.Fatalf("expected APIAdapter HTTPClient.Timeout == 0, got %s", def.HTTPClient.Timeout)
	}

	hangDone := make(chan struct{})
	hangSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		select {
		case <-hangDone:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(hangDone)
		hangSrv.Close()
	}()

	api := NewAPIAdapter(hangSrv.URL, "", nil)
	api.IdleReadTimeout = 80 * time.Millisecond
	api.RetryBackoffs = []time.Duration{}
	_, err := api.RunTurn(context.Background(), TurnRequest{Model: "demo", UserPrompt: "hung"}, func(StreamEvent) {})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "idle timeout") {
		t.Fatalf("expected SSE idle timeout error on stalled stream, got %v", err)
	}
}
