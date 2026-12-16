package engine

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/procgroup"
)

// ClaudeCLIAdapter drives the official Claude Code CLI (`claude -p`) with strict MCP config
// pointing exclusively to Pantheon's internal pantheon-codemode MCP server. It reads the
// CLI's stream-json output line by line, so text, thinking and tool calls reach the caller
// while the turn runs.
type ClaudeCLIAdapter struct {
	Binary string
	Args   []string
}

func NewClaudeCLIAdapter(binary string, extraArgs ...string) *ClaudeCLIAdapter {
	return &ClaudeCLIAdapter{Binary: firstNonEmpty(binary, "claude"), Args: extraArgs}
}

func (c *ClaudeCLIAdapter) Name() string { return "claude-cli" }

func buildClaudeStreamJSONInput(promptText string, images []ImageAttachment) ([]byte, error) {
	content := make([]map[string]any, 0, 1+len(images))
	if promptText != "" {
		content = append(content, map[string]any{"type": "text", "text": promptText})
	}
	for _, img := range validImages(images) {
		content = append(content, map[string]any{
			"type":   "image",
			"source": map[string]any{"type": "base64", "media_type": img.MimeType, "data": img.DataBase64},
		})
	}
	return json.Marshal(map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": content},
	})
}

// maxCLIStderrBytes bounds the stderr kept from a subscription CLI process.
const maxCLIStderrBytes = 64 << 10

// claudeProc is one running `claude -p` process that waits for its user message on stdin.
type claudeProc struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	stderr  *cappedBuffer
	tmpDir  string
	started time.Time
	done    chan struct{}
	waitErr error
}

func (p *claudeProc) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *claudeProc) kill() {
	procgroup.Kill(p.cmd)
	_ = p.stdin.Close()
	_ = p.stdout.Close()
	<-p.done
	_ = os.RemoveAll(p.tmpDir)
}

// claudeWarmPool keeps at most one idle standby process per argument set. A standby has
// loaded its config and connected to MCP, so the next turn skips the CLI start up time.
type claudeWarmPool struct {
	mu      sync.Mutex
	standby map[string]*claudeProc
	ttl     time.Duration
}

var claudeWarm = &claudeWarmPool{standby: map[string]*claudeProc{}, ttl: 8 * time.Minute}

// claudeWarmMax reads how many idle standby processes may wait. Zero turns the pool off.
func claudeWarmMax() int {
	if v := strings.TrimSpace(os.Getenv("PANTHEON_CLAUDE_WARM_STANDBY")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return min(n, 4)
		}
	}
	return 1
}

func (w *claudeWarmPool) take(key string) *claudeProc {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.standby[key]
	if p == nil {
		return nil
	}
	delete(w.standby, key)
	if !p.alive() || time.Since(p.started) > w.ttl {
		go p.kill()
		return nil
	}
	return p
}

// offer stores a standby. It evicts the oldest one when the pool is full.
func (w *claudeWarmPool) offer(key string, p *claudeProc, limit int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if limit <= 0 || w.standby[key] != nil {
		go p.kill()
		return
	}
	for len(w.standby) >= limit {
		oldestKey := ""
		for k, sp := range w.standby {
			if oldestKey == "" || sp.started.Before(w.standby[oldestKey].started) {
				oldestKey = k
			}
		}
		old := w.standby[oldestKey]
		delete(w.standby, oldestKey)
		go old.kill()
	}
	w.standby[key] = p
	time.AfterFunc(w.ttl, func() {
		w.mu.Lock()
		expired := w.standby[key] == p
		if expired {
			delete(w.standby, key)
		}
		w.mu.Unlock()
		if expired {
			p.kill()
		}
	})
}

// StopClaudeStandby ends every idle standby process, for a clean shutdown.
func StopClaudeStandby() {
	claudeWarm.mu.Lock()
	procs := make([]*claudeProc, 0, len(claudeWarm.standby))
	for k, p := range claudeWarm.standby {
		procs = append(procs, p)
		delete(claudeWarm.standby, k)
	}
	claudeWarm.mu.Unlock()
	for _, p := range procs {
		p.kill()
	}
}

type claudeSpec struct {
	binary, workDir, mcpURL, mcpToken string
	args                              []string
}

func (s claudeSpec) key() string {
	h := sha256.New()
	for _, part := range append([]string{s.binary, s.workDir, s.mcpURL, s.mcpToken}, s.args...) {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

// start launches the CLI. The process is not bound to a request context, so a standby
// outlives the turn that warmed it. The caller kills it on cancellation.
func (s claudeSpec) start() (*claudeProc, error) {
	tmpDir, err := os.MkdirTemp("", "pantheon-claude-*")
	if err != nil {
		return nil, fmt.Errorf("create temp claude dir: %w", err)
	}
	args := append([]string(nil), s.args...)
	if s.mcpURL != "" {
		mcpPath, err := writeMCPJSON(tmpDir, map[string]any{"type": "http", "url": s.mcpURL}, s.mcpToken)
		if err != nil {
			_ = os.RemoveAll(tmpDir)
			return nil, fmt.Errorf("write claude mcp.json: %w", err)
		}
		args = append(args,
			"--strict-mcp-config", "--mcp-config", mcpPath, "--tools", "",
			"--allowedTools", "mcp__pantheon-codemode__discover_apis,mcp__pantheon-codemode__execute_code",
			"--permission-mode", "bypassPermissions",
		)
	}
	cmd := exec.Command(s.binary, args...)
	procgroup.Configure(cmd)
	if s.workDir != "" {
		cmd.Dir = s.workDir
	}
	p := &claudeProc{cmd: cmd, stderr: newCappedBuffer(maxCLIStderrBytes), tmpDir: tmpDir, started: time.Now(), done: make(chan struct{})}
	cmd.Stderr = p.stderr
	// A plain pipe keeps the output readable after the process has exited, which the
	// pipe that exec manages does not guarantee once Wait has returned.
	outR, outW, err := os.Pipe()
	if err == nil {
		cmd.Stdout = outW
		p.stdout = outR
		if p.stdin, err = cmd.StdinPipe(); err == nil {
			err = cmd.Start()
		}
		_ = outW.Close()
	}
	if err != nil {
		if outR != nil {
			_ = outR.Close()
		}
		_ = os.RemoveAll(tmpDir)
		return nil, fmt.Errorf("start claude-cli %q: %w", s.binary, err)
	}
	go func() {
		p.waitErr = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

func (c *ClaudeCLIAdapter) spec(req TurnRequest) claudeSpec {
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--no-session-persistence"}
	if strings.TrimSpace(req.Model) != "" {
		if _, _, bare := ResolveSubModel(req.Model); bare != "" {
			args = append(args, "--model", bare)
		}
	}
	if eff := normalizeEffort(req.Effort); eff != "" {
		args = append(args, "--effort", eff)
	}
	args = append(args, c.Args...)
	if req.MaxSteps > 0 {
		args = append(args, "--max-turns", strconv.Itoa(req.MaxSteps))
	}
	return claudeSpec{binary: c.Binary, workDir: req.WorkDir, mcpURL: req.MCPServerURL, mcpToken: req.MCPToken, args: args}
}

type claudeUsage struct {
	InputTokens              int `json:"input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	OutputTokens             int `json:"output_tokens"`
}

func (u claudeUsage) context() int {
	return u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// claudeToolResultText flattens a tool_result content, which is a string or a list of text blocks.
func claudeToolResultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct{ Type, Text string }
	if json.Unmarshal(raw, &blocks) == nil {
		parts := make([]string, 0, len(blocks))
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return strings.TrimSpace(string(raw))
}

// claudeTurnState folds the stream-json lines of one turn into events and a result.
type claudeTurnState struct {
	emit                                                 func(StreamEvent)
	text, thinking                                       strings.Builder
	streamedText, streamedThink                          bool
	traces                                               []ToolTrace
	toolStart                                            map[string]time.Time
	announced                                            map[string]bool
	contextTokens, assistantContextTokens, thinkEstimate int
	result                                               struct {
		Type, Subtype, Result, Thinking, Reasoning string
		IsError                                    bool        `json:"is_error"`
		NumTurns                                   int         `json:"num_turns"`
		Usage                                      claudeUsage `json:"usage"`
		ModelUsage                                 map[string]struct {
			InputTokens              int `json:"inputTokens"`
			OutputTokens             int `json:"outputTokens"`
			CacheReadInputTokens     int `json:"cacheReadInputTokens"`
			CacheCreationInputTokens int `json:"cacheCreationInputTokens"`
		} `json:"modelUsage"`
	}
	gotResult bool
}

func (st *claudeTurnState) traceIndex(id string) int {
	for i := range st.traces {
		if st.traces[i].ToolCallID == id {
			return i
		}
	}
	return -1
}

func (st *claudeTurnState) startTool(id, name string, input json.RawMessage) {
	if id == "" {
		return
	}
	args := strings.TrimSpace(string(input))
	if args == "{}" || args == "null" {
		args = ""
	}
	idx := st.traceIndex(id)
	if idx < 0 {
		st.traces = append(st.traces, ToolTrace{ToolCallID: id, Name: name, Arguments: json.RawMessage("{}")})
		idx = len(st.traces) - 1
		st.toolStart[id] = time.Now()
	}
	if args != "" {
		st.traces[idx].Arguments = json.RawMessage(args)
	}
	// Announce a call once it is known, and again when its arguments are complete.
	if key := id + "|" + strconv.FormatBool(args != ""); !st.announced[key] {
		st.announced[key] = true
		emitEvent(st.emit, StreamEvent{Type: "tool_start", ToolCallID: id, ToolName: name, ToolArgs: args})
	}
}

func (st *claudeTurnState) finishTool(id, output string, isErr bool) {
	idx := st.traceIndex(id)
	if idx < 0 {
		return
	}
	st.traces[idx].Output, st.traces[idx].IsError = output, isErr
	if t0, ok := st.toolStart[id]; ok {
		st.traces[idx].DurationMs = max(int64(1), time.Since(t0).Milliseconds())
	}
	emitEvent(st.emit, StreamEvent{Type: "tool_result", ToolCallID: id, ToolName: st.traces[idx].Name, ToolResult: output})
}

func (st *claudeTurnState) handleLine(line string) {
	if !strings.HasPrefix(line, "{") {
		return
	}
	var head struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		Event   struct {
			Type         string      `json:"type"`
			ContentBlock claudeBlock `json:"content_block"`
			Delta        struct {
				Type            string `json:"type"`
				Text            string `json:"text"`
				Thinking        string `json:"thinking"`
				EstimatedTokens int    `json:"estimated_tokens"`
			} `json:"delta"`
			Message struct {
				Usage claudeUsage `json:"usage"`
			} `json:"message"`
		} `json:"event"`
		Message *struct {
			Content json.RawMessage `json:"content"`
			Usage   claudeUsage     `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &head) != nil {
		return
	}
	switch head.Type {
	case "stream_event":
		switch head.Event.Type {
		case "message_start":
			st.thinkEstimate = 0
			if ctxTok := head.Event.Message.Usage.context(); ctxTok > 0 {
				st.contextTokens = ctxTok
			}
		case "content_block_start":
			if head.Event.ContentBlock.Type == "tool_use" {
				st.startTool(head.Event.ContentBlock.ID, head.Event.ContentBlock.Name, head.Event.ContentBlock.Input)
			}
		case "content_block_delta":
			d := head.Event.Delta
			switch d.Type {
			case "text_delta":
				if d.Text != "" {
					st.streamedText = true
					st.text.WriteString(d.Text)
					emitEvent(st.emit, StreamEvent{Type: "text_delta", Text: d.Text})
				}
			case "thinking_delta":
				if d.Thinking != "" {
					st.streamedThink = true
					st.thinking.WriteString(d.Thinking)
					emitEvent(st.emit, StreamEvent{Type: "thought_delta", Text: d.Thinking})
				} else if d.EstimatedTokens > st.thinkEstimate {
					// The CLI can hide the thinking text and report only its size.
					st.thinkEstimate = d.EstimatedTokens
					emitEvent(st.emit, StreamEvent{Type: "thought_progress", Tokens: d.EstimatedTokens})
				}
			}
		}
	case "assistant", "user":
		if head.Message == nil {
			return
		}
		if head.Type == "assistant" {
			if ctxTok := head.Message.Usage.context(); ctxTok > 0 {
				st.assistantContextTokens = ctxTok
			}
		}
		var blocks []claudeBlock
		if json.Unmarshal(head.Message.Content, &blocks) != nil {
			return
		}
		for _, blk := range blocks {
			switch blk.Type {
			case "tool_use":
				st.startTool(blk.ID, blk.Name, blk.Input)
			case "tool_result":
				st.finishTool(blk.ToolUseID, claudeToolResultText(blk.Content), blk.IsError)
			case "thinking":
				if !st.streamedThink && blk.Thinking != "" {
					st.thinking.WriteString(blk.Thinking)
				}
			case "text":
				if !st.streamedText && blk.Text != "" {
					st.text.WriteString(blk.Text)
				}
			}
		}
	case "result":
		if json.Unmarshal([]byte(line), &st.result) == nil {
			st.gotResult = true
		}
	}
}

func (c *ClaudeCLIAdapter) RunTurn(ctx context.Context, req TurnRequest, onEvent func(StreamEvent)) (*TurnResult, error) {
	stdinPayload, err := buildClaudeStreamJSONInput(BuildCLIPrompt(req), req.Images)
	if err != nil {
		return nil, fmt.Errorf("marshal claude stream-json input: %w", err)
	}
	spec := c.spec(req)
	key, limit := spec.key(), claudeWarmMax()
	var proc *claudeProc
	if limit > 0 {
		proc = claudeWarm.take(key)
	}
	for {
		if err := ctx.Err(); err != nil {
			if proc != nil {
				proc.kill()
			}
			return nil, err
		}
		warm := proc != nil
		if !warm {
			if proc, err = spec.start(); err != nil {
				return nil, err
			}
		}
		turnProc := proc
		stop := context.AfterFunc(ctx, func() { procgroup.Kill(turnProc.cmd) })
		_, werr := proc.stdin.Write(append(stdinPayload, '\n'))
		_ = proc.stdin.Close()
		if werr == nil {
			res, err := c.collect(ctx, req, proc, warm, onEvent)
			stop()
			if err == nil && limit > 0 && ctx.Err() == nil {
				if next, err := spec.start(); err == nil {
					claudeWarm.offer(key, next, limit)
				}
			}
			return res, err
		}
		stop()
		proc.kill()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !warm {
			return nil, fmt.Errorf("write claude-cli input: %w", werr)
		}
		// A standby that died while idle must not fail the turn. Start cold once.
		proc = nil
	}
}

func (c *ClaudeCLIAdapter) collect(ctx context.Context, req TurnRequest, proc *claudeProc, warm bool, onEvent func(StreamEvent)) (*TurnResult, error) {
	defer func() {
		_ = proc.stdout.Close()
		_ = os.RemoveAll(proc.tmpDir)
	}()
	st := &claudeTurnState{emit: onEvent, toolStart: map[string]time.Time{}, announced: map[string]bool{}}
	var raw strings.Builder
	scanErr := scanLines(proc.stdout, func(line string) error {
		if raw.Len() < 64<<10 {
			raw.WriteString(line)
			raw.WriteByte('\n')
		}
		st.handleLine(line)
		return nil
	})
	if scanErr != nil {
		// The scanner stopped reading. The child can be blocked writing the rest of a long
		// line, so kill the process group and drain the pipe before waiting for the exit.
		procgroup.Kill(proc.cmd)
		drained := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, proc.stdout)
			close(drained)
		}()
		select {
		case <-drained:
		case <-time.After(2 * time.Second):
		}
	}
	<-proc.done
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if scanErr != nil {
		if errors.Is(scanErr, bufio.ErrTooLong) {
			return nil, fmt.Errorf("claude-cli wrote a line longer than %d bytes and the turn was stopped", maxStreamLineBytes)
		}
		return nil, fmt.Errorf("read claude-cli output: %w", scanErr)
	}
	stderr := strings.TrimSpace(proc.stderr.String())
	if proc.waitErr != nil && !st.gotResult {
		return nil, fmt.Errorf("claude-cli failed (%w): stdout=%s stderr=%s", proc.waitErr, strings.TrimSpace(raw.String()), stderr)
	}
	if !st.gotResult {
		// Plain JSON output of an older CLI or a wrapper: one result object.
		if err := json.Unmarshal([]byte(strings.TrimSpace(raw.String())), &st.result); err != nil {
			if scanErr != nil {
				return nil, fmt.Errorf("read claude-cli output: %w", scanErr)
			}
			if strings.TrimSpace(raw.String()) == "" {
				return nil, fmt.Errorf("claude-cli returned empty output: stderr=%s", stderr)
			}
			return nil, fmt.Errorf("parse claude-cli output: %w (raw=%s)", err, strings.TrimSpace(raw.String()))
		}
	}
	resp := st.result
	if resp.Result == "" {
		resp.Result = st.text.String()
	}
	if resp.IsError {
		return nil, fmt.Errorf("claude-cli error (%s): %s", resp.Subtype, resp.Result)
	}
	inTok := resp.Usage.context()
	cachedTok, outTok := resp.Usage.CacheReadInputTokens, resp.Usage.OutputTokens
	if inTok == 0 && outTok == 0 {
		for _, mu := range resp.ModelUsage {
			inTok += mu.InputTokens + mu.CacheReadInputTokens + mu.CacheCreationInputTokens
			cachedTok += mu.CacheReadInputTokens
			outTok += mu.OutputTokens
		}
	}
	thought := firstNonEmpty(strings.TrimSpace(resp.Thinking), strings.TrimSpace(resp.Reasoning), strings.TrimSpace(st.thinking.String()))
	if thought != "" && !st.streamedThink {
		emitEvent(onEvent, StreamEvent{Type: "thought_delta", Text: thought})
	}
	if resp.Result != "" && !st.streamedText {
		emitEvent(onEvent, StreamEvent{Type: "text_delta", Text: resp.Result})
	}
	return &TurnResult{
		Engine: c.Name(), Model: req.Model, Text: resp.Result, Thinking: thought, ToolTraces: st.traces,
		InputTokens: inTok, CachedTokens: cachedTok, OutputTokens: outTok, Steps: max(resp.NumTurns, 1),
		ContextTokens: firstPositive(st.contextTokens, st.assistantContextTokens, inTok), WarmReused: warm,
	}, nil
}

func firstPositive(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}
