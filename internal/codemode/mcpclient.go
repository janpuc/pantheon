package codemode

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCPToolMeta describes one discovered MCP tool behind agentgateway.
type MCPToolMeta struct {
	Server      string         `json:"server"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

// MCPClient abstracts discovery and invocation of remote MCP servers (agentgateway).
type MCPClient interface {
	Servers() []string
	RefreshCatalog(ctx context.Context) error
	ListTools(ctx context.Context, namespaces []string) ([]MCPToolMeta, error)
	CallTool(ctx context.Context, server, tool string, args map[string]any) (any, error)
}

// bearerRoundTripper injects the agentgateway client bearer token on every request.
type bearerRoundTripper struct {
	base  http.RoundTripper
	token string
}

func (b *bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if b.token != "" {
		clone.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.base.RoundTrip(clone)
}

// GatewayMCPClient speaks StreamableHTTP MCP to agentgateway routes.
type GatewayMCPClient struct {
	baseURL    string
	routes     map[string]string // server name -> path (e.g. "flux" -> "/mcp/flux")
	httpClient *http.Client

	mu        sync.RWMutex
	catalog   []MCPToolMeta
	refreshed time.Time
}

// NewGatewayMCPClient creates a StreamableHTTP client targeting agentgateway MCP routes.
func NewGatewayMCPClient(baseURL, apiKey string, routeNames []string) *GatewayMCPClient {
	routes := make(map[string]string, len(routeNames))
	for _, r := range routeNames {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		name := strings.TrimPrefix(r, "/mcp/")
		name = strings.TrimPrefix(name, "/")
		path := r
		if !strings.HasPrefix(path, "/") {
			path = "/mcp/" + name
		}
		routes[name] = path
	}
	rt := &bearerRoundTripper{
		base:  http.DefaultTransport,
		token: apiKey,
	}
	return &GatewayMCPClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		routes:  routes,
		httpClient: &http.Client{
			Transport: rt,
			Timeout:   25 * time.Second,
		},
	}
}

func (g *GatewayMCPClient) Servers() []string {
	names := make([]string, 0, len(g.routes))
	for name := range g.routes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (g *GatewayMCPClient) resolveServer(name string) (string, string, error) {
	if path, ok := g.routes[name]; ok {
		return name, path, nil
	}
	// Accept underscore alias for hyphenated server names (e.g. victoria_logs -> victoria-logs).
	alt := strings.ReplaceAll(name, "_", "-")
	if path, ok := g.routes[alt]; ok {
		return alt, path, nil
	}
	return "", "", fmt.Errorf("unknown MCP server %q (available: %s)", name, strings.Join(g.Servers(), ", "))
}

func (g *GatewayMCPClient) connect(ctx context.Context, path string) (*mcp.ClientSession, error) {
	if g.baseURL == "" {
		return nil, fmt.Errorf("mcp gateway base URL is not configured")
	}
	client := mcp.NewClient(&mcp.Implementation{
		Name:    "pantheon-codemode",
		Version: "0.1.0",
	}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             g.baseURL + path,
		HTTPClient:           g.httpClient,
		DisableStandaloneSSE: true,
		MaxRetries:           1,
	}
	return client.Connect(ctx, transport, nil)
}

// RefreshCatalog fetches tools/list from every configured MCP server in parallel.
func (g *GatewayMCPClient) RefreshCatalog(ctx context.Context) error {
	if g.baseURL == "" || len(g.routes) == 0 {
		return nil
	}
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		tools []MCPToolMeta
		errs  []string
	)
	for serverName, path := range g.routes {
		wg.Add(1)
		go func(srv, p string) {
			defer wg.Done()
			tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			sess, err := g.connect(tctx, p)
			if err != nil {
				mu.Lock()
				errs = append(errs, fmt.Sprintf("%s: %v", srv, err))
				mu.Unlock()
				return
			}
			defer sess.Close()

			res, err := sess.ListTools(tctx, &mcp.ListToolsParams{})
			if err != nil {
				mu.Lock()
				errs = append(errs, fmt.Sprintf("%s list: %v", srv, err))
				mu.Unlock()
				return
			}
			mu.Lock()
			for _, t := range res.Tools {
				var schema map[string]any
				if t.InputSchema != nil {
					if b, err := json.Marshal(t.InputSchema); err == nil {
						_ = json.Unmarshal(b, &schema)
					}
				}
				tools = append(tools, MCPToolMeta{
					Server:      srv,
					Name:        t.Name,
					Description: t.Description,
					InputSchema: schema,
				})
			}
			mu.Unlock()
		}(serverName, path)
	}
	wg.Wait()

	sort.Slice(tools, func(i, j int) bool {
		if tools[i].Server != tools[j].Server {
			return tools[i].Server < tools[j].Server
		}
		return tools[i].Name < tools[j].Name
	})

	g.mu.Lock()
	g.catalog = tools
	g.refreshed = time.Now().UTC()
	g.mu.Unlock()

	if len(tools) == 0 && len(errs) > 0 {
		return fmt.Errorf("refresh MCP catalog failed: %s", strings.Join(errs, ", "))
	}
	return nil
}

// ListTools returns cached MCP tools (refreshing if cache is stale or empty).
func (g *GatewayMCPClient) ListTools(ctx context.Context, namespaces []string) ([]MCPToolMeta, error) {
	g.mu.RLock()
	needRefresh := len(g.catalog) == 0 || time.Since(g.refreshed) > 5*time.Minute
	g.mu.RUnlock()
	if needRefresh {
		_ = g.RefreshCatalog(ctx)
	}
	g.mu.RLock()
	defer g.mu.RUnlock()

	filter := make(map[string]bool, len(namespaces))
	for _, ns := range namespaces {
		ns = strings.TrimSpace(strings.ToLower(ns))
		if ns != "" {
			filter[ns] = true
			filter[strings.ReplaceAll(ns, "_", "-")] = true
		}
	}
	var out []MCPToolMeta
	for _, t := range g.catalog {
		if len(filter) > 0 && !filter[strings.ToLower(t.Server)] {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// CallTool invokes one MCP tool on the named agentgateway route and returns parsed JSON or text.
func (g *GatewayMCPClient) CallTool(ctx context.Context, server, tool string, args map[string]any) (any, error) {
	_, path, err := g.resolveServer(server)
	if err != nil {
		return nil, err
	}
	sess, err := g.connect(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("connect mcp %s: %w", server, err)
	}
	defer sess.Close()

	if args == nil {
		args = map[string]any{}
	}
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{
		Name:      tool,
		Arguments: args,
	})
	if err != nil {
		return nil, fmt.Errorf("call %s.%s: %w", server, tool, err)
	}

	var texts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, tc.Text)
		} else if b, err := json.Marshal(c); err == nil {
			texts = append(texts, string(b))
		}
	}
	joined := strings.Join(texts, "\n")
	if res.IsError {
		return nil, fmt.Errorf("mcp tool %s.%s error: %s", server, tool, joined)
	}
	// Parse JSON transparently so JS scripts can access fields directly.
	var parsed any
	if err := json.Unmarshal([]byte(joined), &parsed); err == nil {
		return parsed, nil
	}
	return joined, nil
}
