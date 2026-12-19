package engine

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"path/filepath"

	acp "github.com/coder/acp-go-sdk"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mockACPAgent implements acp.Agent and actually calls the attached pantheon-codemode MCP server!
type mockACPAgent struct {
	conn   *acp.AgentSideConnection
	mcpURL string
}

func (m *mockACPAgent) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}
func (m *mockACPAgent) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber}, nil
}
func (m *mockACPAgent) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, nil
}
func (m *mockACPAgent) Cancel(context.Context, acp.CancelNotification) error { return nil }
func (m *mockACPAgent) CloseSession(context.Context, acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	return acp.CloseSessionResponse{}, nil
}
func (m *mockACPAgent) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, nil
}
func (m *mockACPAgent) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, nil
}
func (m *mockACPAgent) ResumeSession(context.Context, acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	return acp.ResumeSessionResponse{}, nil
}
func (m *mockACPAgent) SetSessionConfigOption(context.Context, acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	return acp.SetSessionConfigOptionResponse{}, nil
}
func (m *mockACPAgent) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, nil
}
func (m *mockACPAgent) NewSession(_ context.Context, params acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	for _, srv := range params.McpServers {
		if srv.Http != nil && srv.Http.Name == "pantheon-codemode" {
			m.mcpURL = srv.Http.Url
		}
	}
	return acp.NewSessionResponse{SessionId: "sess-1"}, nil
}
func (m *mockACPAgent) Prompt(ctx context.Context, params acp.PromptRequest) (acp.PromptResponse, error) {
	// Call the attached pantheon-codemode MCP server just like an official ACP CLI would.
	mc := mcp.NewClient(&mcp.Implementation{Name: "mock-acp-cli", Version: "0.1.0"}, nil)
	sess, err := mc.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             m.mcpURL,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	defer sess.Close()

	callRes, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      "execute_code",
		Arguments: map[string]any{"code": "return 21 * 2;"},
	})
	if err != nil {
		return acp.PromptResponse{}, err
	}
	var payload string
	if len(callRes.Content) > 0 {
		if tc, ok := callRes.Content[0].(*mcp.TextContent); ok {
			payload = tc.Text
		}
	}
	_ = m.conn.SessionUpdate(ctx, acp.SessionNotification{
		SessionId: params.SessionId,
		Update:    acp.StartToolCall("tc-1", "execute_code"),
	})
	_ = m.conn.SessionUpdate(ctx, acp.SessionNotification{
		SessionId: params.SessionId,
		Update:    acp.UpdateAgentMessageText("ACP MCP result: " + payload),
	})
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func TestACPProtocolWithPantheonCodeModeMCP(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "acp.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	cm := codemode.NewEngine(brain.NewEngine(store, "", ""), nil, nil)
	mcpSrv := httptest.NewServer(mcpserver.HTTPHandler(cm))
	defer mcpSrv.Close()

	// Wire in-memory pipes between ClientSideConnection and AgentSideConnection.
	c2aR, c2aW := io.Pipe()
	a2cR, a2cW := io.Pipe()
	defer c2aR.Close()
	defer c2aW.Close()
	defer a2cR.Close()
	defer a2cW.Close()

	agent := &mockACPAgent{}
	agentConn := acp.NewAgentSideConnection(agent, a2cW, c2aR)
	agent.conn = agentConn

	client := &acpTurnClient{}
	clientConn := acp.NewClientSideConnection(client, c2aW, a2cR)

	if _, err := clientConn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}); err != nil {
		t.Fatalf("ACP initialize: %v", err)
	}
	sess, err := clientConn.NewSession(ctx, acp.NewSessionRequest{
		Cwd: "/tmp",
		McpServers: []acp.McpServer{{
			Http: &acp.McpServerHttpInline{
				Name:    "pantheon-codemode",
				Type:    "http",
				Url:     mcpSrv.URL,
				Headers: []acp.HttpHeader{},
			},
		}},
	})
	if err != nil {
		t.Fatalf("ACP NewSession: %v", err)
	}
	if _, err := clientConn.Prompt(ctx, acp.PromptRequest{
		SessionId: sess.SessionId,
		Prompt:    []acp.ContentBlock{acp.TextBlock("compute 21*2")},
	}); err != nil {
		t.Fatalf("ACP Prompt: %v", err)
	}

	got := client.text.String()
	if !strings.Contains(got, `"result":42`) {
		raw, _ := json.Marshal(client.traces)
		t.Fatalf("expected MCP QuickJS result 42 in ACP output, got %q (traces=%s)", got, raw)
	}
}

func TestACPRequestPermissionAllowsForgeToolsOnRunMCP(t *testing.T) {
	ctx := context.Background()
	opts := []acp.PermissionOption{{OptionId: "allow_once", Name: "Allow once", Kind: acp.PermissionOptionKindAllowOnce}}
	allowed := func(c *acpTurnClient, title string) bool {
		t.Helper()
		resp, err := c.RequestPermission(ctx, acp.RequestPermissionRequest{ToolCall: acp.ToolCallUpdate{ToolCallId: "tc", Title: acp.PatchSet(title)}, Options: opts})
		if err != nil {
			t.Fatal(err)
		}
		return resp.Outcome.Selected != nil
	}
	if !carriesRunMCP(TurnRequest{MCPServerURL: "http://pantheon:8080/mcp/run/01RUN"}) || carriesRunMCP(TurnRequest{MCPServerURL: "http://pantheon:8080/mcp"}) {
		t.Fatal("carriesRunMCP did not detect the run MCP path")
	}
	run := &acpTurnClient{forgeTools: true}
	chat := &acpTurnClient{}
	for _, title := range []string{"read_file", "edit_file", "run", "mcp__forge__write_file", "forge: run_sensors", "git_diff (forge MCP Server)", "finish"} {
		if !allowed(run, title) {
			t.Errorf("run MCP turn denied %q", title)
		}
		if allowed(chat, title) {
			t.Errorf("turn without run MCP allowed %q", title)
		}
	}
	for _, title := range []string{"npm run", "Run shell command", "run_shell_command", "host-terminal: rm", "rerun"} {
		if allowed(run, title) {
			t.Errorf("run MCP turn allowed %q", title)
		}
	}
	if !allowed(chat, "pantheon-codemode: execute_code") {
		t.Error("Code Mode tool was denied")
	}
}
