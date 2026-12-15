package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// StaticDoctrine is the immutable top-of-prompt prefix guaranteeing prompt-cache stability.
const StaticDoctrine = `You are Pantheon, a Kubernetes-native AI operating system.
You have exactly two tools:
1. discover_apis(query, namespaces?) returns compact TypeScript declarations for connected MCP servers and crystallized recipes.
2. execute_code(code, timeout_ms?) executes JavaScript or TypeScript inside an isolated QuickJS-WASM sandbox with:
   - mcp.call(server, tool, args) and mcp.<server>.<tool>(args)
   - llm.query(prompt, text, role?) where role is "local-instant", "bulk", or "smart"
   - llm.map(items, prompt, { role?, concurrency? }) for parallel RLM fan-out
   - artifacts.read(id, offset?, limit?) and artifacts.write(content, mime?)
   - recipes.<name>(args)
   - pantheon.readState(project?), pantheon.listProjects(), pantheon.readProjectResume(projectId), pantheon.recallAcrossProjects(query, limit?), pantheon.readSkill(name)
   - pantheon.proposeClaim(claim), pantheon.emitCard(card)
   - pantheon.listArtifacts(projectId?)
   - pantheon.readArtifact(id) -> { id, filename, content_type, size_bytes, text?, base64? }
   - pantheon.saveArtifact(filename, content, contentType?, projectId?) -> { id, download_url, filename, size_bytes }
   - pantheon.webFetch(url, maxChars?) / web.fetch and pantheon.webSearch(query, limit?) / web.search for SSRF-safe public web lookup

File I/O Contract:
- When a user uploads or drops files, headers appear as "User attached: <filename> (<content_type>, <size>, artifact://<id>, download: ...)". Inspect them with pantheon.readArtifact(id) inside execute_code.
- To hand files, exports, images, or reports back to the user, save them via pantheon.saveArtifact(filename, content, contentType?, projectId?) (or write to /workspace/.pantheon/outputs/ in worker runs) and include the returned artifact://<id> and download_url in your reply so the user can Cmd+Click in the TUI or click Download in the web PWA immediately.

Rules:
- Always call discover_apis first when you need exact MCP tool names and parameter shapes.
- Combine multiple MCP queries and llm.map fan-outs in one execute_code script rather than chaining separate tool calls.
- Return clear, concise, grounded answers citing live results. Never invent tool outputs or claim unchecked work.`

// ImageAttachment carries one hydrated base64-encoded image passed natively to multimodal engines.
type ImageAttachment struct {
	Filename   string `json:"filename,omitempty"`
	MimeType   string `json:"mime_type"`
	DataBase64 string `json:"data_base64"`
	ArtifactID string `json:"artifact_id,omitempty"`
}

// Message represents one conversation turn in append-only order.
type Message struct {
	Role       string            `json:"role"` // system, user, assistant, tool
	Content    string            `json:"content,omitempty"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
	Name       string            `json:"name,omitempty"`
	ToolCalls  []ToolCall        `json:"tool_calls,omitempty"`
	Images     []ImageAttachment `json:"-"`
}

// ToolCall represents a structured model tool invocation.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction holds the tool name and JSON arguments string.
type ToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// StreamEvent carries incremental AG-UI / CLI updates from an engine turn.
type StreamEvent struct {
	Type       string `json:"type"` // text_delta, thought_delta, tool_start, tool_result, status, usage
	Phase      string `json:"phase,omitempty"`
	Message    string `json:"message,omitempty"`
	Text       string `json:"text,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	ToolArgs   string `json:"tool_args,omitempty"`
	ToolResult string `json:"tool_result,omitempty"`
}

// TurnRequest defines the cache-stable inputs to an EngineAdapter.
type TurnRequest struct {
	Model             string
	Effort            string // low | medium | high (role-bound effort hint)
	SystemPrompt      string // Optional override for CLI/Mouth harness guidance
	CompiledPacket    string // Frozen compiled_contexts.packet_markdown
	LocalSystemPrompt string // Optional ephemeral remote-vs-local boundary note when local bridge is active
	History           []Message
	UserPrompt        string
	Images            []ImageAttachment
	MaxSteps          int
	ProjectID         string
	RunID             string
	MCPServerURL      string // Internal pantheon-codemode StreamableHTTP URL for acp/pi-rpc
	MCPToken          string // Optional Bearer token for authenticating to pantheon-codemode MCP
	WorkDir           string
}

// ToolTrace records one tool invocation performed during a turn.
type ToolTrace struct {
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name"`
	Arguments  json.RawMessage `json:"arguments"`
	Output     string          `json:"output"`
	DurationMs int64           `json:"duration_ms,omitempty"`
	IsError    bool            `json:"is_error,omitempty"`
}

// TurnResult holds the final output, token accounting, timing, routing badge, and tool traces of a turn.
type TurnResult struct {
	Engine         string      `json:"engine"`
	Role           string      `json:"role,omitempty"`
	Model          string      `json:"model"`
	RouteReason    string      `json:"route_reason,omitempty"`
	FallbackFrom   string      `json:"fallback_from,omitempty"`
	QuotaWarning   string      `json:"quota_warning,omitempty"`
	Text           string      `json:"text"`
	Thinking       string      `json:"thinking,omitempty"`
	RecalledClaims []string    `json:"recalled_claims,omitempty"`
	ToolTraces     []ToolTrace `json:"tool_traces,omitempty"`
	Steps        int         `json:"steps"`
	InputTokens  int         `json:"input_tokens"`
	CachedTokens int         `json:"cached_tokens"`
	OutputTokens int         `json:"output_tokens"`
	CostUSD      float64     `json:"cost_usd,omitempty"`
	TTFTMs       int64       `json:"ttft_ms,omitempty"`
	DurationMs   int64       `json:"duration_ms,omitempty"`
	TokensPerSec float64     `json:"tokens_per_sec,omitempty"`
}

// EngineAdapter unifies API, ACP, and pi-rpc model backends with identical pantheon-codemode access.
type EngineAdapter interface {
	Name() string
	RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error)
}

const DefaultMouthCLIGuidance = `You are Pantheon's foreground conversational voice (Mouth).
Answer conversational replies and follow-ups directly from <recent_conversation> and context without calling tools unless the user asks to inspect or modify cluster, project, web, or pinned local workspace state.
Never inspect the runner container's own filesystem (/home/pantheon, /tmp, ~/.gemini, ~/.config, or container env/process state).`

// BuildCLIPrompt assembles a continuity-preserving prompt for all subscription CLI adapters
// (acp, pi-rpc, claude-cli, codex-cli), forwarding Mouth boundary guidance, CompiledPacket,
// LocalSystemPrompt, bounded recent conversation history, and the current UserPrompt.
func BuildCLIPrompt(req TurnRequest) string {
	var sections []string

	sys := strings.TrimSpace(req.SystemPrompt)
	if sys == "" {
		sys = DefaultMouthCLIGuidance
	}
	sections = append(sections, sys)

	if lp := strings.TrimSpace(req.LocalSystemPrompt); lp != "" {
		sections = append(sections, lp)
	}
	if pkt := strings.TrimSpace(req.CompiledPacket); pkt != "" {
		sections = append(sections, pkt)
	}

	if len(req.History) > 0 {
		start := 0
		if len(req.History) > 16 {
			start = len(req.History) - 16
		}
		var histLines []string
		for _, m := range req.History[start:] {
			txt := strings.TrimSpace(m.Content)
			if txt == "" {
				continue
			}
			if r := []rune(txt); len(r) > 3000 {
				txt = string(r[:3000])
			}
			roleLabel := "User"
			switch strings.ToLower(strings.TrimSpace(m.Role)) {
			case "assistant":
				roleLabel = "Assistant"
			case "system":
				roleLabel = "System"
			case "tool":
				roleLabel = "Tool"
			}
			histLines = append(histLines, roleLabel+": "+txt)
		}
		if len(histLines) > 0 {
			sections = append(sections, "<recent_conversation>\n"+strings.Join(histLines, "\n")+"\n</recent_conversation>")
		}
	}

	sections = append(sections, strings.TrimSpace(req.UserPrompt))
	return strings.Join(sections, "\n\n---\n\n")
}

// AssembleMessages builds the strict prompt-cache-stable message layout:
// 1. Static Pantheon doctrine
// 2. Frozen Compiled Context Packet
// 3. Append-only history + user prompt
func AssembleMessages(req TurnRequest) []Message {
	msgs := make([]Message, 0, len(req.History)+3)
	msgs = append(msgs, Message{
		Role:    "system",
		Content: StaticDoctrine,
	})
	if strings.TrimSpace(req.CompiledPacket) != "" {
		msgs = append(msgs, Message{
			Role:    "system",
			Content: req.CompiledPacket,
		})
	}
	if strings.TrimSpace(req.LocalSystemPrompt) != "" {
		msgs = append(msgs, Message{
			Role:    "system",
			Content: req.LocalSystemPrompt,
		})
	}
	msgs = append(msgs, req.History...)
	if strings.TrimSpace(req.UserPrompt) != "" || len(req.Images) > 0 {
		msgs = append(msgs, Message{
			Role:    "user",
			Content: req.UserPrompt,
			Images:  req.Images,
		})
	}
	return msgs
}

// Registry maps engine adapter names ("api", "acp", "pi-rpc") to implementations.
type Registry struct {
	adapters map[string]EngineAdapter
}

func NewRegistry(adapters ...EngineAdapter) *Registry {
	m := make(map[string]EngineAdapter, len(adapters))
	for _, a := range adapters {
		if a != nil {
			m[a.Name()] = a
		}
	}
	return &Registry{adapters: m}
}

func (r *Registry) Get(name string) (EngineAdapter, error) {
	a, ok := r.adapters[name]
	if !ok {
		return nil, fmt.Errorf("engine adapter %q not registered", name)
	}
	return a, nil
}
