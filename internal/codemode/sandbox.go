package codemode

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/fastschema/qjs"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

const (
	// MaxInlineOutputBytes caps inline tool output returned to models; larger payloads overflow to artifact://.
	MaxInlineOutputBytes = 4096
	// DefaultTimeoutMs is the default QuickJS-WASM wall execution timeout.
	DefaultTimeoutMs = 30000
	// IsolateMemoryLimitBytes caps QuickJS isolate heap memory at 64 MiB.
	IsolateMemoryLimitBytes = 64 * 1024 * 1024
	// DefaultIsolatePoolSize is the number of pre-warmed fresh QuickJS-WASM isolates kept ready for <1ms acquisition.
	DefaultIsolatePoolSize = 3
)

type swappableWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *swappableWriter) Set(w io.Writer) {
	s.mu.Lock()
	s.w = w
	s.mu.Unlock()
}

func (s *swappableWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	w := s.w
	s.mu.Unlock()
	if w == nil {
		return len(p), nil
	}
	return w.Write(p)
}

type pooledIsolate struct {
	rt     *qjs.Runtime
	stdout *swappableWriter
	stderr *swappableWriter
}

func resolveQJSCacheDir() string {
	dir := filepath.Join(os.TempDir(), "pantheon-qjs-cache")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	return dir
}

// LLMCaller executes RLM sub-calls (llm.query and llm.map) routed by capability role.
type LLMCaller interface {
	Query(ctx context.Context, role, prompt, text string) (string, error)
}

// RunStarter dispatches durable worker runs from Code Mode scripts (pantheon.startRun).
type RunStarter interface {
	StartRun(ctx context.Context, projectID, prompt, repoURL string) (*brain.Run, error)
}

// ExecRequest configures one execute_code invocation.
type ExecRequest struct {
	Code      string `json:"code"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	RunID     string `json:"run_id,omitempty"`
}

// ExecResult is the compact result returned by execute_code.
type ExecResult struct {
	Stdout     string `json:"stdout,omitempty"`
	Result     any    `json:"result,omitempty"`
	ArtifactID string `json:"artifact_id,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
	DurationMs int64  `json:"duration_ms"`
}

// Engine implements Universal 2-Tool Code Mode + RLM on QuickJS-WASM (wazero).
type Engine struct {
	Brain *brain.Engine
	MCP   MCPClient
	LLM   LLMCaller
	Runs  RunStarter
	Web   *WebClient

	poolMu       sync.Mutex
	poolInited   bool
	poolClosed   bool
	poolSize     int
	poolCacheDir string
	poolCh       chan *pooledIsolate
	poolInFlight int
	poolCtx      context.Context
	poolCancel   context.CancelFunc
	poolWG       sync.WaitGroup
}

// NewEngine creates a Code Mode execution engine.
func NewEngine(b *brain.Engine, mcpClient MCPClient, llm LLMCaller) *Engine {
	return &Engine{
		Brain:    b,
		MCP:      mcpClient,
		LLM:      llm,
		Web:      NewWebClient(""),
		poolSize: DefaultIsolatePoolSize,
	}
}

func (e *Engine) ensurePoolInitLocked() {
	if e.poolInited {
		return
	}
	if e.poolSize <= 0 {
		e.poolSize = DefaultIsolatePoolSize
	}
	e.poolCacheDir = resolveQJSCacheDir()
	e.poolCh = make(chan *pooledIsolate, e.poolSize)
	e.poolCtx, e.poolCancel = context.WithCancel(context.Background())
	e.poolInited = true
}

// WarmPool starts background pre-warming of fresh QuickJS-WASM isolates so ExecuteCode acquires in <1ms.
func (e *Engine) WarmPool() {
	if e == nil {
		return
	}
	e.poolMu.Lock()
	if e.poolClosed {
		e.poolMu.Unlock()
		return
	}
	e.ensurePoolInitLocked()
	e.scheduleRefillLocked()
	e.poolMu.Unlock()
}

// Close stops background isolate refills and closes all idle pre-warmed isolates cleanly.
func (e *Engine) Close() {
	if e == nil {
		return
	}
	e.poolMu.Lock()
	if e.poolClosed {
		e.poolMu.Unlock()
		return
	}
	e.poolClosed = true
	cancel := e.poolCancel
	ch := e.poolCh
	e.poolMu.Unlock()

	if cancel != nil {
		cancel()
	}
	e.poolWG.Wait()
	if ch != nil {
		for {
			select {
			case iso := <-ch:
				if iso != nil && iso.rt != nil {
					iso.rt.Close()
				}
			default:
				return
			}
		}
	}
}

// PoolReadyCount returns the number of currently pre-warmed isolates waiting in the pool.
func (e *Engine) PoolReadyCount() int {
	if e == nil {
		return 0
	}
	e.poolMu.Lock()
	ch := e.poolCh
	e.poolMu.Unlock()
	if ch == nil {
		return 0
	}
	return len(ch)
}

func (e *Engine) newIsolate(ctx context.Context, maxExecMs int, cacheDir string) (*pooledIsolate, error) {
	swOut := &swappableWriter{}
	swErr := &swappableWriter{}
	opt := qjs.Option{
		Context:          ctx,
		MemoryLimit:      IsolateMemoryLimitBytes,
		MaxStackSize:     1024 * 1024,
		MaxExecutionTime: maxExecMs,
		CacheDir:         cacheDir,
		Stdout:           swOut,
		Stderr:           swErr,
	}
	rt, err := qjs.New(opt)
	if err != nil {
		return nil, err
	}
	return &pooledIsolate{rt: rt, stdout: swOut, stderr: swErr}, nil
}

func (e *Engine) scheduleRefillLocked() {
	if e.poolClosed || !e.poolInited {
		return
	}
	needed := e.poolSize - len(e.poolCh) - e.poolInFlight
	if needed <= 0 {
		return
	}
	cacheDir := e.poolCacheDir
	poolCtx := e.poolCtx
	poolCh := e.poolCh
	for i := 0; i < needed; i++ {
		e.poolInFlight++
		e.poolWG.Add(1)
		go func() {
			defer e.poolWG.Done()
			iso, err := e.newIsolate(poolCtx, DefaultTimeoutMs, cacheDir)
			e.poolMu.Lock()
			e.poolInFlight--
			closed := e.poolClosed
			e.poolMu.Unlock()
			if err != nil || iso == nil {
				return
			}
			if closed {
				iso.rt.Close()
				return
			}
			select {
			case poolCh <- iso:
			default:
				iso.rt.Close()
			}
		}()
	}
}

func (e *Engine) acquireIsolate(runCtx context.Context, timeoutMs int) (*pooledIsolate, error) {
	// Use a pre-warmed isolate for normal timeouts (10s..30s) and create an exact-timeout isolate for tight custom caps.
	if timeoutMs >= 10000 && timeoutMs <= DefaultTimeoutMs {
		e.poolMu.Lock()
		if !e.poolClosed {
			e.ensurePoolInitLocked()
			ch := e.poolCh
			var iso *pooledIsolate
			select {
			case iso = <-ch:
			default:
			}
			e.scheduleRefillLocked()
			cacheDir := e.poolCacheDir
			e.poolMu.Unlock()
			if iso != nil {
				return iso, nil
			}
			return e.newIsolate(runCtx, timeoutMs, cacheDir)
		}
		cacheDir := e.poolCacheDir
		e.poolMu.Unlock()
		return e.newIsolate(runCtx, timeoutMs, cacheDir)
	}
	return e.newIsolate(runCtx, timeoutMs, resolveQJSCacheDir())
}

// DiscoverAPIs searches connected MCP tool catalogs and approved recipes and renders compact TypeScript declarations.
func (e *Engine) DiscoverAPIs(ctx context.Context, query string, namespaces []string) (string, error) {
	var tools []MCPToolMeta
	if e.MCP != nil {
		var err error
		tools, err = e.MCP.ListTools(ctx, namespaces)
		if err != nil {
			return "", err
		}
	}

	type scoredTool struct {
		tool  MCPToolMeta
		score int
	}
	qTokens := strings.Fields(strings.ToLower(query))
	var matches []scoredTool
	for _, t := range tools {
		score := 1
		if len(qTokens) > 0 {
			score = 0
			hay := strings.ToLower(t.Server + " " + t.Name + " " + t.Description)
			for _, tok := range qTokens {
				tok = strings.Trim(tok, ".,:;!?()[]{}")
				if tok == "" {
					continue
				}
				if strings.Contains(hay, tok) {
					score += 2
				}
				if strings.Contains(strings.ToLower(t.Server), tok) || strings.Contains(strings.ToLower(t.Name), tok) {
					score += 3
				}
			}
		}
		if score > 0 {
			matches = append(matches, scoredTool{tool: t, score: score})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		if matches[i].tool.Server != matches[j].tool.Server {
			return matches[i].tool.Server < matches[j].tool.Server
		}
		return matches[i].tool.Name < matches[j].tool.Name
	})
	if len(matches) > 25 {
		matches = matches[:25]
	}

	var b strings.Builder
	b.WriteString("// Pantheon Code Mode API declarations\n")
	b.WriteString("declare const llm: {\n")
	b.WriteString("  query(prompt: string, text?: string, role?: 'fast' | 'code' | 'deep' | 'chat'): string;\n")
	b.WriteString("  map(items: any[], prompt: string, opts?: { role?: 'fast' | 'code' | 'deep' | 'chat'; concurrency?: number }): string[];\n")
	b.WriteString("};\n")
	b.WriteString("declare const artifacts: {\n")
	b.WriteString("  read(id: string, offset?: number, limit?: number): string;\n")
	b.WriteString("  write(content: string, mime?: string): string;\n")
	b.WriteString("};\n")
	b.WriteString("declare const pantheon: {\n")
	b.WriteString("  readState(project?: string): any;\n")
	b.WriteString("  createProject(spec: { id?: string; name: string; repo_url?: string; default_branch?: string; stage?: string }): { id: string; name: string; stage: string; repo_url?: string; default_branch?: string };\n")
	b.WriteString("  listProjects(): Array<{ id: string; name: string; stage: string; repo_url?: string; repos?: any[]; resume?: any }>;\n")
	b.WriteString("  getProject(id: string): { id: string; name: string; stage: string; repo_url?: string; default_branch?: string; repos?: any[]; resume?: any } | null;\n")
	b.WriteString("  deleteProject(id: string): { deleted: boolean; id: string };\n")
	b.WriteString("  readProjectResume(projectId: string): { current_state: string; last_verified_artifact?: string; next_suggested_action: string } | null;\n")
	b.WriteString("  recall(query: string, scope?: string, limit?: number): Array<{ id: string; scope: string; layer: string; statement: string; score: number }>;\n")
	b.WriteString("  retain(statementOrClaim: string | { scope?: string; layer?: string; statement: string; confidence?: number }, scope?: string, layer?: string, confidence?: number): { id: string };\n")
	b.WriteString("  recallAcrossProjects(query: string, limit?: number): Array<{ id: string; scope: string; layer: string; statement: string; score: number }>;\n")
	b.WriteString("  startRun(projectId: string, prompt: string, repoUrl?: string): { id: string; project_id: string; status: string; model?: string };\n")
	b.WriteString("  getRun(runId: string): { run: any; steps: any[]; steers: any[] } | null;\n")
	b.WriteString("  listInbox(): Array<{ id: string; project_id: string; title: string; status: string; card?: any }>;\n")
	b.WriteString("  readSkill(name: string): { name: string; content: string } | null;\n")
	b.WriteString("  webFetch(url: string, maxChars?: number): { url: string; status: number; content_type: string; title?: string; text: string; truncated?: boolean };\n")
	b.WriteString("  webSearch(query: string, limit?: number): Array<{ title: string; url: string; snippet?: string }>;\n")
	b.WriteString("  proposeClaim(claim: { scope?: string; layer?: string; statement: string; confidence?: number }): { id: string };\n")
	b.WriteString("  emitCard(card: { project_id?: string; title: string; summary: string; body?: string; options?: Array<{ key: string; label: string }> }): { id: string };\n")
	b.WriteString("  listArtifacts(projectId?: string): Array<{ id: string; filename: string; content_type: string; size_bytes: number; download_url: string }>;\n")
	b.WriteString("  readArtifact(id: string): { id: string; filename: string; content_type: string; size_bytes: number; text?: string; base64?: string; download_url: string };\n")
	b.WriteString("  saveArtifact(filename: string, content: string | { base64: string }, contentType?: string, projectId?: string): { id: string; filename: string; content_type: string; size_bytes: number; download_url: string };\n")
	b.WriteString("};\n")
	b.WriteString("declare const web: {\n")
	b.WriteString("  fetch(url: string, maxChars?: number): { url: string; status: number; content_type: string; title?: string; text: string; truncated?: boolean };\n")
	b.WriteString("  search(query: string, limit?: number): Array<{ title: string; url: string; snippet?: string }>;\n")
	b.WriteString("};\n")
	if LocalBridgeFromContext(ctx) != nil {
		b.WriteString("declare const local: {\n")
		b.WriteString("  readFile(path: string): { path: string; content: string; sha256?: string; size_bytes: number };\n")
		b.WriteString("  batchRead(paths: string[]): { files: Array<{ path: string; content?: string; sha256?: string; size_bytes?: number; truncated?: boolean; error?: string }>; read_count: number; error_count: number };\n")
		b.WriteString("  listDir(path?: string): { path: string; entries: Array<{ name: string; is_dir: boolean; size_bytes?: number }> };\n")
		b.WriteString("  writeFile(path: string, content: string): { path: string; bytes_written: number; sha256?: string; added?: number; removed?: number };\n")
		b.WriteString("  batchWrite(files: Array<{ path: string; content: string; expected_sha256?: string }>): { files: Array<{ path: string; bytes_written: number; sha256?: string; added?: number; removed?: number }>; count: number; total_added: number; total_removed: number };\n")
		b.WriteString("  exec(cmd: string, opts?: { cwd?: string; timeout_ms?: number }): { stdout: string; stderr: string; exit_code: number; duration_ms: number; truncated?: boolean };\n")
		b.WriteString("};\n")
	}
	b.WriteString("\n")

	if len(matches) > 0 {
		byServer := make(map[string][]MCPToolMeta)
		var servers []string
		for _, m := range matches {
			if _, ok := byServer[m.tool.Server]; !ok {
				servers = append(servers, m.tool.Server)
			}
			byServer[m.tool.Server] = append(byServer[m.tool.Server], m.tool)
		}
		sort.Strings(servers)
		b.WriteString("declare const mcp: {\n")
		b.WriteString("  call(server: string, tool: string, args?: Record<string, any>): any;\n")
		for _, srv := range servers {
			b.WriteString(fmt.Sprintf("  %q: {\n", srv))
			for _, t := range byServer[srv] {
				desc := strings.ReplaceAll(strings.TrimSpace(t.Description), "\n", " ")
				if len(desc) > 120 {
					desc = desc[:120] + "..."
				}
				params := formatSchemaProps(t.InputSchema)
				if desc != "" {
					b.WriteString(fmt.Sprintf("    /** %s */\n", desc))
				}
				b.WriteString(fmt.Sprintf("    %q(args?: %s): any;\n", t.Name, params))
			}
			b.WriteString("  };\n")
		}
		b.WriteString("};\n")
	} else {
		b.WriteString("// No matching MCP tools found. Available servers: ")
		if e.MCP != nil {
			b.WriteString(strings.Join(e.MCP.Servers(), ", "))
		}
		b.WriteString("\n")
	}

	if e.Brain != nil {
		if recipes, err := e.Brain.Store.ListRecipes(ctx, true); err == nil && len(recipes) > 0 {
			b.WriteString("\ndeclare const recipes: {\n")
			for _, r := range recipes {
				sig := r.TypeScriptSig
				if sig == "" {
					sig = fmt.Sprintf("%s(args?: any): any", r.Name)
				}
				b.WriteString(fmt.Sprintf("  // %s\n  %s;\n", r.Description, sig))
			}
			b.WriteString("};\n")
		}
	}

	return b.String(), nil
}

func formatSchemaProps(schema map[string]any) string {
	if schema == nil {
		return "Record<string, any>"
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return "Record<string, any>"
	}
	reqSet := map[string]bool{}
	if reqs, ok := schema["required"].([]any); ok {
		for _, r := range reqs {
			if s, ok := r.(string); ok {
				reqSet[s] = true
			}
		}
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		pType := "any"
		if m, ok := props[k].(map[string]any); ok {
			if t, ok := m["type"].(string); ok {
				pType = t
			}
		}
		opt := "?"
		if reqSet[k] {
			opt = ""
		}
		parts = append(parts, fmt.Sprintf("%s%s: %s", k, opt, pType))
	}
	return "{ " + strings.Join(parts, "; ") + " }"
}

// ExecuteCode runs JavaScript/TypeScript inside a fresh wazero QuickJS-WASM isolate with host bridge APIs.
func (e *Engine) ExecuteCode(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	start := time.Now()
	timeoutMs := req.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = DefaultTimeoutMs
	}
	if timeoutMs > 120000 {
		timeoutMs = 120000
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	var stdoutBuf, stderrBuf bytes.Buffer
	iso, err := e.acquireIsolate(runCtx, timeoutMs)
	if err != nil {
		return nil, fmt.Errorf("init quickjs-wasm isolate: %w", err)
	}
	iso.stdout.Set(&stdoutBuf)
	iso.stderr.Set(&stderrBuf)
	defer func() {
		iso.stdout.Set(nil)
		iso.stderr.Set(nil)
		iso.rt.Close()
	}()

	jsCtx := iso.rt.Context()
	if err := e.bindHostAPIs(runCtx, jsCtx, req, &stdoutBuf); err != nil {
		return nil, err
	}

	stripped := StripTypeScript(req.Code)
	wrapped := fmt.Sprintf(`(function() {
  const __r = (function() {
%s
  })();
  if (__r === undefined) return "";
  return JSON.stringify(__r);
})()`, stripped)

	// Allow both expression-only scripts and statement scripts with return.
	val, err := jsCtx.Eval("codemode.js", qjs.Code(wrapped))
	if err != nil {
		// Retry as bare expression if wrapping as block failed due to single expression syntax.
		exprWrapped := fmt.Sprintf(`(function() {
  const __r = (%s);
  if (__r === undefined) return "";
  return JSON.stringify(__r);
})()`, stripped)
		if val2, err2 := jsCtx.Eval("codemode-expr.js", qjs.Code(exprWrapped)); err2 == nil {
			val = val2
			err = nil
		} else {
			return nil, fmt.Errorf("execute_code failed: %w", err)
		}
	}

	var goResult any
	if val != nil && !val.IsUndefined() && !val.IsNull() {
		rawJSON := val.String()
		if rawJSON != "" {
			if uerr := json.Unmarshal([]byte(rawJSON), &goResult); uerr != nil {
				goResult = rawJSON
			}
		}
	}

	stdoutStr := router.RedactSecrets(stdoutBuf.String())
	if stderrStr := strings.TrimSpace(router.RedactSecrets(stderrBuf.String())); stderrStr != "" {
		if stdoutStr != "" {
			stdoutStr += "\n"
		}
		stdoutStr += "[stderr] " + stderrStr
	}

	res := &ExecResult{
		Stdout:     stdoutStr,
		Result:     goResult,
		DurationMs: time.Since(start).Milliseconds(),
	}

	// Enforce 4 KiB inline output ceiling with automatic artifact:// overflow.
	encoded, _ := json.Marshal(res)
	if len(encoded) > MaxInlineOutputBytes {
		fullPayload := router.RedactSecrets(string(encoded))
		var artID string
		if e.Brain != nil {
			if art, aerr := e.Brain.Store.SaveArtifact(runCtx, req.RunID, "application/json", []byte(fullPayload)); aerr == nil {
				artID = art.ID
			}
		}
		preview := fullPayload
		if len(preview) > 2048 {
			preview = preview[:1024] + "\n...[overflow saved to artifact]...\n" + preview[len(preview)-768:]
		}
		res = &ExecResult{
			Stdout:     preview,
			Result:     nil,
			ArtifactID: artID,
			Truncated:  true,
			DurationMs: time.Since(start).Milliseconds(),
		}
	}
	return res, nil
}

func (e *Engine) bindHostAPIs(ctx context.Context, jsCtx *qjs.Context, req ExecRequest, stdout *bytes.Buffer) error {
	// Capture console.log cleanly.
	jsCtx.SetFunc("__pantheon_log", func(this *qjs.This) (*qjs.Value, error) {
		args := this.Args()
		parts := make([]string, 0, len(args))
		for _, a := range args {
			if a.IsObject() || a.IsArray() {
				if s, err := a.JSONStringify(); err == nil {
					parts = append(parts, s)
					continue
				}
			}
			parts = append(parts, a.String())
		}
		stdout.WriteString(strings.Join(parts, " ") + "\n")
		return this.Context().NewUndefined(), nil
	})

	// Host bridge: mcp.call(server, tool, argsJSON)
	jsCtx.SetFunc("__pantheon_mcp_call", func(this *qjs.This) (*qjs.Value, error) {
		if e.MCP == nil {
			return nil, fmt.Errorf("mcp client not configured")
		}
		args := this.Args()
		if len(args) < 2 {
			return nil, fmt.Errorf("mcp.call requires (server, tool, args?)")
		}
		server := args[0].String()
		tool := args[1].String()
		var callArgs map[string]any
		if len(args) >= 3 && !args[2].IsUndefined() && !args[2].IsNull() {
			raw, err := args[2].JSONStringify()
			if err != nil {
				return nil, fmt.Errorf("encode mcp args: %w", err)
			}
			if raw != "" && raw != "null" {
				if err := json.Unmarshal([]byte(raw), &callArgs); err != nil {
					return nil, fmt.Errorf("decode mcp args: %w", err)
				}
			}
		}
		res, err := e.MCP.CallTool(ctx, server, tool, callArgs)
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(res)
		if err != nil {
			return nil, err
		}
		return this.Context().ParseJSON(router.RedactSecrets(string(b))), nil
	})

	// Host bridge: llm.query(prompt, text, role)
	jsCtx.SetFunc("__pantheon_llm_query", func(this *qjs.This) (*qjs.Value, error) {
		if e.LLM == nil {
			return nil, fmt.Errorf("llm caller not configured")
		}
		args := this.Args()
		if len(args) < 1 {
			return nil, fmt.Errorf("llm.query requires (prompt, text?, role?)")
		}
		prompt := args[0].String()
		text := ""
		role := "local-instant"
		if len(args) >= 2 && !args[1].IsUndefined() && !args[1].IsNull() {
			text = args[1].String()
		}
		if len(args) >= 3 && !args[2].IsUndefined() && !args[2].IsNull() && args[2].String() != "" {
			role = args[2].String()
		}
		out, err := e.LLM.Query(ctx, role, prompt, text)
		if err != nil {
			return nil, err
		}
		return this.Context().NewString(router.RedactSecrets(out)), nil
	})

	// Host bridge: llm.map(itemsJSON, prompt, role, concurrency)
	jsCtx.SetFunc("__pantheon_llm_map", func(this *qjs.This) (*qjs.Value, error) {
		if e.LLM == nil {
			return nil, fmt.Errorf("llm caller not configured")
		}
		args := this.Args()
		if len(args) < 2 {
			return nil, fmt.Errorf("llm.map requires (items, prompt, opts?)")
		}
		itemsJSON, err := args[0].JSONStringify()
		if err != nil {
			return nil, fmt.Errorf("encode llm.map items: %w", err)
		}
		var items []any
		if err := json.Unmarshal([]byte(itemsJSON), &items); err != nil {
			return nil, fmt.Errorf("llm.map first argument must be an array: %w", err)
		}
		prompt := args[1].String()
		role := "local-instant"
		concurrency := 4
		if len(args) >= 3 && !args[2].IsUndefined() && !args[2].IsNull() && args[2].String() != "" {
			role = args[2].String()
		}
		if len(args) >= 4 && !args[3].IsUndefined() && !args[3].IsNull() {
			if c := int(args[3].Int32()); c > 0 && c <= 16 {
				concurrency = c
			}
		}

		results := make([]string, len(items))
		errs := make([]error, len(items))
		sem := make(chan struct{}, concurrency)
		var wg sync.WaitGroup
		for i, item := range items {
			wg.Add(1)
			go func(idx int, val any) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				var text string
				if s, ok := val.(string); ok {
					text = s
				} else {
					b, _ := json.Marshal(val)
					text = string(b)
				}
				out, qerr := e.LLM.Query(ctx, role, prompt, text)
				if qerr != nil {
					errs[idx] = qerr
					results[idx] = "ERROR: " + qerr.Error()
					return
				}
				results[idx] = router.RedactSecrets(out)
			}(i, item)
		}
		wg.Wait()
		for _, qerr := range errs {
			if qerr != nil {
				return nil, fmt.Errorf("llm.map failed: %w", qerr)
			}
		}
		b, _ := json.Marshal(results)
		return this.Context().ParseJSON(string(b)), nil
	})

	// Host bridge: artifacts.read(id, offset, limit)
	jsCtx.SetFunc("__pantheon_artifact_read", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return nil, fmt.Errorf("artifact store not configured")
		}
		args := this.Args()
		if len(args) < 1 {
			return nil, fmt.Errorf("artifacts.read requires (id, offset?, limit?)")
		}
		id := args[0].String()
		offset, limit := 0, 0
		if len(args) >= 2 && !args[1].IsUndefined() {
			offset = int(args[1].Int32())
		}
		if len(args) >= 3 && !args[2].IsUndefined() {
			limit = int(args[2].Int32())
		}
		_, data, err := e.Brain.Store.ReadArtifact(ctx, id, offset, limit)
		if err != nil {
			return nil, err
		}
		return this.Context().NewString(router.RedactSecrets(string(data))), nil
	})

	// Host bridge: artifacts.write(content, mime)
	jsCtx.SetFunc("__pantheon_artifact_write", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return nil, fmt.Errorf("artifact store not configured")
		}
		args := this.Args()
		if len(args) < 1 {
			return nil, fmt.Errorf("artifacts.write requires (content, mime?)")
		}
		content := router.RedactSecrets(args[0].String())
		mime := "text/plain"
		if len(args) >= 2 && !args[1].IsUndefined() && args[1].String() != "" {
			mime = args[1].String()
		}
		art, err := e.Brain.Store.SaveArtifact(ctx, req.RunID, mime, []byte(content))
		if err != nil {
			return nil, err
		}
		return this.Context().NewString(art.ID), nil
	})

	// Host bridge: pantheon.readState(project)
	jsCtx.SetFunc("__pantheon_read_state", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return this.Context().ParseJSON(`{}`), nil
		}
		projectID := req.ProjectID
		if len(this.Args()) >= 1 && !this.Args()[0].IsUndefined() && this.Args()[0].String() != "" {
			projectID = this.Args()[0].String()
		}
		state := map[string]any{}
		if projectID != "" {
			if p, err := e.Brain.Store.GetProject(ctx, projectID); err == nil {
				state["project"] = p
			}
			if tasks, err := e.Brain.Store.ListTasks(ctx, projectID, ""); err == nil {
				state["tasks"] = tasks
			}
			if cc, err := e.Brain.Store.GetCompiledContext(ctx, "project:"+projectID); err == nil {
				state["compiled_context"] = cc
			}
		} else {
			if projects, err := e.Brain.Store.ListProjects(ctx); err == nil {
				state["projects"] = projects
			}
			if inbox, err := e.Brain.Store.ListInboxTasks(ctx, false); err == nil {
				state["inbox"] = inbox
			}
		}
		b, _ := json.Marshal(state)
		return this.Context().ParseJSON(string(b)), nil
	})

	// Host bridge: pantheon.proposeClaim(obj)
	jsCtx.SetFunc("__pantheon_propose_claim", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return nil, fmt.Errorf("brain not configured")
		}
		if len(this.Args()) < 1 {
			return nil, fmt.Errorf("proposeClaim requires a claim object")
		}
		raw, err := this.Args()[0].JSONStringify()
		if err != nil {
			return nil, err
		}
		var input struct {
			Scope      string  `json:"scope"`
			Layer      string  `json:"layer"`
			Statement  string  `json:"statement"`
			Confidence float64 `json:"confidence"`
		}
		if err := json.Unmarshal([]byte(raw), &input); err != nil {
			return nil, err
		}
		scope := input.Scope
		if scope == "" {
			if req.ProjectID != "" {
				scope = "project:" + req.ProjectID
			} else {
				scope = "global"
			}
		}
		c := &brain.Claim{
			Scope:      scope,
			Layer:      brain.ClaimLayer(input.Layer),
			Statement:  router.RedactSecrets(input.Statement),
			Confidence: input.Confidence,
		}
		if err := e.Brain.Retain(ctx, c); err != nil {
			return nil, err
		}
		b, _ := json.Marshal(map[string]string{"id": c.ID})
		return this.Context().ParseJSON(string(b)), nil
	})

	// Host bridge: pantheon.emitCard(obj)
	jsCtx.SetFunc("__pantheon_emit_card", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return nil, fmt.Errorf("brain not configured")
		}
		if len(this.Args()) < 1 {
			return nil, fmt.Errorf("emitCard requires a card object")
		}
		raw, err := this.Args()[0].JSONStringify()
		if err != nil {
			return nil, err
		}
		var input struct {
			ProjectID string             `json:"project_id"`
			Title     string             `json:"title"`
			Summary   string             `json:"summary"`
			Body      string             `json:"body"`
			Options   []brain.CardOption `json:"options"`
		}
		if err := json.Unmarshal([]byte(raw), &input); err != nil {
			return nil, err
		}
		projID := input.ProjectID
		if projID == "" {
			projID = req.ProjectID
		}
		if projID == "" {
			projID = "global"
			_ = e.Brain.Store.UpsertProject(ctx, &brain.Project{ID: "global", Name: "Global", Stage: brain.StageMaintaining})
		}
		t := &brain.Task{
			ProjectID: projID,
			Title:     router.RedactSecrets(input.Title),
			Brief:     router.RedactSecrets(input.Summary),
			Kind:      brain.TaskKindHumanGate,
			Status:    brain.TaskStatusWaitingHuman,
			Priority:  20,
			Card: &brain.InboxCard{
				Summary: router.RedactSecrets(input.Summary),
				Body:    router.RedactSecrets(input.Body),
				RunID:   req.RunID,
				Options: input.Options,
			},
		}
		if err := e.Brain.Store.CreateTask(ctx, t); err != nil {
			return nil, err
		}
		b, _ := json.Marshal(map[string]string{"id": t.ID})
		return this.Context().ParseJSON(string(b)), nil
	})

	// Host bridge: pantheon.listArtifacts(projectId)
	jsCtx.SetFunc("__pantheon_list_artifacts", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return this.Context().NewString(`[]`), nil
		}
		projectID := req.ProjectID
		if len(this.Args()) >= 1 && !this.Args()[0].IsUndefined() && !this.Args()[0].IsNull() {
			projectID = strings.TrimSpace(this.Args()[0].String())
		}
		items, err := e.Brain.Store.ListArtifacts(ctx, projectID, 50)
		if err != nil {
			return nil, err
		}
		if items == nil {
			items = []brain.Artifact{}
		}
		b, _ := json.Marshal(items)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.readArtifact(id) -> { id, filename, content_type, size_bytes, text?, base64?, download_url }
	jsCtx.SetFunc("__pantheon_read_artifact", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return nil, fmt.Errorf("artifact store not configured")
		}
		if len(this.Args()) < 1 {
			return nil, fmt.Errorf("pantheon.readArtifact requires (id)")
		}
		id := strings.TrimSpace(this.Args()[0].String())
		art, data, err := e.Brain.Store.ReadArtifact(ctx, id, 0, 0)
		if err != nil {
			return nil, err
		}
		out := map[string]any{
			"id":           art.ID,
			"filename":     art.Filename,
			"content_type": art.ContentType,
			"size_bytes":   art.SizeBytes,
			"sha256":       art.SHA256,
			"download_url": art.DownloadURL,
		}
		isText := strings.HasPrefix(art.ContentType, "text/") ||
			strings.Contains(art.ContentType, "json") ||
			strings.Contains(art.ContentType, "xml") ||
			strings.Contains(art.ContentType, "yaml") ||
			strings.Contains(art.ContentType, "javascript") ||
			strings.Contains(art.ContentType, "csv")
		if (isText || utf8.Valid(data)) && len(data) <= 2<<20 && !bytes.ContainsRune(data, 0) {
			out["text"] = router.RedactSecrets(string(data))
		} else {
			out["base64"] = base64.StdEncoding.EncodeToString(data)
		}
		b, _ := json.Marshal(out)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.saveArtifact(filename, content, contentType, projectId)
	jsCtx.SetFunc("__pantheon_save_artifact", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return nil, fmt.Errorf("artifact store not configured")
		}
		args := this.Args()
		if len(args) < 2 {
			return nil, fmt.Errorf("pantheon.saveArtifact requires (filename, content, contentType?, projectId?)")
		}
		filename := strings.TrimSpace(args[0].String())
		var data []byte
		if args[1].IsObject() {
			raw, err := args[1].JSONStringify()
			if err != nil {
				return nil, fmt.Errorf("encode content object: %w", err)
			}
			var obj struct {
				Base64 string `json:"base64"`
			}
			if err := json.Unmarshal([]byte(raw), &obj); err == nil && obj.Base64 != "" {
				dec, derr := base64.StdEncoding.DecodeString(obj.Base64)
				if derr != nil {
					return nil, fmt.Errorf("decode base64 content: %w", derr)
				}
				data = dec
			} else {
				data = []byte(router.RedactSecrets(raw))
			}
		} else {
			data = []byte(router.RedactSecrets(args[1].String()))
		}

		contentType := ""
		if len(args) >= 3 && !args[2].IsUndefined() && !args[2].IsNull() {
			contentType = strings.TrimSpace(args[2].String())
		}
		if contentType == "" {
			if ext := filepath.Ext(filename); ext != "" {
				if guessed := mime.TypeByExtension(ext); guessed != "" {
					contentType = guessed
				}
			}
		}
		if contentType == "" {
			contentType = http.DetectContentType(data)
		}

		projectID := req.ProjectID
		if len(args) >= 4 && !args[3].IsUndefined() && !args[3].IsNull() && strings.TrimSpace(args[3].String()) != "" {
			projectID = strings.TrimSpace(args[3].String())
		}

		art, err := e.Brain.Store.SaveFileArtifact(ctx, projectID, req.RunID, filename, contentType, data)
		if err != nil {
			return nil, err
		}
		b, _ := json.Marshal(map[string]any{
			"id":           art.ID,
			"filename":     art.Filename,
			"content_type": art.ContentType,
			"size_bytes":   art.SizeBytes,
			"sha256":       art.SHA256,
			"download_url": art.DownloadURL,
		})
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.listProjects()
	jsCtx.SetFunc("__pantheon_list_projects", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return this.Context().NewString(`[]`), nil
		}
		projects, err := e.Brain.Store.ListProjects(ctx)
		if err != nil {
			return nil, err
		}
		if projects == nil {
			projects = []brain.Project{}
		}
		b, _ := json.Marshal(projects)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.createProject({id?, name, repo_url?, default_branch?, stage?})
	jsCtx.SetFunc("__pantheon_create_project", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil || e.Brain.Store == nil {
			return nil, fmt.Errorf("brain store not configured")
		}
		if len(this.Args()) < 1 {
			return nil, fmt.Errorf("pantheon.createProject requires a project spec object")
		}
		raw, err := this.Args()[0].JSONStringify()
		if err != nil {
			return nil, err
		}
		var spec struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			RepoURL       string `json:"repo_url"`
			DefaultBranch string `json:"default_branch"`
			Stage         string `json:"stage"`
		}
		if err := json.Unmarshal([]byte(raw), &spec); err != nil {
			return nil, fmt.Errorf("decode createProject spec: %w", err)
		}
		id := slugifyProjectID(spec.ID)
		if id == "" {
			id = slugifyProjectID(spec.Name)
		}
		if id == "" {
			return nil, fmt.Errorf("pantheon.createProject requires id or name")
		}
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			name = id
		}
		branch := strings.TrimSpace(spec.DefaultBranch)
		if branch == "" {
			branch = "main"
		}
		stage := normalizeProjectStage(spec.Stage)
		p := &brain.Project{
			ID:            id,
			Name:          name,
			Stage:         stage,
			RepoURL:       strings.TrimSpace(spec.RepoURL),
			DefaultBranch: branch,
		}
		if err := e.Brain.Store.UpsertProject(ctx, p); err != nil {
			return nil, err
		}
		if stored, gerr := e.Brain.Store.GetProject(ctx, id); gerr == nil && stored != nil {
			p = stored
		}
		b, _ := json.Marshal(p)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.getProject(id)
	jsCtx.SetFunc("__pantheon_get_project", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil || e.Brain.Store == nil {
			return this.Context().NewString(`null`), nil
		}
		if len(this.Args()) < 1 {
			return nil, fmt.Errorf("pantheon.getProject requires (id)")
		}
		pid := strings.TrimSpace(this.Args()[0].String())
		if pid == "" {
			return this.Context().NewString(`null`), nil
		}
		p, err := e.Brain.Store.GetProject(ctx, pid)
		if err != nil || p == nil {
			return this.Context().NewString(`null`), nil
		}
		b, _ := json.Marshal(p)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.deleteProject(id)
	jsCtx.SetFunc("__pantheon_delete_project", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil || e.Brain.Store == nil {
			return nil, fmt.Errorf("brain store not configured")
		}
		if len(this.Args()) < 1 {
			return nil, fmt.Errorf("pantheon.deleteProject requires (id)")
		}
		pid := strings.TrimSpace(this.Args()[0].String())
		if pid == "" {
			return nil, fmt.Errorf("pantheon.deleteProject requires non-empty id")
		}
		if err := e.Brain.Store.DeleteProject(ctx, pid); err != nil {
			return nil, err
		}
		b, _ := json.Marshal(map[string]any{"deleted": true, "id": pid})
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.readProjectResume(projectId)
	jsCtx.SetFunc("__pantheon_read_project_resume", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return this.Context().NewString(`null`), nil
		}
		pid := req.ProjectID
		if len(this.Args()) >= 1 && !this.Args()[0].IsUndefined() && strings.TrimSpace(this.Args()[0].String()) != "" {
			pid = strings.TrimSpace(this.Args()[0].String())
		}
		if pid == "" {
			return this.Context().NewString(`null`), nil
		}
		p, err := e.Brain.Store.GetProject(ctx, pid)
		if err != nil || p == nil || p.Resume == nil {
			return this.Context().NewString(`null`), nil
		}
		b, _ := json.Marshal(p.Resume)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.recall(query, scope?, limit?)
	jsCtx.SetFunc("__pantheon_recall", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return this.Context().NewString(`[]`), nil
		}
		args := this.Args()
		if len(args) < 1 {
			return nil, fmt.Errorf("pantheon.recall requires (query, scope?, limit?)")
		}
		query := strings.TrimSpace(args[0].String())
		scope := ""
		if len(args) >= 2 && !args[1].IsUndefined() && !args[1].IsNull() {
			scope = strings.TrimSpace(args[1].String())
		} else if req.ProjectID != "" {
			scope = "project:" + req.ProjectID
		}
		limit := 10
		if len(args) >= 3 && !args[2].IsUndefined() && !args[2].IsNull() {
			if n := int(args[2].Int32()); n > 0 && n <= 50 {
				limit = n
			}
		}
		claims, err := e.Brain.Recall(ctx, scope, query, limit)
		if err != nil {
			return nil, err
		}
		if claims == nil {
			claims = []brain.Claim{}
		}
		b, _ := json.Marshal(claims)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.startRun(projectId, prompt, repoUrl?)
	jsCtx.SetFunc("__pantheon_start_run", func(this *qjs.This) (*qjs.Value, error) {
		args := this.Args()
		if len(args) < 2 {
			return nil, fmt.Errorf("pantheon.startRun requires (projectId, prompt, repoUrl?)")
		}
		projectID := strings.TrimSpace(args[0].String())
		prompt := strings.TrimSpace(args[1].String())
		repoURL := ""
		if len(args) >= 3 && !args[2].IsUndefined() && !args[2].IsNull() {
			repoURL = strings.TrimSpace(args[2].String())
		}
		if projectID == "" {
			projectID = req.ProjectID
		}
		if projectID == "" || prompt == "" {
			return nil, fmt.Errorf("pantheon.startRun requires non-empty projectId and prompt")
		}
		if e.Runs != nil {
			run, err := e.Runs.StartRun(ctx, projectID, prompt, repoURL)
			if err != nil {
				return nil, err
			}
			b, _ := json.Marshal(run)
			return this.Context().NewString(string(b)), nil
		}
		if e.Brain == nil || e.Brain.Store == nil {
			return nil, fmt.Errorf("run starter not configured")
		}
		run := &brain.Run{
			ID:        brain.NewID(),
			ProjectID: projectID,
			Status:    "queued",
			StartedAt: time.Now().UTC(),
		}
		if err := e.Brain.Store.UpsertRun(ctx, run); err != nil {
			return nil, err
		}
		b, _ := json.Marshal(run)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.getRun(runId)
	jsCtx.SetFunc("__pantheon_get_run", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil || e.Brain.Store == nil {
			return this.Context().NewString(`null`), nil
		}
		args := this.Args()
		if len(args) < 1 {
			return nil, fmt.Errorf("pantheon.getRun requires (runId)")
		}
		runID := strings.TrimSpace(args[0].String())
		if runID == "" {
			return this.Context().NewString(`null`), nil
		}
		run, err := e.Brain.Store.GetRun(ctx, runID)
		if err != nil || run == nil {
			return this.Context().NewString(`null`), nil
		}
		steps, _ := e.Brain.Store.ListRunSteps(ctx, runID)
		steers, _ := e.Brain.Store.ListRunSteers(ctx, runID)
		if steps == nil {
			steps = []brain.RunStep{}
		}
		if steers == nil {
			steers = []brain.RunSteer{}
		}
		b, _ := json.Marshal(map[string]any{
			"run":    run,
			"steps":  steps,
			"steers": steers,
		})
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.listInbox()
	jsCtx.SetFunc("__pantheon_list_inbox", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil || e.Brain.Store == nil {
			return this.Context().NewString(`[]`), nil
		}
		cards, err := e.Brain.Store.ListInboxTasks(ctx, false)
		if err != nil {
			return nil, err
		}
		if cards == nil {
			cards = []brain.Task{}
		}
		b, _ := json.Marshal(cards)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.recallAcrossProjects(query, limit)
	jsCtx.SetFunc("__pantheon_recall_across_projects", func(this *qjs.This) (*qjs.Value, error) {
		if e.Brain == nil {
			return this.Context().NewString(`[]`), nil
		}
		args := this.Args()
		if len(args) < 1 {
			return nil, fmt.Errorf("pantheon.recallAcrossProjects requires (query, limit?)")
		}
		query := strings.TrimSpace(args[0].String())
		limit := 10
		if len(args) >= 2 && !args[1].IsUndefined() {
			if n := int(args[1].Int32()); n > 0 && n <= 50 {
				limit = n
			}
		}
		claims, err := e.Brain.Recall(ctx, "", query, limit)
		if err != nil {
			return nil, err
		}
		if claims == nil {
			claims = []brain.Claim{}
		}
		b, _ := json.Marshal(claims)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: pantheon.readSkill(name) — lazy-loads SKILL.md from project meta or /data/skills/<name>/SKILL.md
	jsCtx.SetFunc("__pantheon_read_skill", func(this *qjs.This) (*qjs.Value, error) {
		args := this.Args()
		if len(args) < 1 {
			return nil, fmt.Errorf("pantheon.readSkill requires (name)")
		}
		name := filepath.Base(strings.TrimSpace(args[0].String()))
		if name == "" || name == "." || name == "/" {
			return this.Context().NewString(`null`), nil
		}
		var content string
		if e.Brain != nil && e.Brain.Store != nil {
			if req.ProjectID != "" {
				content, _ = e.Brain.Store.GetMeta(ctx, "skill:"+req.ProjectID+":"+name)
			}
			if content == "" {
				content, _ = e.Brain.Store.GetMeta(ctx, "skill:global:"+name)
			}
		}
		if content == "" {
			skillsRoot := os.Getenv("PANTHEON_SKILLS_DIR")
			if skillsRoot == "" {
				skillsRoot = "/data/skills"
			}
			if raw, err := os.ReadFile(filepath.Join(skillsRoot, name, "SKILL.md")); err == nil {
				content = string(raw)
			}
		}
		if strings.TrimSpace(content) == "" {
			return this.Context().NewString(`null`), nil
		}
		b, _ := json.Marshal(map[string]string{
			"name":    name,
			"content": router.RedactSecrets(content),
		})
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: web.fetch(url, maxChars)
	jsCtx.SetFunc("__pantheon_web_fetch", func(this *qjs.This) (*qjs.Value, error) {
		wc := e.Web
		if wc == nil {
			wc = NewWebClient("")
		}
		args := this.Args()
		if len(args) < 1 {
			return nil, fmt.Errorf("web.fetch requires (url, maxChars?)")
		}
		maxChars := 12000
		if len(args) >= 2 && !args[1].IsUndefined() {
			if n := int(args[1].Int32()); n > 0 {
				maxChars = n
			}
		}
		res, err := wc.Fetch(ctx, args[0].String(), maxChars)
		if err != nil {
			return nil, err
		}
		res.Text = router.RedactSecrets(res.Text)
		b, _ := json.Marshal(res)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: web.search(query, limit)
	jsCtx.SetFunc("__pantheon_web_search", func(this *qjs.This) (*qjs.Value, error) {
		wc := e.Web
		if wc == nil {
			wc = NewWebClient("")
		}
		args := this.Args()
		if len(args) < 1 {
			return nil, fmt.Errorf("web.search requires (query, limit?)")
		}
		limit := 5
		if len(args) >= 2 && !args[1].IsUndefined() {
			if n := int(args[1].Int32()); n > 0 {
				limit = n
			}
		}
		hits, err := wc.Search(ctx, args[0].String(), limit)
		if err != nil {
			return nil, err
		}
		if hits == nil {
			hits = []WebSearchHit{}
		}
		b, _ := json.Marshal(hits)
		return this.Context().NewString(string(b)), nil
	})

	// Host bridge: Mouth-only local.* tools (STRICTLY only bound when an active LocalBridge is in ctx).
	localSetup := ""
	if bridge := LocalBridgeFromContext(ctx); bridge != nil {
		jsCtx.SetFunc("__pantheon_local_call", func(this *qjs.This) (*qjs.Value, error) {
			args := this.Args()
			if len(args) < 1 {
				return nil, fmt.Errorf("local call requires (method, argsJSON?)")
			}
			method := strings.TrimSpace(args[0].String())
			callArgs := map[string]any{}
			if len(args) >= 2 && !args[1].IsUndefined() && !args[1].IsNull() {
				_ = json.Unmarshal([]byte(args[1].String()), &callArgs)
			}
			resp, err := bridge.Call(ctx, LocalToolRequest{
				Method: method,
				Args:   callArgs,
			})
			if err != nil {
				return nil, err
			}
			if !resp.OK {
				msg := strings.TrimSpace(resp.Error)
				if msg == "" {
					msg = "local tool call failed"
				}
				return nil, fmt.Errorf("%s", msg)
			}
			b, err := json.Marshal(resp.Result)
			if err != nil {
				return nil, err
			}
			return this.Context().NewString(string(b)), nil
		})
		localSetup = `
globalThis.local = {
  readFile: function(path) { return JSON.parse(__pantheon_local_call("readFile", JSON.stringify({ path: String(path || "") }))); },
  batchRead: function(paths) { return JSON.parse(__pantheon_local_call("batchRead", JSON.stringify({ paths: Array.isArray(paths) ? paths.map(function(p) { return String(p || ""); }) : [] }))); },
  listDir: function(path) { return JSON.parse(__pantheon_local_call("listDir", JSON.stringify({ path: String(path || "") }))); },
  writeFile: function(path, content) { return JSON.parse(__pantheon_local_call("writeFile", JSON.stringify({ path: String(path || ""), content: String(content || "") }))); },
  batchWrite: function(files) { return JSON.parse(__pantheon_local_call("batchWrite", JSON.stringify({ files: Array.isArray(files) ? files : [] }))); },
  exec: function(cmd, opts) {
    var payload = { cmd: String(cmd || "") };
    if (opts && typeof opts === "object") {
      if (opts.cwd) payload.cwd = String(opts.cwd);
      if (opts.timeout_ms) payload.timeout_ms = Number(opts.timeout_ms);
    }
    return JSON.parse(__pantheon_local_call("exec", JSON.stringify(payload)));
  }
};`
	}

	// Build JS global ergonomics: console, mcp proxy (with real server names on Object.keys(mcp)), llm, artifacts, pantheon, and approved recipes.
	var mcpServersJSON = "[]"
	if e.MCP != nil {
		if srvs := e.MCP.Servers(); len(srvs) > 0 {
			if b, err := json.Marshal(srvs); err == nil {
				mcpServersJSON = string(b)
			}
		}
	}
	var recipeSetup strings.Builder
	if e.Brain != nil {
		if recipes, err := e.Brain.Store.ListRecipes(ctx, true); err == nil {
			for _, r := range recipes {
				recipeSetup.WriteString(fmt.Sprintf("recipes[%q] = function(args) { %s };\n", r.Name, r.CodeJS))
			}
		}
	}

	prelude := fmt.Sprintf(`
globalThis.console = {
  log: function(...args) { __pantheon_log(...args); },
  info: function(...args) { __pantheon_log(...args); },
  warn: function(...args) { __pantheon_log("[warn]", ...args); },
  error: function(...args) { __pantheon_log("[error]", ...args); }
};
const __makeMCPServerProxy = function(serverName) {
  return new Proxy({}, {
    get: function(_, toolProp) {
      if (typeof toolProp !== "string") return undefined;
      return function(args) {
        return __pantheon_mcp_call(serverName, toolProp, args || {});
      };
    }
  });
};
const __mcpTarget = {
  call: function(server, tool, args) {
    return __pantheon_mcp_call(server, tool, args || {});
  }
};
const __mcpServers = %s;
for (let i = 0; i < __mcpServers.length; i++) {
  const srv = __mcpServers[i];
  if (srv && !(srv in __mcpTarget)) {
    __mcpTarget[srv] = __makeMCPServerProxy(srv);
  }
}
globalThis.mcp = new Proxy(__mcpTarget, {
  get: function(target, serverProp) {
    if (serverProp in target) return target[serverProp];
    if (typeof serverProp !== "string") return undefined;
    return __makeMCPServerProxy(serverProp);
  }
});
globalThis.llm = {
  query: function(prompt, text, role) {
    return __pantheon_llm_query(prompt, text || "", role || "fast");
  },
  map: function(items, prompt, opts) {
    opts = opts || {};
    return __pantheon_llm_map(items, prompt, opts.role || "fast", opts.concurrency || 4);
  }
};
globalThis.artifacts = {
  read: function(id, offset, limit) {
    return __pantheon_artifact_read(id, offset || 0, limit || 0);
  },
  write: function(content, mime) {
    return __pantheon_artifact_write(String(content), mime || "text/plain");
  }
};
globalThis.pantheon = {
  readState: function(project) { return __pantheon_read_state(project || ""); },
  createProject: function(spec) { return JSON.parse(__pantheon_create_project(spec || {})); },
  listProjects: function() { return JSON.parse(__pantheon_list_projects()); },
  getProject: function(id) { return JSON.parse(__pantheon_get_project(String(id || ""))); },
  deleteProject: function(id) { return JSON.parse(__pantheon_delete_project(String(id || ""))); },
  readProjectResume: function(projectId) { return JSON.parse(__pantheon_read_project_resume(projectId || "")); },
  recall: function(query, scope, limit) { return JSON.parse(__pantheon_recall(String(query || ""), scope === undefined || scope === null ? "" : String(scope), limit || 10)); },
  retain: function(statementOrClaim, scope, layer, confidence) {
    if (statementOrClaim && typeof statementOrClaim === "object") {
      return __pantheon_propose_claim(statementOrClaim);
    }
    return __pantheon_propose_claim({
      statement: String(statementOrClaim || ""),
      scope: scope ? String(scope) : "",
      layer: layer ? String(layer) : "",
      confidence: typeof confidence === "number" ? confidence : 0
    });
  },
  recallAcrossProjects: function(query, limit) { return JSON.parse(__pantheon_recall_across_projects(String(query || ""), limit || 10)); },
  startRun: function(projectId, prompt, repoUrl) { return JSON.parse(__pantheon_start_run(String(projectId || ""), String(prompt || ""), repoUrl ? String(repoUrl) : "")); },
  getRun: function(runId) { return JSON.parse(__pantheon_get_run(String(runId || ""))); },
  listInbox: function() { return JSON.parse(__pantheon_list_inbox()); },
  readSkill: function(name) { return JSON.parse(__pantheon_read_skill(String(name || ""))); },
  webFetch: function(url, maxChars) { return JSON.parse(__pantheon_web_fetch(String(url), maxChars || 12000)); },
  webSearch: function(query, limit) { return JSON.parse(__pantheon_web_search(String(query), limit || 5)); },
  proposeClaim: function(claim) { return __pantheon_propose_claim(claim); },
  emitCard: function(card) { return __pantheon_emit_card(card); },
  listArtifacts: function(projectId) { return JSON.parse(__pantheon_list_artifacts(projectId || "")); },
  readArtifact: function(id) { return JSON.parse(__pantheon_read_artifact(String(id))); },
  saveArtifact: function(filename, content, contentType, projectId) {
    return JSON.parse(__pantheon_save_artifact(String(filename), content, contentType || "", projectId || ""));
  }
};
globalThis.web = {
  fetch: function(url, maxChars) { return JSON.parse(__pantheon_web_fetch(String(url), maxChars || 12000)); },
  search: function(query, limit) { return JSON.parse(__pantheon_web_search(String(query), limit || 5)); }
};
globalThis.recipes = {};
%s
%s
`, mcpServersJSON, localSetup, recipeSetup.String())

	if _, err := jsCtx.Eval("prelude.js", qjs.Code(prelude)); err != nil {
		return fmt.Errorf("init isolate prelude: %w", err)
	}
	return nil
}

var nonSlugRe = regexp.MustCompile(`[^a-z0-9-]+`)

func slugifyProjectID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = nonSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	return s
}

func normalizeProjectStage(raw string) brain.ProjectStage {
	s := brain.ProjectStage(strings.ToLower(strings.TrimSpace(raw)))
	if brain.ValidStage(s) {
		return s
	}
	return brain.StageSpark
}
