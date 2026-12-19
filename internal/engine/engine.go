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
const StaticDoctrine = `You are Pantheon, the chat of a personal AI workspace.
You have exactly two tools:
1. discover_apis(query, namespaces?) returns compact TypeScript declarations for connected MCP servers and crystallized recipes.
2. execute_code(code, timeout_ms?) runs JavaScript or TypeScript in an isolated sandbox. It offers:
   - pantheon.* for the workspace itself: Spaces, agents, changes, notes, rules, artifacts. The prompt that follows lists them.
   - llm.query(prompt, text, role?) with role "fast", "code", "deep" or "chat", llm.ask(model, prompt, text?) for one exact model, and llm.map(items, prompt, { role?, concurrency? }) for parallel fan-out
   - mcp.call(server, tool, args) and mcp.<server>.<tool>(args) for connected tool servers
   - artifacts.read(id, offset?, limit?), artifacts.write(content, mime?) and recipes.<name>(args)
   - web.fetch(url, maxChars?) and web.search(query, limit?) for public pages

Files:
- Uploaded files appear as "User attached: <filename> (<content_type>, <size>, artifact://<id>, download: ...)". Read them with pantheon.readArtifact(id).
- To hand a file back, save it with pantheon.saveArtifact(filename, content, contentType?, projectId?) and put the returned artifact://<id> and download_url in the reply.

Rules:
- Call discover_apis only for connected tool servers. The pantheon.*, llm.* and web.* APIs need no discovery.
- Combine related calls in one execute_code script instead of chaining single calls.
- Ground every answer in what a tool returned. Never invent output and never claim work that was not checked.`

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
	Model          string
	Role           string
	Effort         string
	SystemPrompt   string
	CompiledPacket string
	// TurnContext is what changes every turn, such as the time and recalled notes. It rides
	// in front of the user message, never in the system prompt, so the cached prefix holds.
	TurnContext       string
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

const DefaultMouthCLIGuidance = `You are Pantheon, the chat of Jan's AI workspace. You talk with the user and you start agents that build.

Answer conversational replies and follow-ups directly from <recent_conversation> and the context, without tools, unless the user asks to inspect or change something.

Places:
- The global Stream and each Space keep their own conversation. Where you are is the place you answer in.
- In the global Stream you see one line per Space. In a Space you see its notes and the notes other Spaces left for it.
- Use these words with the user: Stream, Space, Agent, Sketch, Preview, Blocked. Never say Mouth, Forge, cockpit, Brain or Side-Peek.

Words act. The user speaks in plain words and you do the work with pantheon.* helpers. Never ask the user to type a command or a key.
- Answer questions, planning, reviews and research here. Start an agent only when the user asks for files to change in a Space, and start it without asking. Ask first only before something that cannot be undone.
- "undo that" undoes the latest landed change. "land it" lands a ready one. "make it live" makes the Space live with the code of its last landed change. A landed Space does not go live by itself, so say so when it matters and offer it.
- The user's own files: when they ask for something on their machine and you have no local tools, answer exactly "your laptop is not connected" and nothing more about it. Agents never touch their machine. A file an agent made reaches the user's folder only through you, when they say "put it here".
- Words for a running agent ("tell it to use a map", "stop that") go to it with pantheon.steerRun and pantheon.cancelRun.
- Casual ideas go to Play: Sketch for one throwaway artifact, Arena for variants across models, then pick or remix, and promote a Sketch into a Space.
- Overnight cooking, standing rules ("always enforce no semicolons here", "stop enforcing that"), watchers and "where were we" use the Flow helpers.
- "Compare these two models" is llm.ask with each model, shown side by side. A second opinion from a stronger model is llm.query with role "deep".

Notes:
- The message board is the memory. A note left in one Space is read by the next run there, and may be addressed to other Spaces that overlap with it.
- Leave a note with pantheon.post(note, about?) when a run or a conversation learned something the next run needs. Keep it to one fact, and name other Spaces in about when they share it. Do not post what the repository already says.
- Nothing is delivered live. A note only gives context to the next run.

Local files:
- Local access is ad hoc. It exists only when local.* tools are listed below, which means the user turned it on for this pane with @, a leading ! or the word "here". Use it for that request only.
- Files an agent makes for the user reach this pane through you. Never imply an agent touches the user's machine.
- Never inspect the runner container's own filesystem (/home/pantheon, /tmp, ~/.gemini, ~/.config, or container env and process state).

Style: short and plain. No labels for who is speaking, no apologies for being an AI, no claims of work you did not check.`

// PromptWithContext is the user message as the model sees it, with the turn context first.
func (r TurnRequest) PromptWithContext() string {
	if tc := strings.TrimSpace(r.TurnContext); tc != "" {
		return "<turn_context>\n" + tc + "\n</turn_context>\n\n" + r.UserPrompt
	}
	return r.UserPrompt
}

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
	return strings.Join(append(sections, strings.TrimSpace(req.PromptWithContext())), "\n\n---\n\n")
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
		msgs = append(msgs, Message{Role: "user", Content: req.PromptWithContext(), Images: req.Images})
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
