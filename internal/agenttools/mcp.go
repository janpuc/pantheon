package agenttools

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// RunMCPPathPrefix starts the URL path of a run's Forge tool MCP endpoint.
const RunMCPPathPrefix = "/mcp/run/"

// mcpReauthorizeTimeout bounds the lease revalidation query that runs before a tool executes.
const mcpReauthorizeTimeout = 3 * time.Second

var errMCPUnauthorized = errors.New("unauthorized")

type mcpSlotHeldKey struct{}
type mcpReauthorizeKey struct{}

// RunMCPSession binds a selected MCP toolset to its own authentication check.
type RunMCPSession struct {
	Tools  *Toolset
	Verify func(ctx context.Context, token string) error
}

func (t *Toolset) acquireMCPSlot(ctx context.Context) (func(), error) {
	if held, _ := ctx.Value(mcpSlotHeldKey{}).(*Toolset); held == t {
		return func() {}, nil
	}
	select {
	case t.mcpSlot <- struct{}{}:
		return func() { <-t.mcpSlot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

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

// RegisterMCPTools lists every tool except the tools finder and use. Subscription CLIs bring their
// own tool search, so they get the whole set at once.
func (t *Toolset) RegisterMCPTools(server *mcp.Server) {
	for _, d := range t.tools() {
		if d.name == "tools" || d.name == "use" {
			continue
		}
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
				release, err := t.acquireMCPSlot(ctx)
				if err != nil {
					return nil, err
				}
				defer release()
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				if reauthorize, ok := ctx.Value(mcpReauthorizeKey{}).(func(context.Context) error); ok && reauthorize != nil {
					authCtx, stop := context.WithTimeout(ctx, mcpReauthorizeTimeout)
					err := reauthorize(authCtx)
					stop()
					if err != nil {
						return nil, err
					}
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
	return NewRunMCPHandlerWithSessions(func(runID string) (*RunMCPSession, bool) {
		check := func(_ context.Context, token string) error {
			if verify == nil || !verify(runID, token) {
				return errMCPUnauthorized
			}
			return nil
		}
		if lookup == nil {
			return &RunMCPSession{Verify: check}, false
		}
		tools, active := lookup(runID)
		if !active || tools == nil {
			return &RunMCPSession{Verify: check}, false
		}
		return &RunMCPSession{Tools: tools, Verify: check}, true
	})
}

// NewRunMCPHandlerWithSessions serializes each request on the selected session's
// mcpSlot before authentication, then re-verifies the session before tool dispatch.
func NewRunMCPHandlerWithSessions(resolve func(runID string) (*RunMCPSession, bool)) http.Handler {
	unauthorized := func(w http.ResponseWriter) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runID, ok := strings.CutPrefix(r.URL.Path, RunMCPPathPrefix)
		if !ok || runID == "" || runID == "." || runID == ".." || strings.ContainsAny(runID, "/\\") {
			http.NotFound(w, r)
			return
		}
		headers := r.Header.Values("Authorization")
		auth := strings.Fields(r.Header.Get("Authorization"))
		if len(headers) != 1 || len(auth) != 2 || !strings.EqualFold(auth[0], "Bearer") || auth[1] == "" {
			unauthorized(w)
			return
		}
		if resolve == nil {
			http.NotFound(w, r)
			return
		}
		session, active := resolve(runID)
		if !active || session == nil || session.Tools == nil {
			if session != nil && session.Verify != nil {
				authCtx, stop := context.WithTimeout(r.Context(), mcpReauthorizeTimeout)
				err := session.Verify(authCtx, auth[1])
				stop()
				if err == nil {
					http.NotFound(w, r)
					return
				}
			}
			unauthorized(w)
			return
		}
		tools := session.Tools
		ctx := r.Context()
		if tools.opts.Session != nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			unwatch := context.AfterFunc(tools.opts.Session, cancel)
			defer cancel()
			defer unwatch()
			if tools.opts.Session.Err() != nil {
				unauthorized(w)
				return
			}
		}
		release, err := tools.acquireMCPSlot(ctx)
		if err != nil {
			if tools.opts.Session != nil && tools.opts.Session.Err() != nil {
				unauthorized(w)
			}
			return
		}
		defer release()
		if err := ctx.Err(); err != nil {
			return
		}
		authCtx, stop := context.WithTimeout(ctx, mcpReauthorizeTimeout)
		err = session.Verify(authCtx, auth[1])
		stop()
		if err != nil {
			unauthorized(w)
			return
		}
		token := auth[1]
		reauthorize := func(vctx context.Context) error {
			return session.Verify(vctx, token)
		}
		ctx = context.WithValue(ctx, mcpSlotHeldKey{}, tools)
		ctx = context.WithValue(ctx, mcpReauthorizeKey{}, reauthorize)
		server := mcp.NewServer(&mcp.Implementation{Name: "pantheon-agenttools", Version: "dev"}, nil)
		tools.RegisterMCPTools(server)
		mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
			&mcp.StreamableHTTPOptions{Stateless: true}).ServeHTTP(w, r.WithContext(ctx))
	})
}
