package agenttools

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/redact"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
)

type Executor interface {
	Exec(context.Context, runtime.SandboxHandle, []string, runtime.ExecOpts) (runtime.ExecResult, error)
}

// Limits bounds tool responses. Nonpositive values use the defaults.
type Limits struct {
	MaxListFiles     int
	MaxReadLines     int
	MaxSearchResults int
	MaxOutputBytes   int
}

type Options struct {
	WorkDir      string
	BaseCommit   string
	RunSensors   func(ctx context.Context) ([]brain.SensorVerdict, bool)
	QueryMetrics func(ctx context.Context, promql string) (string, error)
	QueryLogs    func(ctx context.Context, logsql string, limit int) (string, error)
	PantheonGET  func(ctx context.Context, path string) (string, error)
	ExecCode     func(ctx context.Context, script string) (string, error)
	AskAdvisor   func(ctx context.Context, kind, question, evidence string) (string, error)
	// AskUser puts a question to the user without stopping. The work goes on with def.
	AskUser        func(ctx context.Context, question string, options []string, def string) (string, error)
	PublishPreview func(ctx context.Context, req PreviewRequest) (PreviewResult, error)
	// ForkAgent spawns a child Agent in the current or another Space and returns its summary and result ID.
	ForkAgent func(ctx context.Context, spaceID, intent, model string) (string, error)
	// AuthorizeCommand runs the hard-deny guard before a shell tool executes.
	AuthorizeCommand func(ctx context.Context, cmd string) (context.Context, error)
	// CheckPublish runs the Forge publish checks on the full new content of
	// write_file and edit_file, so the model sees a rejection at once.
	CheckPublish func(path, content string) error
	// UntrustedNonce labels external tool output for one run. Empty generates a random nonce.
	UntrustedNonce string
	Limits         Limits
	Observe        func(ctx context.Context, name, argsJSON string) (func(output string, isError, finished bool), error)
	// Gate runs before Observe and the tool on every dispatch path. A non-empty refusal
	// replaces the call, so the tool never executes.
	Gate func(name, argsJSON string) (refusal string, isError bool)
	// GateRefused records a refused call as a visible step without a durable record.
	GateRefused func(ctx context.Context, name, argsJSON, refusal string, isError bool)
	// Record sees the outcome of every executed call.
	Record  func(name, argsJSON, output string, isError bool)
	Session context.Context
}

type Toolset struct {
	executor    Executor
	handle      runtime.SandboxHandle
	opts        Options
	mcpSlot     chan struct{}
	mcpFinished bool
}

func NewToolset(executor Executor, handle runtime.SandboxHandle, opts Options) (*Toolset, error) {
	if executor == nil {
		return nil, fmt.Errorf("sandbox executor is required")
	}
	if opts.WorkDir == "" {
		opts.WorkDir = handle.WorkDir
	}
	if !filepath.IsAbs(opts.WorkDir) {
		return nil, fmt.Errorf("sandbox work dir must be absolute")
	}
	opts.WorkDir = filepath.Clean(opts.WorkDir)
	opts.Limits = Limits{
		MaxListFiles:     positiveOr(opts.Limits.MaxListFiles, 1000),
		MaxReadLines:     positiveOr(opts.Limits.MaxReadLines, 2000),
		MaxSearchResults: positiveOr(opts.Limits.MaxSearchResults, 200),
		MaxOutputBytes:   positiveOr(opts.Limits.MaxOutputBytes, 64*1024),
	}
	if opts.UntrustedNonce == "" {
		opts.UntrustedNonce = NewUntrustedNonce()
	}
	return &Toolset{executor: executor, handle: handle, opts: opts, mcpSlot: make(chan struct{}, 1)}, nil
}

func positiveOr(n, fallback int) int {
	if n <= 0 {
		return fallback
	}
	return n
}

func (t *Toolset) exec(ctx context.Context, cmd []string, opts runtime.ExecOpts) (runtime.ExecResult, error) {
	opts.WorkDir = t.opts.WorkDir
	if opts.Timeout == 0 {
		opts.Timeout = 120 * time.Second
	}
	cmd = append([]string{"sh", "-ec", `
n=${GIT_CONFIG_COUNT:-0}
export "GIT_CONFIG_KEY_$n=safe.directory" "GIT_CONFIG_VALUE_$n=*"
export GIT_CONFIG_COUNT=$((n + 1))
exec "$@"
`, "agenttools-git-config"}, cmd...)
	if router.GuardApprovalHash(ctx) != "" {
		ctx = router.WithGuardOverride(ctx, &router.GuardOverride{
			Reason: "single-use durable override consumed", CommandHash: router.CommandHash(strings.Join(cmd, " ")),
		})
	}
	return t.executor.Exec(ctx, t.handle, cmd, opts)
}

type argument struct {
	name, kind, description string
	required                bool
}

type tool struct {
	name, description string
	arguments         []argument
	call              func(context.Context, []byte) (string, error)
}

func newTool[A any](name, description string, fn func(context.Context, A) (string, error), args ...argument) tool {
	return tool{name, description, args, func(ctx context.Context, raw []byte) (string, error) {
		if len(raw) == 0 {
			raw = []byte("{}")
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
			return "", fmt.Errorf("arguments must be a JSON object")
		}
		for _, arg := range args {
			value, ok := fields[arg.name]
			if !ok && arg.required {
				return "", fmt.Errorf("missing argument %q", arg.name)
			}
			if ok && string(value) == "null" {
				return "", fmt.Errorf("argument %q cannot be null", arg.name)
			}
			delete(fields, arg.name)
		}
		if len(fields) > 0 {
			return "", fmt.Errorf("unexpected argument")
		}
		var parsed A
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		return fn(ctx, parsed)
	}}
}

func (d tool) parameters() map[string]any {
	properties := make(map[string]any, len(d.arguments))
	var required []string
	for _, arg := range d.arguments {
		properties[arg.name] = map[string]string{"type": arg.kind, "description": arg.description}
		if arg.required {
			required = append(required, arg.name)
		}
	}
	params := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		params["required"] = required
	}
	return params
}

// ToolNames lists every tool a Toolset can expose, including the optional ones.
func ToolNames() []string {
	return []string{"list_files", "read_file", "search", "write_file", "edit_file", "run", "git_diff", "run_sensors", "query_metrics", "query_logs", "pantheon_api", "code", "preview", "fork", "ask_advisor", "finish"}
}

func (t *Toolset) tools() []tool {
	tools := []tool{
		newTool("list_files", "List tracked and non-ignored untracked paths in sorted order.", t.listFiles,
			argument{"path", "string", "Directory or file relative to the work dir. Defaults to the work dir.", false},
			argument{"max_depth", "integer", "Maximum depth relative to path. Omit for all depths.", false}),
		newTool("read_file", "Read a numbered slice of a file and report its total line count.", t.readFile,
			argument{"path", "string", "File path.", true},
			argument{"offset_line", "integer", "First line to read, starting at 1.", false},
			argument{"limit_lines", "integer", "Number of lines to read. Defaults to 400.", false}),
		newTool("search", "Search files for a regular expression and return matching lines.", t.search,
			argument{"pattern", "string", "Regular expression to search for.", true},
			argument{"path", "string", "Directory or file to search. Defaults to the work dir.", false},
			argument{"glob", "string", "Optional filename or path glob.", false},
			argument{"max_results", "integer", "Maximum number of matching lines to return.", false}),
		newTool("write_file", "Write a file, creating parent directories as needed.", t.writeFile,
			argument{"path", "string", "File path.", true},
			argument{"content", "string", "Complete new content.", true}),
		newTool("edit_file", "Replace a unique exact match in a file and return nearby lines.", t.editFile,
			argument{"path", "string", "File path.", true},
			argument{"old_text", "string", "Exact nonempty text to replace.", true},
			argument{"new_text", "string", "Replacement text.", true}),
		newTool("run", "Run a shell command in the sandbox work dir.", t.run,
			argument{"command", "string", "Shell command to run.", true},
			argument{"timeout_sec", "integer", "Timeout in seconds. Defaults to 120 and is capped at 900.", false}),
		newTool("git_diff", "Show changes against the base commit or HEAD, including untracked files.", t.gitDiff,
			argument{"stat_only", "boolean", "Return only the diff stat.", false}),
		newTool("run_sensors", "Run the configured verification sensors.", t.runSensors),
	}
	if t.opts.QueryMetrics != nil {
		tools = append(tools, newTool("query_metrics", "Query the configured metrics backend.", t.queryMetrics,
			argument{"promql", "string", "PromQL query.", true}))
	}
	if t.opts.QueryLogs != nil {
		tools = append(tools, newTool("query_logs", "Query the configured logs backend.", t.queryLogs,
			argument{"logsql", "string", "LogsQL query.", true},
			argument{"limit", "integer", "Maximum records to return. Defaults to 100 and is capped at 1000.", false}))
	}
	if t.opts.PantheonGET != nil {
		tools = append(tools, newTool("pantheon_api", "Read from the Pantheon API using GET.", t.pantheonAPI,
			argument{"path", "string", "Local API path with optional query string.", true}))
	}
	if t.opts.ExecCode != nil {
		tools = append(tools, newTool("code", "Run a QuickJS-WASM Code Mode script with pantheon, mcp, web, llm and artifacts namespaces for parallel batching, MCP discovery, web access and artifact transforms.", t.code,
			argument{"script", "string", "JavaScript or TypeScript body to execute.", true}))
	}
	if t.opts.PublishPreview != nil {
		tools = append(tools, newTool("preview", "Publish the page the user will open, behind /preview/{agentID}/. Use kind static only for plain files that need no server. When your app has its own server or renders templates (Go html/template, Node, Python), start it, then publish kind dynamic with its port. A static preview of a template shows raw template text. A browser opens the page you publish and the page check in run_sensors fails if it is blank or shows template text.", t.preview,
			argument{"kind", "string", "Preview kind: static or dynamic.", true},
			argument{"path", "string", "Static preview directory or entry file relative to the work dir. Defaults to the work dir.", false},
			argument{"files", "array", "Optional static file paths relative to the work dir.", false},
			argument{"port", "integer", "Listening port for a dynamic preview.", false},
			argument{"capture_screenshot", "boolean", "Capture a headless Chromium screenshot. Defaults to true.", false}))
	}
	if t.opts.ForkAgent != nil {
		tools = append(tools, newTool("fork", "Spawn a child Agent in the current Space or another Space with that Space's Brain context, repositories, and MCP route scope, then return the child's summary and Result ID.", t.fork,
			argument{"intent", "string", "Concise task intent for the child Agent.", true},
			argument{"space_id", "string", "Target Space ID. Omit to fork in the current Space.", false},
			argument{"model", "string", "Optional explicit model override for the child Agent.", false}))
	}
	if t.opts.AskUser != nil {
		tools = append(tools, newTool("ask_user", "Ask the user a preference or an ambiguity question without stopping. Give two to nine short options and the one you will go on with. You continue at once with that default and receive the answer as a steering note if the user answers.", t.askUser,
			argument{"question", "string", "One short question.", true},
			argument{"options", "array", "Two to nine short answer options.", true},
			argument{"default", "string", "The option you continue with until the user answers.", true}))
	}
	if t.opts.AskAdvisor != nil {
		tools = append(tools, newTool("ask_advisor", "Request compact frontier advice when stuck or reviewing. The deterministic arbiter may decline with a reason.", t.askAdvisor,
			argument{"kind", "string", "Advice kind: plan, debug or review.", true},
			argument{"question", "string", "Compact question for the frontier advisor.", true},
			argument{"evidence", "string", "Concise evidence such as errors, failing checks or diffs.", true}))
	}
	return append(tools, newTool("finish", "Signal that work is complete and summarize the result.",
		func(_ context.Context, args struct {
			Summary string `json:"summary"`
		}) (string, error) {
			return args.Summary, nil
		},
		argument{"summary", "string", "Summary of changes and verification.", true}))
}

func (t *Toolset) askUser(ctx context.Context, args struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
	Default  string   `json:"default"`
}) (string, error) {
	q, def := strings.TrimSpace(args.Question), strings.TrimSpace(args.Default)
	if q == "" || len(args.Options) < 2 || len(args.Options) > 9 || def == "" {
		return "", fmt.Errorf("ask_user needs a question, two to nine options and a default")
	}
	return t.opts.AskUser(ctx, q, args.Options, def)
}

func (t *Toolset) code(ctx context.Context, args struct {
	Script string `json:"script"`
}) (string, error) {
	if strings.TrimSpace(args.Script) == "" {
		return "", fmt.Errorf("script is required")
	}
	return t.opts.ExecCode(ctx, args.Script)
}

func (t *Toolset) fork(ctx context.Context, args struct {
	Intent  string `json:"intent"`
	SpaceID string `json:"space_id"`
	Model   string `json:"model"`
}) (string, error) {
	if strings.TrimSpace(args.Intent) == "" {
		return "", fmt.Errorf("intent is required")
	}
	return t.opts.ForkAgent(ctx, strings.TrimSpace(args.SpaceID), strings.TrimSpace(args.Intent), strings.TrimSpace(args.Model))
}

func (t *Toolset) askAdvisor(ctx context.Context, args struct {
	Kind     string `json:"kind"`
	Question string `json:"question"`
	Evidence string `json:"evidence"`
}) (string, error) {
	return t.opts.AskAdvisor(ctx, args.Kind, args.Question, args.Evidence)
}

func (t *Toolset) OpenAITools() []map[string]any {
	var schema []map[string]any
	for _, d := range t.tools() {
		schema = append(schema, map[string]any{"type": "function", "function": map[string]any{
			"name": d.name, "description": d.description, "parameters": d.parameters(),
		}})
	}
	return schema
}

// Dispatch invokes a tool and reports whether it failed or signaled completion.
func (t *Toolset) Dispatch(ctx context.Context, name, argsJSON string) (output string, isError bool, finished bool) {
	// The gate runs before Observe so a refused or replayed call never opens a durable
	// tool call record. GateRefused keeps the refusal visible as a step.
	if t.opts.Gate != nil {
		if refusal, refusedErr := t.opts.Gate(name, argsJSON); refusal != "" {
			refusal = redact.RedactText(refusal)
			if t.opts.GateRefused != nil {
				t.opts.GateRefused(ctx, name, argsJSON, refusal, refusedErr)
			}
			return refusal, refusedErr, false
		}
	}
	if t.opts.Observe != nil {
		done, err := t.opts.Observe(ctx, name, argsJSON)
		if err != nil {
			return redact.RedactText("Durable tool call rejected: " + err.Error()), true, false
		}
		if done != nil {
			defer func() { done(output, isError, finished) }()
		}
	}
	if t.opts.Record != nil {
		defer func() { t.opts.Record(name, argsJSON, output, isError) }()
	}
	for _, d := range t.tools() {
		if d.name == name {
			out, err := d.call(ctx, []byte(argsJSON))
			if err != nil {
				out = appendOutput(out, err.Error())
			}
			out = redact.RedactText(strings.ToValidUTF8(out, "\uFFFD"))
			if d.name == "run" {
				out = capOutput(out, 16*1024, 2*1024)
			} else {
				out = capOutput(out, t.opts.Limits.MaxOutputBytes, t.opts.Limits.MaxOutputBytes)
			}
			if returnsUntrustedOutput(d.name) && (err == nil || !strings.HasPrefix(err.Error(), PolicyRefusalPrefix)) {
				out = FrameUntrustedOutput(t.opts.UntrustedNonce, out)
			}
			return out, err != nil, err == nil && d.name == "finish"
		}
	}
	return redact.RedactText(fmt.Sprintf("unknown or unavailable tool %q", name)), true, false
}

func appendOutput(output, more string) string {
	if output == "" || more == "" {
		return output + more
	}
	return output + "\n" + more
}

func capOutput(output string, limit, head int) string {
	if len(output) <= limit {
		return output
	}
	const marker = "\n[output truncated]\n"
	if limit <= len(marker) {
		return marker[:limit]
	}
	head = min(head, limit-len(marker))
	tail := len(output) - (limit - head - len(marker))
	for head > 0 && !utf8.RuneStart(output[head]) {
		head--
	}
	for tail < len(output) && !utf8.RuneStart(output[tail]) {
		tail++
	}
	return output[:head] + marker + output[tail:]
}
