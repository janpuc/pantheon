package codemode

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	MaxInlineOutputBytes    = 24576
	MaxModelToolResultBytes = 24 << 10
	DefaultTimeoutMs        = 30000
	IsolateMemoryLimitBytes = 64 * 1024 * 1024
	DefaultIsolatePoolSize  = 3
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
	if os.MkdirAll(dir, 0o700) != nil {
		return ""
	}
	return dir
}

type LLMCaller interface {
	Query(ctx context.Context, role, prompt, text string) (string, error)
	// Ask puts one question to one exact configured model, for comparing models.
	Ask(ctx context.Context, model, prompt, text string) (string, error)
}

// Reject only single, clearly informational questions. Ambiguous requests stay with the Mouth policy.
func pureRunQuestion(brief string) bool {
	brief = strings.ToLower(strings.TrimSpace(brief))
	if !strings.HasSuffix(brief, "?") || strings.ContainsAny(strings.TrimSuffix(brief, "?"), "\r\n?!") || strings.Contains(brief, ". ") {
		return false
	}
	for _, request := range []string{"why don't you ", "why not ", "why can't you ", " and can you ", " and could you ", " and please "} {
		if strings.Contains(brief, request) {
			return false
		}
	}
	for _, prefix := range []string{"what is ", "what are ", "what does ", "what would ", "why ", "how does ", "how do i ", "how can i ", "how did ", "where is ", "where are ", "when did ", "which ", "should we ", "should i ", "is there ", "can you explain "} {
		if strings.HasPrefix(brief, prefix) {
			return true
		}
	}
	return false
}

type runOriginKey struct{}

func WithRunOrigin(ctx context.Context, origin *brain.RunOrigin) context.Context {
	return context.WithValue(ctx, runOriginKey{}, origin)
}

func RunOriginFromContext(ctx context.Context) *brain.RunOrigin {
	origin, ok := ctx.Value(runOriginKey{}).(*brain.RunOrigin)
	if !ok || origin == nil {
		return nil
	}
	return origin
}

type spaceIDKey struct{}

// WithSpaceID binds a Code Mode context to one Space for MCP route ACL checks.
func WithSpaceID(ctx context.Context, spaceID string) context.Context {
	return context.WithValue(ctx, spaceIDKey{}, strings.TrimSpace(spaceID))
}

type changeActorKey struct{}

// WithChangeActor binds an explicit Forge landing actor to a context.
func WithChangeActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, changeActorKey{}, strings.TrimSpace(actor))
}

// ChangeActorFromContext returns the explicit Forge landing actor bound to ctx, if any.
func ChangeActorFromContext(ctx context.Context) string {
	actor, _ := ctx.Value(changeActorKey{}).(string)
	return strings.TrimSpace(actor)
}

type mcpRoutePolicyKey struct{}

// WithMCPRoutePolicy overrides the Space MCP route policy for one Code Mode context.
// Forked children use it to enforce the intersection of parent and target route ACLs.
func WithMCPRoutePolicy(ctx context.Context, policy *brain.ProjectManifest) context.Context {
	if policy == nil {
		return ctx
	}
	copy := *policy
	copy.AllowedMCPRoutes = append([]string(nil), policy.AllowedMCPRoutes...)
	return context.WithValue(ctx, mcpRoutePolicyKey{}, &copy)
}

func mcpRoutePolicyFromContext(ctx context.Context) *brain.ProjectManifest {
	policy, _ := ctx.Value(mcpRoutePolicyKey{}).(*brain.ProjectManifest)
	return policy
}

// SpaceIDFromContext resolves the active Space from WithSpaceID or a RunOrigin.
func SpaceIDFromContext(ctx context.Context) string {
	if id, ok := ctx.Value(spaceIDKey{}).(string); ok && strings.TrimSpace(id) != "" {
		return strings.TrimSpace(id)
	}
	if origin := RunOriginFromContext(ctx); origin != nil {
		return strings.TrimSpace(origin.ProjectID)
	}
	return ""
}

func (e *Engine) manifestForSpace(ctx context.Context, spaceID string) (brain.ProjectManifest, bool, error) {
	spaceID = strings.TrimSpace(spaceID)
	if policy := mcpRoutePolicyFromContext(ctx); policy != nil {
		return *policy, policy.MCPRoutesConfigured, nil
	}
	if spaceID == "" {
		return brain.ProjectManifest{}, false, nil
	}
	if e.Brain == nil || e.Brain.Store == nil {
		return brain.ProjectManifest{MCPRoutesConfigured: true}, true, nil
	}
	project, err := e.Brain.Store.GetProject(ctx, spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		// A bound Space that cannot be found must deny every MCP route.
		return brain.ProjectManifest{MCPRoutesConfigured: true}, true, nil
	}
	if err != nil {
		return brain.ProjectManifest{MCPRoutesConfigured: true}, true, err
	}
	if project == nil {
		return brain.ProjectManifest{MCPRoutesConfigured: true}, true, nil
	}
	return project.Manifest, project.Manifest.MCPRoutesConfigured, nil
}

func (e *Engine) mcpRouteAllowed(ctx context.Context, spaceID, route string) (bool, error) {
	manifest, configured, err := e.manifestForSpace(ctx, spaceID)
	if err != nil {
		return false, err
	}
	if !configured {
		return true, nil
	}
	return manifest.AllowsMCPRoute(route), nil
}

func (e *Engine) allowedMCPServers(ctx context.Context, spaceID string) []string {
	if e.MCP == nil {
		return nil
	}
	servers := e.MCP.Servers()
	manifest, configured, err := e.manifestForSpace(ctx, spaceID)
	if err != nil {
		return nil
	}
	if !configured {
		return servers
	}
	out := make([]string, 0, len(servers))
	for _, server := range servers {
		if manifest.AllowsMCPRoute(server) {
			out = append(out, server)
		}
	}
	return out
}

func (e *Engine) lineageHasPurpose(ctx context.Context, agentID, purpose string) bool {
	purpose = strings.ToLower(strings.TrimSpace(purpose))
	if purpose == "" || strings.TrimSpace(agentID) == "" || e.Brain == nil || e.Brain.Store == nil {
		return false
	}
	seen := map[string]bool{}
	id := strings.TrimSpace(agentID)
	for id != "" && !seen[id] && len(seen) < 64 {
		seen[id] = true
		ag, err := e.Brain.Store.GetAgent(ctx, id)
		if err != nil || ag == nil {
			break
		}
		if strings.EqualFold(strings.TrimSpace(ag.Purpose), purpose) {
			return true
		}
		id = strings.TrimSpace(ag.ParentID)
	}
	return false
}

func (e *Engine) crossSpaceRunPolicy(ctx context.Context, parentSpace, targetSpace string) (*brain.ProjectManifest, error) {
	if parentSpace == "" {
		return nil, fmt.Errorf("A parent Space is required to start a run in Space %s", targetSpace)
	}
	if e.Brain == nil || e.Brain.Store == nil {
		return nil, fmt.Errorf("brain store is not configured for cross-Space startRun")
	}
	parentProject, err := e.Brain.Store.GetProject(ctx, parentSpace)
	if err != nil {
		return nil, fmt.Errorf("load parent Space %s: %w", parentSpace, err)
	}
	targetProject, err := e.Brain.Store.GetProject(ctx, targetSpace)
	if err != nil {
		return nil, fmt.Errorf("load target Space %s: %w", targetSpace, err)
	}
	if parentProject == nil || targetProject == nil {
		return nil, fmt.Errorf("Space lookup failed for cross-Space startRun")
	}
	if parentProject.Manifest.AllowsForkTarget(targetSpace) {
		return nil, nil
	}
	policy := parentProject.Manifest.IntersectMCPRoutes(targetProject.Manifest)
	if policy.MCPRoutesConfigured && len(policy.AllowedMCPRoutes) == 0 {
		return nil, fmt.Errorf("Starting a run in Space %s from Space %s is denied because they share no allowed MCP routes", targetSpace, parentSpace)
	}
	return &policy, nil
}

type RunStarter interface {
	StartRun(context.Context, StartRunRequest) (*brain.Run, error)
}

// StartRunRequest includes the parent lineage and route policy for child runs.
type StartRunRequest struct {
	ProjectID        string
	Prompt           string
	RepoURL          string
	Budget           brain.RunBudget
	Live             bool
	ParentRunID      string
	InheritedPurpose string
	MCPRoutePolicy   *brain.ProjectManifest
	Title            string
	Model            string
	Role             string
	RetryOf          string
	// SeedFiles and SeedDeleted carry a rescued run's edits into a fresh workspace.
	SeedFiles   map[string]string
	SeedDeleted []string
}

type RunCanceller interface {
	CancelRun(ctx context.Context, runID, reason string) (*brain.Run, error)
}

// BlockedAnswerer answers an open Blocked item or question for the user.
type BlockedAnswerer interface {
	AnswerBlocked(ctx context.Context, id string, answer json.RawMessage) (*brain.BlockedItem, error)
}

// RunSteerer sends a note to a running agent. It reads the note at its next step, or at once.
type RunSteerer interface {
	SteerRunImmediate(ctx context.Context, runID, message string, immediate bool) (*brain.RunSteer, error)
}

type ForgeController interface {
	LandChange(ctx context.Context, changeID string) (any, error)
	UndoChange(ctx context.Context, changeID string) (any, error)
	PushSpace(ctx context.Context, spaceID string) (any, error)
	SyncSpace(ctx context.Context, spaceID string) (any, error)
	TagSpace(ctx context.Context, spaceID, tag, message string) (any, error)
	GitLog(ctx context.Context, spaceID string, limit int) (string, error)
	GitShow(ctx context.Context, spaceID, ref string) (string, error)
	GitRead(ctx context.Context, spaceID, path, ref string) (string, error)
}

// MultiRepoForgeController is optionally implemented by ForgeController to support repo-scoped operations.
type MultiRepoForgeController interface {
	PushSpaceRepo(ctx context.Context, spaceID, repoAlias string) (any, error)
	SyncSpaceRepo(ctx context.Context, spaceID, repoAlias string) (any, error)
	TagSpaceRepo(ctx context.Context, spaceID, repoAlias, tag, message string) (any, error)
}

// MakeLiveInput deploys the landed source of a Space and verifies it, from Code Mode.
type MakeLiveInput struct {
	SpaceID string `json:"space_id"`
	Slug    string `json:"slug,omitempty"`
	DryRun  bool   `json:"dry_run,omitempty"`
}

type FlowController interface {
	MakeSpaceLive(ctx context.Context, in MakeLiveInput) (any, error)
}

type ExecRequest struct {
	Code      string `json:"code"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	// Model is the exact model that is running this code. Notes it leaves carry it.
	Model string `json:"model,omitempty"`
	// Repo holds the read only repository tools of the Agent running this code. They become
	// the repo namespace, so one script can read many files and searches in parallel.
	Repo map[string]func(context.Context, json.RawMessage) (string, error) `json:"-"`
}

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
	Forge ForgeController
	Flow  FlowController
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
	// APIGet backs pantheon.get with read only Pantheon API paths.
	APIGet APIGetter
}

// APIGetter reads one local Pantheon API path for pantheon.get. The server sets it and keeps
// the list of readable paths.
type APIGetter func(ctx context.Context, path string) (string, error)

func NewEngine(b *brain.Engine, mcpClient MCPClient, llm LLMCaller) *Engine {
	return &Engine{Brain: b, MCP: mcpClient, LLM: llm, Web: NewWebClient(""), poolSize: DefaultIsolatePoolSize}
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

func (e *Engine) WarmPool() {
	if e == nil {
		return
	}
	e.poolMu.Lock()
	defer e.poolMu.Unlock()
	if !e.poolClosed {
		e.ensurePoolInitLocked()
		e.scheduleRefillLocked()
	}
}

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
	cancel, ch := e.poolCancel, e.poolCh
	e.poolMu.Unlock()
	if cancel != nil {
		cancel()
	}
	e.poolWG.Wait()
	for ch != nil {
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

func (e *Engine) PoolReadyCount() int {
	if e == nil {
		return 0
	}
	e.poolMu.Lock()
	ch := e.poolCh
	e.poolMu.Unlock()
	return len(ch)
}

func (e *Engine) newIsolate(ctx context.Context, maxExecMs int, cacheDir string) (*pooledIsolate, error) {
	swOut, swErr := &swappableWriter{}, &swappableWriter{}
	rt, err := qjs.New(qjs.Option{
		Context: ctx, MemoryLimit: IsolateMemoryLimitBytes, MaxStackSize: 1024 * 1024,
		MaxExecutionTime: maxExecMs, CacheDir: cacheDir, Stdout: swOut, Stderr: swErr,
	})
	if err != nil {
		return nil, err
	}
	return &pooledIsolate{rt: rt, stdout: swOut, stderr: swErr}, nil
}

func (e *Engine) scheduleRefillLocked() {
	if e.poolClosed || !e.poolInited {
		return
	}
	cacheDir, poolCtx, poolCh := e.poolCacheDir, e.poolCtx, e.poolCh
	for needed := e.poolSize - len(e.poolCh) - e.poolInFlight; needed > 0; needed-- {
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
	if timeoutMs < 10000 || timeoutMs > DefaultTimeoutMs {
		return e.newIsolate(runCtx, timeoutMs, resolveQJSCacheDir())
	}
	e.poolMu.Lock()
	var iso *pooledIsolate
	if !e.poolClosed {
		e.ensurePoolInitLocked()
		select {
		case iso = <-e.poolCh:
		default:
		}
		e.scheduleRefillLocked()
	}
	cacheDir := e.poolCacheDir
	e.poolMu.Unlock()
	if iso != nil {
		return iso, nil
	}
	return e.newIsolate(runCtx, timeoutMs, cacheDir)
}

const baseAPIDecls = `// Pantheon Code Mode API declarations
declare const llm: {
  query(prompt: string, text?: string, role?: 'fast' | 'code' | 'deep' | 'chat'): string;
  // Ask one exact configured model. Use it twice to compare two models.
  ask(model: string, prompt: string, text?: string): string;
  map(items: any[], prompt: string, opts?: { role?: 'fast' | 'code' | 'deep' | 'chat'; concurrency?: number }): string[];
};
declare const artifacts: {
  read(id: string, offset?: number, limit?: number): string;
  write(content: string, mime?: string): string;
};
declare const pantheon: {
  readState(project?: string): any;
  createProject(spec: { id?: string; name: string; repo_url?: string; default_branch?: string; stage?: string }): { id: string; name: string; stage: string; repo_url?: string; default_branch?: string };
  listProjects(): Array<{ id: string; name: string; stage: string; repo_url?: string; repos?: any[]; resume?: any }>;
  getProject(id: string): { id: string; name: string; stage: string; repo_url?: string; default_branch?: string; repos?: any[]; resume?: any } | null;
  deleteProject(id: string): { deleted: boolean; id: string };
  readProjectResume(projectId: string): { current_state: string; last_verified_artifact?: string; next_suggested_action: string } | null;
  recall(query: string, scope?: string, limit?: number): Array<{ id: string; scope: string; layer: string; statement: string; score: number }>;
  retain(statementOrClaim: string | { scope?: string; layer?: string; statement: string; confidence?: number; about?: string[] }, scope?: string, layer?: string, confidence?: number): { id: string };
  // Leave a note on the message board for the next run. about names other Spaces that should read it too.
  post(note: string, about?: string[]): { id: string };
  // List or audit notes on the message board, filtered by scope, author or exact model.
  listNotes(opts?: { scope?: string; author?: string; model?: string; limit?: number; all?: boolean }): Array<{ id: string; scope: string; layer: string; statement: string; author?: string; model?: string; about?: string[] }>;
  recallAcrossProjects(query: string, limit?: number): Array<{ id: string; scope: string; layer: string; statement: string; score: number }>;
  // Start a worker only when the user asks to change files in a Space. Answer questions, planning, reviews and research in the conversation.
  startRun(projectId: string, prompt: string, repoUrl?: string, opts?: { live?: boolean; max_steps?: number; max_wall_sec?: number; max_tokens?: number; max_input_tokens?: number; max_cost_usd?: number }): { id: string; project_id: string; status: string; model?: string; budget: any };
  cancelRun(runId: string, reason?: string): { id: string; status: string; status_reason?: string };
  // Send a note to a running agent. It is read at the next step, or at once when immediate is true.
  steerRun(runId: string, note: string, immediate?: boolean): any;
  getRun(runId: string): { run: any; steps: any[]; steers: any[] } | null;
  /** Read only GET of a local API path such as /api/v1/runs/<id>/trace. */
  get(path: string): any;
  // List open Blocked items and Questions waiting for the user (optional Space filter).
  listBlocked(spaceId?: string): Array<{ id: string; space_id: string; agent_id?: string; kind: string; title: string; command?: string; options?: string[]; default_answer?: string; resume?: string }>;
  gitLog(spaceId: string, limit?: number): string;
  gitShow(spaceId: string, ref: string): string;
  gitRead(spaceId: string, path: string, ref?: string): string;
  listChanges(opts?: { space_id?: string; status?: string; limit?: number }): Array<{ id: string; space_id: string; change_id: string; number: number; display_id: string; title: string; status: string; behavior_changed: boolean; additions: number; deletions: number; preview_url?: string }>;
  /** Accepts a full ID, space#number, or #number in the current Space. */
  landChange(changeRef: string): { change: any; symbols_indexed: number; mirrored: boolean };
  /** Accepts a full ID, space#number, or #number in the current Space. */
  undoChange(changeRef: string): any;
  /** Push accumulated commits on the Space's main branch (or one/all attached repos) to upstream. */
  pushSpace(spaceId?: string, repo?: string): { space_id: string; commit?: string; remote?: string; pushed: boolean; repos?: Array<{ repo: string; commit?: string; remote?: string; pushed: boolean; error?: string }> };
  /** Fast-forward the Space's local main branch (or one/all attached repos) from upstream. */
  syncSpace(spaceId?: string, repo?: string): { space_id: string; commit?: string; remote?: string; updated: boolean; repos?: Array<{ repo: string; commit?: string; remote?: string; updated: boolean; error?: string }> };
  /** Push main and an annotated version tag (such as v3.0.0) to upstream. Pass repo for multi-repo Spaces. */
  tagSpace(spaceId: string, tag: string, message?: string, repo?: string): { space_id: string; repo?: string; tag: string; commit: string; remote: string; pushed: boolean };
  /** Attach a Git repository to a Space as /workspace/<name>. */
  addSpaceRepo(spaceId: string, repo: { url: string; name?: string; default_branch?: string; role?: string }): { project: any; repo: string };
  /** Detach an attached Git repository from a Space by alias. */
  removeSpaceRepo(spaceId: string, name: string): { project: any; removed: string };
  /** Rescue a failed change. Accepts a full ID, space#number, or #number in the current Space. */
  rescueRun(changeRef: string, opts?: { note?: string; model?: string }): { change: any; run: any };
  searchSymbols(spaceId: string, query?: string, limit?: number): Array<{ file_path: string; symbol_name: string; kind: string; signature?: string; line: number; callers?: string[] }>;
  readSkill(name: string): { name: string; content: string } | null;
  webFetch(url: string, maxChars?: number): { url: string; status: number; content_type: string; title?: string; text: string; truncated?: boolean };
  webSearch(query: string, limit?: number): Array<{ title: string; url: string; snippet?: string }>;
  proposeClaim(claim: { scope?: string; layer?: string; statement: string; confidence?: number }): { id: string };
  // Flow helpers for Overnight Cook, Spark-to-Live, checked rules, watchers, and resume.
  makeSpaceLive(spaceId: string, opts?: { slug?: string; dry_run?: boolean }): { space_id: string; stage: string; url: string; warning: string };
  // Open the user's requested Space or Agent in the current Stream client.
  navigate(target: { space_id: string } | { run_id: string }): { space_id?: string; run_id?: string };
  addCheckedRule(spaceId: string, title: string, kind: 'regex_forbid' | 'regex_require' | 'path_forbid' | 'command', spec: { pattern?: string; patterns?: string[]; paths?: string[]; command?: string; message?: string }): { rule: any };
  // Ask the user a preference question with options. The conversation goes on with the default.
  ask(question: string, options: string[], defaultOption: string): { id: string };
  // Answer a Blocked item for the user. Approving an irreversible one takes { approve: true, reason }.
  answerBlocked(id: string, answer: any): any;
  listRules(spaceId?: string): Array<{ id: string; title: string; kind: string; enabled: boolean }>;
  setRule(ruleId: string, enabled: boolean): any;
  listWatchers(spaceId?: string): Array<any>;
  addWatcher(spaceId: string, kind: 'ci' | 'live' | 'schedule' | 'deps' | 'logs' | 'upstream', opts?: { config?: any; every_sec?: number; next_at?: string; cooldown_sec?: number; max_attempts?: number; enabled?: boolean }): { watcher: any };
  whereWeAre(spaceId: string): any;
  // Use only when an irreversible action needs a human decision.
  emitCard(card: { project_id?: string; title: string; summary: string; body?: string; options?: Array<{ key: string; label: string }> }): { id: string };
  listArtifacts(projectId?: string): Array<{ id: string; filename: string; content_type: string; size_bytes: number; download_url: string }>;
  readArtifact(id: string): { id: string; filename: string; content_type: string; size_bytes: number; text?: string; base64?: string; download_url: string };
  saveArtifact(filename: string, content: string | { base64: string }, contentType?: string, projectId?: string): { id: string; filename: string; content_type: string; size_bytes: number; download_url: string };
};
declare const web: {
  fetch(url: string, maxChars?: number): { url: string; status: number; content_type: string; title?: string; text: string; truncated?: boolean };
  search(query: string, limit?: number): Array<{ title: string; url: string; snippet?: string }>;
};
`

const localAPIDecls = `declare const local: {
  // Turn access to the user's files on or off, and undo the last local edit from the journal.
  on(): { enabled: boolean; folder: string };
  off(): { enabled: boolean };
  revert(path?: string): { message: string };
  readFile(path: string): { path: string; content: string; sha256?: string; size_bytes: number };
  batchRead(paths: string[]): { files: Array<{ path: string; content?: string; sha256?: string; size_bytes?: number; truncated?: boolean; error?: string }>; read_count: number; error_count: number };
  listDir(path?: string): { path: string; entries: Array<{ name: string; is_dir: boolean; size_bytes?: number }> };
  writeFile(path: string, content: string, opts?: { base64?: boolean }): { path: string; bytes_written: number; sha256?: string; added?: number; removed?: number };
  batchWrite(files: Array<{ path: string; content: string; expected_sha256?: string }>): { files: Array<{ path: string; bytes_written: number; sha256?: string; added?: number; removed?: number }>; count: number; total_added: number; total_removed: number };
  exec(cmd: string, opts?: { cwd?: string; timeout_ms?: number }): { stdout: string; stderr: string; exit_code: number; duration_ms: number; truncated?: boolean };
};
`

// DiscoverAPIs searches connected MCP tool catalogs and approved recipes and renders compact TypeScript declarations.
func (e *Engine) DiscoverAPIs(ctx context.Context, query string, namespaces []string) (string, error) {
	var tools []MCPToolMeta
	spaceID := SpaceIDFromContext(ctx)
	if e.MCP != nil {
		var err error
		if tools, err = e.MCP.ListTools(ctx, namespaces); err != nil {
			return "", err
		}
	}
	if manifest, configured, err := e.manifestForSpace(ctx, spaceID); err != nil {
		return "", err
	} else if configured {
		allowed := make([]MCPToolMeta, 0, len(tools))
		for _, tool := range tools {
			if manifest.AllowsMCPRoute(tool.Server) {
				allowed = append(allowed, tool)
			}
		}
		tools = allowed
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
			srvLow, nameLow := strings.ToLower(t.Server), strings.ToLower(t.Name)
			for _, tok := range qTokens {
				if tok = strings.Trim(tok, ".,:;!?()[]{}"); tok == "" {
					continue
				}
				if strings.Contains(hay, tok) {
					score += 2
				}
				if strings.Contains(srvLow, tok) || strings.Contains(nameLow, tok) {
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
	matches = matches[:min(len(matches), 25)]

	var b strings.Builder
	b.WriteString(baseAPIDecls)
	if LocalBridgeFromContext(ctx) != nil {
		b.WriteString(localAPIDecls)
	}
	b.WriteByte('\n')
	if len(matches) > 0 {
		byServer := map[string][]MCPToolMeta{}
		var servers []string
		for _, m := range matches {
			if _, ok := byServer[m.tool.Server]; !ok {
				servers = append(servers, m.tool.Server)
			}
			byServer[m.tool.Server] = append(byServer[m.tool.Server], m.tool)
		}
		sort.Strings(servers)
		b.WriteString("declare const mcp: {\n  call(server: string, tool: string, args?: Record<string, any>): any;\n  discover(query?: string): string;\n")
		for _, srv := range servers {
			fmt.Fprintf(&b, "  %q: {\n", srv)
			for _, t := range byServer[srv] {
				if desc := strings.ReplaceAll(strings.TrimSpace(t.Description), "\n", " "); desc != "" {
					desc = capToolText(desc, 120, " [trimmed]")
					fmt.Fprintf(&b, "    /** %s */\n", desc)
				}
				fmt.Fprintf(&b, "    %q(args?: %s): any;\n", t.Name, formatSchemaProps(t.InputSchema))
			}
			b.WriteString("  };\n")
		}
		b.WriteString("};\n")
	} else {
		b.WriteString("// No matching MCP tools found. Available servers: ")
		if e.MCP != nil {
			b.WriteString(strings.Join(e.allowedMCPServers(ctx, spaceID), ", "))
		}
		b.WriteByte('\n')
	}
	return LimitModelToolResult(b.String()), nil
}

// LimitModelToolResult bounds the text passed from Code Mode to a model.
func LimitModelToolResult(text string) string {
	const notice = "\n[Tool result truncated. Narrow the query by tool name, file, or result limit.]"
	return capToolText(text, MaxModelToolResultBytes, notice)
}

func capToolText(text string, limit int, notice string) string {
	if len(text) <= limit {
		return text
	}
	cut := limit - len(notice)
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + notice
}

func formatSchemaProps(schema map[string]any) string {
	props, _ := schema["properties"].(map[string]any)
	if len(props) == 0 {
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
	parts := make([]string, len(keys))
	for i, k := range keys {
		pType, opt := "any", "?"
		if m, ok := props[k].(map[string]any); ok {
			if t, ok := m["type"].(string); ok {
				pType = t
			}
		}
		if reqSet[k] {
			opt = ""
		}
		parts[i] = k + opt + ": " + pType
	}
	return "{ " + strings.Join(parts, "; ") + " }"
}

// ExecuteCode runs JavaScript/TypeScript inside a fresh wazero QuickJS-WASM isolate with host bridge APIs.
func (e *Engine) ExecuteCode(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	start := time.Now()
	// A turn that reaches Code Mode over MCP carries its Space and model in its origin.
	if origin := RunOriginFromContext(ctx); origin != nil {
		req.ProjectID, req.Model = firstStr(req.ProjectID, origin.ProjectID), firstStr(req.Model, origin.Model)
	}
	timeoutMs := req.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = DefaultTimeoutMs
	}
	timeoutMs = min(timeoutMs, 120000)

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
	// Evaluate inside an async IIFE and await the returned Promise via QuickJS so scripts
	// using await and Promise.all(...) work on the first try alongside synchronous code.
	evalAsync := func(src string) (*qjs.Value, error) {
		val, err := jsCtx.Eval("codemode.js", qjs.Code(fmt.Sprintf("(async function(){\nconst __r=await (async function(){\n%s\n})();\nreturn __r===undefined?\"\":JSON.stringify(__r);\n})()", src)))
		if err != nil {
			// A bare expression such as 1 + 1 is the only shape the statement form rejects. Any
			// other failure, a runtime throw or a rejected Promise, must surface at once and
			// must never run the script a second time.
			if !isSyntaxError(err) {
				return nil, err
			}
			val2, err2 := jsCtx.Eval("codemode-expr.js", qjs.Code(fmt.Sprintf("(async function(){\nconst __r=await (%s);\nreturn __r===undefined?\"\":JSON.stringify(__r);\n})()", src)))
			if err2 != nil {
				return nil, err
			}
			val = val2
		}
		if val != nil && val.IsPromise() {
			return val.Await()
		}
		return val, nil
	}
	val, err := evalAsync(stripped)
	if err != nil {
		return nil, fmt.Errorf("execute_code failed: %w", err)
	}

	var goResult any
	if val != nil && !val.IsUndefined() && !val.IsNull() {
		if rawJSON := val.String(); rawJSON != "" && json.Unmarshal([]byte(rawJSON), &goResult) != nil {
			goResult = rawJSON
		}
	}

	stdoutStr := router.RedactSecrets(stdoutBuf.String())
	if stderrStr := strings.TrimSpace(router.RedactSecrets(stderrBuf.String())); stderrStr != "" {
		if stdoutStr != "" {
			stdoutStr += "\n"
		}
		stdoutStr += "[stderr] " + stderrStr
	}

	res := &ExecResult{Stdout: stdoutStr, Result: goResult, DurationMs: time.Since(start).Milliseconds()}
	if encoded, _ := json.Marshal(res); len(encoded) > MaxInlineOutputBytes {
		fullPayload := router.RedactSecrets(string(encoded))
		var artID string
		if e.Brain != nil {
			if art, aerr := e.Brain.Store.SaveArtifact(runCtx, req.RunID, "application/json", []byte(fullPayload)); aerr == nil {
				artID = art.ID
			}
		}
		notice := "\n[Tool result truncated. Request fewer results or narrower fields.]"
		if artID != "" {
			notice = "\n[Tool result truncated. Read the saved artifact or narrow the query.]"
		}
		preview := capToolText(fullPayload, 8192, notice)
		res = &ExecResult{Stdout: preview, ArtifactID: artID, Truncated: true, DurationMs: time.Since(start).Milliseconds()}
	}
	return res, nil
}

// --- Table-driven Host-Bridge Registry ---

// hostArgs holds JSON-encoded arguments serialized inside QuickJS before crossing the
// WASM bridge, avoiding fastschema/qjs QJS_JSONStringify buffer corruption on objects.
type hostArgs []json.RawMessage

func (a hostArgs) has(i int) bool {
	if i < 0 || i >= len(a) {
		return false
	}
	raw := bytes.TrimSpace(a[i])
	return len(raw) > 0 && !bytes.Equal(raw, []byte("null"))
}
func (a hostArgs) isObject(i int) bool {
	if !a.has(i) {
		return false
	}
	raw := bytes.TrimSpace(a[i])
	return raw[0] == '{' || raw[0] == '['
}
func (a hostArgs) str(i int, def string) string {
	if !a.has(i) {
		return def
	}
	raw := bytes.TrimSpace(a[i])
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
	}
	return string(raw)
}
func (a hostArgs) trimStr(i int, def string) string {
	if s := strings.TrimSpace(a.str(i, "")); s != "" {
		return s
	}
	return def
}
func (a hostArgs) int32(i, def int) int {
	if !a.has(i) {
		return def
	}
	var f float64
	if json.Unmarshal(a[i], &f) != nil {
		return def
	}
	return int(f)
}
func (a hostArgs) float64(i int) float64 {
	if !a.has(i) {
		return 0
	}
	var f float64
	_ = json.Unmarshal(a[i], &f)
	return f
}
func (a hostArgs) bool(i int) bool {
	if !a.has(i) {
		return false
	}
	var b bool
	_ = json.Unmarshal(a[i], &b)
	return b
}
func (a hostArgs) rawJSON(i int) json.RawMessage {
	if !a.has(i) {
		return nil
	}
	return bytes.TrimSpace(a[i])
}
func (a hostArgs) jsonInto(i int, dst any) error {
	if !a.has(i) {
		return nil
	}
	return json.Unmarshal(a[i], dst)
}
func (a hostArgs) slice(i int) []any {
	var out []any
	_ = a.jsonInto(i, &out)
	if out == nil {
		return []any{}
	}
	return out
}

func firstStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// rescueBrief puts the failure reason and the seeded files ahead of the original brief, so a
// rescued run starts from what the failed attempt left behind.
func rescueBrief(ch *brain.ForgeChange, note string) string {
	var b strings.Builder
	label := firstStr(strings.TrimSpace(ch.DisplayID), ch.ID)
	b.WriteString("Rescue summary for change " + label)
	if title := strings.TrimSpace(ch.Title); title != "" {
		b.WriteString(" \"" + title + "\"")
	}
	b.WriteString(".\n")
	reason := firstStr(strings.TrimSpace(ch.StatusReason), "the previous run did not record a reason")
	b.WriteString("Failure reason: " + reason + "\n")
	writeSeedFileList(&b, "Seeded modified files", mapKeys(ch.Files))
	deleted := append([]string(nil), ch.DeletedFiles...)
	sort.Strings(deleted)
	writeSeedFileList(&b, "Seeded deleted files", deleted)
	if note != "" {
		b.WriteString("Note from the user: " + note + "\n")
	}
	b.WriteString("\nOriginal brief:\n" + strings.TrimSpace(ch.Brief))
	return b.String()
}

func writeSeedFileList(b *strings.Builder, label string, names []string) {
	if len(names) == 0 {
		b.WriteString(label + ": none\n")
		return
	}
	b.WriteString(label + ":\n")
	for _, name := range names {
		b.WriteString("- " + name + "\n")
	}
}

// mapKeys returns the keys of a file map in a stable order.
func mapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func jsonArg[T any](a hostArgs, i int) (T, error) {
	var out T
	return out, a.jsonInto(i, &out)
}

type hostMethod struct {
	minArgs   int
	needBrain bool
	softBrain bool
	rawStr    bool
	redact    bool
	emptyList bool
	fn        func(args hostArgs) (any, error)
}

func bindHostMethod(minArgs int, needBrain bool, fn func(args hostArgs) (any, error)) hostMethod {
	return hostMethod{minArgs: minArgs, needBrain: needBrain, fn: fn}
}

// workerWriteOnly reports the helpers a worker run must never reach, because a worker
// mutates its own branch in the sandbox and must never push, land, undo or publish a Space.
var workerWriteOnly = map[string]string{
	"pushSpace":       "pantheon.pushSpace",
	"syncSpace":       "pantheon.syncSpace",
	"tagSpace":        "pantheon.tagSpace",
	"addSpaceRepo":    "pantheon.addSpaceRepo",
	"removeSpaceRepo": "pantheon.removeSpaceRepo",
	"landChange":      "pantheon.landChange",
	"undoChange":      "pantheon.undoChange",
	"rescueRun":       "pantheon.rescueRun",
	"makeSpaceLive":   "pantheon.makeSpaceLive",
}

// workerWriteRefusal names the helper so a worker learns in one turn why the call failed.
func workerWriteRefusal(helper string) hostMethod {
	return bindHostMethod(0, false, func(hostArgs) (any, error) {
		return nil, fmt.Errorf("%s is not available to worker runs, deliver the change from the Forge instead", helper)
	})
}

// readOnlyForWorkerRuns swaps each Space mutating helper for a refusal that names it.
func readOnlyForWorkerRuns(ns string, methods map[string]hostMethod) map[string]hostMethod {
	out := make(map[string]hostMethod, len(methods))
	for name, spec := range methods {
		out[name] = spec
	}
	for name, helper := range workerWriteOnly {
		if _, ok := out[name]; ok {
			out[name] = workerWriteRefusal(helper)
		}
	}
	return out
}

// isSyntaxError reports whether a first Eval failure is a parse failure, the only case where
// a bare expression retry is safe.
func isSyntaxError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "SyntaxError")
}

func registerNamespace(jsCtx *qjs.Context, ns string, hasBrain bool, methods map[string]hostMethod) string {
	bridgeName := "__bridge_" + ns
	jsCtx.SetFunc(bridgeName, func(this *qjs.This) (*qjs.Value, error) {
		rawArgs := this.Args()
		if len(rawArgs) < 1 {
			return nil, fmt.Errorf("%s bridge missing method name", ns)
		}
		name := rawArgs[0].String()
		spec, ok := methods[name]
		if !ok {
			return nil, fmt.Errorf("unknown %s method %q", ns, name)
		}
		var args hostArgs
		if len(rawArgs) >= 2 && rawArgs[1] != nil && !rawArgs[1].IsUndefined() && !rawArgs[1].IsNull() {
			if err := json.Unmarshal([]byte(rawArgs[1].String()), &args); err != nil {
				return nil, fmt.Errorf("decode %s.%s arguments: %w", ns, name, err)
			}
		}
		if len(args) < spec.minArgs {
			return nil, fmt.Errorf("%s.%s requires at least %d argument(s)", ns, name, spec.minArgs)
		}
		if !hasBrain {
			if spec.needBrain {
				return nil, fmt.Errorf("brain store not configured")
			}
			if spec.softBrain {
				if spec.emptyList {
					return this.Context().ParseJSON(`[]`), nil
				}
				return this.Context().NewNull(), nil
			}
		}
		out, err := spec.fn(args)
		if err != nil {
			return nil, err
		}
		if spec.rawStr {
			s, _ := out.(string)
			if spec.redact {
				s = router.RedactSecrets(s)
			}
			return this.Context().NewString(s), nil
		}
		if out == nil {
			if spec.emptyList {
				return this.Context().ParseJSON(`[]`), nil
			}
			return this.Context().NewNull(), nil
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		s := string(b)
		if spec.emptyList && s == "null" {
			s = "[]"
		}
		if spec.redact {
			s = router.RedactSecrets(s)
		}
		return this.Context().ParseJSON(s), nil
	})
	names := make([]string, 0, len(methods))
	for k := range methods {
		names = append(names, k)
	}
	sort.Strings(names)
	namesJSON, _ := json.Marshal(names)
	return fmt.Sprintf("globalThis[%q]=Object.fromEntries(%s.map(m=>[m,(...a)=>%s(m,JSON.stringify(a.map(v=>v===undefined?null:v)))]));\n", ns, namesJSON, bridgeName)
}

func artifactMetaMap(a *brain.Artifact) map[string]any {
	return map[string]any{"id": a.ID, "filename": a.Filename, "content_type": a.ContentType, "size_bytes": a.SizeBytes, "sha256": a.SHA256, "download_url": a.DownloadURL}
}

func (e *Engine) runLLMMap(ctx context.Context, a hostArgs) (any, error) {
	if e.LLM == nil {
		return nil, fmt.Errorf("llm caller not configured")
	}
	var items []any
	if err := a.jsonInto(0, &items); err != nil {
		return nil, fmt.Errorf("llm.map first argument must be an array: %w", err)
	}
	var opts struct {
		Role        string `json:"role"`
		Concurrency int    `json:"concurrency"`
	}
	_ = a.jsonInto(2, &opts)
	role, conc := strings.TrimSpace(opts.Role), opts.Concurrency
	if role == "" {
		role = "fast"
	}
	if conc <= 0 || conc > 16 {
		conc = 4
	}
	prompt, results, errs := a.str(1, ""), make([]string, len(items)), make([]error, len(items))
	sem := make(chan struct{}, conc)
	var wg sync.WaitGroup
	for i, item := range items {
		wg.Add(1)
		go func(idx int, val any) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			text, ok := val.(string)
			if !ok {
				b, _ := json.Marshal(val)
				text = string(b)
			}
			if out, qerr := e.LLM.Query(ctx, role, prompt, text); qerr != nil {
				errs[idx], results[idx] = qerr, "ERROR: "+qerr.Error()
			} else {
				results[idx] = router.RedactSecrets(out)
			}
		}(i, item)
	}
	wg.Wait()
	for _, qerr := range errs {
		if qerr != nil {
			return nil, fmt.Errorf("llm.map failed: %w", qerr)
		}
	}
	return results, nil
}

func (e *Engine) bindHostAPIs(ctx context.Context, jsCtx *qjs.Context, req ExecRequest, stdout *bytes.Buffer) error {
	// The console prelude stringifies every non string argument in JS, so this callback only
	// ever sees strings. Object stringification must never happen in a Go host callback.
	jsCtx.SetFunc("__pantheon_log", func(this *qjs.This) (*qjs.Value, error) {
		args := this.Args()
		parts := make([]string, len(args))
		for i, a := range args {
			parts[i] = a.String()
		}
		stdout.WriteString(strings.Join(parts, " ") + "\n")
		return this.Context().NewUndefined(), nil
	})

	hasBrain := e.Brain != nil && e.Brain.Store != nil
	webClient := func() *WebClient {
		if e.Web != nil {
			return e.Web
		}
		return NewWebClient("")
	}
	webFetchFn := bindHostMethod(1, false, func(a hostArgs) (any, error) {
		maxChars := a.int32(1, 12000)
		if maxChars <= 0 {
			maxChars = 12000
		}
		res, err := webClient().Fetch(ctx, a.str(0, ""), maxChars)
		if err != nil {
			return nil, err
		}
		res.Text = router.RedactSecrets(res.Text)
		return res, nil
	})
	webSearchFn := hostMethod{minArgs: 1, emptyList: true, fn: func(a hostArgs) (any, error) {
		limit := a.int32(1, 5)
		if limit <= 0 {
			limit = 5
		}
		return webClient().Search(ctx, a.str(0, ""), limit)
	}}
	retainNote := func(post bool) hostMethod {
		return bindHostMethod(1, true, func(a hostArgs) (any, error) {
			var in struct {
				Scope      string  `json:"scope"`
				Layer      string  `json:"layer"`
				Statement  string  `json:"statement"`
				Confidence float64 `json:"confidence"`
				// About addresses the note to other Spaces. Their next run reads it.
				About []string `json:"about"`
			}
			if a.isObject(0) {
				if err := a.jsonInto(0, &in); err != nil {
					return nil, err
				}
			} else if post {
				in.Statement, in.Layer = a.str(0, ""), "experience"
				if a.isObject(1) {
					_ = a.jsonInto(1, &in.About)
				}
			} else {
				in.Statement, in.Scope, in.Layer = a.str(0, ""), a.str(1, ""), a.str(2, "")
				if a.has(3) {
					in.Confidence = a.float64(3)
				}
			}
			if in.Scope == "" {
				if req.ProjectID != "" {
					in.Scope = "project:" + req.ProjectID
				} else {
					in.Scope = "global"
				}
			}
			author, model := e.noteAuthor(ctx, req)
			c := &brain.Claim{Scope: in.Scope, Layer: brain.ClaimLayer(in.Layer), Statement: router.RedactSecrets(in.Statement), Confidence: in.Confidence, About: in.About, Author: author, Model: model}
			if err := e.Brain.Retain(ctx, c); err != nil {
				return nil, err
			}
			return map[string]string{"id": c.ID}, nil
		})
	}
	retainFn, postFn := retainNote(false), retainNote(true)
	doRecall := func(scope, query string, limit int) (any, error) {
		if !hasBrain {
			return nil, nil
		}
		if limit <= 0 || limit > 50 {
			limit = 10
		}
		return e.Brain.Recall(ctx, scope, query, limit)
	}

	var setup strings.Builder
	reg := func(ns string, methods map[string]hostMethod) {
		if strings.TrimSpace(req.RunID) != "" {
			methods = readOnlyForWorkerRuns(ns, methods)
		}
		setup.WriteString(registerNamespace(jsCtx, ns, hasBrain, methods))
	}

	reg("llm", map[string]hostMethod{
		"query": {minArgs: 1, rawStr: true, redact: true, fn: func(a hostArgs) (any, error) {
			if e.LLM == nil {
				return nil, fmt.Errorf("llm caller not configured")
			}
			return e.LLM.Query(ctx, a.trimStr(2, "fast"), a.str(0, ""), a.str(1, ""))
		}},
		"ask": {minArgs: 2, rawStr: true, redact: true, fn: func(a hostArgs) (any, error) {
			if e.LLM == nil {
				return nil, fmt.Errorf("llm caller not configured")
			}
			return e.LLM.Ask(ctx, a.trimStr(0, ""), a.str(1, ""), a.str(2, ""))
		}},
		"map": bindHostMethod(2, false, func(a hostArgs) (any, error) { return e.runLLMMap(ctx, a) }),
	})

	reg("artifacts", map[string]hostMethod{
		"read": {minArgs: 1, needBrain: true, rawStr: true, redact: true, fn: func(a hostArgs) (any, error) {
			_, data, err := e.Brain.Store.ReadArtifact(ctx, a.str(0, ""), a.int32(1, 0), a.int32(2, 0))
			return string(data), err
		}},
		"write": {minArgs: 1, needBrain: true, rawStr: true, fn: func(a hostArgs) (any, error) {
			art, err := e.Brain.Store.SaveArtifact(ctx, req.RunID, a.trimStr(1, "text/plain"), []byte(router.RedactSecrets(a.str(0, ""))))
			if err != nil {
				return nil, err
			}
			return art.ID, nil
		}},
	})

	reg("web", map[string]hostMethod{"fetch": webFetchFn, "search": webSearchFn})

	if len(req.Repo) > 0 {
		repo := map[string]hostMethod{}
		for name, call := range req.Repo {
			repo[name] = hostMethod{fn: func(a hostArgs) (any, error) {
				raw := a.rawJSON(0)
				if raw == nil {
					raw = json.RawMessage(`{}`)
				}
				return call(ctx, raw)
			}}
		}
		reg("repo", repo)
	}
	reg("pantheon", map[string]hostMethod{
		"get": {minArgs: 1, fn: func(a hostArgs) (any, error) {
			if e.APIGet == nil {
				return nil, fmt.Errorf("pantheon.get is not available here")
			}
			out, err := e.APIGet(ctx, a.trimStr(0, ""))
			if err != nil {
				return nil, err
			}
			var v any
			if json.Unmarshal([]byte(out), &v) == nil {
				return v, nil
			}
			return out, nil
		}},
		"readState": bindHostMethod(0, false, func(a hostArgs) (any, error) {
			state := map[string]any{}
			if !hasBrain {
				return state, nil
			}
			setIf := func(k string, v any, err error) {
				if err == nil {
					state[k] = v
				}
			}
			if pid := a.trimStr(0, req.ProjectID); pid != "" {
				p, err := e.Brain.Store.GetProject(ctx, pid)
				setIf("project", p, err)
				tasks, err := e.Brain.Store.ListTasks(ctx, pid, "")
				setIf("tasks", tasks, err)
				cc, err := e.Brain.Store.GetCompiledContext(ctx, "project:"+pid)
				setIf("compiled_context", cc, err)
			} else {
				projects, err := e.Brain.Store.ListProjects(ctx)
				setIf("projects", projects, err)
				decisions, err := e.Brain.Store.ListInboxTasks(ctx, false)
				setIf("forge_decisions", decisions, err)
				setIf("inbox", decisions, err)
			}
			return state, nil
		}),
		"proposeClaim": retainFn,
		"retain":       retainFn,
		"post":         postFn,
		"listNotes": {softBrain: true, emptyList: true, fn: func(a hostArgs) (any, error) {
			var in struct {
				Scope  string `json:"scope"`
				Author string `json:"author"`
				Model  string `json:"model"`
				Limit  int    `json:"limit"`
				All    bool   `json:"all"`
			}
			if a.isObject(0) {
				if err := a.jsonInto(0, &in); err != nil {
					return nil, err
				}
			} else if a.has(0) {
				in.Scope = a.str(0, "")
			}
			if in.Limit <= 0 {
				in.Limit = 50
			}
			return e.Brain.Store.ListClaimsFiltered(ctx, brain.ClaimFilter{
				Scope: in.Scope, Author: in.Author, Model: in.Model, ActiveOnly: !in.All, Limit: in.Limit,
			})
		}},
		"emitCard": bindHostMethod(1, true, func(a hostArgs) (any, error) {
			type cardIn struct {
				ProjectID string             `json:"project_id"`
				Title     string             `json:"title"`
				Summary   string             `json:"summary"`
				Body      string             `json:"body"`
				Options   []brain.CardOption `json:"options"`
			}
			in, err := jsonArg[cardIn](a, 0)
			if err != nil {
				return nil, err
			}
			pid := firstStr(in.ProjectID, req.ProjectID)
			if pid == "" {
				pid = "global"
				_ = e.Brain.Store.UpsertProject(ctx, &brain.Project{ID: "global", Name: "Global", Stage: brain.StageMaintaining})
			}
			t := &brain.Task{
				ProjectID: pid, Title: router.RedactSecrets(in.Title), Brief: router.RedactSecrets(in.Summary),
				Kind: brain.TaskKindHumanGate, Status: brain.TaskStatusWaitingHuman, Priority: 20,
				Card: &brain.InboxCard{Summary: router.RedactSecrets(in.Summary), Body: router.RedactSecrets(in.Body), RunID: req.RunID, Options: in.Options},
			}
			if err := e.Brain.Store.CreateTask(ctx, t); err != nil {
				return nil, err
			}
			return map[string]string{"id": t.ID}, nil
		}),
		"listArtifacts": {softBrain: true, emptyList: true, fn: func(a hostArgs) (any, error) {
			return e.Brain.Store.ListArtifacts(ctx, a.trimStr(0, req.ProjectID), 50)
		}},
		"readArtifact": bindHostMethod(1, true, func(a hostArgs) (any, error) {
			art, data, err := e.Brain.Store.ReadArtifact(ctx, a.trimStr(0, ""), 0, 0)
			if err != nil {
				return nil, err
			}
			out := artifactMetaMap(art)
			isText := strings.HasPrefix(art.ContentType, "text/") || strings.Contains(art.ContentType, "json") || strings.Contains(art.ContentType, "xml") || strings.Contains(art.ContentType, "yaml") || strings.Contains(art.ContentType, "javascript") || strings.Contains(art.ContentType, "csv")
			if (isText || utf8.Valid(data)) && len(data) <= 2<<20 && !bytes.ContainsRune(data, 0) {
				out["text"] = router.RedactSecrets(string(data))
			} else {
				out["base64"] = base64.StdEncoding.EncodeToString(data)
			}
			return out, nil
		}),
		"saveArtifact": bindHostMethod(2, true, func(a hostArgs) (any, error) {
			filename := a.trimStr(0, "")
			var data []byte
			if a.isObject(1) {
				raw := a.rawJSON(1)
				var obj struct {
					Base64 string `json:"base64"`
				}
				if json.Unmarshal(raw, &obj) == nil && obj.Base64 != "" {
					var err error
					if data, err = base64.StdEncoding.DecodeString(obj.Base64); err != nil {
						return nil, fmt.Errorf("decode base64 content: %w", err)
					}
				} else {
					data = []byte(router.RedactSecrets(string(raw)))
				}
			} else {
				data = []byte(router.RedactSecrets(a.str(1, "")))
			}
			ctype := firstStr(a.trimStr(2, ""), mime.TypeByExtension(filepath.Ext(filename)), http.DetectContentType(data))
			art, err := e.Brain.Store.SaveFileArtifact(ctx, a.trimStr(3, req.ProjectID), req.RunID, filename, ctype, data)
			if err != nil {
				return nil, err
			}
			return artifactMetaMap(art), nil
		}),
		"listProjects": {softBrain: true, emptyList: true, fn: func(_ hostArgs) (any, error) {
			return e.Brain.Store.ListProjects(ctx)
		}},
		"createProject": bindHostMethod(1, true, func(a hostArgs) (any, error) {
			type projSpec struct {
				ID            string `json:"id"`
				Name          string `json:"name"`
				RepoURL       string `json:"repo_url"`
				DefaultBranch string `json:"default_branch"`
				Stage         string `json:"stage"`
			}
			spec, err := jsonArg[projSpec](a, 0)
			if err != nil {
				return nil, fmt.Errorf("decode createProject spec: %w", err)
			}
			id := firstStr(slugifyProjectID(spec.ID), slugifyProjectID(spec.Name))
			if id == "" {
				return nil, fmt.Errorf("pantheon.createProject requires id or name")
			}
			p := &brain.Project{
				ID: id, Name: firstStr(spec.Name, id), Stage: normalizeProjectStage(spec.Stage),
				RepoURL: strings.TrimSpace(spec.RepoURL), DefaultBranch: firstStr(spec.DefaultBranch, "main"),
			}
			if err := e.Brain.Store.CreateProject(ctx, p); err != nil {
				return nil, err
			}
			if stored, err := e.Brain.Store.GetProject(ctx, id); err == nil && stored != nil {
				return stored, nil
			}
			return p, nil
		}),
		"getProject": {minArgs: 1, softBrain: true, fn: func(a hostArgs) (any, error) {
			if pid := a.trimStr(0, ""); pid != "" {
				if p, err := e.Brain.Store.GetProject(ctx, pid); err == nil {
					return p, nil
				}
			}
			return nil, nil
		}},
		"deleteProject": bindHostMethod(1, true, func(a hostArgs) (any, error) {
			pid := a.trimStr(0, "")
			if pid == "" {
				return nil, fmt.Errorf("pantheon.deleteProject requires non-empty id")
			}
			if err := e.Brain.Store.DeleteProject(ctx, pid); err != nil {
				return nil, err
			}
			return map[string]any{"deleted": true, "id": pid}, nil
		}),
		"readProjectResume": {softBrain: true, fn: func(a hostArgs) (any, error) {
			if pid := a.trimStr(0, req.ProjectID); pid != "" {
				if p, err := e.Brain.Store.GetProject(ctx, pid); err == nil && p != nil {
					return p.Resume, nil
				}
			}
			return nil, nil
		}},
		"recall": {minArgs: 1, softBrain: true, emptyList: true, fn: func(a hostArgs) (any, error) {
			scope := ""
			if a.has(1) {
				scope = a.trimStr(1, "")
			} else if req.ProjectID != "" {
				scope = "project:" + req.ProjectID
			}
			return doRecall(scope, a.trimStr(0, ""), a.int32(2, 10))
		}},
		"recallAcrossProjects": {minArgs: 1, softBrain: true, emptyList: true, fn: func(a hostArgs) (any, error) {
			return doRecall("", a.trimStr(0, ""), a.int32(1, 10))
		}},
		"startRun": bindHostMethod(2, false, func(a hostArgs) (any, error) {
			pid, prompt, repoURL := a.trimStr(0, req.ProjectID), a.trimStr(1, ""), a.trimStr(2, "")
			if pid == "" || prompt == "" {
				return nil, fmt.Errorf("pantheon.startRun requires non-empty projectId and prompt")
			}
			if pureRunQuestion(prompt) {
				return nil, fmt.Errorf("This brief is a question, not a file change. Answer it directly in the conversation.")
			}
			var opts struct {
				brain.RunBudget
				Live bool `json:"live"`
			}
			if a.has(3) {
				if err := a.jsonInto(3, &opts); err != nil {
					return nil, fmt.Errorf("invalid run options: %w", err)
				}
			}
			parentSpace := firstStr(req.ProjectID, SpaceIDFromContext(ctx))
			parentRunID := strings.TrimSpace(req.RunID)
			crossSpace := pid != parentSpace && (parentSpace != "" || parentRunID != "")
			var routePolicy *brain.ProjectManifest
			if crossSpace {
				var err error
				routePolicy, err = e.crossSpaceRunPolicy(ctx, parentSpace, pid)
				if err != nil {
					return nil, err
				}
			}
			inheritedPurpose := ""
			if parentRunID != "" && e.lineageHasPurpose(ctx, parentRunID, "self") {
				inheritedPurpose = "self"
			}
			if e.Runs != nil {
				run, err := e.Runs.StartRun(ctx, StartRunRequest{
					ProjectID: pid, Prompt: prompt, RepoURL: repoURL, Budget: opts.RunBudget, Live: opts.Live,
					ParentRunID: parentRunID, InheritedPurpose: inheritedPurpose, MCPRoutePolicy: routePolicy,
				})
				if err == nil && run != nil && (run.Status == "running" || run.Status == "succeeded") {
					observeRunDispatch(ctx, run)
				}
				return run, err
			}
			if !hasBrain {
				return nil, fmt.Errorf("run starter not configured")
			}
			if crossSpace || opts.Live {
				return nil, fmt.Errorf("workflow run starter is not configured")
			}
			run := &brain.Run{ID: brain.NewID(), ProjectID: pid, Status: "queued", Budget: opts.RunBudget, StartedAt: time.Now().UTC()}
			return run, e.Brain.Store.UpsertRun(ctx, run)
		}),
		"navigate": bindHostMethod(1, false, func(a hostArgs) (any, error) {
			var target NavigationTarget
			if err := a.jsonInto(0, &target); err != nil {
				return nil, fmt.Errorf("invalid navigation target: %w", err)
			}
			target.SpaceID, target.RunID = strings.TrimSpace(target.SpaceID), strings.TrimSpace(target.RunID)
			if (target.SpaceID == "") == (target.RunID == "") {
				return nil, fmt.Errorf("specify one space_id or run_id")
			}
			navigate, _ := ctx.Value(navigationKey{}).(func(NavigationTarget) error)
			if navigate == nil {
				return nil, fmt.Errorf("navigation requires an open Stream")
			}
			return target, navigate(target)
		}),
		"cancelRun": bindHostMethod(1, false, func(a hostArgs) (any, error) {
			id := a.trimStr(0, "")
			if id == "" {
				return nil, fmt.Errorf("pantheon.cancelRun requires a run ID")
			}
			runs, ok := e.Runs.(RunCanceller)
			if !ok {
				return nil, fmt.Errorf("Forge run cancellation is not configured")
			}
			return runs.CancelRun(ctx, id, router.RedactSecrets(a.trimStr(1, "")))
		}),
		"steerRun": bindHostMethod(2, false, func(a hostArgs) (any, error) {
			id, note := a.trimStr(0, ""), router.RedactSecrets(a.trimStr(1, ""))
			if id == "" || note == "" {
				return nil, fmt.Errorf("pantheon.steerRun requires a run ID and a note")
			}
			runs, ok := e.Runs.(RunSteerer)
			if !ok {
				return nil, fmt.Errorf("steering runs is not configured")
			}
			immediate := a.bool(2)
			return runs.SteerRunImmediate(ctx, id, note, immediate)
		}),
		"getRun": {minArgs: 1, softBrain: true, fn: func(a hostArgs) (any, error) {
			runID := a.trimStr(0, "")
			if runID == "" {
				return nil, nil
			}
			run, err := e.Brain.Store.GetRun(ctx, runID)
			if err != nil || run == nil {
				return nil, nil
			}
			steps, _ := e.Brain.Store.ListRunSteps(ctx, runID)
			steers, _ := e.Brain.Store.ListRunSteers(ctx, runID)
			if steps == nil {
				steps = []brain.RunStep{}
			}
			if steers == nil {
				steers = []brain.RunSteer{}
			}
			return map[string]any{"run": run, "steps": steps, "steers": steers}, nil
		}},
		"listBlocked": {softBrain: true, emptyList: true, fn: func(a hostArgs) (any, error) {
			return e.Brain.Store.ListOpenBlockedItems(ctx, a.trimStr(0, ""))
		}},
		"gitLog": bindHostMethod(1, false, func(a hostArgs) (any, error) {
			if e.Forge == nil {
				return nil, fmt.Errorf("Forge is not configured")
			}
			return e.Forge.GitLog(ctx, a.trimStr(0, ""), a.int32(1, 10))
		}),
		"gitShow": bindHostMethod(2, false, func(a hostArgs) (any, error) {
			if e.Forge == nil {
				return nil, fmt.Errorf("Forge is not configured")
			}
			return e.Forge.GitShow(ctx, a.trimStr(0, ""), a.trimStr(1, ""))
		}),
		"gitRead": bindHostMethod(2, false, func(a hostArgs) (any, error) {
			if e.Forge == nil {
				return nil, fmt.Errorf("Forge is not configured")
			}
			return e.Forge.GitRead(ctx, a.trimStr(0, ""), a.trimStr(1, ""), a.trimStr(2, ""))
		}),
		"listChanges": {softBrain: true, emptyList: true, fn: func(a hostArgs) (any, error) {
			var opts struct {
				SpaceID string `json:"space_id"`
				Status  string `json:"status"`
				Limit   int    `json:"limit"`
			}
			if a.isObject(0) {
				_ = a.jsonInto(0, &opts)
			} else if a.has(0) {
				opts.SpaceID = a.trimStr(0, "")
			}
			spaceID := firstStr(opts.SpaceID, req.ProjectID)
			return e.Brain.Store.ListForgeChanges(ctx, spaceID, brain.ForgeChangeStatus(strings.TrimSpace(opts.Status)), opts.Limit)
		}},
		"landChange": bindHostMethod(1, false, func(a hostArgs) (any, error) {
			if e.Forge == nil {
				return nil, fmt.Errorf("forge manager not configured")
			}
			id := a.trimStr(0, "")
			if id == "" {
				return nil, fmt.Errorf("pantheon.landChange requires non-empty changeId")
			}
			return e.Forge.LandChange(WithChangeActor(ctx, "agent"), brain.QualifyForgeReference(id, req.ProjectID))
		}),
		"undoChange": bindHostMethod(1, false, func(a hostArgs) (any, error) {
			if e.Forge == nil {
				return nil, fmt.Errorf("forge manager not configured")
			}
			id := a.trimStr(0, "")
			if id == "" {
				return nil, fmt.Errorf("pantheon.undoChange requires non-empty changeId")
			}
			return e.Forge.UndoChange(ctx, brain.QualifyForgeReference(id, req.ProjectID))
		}),
		"pushSpace": bindHostMethod(0, false, func(a hostArgs) (any, error) {
			if e.Forge == nil {
				return nil, fmt.Errorf("forge manager not configured")
			}
			spaceID := firstStr(a.trimStr(0, ""), req.ProjectID)
			repoAlias := a.trimStr(1, "")
			if spaceID == "" {
				return nil, fmt.Errorf("pantheon.pushSpace requires a non-empty spaceId")
			}
			if mr, ok := e.Forge.(MultiRepoForgeController); ok {
				return mr.PushSpaceRepo(ctx, spaceID, repoAlias)
			}
			return e.Forge.PushSpace(ctx, spaceID)
		}),
		"syncSpace": bindHostMethod(0, false, func(a hostArgs) (any, error) {
			if e.Forge == nil {
				return nil, fmt.Errorf("forge manager not configured")
			}
			spaceID := firstStr(a.trimStr(0, ""), req.ProjectID)
			repoAlias := a.trimStr(1, "")
			if spaceID == "" {
				return nil, fmt.Errorf("pantheon.syncSpace requires a non-empty spaceId")
			}
			if mr, ok := e.Forge.(MultiRepoForgeController); ok {
				return mr.SyncSpaceRepo(ctx, spaceID, repoAlias)
			}
			return e.Forge.SyncSpace(ctx, spaceID)
		}),
		"tagSpace": bindHostMethod(1, false, func(a hostArgs) (any, error) {
			if e.Forge == nil {
				return nil, fmt.Errorf("forge manager not configured")
			}
			spaceID, tag, msg, repoAlias := a.trimStr(0, ""), a.trimStr(1, ""), a.trimStr(2, ""), a.trimStr(3, "")
			if tag == "" && req.ProjectID != "" {
				spaceID, tag = req.ProjectID, spaceID
			}
			if spaceID == "" || tag == "" {
				return nil, fmt.Errorf("pantheon.tagSpace requires spaceId and version tag")
			}
			if mr, ok := e.Forge.(MultiRepoForgeController); ok {
				return mr.TagSpaceRepo(ctx, spaceID, repoAlias, tag, msg)
			}
			return e.Forge.TagSpace(ctx, spaceID, tag, msg)
		}),
		"addSpaceRepo": bindHostMethod(2, true, func(a hostArgs) (any, error) {
			spaceID := firstStr(a.trimStr(0, ""), req.ProjectID)
			if spaceID == "" {
				return nil, fmt.Errorf("pantheon.addSpaceRepo requires spaceId")
			}
			var in struct {
				URL           string `json:"url"`
				Name          string `json:"name"`
				DefaultBranch string `json:"default_branch"`
				Role          string `json:"role"`
			}
			if err := a.jsonInto(1, &in); err != nil {
				return nil, fmt.Errorf("invalid repo object: %w", err)
			}
			rawURL := strings.TrimSpace(in.URL)
			if rawURL == "" {
				return nil, fmt.Errorf("pantheon.addSpaceRepo requires repo.url")
			}
			proj, err := e.Brain.Store.GetProject(ctx, spaceID)
			if err != nil {
				return nil, err
			}
			alias := brain.NormalizeRepoAlias(in.Name, rawURL)
			branch := firstStr(strings.TrimSpace(in.DefaultBranch), "main")
			role := firstStr(strings.TrimSpace(in.Role), "service")
			repos := append([]brain.ProjectRepo(nil), proj.Manifest.Repos...)
			if len(repos) == 0 && strings.TrimSpace(proj.RepoURL) != "" && !strings.EqualFold(strings.TrimSpace(proj.RepoURL), rawURL) {
				repos = append(repos, brain.ProjectRepo{
					Name:          brain.NormalizeRepoAlias("", proj.RepoURL),
					URL:           strings.TrimSpace(proj.RepoURL),
					DefaultBranch: firstStr(strings.TrimSpace(proj.DefaultBranch), "main"),
					Role:          "primary",
				})
			}
			replaced := false
			for i := range repos {
				if strings.EqualFold(brain.NormalizeRepoAlias(repos[i].Name, repos[i].URL), alias) || strings.EqualFold(strings.TrimSpace(repos[i].URL), rawURL) {
					repos[i] = brain.ProjectRepo{Name: alias, URL: rawURL, DefaultBranch: branch, Role: role}
					replaced = true
					break
				}
			}
			if !replaced {
				repos = append(repos, brain.ProjectRepo{Name: alias, URL: rawURL, DefaultBranch: branch, Role: role})
			}
			proj.Manifest.Repos = repos
			if err := e.Brain.Store.UpsertProject(ctx, proj); err != nil {
				return nil, err
			}
			saved, err := e.Brain.Store.GetProject(ctx, spaceID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"project": saved, "repo": alias}, nil
		}),
		"removeSpaceRepo": bindHostMethod(2, true, func(a hostArgs) (any, error) {
			spaceID := firstStr(a.trimStr(0, ""), req.ProjectID)
			name := a.trimStr(1, "")
			if spaceID == "" || name == "" {
				return nil, fmt.Errorf("pantheon.removeSpaceRepo requires spaceId and repo name")
			}
			proj, err := e.Brain.Store.GetProject(ctx, spaceID)
			if err != nil {
				return nil, err
			}
			kept := make([]brain.ProjectRepo, 0, len(proj.Manifest.Repos))
			removedURL := ""
			found := false
			for _, r := range proj.Manifest.Repos {
				if strings.EqualFold(brain.NormalizeRepoAlias(r.Name, r.URL), name) || strings.EqualFold(r.Name, name) {
					found = true
					removedURL = strings.TrimSpace(r.URL)
					continue
				}
				kept = append(kept, r)
			}
			if !found {
				return nil, fmt.Errorf("repo %q not attached to Space %q", name, spaceID)
			}
			proj.Manifest.Repos = kept
			if removedURL != "" && strings.EqualFold(strings.TrimSpace(proj.RepoURL), removedURL) {
				proj.RepoURL = ""
			}
			if err := e.Brain.Store.UpsertProject(ctx, proj); err != nil {
				return nil, err
			}
			saved, err := e.Brain.Store.GetProject(ctx, spaceID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"project": saved, "removed": name}, nil
		}),
		"rescueRun": bindHostMethod(1, true, func(a hostArgs) (any, error) {
			id := a.trimStr(0, "")
			if id == "" {
				return nil, fmt.Errorf("pantheon.rescueRun requires non-empty changeRef")
			}
			var opts struct {
				Note  string `json:"note"`
				Model string `json:"model"`
			}
			if a.has(1) {
				if err := a.jsonInto(1, &opts); err != nil {
					return nil, fmt.Errorf("invalid rescueRun options: %w", err)
				}
			}
			ch, err := e.Brain.Store.GetForgeChange(ctx, brain.QualifyForgeReference(id, req.ProjectID))
			if err != nil {
				return nil, fmt.Errorf("load change %s: %w", id, err)
			}
			switch ch.Status {
			case brain.ForgeStatusFailed, brain.ForgeStatusAbandoned, brain.ForgeStatusDeclined:
			default:
				return nil, fmt.Errorf("pantheon.rescueRun needs a failed, abandoned or declined change, %s is %s", ch.DisplayID, ch.Status)
			}
			request := StartRunRequest{
				ProjectID: ch.SpaceID, Title: ch.Title, Model: strings.TrimSpace(opts.Model),
				Role: string(router.RoleCode), RetryOf: ch.ID,
				SeedFiles: make(map[string]string, len(ch.Files)), SeedDeleted: append([]string(nil), ch.DeletedFiles...),
			}
			for name, content := range ch.Files {
				request.SeedFiles[name] = content
			}
			request.Prompt = rescueBrief(ch, strings.TrimSpace(opts.Note))
			if e.Runs != nil {
				run, err := e.Runs.StartRun(ctx, request)
				if err == nil && run != nil && (run.Status == "running" || run.Status == "succeeded") {
					observeRunDispatch(ctx, run)
				}
				if err != nil {
					return nil, err
				}
				rescued, gerr := e.Brain.Store.GetForgeChangeByRun(ctx, run.ID)
				if gerr != nil {
					rescued = nil
				}
				return map[string]any{"change": rescued, "run": run}, nil
			}
			if !hasBrain {
				return nil, fmt.Errorf("run starter not configured")
			}
			run := &brain.Run{ID: brain.NewID(), ProjectID: ch.SpaceID, Status: "queued", Brief: request.Prompt, StartedAt: time.Now().UTC()}
			return map[string]any{"change": nil, "run": run}, e.Brain.Store.UpsertRun(ctx, run)
		}),
		"searchSymbols": {minArgs: 1, softBrain: true, emptyList: true, fn: func(a hostArgs) (any, error) {
			spaceID := firstStr(a.trimStr(0, ""), req.ProjectID)
			if spaceID == "" {
				return []brain.SpaceSymbol{}, nil
			}
			return e.Brain.Store.SearchSpaceSymbols(ctx, spaceID, a.trimStr(1, ""), a.int32(2, 25))
		}},
		"readSkill": bindHostMethod(1, false, func(a hostArgs) (any, error) {
			name := filepath.Base(a.trimStr(0, ""))
			if name == "" || name == "." || name == "/" {
				return nil, nil
			}
			var content string
			if hasBrain {
				if req.ProjectID != "" {
					content, _ = e.Brain.Store.GetMeta(ctx, "skill:"+req.ProjectID+":"+name)
				}
				if content == "" {
					content, _ = e.Brain.Store.GetMeta(ctx, "skill:global:"+name)
				}
			}
			if content == "" {
				if raw, err := os.ReadFile(filepath.Join(firstStr(os.Getenv("PANTHEON_SKILLS_DIR"), "/data/skills"), name, "SKILL.md")); err == nil {
					content = string(raw)
				}
			}
			if strings.TrimSpace(content) == "" {
				return nil, nil
			}
			return map[string]string{"name": name, "content": router.RedactSecrets(content)}, nil
		}),
		"webFetch":  webFetchFn,
		"webSearch": webSearchFn,
		"makeSpaceLive": bindHostMethod(1, false, func(a hostArgs) (any, error) {
			if e.Flow == nil {
				return nil, fmt.Errorf("workflow flow controller not configured")
			}
			spaceID := firstStr(a.trimStr(0, ""), req.ProjectID)
			if spaceID == "" {
				return nil, fmt.Errorf("pantheon.makeSpaceLive requires a non-empty spaceId")
			}
			in := MakeLiveInput{SpaceID: spaceID}
			if err := a.jsonInto(1, &in); err != nil {
				return nil, fmt.Errorf("decode makeSpaceLive options: %w", err)
			}
			in.SpaceID = spaceID
			return e.Flow.MakeSpaceLive(ctx, in)
		}),
		"addCheckedRule": bindHostMethod(4, true, func(a hostArgs) (any, error) {
			spaceID := a.trimStr(0, req.ProjectID)
			title := a.trimStr(1, "")
			kind := a.trimStr(2, "")
			if title == "" || kind == "" {
				return nil, fmt.Errorf("pantheon.addCheckedRule requires title and kind")
			}
			spec := json.RawMessage(`{}`)
			if a.has(3) {
				spec = a.rawJSON(3)
			}
			rule := &brain.CheckedRule{SpaceID: spaceID, Title: router.RedactSecrets(title), Kind: kind, Spec: spec}
			if err := e.Brain.Store.CreateCheckedRule(ctx, rule); err != nil {
				return nil, err
			}
			return map[string]any{"rule": rule}, nil
		}),
		"ask": bindHostMethod(3, true, func(a hostArgs) (any, error) {
			var options []string
			if err := a.jsonInto(1, &options); err != nil || len(options) < 2 || len(options) > 9 {
				return nil, fmt.Errorf("pantheon.ask needs two to nine options")
			}
			q, def := router.RedactSecrets(a.trimStr(0, "")), a.trimStr(2, "")
			if q == "" || def == "" {
				return nil, fmt.Errorf("pantheon.ask needs a question and a default")
			}
			item := &brain.BlockedItem{SpaceID: req.ProjectID, Kind: brain.KindQuestion, Title: q, Options: options, Default: def, Resume: "chat"}
			if err := e.Brain.Store.OpenBlockedItem(ctx, item); err != nil {
				return nil, err
			}
			return map[string]string{"id": item.ID}, nil
		}),
		"answerBlocked": bindHostMethod(2, false, func(a hostArgs) (any, error) {
			if strings.TrimSpace(req.RunID) != "" {
				return nil, fmt.Errorf("worker agents cannot answer Blocked items or grant guard overrides")
			}
			id := a.trimStr(0, "")
			asker, ok := e.Runs.(BlockedAnswerer)
			if id == "" || !ok {
				return nil, fmt.Errorf("pantheon.answerBlocked needs the ID of an open Blocked item")
			}
			return asker.AnswerBlocked(ctx, id, a.rawJSON(1))
		}),
		"listRules": {softBrain: true, emptyList: true, fn: func(a hostArgs) (any, error) {
			return e.Brain.Store.ListCheckedRules(ctx, firstStr(a.trimStr(0, ""), req.ProjectID))
		}},
		"setRule": bindHostMethod(2, true, func(a hostArgs) (any, error) {
			id := a.trimStr(0, "")
			if id == "" {
				return nil, fmt.Errorf("pantheon.setRule requires a rule ID")
			}
			return e.Brain.Store.SetCheckedRuleEnabled(ctx, id, a.bool(1))
		}),
		"listWatchers": {softBrain: true, emptyList: true, fn: func(a hostArgs) (any, error) {
			return e.Brain.Store.ListWatchers(ctx, a.trimStr(0, ""))
		}},
		"addWatcher": bindHostMethod(2, true, func(a hostArgs) (any, error) {
			spaceID := firstStr(a.trimStr(0, ""), req.ProjectID)
			kind := strings.ToLower(a.trimStr(1, ""))
			if spaceID == "" || kind == "" {
				return nil, fmt.Errorf("pantheon.addWatcher requires spaceId and kind")
			}
			var opts struct {
				ID          string          `json:"id"`
				Config      json.RawMessage `json:"config"`
				EverySec    int             `json:"every_sec"`
				NextAt      *time.Time      `json:"next_at"`
				CooldownSec int             `json:"cooldown_sec"`
				MaxAttempts int             `json:"max_attempts"`
				Enabled     *bool           `json:"enabled"`
			}
			if err := a.jsonInto(2, &opts); err != nil {
				return nil, fmt.Errorf("decode addWatcher options: %w", err)
			}
			enabled := true
			if opts.Enabled != nil {
				enabled = *opts.Enabled
			}
			watcher := &brain.Watcher{
				ID: opts.ID, SpaceID: spaceID, Kind: kind, Config: opts.Config,
				EverySec: opts.EverySec, NextAt: opts.NextAt, CooldownSec: opts.CooldownSec,
				MaxAttempts: opts.MaxAttempts, Enabled: enabled,
			}
			if err := e.Brain.Store.UpsertWatcher(ctx, watcher); err != nil {
				return nil, err
			}
			return map[string]any{"watcher": watcher}, nil
		}),
		"whereWeAre": bindHostMethod(1, true, func(a hostArgs) (any, error) {
			spaceID := firstStr(a.trimStr(0, ""), req.ProjectID)
			if spaceID == "" {
				return nil, fmt.Errorf("pantheon.whereWeAre requires a non-empty spaceId")
			}
			return e.Brain.SynthesizeWhereWeAre(ctx, spaceID)
		}),
	})

	// Mouth-only local.* tools (STRICTLY bound only when an active LocalBridge is attached to ctx).
	if bridge := LocalBridgeFromContext(ctx); bridge != nil {
		localFn := func(method string, build func(hostArgs) map[string]any) hostMethod {
			return bindHostMethod(0, false, func(a hostArgs) (any, error) {
				resp, err := bridge.Call(ctx, LocalToolRequest{Method: method, Args: build(a)})
				if err != nil {
					return nil, err
				}
				if !resp.OK {
					if msg := strings.TrimSpace(resp.Error); msg != "" {
						return nil, fmt.Errorf("%s", msg)
					}
					return nil, fmt.Errorf("local tool call failed")
				}
				return resp.Result, nil
			})
		}
		reg("local", map[string]hostMethod{
			"on":       localFn("on", func(hostArgs) map[string]any { return map[string]any{} }),
			"off":      localFn("off", func(hostArgs) map[string]any { return map[string]any{} }),
			"revert":   localFn("revert", func(a hostArgs) map[string]any { return map[string]any{"path": a.str(0, "")} }),
			"readFile": localFn("readFile", func(a hostArgs) map[string]any { return map[string]any{"path": a.str(0, "")} }),
			"listDir":  localFn("listDir", func(a hostArgs) map[string]any { return map[string]any{"path": a.str(0, "")} }),
			"writeFile": localFn("writeFile", func(a hostArgs) map[string]any {
				p := map[string]any{"path": a.str(0, ""), "content": a.str(1, "")}
				var opts struct {
					Base64 bool `json:"base64"`
				}
				if a.jsonInto(2, &opts) == nil && opts.Base64 {
					p["encoding"] = "base64"
				}
				return p
			}),
			"batchRead":  localFn("batchRead", func(a hostArgs) map[string]any { return map[string]any{"paths": a.slice(0)} }),
			"batchWrite": localFn("batchWrite", func(a hostArgs) map[string]any { return map[string]any{"files": a.slice(0)} }),
			"exec": localFn("exec", func(a hostArgs) map[string]any {
				p := map[string]any{"cmd": a.str(0, "")}
				var opts map[string]any
				if a.jsonInto(1, &opts) == nil {
					if cwd, ok := opts["cwd"].(string); ok && cwd != "" {
						p["cwd"] = cwd
					}
					if t, ok := opts["timeout_ms"].(float64); ok && t > 0 {
						p["timeout_ms"] = t
					}
				}
				return p
			}),
		})
	}

	effectiveSpaceID := strings.TrimSpace(req.ProjectID)
	if effectiveSpaceID == "" {
		effectiveSpaceID = SpaceIDFromContext(ctx)
	}
	_ = registerNamespace(jsCtx, "mcp_host", hasBrain, map[string]hostMethod{
		"discover": {fn: func(a hostArgs) (any, error) {
			return e.DiscoverAPIs(ctx, a.str(0, ""), nil)
		}},
		"call": {minArgs: 2, redact: true, fn: func(a hostArgs) (any, error) {
			if e.MCP == nil {
				return nil, fmt.Errorf("mcp client not configured")
			}
			server := a.str(0, "")
			allowed, err := e.mcpRouteAllowed(ctx, effectiveSpaceID, server)
			if err != nil {
				return nil, err
			}
			if !allowed {
				return nil, fmt.Errorf("MCP route %s is not allowed in Space %s", server, effectiveSpaceID)
			}
			var callArgs map[string]any
			if err := a.jsonInto(2, &callArgs); err != nil {
				return nil, fmt.Errorf("decode mcp args: %w", err)
			}
			return e.MCP.CallTool(ctx, server, a.str(1, ""), callArgs)
		}},
	})

	mcpServersJSON := "[]"
	if srvs := e.allowedMCPServers(ctx, effectiveSpaceID); len(srvs) > 0 {
		if b, err := json.Marshal(srvs); err == nil {
			mcpServersJSON = string(b)
		}
	}

	prelude := fmt.Sprintf(`
const __pantheonFmt = v => {
  if (typeof v === "string") return v;
  try {
    const s = JSON.stringify(v);
    return s === undefined ? String(v) : s;
  } catch (_) {
    return String(v);
  }
};
const __pantheonLog = (...a) => __pantheon_log(...a.map(__pantheonFmt));
globalThis.console = {
  log: (...a) => __pantheonLog(...a), info: (...a) => __pantheonLog(...a),
  warn: (...a) => __pantheonLog("[warn]", ...a), error: (...a) => __pantheonLog("[error]", ...a)
};
%s
const __makeMCP = s => new Proxy({}, { get: (_, t) => typeof t === "string" ? (a => __bridge_mcp_host("call", JSON.stringify([s, t, a || {}]))) : undefined });
const __mcpTarget = { call: (s, t, a) => __bridge_mcp_host("call", JSON.stringify([s, t, a || {}])), discover: q => __bridge_mcp_host("discover", JSON.stringify([q || ""])) };
for (const s of %s) { if (s && !(s in __mcpTarget)) __mcpTarget[s] = __makeMCP(s); }
globalThis.mcp = new Proxy(__mcpTarget, { get: (t, p) => p in t ? t[p] : (typeof p === "string" ? __makeMCP(p) : undefined) });
`, setup.String(), mcpServersJSON)

	if _, err := jsCtx.Eval("prelude.js", qjs.Code(prelude)); err != nil {
		return fmt.Errorf("init isolate prelude: %w", err)
	}
	return nil
}

var nonSlugRe = regexp.MustCompile(`[^a-z0-9-]+`)

func slugifyProjectID(raw string) string {
	s := strings.Trim(nonSlugRe.ReplaceAllString(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(raw)), "_", "-"), "-"), "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-")
	}
	return s
}

func normalizeProjectStage(raw string) brain.ProjectStage {
	if s := brain.ProjectStage(strings.ToLower(strings.TrimSpace(raw))); brain.ValidStage(s) {
		return s
	}
	return brain.StageSpark
}

// noteAuthor names who leaves a note, the agent of the run or the chat, and the exact model.
func (e *Engine) noteAuthor(ctx context.Context, req ExecRequest) (author, model string) {
	author, model = "chat", strings.TrimSpace(req.Model)
	if req.RunID == "" || e.Brain == nil || e.Brain.Store == nil {
		return author, model
	}
	author = "run " + req.RunID
	if ag, err := e.Brain.Store.GetAgent(ctx, req.RunID); err == nil && ag != nil {
		author = defaultOr(strings.TrimSpace(ag.Name), author)
		model = defaultOr(model, ag.Model)
	}
	return author, model
}

func defaultOr(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}
