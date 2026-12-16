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
	Scope string `json:"scope,omitempty" jsonschema:"Optional scope filter (global or project:<id>). Omit to search across all scopes"`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum number of claims to return (default 10, max 50)"`
}

type retainArgs struct {
	Statement  string  `json:"statement" jsonschema:"Durable claim statement to retain in Pantheon Brain"`
	Scope      string  `json:"scope,omitempty" jsonschema:"Scope (global or project:<id>, defaults to global)"`
	Layer      string  `json:"layer,omitempty" jsonschema:"Memory layer (world_fact, experience, preference, decision, constraint, procedure, mental_model). Defaults to world_fact"`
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

var mcpImageMIMEs = map[string]string{
	"image/png":  "image/png",
	"image/jpeg": "image/jpeg",
	"image/jpg":  "image/jpeg",
	"image/webp": "image/webp",
	"image/gif":  "image/gif",
}

func normalizeMCPImageMIME(raw string) string {
	base, _, _ := strings.Cut(raw, ";")
	return mcpImageMIMEs[strings.ToLower(strings.TrimSpace(base))]
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func sanitizeMCPError(err error) string {
	if err == nil {
		return ""
	}
	raw := strings.TrimSpace(err.Error())
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "sql: no rows"):
		return "Resource not found"
	case containsAny(lower, "pq:", "pgx:", "sqlstate", "database is locked"):
		return "Database temporarily unavailable"
	case strings.Contains(lower, "subscription runner") && containsAny(lower, "dial tcp", "connection refused", "no such host"):
		return "Subscription runner temporarily unreachable"
	case containsAny(lower, "dial tcp", "connection refused", "connection reset", "no such host"):
		return "Upstream service temporarily unreachable"
	case containsAny(lower, "context deadline exceeded", "i/o timeout"):
		return "Request timed out"
	default:
		return raw
	}
}

func registerWorkspaceTool[Args any](srv *mcp.Server, backend WorkspaceBackend, name, desc string, fn func(context.Context, WorkspaceBackend, Args) (any, error)) {
	registerTool(srv, name, desc, func(ctx context.Context, args Args) (any, error) {
		if backend == nil {
			return nil, fmt.Errorf("pantheon workspace backend not configured")
		}
		return fn(ctx, backend, args)
	})
}

func requireField(val, name string) (string, error) {
	if s := strings.TrimSpace(val); s != "" {
		return s, nil
	}
	return "", fmt.Errorf("%s is required", name)
}

// NewWorkspace builds the external Pantheon Workspace MCP server (/mcp/workspace) exposing typed
// high-signal workspace tools alongside discover_apis and execute_code.
func NewWorkspace(cm *codemode.Engine, backend WorkspaceBackend, version ...string) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "pantheon-workspace",
		Version: resolveServerVersion(version...),
	}, nil)

	registerWorkspaceTool(srv, backend, "pantheon_status",
		"Return live Pantheon control-plane status: version, namespace, database driver, Restate status, project count, open inbox count, active runs, and quota pools.",
		func(ctx context.Context, b WorkspaceBackend, _ statusArgs) (any, error) {
			return b.Status(ctx)
		})

	registerWorkspaceTool(srv, backend, "pantheon_projects",
		"List all Pantheon projects, or inspect a single project by project_id with its attached repos, resume packet, active claims, tasks, and recent runs.",
		func(ctx context.Context, b WorkspaceBackend, args projectsArgs) (any, error) {
			if pid := strings.TrimSpace(args.ProjectID); pid != "" {
				return b.GetProject(ctx, pid)
			}
			projects, err := b.ListProjects(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{"projects": projects}, nil
		})

	registerWorkspaceTool(srv, backend, "pantheon_recall",
		"Search Pantheon Brain memory using hybrid lexical and vector recall with optional scope filtering.",
		func(ctx context.Context, b WorkspaceBackend, args recallArgs) (any, error) {
			q, err := requireField(args.Query, "query")
			if err != nil {
				return nil, err
			}
			limit := args.Limit
			if limit <= 0 {
				limit = 10
			} else if limit > 50 {
				limit = 50
			}
			claims, err := b.Recall(ctx, strings.TrimSpace(args.Scope), q, limit)
			if err != nil {
				return nil, err
			}
			return map[string]any{"claims": claims}, nil
		})

	registerWorkspaceTool(srv, backend, "pantheon_retain",
		"Persist a durable memory claim into Pantheon Brain with scope, layer, and statement.",
		func(ctx context.Context, b WorkspaceBackend, args retainArgs) (any, error) {
			stmt, err := requireField(args.Statement, "statement")
			if err != nil {
				return nil, err
			}
			return b.Retain(ctx, strings.TrimSpace(args.Scope), strings.TrimSpace(args.Layer), stmt, args.Confidence)
		})

	registerWorkspaceTool(srv, backend, "pantheon_spark",
		"Capture a Spark into Inbox or set build=true to immediately kick off a durable Restate worker run.",
		func(ctx context.Context, b WorkspaceBackend, args sparkArgs) (any, error) {
			idea, err := requireField(args.Idea, "idea")
			if err != nil {
				return nil, err
			}
			return b.Spark(ctx, strings.TrimSpace(args.ProjectID), strings.TrimSpace(args.Title), idea, args.Build, strings.TrimSpace(args.RepoURL))
		})

	registerWorkspaceTool(srv, backend, "pantheon_inbox",
		"List pending Human Gate cards in Inbox, or pass task_id to inspect a single card with run steps and artifact diff summary.",
		func(ctx context.Context, b WorkspaceBackend, args inboxArgs) (any, error) {
			if tid := strings.TrimSpace(args.TaskID); tid != "" {
				return b.InspectInboxCard(ctx, tid)
			}
			cards, err := b.ListInbox(ctx)
			if err != nil {
				return nil, err
			}
			return map[string]any{"cards": cards}, nil
		})

	registerWorkspaceTool(srv, backend, "pantheon_steer",
		"Send a live steering instruction to an active background worker run.",
		func(ctx context.Context, b WorkspaceBackend, args steerArgs) (any, error) {
			runID, msg := strings.TrimSpace(args.RunID), strings.TrimSpace(args.Message)
			if runID == "" || msg == "" {
				return nil, fmt.Errorf("run_id and message are required")
			}
			return b.SteerRun(ctx, runID, msg)
		})

	registerWorkspaceTool(srv, backend, "pantheon_ask",
		"Run a quick ephemeral side-question against Pantheon's Mouth without writing to main Stream history.",
		func(ctx context.Context, b WorkspaceBackend, args askArgs) (any, error) {
			q, err := requireField(args.Question, "question")
			if err != nil {
				return nil, err
			}
			return b.Ask(ctx, strings.TrimSpace(args.ProjectID), q, strings.TrimSpace(args.Model))
		})

	registerWorkspaceTool(srv, backend, "pantheon_read_artifact",
		"Inspect an uploaded or generated Pantheon artifact by ID. Returns native MCP image content for PNG/JPEG/WebP/GIF images alongside metadata, or UTF-8 text content for text files.",
		func(ctx context.Context, b WorkspaceBackend, args readArtifactArgs) (any, error) {
			id, err := requireField(strings.TrimPrefix(strings.TrimSpace(args.ArtifactID), "artifact://"), "artifact_id")
			if err != nil {
				return nil, err
			}
			art, data, err := b.ReadArtifact(ctx, id)
			if err != nil {
				return nil, err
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
						&mcp.ImageContent{Data: data, MIMEType: imgMIME},
					},
				}, nil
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
			return meta, nil
		})

	// Also include Code Mode discovery & execution tools for power workflows.
	registerCodeModeTools(srv, cm)
	return srv
}

// WorkspaceHTTPHandler exposes /mcp/workspace over Stateless MCP StreamableHTTP.
func WorkspaceHTTPHandler(cm *codemode.Engine, backend WorkspaceBackend, version ...string) http.Handler {
	return statelessHTTPHandler(NewWorkspace(cm, backend, version...))
}
