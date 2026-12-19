package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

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

func resolveServerVersion(version ...string) string {
	for _, v := range version {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return "dev"
}

func textToolResult(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: isError,
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}
}

func jsonToolResult(v any, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return textToolResult(sanitizeMCPError(err), true), nil, nil
	}
	b, merr := json.Marshal(v)
	if merr != nil {
		return textToolResult(merr.Error(), true), nil, nil
	}
	return textToolResult(string(b), false), v, nil
}

func registerTool[Args any](srv *mcp.Server, name, desc string, fn func(context.Context, Args) (any, error)) {
	mcp.AddTool(srv, &mcp.Tool{Name: name, Description: desc},
		func(ctx context.Context, _ *mcp.CallToolRequest, args Args) (*mcp.CallToolResult, any, error) {
			res, err := fn(ctx, args)
			if r, ok := res.(*mcp.CallToolResult); ok && err == nil {
				return r, nil, nil
			}
			return jsonToolResult(res, err)
		})
}

func statelessHTTPHandler(srv *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return srv
	}, &mcp.StreamableHTTPOptions{Stateless: true})
}

func registerCodeModeTools(srv *mcp.Server, cm *codemode.Engine) {
	registerTool(srv, "discover_apis",
		"Search connected MCP tool catalogs and crystallized recipes, returning compact TypeScript declarations.",
		func(ctx context.Context, args discoverArgs) (any, error) {
			if cm == nil {
				return nil, fmt.Errorf("code mode engine not configured")
			}
			dts, err := cm.DiscoverAPIs(ctx, args.Query, args.Namespaces)
			if err != nil {
				return textToolResult(codemode.LimitModelToolResult(sanitizeMCPError(err)), true), nil
			}
			return textToolResult(dts, false), nil
		})

	registerTool(srv, "execute_code",
		"Execute JavaScript/TypeScript inside a QuickJS-WASM sandbox with mcp.<server>.<tool>(args), llm.query, llm.map, artifacts.read/write, recipes.*, and pantheon.* APIs. Inline output is capped at 24 KiB with automatic artifact:// overflow.",
		func(ctx context.Context, args executeArgs) (any, error) {
			if cm == nil {
				return nil, fmt.Errorf("code mode engine not configured")
			}
			result, err := cm.ExecuteCode(ctx, codemode.ExecRequest{Code: args.Code, TimeoutMs: args.TimeoutMs})
			if err != nil {
				return textToolResult(codemode.LimitModelToolResult(sanitizeMCPError(err)), true), nil
			}
			return result, nil
		})
}

// New creates the internal pantheon-codemode MCP server exposing discover_apis and execute_code.
func New(cm *codemode.Engine, version ...string) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "pantheon-codemode",
		Version: resolveServerVersion(version...),
	}, nil)
	registerCodeModeTools(srv, cm)
	return srv
}

// HTTPHandler exposes pantheon-codemode over MCP StreamableHTTP for ACP, pi-rpc, and external MCP clients.
func HTTPHandler(cm *codemode.Engine, version ...string) http.Handler {
	return statelessHTTPHandler(New(cm, version...))
}
