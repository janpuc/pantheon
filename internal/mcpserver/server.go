package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type discoverArgs struct {
	Query      string   `json:"query" jsonschema:"Search query for MCP tools and approved recipes"`
	Namespaces []string `json:"namespaces,omitempty" jsonschema:"Optional list of MCP server namespaces to filter"`
}

type executeArgs struct {
	Code      string `json:"code" jsonschema:"JavaScript or TypeScript code to run inside the QuickJS-WASM isolate"`
	TimeoutMs int    `json:"timeout_ms,omitempty" jsonschema:"Optional execution timeout in milliseconds (default 30000)"`
}

// New creates the internal pantheon-codemode MCP server exposing discover_apis and execute_code.
func New(cm *codemode.Engine) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "pantheon-codemode",
		Version: "0.1.0",
	}, nil)

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "discover_apis",
		Description: "Search connected MCP tool catalogs and crystallized recipes, returning compact TypeScript declarations.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args discoverArgs) (*mcp.CallToolResult, any, error) {
		dts, err := cm.DiscoverAPIs(ctx, args.Query, args.Namespaces)
		if err != nil {
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
			}, nil, nil
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: dts}},
		}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "execute_code",
		Description: "Execute JavaScript/TypeScript inside a QuickJS-WASM sandbox with mcp.<server>.<tool>(args), llm.query, llm.map, artifacts.read/write, recipes.*, and pantheon.* APIs. Inline output is capped at 4 KiB with automatic artifact:// overflow.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args executeArgs) (*mcp.CallToolResult, any, error) {
		res, err := cm.ExecuteCode(ctx, codemode.ExecRequest{
			Code:      args.Code,
			TimeoutMs: args.TimeoutMs,
		})
		if err != nil {
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
			}, nil, nil
		}
		b, _ := json.Marshal(res)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
		}, res, nil
	})

	return srv
}

// HTTPHandler exposes pantheon-codemode over MCP StreamableHTTP for ACP, pi-rpc, and external MCP clients.
func HTTPHandler(cm *codemode.Engine) http.Handler {
	srv := New(cm)
	return mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return srv
	}, &mcp.StreamableHTTPOptions{
		Stateless: true,
	})
}
