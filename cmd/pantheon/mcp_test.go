package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/mcpserver"
)

func TestBridgeMCPStdioRoundTrip(t *testing.T) {
	var seenAuth string
	var seenPath string
	wsHandler := mcpserver.WorkspaceHTTPHandler(codemode.NewEngine(nil, nil, nil), nil, "v1.16.0-stdio")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenPath = r.URL.Path
		wsHandler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"cli-test","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	}, "\n") + "\n"

	var out, errOut bytes.Buffer
	if err := bridgeMCPStdio(context.Background(), srv.URL, "secret-tok", "/mcp/workspace", strings.NewReader(input), &out, &errOut); err != nil {
		t.Fatalf("bridgeMCPStdio: %v (stderr=%s)", err, errOut.String())
	}
	if seenAuth != "Bearer secret-tok" || seenPath != "/mcp/workspace" {
		t.Fatalf("unexpected auth=%q path=%q", seenAuth, seenPath)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 JSON-RPC response lines, got %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], `"v1.16.0-stdio"`) || !strings.Contains(lines[1], `"pantheon_status"`) {
		t.Fatalf("unexpected stdio MCP output:\n%s", out.String())
	}
}
