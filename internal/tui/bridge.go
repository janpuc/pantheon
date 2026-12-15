package tui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/localai"
)

const (
	localMaxReadBytes      = 256 * 1024
	localMaxBatchReadBytes = 2 * 1024 * 1024
	localMaxBatchFiles     = 64
	localMaxStatReadBytes  = 16 * 1024 * 1024
	localMaxCmdOutput      = 32 * 1024
	localMaxRevertLen      = 64
)

// LocalWriteSummary records one file modified by local.writeFile or local.batchWrite.
type LocalWriteSummary struct {
	Path    string
	Added   int
	Removed int
}

// LocalRevertEntry snapshots a file right before local.writeFile modifies or creates it.
type LocalRevertEntry struct {
	DisplayPath string
	AbsPath     string
	Existed     bool
	PrevContent []byte
	PrevPerm    os.FileMode
	Timestamp   time.Time
}

// LocalApprovalRequest pauses a non-allowlisted local.exec or outside-pinned write until the user approves/denies.
type LocalApprovalRequest struct {
	CallID   string
	Kind     string // exec | write | read
	Command  string
	Path     string
	Cwd      string
	Summary  string
	Decision chan bool
}

// LocalBridgeEvent delivers async bridge UI notifications (approval prompts, auto-write notices, safety blocks, connectivity).
type LocalBridgeEvent struct {
	Approval      *LocalApprovalRequest
	WriteNotice   string
	WrittenFiles  []LocalWriteSummary
	BlockedNotice string
	Connected     *bool
}

type wsBridgeWire struct {
	Type   string         `json:"type"` // call | cancel | result
	CallID string         `json:"call_id"`
	Method string         `json:"method,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
	OK     bool           `json:"ok,omitempty"`
	Result any            `json:"result,omitempty"`
	Error  string         `json:"error,omitempty"`
}

// LocalShellResult holds output from one local shell execution (! command mode or local.exec).
type LocalShellResult struct {
	Command    string
	Cwd        string
	Stdout     string
	Stderr     string
	Combined   string
	ExitCode   int
	DurationMs int64
	Truncated  bool
}

// CommandClassifierFunc evaluates intent/risk for non-authoritative local commands (e.g. via Apple ANE or remote microTask).
type CommandClassifierFunc func(ctx context.Context, command, cwd string) localai.CommandRisk

// LocalBridgeClient maintains the ephemeral reverse WebSocket connection to pantheond and executes Mouth-only local.* RPCs.
type LocalBridgeClient struct {
	SessionID string
	Events    chan LocalBridgeEvent

	baseURL string
	token   string

	mu            sync.Mutex
	pinnedDir     string
	guardMode     string // intent (default) | prompt | strict
	shellOverride string
	hardDeny      []string
	autoAllow     []string
	classifier    CommandClassifierFunc
	allowedRefs   map[string]bool
	knownHashes   map[string]string
	reverts       []LocalRevertEntry
	cancels       map[string]context.CancelFunc
	connected     bool
	stopped       bool
	started       bool
	conn          *websocket.Conn
	writeMu       sync.Mutex
	stopCh        chan struct{}
}

// NewLocalBridgeClient builds an ephemeral local bridge client for one TUI session.
func NewLocalBridgeClient(baseURL, token, pinnedDir string, autoAllow []string) *LocalBridgeClient {
	if autoAllow == nil {
		autoAllow = config.DefaultLocalAutoAllowCommands()
	}
	allowCopy := make([]string, len(autoAllow))
	copy(allowCopy, autoAllow)
	return &LocalBridgeClient{
		SessionID:   brain.NewID(),
		Events:      make(chan LocalBridgeEvent, 32),
		baseURL:     strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:       strings.TrimSpace(token),
		pinnedDir:   strings.TrimSpace(pinnedDir),
		guardMode:   "intent",
		autoAllow:   allowCopy,
		allowedRefs: make(map[string]bool),
		knownHashes: make(map[string]string),
		cancels:     make(map[string]context.CancelFunc),
		stopCh:      make(chan struct{}),
	}
}

// SetGuardConfig applies [local] guard_mode, shell, hard_deny, and auto_allow_commands settings.
func (c *LocalBridgeClient) SetGuardConfig(cfg config.LocalConfig) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.guardMode = cfg.EffectiveGuardMode()
	c.shellOverride = strings.TrimSpace(cfg.Shell)
	if cfg.HardDeny != nil {
		c.hardDeny = append([]string(nil), cfg.HardDeny...)
	}
	if cfg.AutoAllowCommands != nil {
		c.autoAllow = append([]string(nil), cfg.AutoAllowCommands...)
	}
	c.mu.Unlock()
}

// SetGuardMode overrides guardMode ("intent" | "prompt" | "strict").
func (c *LocalBridgeClient) SetGuardMode(mode string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.guardMode = (config.LocalConfig{GuardMode: mode}).EffectiveGuardMode()
	c.mu.Unlock()
}

// SetCommandClassifier attaches an optional async/local AI classifier for intent-guard evaluation.
func (c *LocalBridgeClient) SetCommandClassifier(fn CommandClassifierFunc) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.classifier = fn
	c.mu.Unlock()
}

func (c *LocalBridgeClient) SetPinnedDir(dir string) {
	c.mu.Lock()
	c.pinnedDir = strings.TrimSpace(dir)
	c.mu.Unlock()
}

func (c *LocalBridgeClient) PinnedDir() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pinnedDir
}

func (c *LocalBridgeClient) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

// RecordReferencedFile marks an @-referenced local file as readable and tracks its SHA-256 for write conflict safety.
func (c *LocalBridgeClient) RecordReferencedFile(absPath, sha string) {
	if c == nil || absPath == "" {
		return
	}
	c.mu.Lock()
	c.allowedRefs[absPath] = true
	if sha != "" {
		c.knownHashes[absPath] = sha
	}
	c.mu.Unlock()
}

// Start launches the auto-reconnecting background WebSocket loop.
func (c *LocalBridgeClient) Start() {
	if c == nil || c.baseURL == "" {
		return
	}
	c.mu.Lock()
	if c.started || c.stopped {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.mu.Unlock()
	go c.runLoop()
	go WarmLocalLoginPath(c.shellOverride)
}

// Stop closes the active WebSocket connection and terminates reconnection cleanly.
func (c *LocalBridgeClient) Stop() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	c.stopped = true
	conn := c.conn
	c.conn = nil
	wasConn := c.connected
	c.connected = false
	for _, cancel := range c.cancels {
		cancel()
	}
	c.cancels = make(map[string]context.CancelFunc)
	close(c.stopCh)
	c.mu.Unlock()

	if conn != nil {
		_ = conn.Close()
	}
	if wasConn {
		c.emitConnected(false)
	}
}

func (c *LocalBridgeClient) emitEvent(ev LocalBridgeEvent) {
	if ev.Approval != nil {
		select {
		case c.Events <- ev:
		case <-c.stopCh:
		}
		return
	}
	select {
	case c.Events <- ev:
	default:
	}
}

func (c *LocalBridgeClient) emitEventCtx(ctx context.Context, ev LocalBridgeEvent) error {
	if ev.Approval != nil {
		select {
		case c.Events <- ev:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-c.stopCh:
			return errors.New("bridge stopped")
		}
	}
	c.emitEvent(ev)
	return nil
}

func (c *LocalBridgeClient) emitConnected(state bool) {
	v := state
	c.emitEvent(LocalBridgeEvent{Connected: &v})
}

func (c *LocalBridgeClient) bridgeWSURL() (string, error) {
	u, err := url.Parse(c.baseURL)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/v1/local/bridge"
	c.mu.Lock()
	shOverride := c.shellOverride
	c.mu.Unlock()
	shellBin, shellShort := ResolveLocalShell(shOverride)
	q := u.Query()
	q.Set("session_id", c.SessionID)
	q.Set("shell", shellShort)
	q.Set("shell_bin", shellBin)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

var bridgeReconnectLadder = []time.Duration{
	1 * time.Second,
	2 * time.Second,
	5 * time.Second,
	10 * time.Second,
	30 * time.Second,
}

func (c *LocalBridgeClient) runLoop() {
	defer func() {
		_ = recover()
	}()
	backoffIdx := 0
	for {
		c.mu.Lock()
		stopped := c.stopped
		c.mu.Unlock()
		if stopped {
			return
		}

		wsURL, err := c.bridgeWSURL()
		if err != nil {
			return
		}
		hdr := http.Header{}
		if c.token != "" {
			hdr.Set("Authorization", "Bearer "+c.token)
		}
		dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
		conn, _, err := dialer.Dial(wsURL, hdr)
		if err != nil {
			wait := bridgeReconnectLadder[backoffIdx]
			if backoffIdx < len(bridgeReconnectLadder)-1 {
				backoffIdx++
			}
			select {
			case <-c.stopCh:
				return
			case <-time.After(wait):
				continue
			}
		}

		// Connected cleanly: reset backoff ladder immediately while preserving pinned directory.
		backoffIdx = 0
		c.mu.Lock()
		if c.stopped {
			c.mu.Unlock()
			_ = conn.Close()
			return
		}
		c.conn = conn
		c.connected = true
		c.mu.Unlock()
		c.emitConnected(true)

		c.serveConn(conn)

		c.mu.Lock()
		if c.conn == conn {
			c.conn = nil
		}
		wasConn := c.connected
		c.connected = false
		c.mu.Unlock()
		_ = conn.Close()
		if wasConn {
			c.emitConnected(false)
		}

		wait := bridgeReconnectLadder[backoffIdx]
		if backoffIdx < len(bridgeReconnectLadder)-1 {
			backoffIdx++
		}
		select {
		case <-c.stopCh:
			return
		case <-time.After(wait):
		}
	}
}

func (c *LocalBridgeClient) writeWire(conn *websocket.Conn, msg wsBridgeWire) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return conn.WriteJSON(msg)
}

func (c *LocalBridgeClient) serveConn(conn *websocket.Conn) {
	conn.SetReadLimit(8 << 20)
	_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))
		c.writeMu.Lock()
		defer c.writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteControl(websocket.PongMessage, []byte(appData), time.Now().Add(5*time.Second))
	})

	for {
		var env wsBridgeWire
		if err := conn.ReadJSON(&env); err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(70 * time.Second))

		switch env.Type {
		case "cancel":
			c.mu.Lock()
			cancel := c.cancels[env.CallID]
			delete(c.cancels, env.CallID)
			c.mu.Unlock()
			if cancel != nil {
				cancel()
			}
		case "call":
			callCtx, cancel := context.WithCancel(context.Background())
			c.mu.Lock()
			c.cancels[env.CallID] = cancel
			c.mu.Unlock()
			go func(req wsBridgeWire) {
				defer func() {
					cancel()
					c.mu.Lock()
					delete(c.cancels, req.CallID)
					c.mu.Unlock()
				}()
				resp := c.HandleCall(callCtx, codemode.LocalToolRequest{
					CallID: req.CallID,
					Method: req.Method,
					Args:   req.Args,
				})
				_ = c.writeWire(conn, wsBridgeWire{
					Type:   "result",
					CallID: req.CallID,
					OK:     resp.OK,
					Result: resp.Result,
					Error:  resp.Error,
				})
			}(env)
		}
	}
}

// HandleCall executes one Mouth-only local.* RPC locally with strict allowlist, SHA-256 conflict safety, and approval gates.
func (c *LocalBridgeClient) HandleCall(ctx context.Context, req codemode.LocalToolRequest) codemode.LocalToolResponse {
	switch req.Method {
	case "readFile":
		res, err := c.handleReadFile(ctx, req)
		if err != nil {
			return codemode.LocalToolResponse{CallID: req.CallID, OK: false, Error: err.Error()}
		}
		return codemode.LocalToolResponse{CallID: req.CallID, OK: true, Result: res}
	case "batchRead":
		res, err := c.handleBatchRead(ctx, req)
		if err != nil {
			return codemode.LocalToolResponse{CallID: req.CallID, OK: false, Error: err.Error()}
		}
		return codemode.LocalToolResponse{CallID: req.CallID, OK: true, Result: res}
	case "listDir":
		res, err := c.handleListDir(ctx, req)
		if err != nil {
			return codemode.LocalToolResponse{CallID: req.CallID, OK: false, Error: err.Error()}
		}
		return codemode.LocalToolResponse{CallID: req.CallID, OK: true, Result: res}
	case "writeFile":
		res, err := c.handleWriteFile(ctx, req)
		if err != nil {
			return codemode.LocalToolResponse{CallID: req.CallID, OK: false, Error: err.Error()}
		}
		return codemode.LocalToolResponse{CallID: req.CallID, OK: true, Result: res}
	case "batchWrite":
		res, err := c.handleBatchWrite(ctx, req)
		if err != nil {
			return codemode.LocalToolResponse{CallID: req.CallID, OK: false, Error: err.Error()}
		}
		return codemode.LocalToolResponse{CallID: req.CallID, OK: true, Result: res}
	case "exec":
		res, err := c.handleExec(ctx, req)
		if err != nil {
			return codemode.LocalToolResponse{CallID: req.CallID, OK: false, Error: err.Error()}
		}
		return codemode.LocalToolResponse{CallID: req.CallID, OK: true, Result: res}
	default:
		return codemode.LocalToolResponse{CallID: req.CallID, OK: false, Error: "unsupported local method: " + req.Method}
	}
}

func (c *LocalBridgeClient) requestApproval(ctx context.Context, ar *LocalApprovalRequest) (bool, error) {
	ar.Decision = make(chan bool, 1)
	if err := c.emitEventCtx(ctx, LocalBridgeEvent{Approval: ar}); err != nil {
		return false, err
	}
	select {
	case ok := <-ar.Decision:
		return ok, nil
	case <-ctx.Done():
		return false, ctx.Err()
	case <-c.stopCh:
		return false, errors.New("bridge stopped")
	}
}

func (c *LocalBridgeClient) resolvePath(raw string) (absPath, displayPath string, insidePinned bool, err error) {
	pinned := c.PinnedDir()
	target := strings.TrimSpace(raw)
	if target == "" {
		if pinned == "" {
			return "", "", false, fmt.Errorf("no local workspace pinned")
		}
		target = pinned
	}
	resolved := resolveUserPath(target, pinned)
	if resolved == "" {
		return "", "", false, fmt.Errorf("invalid path %q", raw)
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return "", "", false, err
	}
	inside := false
	disp := target
	if pinned != "" {
		absPinned, perr := filepath.Abs(pinned)
		if perr == nil && isPathWithin(abs, absPinned) {
			inside = true
			if rel, rerr := filepath.Rel(absPinned, abs); rerr == nil {
				disp = filepath.ToSlash(rel)
			}
		}
	}
	return abs, disp, inside, nil
}

func isPathWithin(absTarget, absRoot string) bool {
	if absTarget == "" || absRoot == "" {
		return false
	}
	// Resolve symlinks on existing paths/parents so symlink escapes cannot bypass containment.
	evalTarget := evalPathBestEffort(absTarget)
	evalRoot := evalPathBestEffort(absRoot)
	rel, err := filepath.Rel(evalRoot, evalTarget)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func evalPathBestEffort(p string) string {
	clean := filepath.Clean(p)
	cur := clean
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			if len(tail) == 0 {
				return resolved
			}
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Join(parts...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func (c *LocalBridgeClient) handleReadFile(ctx context.Context, req codemode.LocalToolRequest) (map[string]any, error) {
	rawPath, _ := req.Args["path"].(string)
	if strings.TrimSpace(rawPath) == "" {
		return nil, fmt.Errorf("local.readFile requires path")
	}
	abs, disp, inside, err := c.resolvePath(rawPath)
	if err != nil {
		return nil, err
	}

	if localai.IsSensitivePath(abs) {
		msg := fmt.Sprintf("Blocked read of sensitive path: %s", ShortenLocalPath(abs))
		c.emitEvent(LocalBridgeEvent{BlockedNotice: msg})
		return nil, fmt.Errorf("blocked by safety guard: sensitive credential path %s is protected", ShortenLocalPath(abs))
	}

	c.mu.Lock()
	explicitlyAllowed := c.allowedRefs[abs]
	mode := c.guardMode
	c.mu.Unlock()
	if !inside && !explicitlyAllowed {
		if mode != "prompt" {
			msg := fmt.Sprintf("Blocked read outside workspace: %s", ShortenLocalPath(abs))
			c.emitEvent(LocalBridgeEvent{BlockedNotice: msg})
			return nil, fmt.Errorf("blocked by safety guard: file %s is outside the pinned workspace", ShortenLocalPath(abs))
		}
		approved, err := c.requestApproval(ctx, &LocalApprovalRequest{
			CallID:  req.CallID,
			Kind:    "read",
			Path:    abs,
			Summary: "Read file outside pinned workspace",
		})
		if err != nil {
			return nil, err
		}
		if !approved {
			return nil, fmt.Errorf("denied by user")
		}
	}

	st, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%s is a directory (use local.listDir)", disp)
	}
	if st.Size() > localMaxStatReadBytes {
		return nil, fmt.Errorf("file %s is too large to read (%d bytes, max 16 MiB)", disp, st.Size())
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	sum := sha256Hex(data)
	c.mu.Lock()
	c.knownHashes[abs] = sum
	c.mu.Unlock()

	truncated := false
	content := string(data)
	if len(data) > localMaxReadBytes {
		content = string(data[:localMaxReadBytes])
		truncated = true
	}
	return map[string]any{
		"path":       disp,
		"content":    content,
		"sha256":     sum,
		"size_bytes": len(data),
		"truncated":  truncated,
	}, nil
}

func (c *LocalBridgeClient) handleListDir(ctx context.Context, req codemode.LocalToolRequest) (map[string]any, error) {
	rawPath, _ := req.Args["path"].(string)
	abs, disp, inside, err := c.resolvePath(rawPath)
	if err != nil {
		return nil, err
	}
	if localai.IsSensitivePath(abs) {
		msg := fmt.Sprintf("Blocked access to sensitive path: %s", ShortenLocalPath(abs))
		c.emitEvent(LocalBridgeEvent{BlockedNotice: msg})
		return nil, fmt.Errorf("blocked by safety guard: sensitive credential path %s is protected", ShortenLocalPath(abs))
	}
	if !inside {
		c.mu.Lock()
		mode := c.guardMode
		c.mu.Unlock()
		if mode != "prompt" {
			msg := fmt.Sprintf("Blocked directory listing outside workspace: %s", ShortenLocalPath(abs))
			c.emitEvent(LocalBridgeEvent{BlockedNotice: msg})
			return nil, fmt.Errorf("blocked by safety guard: directory %s is outside the pinned workspace", ShortenLocalPath(abs))
		}
		approved, err := c.requestApproval(ctx, &LocalApprovalRequest{
			CallID:  req.CallID,
			Kind:    "read",
			Path:    abs,
			Summary: "List directory outside pinned workspace",
		})
		if err != nil {
			return nil, err
		}
		if !approved {
			return nil, fmt.Errorf("denied by user")
		}
	}
	ents, err := os.ReadDir(abs)
	if err != nil {
		return nil, err
	}
	type dirItem struct {
		Name      string `json:"name"`
		IsDir     bool   `json:"is_dir"`
		SizeBytes int64  `json:"size_bytes,omitempty"`
	}
	items := make([]dirItem, 0, minInt(len(ents), 400))
	for _, ent := range ents {
		if len(items) >= 400 {
			break
		}
		item := dirItem{Name: ent.Name(), IsDir: ent.IsDir()}
		if !ent.IsDir() {
			if info, ierr := ent.Info(); ierr == nil {
				item.SizeBytes = info.Size()
			}
		}
		items = append(items, item)
	}
	return map[string]any{
		"path":    disp,
		"entries": items,
	}, nil
}

func (c *LocalBridgeClient) handleWriteFile(ctx context.Context, req codemode.LocalToolRequest) (map[string]any, error) {
	rawPath, _ := req.Args["path"].(string)
	content, _ := req.Args["content"].(string)
	if strings.TrimSpace(rawPath) == "" {
		return nil, fmt.Errorf("local.writeFile requires path")
	}
	abs, disp, inside, err := c.resolvePath(rawPath)
	if err != nil {
		return nil, err
	}

	var prevBytes []byte
	var prevPerm os.FileMode = 0o644
	existed := false
	if st, statErr := os.Stat(abs); statErr == nil {
		if st.IsDir() {
			return nil, fmt.Errorf("cannot overwrite directory %s", disp)
		}
		existed = true
		prevPerm = st.Mode().Perm()
		if prevPerm == 0 {
			prevPerm = 0o644
		}
		prevBytes, err = os.ReadFile(abs)
		if err != nil {
			return nil, err
		}
	}

	// Conflict guard: if we previously read/uploaded this file, refuse to silently clobber external disk edits!
	if existed {
		curHash := sha256Hex(prevBytes)
		c.mu.Lock()
		expectedHash, hasKnown := c.knownHashes[abs]
		c.mu.Unlock()
		if hasKnown && expectedHash != curHash {
			return nil, fmt.Errorf("conflict: %s was modified on disk since last read; re-read before writing", disp)
		}
	}

	added, removed := diffLineCounts(string(prevBytes), content)

	if localai.IsSensitivePath(abs) {
		msg := fmt.Sprintf("Blocked write to sensitive path: %s", ShortenLocalPath(abs))
		c.emitEvent(LocalBridgeEvent{BlockedNotice: msg})
		return nil, fmt.Errorf("blocked by safety guard: sensitive credential path %s is protected", ShortenLocalPath(abs))
	}

	// Writes outside the pinned directory are hard-blocked in intent/strict mode and prompt in prompt mode.
	if !inside {
		c.mu.Lock()
		mode := c.guardMode
		c.mu.Unlock()
		if mode != "prompt" {
			msg := fmt.Sprintf("Blocked write outside workspace: %s", ShortenLocalPath(abs))
			c.emitEvent(LocalBridgeEvent{BlockedNotice: msg})
			return nil, fmt.Errorf("blocked by safety guard: writes outside the pinned workspace (%s) are not allowed", ShortenLocalPath(abs))
		}
		approved, err := c.requestApproval(ctx, &LocalApprovalRequest{
			CallID:  req.CallID,
			Kind:    "write",
			Path:    abs,
			Summary: fmt.Sprintf("+%d -%d lines", added, removed),
		})
		if err != nil {
			return nil, err
		}
		if !approved {
			return nil, fmt.Errorf("skipped by user")
		}
	}

	if err := atomicWriteFile(abs, []byte(content), prevPerm); err != nil {
		return nil, err
	}
	newHash := sha256Hex([]byte(content))

	c.mu.Lock()
	c.knownHashes[abs] = newHash
	c.reverts = append(c.reverts, LocalRevertEntry{
		DisplayPath: disp,
		AbsPath:     abs,
		Existed:     existed,
		PrevContent: prevBytes,
		PrevPerm:    prevPerm,
		Timestamp:   time.Now(),
	})
	if len(c.reverts) > localMaxRevertLen {
		c.reverts = c.reverts[len(c.reverts)-localMaxRevertLen:]
	}
	c.mu.Unlock()

	c.emitEvent(LocalBridgeEvent{
		WriteNotice: fmt.Sprintf("Updated %s (+%d -%d)", filepath.Base(disp), added, removed),
		WrittenFiles: []LocalWriteSummary{{
			Path:    disp,
			Added:   added,
			Removed: removed,
		}},
	})

	return map[string]any{
		"path":          disp,
		"bytes_written": len(content),
		"sha256":        newHash,
		"added":         added,
		"removed":       removed,
	}, nil
}

func (c *LocalBridgeClient) handleBatchRead(ctx context.Context, req codemode.LocalToolRequest) (map[string]any, error) {
	rawPaths, ok := req.Args["paths"].([]any)
	if !ok || len(rawPaths) == 0 {
		return nil, fmt.Errorf("local.batchRead requires non-empty paths array")
	}
	if len(rawPaths) > localMaxBatchFiles {
		return nil, fmt.Errorf("local.batchRead exceeds max %d files per batch", localMaxBatchFiles)
	}
	results := make([]map[string]any, 0, len(rawPaths))
	totalBytes := 0
	readCount := 0
	errCount := 0
	for _, rp := range rawPaths {
		p, _ := rp.(string)
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if totalBytes >= localMaxBatchReadBytes {
			errCount++
			results = append(results, map[string]any{
				"path":  p,
				"error": "batch read payload cap reached (2 MiB)",
			})
			continue
		}
		res, err := c.handleReadFile(ctx, codemode.LocalToolRequest{
			CallID: req.CallID,
			Method: "readFile",
			Args:   map[string]any{"path": p},
		})
		if err != nil {
			errCount++
			results = append(results, map[string]any{
				"path":  p,
				"error": err.Error(),
			})
			continue
		}
		if content, ok := res["content"].(string); ok {
			rem := localMaxBatchReadBytes - totalBytes
			if len(content) > rem {
				res["content"] = content[:rem]
				res["truncated"] = true
				totalBytes = localMaxBatchReadBytes
			} else {
				totalBytes += len(content)
			}
		}
		readCount++
		results = append(results, res)
	}
	return map[string]any{
		"files":       results,
		"read_count":  readCount,
		"error_count": errCount,
	}, nil
}

func (c *LocalBridgeClient) handleBatchWrite(ctx context.Context, req codemode.LocalToolRequest) (map[string]any, error) {
	rawFiles, ok := req.Args["files"].([]any)
	if !ok || len(rawFiles) == 0 {
		return nil, fmt.Errorf("local.batchWrite requires non-empty files array")
	}
	if len(rawFiles) > localMaxBatchFiles {
		return nil, fmt.Errorf("local.batchWrite exceeds max %d files per batch", localMaxBatchFiles)
	}

	type preparedWrite struct {
		abs      string
		disp     string
		inside   bool
		content  string
		existed  bool
		prev     []byte
		prevPerm os.FileMode
		added    int
		removed  int
	}
	prepared := make([]preparedWrite, 0, len(rawFiles))
	var outsidePaths []string
	totalAdded := 0
	totalRemoved := 0

	for i, rf := range rawFiles {
		m, ok := rf.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("local.batchWrite item %d must be an object {path, content}", i)
		}
		rawPath, _ := m["path"].(string)
		content, _ := m["content"].(string)
		expectedSHA, _ := m["expected_sha256"].(string)
		expectedSHA = strings.TrimSpace(expectedSHA)
		if strings.TrimSpace(rawPath) == "" {
			return nil, fmt.Errorf("local.batchWrite item %d requires path", i)
		}
		abs, disp, inside, err := c.resolvePath(rawPath)
		if err != nil {
			return nil, err
		}
		if localai.IsSensitivePath(abs) {
			msg := fmt.Sprintf("Blocked write to sensitive path: %s", ShortenLocalPath(abs))
			c.emitEvent(LocalBridgeEvent{BlockedNotice: msg})
			return nil, fmt.Errorf("blocked by safety guard: sensitive credential path %s is protected", ShortenLocalPath(abs))
		}
		var prevBytes []byte
		var prevPerm os.FileMode = 0o644
		existed := false
		if st, statErr := os.Stat(abs); statErr == nil {
			if st.IsDir() {
				return nil, fmt.Errorf("cannot overwrite directory %s", disp)
			}
			existed = true
			prevPerm = st.Mode().Perm()
			if prevPerm == 0 {
				prevPerm = 0o644
			}
			prevBytes, err = os.ReadFile(abs)
			if err != nil {
				return nil, err
			}
		}
		if existed {
			curHash := sha256Hex(prevBytes)
			if expectedSHA != "" && !strings.EqualFold(expectedSHA, curHash) {
				return nil, fmt.Errorf("conflict: %s sha256 mismatch (expected %s, got %s)", disp, expectedSHA, curHash)
			}
			c.mu.Lock()
			knownHash, hasKnown := c.knownHashes[abs]
			c.mu.Unlock()
			if expectedSHA == "" && hasKnown && knownHash != curHash {
				return nil, fmt.Errorf("conflict: %s was modified on disk since last read; re-read before writing", disp)
			}
		} else if expectedSHA != "" {
			return nil, fmt.Errorf("conflict: %s does not exist on disk (expected sha256 %s)", disp, expectedSHA)
		}
		added, removed := diffLineCounts(string(prevBytes), content)
		if !inside {
			outsidePaths = append(outsidePaths, abs)
		}
		totalAdded += added
		totalRemoved += removed
		prepared = append(prepared, preparedWrite{
			abs:      abs,
			disp:     disp,
			inside:   inside,
			content:  content,
			existed:  existed,
			prev:     prevBytes,
			prevPerm: prevPerm,
			added:    added,
			removed:  removed,
		})
	}

	if len(outsidePaths) > 0 {
		c.mu.Lock()
		mode := c.guardMode
		c.mu.Unlock()
		if mode != "prompt" {
			msg := fmt.Sprintf("Blocked write outside workspace: %s", ShortenLocalPath(outsidePaths[0]))
			c.emitEvent(LocalBridgeEvent{BlockedNotice: msg})
			return nil, fmt.Errorf("blocked by safety guard: writes outside the pinned workspace (%s) are not allowed", ShortenLocalPath(outsidePaths[0]))
		}
		approved, err := c.requestApproval(ctx, &LocalApprovalRequest{
			CallID:  req.CallID,
			Kind:    "write",
			Path:    outsidePaths[0],
			Summary: fmt.Sprintf("batch write %d files (+%d -%d lines)", len(prepared), totalAdded, totalRemoved),
		})
		if err != nil {
			return nil, err
		}
		if !approved {
			return nil, fmt.Errorf("skipped by user")
		}
	}

	writtenOut := make([]map[string]any, 0, len(prepared))
	summaries := make([]LocalWriteSummary, 0, len(prepared))
	now := time.Now()
	for _, pw := range prepared {
		if err := atomicWriteFile(pw.abs, []byte(pw.content), pw.prevPerm); err != nil {
			return nil, err
		}
		newHash := sha256Hex([]byte(pw.content))
		c.mu.Lock()
		c.knownHashes[pw.abs] = newHash
		c.reverts = append(c.reverts, LocalRevertEntry{
			DisplayPath: pw.disp,
			AbsPath:     pw.abs,
			Existed:     pw.existed,
			PrevContent: pw.prev,
			PrevPerm:    pw.prevPerm,
			Timestamp:   now,
		})
		if len(c.reverts) > localMaxRevertLen {
			c.reverts = c.reverts[len(c.reverts)-localMaxRevertLen:]
		}
		c.mu.Unlock()

		writtenOut = append(writtenOut, map[string]any{
			"path":          pw.disp,
			"bytes_written": len(pw.content),
			"sha256":        newHash,
			"added":         pw.added,
			"removed":       pw.removed,
		})
		summaries = append(summaries, LocalWriteSummary{
			Path:    pw.disp,
			Added:   pw.added,
			Removed: pw.removed,
		})
	}

	notice := fmt.Sprintf("Updated %d files (+%d -%d)", len(summaries), totalAdded, totalRemoved)
	if len(summaries) == 1 {
		notice = fmt.Sprintf("Updated %s (+%d -%d)", filepath.Base(summaries[0].Path), totalAdded, totalRemoved)
	}
	c.emitEvent(LocalBridgeEvent{
		WriteNotice:  notice,
		WrittenFiles: summaries,
	})

	return map[string]any{
		"files":         writtenOut,
		"count":         len(writtenOut),
		"total_added":   totalAdded,
		"total_removed": totalRemoved,
	}, nil
}

// RevertFile restores the latest local.writeFile snapshot matching targetPath (or the most recent edit if empty).
func (c *LocalBridgeClient) RevertFile(targetPath string) (string, error) {
	if c == nil {
		return "", fmt.Errorf("no local edits to revert")
	}
	target := strings.TrimSpace(targetPath)
	c.mu.Lock()
	idx := -1
	for i := len(c.reverts) - 1; i >= 0; i-- {
		e := c.reverts[i]
		if target == "" || e.DisplayPath == target || filepath.Base(e.DisplayPath) == target || e.AbsPath == target {
			idx = i
			break
		}
	}
	if idx < 0 {
		c.mu.Unlock()
		if target == "" {
			return "", fmt.Errorf("no local edits to revert")
		}
		return "", fmt.Errorf("no local snapshot found for %s", target)
	}
	entry := c.reverts[idx]
	c.reverts = append(c.reverts[:idx], c.reverts[idx+1:]...)
	c.mu.Unlock()

	if !entry.Existed {
		if err := os.Remove(entry.AbsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		c.mu.Lock()
		delete(c.knownHashes, entry.AbsPath)
		c.mu.Unlock()
		return fmt.Sprintf("Reverted %s (removed newly created file).", entry.DisplayPath), nil
	}

	if err := atomicWriteFile(entry.AbsPath, entry.PrevContent, entry.PrevPerm); err != nil {
		return "", err
	}
	c.mu.Lock()
	c.knownHashes[entry.AbsPath] = sha256Hex(entry.PrevContent)
	c.mu.Unlock()
	return fmt.Sprintf("Reverted %s to previous local content.", entry.DisplayPath), nil
}

func (c *LocalBridgeClient) handleExec(ctx context.Context, req codemode.LocalToolRequest) (map[string]any, error) {
	cmdStr, _ := req.Args["cmd"].(string)
	cmdStr = strings.TrimSpace(cmdStr)
	if cmdStr == "" {
		return nil, fmt.Errorf("local.exec requires cmd")
	}
	cwd := c.PinnedDir()
	insidePinned := cwd != ""
	if rawCwd, ok := req.Args["cwd"].(string); ok && strings.TrimSpace(rawCwd) != "" {
		absCwd, _, inside, err := c.resolvePath(rawCwd)
		if err != nil {
			return nil, err
		}
		cwd = absCwd
		insidePinned = inside
	}

	c.mu.Lock()
	mode := c.guardMode
	shOverride := c.shellOverride
	hardDeny := append([]string(nil), c.hardDeny...)
	allowlist := append([]string(nil), c.autoAllow...)
	classifier := c.classifier
	c.mu.Unlock()

	// 1. 0ms deterministic Hard-Deny List is enforced unconditionally across every guard mode.
	if blocked, reason := localai.CheckHardDeny(cmdStr, hardDeny); blocked {
		c.emitEvent(LocalBridgeEvent{
			BlockedNotice: fmt.Sprintf("Blocked destructive command: %s (%s)", cmdStr, reason),
		})
		return nil, fmt.Errorf("Blocked by safety guard (destructive): %s. Ask the user to run this explicitly with !%s if intended.", reason, cmdStr)
	}

	switch mode {
	case "prompt":
		if !insidePinned || !IsCommandAutoAllowed(cmdStr, allowlist) {
			approved, err := c.requestApproval(ctx, &LocalApprovalRequest{
				CallID:  req.CallID,
				Kind:    "exec",
				Command: cmdStr,
				Cwd:     cwd,
			})
			if err != nil {
				return nil, err
			}
			if !approved {
				return nil, fmt.Errorf("denied by user")
			}
		}
	default: // "intent" (default, zero y/n popups) or "strict"
		risk, auth := localai.ClassifyCommandFast(cmdStr)
		if !auth && classifier != nil {
			clsCtx, cancelCls := context.WithTimeout(ctx, 1800*time.Millisecond)
			refined := classifier(clsCtx, cmdStr, cwd)
			cancelCls()
			if strings.TrimSpace(refined.Gloss) != "" {
				// Never downgrade a deterministic destructive classification.
				if risk.Risk == localai.RiskDestructive {
					refined.Risk = localai.RiskDestructive
				}
				risk = refined
			}
		}
		switch {
		case risk.Risk == localai.RiskDestructive:
			gloss := strings.TrimSpace(risk.Gloss)
			if gloss == "" {
				gloss = "destructive command"
			}
			c.emitEvent(LocalBridgeEvent{
				BlockedNotice: fmt.Sprintf("Blocked destructive command: %s (%s)", cmdStr, gloss),
			})
			return nil, fmt.Errorf("Blocked by safety guard (destructive): %s. Ask the user to run this explicitly with !%s if intended.", gloss, cmdStr)
		case risk.Risk == localai.RiskMutating && (mode == "strict" || !insidePinned):
			gloss := strings.TrimSpace(risk.Gloss)
			if gloss == "" {
				gloss = "mutating command outside workspace"
			}
			c.emitEvent(LocalBridgeEvent{
				BlockedNotice: fmt.Sprintf("Blocked command outside workspace: %s (%s)", cmdStr, gloss),
			})
			return nil, fmt.Errorf("Blocked by safety guard (mutating): %s. Ask the user to run this explicitly with !%s if intended.", gloss, cmdStr)
		}
	}

	timeout := 30 * time.Second
	if ms, ok := req.Args["timeout_ms"].(float64); ok && ms > 0 {
		if ms > 120000 {
			ms = 120000
		}
		timeout = time.Duration(ms) * time.Millisecond
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	res, err := RunAgentShellCommand(runCtx, cmdStr, cwd, shOverride)
	if err != nil && res.ExitCode == 0 {
		return nil, err
	}
	return map[string]any{
		"stdout":      res.Stdout,
		"stderr":      res.Stderr,
		"exit_code":   res.ExitCode,
		"duration_ms": res.DurationMs,
		"truncated":   res.Truncated,
	}, nil
}

// IsCommandAutoAllowed strictly verifies that cmd matches an allowlisted read-only prefix
// AND contains ZERO shell metacharacters, chaining, pipes, redirection, subshells, or destructive find flags.
func IsCommandAutoAllowed(cmd string, allowlist []string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" || len(allowlist) == 0 {
		return false
	}
	if strings.ContainsAny(trimmed, ";|&><`\n\r") {
		return false
	}
	if strings.Contains(trimmed, "$(") || strings.Contains(trimmed, "${") {
		return false
	}
	// Block destructive find flags, path escapes (.., ~, leading /), and dangerous git execution flags.
	fields := strings.Fields(trimmed)
	for _, rawArg := range fields[1:] {
		arg := strings.Trim(rawArg, "\"'")
		if arg == "" {
			continue
		}
		if strings.Contains(arg, "..") || strings.HasPrefix(arg, "~") || strings.HasPrefix(arg, "/") {
			return false
		}
		if len(fields) > 0 && fields[0] == "git" {
			switch arg {
			case "-c", "-C", "--exec", "--exec-path", "--upload-pack", "--receive-pack", "--ext-diff", "--pager", "--git-dir", "--work-tree":
				return false
			}
			for _, pfx := range []string{"-c=", "--exec=", "--exec-path=", "--upload-pack=", "--receive-pack=", "--ext-diff=", "--pager=", "--git-dir=", "--work-tree="} {
				if strings.HasPrefix(arg, pfx) {
					return false
				}
			}
		}
	}
	if len(fields) > 0 && fields[0] == "find" {
		for _, f := range fields[1:] {
			switch f {
			case "-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprintf", "-fls":
				return false
			}
		}
	}
	for _, rawPrefix := range allowlist {
		prefix := strings.TrimSpace(rawPrefix)
		if prefix == "" {
			continue
		}
		if trimmed == prefix || strings.HasPrefix(trimmed, prefix+" ") {
			return true
		}
	}
	return false
}

// ResolveLocalShell resolves the executing shell binary and short name ("fish", "zsh", "bash", "nu", "sh").
func ResolveLocalShell(override string) (binary string, shortName string) {
	sh := strings.TrimSpace(override)
	if sh == "" {
		sh = strings.TrimSpace(os.Getenv("SHELL"))
	}
	if sh == "" {
		sh = "/bin/sh"
	}
	base := strings.ToLower(filepath.Base(sh))
	if base == "" || base == "." || base == "/" {
		base = "sh"
	}
	return sh, base
}

var (
	loginPathOnce   sync.Once
	cachedLoginPath string
)

// WarmLocalLoginPath snapshots the user's login-shell PATH once so fast non-interactive
// agent local.exec calls (/bin/sh -c) preserve brew/mise/go/node binaries without paying
// interactive shell startup latency on every command.
func WarmLocalLoginPath(shellOverride string) string {
	loginPathOnce.Do(func() {
		base := os.Getenv("PATH")
		shellBin, shellShort := ResolveLocalShell(shellOverride)
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()

		var probeCmd *exec.Cmd
		switch shellShort {
		case "fish":
			probeCmd = exec.CommandContext(ctx, shellBin, "-l", "-c", "string join : $PATH")
		case "nu", "nushell":
			probeCmd = exec.CommandContext(ctx, shellBin, "-l", "-c", "$env.PATH | str join ':'")
		default:
			probeCmd = exec.CommandContext(ctx, shellBin, "-l", "-c", `printf '%s' "$PATH"`)
		}
		out, err := probeCmd.Output()
		if err == nil {
			probed := strings.TrimSpace(string(out))
			if probed != "" {
				cachedLoginPath = mergePathLists(probed, base)
				return
			}
		}
		cachedLoginPath = base
	})
	return cachedLoginPath
}

func mergePathLists(primary, fallback string) string {
	seen := make(map[string]bool)
	var parts []string
	sep := string(os.PathListSeparator)
	for _, list := range []string{primary, fallback} {
		for _, entry := range strings.Split(list, sep) {
			entry = strings.TrimSpace(entry)
			if entry == "" || seen[entry] {
				continue
			}
			seen[entry] = true
			parts = append(parts, entry)
		}
	}
	return strings.Join(parts, sep)
}

func hasFishSpecificSyntax(cmd string) bool {
	if strings.Contains(cmd, "$status") || strings.Contains(cmd, "; and ") || strings.Contains(cmd, "; or ") {
		return true
	}
	trimmed := strings.TrimSpace(cmd)
	return strings.HasPrefix(trimmed, "set -gx ") || strings.HasPrefix(trimmed, "set -l ") || strings.HasPrefix(trimmed, "string match ")
}

func buildAgentShellEnv(shellOverride string) []string {
	env := buildLocalShellEnv()
	loginPath := WarmLocalLoginPath(shellOverride)
	if loginPath == "" {
		return env
	}
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			if !replaced {
				out = append(out, "PATH="+loginPath)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, "PATH="+loginPath)
	}
	return out
}

// RunAgentShellCommand executes an AI agent local.exec command via fast non-interactive /bin/sh -c
// (or fish --no-config -c only when fish-specific syntax is detected) over standard pipes using the
// once-captured login PATH, eliminating ~1.5-2.5s interactive PTY/shell-config startup overhead.
func RunAgentShellCommand(ctx context.Context, cmdStr, cwd, shellOverride string) (LocalShellResult, error) {
	shellBin := "/bin/sh"
	args := []string{"-c", cmdStr}
	if hasFishSpecificSyntax(cmdStr) {
		if fishPath, err := exec.LookPath("fish"); err == nil && fishPath != "" {
			shellBin = fishPath
			args = []string{"--no-config", "-c", cmdStr}
		} else if shBin, shShort := ResolveLocalShell(shellOverride); shShort == "fish" {
			shellBin = shBin
			args = []string{"--no-config", "-c", cmdStr}
		}
	}
	if _, err := os.Stat(shellBin); err != nil {
		shellBin, _ = ResolveLocalShell(shellOverride)
		args = []string{"-c", cmdStr}
	}

	start := time.Now()
	cmd := exec.CommandContext(ctx, shellBin, args...)
	configureCmdProcessGroup(cmd)
	cmd.Env = buildAgentShellEnv(shellOverride)
	if strings.TrimSpace(cwd) != "" {
		cmd.Dir = cwd
	}
	var outBuf, errBuf cappedBuffer
	outBuf.limit = localMaxCmdOutput
	errBuf.limit = localMaxCmdOutput
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	runErr := cmd.Run()
	dur := time.Since(start).Milliseconds()

	exitCode := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
		}
	}

	stdoutStr := outBuf.buf.String()
	stderrStr := errBuf.buf.String()
	combined := stdoutStr
	if stderrStr != "" {
		if combined != "" && !strings.HasSuffix(combined, "\n") {
			combined += "\n"
		}
		combined += stderrStr
	}
	truncated := outBuf.truncated || errBuf.truncated
	if len(combined) > localMaxCmdOutput {
		combined = combined[:localMaxCmdOutput]
		truncated = true
	}

	return LocalShellResult{
		Command:    cmdStr,
		Cwd:        cwd,
		Stdout:     stdoutStr,
		Stderr:     stderrStr,
		Combined:   combined,
		ExitCode:   exitCode,
		DurationMs: dur,
		Truncated:  truncated,
	}, runErr
}

// RunLocalShellCommand runs cmd in cwd using the user's active $SHELL inside a PTY (with pipe fallback), capping output at 32 KiB.
func RunLocalShellCommand(ctx context.Context, cmdStr, cwd string) (LocalShellResult, error) {
	return RunLocalShellCommandWithShell(ctx, cmdStr, cwd, "")
}

// RunLocalShellCommandWithShell runs cmd in cwd using shellOverride (or $SHELL -> /bin/sh) inside a PTY on Unix
// so TTY-sensitive tools like eza and fish aliases behave natively, falling back cleanly to pipes if PTY open fails.
func RunLocalShellCommandWithShell(ctx context.Context, cmdStr, cwd, shellOverride string) (LocalShellResult, error) {
	shell, _ := ResolveLocalShell(shellOverride)
	if res, usedPTY, err := runLocalShellPTY(ctx, shell, cmdStr, cwd); usedPTY {
		return res, err
	}

	start := time.Now()
	cmd := exec.CommandContext(ctx, shell, "-c", cmdStr)
	configureCmdProcessGroup(cmd)
	cmd.Env = buildLocalShellEnv()
	if strings.TrimSpace(cwd) != "" {
		cmd.Dir = cwd
	}
	var outBuf, errBuf cappedBuffer
	outBuf.limit = localMaxCmdOutput
	errBuf.limit = localMaxCmdOutput
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	runErr := cmd.Run()
	dur := time.Since(start).Milliseconds()

	exitCode := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
		}
	}

	stdoutStr := outBuf.buf.String()
	stderrStr := errBuf.buf.String()
	combined := stdoutStr
	if stderrStr != "" {
		if combined != "" && !strings.HasSuffix(combined, "\n") {
			combined += "\n"
		}
		combined += stderrStr
	}
	truncated := outBuf.truncated || errBuf.truncated
	if len(combined) > localMaxCmdOutput {
		combined = combined[:localMaxCmdOutput]
		truncated = true
	}

	return LocalShellResult{
		Command:    cmdStr,
		Cwd:        cwd,
		Stdout:     stdoutStr,
		Stderr:     stderrStr,
		Combined:   combined,
		ExitCode:   exitCode,
		DurationMs: dur,
		Truncated:  truncated,
	}, runErr
}

type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	rem := c.limit - c.buf.Len()
	if rem <= 0 {
		c.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = c.buf.Write(p[:rem])
		c.truncated = true
		return len(p), nil
	}
	return c.buf.Write(p)
}

func atomicWriteFile(absPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(absPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".pantheon-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, absPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func diffLineCounts(before, after string) (added, removed int) {
	if before == "" && after == "" {
		return 0, 0
	}
	var oldLines, newLines []string
	if before != "" {
		oldLines = strings.Split(before, "\n")
	}
	if after != "" {
		newLines = strings.Split(after, "\n")
	}
	counts := make(map[string]int, len(oldLines))
	for _, l := range oldLines {
		counts[l]++
	}
	for _, l := range newLines {
		if counts[l] > 0 {
			counts[l]--
		} else {
			added++
		}
	}
	for _, rem := range counts {
		removed += rem
	}
	return added, removed
}
