//go:build e2e

package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerHTTPTransport struct {
	token string
	base  http.RoundTripper
}

func (b *bearerHTTPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if b.token != "" {
		clone.Header.Set("Authorization", b.token)
	}
	rt := b.base
	if rt == nil {
		rt = http.DefaultTransport
	}
	return rt.RoundTrip(clone)
}

func callPantheonCodeMode(ctx context.Context, endpoint, authHeader string) (string, string, error) {
	mc := mcp.NewClient(&mcp.Implementation{Name: "parity-subproc", Version: "0.3.0"}, nil)
	sess, err := mc.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           &http.Client{Transport: &bearerHTTPTransport{token: authHeader}},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return "", "", fmt.Errorf("connect mcp: %w", err)
	}
	defer sess.Close()

	dRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "discover_apis",
		Arguments: map[string]any{"query": "llm artifacts"},
	})
	if err != nil || dRes.IsError {
		return "", "", fmt.Errorf("discover_apis failed: err=%v res=%+v", err, dRes)
	}
	eRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "execute_code",
		Arguments: map[string]any{"code": "return { answer: 6 * 7, ok: true };"},
	})
	if err != nil || eRes.IsError {
		return "", "", fmt.Errorf("execute_code failed: err=%v res=%+v", err, eRes)
	}
	return dRes.Content[0].(*mcp.TextContent).Text, eRes.Content[0].(*mcp.TextContent).Text, nil
}

type parityACPAgent struct {
	conn       *acp.AgentSideConnection
	mcpURL     string
	authHeader string
	modelSet   string
}

func (m *parityACPAgent) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}
func (m *parityACPAgent) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber}, nil
}
func (m *parityACPAgent) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, nil
}
func (m *parityACPAgent) Cancel(context.Context, acp.CancelNotification) error { return nil }
func (m *parityACPAgent) CloseSession(context.Context, acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	return acp.CloseSessionResponse{}, nil
}
func (m *parityACPAgent) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, nil
}
func (m *parityACPAgent) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, nil
}
func (m *parityACPAgent) ResumeSession(context.Context, acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	return acp.ResumeSessionResponse{}, nil
}
func (m *parityACPAgent) SetSessionConfigOption(_ context.Context, params acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	if params.ValueId != nil && params.ValueId.ConfigId == "model" {
		m.modelSet = string(params.ValueId.Value)
	}
	return acp.SetSessionConfigOptionResponse{}, nil
}
func (m *parityACPAgent) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, nil
}

func (m *parityACPAgent) NewSession(_ context.Context, params acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	for _, srv := range params.McpServers {
		if srv.Http != nil && srv.Http.Name == "pantheon-codemode" {
			m.mcpURL = srv.Http.Url
			for _, h := range srv.Http.Headers {
				if strings.EqualFold(h.Name, "Authorization") {
					m.authHeader = h.Value
				}
			}
		}
	}
	return acp.NewSessionResponse{SessionId: "sess-parity-1"}, nil
}

func (m *parityACPAgent) Prompt(ctx context.Context, params acp.PromptRequest) (acp.PromptResponse, error) {
	if m.mcpURL == "" {
		return acp.PromptResponse{}, fmt.Errorf("missing pantheon-codemode mcp server")
	}
	// Verify pantheon-codemode permission is allowed once.
	allowPerm, err := m.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
		SessionId: params.SessionId,
		ToolCall:  acp.ToolCallUpdate{ToolCallId: "tc-1", Title: acp.PatchSet("pantheon-codemode: execute_code")},
		Options:   []acp.PermissionOption{{OptionId: "allow_once", Name: "Allow once", Kind: acp.PermissionOptionKindAllowOnce}},
	})
	if err != nil || allowPerm.Outcome.Selected == nil || allowPerm.Outcome.Selected.OptionId != "allow_once" {
		return acp.PromptResponse{}, fmt.Errorf("expected allow_once for pantheon-codemode, got err=%v outcome=%+v", err, allowPerm.Outcome)
	}
	// Verify host shell permission is cancelled.
	denyPerm, err := m.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
		SessionId: params.SessionId,
		ToolCall:  acp.ToolCallUpdate{ToolCallId: "tc-2", Title: acp.PatchSet("host-terminal: rm")},
		Options:   []acp.PermissionOption{{OptionId: "allow_once", Name: "Allow once", Kind: acp.PermissionOptionKindAllowOnce}},
	})
	if err != nil || denyPerm.Outcome.Cancelled == nil {
		return acp.PromptResponse{}, fmt.Errorf("expected cancelled for host-terminal, got err=%v outcome=%+v", err, denyPerm.Outcome)
	}

	dts, execOut, err := callPantheonCodeMode(ctx, m.mcpURL, m.authHeader)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	_ = m.conn.SessionUpdate(ctx, acp.SessionNotification{
		SessionId: params.SessionId,
		Update:    acp.StartToolCall("tc-d1", "discover_apis"),
	})
	_ = m.conn.SessionUpdate(ctx, acp.SessionNotification{
		SessionId: params.SessionId,
		Update:    acp.StartToolCall("tc-e1", "execute_code"),
	})
	_ = m.conn.SessionUpdate(ctx, acp.SessionNotification{
		SessionId: params.SessionId,
		Update:    acp.UpdateAgentMessageText(fmt.Sprintf("ACP grounded parity: model=%s has_llm=%v exec=%s", m.modelSet, strings.Contains(dts, "declare const llm:"), execOut)),
	})
	return acp.PromptResponse{
		StopReason: acp.StopReasonEndTurn,
		Usage:      &acp.Usage{InputTokens: 1200, OutputTokens: 45},
	}, nil
}

// TestHelperMockACPProcess runs inside a subprocess when GO_WANT_MOCK_ACP=1.
func TestHelperMockACPProcess(t *testing.T) {
	if os.Getenv("GO_WANT_MOCK_ACP") != "1" {
		return
	}
	agent := &parityACPAgent{}
	conn := acp.NewAgentSideConnection(agent, os.Stdout, os.Stdin)
	agent.conn = conn
	<-conn.Done()
	os.Exit(0)
}

// TestHelperMockPiRPCProcess runs inside a subprocess when GO_WANT_MOCK_PIRPC=1.
func TestHelperMockPiRPCProcess(t *testing.T) {
	if os.Getenv("GO_WANT_MOCK_PIRPC") != "1" {
		return
	}
	cfgPath := filepath.Join(os.Getenv("PI_CODING_AGENT_DIR"), "mcp.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		fmt.Printf(`{"type":"error","error":%q}`+"\n", err.Error())
		os.Exit(0)
	}
	var cfg struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		fmt.Printf(`{"type":"error","error":%q}`+"\n", err.Error())
		os.Exit(0)
	}
	srv := cfg.MCPServers["pantheon-codemode"]
	sc := bufio.NewScanner(os.Stdin)
	if !sc.Scan() {
		os.Exit(0)
	}
	dts, execOut, err := callPantheonCodeMode(context.Background(), srv.URL, srv.Headers["Authorization"])
	if err != nil {
		fmt.Printf(`{"type":"error","error":%q}`+"\n", err.Error())
		os.Exit(0)
	}
	writeEv := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}
	writeEv(map[string]any{"type": "tool_execution_start", "tool_call_id": "d1", "tool_name": "discover_apis", "args": map[string]any{"query": "llm artifacts"}})
	writeEv(map[string]any{"type": "tool_execution_end", "tool_call_id": "d1", "tool_name": "discover_apis", "args": map[string]any{"query": "llm artifacts"}, "result": dts})
	writeEv(map[string]any{"type": "tool_execution_start", "tool_call_id": "e1", "tool_name": "execute_code", "args": map[string]any{"code": "return { answer: 6 * 7, ok: true };"}})
	writeEv(map[string]any{"type": "tool_execution_end", "tool_call_id": "e1", "tool_name": "execute_code", "args": map[string]any{"code": "return { answer: 6 * 7, ok: true };"}, "result": execOut})
	writeEv(map[string]any{"type": "message_update", "delta": fmt.Sprintf("PiRPC grounded parity: has_llm=%v exec=%s", strings.Contains(dts, "declare const llm:"), execOut)})
	writeEv(map[string]any{"type": "agent_end"})
	os.Exit(0)
}

// TestFullMCPParityDiscoverAndExecute verifies that real mock pi-rpc and mock ACP subprocesses
// connect over StreamableHTTP MCP to an authenticated pantheon-codemode server, invoke
// discover_apis and execute_code in QuickJS-WASM, and return grounded answers.
func TestFullMCPParityDiscoverAndExecute(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "parity.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	cm := codemode.NewEngine(brain.NewEngine(store, "", ""), nil, nil)
	const expectedToken = "parity-secret-token"
	baseHandler := mcpserver.HTTPHandler(cm)
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+expectedToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		baseHandler.ServeHTTP(w, r)
	}))
	defer mcpSrv.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	// 1. Mock pi-rpc subprocess reading generated PI_CODING_AGENT_DIR/mcp.json and calling real MCP.
	piWrapper := filepath.Join(tmp, "mock-pi.sh")
	piScript := fmt.Sprintf("#!/bin/sh\nGO_WANT_MOCK_PIRPC=1 exec %q -test.run=^TestHelperMockPiRPCProcess$\n", exe)
	if err := os.WriteFile(piWrapper, []byte(piScript), 0o755); err != nil {
		t.Fatalf("write mock-pi.sh: %v", err)
	}
	piAdapter := NewPiRPCAdapter(piWrapper)
	piRes, err := piAdapter.RunTurn(ctx, TurnRequest{
		Model:        "gemini/gemini-4-neon",
		UserPrompt:   "Discover APIs and compute 6*7",
		MCPServerURL: mcpSrv.URL,
		MCPToken:     expectedToken,
	}, nil)
	if err != nil {
		t.Fatalf("PiRPCAdapter.RunTurn: %v", err)
	}
	if len(piRes.ToolTraces) != 2 || !strings.Contains(piRes.Text, `"answer":42`) || !strings.Contains(piRes.Text, "has_llm=true") {
		raw, _ := json.Marshal(piRes)
		t.Fatalf("unexpected pi-rpc parity result: %s", raw)
	}

	// 2. Mock ACP subprocess receiving mcpServers via session/new, checking RequestPermission, and calling real MCP.
	acpWrapper := filepath.Join(tmp, "mock-acp.sh")
	acpScript := fmt.Sprintf("#!/bin/sh\nGO_WANT_MOCK_ACP=1 exec %q -test.run=^TestHelperMockACPProcess$\n", exe)
	if err := os.WriteFile(acpWrapper, []byte(acpScript), 0o755); err != nil {
		t.Fatalf("write mock-acp.sh: %v", err)
	}
	acpAdapter := NewACPAdapter(acpWrapper)
	acpRes, err := acpAdapter.RunTurn(ctx, TurnRequest{
		Model:        "sub/agy/gemini-4-neon",
		UserPrompt:   "Discover APIs and compute 6*7",
		MCPServerURL: mcpSrv.URL,
		MCPToken:     expectedToken,
	}, nil)
	if err != nil {
		t.Fatalf("ACPAdapter.RunTurn: %v", err)
	}
	if len(acpRes.ToolTraces) != 2 || !strings.Contains(acpRes.Text, `"answer":42`) || !strings.Contains(acpRes.Text, "model=gemini-4-neon") || acpRes.InputTokens != 1200 || acpRes.OutputTokens != 45 {
		raw, _ := json.Marshal(acpRes)
		t.Fatalf("unexpected acp parity result: %s", raw)
	}
}
