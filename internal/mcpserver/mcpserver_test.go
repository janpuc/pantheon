package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
)

type fakeWorkspaceBackend struct{}

func (f *fakeWorkspaceBackend) Status(context.Context) (any, error) {
	return map[string]any{"version": "v1.16.0-test", "project_count": 2, "inbox_open_count": 1}, nil
}
func (f *fakeWorkspaceBackend) ListProjects(context.Context) ([]brain.Project, error) {
	return []brain.Project{{ID: "demo", Name: "Demo", Stage: brain.StageBuilding}}, nil
}
func (f *fakeWorkspaceBackend) GetProject(_ context.Context, id string) (any, error) {
	return map[string]any{"project": brain.Project{ID: id, Name: "Demo"}}, nil
}
func (f *fakeWorkspaceBackend) Recall(_ context.Context, scope, query string, limit int) ([]brain.Claim, error) {
	return []brain.Claim{{ID: "c1", Scope: scope, Statement: "recalled: " + query}}, nil
}
func (f *fakeWorkspaceBackend) Retain(_ context.Context, scope, layer, stmt string, conf float64) (*brain.Claim, error) {
	return &brain.Claim{ID: "c2", Scope: scope, Layer: brain.ClaimLayer(layer), Statement: stmt, Confidence: conf}, nil
}
func (f *fakeWorkspaceBackend) Spark(_ context.Context, pid, title, idea string, build bool, repo string) (any, error) {
	return map[string]any{"project_id": pid, "title": title, "idea": idea, "build": build, "repo": repo}, nil
}
func (f *fakeWorkspaceBackend) ListInbox(context.Context) ([]brain.Task, error) {
	return []brain.Task{{ID: "t1", ProjectID: "demo", Title: "Approve PR"}}, nil
}
func (f *fakeWorkspaceBackend) InspectInboxCard(_ context.Context, taskID string) (any, error) {
	return map[string]any{"task": brain.Task{ID: taskID, Title: "Approve PR"}}, nil
}
func (f *fakeWorkspaceBackend) SteerRun(_ context.Context, runID, message string) (any, error) {
	return map[string]any{"run_id": runID, "message": message}, nil
}
func (f *fakeWorkspaceBackend) Ask(_ context.Context, pid, q, model string) (any, error) {
	return map[string]any{"project_id": pid, "answer": "echo: " + q, "model": model}, nil
}

var fakePNGBytes = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d}

func (f *fakeWorkspaceBackend) ReadArtifact(_ context.Context, artifactID string) (*brain.Artifact, []byte, error) {
	return &brain.Artifact{
		ID:          "artifact://" + artifactID,
		Filename:    "sample.png",
		ContentType: "image/png",
		SizeBytes:   int64(len(fakePNGBytes)),
		DownloadURL: "/api/v1/artifacts/" + artifactID + "/download",
	}, fakePNGBytes, nil
}

func callMCPJSONRPC(t *testing.T, h http.Handler, payload map[string]any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("MCP HTTP %d: %s", rec.Code, rec.Body.String())
	}
	raw := strings.TrimSpace(rec.Body.String())
	// Handle StreamableHTTP SSE framing if returned.
	if strings.Contains(strings.ToLower(rec.Header().Get("Content-Type")), "text/event-stream") {
		for _, line := range strings.Split(raw, "\n") {
			if strings.HasPrefix(line, "data:") {
				raw = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				break
			}
		}
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode MCP response %q: %v", raw, err)
	}
	return out
}

func TestCodeModeAndWorkspaceMCPServers(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "mcp.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	cm := codemode.NewEngine(brain.NewEngine(store, "", ""), nil, nil)

	// 1. Internal /mcp server reports real build version and strictly 2 tools.
	cmHandler := HTTPHandler(cm, "v1.16.0-test")
	initResp := callMCPJSONRPC(t, cmHandler, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test", "version": "1.0"},
		},
	})
	resObj, _ := initResp["result"].(map[string]any)
	srvInfo, _ := resObj["serverInfo"].(map[string]any)
	if srvInfo["version"] != "v1.16.0-test" {
		t.Fatalf("expected real serverInfo.version 'v1.16.0-test', got %+v", srvInfo)
	}

	listResp := callMCPJSONRPC(t, cmHandler, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/list",
	})
	tools := listResp["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("expected strictly 2 tools on /mcp, got %d", len(tools))
	}

	// 2. External /mcp/workspace server exposes all 10 typed tools + real build version.
	wsHandler := WorkspaceHTTPHandler(cm, &fakeWorkspaceBackend{}, "v1.16.0-test")
	wsInit := callMCPJSONRPC(t, wsHandler, map[string]any{
		"jsonrpc": "2.0",
		"id":      10,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test", "version": "1.0"},
		},
	})
	wsSrvInfo := wsInit["result"].(map[string]any)["serverInfo"].(map[string]any)
	if wsSrvInfo["name"] != "pantheon-workspace" || wsSrvInfo["version"] != "v1.16.0-test" {
		t.Fatalf("unexpected workspace serverInfo: %+v", wsSrvInfo)
	}

	wsList := callMCPJSONRPC(t, wsHandler, map[string]any{
		"jsonrpc": "2.0",
		"id":      11,
		"method":  "tools/list",
	})
	wsTools := wsList["result"].(map[string]any)["tools"].([]any)
	if len(wsTools) != 11 {
		t.Fatalf("expected 11 tools on /mcp/workspace, got %d", len(wsTools))
	}
	names := map[string]bool{}
	for _, raw := range wsTools {
		names[raw.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{
		"pantheon_status", "pantheon_projects", "pantheon_recall", "pantheon_retain",
		"pantheon_spark", "pantheon_inbox", "pantheon_steer", "pantheon_ask", "pantheon_read_artifact",
		"discover_apis", "execute_code",
	} {
		if !names[want] {
			t.Fatalf("missing tool %q on /mcp/workspace (got %+v)", want, names)
		}
	}

	// Call pantheon_status and pantheon_ask live through /mcp/workspace.
	statusCall := callMCPJSONRPC(t, wsHandler, map[string]any{
		"jsonrpc": "2.0",
		"id":      12,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "pantheon_status",
			"arguments": map[string]any{},
		},
	})
	statusText := statusCall["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(statusText, `"project_count":2`) {
		t.Fatalf("unexpected pantheon_status payload: %s", statusText)
	}

	askCall := callMCPJSONRPC(t, wsHandler, map[string]any{
		"jsonrpc": "2.0",
		"id":      13,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "pantheon_ask",
			"arguments": map[string]any{"question": "how is health?"},
		},
	})
	askText := askCall["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(askText, "echo: how is health?") {
		t.Fatalf("unexpected pantheon_ask payload: %s", askText)
	}

	// Verify pantheon_read_artifact returns native MCP ImageContent alongside metadata for image/* artifacts.
	imgCall := callMCPJSONRPC(t, wsHandler, map[string]any{
		"jsonrpc": "2.0",
		"id":      14,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "pantheon_read_artifact",
			"arguments": map[string]any{"artifact_id": "artifact://01IMG"},
		},
	})
	contentBlocks := imgCall["result"].(map[string]any)["content"].([]any)
	if len(contentBlocks) != 2 {
		t.Fatalf("expected 2 content blocks (metadata text + native image), got %+v", contentBlocks)
	}
	metaBlk := contentBlocks[0].(map[string]any)
	imgBlk := contentBlocks[1].(map[string]any)
	if !strings.Contains(metaBlk["text"].(string), `"image_attached":true`) {
		t.Fatalf("expected image_attached metadata block, got %+v", metaBlk)
	}
	if imgBlk["type"] != "image" || imgBlk["mimeType"] != "image/png" {
		t.Fatalf("expected native MCP ImageContent block, got %+v", imgBlk)
	}
	decodedImg, derr := base64.StdEncoding.DecodeString(imgBlk["data"].(string))
	if derr != nil || !bytes.Equal(decodedImg, fakePNGBytes) {
		t.Fatalf("expected ImageContent data to decode back to exact PNG bytes, err=%v got=%x", derr, decodedImg)
	}
}
