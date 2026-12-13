package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/mcpserver"
)

func TestAPIAdapterCodeModeLoop(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "eng.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	cm := codemode.NewEngine(brain.NewEngine(store, "", ""), nil, nil)

	turnCount := 0
	mockGW := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		turnCount++
		w.Header().Set("Content-Type", "application/json")
		if turnCount == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"id":   "call_1",
							"type": "function",
							"function": map[string]any{
								"name":      "execute_code",
								"arguments": `{"code":"return 6 * 7;"}`,
							},
						}},
					},
				}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"role":    "assistant",
					"content": "The answer computed in QuickJS-WASM is 42.",
				},
			}},
		})
	}))
	defer mockGW.Close()

	adapter := NewAPIAdapter(mockGW.URL, "test-key", cm)
	res, err := adapter.RunTurn(ctx, TurnRequest{
		Model:      "test-model",
		UserPrompt: "Compute 6*7",
	}, nil)
	if err != nil {
		t.Fatalf("APIAdapter.RunTurn: %v", err)
	}
	if !strings.Contains(res.Text, "42") || len(res.ToolTraces) != 1 || res.ToolTraces[0].Name != "execute_code" {
		t.Fatalf("unexpected API turn result: %+v", res)
	}
}

func TestPiRPCAdapterWithMockScriptAndMCPParity(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "pi.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	cm := codemode.NewEngine(brain.NewEngine(store, "", ""), nil, nil)
	mcpSrv := httptest.NewServer(mcpserver.HTTPHandler(cm))
	defer mcpSrv.Close()

	baseDir := filepath.Join(tmp, "base-agent")
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		t.Fatalf("mkdir baseDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(baseDir, "auth.json"), []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatalf("write auth.json: %v", err)
	}

	// Create a lightweight mock pi-rpc shell script verifying PI_CODING_AGENT_DIR/mcp.json (exposure=direct) and symlinked auth.json.
	scriptPath := filepath.Join(tmp, "mock-pi.sh")
	script := `#!/bin/sh
if [ ! -f "$PI_CODING_AGENT_DIR/mcp.json" ]; then
  echo '{"type":"error","error":"missing PI_CODING_AGENT_DIR/mcp.json"}'
  exit 0
fi
if ! grep -q '"exposure": "direct"' "$PI_CODING_AGENT_DIR/mcp.json"; then
  echo '{"type":"error","error":"mcp.json missing exposure=direct"}'
  exit 0
fi
if [ ! -L "$PI_CODING_AGENT_DIR/auth.json" ]; then
  echo '{"type":"error","error":"missing symlinked auth.json"}'
  exit 0
fi
read line
echo '{"type":"tool_execution_start","tool_call_id":"t1","tool_name":"execute_code","args":{"code":"return 2+2"}}'
echo '{"type":"tool_execution_end","tool_call_id":"t1","tool_name":"execute_code","args":{"code":"return 2+2"},"result":"{\"result\":4}"}'
echo '{"type":"message_update","delta":"Computed 4 via pantheon-codemode MCP."}'
echo '{"type":"agent_end"}'
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write mock script: %v", err)
	}

	adapter := NewPiRPCAdapter(scriptPath)
	adapter.BaseAgentDir = baseDir
	res, err := adapter.RunTurn(ctx, TurnRequest{
		Model:        "gemini/gemini-4-neon",
		UserPrompt:   "Compute 2+2",
		MCPServerURL: mcpSrv.URL,
	}, nil)
	if err != nil {
		t.Fatalf("PiRPCAdapter.RunTurn: %v", err)
	}
	if !strings.Contains(res.Text, "Computed 4") || len(res.ToolTraces) != 1 || res.ToolTraces[0].Name != "execute_code" {
		t.Fatalf("unexpected pi-rpc result: %+v", res)
	}
}
