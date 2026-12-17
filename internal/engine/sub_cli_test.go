package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/agenttools"
)

func TestResolveSubModel(t *testing.T) {
	cases := []struct {
		in       string
		adapter  string
		provider string
		model    string
	}{
		{"sub/google-ai-ultra/gemini-4-neon", "pi-rpc", "google-ai-ultra", "gemini-4-neon"},
		{"sub/claude/claude-opus-5-5", "claude-cli", "", "claude-opus-5-5"},
		{"sub/codex/gpt-6.3-astra", "codex-cli", "", "gpt-6.3-astra"},
		{"sub/agy/gemini-4-neon", "acp", "", "gemini-4-neon"},
		{"gemini/gemini-4-neon", "", "", "gemini/gemini-4-neon"},
	}
	for _, tc := range cases {
		a, p, m := ResolveSubModel(tc.in)
		if a != tc.adapter || p != tc.provider || m != tc.model {
			t.Errorf("ResolveSubModel(%q) = (%q,%q,%q), want (%q,%q,%q)", tc.in, a, p, m, tc.adapter, tc.provider, tc.model)
		}
	}
}

func TestPiRPCAdapterV110EventsAndProviderSplit(t *testing.T) {
	tmp := t.TempDir()
	baseDir := filepath.Join(tmp, "base-pi")
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	_ = os.WriteFile(filepath.Join(baseDir, "models-store.json"), []byte(`{}`), 0o600)

	script := filepath.Join(tmp, "mock-pi-v110.sh")
	body := `#!/bin/sh
if ! printf '%s' "$*" | grep -q -- "--provider google-ai-ultra --model gemini-4-neon"; then
  echo '{"type":"error","error":"missing provider/model split"}'
  exit 0
fi
if [ ! -e "$PI_CODING_AGENT_DIR/models-store.json" ]; then
  echo '{"type":"error","error":"missing symlinked models-store.json"}'
  exit 0
fi
read line
echo '{"type":"message_end","message":{"role":"toolResult","toolCallId":"c1","toolName":"mcp__pantheon_codemode__execute_code","content":[{"type":"text","text":"{\"result\":42}"}],"isError":false}}'
echo '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"mcp__pantheon_codemode__execute_code","arguments":{"code":"return 6*7;"}}],"usage":{"input":741,"output":131,"cacheRead":100}}}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Answer: "}}'
echo '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"42"}}'
echo '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"Answer: 42"}],"usage":{"input":910,"output":24,"cacheRead":200}}}'
echo '{"type":"agent_end","messages":[{"role":"system","content":""},{"role":"assistant","content":[{"type":"text","text":"Answer: 42"}]}]}'
sleep 5
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	adapter := NewPiRPCAdapter(script)
	adapter.BaseAgentDir = baseDir
	res, err := adapter.RunTurn(context.Background(), TurnRequest{
		Model:        "sub/google-ai-ultra/gemini-4-neon",
		UserPrompt:   "compute 6*7",
		MCPServerURL: "http://pantheon:8080/mcp",
		MCPToken:     "tok",
	}, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Text != "Answer: 42" {
		t.Fatalf("expected 'Answer: 42', got %q", res.Text)
	}
	if res.InputTokens != 1651 || res.CachedTokens != 300 || res.OutputTokens != 155 {
		t.Fatalf("unexpected usage: %+v", res)
	}
	if len(res.ToolTraces) != 1 || res.ToolTraces[0].Name != "mcp__pantheon_codemode__execute_code" {
		t.Fatalf("unexpected traces: %+v", res.ToolTraces)
	}
}

func TestClaudeCLIAdapter(t *testing.T) {
	t.Setenv("PANTHEON_CLAUDE_WARM_STANDBY", "0")
	tmp := t.TempDir()
	script := filepath.Join(tmp, "mock-claude.sh")
	body := `#!/bin/sh
# Ensure -p <prompt> precedes --tools "" and --model strips sub/claude/
if [ "$1" != "-p" ]; then
  echo "expected -p first" >&2
  exit 1
fi
if ! printf '%s' "$*" | grep -q -- "--model claude-opus-5-5"; then
  echo "missing --model claude-opus-5-5" >&2
  exit 1
fi
if ! printf '%s' "$*" | grep -q -- "--allowedTools mcp__pantheon-codemode__discover_apis,mcp__pantheon-codemode__execute_code"; then
  echo "missing allowedTools" >&2
  exit 1
fi
cat <<'JSON'
{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"CLAUDE_CODEMODE_42","usage":{"input_tokens":10,"cache_creation_input_tokens":500,"cache_read_input_tokens":4000,"output_tokens":80}}
JSON
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	adapter := NewClaudeCLIAdapter(script)
	res, err := adapter.RunTurn(context.Background(), TurnRequest{
		Model:        "sub/claude/claude-opus-5-5",
		UserPrompt:   "compute 6*7",
		MCPServerURL: "http://pantheon:8080/mcp",
		MCPToken:     "tok",
	}, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Text != "CLAUDE_CODEMODE_42" || res.Steps != 2 || res.InputTokens != 4510 || res.CachedTokens != 4000 || res.OutputTokens != 80 {
		t.Fatalf("unexpected claude result: %+v", res)
	}
}

func TestCodexCLIAdapter(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, ".codex"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	_ = os.WriteFile(filepath.Join(tmp, ".codex", "auth.json"), []byte(`{"token":"ok"}`), 0o600)

	script := filepath.Join(tmp, "mock-codex.sh")
	body := `#!/bin/sh
if [ ! -f "$CODEX_HOME/config.toml" ]; then
  echo "missing config.toml" >&2
  exit 1
fi
if ! grep -q 'approval_mode = "approve"' "$CODEX_HOME/config.toml"; then
  echo "missing approval_mode in config.toml" >&2
  exit 1
fi
if [ "$PANTHEON_MCP_TOKEN" != "secret-mcp-tok" ]; then
  echo "missing PANTHEON_MCP_TOKEN" >&2
  exit 1
fi
echo '{"type":"thread.started","thread_id":"t1"}'
echo '{"type":"item.completed","item":{"id":"i0","type":"agent_message","text":"Calling codemode...","phase":"commentary"}}'
echo '{"type":"item.completed","item":{"id":"i1","type":"mcp_tool_call","server":"pantheon-codemode","tool":"execute_code","arguments":{"code":"return 6*7;"},"result":{"content":[{"type":"text","text":"{\"result\":42}"}]},"status":"completed"}}'
echo '{"type":"item.completed","item":{"id":"i2","type":"agent_message","text":"CODEX_CODEMODE_42","phase":"final_answer"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":33000,"cached_input_tokens":31000,"output_tokens":95}}'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	adapter := NewCodexCLIAdapter(script, tmp)
	res, err := adapter.RunTurn(context.Background(), TurnRequest{
		Model:        "sub/codex/gpt-6.3-astra",
		UserPrompt:   "compute 6*7",
		MCPServerURL: "http://pantheon:8080/mcp",
		MCPToken:     "secret-mcp-tok",
	}, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if res.Text != "CODEX_CODEMODE_42" || res.InputTokens != 33000 || res.CachedTokens != 31000 || res.OutputTokens != 95 {
		t.Fatalf("unexpected codex result: %+v", res)
	}
	if len(res.ToolTraces) != 1 || !strings.Contains(res.ToolTraces[0].Name, "execute_code") {
		t.Fatalf("unexpected codex traces: %+v", res.ToolTraces)
	}
}

func TestCodexMCPConfigApprovesForgeTools(t *testing.T) {
	cfg := codexMCPConfig(TurnRequest{MCPServerURL: "http://pantheon:8080/mcp/run/01RUN", MCPToken: "tok"})
	for _, tool := range append([]string{"discover_apis", "execute_code"}, agenttools.ToolNames()...) {
		if want := "[mcp_servers.pantheon-codemode.tools." + tool + "]\napproval_mode = \"approve\"\n"; !strings.Contains(cfg, want) {
			t.Errorf("config does not approve %s:\n%s", tool, cfg)
		}
	}
}
