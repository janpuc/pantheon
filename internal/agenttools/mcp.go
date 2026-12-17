package agenttools

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// RunMCPPathPrefix starts the URL path of a run's Forge tool MCP endpoint.
const RunMCPPathPrefix = "/mcp/run/"

func RunToken(secret []byte, runID string) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(runID))
	return hex.EncodeToString(mac.Sum(nil))
}

func VerifyRunToken(secret []byte, runID, token string) bool {
	return len(secret) != 0 && runID != "" && hmac.Equal([]byte(RunToken(secret, runID)), []byte(token))
}

// RunEpochToken binds a run's MCP bearer token to a lease epoch so stale workers lose
// tool access as soon as another owner fences the lease.
func RunEpochToken(secret []byte, runID string, epoch int64) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(runID))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(strconv.FormatInt(epoch, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

func VerifyRunEpochToken(secret []byte, runID string, epoch int64, token string) bool {
	if len(secret) == 0 || runID == "" || token == "" {
		return false
	}
	return hmac.Equal([]byte(RunEpochToken(secret, runID, epoch)), []byte(token))
}

func (t *Toolset) RegisterMCPTools(server *mcp.Server) {
	for _, d := range t.tools() {
		server.AddTool(&mcp.Tool{Name: d.name, Description: d.description, InputSchema: d.parameters()},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				if t.opts.Session != nil {
					execCtx, cancel := context.WithCancel(ctx)
					unwatch := context.AfterFunc(t.opts.Session, cancel)
					defer cancel()
					defer unwatch()
					if t.opts.Session.Err() != nil {
						return nil, context.Canceled
					}
					ctx = execCtx
				}
				select {
				case t.mcpSlot <- struct{}{}:
					defer func() { <-t.mcpSlot }()
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if t.mcpFinished {
					return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "This agent session already called finish"}}}, nil
				}
				out, isError, finished := t.Dispatch(ctx, d.name, string(req.Params.Arguments))
				t.mcpFinished = finished
				res := &mcp.CallToolResult{
					IsError: isError,
					Content: []mcp.Content{&mcp.TextContent{Text: out}},
				}
				if finished {
					res.StructuredContent = map[string]bool{"finished": true}
				}
				return res, nil
			})
	}
}

// DrainMCP waits for any active call after the session is cancelled.
func (t *Toolset) DrainMCP(ctx context.Context) error {
	select {
	case t.mcpSlot <- struct{}{}:
		<-t.mcpSlot
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// NewRunMCPHandler authenticates each request and only serves runs returned by lookup.
func NewRunMCPHandler(lookup func(runID string) (*Toolset, bool), verify func(runID, token string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runID, ok := strings.CutPrefix(r.URL.Path, RunMCPPathPrefix)
		if !ok || runID == "" || runID == "." || runID == ".." || strings.ContainsAny(runID, "/\\") {
			http.NotFound(w, r)
			return
		}
		headers := r.Header.Values("Authorization")
		auth := strings.Fields(r.Header.Get("Authorization"))
		if len(headers) != 1 || len(auth) != 2 || !strings.EqualFold(auth[0], "Bearer") || verify == nil || !verify(runID, auth[1]) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if lookup == nil {
			http.NotFound(w, r)
			return
		}
		tools, active := lookup(runID)
		if !active || tools == nil {
			http.NotFound(w, r)
			return
		}
		server := mcp.NewServer(&mcp.Implementation{Name: "pantheon-agenttools", Version: "dev"}, nil)
		tools.RegisterMCPTools(server)
		mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
			&mcp.StreamableHTTPOptions{Stateless: true}).ServeHTTP(w, r)
	})
}
