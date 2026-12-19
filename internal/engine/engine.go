package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/janpuc/pantheon/internal/procgroup"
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
   - pantheon.startSketch(prompt, opts?), pantheon.promoteSketch(id, opts?), pantheon.startArena(prompt, opts?), pantheon.pickArena(id, opts?)
   - pantheon.startCook(spaceId, goal, opts?), pantheon.makeSpaceLive(spaceId, opts?), pantheon.addCheckedRule(spaceId, title, kind, spec), pantheon.listWatchers(spaceId?), pantheon.addWatcher(spaceId, kind, opts?), pantheon.whereWeAre(spaceId)
   - pantheon.proposeClaim(claim), pantheon.emitCard(card) for irreversible actions only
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

type ImageAttachment struct {
	Filename   string `json:"filename,omitempty"`
	MimeType   string `json:"mime_type"`
	DataBase64 string `json:"data_base64"`
	ArtifactID string `json:"artifact_id,omitempty"`
}

type Message struct {
	Role       string            `json:"role"`
	Content    string            `json:"content,omitempty"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
	Name       string            `json:"name,omitempty"`
	ToolCalls  []ToolCall        `json:"tool_calls,omitempty"`
	Images     []ImageAttachment `json:"-"`
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

type ToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type StreamEvent struct {
	Type       string `json:"type"`
	Phase      string `json:"phase,omitempty"`
	Message    string `json:"message,omitempty"`
	Text       string `json:"text,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	ToolName   string `json:"tool_name,omitempty"`
	ToolArgs   string `json:"tool_args,omitempty"`
	ToolResult string `json:"tool_result,omitempty"`
	Tokens     int    `json:"tokens,omitempty"`
}

type TurnRequest struct {
	Model             string
	Role              string
	Effort            string
	SystemPrompt      string
	CompiledPacket    string
	LocalSystemPrompt string
	History           []Message
	UserPrompt        string
	Images            []ImageAttachment
	MaxSteps          int
	MaxTokens         int
	DisableTools      bool
	ProjectID         string
	RunID             string
	MCPServerURL      string
	MCPToken          string
	WorkDir           string

	apiTools           []map[string]any
	apiMaxOutputTokens int
}

type ToolTrace struct {
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name"`
	Arguments  json.RawMessage `json:"arguments"`
	Output     string          `json:"output"`
	DurationMs int64           `json:"duration_ms,omitempty"`
	IsError    bool            `json:"is_error,omitempty"`
}

type TurnResult struct {
	Engine         string      `json:"engine"`
	Role           string      `json:"role,omitempty"`
	Effort         string      `json:"effort,omitempty"`
	Model          string      `json:"model"`
	RouteReason    string      `json:"route_reason,omitempty"`
	FallbackFrom   string      `json:"fallback_from,omitempty"`
	QuotaWarning   string      `json:"quota_warning,omitempty"`
	Text           string      `json:"text"`
	FinishReason   string      `json:"finish_reason,omitempty"`
	Thinking       string      `json:"thinking,omitempty"`
	RecalledClaims []string    `json:"recalled_claims,omitempty"`
	ToolTraces     []ToolTrace `json:"tool_traces,omitempty"`
	Steps          int         `json:"steps"`
	InputTokens    int         `json:"input_tokens"`
	CachedTokens   int         `json:"cached_tokens"`
	OutputTokens   int         `json:"output_tokens"`
	CostUSD        float64     `json:"cost_usd,omitempty"`
	TTFTMs         int64       `json:"ttft_ms,omitempty"`
	DurationMs     int64       `json:"duration_ms,omitempty"`
	TokensPerSec   float64     `json:"tokens_per_sec,omitempty"`
	// ContextTokens is the input size of the last model call of the turn, which is what
	// fills the context window. InputTokens sums every call of an agent loop.
	ContextTokens int `json:"context_tokens,omitempty"`
	// WarmReused reports that a prepared CLI process or session served the turn.
	WarmReused bool `json:"warm_reused,omitempty"`
	// Dispatches lists the builds this turn sent to the Forge.
	Dispatches []TurnDispatch `json:"dispatches,omitempty"`
}

// TurnDispatch is a build a Mouth turn sent to the Forge.
type TurnDispatch struct {
	RunID     string `json:"run_id"`
	ChangeID  string `json:"change_id,omitempty"`
	ShortID   string `json:"short_id,omitempty"`
	Number    int64  `json:"number,omitempty"`
	DisplayID string `json:"display_id,omitempty"`
	SpaceID   string `json:"space_id,omitempty"`
	Title     string `json:"title,omitempty"`
	Model     string `json:"model,omitempty"`
}

type EngineAdapter interface {
	Name() string
	RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error)
}

const DefaultMouthCLIGuidance = `You are Pantheon's foreground conversational voice (Mouth).
Answer conversational replies and follow-ups directly from <recent_conversation> and context without calling tools unless the user asks to inspect or modify cluster, project, web, or pinned local workspace state.
Answer questions, thinking, planning, reviews and research here in the conversation. Use read-only tools for evidence when needed. Start a worker run only when the user asks you to change files in a Space. For a requested change, start the work without asking for approval and leave delivery to the worker. Ask before an action only when it cannot be undone. Use decision cards only for those irreversible actions.
Keep casual creative requests in Play instead of opening a full Space build. Use pantheon.startSketch for instant throwaway artifacts such as a retro clock sketch, pantheon.startArena for variants across models, pantheon.pickArena for picks or remixes like mixing B's layout with A's speed, and pantheon.promoteSketch for making a Sketch a Space or live.
For Flow requests, call the helpers directly. Use pantheon.startCook for overnight cooking such as 'cook this until 07:30, keep spare pools below 40%', pantheon.makeSpaceLive for 'make this live', pantheon.addCheckedRule for 'always enforce no semicolons here' and other standing rules, pantheon.addWatcher and pantheon.listWatchers for tending, and pantheon.whereWeAre for a resume snapshot. Do not ask for confirmation on these reversible Flow helpers.
Never inspect the runner container's own filesystem (/home/pantheon, /tmp, ~/.gemini, ~/.config, or container env/process state).`

// BuildCLIPrompt assembles a continuity-preserving prompt for all subscription CLI adapters.
func BuildCLIPrompt(req TurnRequest) string {
	sections := []string{firstNonEmpty(strings.TrimSpace(req.SystemPrompt), DefaultMouthCLIGuidance)}
	if lp := strings.TrimSpace(req.LocalSystemPrompt); lp != "" {
		sections = append(sections, lp)
	}
	if pkt := strings.TrimSpace(req.CompiledPacket); pkt != "" {
		sections = append(sections, pkt)
	}
	if len(req.History) > 0 {
		hist := req.History[max(len(req.History)-16, 0):]
		var histLines []string
		for _, m := range hist {
			txt := strings.TrimSpace(m.Content)
			if txt == "" {
				continue
			}
			if r := []rune(txt); len(r) > 3000 {
				txt = string(r[:3000])
			}
			label := "User"
			switch strings.ToLower(strings.TrimSpace(m.Role)) {
			case "assistant":
				label = "Assistant"
			case "system":
				label = "System"
			case "tool":
				label = "Tool"
			}
			histLines = append(histLines, label+": "+txt)
		}
		if len(histLines) > 0 {
			sections = append(sections, "<recent_conversation>\n"+strings.Join(histLines, "\n")+"\n</recent_conversation>")
		}
	}
	return strings.Join(append(sections, strings.TrimSpace(req.UserPrompt)), "\n\n---\n\n")
}

// AssembleMessages builds the strict prompt-cache-stable message layout.
func AssembleMessages(req TurnRequest) []Message {
	msgs := make([]Message, 0, len(req.History)+4)
	if !req.DisableTools {
		msgs = append(msgs, Message{Role: "system", Content: StaticDoctrine})
	}
	for _, sys := range []string{req.CompiledPacket, req.LocalSystemPrompt} {
		if strings.TrimSpace(sys) != "" {
			msgs = append(msgs, Message{Role: "system", Content: sys})
		}
	}
	msgs = append(msgs, req.History...)
	if strings.TrimSpace(req.UserPrompt) != "" || len(req.Images) > 0 {
		msgs = append(msgs, Message{Role: "user", Content: req.UserPrompt, Images: req.Images})
	}
	return msgs
}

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

// --- Shared Adapter Helpers ---

var scannerBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, 64*1024)
		return &b
	},
}

// maxStreamLineBytes bounds one line of a subscription CLI stream. A longer line stops
// the turn instead of growing the scanner buffer without bound.
const maxStreamLineBytes = 4 << 20

// cappedBuffer keeps the first bytes of a stream so a noisy CLI cannot grow the runner memory.
type cappedBuffer struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	limit int
}

func newCappedBuffer(limit int) *cappedBuffer { return &cappedBuffer{limit: limit} }

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := c.limit - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func scanLines(r io.Reader, onLine func(string) error) error {
	bp := scannerBufPool.Get().(*[]byte)
	defer scannerBufPool.Put(bp)
	sc := bufio.NewScanner(r)
	sc.Buffer((*bp)[:0], maxStreamLineBytes)
	for sc.Scan() {
		if err := onLine(strings.TrimSpace(sc.Text())); err != nil {
			return err
		}
	}
	return sc.Err()
}

func scanLinesWithIdleTimeout(rc io.ReadCloser, idleTimeout time.Duration, onLine func(string) error) (bool, error) {
	var timedOut atomic.Bool
	var timer *time.Timer
	if idleTimeout > 0 {
		timer = time.AfterFunc(idleTimeout, func() {
			timedOut.Store(true)
			_ = rc.Close()
		})
		defer timer.Stop()
	}
	err := scanLines(rc, func(line string) error {
		if timer != nil {
			timer.Reset(idleTimeout)
		}
		return onLine(line)
	})
	return timedOut.Load(), err
}

func newSubprocessCmd(ctx context.Context, bin string, args []string, workDir string, extraEnv ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	procgroup.Configure(cmd)
	cmd.Cancel = func() error {
		procgroup.Kill(cmd)
		return nil
	}
	if workDir != "" {
		cmd.Dir = workDir
	}
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	return cmd
}

func writeMCPJSON(dir string, serverCfg map[string]any, token string) (string, error) {
	if token != "" {
		serverCfg["headers"] = map[string]string{"Authorization": "Bearer " + token}
	}
	b, err := json.MarshalIndent(map[string]any{"mcpServers": map[string]any{"pantheon-codemode": serverCfg}}, "", "  ")
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "mcp.json")
	return p, os.WriteFile(p, b, 0o600)
}

func normalizeEffort(effort string) string {
	switch eff := strings.ToLower(strings.TrimSpace(effort)); eff {
	case "low", "medium", "high", "max":
		return eff
	default:
		return ""
	}
}

func validImages(images []ImageAttachment) []ImageAttachment {
	out := make([]ImageAttachment, 0, len(images))
	for _, img := range images {
		if strings.TrimSpace(img.DataBase64) != "" && strings.TrimSpace(img.MimeType) != "" {
			out = append(out, img)
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func emitEvent(onEvent func(StreamEvent), ev StreamEvent) {
	if onEvent != nil {
		onEvent(ev)
	}
}
