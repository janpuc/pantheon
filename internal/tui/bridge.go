package tui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/localai"
	"github.com/janpuc/pantheon/internal/procgroup"
)

const (
	localMaxReadBytes      = 256 * 1024
	localMaxBatchReadBytes = 2 * 1024 * 1024
	localMaxBatchFiles     = 64
	localMaxStatReadBytes  = 16 * 1024 * 1024
	localMaxCmdOutput      = 32 * 1024
	localMaxRevertLen      = 64
)

type (
	LocalWriteSummary struct {
		Path           string
		Added, Removed int
	}
	LocalRevertEntry struct {
		DisplayPath, AbsPath string
		Existed              bool
		PrevContent          []byte
		PrevPerm             os.FileMode
		PostSHA256           string
		Timestamp            time.Time
		file                 string
	}
	LocalApprovalRequest struct {
		CallID, Kind, Command, Path, Cwd, Summary string
		Decision                                  chan bool
	}
	LocalBridgeEvent struct {
		Approval                   *LocalApprovalRequest
		WriteNotice, BlockedNotice string
		WrittenFiles               []LocalWriteSummary
		Connected                  *bool
		Enabled                    *bool
	}
	wsBridgeWire struct {
		Type   string         `json:"type"`
		CallID string         `json:"call_id"`
		Method string         `json:"method,omitempty"`
		Args   map[string]any `json:"args,omitempty"`
		OK     bool           `json:"ok,omitempty"`
		Result any            `json:"result,omitempty"`
		Error  string         `json:"error,omitempty"`
	}
	LocalShellResult struct {
		Command, Cwd, Stdout, Stderr, Combined string
		ExitCode                               int
		DurationMs                             int64
		Truncated                              bool
	}
	CommandClassifierFunc func(ctx context.Context, command, cwd string) localai.CommandRisk
	bridgeGuardSnap       struct {
		mode, shell string
		classifier  CommandClassifierFunc
		hardDeny    []string
		autoAllow   []string
	}
)

type LocalBridgeClient struct {
	SessionID, baseURL, token string
	Events                    chan LocalBridgeEvent

	mu                                  sync.Mutex
	pinnedDir, guardMode, shellOverride string
	hardDeny, autoAllow                 []string
	classifier                          CommandClassifierFunc
	allowedRefs                         map[string]bool
	knownHashes                         map[string]string
	reverts                             []LocalRevertEntry
	enabled                             bool
	cancels                             map[string]context.CancelFunc
	connected, stopped, started         bool
	conn                                *websocket.Conn
	writeMu                             sync.Mutex
	stopCh                              chan struct{}
}

func NewLocalBridgeClient(baseURL, token, pinnedDir string, autoAllow []string) *LocalBridgeClient {
	if autoAllow == nil {
		autoAllow = config.DefaultLocalAutoAllowCommands()
	}
	return &LocalBridgeClient{
		SessionID: brain.NewID(), Events: make(chan LocalBridgeEvent, 32),
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), token: strings.TrimSpace(token),
		pinnedDir: strings.TrimSpace(pinnedDir), enabled: true, guardMode: "intent", autoAllow: slices.Clone(autoAllow),
		allowedRefs: make(map[string]bool), knownHashes: make(map[string]string),
		cancels: make(map[string]context.CancelFunc), stopCh: make(chan struct{}),
	}
}

// loadJournal restores the revert journal from disk, so undo works after a restart.
func (c *LocalBridgeClient) loadJournal() {
	entries, files := journalLoad()
	for i := range entries {
		entries[i].file = files[i]
	}
	c.withLock(func() { c.reverts = entries })
}

func (c *LocalBridgeClient) SetGuardConfig(cfg config.LocalConfig) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.guardMode, c.shellOverride = cfg.EffectiveGuardMode(), strings.TrimSpace(cfg.Shell)
	if cfg.HardDeny != nil {
		c.hardDeny = slices.Clone(cfg.HardDeny)
	}
	if cfg.AutoAllowCommands != nil {
		c.autoAllow = slices.Clone(cfg.AutoAllowCommands)
	}
}

func (c *LocalBridgeClient) withLock(fn func()) {
	if c != nil {
		c.mu.Lock()
		fn()
		c.mu.Unlock()
	}
}

func (c *LocalBridgeClient) SetGuardMode(mode string) {
	c.withLock(func() { c.guardMode = (config.LocalConfig{GuardMode: mode}).EffectiveGuardMode() })
}
func (c *LocalBridgeClient) SetCommandClassifier(fn CommandClassifierFunc) {
	c.withLock(func() { c.classifier = fn })
}
func (c *LocalBridgeClient) SetPinnedDir(dir string) {
	c.withLock(func() { c.pinnedDir = strings.TrimSpace(dir) })
}

// SetEnabled turns local access on or off. While it is off every call is refused.
func (c *LocalBridgeClient) SetEnabled(on bool)     { c.withLock(func() { c.enabled = on }) }
func (c *LocalBridgeClient) Enabled() (on bool)     { c.withLock(func() { on = c.enabled }); return }
func (c *LocalBridgeClient) PinnedDir() (d string)  { c.withLock(func() { d = c.pinnedDir }); return }
func (c *LocalBridgeClient) IsConnected() (ok bool) { c.withLock(func() { ok = c.connected }); return }
func (c *LocalBridgeClient) guardSnap() (s bridgeGuardSnap) {
	c.withLock(func() {
		s = bridgeGuardSnap{c.guardMode, c.shellOverride, c.classifier, slices.Clone(c.hardDeny), slices.Clone(c.autoAllow)}
	})
	return
}
func (c *LocalBridgeClient) RecordReferencedFile(absPath, sha string) {
	if absPath != "" {
		c.withLock(func() {
			c.allowedRefs[absPath] = true
			if sha != "" {
				c.knownHashes[absPath] = sha
			}
		})
	}
}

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
	sh := c.shellOverride
	c.mu.Unlock()
	go c.runLoop()
	go WarmLocalLoginPath(sh)
}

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
	conn, wasConn := c.conn, c.connected
	c.conn, c.connected = nil, false
	for _, cancel := range c.cancels {
		cancel()
	}
	clear(c.cancels)
	close(c.stopCh)
	c.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	if wasConn {
		_ = c.emitEventCtx(nil, LocalBridgeEvent{Connected: ptr(false)})
	}
}

func (c *LocalBridgeClient) emitEventCtx(ctx context.Context, ev LocalBridgeEvent) error {
	if ev.Approval != nil {
		var done <-chan struct{}
		if ctx != nil {
			done = ctx.Done()
		}
		select {
		case c.Events <- ev:
			return nil
		case <-done:
			return ctx.Err()
		case <-c.stopCh:
			return pick(ctx == nil, nil, errors.New("bridge stopped"))
		}
	}
	select {
	case c.Events <- ev:
	default:
	}
	return nil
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
	shellBin, shellShort := ResolveLocalShell(c.guardSnap().shell)
	q := u.Query()
	q.Set("session_id", c.SessionID)
	q.Set("shell", shellShort)
	q.Set("shell_bin", shellBin)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

var bridgeReconnectLadder = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second}

func (c *LocalBridgeClient) runLoop() {
	defer func() { _ = recover() }()
	backoffIdx := 0
	for {
		c.mu.Lock()
		stopped := c.stopped
		c.mu.Unlock()
		wsURL, err := c.bridgeWSURL()
		if stopped || err != nil {
			return
		}
		hdr := http.Header{}
		if c.token != "" {
			hdr.Set("Authorization", "Bearer "+c.token)
		}
		if conn, _, err := (&websocket.Dialer{HandshakeTimeout: 10 * time.Second}).Dial(wsURL, hdr); err == nil {
			backoffIdx = 0
			c.mu.Lock()
			if c.stopped {
				c.mu.Unlock()
				_ = conn.Close()
				return
			}
			c.conn, c.connected = conn, true
			c.mu.Unlock()
			_ = c.emitEventCtx(nil, LocalBridgeEvent{Connected: ptr(true)})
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
				_ = c.emitEventCtx(nil, LocalBridgeEvent{Connected: ptr(false)})
			}
		}
		wait := bridgeReconnectLadder[backoffIdx]
		backoffIdx = min(backoffIdx+1, len(bridgeReconnectLadder)-1)
		select {
		case <-c.stopCh:
			return
		case <-time.After(wait):
		}
	}
}

func (c *LocalBridgeClient) serveConn(conn *websocket.Conn) {
	conn.SetReadLimit(8 << 20)
	resetRead := func() { _ = conn.SetReadDeadline(time.Now().Add(70 * time.Second)) }
	resetRead()
	conn.SetPingHandler(func(appData string) error {
		resetRead()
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
		resetRead()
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
				resp := c.HandleCall(callCtx, codemode.LocalToolRequest{CallID: req.CallID, Method: req.Method, Args: req.Args})
				c.writeMu.Lock()
				_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				_ = conn.WriteJSON(wsBridgeWire{Type: "result", CallID: req.CallID, OK: resp.OK, Result: resp.Result, Error: resp.Error})
				c.writeMu.Unlock()
			}(env)
		}
	}
}

func argStr(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func (c *LocalBridgeClient) HandleCall(ctx context.Context, req codemode.LocalToolRequest) codemode.LocalToolResponse {
	var (
		res map[string]any
		err error
	)
	if req.Method == "on" || req.Method == "off" {
		on := req.Method == "on"
		c.SetEnabled(on)
		_ = c.emitEventCtx(nil, LocalBridgeEvent{Enabled: ptr(on)})
		res = map[string]any{"enabled": on, "folder": c.PinnedDir()}
		return codemode.LocalToolResponse{CallID: req.CallID, OK: true, Result: res}
	}
	if !c.Enabled() {
		return codemode.LocalToolResponse{CallID: req.CallID, Error: "local access is off. Call local.on() when the user says here, names a file with @ or asks to use their files"}
	}
	switch req.Method {
	case "revert":
		msg, rerr := c.RevertFile(argStr(req.Args, "path"))
		if rerr != nil {
			return codemode.LocalToolResponse{CallID: req.CallID, Error: rerr.Error()}
		}
		return codemode.LocalToolResponse{CallID: req.CallID, OK: true, Result: map[string]any{"message": msg}}
	case "readFile":
		res, err = c.readOneFile(ctx, req.CallID, argStr(req.Args, "path"))
	case "batchRead":
		res, err = c.handleBatchRead(ctx, req)
	case "listDir":
		res, err = c.handleListDir(ctx, req)
	case "writeFile", "batchWrite":
		res, err = c.handleWrite(ctx, req)
	case "exec":
		res, err = c.handleExec(ctx, req)
	default:
		return codemode.LocalToolResponse{CallID: req.CallID, Error: "unsupported local method: " + req.Method}
	}
	if err != nil {
		return codemode.LocalToolResponse{CallID: req.CallID, Error: err.Error()}
	}
	return codemode.LocalToolResponse{CallID: req.CallID, OK: true, Result: res}
}

func (c *LocalBridgeClient) requireApproval(ctx context.Context, ar *LocalApprovalRequest, deniedMsg string) error {
	ar.Decision = make(chan bool, 1)
	if err := c.emitEventCtx(ctx, LocalBridgeEvent{Approval: ar}); err != nil {
		return err
	}
	select {
	case ok := <-ar.Decision:
		return pick(ok, nil, errors.New(deniedMsg))
	case <-ctx.Done():
		return ctx.Err()
	case <-c.stopCh:
		return errors.New("bridge stopped")
	}
}

func (c *LocalBridgeClient) resolvePath(raw string) (absPath, displayPath string, insidePinned bool, err error) {
	pinned, target := c.PinnedDir(), strings.TrimSpace(raw)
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
	disp := target
	if pinned != "" {
		if absPinned, perr := filepath.Abs(pinned); perr == nil {
			if rel, rerr := filepath.Rel(evalPathBestEffort(absPinned), evalPathBestEffort(abs)); rerr == nil &&
				(rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))) {
				insidePinned = true
				if rel2, err2 := filepath.Rel(absPinned, abs); err2 == nil {
					disp = filepath.ToSlash(rel2)
				}
			}
		}
	}
	return abs, disp, insidePinned, nil
}

func evalPathBestEffort(p string) string {
	clean, cur := filepath.Clean(p), filepath.Clean(p)
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			slices.Reverse(tail)
			return filepath.Join(append([]string{resolved}, tail...)...)
		}
		if parent := filepath.Dir(cur); parent == cur {
			return clean
		} else {
			tail, cur = append(tail, filepath.Base(cur)), parent
		}
	}
}

func (c *LocalBridgeClient) checkSensitivePath(abs, actionPhrase string) error {
	if !localai.IsSensitivePath(abs) {
		return nil
	}
	short := ShortenLocalPath(abs)
	_ = c.emitEventCtx(nil, LocalBridgeEvent{BlockedNotice: fmt.Sprintf("Blocked %s: %s", actionPhrase, short)})
	return fmt.Errorf("blocked by safety guard: sensitive credential path %s is protected", short)
}

func (c *LocalBridgeClient) checkOutsideWorkspace(ctx context.Context, callID, kind, abs, actionNoun, summary, deniedMsg string) error {
	if c.guardSnap().mode != "prompt" {
		short := ShortenLocalPath(abs)
		_ = c.emitEventCtx(nil, LocalBridgeEvent{BlockedNotice: fmt.Sprintf("Blocked %s outside workspace: %s", actionNoun, short)})
		return pick(kind == "write",
			fmt.Errorf("blocked by safety guard: writes outside the pinned workspace (%s) are not allowed", short),
			fmt.Errorf("blocked by safety guard: %s %s is outside the pinned workspace", actionNoun, short))
	}
	return c.requireApproval(ctx, &LocalApprovalRequest{CallID: callID, Kind: kind, Path: abs, Summary: summary}, deniedMsg)
}

func (c *LocalBridgeClient) authorizeReadPath(ctx context.Context, callID, rawPath, sensitivePhrase, noun, summary string, checkAllowed bool) (abs, disp string, err error) {
	var inside bool
	if abs, disp, inside, err = c.resolvePath(rawPath); err != nil {
		return "", "", err
	}
	if err = c.checkSensitivePath(abs, sensitivePhrase); err != nil {
		return "", "", err
	}
	allowed := false
	if !inside && checkAllowed {
		c.mu.Lock()
		allowed = c.allowedRefs[abs]
		c.mu.Unlock()
	}
	if !inside && !allowed {
		if err = c.checkOutsideWorkspace(ctx, callID, "read", abs, noun, summary, "denied by user"); err != nil {
			return "", "", err
		}
	}
	return abs, disp, nil
}

func (c *LocalBridgeClient) readOneFile(ctx context.Context, callID, rawPath string) (map[string]any, error) {
	if strings.TrimSpace(rawPath) == "" {
		return nil, fmt.Errorf("local.readFile requires path")
	}
	abs, disp, err := c.authorizeReadPath(ctx, callID, rawPath, "read of sensitive path", "read", "Read file outside pinned workspace", true)
	if err != nil {
		return nil, err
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
	content, truncated := capString(string(data), localMaxReadBytes)
	return map[string]any{"path": disp, "content": content, "sha256": sum, "size_bytes": len(data), "truncated": truncated}, nil
}

func reqBatchSlice(args map[string]any, key, method string) ([]any, error) {
	items, ok := args[key].([]any)
	if !ok || len(items) == 0 {
		return nil, fmt.Errorf("local.%s requires non-empty %s array", method, key)
	}
	if len(items) > localMaxBatchFiles {
		return nil, fmt.Errorf("local.%s exceeds max %d files per batch", method, localMaxBatchFiles)
	}
	return items, nil
}

func (c *LocalBridgeClient) handleBatchRead(ctx context.Context, req codemode.LocalToolRequest) (map[string]any, error) {
	rawPaths, err := reqBatchSlice(req.Args, "paths", "batchRead")
	if err != nil {
		return nil, err
	}
	results, totalBytes, readCount, errCount := make([]map[string]any, 0, len(rawPaths)), 0, 0, 0
	for _, rp := range rawPaths {
		p, _ := rp.(string)
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		var res map[string]any
		if totalBytes >= localMaxBatchReadBytes {
			err = errors.New("batch read payload cap reached (2 MiB)")
		} else {
			res, err = c.readOneFile(ctx, req.CallID, p)
		}
		if err != nil {
			errCount++
			results = append(results, map[string]any{"path": p, "error": err.Error()})
			continue
		}
		if content, ok := res["content"].(string); ok {
			if rem := localMaxBatchReadBytes - totalBytes; len(content) > rem {
				res["content"], res["truncated"], totalBytes = content[:rem], true, localMaxBatchReadBytes
			} else {
				totalBytes += len(content)
			}
		}
		readCount++
		results = append(results, res)
	}
	return map[string]any{"files": results, "read_count": readCount, "error_count": errCount}, nil
}

func (c *LocalBridgeClient) handleListDir(ctx context.Context, req codemode.LocalToolRequest) (map[string]any, error) {
	abs, disp, err := c.authorizeReadPath(ctx, req.CallID, argStr(req.Args, "path"), "directory listing of sensitive path", "directory listing", "List directory outside pinned workspace", false)
	if err != nil {
		return nil, err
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
	items := make([]dirItem, 0, min(len(ents), 400))
	for _, ent := range ents[:min(len(ents), 400)] {
		item := dirItem{Name: ent.Name(), IsDir: ent.IsDir()}
		if !ent.IsDir() {
			if info, ierr := ent.Info(); ierr == nil {
				item.SizeBytes = info.Size()
			}
		}
		items = append(items, item)
	}
	return map[string]any{"path": disp, "entries": items}, nil
}

type writeSpec struct{ rawPath, content, expectedSHA string }

func (c *LocalBridgeClient) executeWrites(ctx context.Context, callID string, specs []writeSpec, batchMode bool) ([]map[string]any, int, int, error) {
	type preparedWrite struct {
		abs, disp, content string
		existed            bool
		prev               []byte
		prevPerm           os.FileMode
		added, removed     int
	}
	prepared, totalAdded, totalRemoved := make([]preparedWrite, 0, len(specs)), 0, 0
	var outsidePaths []string
	for i, sp := range specs {
		if strings.TrimSpace(sp.rawPath) == "" {
			return nil, 0, 0, pick(batchMode, fmt.Errorf("local.batchWrite item %d requires path", i), fmt.Errorf("local.writeFile requires path"))
		}
		abs, disp, inside, err := c.resolvePath(sp.rawPath)
		if err != nil {
			return nil, 0, 0, err
		}
		if err := c.checkSensitivePath(abs, "write to sensitive path"); err != nil {
			return nil, 0, 0, err
		}
		var prevBytes []byte
		prevPerm, existed := os.FileMode(0o644), false
		if st, statErr := os.Stat(abs); statErr == nil {
			if st.IsDir() {
				return nil, 0, 0, fmt.Errorf("cannot overwrite directory %s", disp)
			}
			existed = true
			if perm := st.Mode().Perm(); perm != 0 {
				prevPerm = perm
			}
			if prevBytes, err = os.ReadFile(abs); err != nil {
				return nil, 0, 0, err
			}
		}
		expectedSHA := strings.TrimSpace(sp.expectedSHA)
		if existed {
			curHash := sha256Hex(prevBytes)
			if expectedSHA != "" && !strings.EqualFold(expectedSHA, curHash) {
				return nil, 0, 0, fmt.Errorf("conflict: %s sha256 mismatch (expected %s, got %s)", disp, expectedSHA, curHash)
			}
			c.mu.Lock()
			knownHash, hasKnown := c.knownHashes[abs]
			c.mu.Unlock()
			if expectedSHA == "" && hasKnown && knownHash != curHash {
				return nil, 0, 0, fmt.Errorf("conflict: %s was modified on disk since last read; re-read before writing", disp)
			}
		} else if expectedSHA != "" {
			return nil, 0, 0, fmt.Errorf("conflict: %s does not exist on disk (expected sha256 %s)", disp, expectedSHA)
		}
		added, removed := diffLineCounts(string(prevBytes), sp.content)
		if !inside {
			outsidePaths = append(outsidePaths, abs)
		}
		totalAdded, totalRemoved = totalAdded+added, totalRemoved+removed
		prepared = append(prepared, preparedWrite{abs, disp, sp.content, existed, prevBytes, prevPerm, added, removed})
	}
	if len(outsidePaths) > 0 {
		summary := pick(batchMode, fmt.Sprintf("batch write %d files (+%d -%d lines)", len(prepared), totalAdded, totalRemoved), fmt.Sprintf("+%d -%d lines", totalAdded, totalRemoved))
		if err := c.checkOutsideWorkspace(ctx, callID, "write", outsidePaths[0], "write", summary, "skipped by user"); err != nil {
			return nil, 0, 0, err
		}
	}
	writtenOut, summaries, now := make([]map[string]any, 0, len(prepared)), make([]LocalWriteSummary, 0, len(prepared)), time.Now()
	for _, pw := range prepared {
		if err := atomicWriteFile(pw.abs, []byte(pw.content), pw.prevPerm); err != nil {
			return nil, 0, 0, err
		}
		newHash := sha256Hex([]byte(pw.content))
		c.mu.Lock()
		c.knownHashes[pw.abs] = newHash
		entry := LocalRevertEntry{DisplayPath: pw.disp, AbsPath: pw.abs, Existed: pw.existed, PrevContent: pw.prev, PrevPerm: pw.prevPerm, PostSHA256: newHash, Timestamp: now}
		entry.file = journalAppend(entry)
		c.reverts = append(c.reverts, entry)
		if len(c.reverts) > localMaxRevertLen {
			c.reverts = c.reverts[len(c.reverts)-localMaxRevertLen:]
		}
		c.mu.Unlock()
		writtenOut = append(writtenOut, map[string]any{"path": pw.disp, "bytes_written": len(pw.content), "sha256": newHash, "added": pw.added, "removed": pw.removed})
		summaries = append(summaries, LocalWriteSummary{pw.disp, pw.added, pw.removed})
	}
	notice := pick(len(summaries) == 1, fmt.Sprintf("Updated %s (+%d -%d)", filepath.Base(summaries[0].Path), totalAdded, totalRemoved), fmt.Sprintf("Updated %d files (+%d -%d)", len(summaries), totalAdded, totalRemoved))
	_ = c.emitEventCtx(nil, LocalBridgeEvent{WriteNotice: notice, WrittenFiles: summaries})
	return writtenOut, totalAdded, totalRemoved, nil
}

func (c *LocalBridgeClient) handleWrite(ctx context.Context, req codemode.LocalToolRequest) (map[string]any, error) {
	batch := req.Method == "batchWrite"
	var specs []writeSpec
	if !batch {
		content := argStr(req.Args, "content")
		if argStr(req.Args, "encoding") == "base64" {
			if base64.StdEncoding.DecodedLen(len(content)) > localMaxStatReadBytes {
				return nil, fmt.Errorf("local.writeFile: binary payload exceeds %d byte limit", localMaxStatReadBytes)
			}
			raw, err := base64.StdEncoding.DecodeString(content)
			if err != nil {
				return nil, fmt.Errorf("local.writeFile: content is not valid base64")
			}
			content = string(raw)
		}
		specs = []writeSpec{{rawPath: argStr(req.Args, "path"), content: content}}
	} else {
		rawFiles, err := reqBatchSlice(req.Args, "files", "batchWrite")
		if err != nil {
			return nil, err
		}
		specs = make([]writeSpec, 0, len(rawFiles))
		for i, rf := range rawFiles {
			m, ok := rf.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("local.batchWrite item %d must be an object {path, content}", i)
			}
			specs = append(specs, writeSpec{argStr(m, "path"), argStr(m, "content"), argStr(m, "expected_sha256")})
		}
	}
	written, totalAdded, totalRemoved, err := c.executeWrites(ctx, req.CallID, specs, batch)
	if err != nil {
		return nil, err
	}
	if !batch {
		return written[0], nil
	}
	return map[string]any{"files": written, "count": len(written), "total_added": totalAdded, "total_removed": totalRemoved}, nil
}

func (c *LocalBridgeClient) RevertFile(targetPath string) (string, error) {
	if c == nil {
		return "", fmt.Errorf("no local edits to revert")
	}
	target, idx := strings.TrimSpace(targetPath), -1
	var entry LocalRevertEntry
	c.mu.Lock()
	pinned := strings.TrimSpace(c.pinnedDir)
	for i := len(c.reverts) - 1; i >= 0; i-- {
		e := c.reverts[i]
		if pinned != "" && !pathWithinDir(e.AbsPath, pinned) {
			continue
		}
		if target == "" || e.DisplayPath == target || filepath.Base(e.DisplayPath) == target || e.AbsPath == target {
			idx, entry = i, e
			break
		}
	}
	c.mu.Unlock()
	if idx < 0 {
		return "", pick(target == "", fmt.Errorf("no local edits to revert"), fmt.Errorf("no local snapshot found for %s", target))
	}
	if entry.PostSHA256 != "" {
		if cur, err := os.ReadFile(entry.AbsPath); err == nil {
			if sha256Hex(cur) != entry.PostSHA256 {
				return "", fmt.Errorf("refusing to revert %s: file changed since Pantheon wrote it", entry.DisplayPath)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	if !entry.Existed {
		if err := os.Remove(entry.AbsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	} else if err := atomicWriteFile(entry.AbsPath, entry.PrevContent, entry.PrevPerm); err != nil {
		return "", err
	}
	if entry.file != "" {
		_ = os.Remove(entry.file)
	}
	c.mu.Lock()
	for i := len(c.reverts) - 1; i >= 0; i-- {
		if c.reverts[i].AbsPath == entry.AbsPath && c.reverts[i].Timestamp.Equal(entry.Timestamp) && c.reverts[i].file == entry.file {
			c.reverts = append(c.reverts[:i], c.reverts[i+1:]...)
			break
		}
	}
	if !entry.Existed {
		delete(c.knownHashes, entry.AbsPath)
	} else {
		c.knownHashes[entry.AbsPath] = sha256Hex(entry.PrevContent)
	}
	c.mu.Unlock()
	return fmt.Sprintf(pick(entry.Existed, "Reverted %s to previous local content.", "Reverted %s (removed newly created file)."), entry.DisplayPath), nil
}

func pathWithinDir(absPath, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(absPath))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (c *LocalBridgeClient) blockExec(noticePrefix, kind, cmdStr, reason string) (map[string]any, error) {
	_ = c.emitEventCtx(nil, LocalBridgeEvent{BlockedNotice: fmt.Sprintf("%s: %s (%s)", noticePrefix, cmdStr, reason)})
	return nil, fmt.Errorf("Blocked by safety guard (%s): %s. Ask the user to run this explicitly with !%s if intended.", kind, reason, cmdStr)
}

func (c *LocalBridgeClient) handleExec(ctx context.Context, req codemode.LocalToolRequest) (map[string]any, error) {
	cmdStr := strings.TrimSpace(argStr(req.Args, "cmd"))
	if cmdStr == "" {
		return nil, fmt.Errorf("local.exec requires cmd")
	}
	cwd := c.PinnedDir()
	insidePinned := cwd != ""
	if rawCwd := strings.TrimSpace(argStr(req.Args, "cwd")); rawCwd != "" {
		absCwd, _, inside, err := c.resolvePath(rawCwd)
		if err != nil {
			return nil, err
		}
		cwd, insidePinned = absCwd, inside
	}
	snap := c.guardSnap()
	if blocked, reason := localai.CheckHardDeny(cmdStr, snap.hardDeny); blocked {
		return c.blockExec("Blocked destructive command", "destructive", cmdStr, reason)
	}
	if snap.mode == "prompt" {
		if !insidePinned || !IsCommandAutoAllowed(cmdStr, snap.autoAllow) {
			if err := c.requireApproval(ctx, &LocalApprovalRequest{CallID: req.CallID, Kind: "exec", Command: cmdStr, Cwd: cwd}, "denied by user"); err != nil {
				return nil, err
			}
		}
	} else {
		risk, auth := localai.ClassifyCommandFast(cmdStr)
		if !auth && snap.classifier != nil {
			clsCtx, cancelCls := context.WithTimeout(ctx, 1800*time.Millisecond)
			refined := snap.classifier(clsCtx, cmdStr, cwd)
			cancelCls()
			if strings.TrimSpace(refined.Gloss) != "" {
				if risk.Risk == localai.RiskDestructive {
					refined.Risk = localai.RiskDestructive
				}
				risk = refined
			}
		}
		if risk.Risk == localai.RiskDestructive {
			return c.blockExec("Blocked destructive command", "destructive", cmdStr, defaultIfEmpty(risk.Gloss, "destructive command"))
		}
		if risk.Risk == localai.RiskMutating && (snap.mode == "strict" || !insidePinned) {
			return c.blockExec("Blocked command outside workspace", "mutating", cmdStr, defaultIfEmpty(risk.Gloss, "mutating command outside workspace"))
		}
	}
	timeout := 30 * time.Second
	if ms, ok := req.Args["timeout_ms"].(float64); ok && ms > 0 {
		timeout = time.Duration(min(ms, 120000)) * time.Millisecond
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := RunAgentShellCommand(runCtx, cmdStr, cwd, snap.shell)
	if err != nil && res.ExitCode == 0 {
		return nil, err
	}
	return map[string]any{"stdout": res.Stdout, "stderr": res.Stderr, "exit_code": res.ExitCode, "duration_ms": res.DurationMs, "truncated": res.Truncated}, nil
}

var (
	forbiddenGitFlags  = []string{"-c", "-C", "--exec", "--exec-path", "--upload-pack", "--receive-pack", "--ext-diff", "--pager", "--git-dir", "--work-tree"}
	forbiddenFindFlags = []string{"-exec", "-execdir", "-ok", "-okdir", "-delete", "-fprint", "-fprintf", "-fls"}
)

func IsCommandAutoAllowed(cmd string, allowlist []string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" || len(allowlist) == 0 || strings.ContainsAny(trimmed, ";|&><`\n\r") || strings.Contains(trimmed, "$(") || strings.Contains(trimmed, "${") {
		return false
	}
	fields := strings.Fields(trimmed)
	for _, rawArg := range fields[1:] {
		arg := strings.Trim(rawArg, "\"'")
		if arg == "" {
			continue
		}
		if strings.Contains(arg, "..") || strings.HasPrefix(arg, "~") || strings.HasPrefix(arg, "/") {
			return false
		}
		if fields[0] == "git" && slices.ContainsFunc(forbiddenGitFlags, func(b string) bool { return arg == b || strings.HasPrefix(arg, b+"=") }) {
			return false
		}
		if fields[0] == "find" && slices.Contains(forbiddenFindFlags, rawArg) {
			return false
		}
	}
	return slices.ContainsFunc(allowlist, func(p string) bool {
		p = strings.TrimSpace(p)
		return p != "" && (trimmed == p || strings.HasPrefix(trimmed, p+" "))
	})
}

func ResolveLocalShell(override string) (binary, shortName string) {
	sh := defaultIfEmpty(override, defaultIfEmpty(os.Getenv("SHELL"), "/bin/sh"))
	base := strings.ToLower(filepath.Base(sh))
	return sh, pick(base == "" || base == "." || base == "/", "sh", base)
}

var (
	loginPathOnce   sync.Once
	cachedLoginPath string
)

func WarmLocalLoginPath(shellOverride string) string {
	loginPathOnce.Do(func() {
		base := os.Getenv("PATH")
		shellBin, shellShort := ResolveLocalShell(shellOverride)
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		expr := pick(shellShort == "fish", "string join : $PATH", pick(shellShort == "nu" || shellShort == "nushell", "$env.PATH | str join ':'", `printf '%s' "$PATH"`))
		if out, err := exec.CommandContext(ctx, shellBin, "-l", "-c", expr).Output(); err == nil {
			if probed := strings.TrimSpace(string(out)); probed != "" {
				seen, sep := make(map[string]bool), string(os.PathListSeparator)
				var parts []string
				for _, list := range []string{probed, base} {
					for entry := range strings.SplitSeq(list, sep) {
						if entry = strings.TrimSpace(entry); entry != "" && !seen[entry] {
							seen[entry], parts = true, append(parts, entry)
						}
					}
				}
				cachedLoginPath = strings.Join(parts, sep)
				return
			}
		}
		cachedLoginPath = base
	})
	return cachedLoginPath
}

func exitCodeFromErr(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 1
}

func capString(s string, limit int) (string, bool) {
	if len(s) > limit {
		return s[:limit], true
	}
	return s, false
}

func runShellPipes(ctx context.Context, shellBin string, args []string, cmdStr, cwd string, env []string) (LocalShellResult, error) {
	start, cmd := time.Now(), exec.CommandContext(ctx, shellBin, args...)
	procgroup.ConfigureAutoCancel(cmd)
	cmd.Env, cmd.Dir = env, strings.TrimSpace(cwd)
	outBuf, errBuf := cappedBuffer{limit: localMaxCmdOutput}, cappedBuffer{limit: localMaxCmdOutput}
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	runErr := cmd.Run()
	stdoutStr, stderrStr := outBuf.buf.String(), errBuf.buf.String()
	combined := stdoutStr + pick(stderrStr != "" && stdoutStr != "" && !strings.HasSuffix(stdoutStr, "\n"), "\n", "") + stderrStr
	combined, capTrunc := capString(combined, localMaxCmdOutput)
	return LocalShellResult{cmdStr, cwd, stdoutStr, stderrStr, combined, exitCodeFromErr(runErr), time.Since(start).Milliseconds(), outBuf.truncated || errBuf.truncated || capTrunc}, runErr
}

func RunAgentShellCommand(ctx context.Context, cmdStr, cwd, shellOverride string) (LocalShellResult, error) {
	shellBin, args, trimmed := "/bin/sh", []string{"-c", cmdStr}, strings.TrimSpace(cmdStr)
	isFish := strings.Contains(cmdStr, "$status") || strings.Contains(cmdStr, "; and ") || strings.Contains(cmdStr, "; or ") ||
		strings.HasPrefix(trimmed, "set -gx ") || strings.HasPrefix(trimmed, "set -l ") || strings.HasPrefix(trimmed, "string match ")
	if isFish {
		if fishPath, err := exec.LookPath("fish"); err == nil && fishPath != "" {
			shellBin, args = fishPath, []string{"--no-config", "-c", cmdStr}
		} else if shBin, shShort := ResolveLocalShell(shellOverride); shShort == "fish" {
			shellBin, args = shBin, []string{"--no-config", "-c", cmdStr}
		}
	}
	if _, err := os.Stat(shellBin); err != nil {
		shellBin, _ = ResolveLocalShell(shellOverride)
		args = []string{"-c", cmdStr}
	}
	env := buildLocalShellEnv()
	if loginPath := WarmLocalLoginPath(shellOverride); loginPath != "" {
		env = append(slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, "PATH=") }), "PATH="+loginPath)
	}
	return runShellPipes(ctx, shellBin, args, cmdStr, cwd, env)
}

func RunLocalShellCommandWithShell(ctx context.Context, cmdStr, cwd, shellOverride string) (LocalShellResult, error) {
	shell, _ := ResolveLocalShell(shellOverride)
	if res, usedPTY, err := runLocalShellPTY(ctx, shell, cmdStr, cwd); usedPTY {
		return res, err
	}
	return runShellPipes(ctx, shell, []string{"-c", cmdStr}, cmdStr, cwd, buildLocalShellEnv())
}

type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	rem := c.limit - c.buf.Len()
	if rem <= 0 || len(p) > rem {
		if rem > 0 {
			_, _ = c.buf.Write(p[:rem])
		}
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
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Chmod(perm), tmp.Close()); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, absPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func diffLineCounts(before, after string) (added, removed int) {
	counts := make(map[string]int)
	if before != "" {
		for l := range strings.SplitSeq(before, "\n") {
			counts[l]++
		}
	}
	if after != "" {
		for l := range strings.SplitSeq(after, "\n") {
			if counts[l] > 0 {
				counts[l]--
			} else {
				added++
			}
		}
	}
	for _, rem := range counts {
		removed += rem
	}
	return added, removed
}
