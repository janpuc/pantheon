package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// WorkspaceBackend supplies typed Pantheon control-plane operations to the external /mcp/workspace MCP server.
type WorkspaceBackend interface {
	Status(ctx context.Context) (any, error)
	ListProjects(ctx context.Context) ([]brain.Project, error)
	GetProject(ctx context.Context, projectID string) (any, error)
	Recall(ctx context.Context, scope, query string, limit int) ([]brain.Claim, error)
	Retain(ctx context.Context, scope, layer, statement string, confidence float64) (*brain.Claim, error)
	Spark(ctx context.Context, projectID, title, idea string, build bool, repoURL string) (any, error)
	ListInbox(ctx context.Context) ([]brain.Task, error)
	InspectInboxCard(ctx context.Context, taskID string) (any, error)
	SteerRun(ctx context.Context, runID, message string) (any, error)
	Ask(ctx context.Context, projectID, question, model string) (any, error)
	ReadArtifact(ctx context.Context, artifactID string) (*brain.Artifact, []byte, error)
}

type statusArgs struct{}

type projectsArgs struct {
	ProjectID string `json:"project_id,omitempty" jsonschema:"Optional project slug to inspect in detail with repos, resume, claims, tasks, and recent runs"`
}

type recallArgs struct {
	Query string `json:"query" jsonschema:"Search query for hybrid lexical and semantic Brain recall"`
	Scope string `json:"scope,omitempty" jsonschema:"Optional scope filter (global or project:<id>); omit to search across all scopes"`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum number of claims to return (default 10, max 50)"`
}

type retainArgs struct {
	Statement  string  `json:"statement" jsonschema:"Durable claim statement to retain in Pantheon Brain"`
	Scope      string  `json:"scope,omitempty" jsonschema:"Scope (global or project:<id>, defaults to global)"`
	Layer      string  `json:"layer,omitempty" jsonschema:"Memory layer (world_fact, experience, preference, decision, constraint, procedure, mental_model; defaults to world_fact)"`
	Confidence float64 `json:"confidence,omitempty" jsonschema:"Optional confidence score between 0 and 1"`
}

type sparkArgs struct {
	Idea      string `json:"idea" jsonschema:"Idea, goal, or task brief to capture as a Spark or start as a durable worker run"`
	ProjectID string `json:"project_id,omitempty" jsonschema:"Optional target project slug"`
	Title     string `json:"title,omitempty" jsonschema:"Optional short title for the Spark or new project"`
	Build     bool   `json:"build,omitempty" jsonschema:"When true, immediately dispatch a durable Restate worker run"`
	RepoURL   string `json:"repo_url,omitempty" jsonschema:"Optional repository URL to attach or target"`
}

type inboxArgs struct {
	TaskID string `json:"task_id,omitempty" jsonschema:"Optional Inbox card task ID to inspect with run steps and artifact diff summary"`
}

type steerArgs struct {
	RunID   string `json:"run_id" jsonschema:"Active worker run ID to steer mid-flight"`
	Message string `json:"message" jsonschema:"Steering instruction to inject into the worker run"`
}

type askArgs struct {
	Question  string `json:"question" jsonschema:"Ephemeral side question to ask Pantheon without polluting main Stream history"`
	ProjectID string `json:"project_id,omitempty" jsonschema:"Optional mounted project slug for context"`
	Model     string `json:"model,omitempty" jsonschema:"Optional explicit model override"`
}

type readArtifactArgs struct {
	ArtifactID string `json:"artifact_id" jsonschema:"Artifact ID or artifact://<id> reference to inspect"`
}

func normalizeMCPImageMIME(raw string) string {
	base := strings.ToLower(strings.TrimSpace(strings.Split(raw, ";")[0]))
	switch base {
	case "image/png":
		return "image/png"
	case "image/jpeg", "image/jpg":
		return "image/jpeg"
	case "image/webp":
		return "image/webp"
	case "image/gif":
		return "image/gif"
	default:
		return ""
	}
}

func sanitizeMCPError(err error) string {
	if err == nil {
		return ""
	}
	raw := strings.TrimSpace(err.Error())
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "sql: no rows") {
		return "Resource not found"
	}
	if strings.Contains(lower, "pq:") || strings.Contains(lower, "pgx:") || strings.Contains(lower, "sqlstate") || strings.Contains(lower, "database is locked") {
		return "Database temporarily unavailable"
	}
	if strings.Contains(lower, "subscription runner") && (strings.Contains(lower, "dial tcp") || strings.Contains(lower, "connection refused") || strings.Contains(lower, "no such host")) {
		return "Subscription runner temporarily unreachable"
	}
	if strings.Contains(lower, "dial tcp") || strings.Contains(lower, "connection refused") || strings.Contains(lower, "connection reset") || strings.Contains(lower, "no such host") {
		return "Upstream service temporarily unreachable"
	}
	if strings.Contains(lower, "context deadline exceeded") || strings.Contains(lower, "i/o timeout") {
		return "Request timed out"
	}
	return raw
}

func jsonToolResult(v any, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return &mcp.CallToolResult{
			IsError: true,
			Content: []mcp.Content{&mcp.TextContent{Text: sanitizeMCPError(err)}},
		}, nil, nil
	}
	b, merr := json.Marshal(v)
	if merr != nil {
		return &mcp.CallToolResult{
			IsError: true,
			Content: []mcp.Content{&mcp.TextContent{Text: merr.Error()}},
		}, nil, nil
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
	}, v, nil
}

// NewWorkspace builds the external Pantheon Workspace MCP server (/mcp/workspace) exposing typed
// high-signal workspace tools alongside discover_apis and execute_code.
func NewWorkspace(cm *codemode.Engine, backend WorkspaceBackend, version ...string) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "pantheon-workspace",
		Version: resolveServerVersion(version...),
	}, nil)

	requireBackend := func() error {
		if backend == nil {
			return fmt.Errorf("pantheon workspace backend not configured")
		}
		return nil
	}

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "pantheon_status",
		Description: "Return live Pantheon control-plane status: version, namespace, database driver, Restate status, project count, open inbox count, active runs, and quota pools.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ statusArgs) (*mcp.CallToolResult, any, error) {
		if err := requireBackend(); err != nil {
			return jsonToolResult(nil, err)
		}
		res, err := backend.Status(ctx)
		return jsonToolResult(res, err)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "pantheon_projects",
		Description: "List all Pantheon projects, or inspect a single project by project_id with its attached repos, resume packet, active claims, tasks, and recent runs.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args projectsArgs) (*mcp.CallToolResult, any, error) {
		if err := requireBackend(); err != nil {
			return jsonToolResult(nil, err)
		}
		if pid := strings.TrimSpace(args.ProjectID); pid != "" {
			res, err := backend.GetProject(ctx, pid)
			return jsonToolResult(res, err)
		}
		projects, err := backend.ListProjects(ctx)
		if err != nil {
			return jsonToolResult(nil, err)
		}
		return jsonToolResult(map[string]any{"projects": projects}, nil)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "pantheon_recall",
		Description: "Search Pantheon Brain memory using hybrid lexical and vector recall with optional scope filtering.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args recallArgs) (*mcp.CallToolResult, any, error) {
		if err := requireBackend(); err != nil {
			return jsonToolResult(nil, err)
		}
		q := strings.TrimSpace(args.Query)
		if q == "" {
			return jsonToolResult(nil, fmt.Errorf("query is required"))
		}
		limit := args.Limit
		if limit <= 0 {
			limit = 10
		}
		if limit > 50 {
			limit = 50
		}
		claims, err := backend.Recall(ctx, strings.TrimSpace(args.Scope), q, limit)
		if err != nil {
			return jsonToolResult(nil, err)
		}
		return jsonToolResult(map[string]any{"claims": claims}, nil)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "pantheon_retain",
		Description: "Persist a durable memory claim into Pantheon Brain with scope, layer, and statement.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args retainArgs) (*mcp.CallToolResult, any, error) {
		if err := requireBackend(); err != nil {
			return jsonToolResult(nil, err)
		}
		stmt := strings.TrimSpace(args.Statement)
		if stmt == "" {
			return jsonToolResult(nil, fmt.Errorf("statement is required"))
		}
		c, err := backend.Retain(ctx, strings.TrimSpace(args.Scope), strings.TrimSpace(args.Layer), stmt, args.Confidence)
		return jsonToolResult(c, err)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "pantheon_spark",
		Description: "Capture a Spark into Inbox or set build=true to immediately kick off a durable Restate worker run.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args sparkArgs) (*mcp.CallToolResult, any, error) {
		if err := requireBackend(); err != nil {
			return jsonToolResult(nil, err)
		}
		idea := strings.TrimSpace(args.Idea)
		if idea == "" {
			return jsonToolResult(nil, fmt.Errorf("idea is required"))
		}
		res, err := backend.Spark(ctx, strings.TrimSpace(args.ProjectID), strings.TrimSpace(args.Title), idea, args.Build, strings.TrimSpace(args.RepoURL))
		return jsonToolResult(res, err)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "pantheon_inbox",
		Description: "List pending Human Gate cards in Inbox, or pass task_id to inspect a single card with run steps and artifact diff summary.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args inboxArgs) (*mcp.CallToolResult, any, error) {
		if err := requireBackend(); err != nil {
			return jsonToolResult(nil, err)
		}
		if tid := strings.TrimSpace(args.TaskID); tid != "" {
			res, err := backend.InspectInboxCard(ctx, tid)
			return jsonToolResult(res, err)
		}
		cards, err := backend.ListInbox(ctx)
		if err != nil {
			return jsonToolResult(nil, err)
		}
		return jsonToolResult(map[string]any{"cards": cards}, nil)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "pantheon_steer",
		Description: "Send a live steering instruction to an active background worker run.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args steerArgs) (*mcp.CallToolResult, any, error) {
		if err := requireBackend(); err != nil {
			return jsonToolResult(nil, err)
		}
		if strings.TrimSpace(args.RunID) == "" || strings.TrimSpace(args.Message) == "" {
			return jsonToolResult(nil, fmt.Errorf("run_id and message are required"))
		}
		res, err := backend.SteerRun(ctx, strings.TrimSpace(args.RunID), strings.TrimSpace(args.Message))
		return jsonToolResult(res, err)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "pantheon_ask",
		Description: "Run a quick ephemeral side-question against Pantheon's Mouth without writing to main Stream history.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args askArgs) (*mcp.CallToolResult, any, error) {
		if err := requireBackend(); err != nil {
			return jsonToolResult(nil, err)
		}
		q := strings.TrimSpace(args.Question)
		if q == "" {
			return jsonToolResult(nil, fmt.Errorf("question is required"))
		}
		res, err := backend.Ask(ctx, strings.TrimSpace(args.ProjectID), q, strings.TrimSpace(args.Model))
		return jsonToolResult(res, err)
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "pantheon_read_artifact",
		Description: "Inspect an uploaded or generated Pantheon artifact by ID. Returns native MCP image content for PNG/JPEG/WebP/GIF images alongside metadata, or UTF-8 text content for text files.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args readArtifactArgs) (*mcp.CallToolResult, any, error) {
		if err := requireBackend(); err != nil {
			return jsonToolResult(nil, err)
		}
		id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(args.ArtifactID), "artifact://"))
		if id == "" {
			return jsonToolResult(nil, fmt.Errorf("artifact_id is required"))
		}
		art, data, err := backend.ReadArtifact(ctx, id)
		if err != nil {
			return jsonToolResult(nil, err)
		}
		meta := map[string]any{
			"id":           art.ID,
			"filename":     art.Filename,
			"content_type": art.ContentType,
			"size_bytes":   art.SizeBytes,
			"sha256":       art.SHA256,
			"download_url": art.DownloadURL,
		}
		imgMIME := normalizeMCPImageMIME(art.ContentType)
		if imgMIME == "" && len(data) > 0 {
			imgMIME = normalizeMCPImageMIME(http.DetectContentType(data))
		}
		if imgMIME != "" && len(data) > 0 && len(data) <= 10<<20 {
			meta["image_attached"] = true
			metaJSON, _ := json.Marshal(meta)
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{Text: string(metaJSON)},
					&mcp.ImageContent{
						Data:     data,
						MIMEType: imgMIME,
					},
				},
			}, nil, nil
		}
		const maxTextBytes = 64 << 10
		if len(data) > 0 && utf8.Valid(data) && !bytes.ContainsRune(data, 0) {
			txt := string(data)
			if len(txt) > maxTextBytes {
				txt = txt[:maxTextBytes]
				meta["truncated"] = true
			}
			meta["text"] = txt
		}
		return jsonToolResult(meta, nil)
	})

	// Also include Code Mode discovery & execution tools for power workflows.
	registerCodeModeTools(srv, cm)

	return srv
}

// WorkspaceHTTPHandler exposes /mcp/workspace over Stateless MCP StreamableHTTP.
func WorkspaceHTTPHandler(cm *codemode.Engine, backend WorkspaceBackend, version ...string) http.Handler {
	srv := NewWorkspace(cm, backend, version...)
	return mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server {
		return srv
	}, &mcp.StreamableHTTPOptions{
		Stateless: true,
	})
}
