package sandboxsec

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

const (
	// EnvTetragonLog points to a local Tetragon JSON export log file to tail.
	EnvTetragonLog = "PANTHEON_TETRAGON_LOG"
	// EnvTetragonEndpoint points to an HTTP NDJSON stream or polling endpoint emitting Tetragon JSON events.
	EnvTetragonEndpoint = "PANTHEON_TETRAGON_ENDPOINT"

	labelChangeID = "pantheon.dev/change-id"
	labelRunID    = "pantheon.dev/run-id"

	defaultPollInterval = 250 * time.Millisecond
	maxNDJSONLineBytes  = 4 * 1024 * 1024
)

// XRayRecorder persists worker and kernel security telemetry events into the Brain store.
type XRayRecorder struct {
	store *brain.Store
}

// NewXRayRecorder returns an XRayRecorder backed by store.
func NewXRayRecorder(store *brain.Store) *XRayRecorder {
	return &XRayRecorder{store: store}
}

// RecordSandbox records the sandbox's reported Landlock state without inventing an exec event.
func (r *XRayRecorder) RecordSandbox(ctx context.Context, changeID, runID string, landlock bool) error {
	state := "off"
	if landlock {
		state = "on"
	}
	return r.record(ctx, &brain.ForgeXRayEvent{ChangeID: changeID, RunID: runID, Source: "worker", Kind: "sandbox", Target: "landlock", Detail: state})
}

// RecordExec records a process execution event for a Forge Change.
func (r *XRayRecorder) RecordExec(ctx context.Context, changeID, runID, binary, target, detail string) error {
	return r.RecordExecAt(ctx, changeID, runID, binary, target, detail, time.Now().UTC())
}

// RecordExecAt keeps the observed execution time when the result arrives later.
func (r *XRayRecorder) RecordExecAt(ctx context.Context, changeID, runID, binary, target, detail string, startedAt time.Time) error {
	return r.record(ctx, &brain.ForgeXRayEvent{
		ChangeID:  strings.TrimSpace(changeID),
		RunID:     strings.TrimSpace(runID),
		Source:    "worker",
		Kind:      "exec",
		Binary:    strings.TrimSpace(binary),
		Target:    strings.TrimSpace(target),
		Detail:    strings.TrimSpace(detail),
		CreatedAt: startedAt.UTC(),
	})
}

// RecordFile records a filesystem access event for a Forge Change.
func (r *XRayRecorder) RecordFile(ctx context.Context, changeID, runID, target, detail string) error {
	return r.record(ctx, &brain.ForgeXRayEvent{
		ChangeID: strings.TrimSpace(changeID),
		RunID:    strings.TrimSpace(runID),
		Source:   "worker",
		Kind:     "file",
		Target:   strings.TrimSpace(target),
		Detail:   strings.TrimSpace(detail),
	})
}

// RecordNet records a network access event for a Forge Change.
func (r *XRayRecorder) RecordNet(ctx context.Context, changeID, runID, target, detail string) error {
	return r.record(ctx, &brain.ForgeXRayEvent{
		ChangeID: strings.TrimSpace(changeID),
		RunID:    strings.TrimSpace(runID),
		Source:   "worker",
		Kind:     "net",
		Target:   strings.TrimSpace(target),
		Detail:   strings.TrimSpace(detail),
	})
}

// RecordBlocked records a kernel or policy enforcement block event for a Forge Change.
func (r *XRayRecorder) RecordBlocked(ctx context.Context, changeID, runID, source, binary, target, detail string) error {
	src := strings.TrimSpace(source)
	if src == "" {
		src = "kernel"
	}
	return r.record(ctx, &brain.ForgeXRayEvent{
		ChangeID: strings.TrimSpace(changeID),
		RunID:    strings.TrimSpace(runID),
		Source:   src,
		Kind:     "blocked",
		Binary:   strings.TrimSpace(binary),
		Target:   strings.TrimSpace(target),
		Detail:   strings.TrimSpace(detail),
	})
}

func (r *XRayRecorder) record(ctx context.Context, ev *brain.ForgeXRayEvent) error {
	if r == nil || r.store == nil {
		return nil
	}
	return r.store.InsertXRayEvent(ctx, ev)
}

// Tetragon JSON export wire types (official Cilium Tetragon export schema).
type tetragonEnvelope struct {
	ProcessExec    *tetragonProcessExec    `json:"process_exec,omitempty"`
	ProcessKprobe  *tetragonProcessKprobe  `json:"process_kprobe,omitempty"`
	ProcessLSM     *tetragonProcessLSM     `json:"process_lsm,omitempty"`
	ProcessConnect *tetragonProcessConnect `json:"process_connect,omitempty"`
	NodeName       string                  `json:"node_name,omitempty"`
	Time           string                  `json:"time,omitempty"`
}

type tetragonProcess struct {
	Binary    string       `json:"binary,omitempty"`
	Arguments string       `json:"arguments,omitempty"`
	Cwd       string       `json:"cwd,omitempty"`
	Pod       *tetragonPod `json:"pod,omitempty"`
}

type tetragonPod struct {
	Namespace string            `json:"namespace,omitempty"`
	Name      string            `json:"name,omitempty"`
	PodLabels map[string]string `json:"pod_labels,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
}

type tetragonProcessExec struct {
	Process *tetragonProcess `json:"process,omitempty"`
	Action  string           `json:"action,omitempty"`
}

type tetragonProcessKprobe struct {
	Process      *tetragonProcess `json:"process,omitempty"`
	FunctionName string           `json:"function_name,omitempty"`
	Args         []tetragonArg    `json:"args,omitempty"`
	Action       string           `json:"action,omitempty"`
	PolicyName   string           `json:"policy_name,omitempty"`
}

type tetragonProcessLSM struct {
	Process      *tetragonProcess `json:"process,omitempty"`
	FunctionName string           `json:"function_name,omitempty"`
	Args         []tetragonArg    `json:"args,omitempty"`
	Action       string           `json:"action,omitempty"`
	PolicyName   string           `json:"policy_name,omitempty"`
}

type tetragonProcessConnect struct {
	Process         *tetragonProcess `json:"process,omitempty"`
	DestinationIP   string           `json:"destination_ip,omitempty"`
	DestinationPort int              `json:"destination_port,omitempty"`
	Protocol        string           `json:"protocol,omitempty"`
	SockArg         *tetragonSockArg `json:"sock_arg,omitempty"`
	SockaddrArg     *tetragonAddrArg `json:"sockaddr_arg,omitempty"`
	Action          string           `json:"action,omitempty"`
}

type tetragonArg struct {
	FileArg     *tetragonFileArg `json:"file_arg,omitempty"`
	PathArg     *tetragonFileArg `json:"path_arg,omitempty"`
	SockArg     *tetragonSockArg `json:"sock_arg,omitempty"`
	SkbArg      *tetragonSkbArg  `json:"skb_arg,omitempty"`
	SockaddrArg *tetragonAddrArg `json:"sockaddr_arg,omitempty"`
	StringArg   string           `json:"string_arg,omitempty"`
}

type tetragonFileArg struct {
	Path  string `json:"path,omitempty"`
	Flags string `json:"flags,omitempty"`
}

type tetragonSockArg struct {
	Family   string `json:"family,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	Saddr    string `json:"saddr,omitempty"`
	Daddr    string `json:"daddr,omitempty"`
	Sport    int    `json:"sport,omitempty"`
	Dport    int    `json:"dport,omitempty"`
}

type tetragonSkbArg struct {
	Saddr string `json:"saddr,omitempty"`
	Daddr string `json:"daddr,omitempty"`
	Sport int    `json:"sport,omitempty"`
	Dport int    `json:"dport,omitempty"`
	Proto int    `json:"proto,omitempty"`
}

type tetragonAddrArg struct {
	Family string `json:"family,omitempty"`
	Addr   string `json:"addr,omitempty"`
	Port   int    `json:"port,omitempty"`
}

// ParseTetragonEvent parses one Cilium Tetragon JSON export record into a ForgeXRayEvent.
// Records lacking a recognized event payload or a pantheon.dev/change-id pod label return (nil, false).
func ParseTetragonEvent(raw []byte) (*brain.ForgeXRayEvent, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}

	var env tetragonEnvelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, false
	}

	createdAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(env.Time))
	if err != nil {
		return nil, false
	}
	createdAt = createdAt.UTC()

	switch {
	case env.ProcessExec != nil:
		proc := env.ProcessExec.Process
		changeID, runID := extractPantheonLabels(proc)
		if changeID == "" {
			return nil, false
		}
		kind := "exec"
		if isBlockedAction(env.ProcessExec.Action) {
			kind = "blocked"
		}
		target := strings.TrimSpace(proc.Arguments)
		if target == "" {
			target = strings.TrimSpace(proc.Cwd)
		}
		if target == "" {
			target = strings.TrimSpace(proc.Binary)
		}
		detail := joinNonEmpty(" ",
			formatKV("cwd", proc.Cwd),
			formatKV("args", proc.Arguments),
			formatAction(env.ProcessExec.Action),
		)
		return &brain.ForgeXRayEvent{
			ChangeID:  changeID,
			RunID:     runID,
			Source:    "tetragon",
			Kind:      kind,
			Binary:    strings.TrimSpace(proc.Binary),
			Target:    target,
			Detail:    detail,
			CreatedAt: createdAt,
		}, true

	case env.ProcessKprobe != nil:
		kp := env.ProcessKprobe
		proc := kp.Process
		changeID, runID := extractPantheonLabels(proc)
		if changeID == "" {
			return nil, false
		}
		target, targetKind := extractArgsTarget(kp.Args)
		kind := classifyProbeKind(kp.FunctionName, targetKind, kp.Action)
		if target == "" {
			target = strings.TrimSpace(proc.Arguments)
		}
		detail := joinNonEmpty(" ",
			formatKV("fn", kp.FunctionName),
			formatKV("policy", kp.PolicyName),
			formatAction(kp.Action),
			formatKV("args", proc.Arguments),
		)
		return &brain.ForgeXRayEvent{
			ChangeID:  changeID,
			RunID:     runID,
			Source:    "tetragon",
			Kind:      kind,
			Binary:    strings.TrimSpace(proc.Binary),
			Target:    target,
			Detail:    detail,
			CreatedAt: createdAt,
		}, true

	case env.ProcessLSM != nil:
		lsm := env.ProcessLSM
		proc := lsm.Process
		changeID, runID := extractPantheonLabels(proc)
		if changeID == "" {
			return nil, false
		}
		target, targetKind := extractArgsTarget(lsm.Args)
		kind := classifyProbeKind(lsm.FunctionName, targetKind, lsm.Action)
		if target == "" {
			target = strings.TrimSpace(proc.Arguments)
		}
		detail := joinNonEmpty(" ",
			formatKV("lsm", lsm.FunctionName),
			formatKV("policy", lsm.PolicyName),
			formatAction(lsm.Action),
			formatKV("args", proc.Arguments),
		)
		return &brain.ForgeXRayEvent{
			ChangeID:  changeID,
			RunID:     runID,
			Source:    "tetragon",
			Kind:      kind,
			Binary:    strings.TrimSpace(proc.Binary),
			Target:    target,
			Detail:    detail,
			CreatedAt: createdAt,
		}, true

	case env.ProcessConnect != nil:
		conn := env.ProcessConnect
		proc := conn.Process
		changeID, runID := extractPantheonLabels(proc)
		if changeID == "" {
			return nil, false
		}
		kind := "net"
		if isBlockedAction(conn.Action) {
			kind = "blocked"
		}
		target := formatHostPort(conn.DestinationIP, conn.DestinationPort)
		if target == "" && conn.SockArg != nil {
			target = formatHostPort(conn.SockArg.Daddr, conn.SockArg.Dport)
		}
		if target == "" && conn.SockaddrArg != nil {
			target = formatHostPort(conn.SockaddrArg.Addr, conn.SockaddrArg.Port)
		}
		detail := joinNonEmpty(" ",
			formatKV("proto", conn.Protocol),
			formatAction(conn.Action),
			formatKV("args", proc.Arguments),
		)
		return &brain.ForgeXRayEvent{
			ChangeID:  changeID,
			RunID:     runID,
			Source:    "tetragon",
			Kind:      kind,
			Binary:    strings.TrimSpace(proc.Binary),
			Target:    target,
			Detail:    detail,
			CreatedAt: createdAt,
		}, true
	}

	return nil, false
}

func extractPantheonLabels(proc *tetragonProcess) (changeID, runID string) {
	if proc == nil || proc.Pod == nil {
		return "", ""
	}
	if proc.Pod.PodLabels != nil {
		changeID = strings.TrimSpace(proc.Pod.PodLabels[labelChangeID])
		runID = strings.TrimSpace(proc.Pod.PodLabels[labelRunID])
	}
	if changeID == "" && proc.Pod.Labels != nil {
		changeID = strings.TrimSpace(proc.Pod.Labels[labelChangeID])
	}
	if runID == "" && proc.Pod.Labels != nil {
		runID = strings.TrimSpace(proc.Pod.Labels[labelRunID])
	}
	return changeID, runID
}

func isBlockedAction(action string) bool {
	a := strings.ToLower(strings.TrimSpace(action))
	if a == "" {
		return false
	}
	return strings.Contains(a, "sigkill") ||
		strings.Contains(a, "override") ||
		strings.Contains(a, "deny") ||
		strings.Contains(a, "block")
}

func extractArgsTarget(args []tetragonArg) (target, kind string) {
	var fallbackStr string
	for _, a := range args {
		if a.FileArg != nil && strings.TrimSpace(a.FileArg.Path) != "" {
			return strings.TrimSpace(a.FileArg.Path), "file"
		}
		if a.PathArg != nil && strings.TrimSpace(a.PathArg.Path) != "" {
			return strings.TrimSpace(a.PathArg.Path), "file"
		}
		if a.SockArg != nil {
			if t := formatHostPort(a.SockArg.Daddr, a.SockArg.Dport); t != "" {
				return t, "net"
			}
			if t := formatHostPort(a.SockArg.Saddr, a.SockArg.Sport); t != "" {
				return t, "net"
			}
		}
		if a.SkbArg != nil {
			if t := formatHostPort(a.SkbArg.Daddr, a.SkbArg.Dport); t != "" {
				return t, "net"
			}
		}
		if a.SockaddrArg != nil {
			if t := formatHostPort(a.SockaddrArg.Addr, a.SockaddrArg.Port); t != "" {
				return t, "net"
			}
		}
		if fallbackStr == "" && strings.TrimSpace(a.StringArg) != "" {
			fallbackStr = strings.TrimSpace(a.StringArg)
		}
	}
	if fallbackStr != "" {
		if strings.HasPrefix(fallbackStr, "/") {
			return fallbackStr, "file"
		}
		return fallbackStr, ""
	}
	return "", ""
}

func classifyProbeKind(fnName, targetKind, action string) string {
	if isBlockedAction(action) {
		return "blocked"
	}
	if targetKind != "" {
		return targetKind
	}
	fn := strings.ToLower(strings.TrimSpace(fnName))
	switch {
	case strings.Contains(fn, "tcp"),
		strings.Contains(fn, "udp"),
		strings.Contains(fn, "sock"),
		strings.Contains(fn, "connect"),
		strings.Contains(fn, "inet"),
		strings.Contains(fn, "net"):
		return "net"
	case strings.Contains(fn, "file"),
		strings.Contains(fn, "open"),
		strings.Contains(fn, "path"),
		strings.Contains(fn, "vfs"),
		strings.Contains(fn, "inode"),
		strings.Contains(fn, "fd_install"),
		strings.Contains(fn, "truncate"),
		strings.Contains(fn, "unlink"),
		strings.Contains(fn, "rename"):
		return "file"
	default:
		return "exec"
	}
}

func formatHostPort(host string, port int) string {
	h := strings.TrimSpace(host)
	if h == "" {
		return ""
	}
	if port > 0 {
		return net.JoinHostPort(h, strconv.Itoa(port))
	}
	return h
}

func formatKV(k, v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	return k + "=" + v
}

func formatAction(action string) string {
	a := strings.TrimSpace(action)
	if a == "" || strings.EqualFold(a, "KPROBE_ACTION_POST") || strings.EqualFold(a, "POST") {
		return ""
	}
	return "action=" + a
}

func joinNonEmpty(sep string, parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, sep)
}

// TetragonIngestorConfig configures the background Tetragon event ingestor.
type TetragonIngestorConfig struct {
	LogPath      string
	Endpoint     string
	PollInterval time.Duration
	HTTPClient   *http.Client
	OnError      func(error)
}

// TetragonIngestor tails a Tetragon JSON export log file and/or streams an HTTP NDJSON
// endpoint in background goroutines, inserting matching Pantheon events into brain.Store.
type TetragonIngestor struct {
	store *brain.Store
	cfg   TetragonIngestorConfig

	mu      sync.Mutex
	cancel  context.CancelFunc
	running bool
	wg      sync.WaitGroup
}

// NewTetragonIngestor creates a TetragonIngestor with explicit configuration.
func NewTetragonIngestor(store *brain.Store, cfg TetragonIngestorConfig) *TetragonIngestor {
	cfg.LogPath = strings.TrimSpace(cfg.LogPath)
	cfg.Endpoint = strings.TrimSpace(cfg.Endpoint)
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = defaultPollInterval
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{}
	}
	return &TetragonIngestor{
		store: store,
		cfg:   cfg,
	}
}

// NewTetragonIngestorFromEnv creates a TetragonIngestor configured via PANTHEON_TETRAGON_LOG
// and PANTHEON_TETRAGON_ENDPOINT environment variables.
func NewTetragonIngestorFromEnv(store *brain.Store) *TetragonIngestor {
	return NewTetragonIngestor(store, TetragonIngestorConfig{
		LogPath:  os.Getenv(EnvTetragonLog),
		Endpoint: os.Getenv(EnvTetragonEndpoint),
	})
}

// Start launches the ingestor background goroutine(s) bound to ctx.
// Calling Start when neither LogPath nor Endpoint is set is a safe no-op.
func (t *TetragonIngestor) Start(ctx context.Context) error {
	if t == nil || t.store == nil {
		return fmt.Errorf("tetragon ingestor requires a non-nil store")
	}
	if t.cfg.LogPath == "" && t.cfg.Endpoint == "" {
		return nil
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running {
		return nil
	}

	runCtx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	t.running = true

	if t.cfg.LogPath != "" {
		t.wg.Add(1)
		go func() {
			defer t.wg.Done()
			t.tailFileLoop(runCtx, t.cfg.LogPath)
		}()
	}
	if t.cfg.Endpoint != "" {
		t.wg.Add(1)
		go func() {
			defer t.wg.Done()
			t.streamHTTPLoop(runCtx, t.cfg.Endpoint)
		}()
	}
	return nil
}

// Run starts ingestion and blocks until ctx is canceled and all background workers exit.
func (t *TetragonIngestor) Run(ctx context.Context) error {
	if err := t.Start(ctx); err != nil {
		return err
	}
	<-ctx.Done()
	t.Stop()
	return nil
}

// Stop cancels all background ingestion goroutines and waits for them to exit cleanly.
func (t *TetragonIngestor) Stop() {
	if t == nil {
		return
	}
	t.mu.Lock()
	cancel := t.cancel
	t.cancel = nil
	t.running = false
	t.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	t.wg.Wait()
}

// IngestLine parses a single NDJSON Tetragon record and persists it if it matches a Forge Change.
func (t *TetragonIngestor) IngestLine(ctx context.Context, line []byte) (bool, error) {
	ev, ok := ParseTetragonEvent(line)
	if !ok {
		return false, nil
	}
	if err := t.store.InsertXRayEvent(ctx, ev); err != nil {
		return false, err
	}
	return true, nil
}

func (t *TetragonIngestor) reportErr(err error) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	if t.cfg.OnError != nil {
		t.cfg.OnError(err)
	}
}

func (t *TetragonIngestor) tailFileLoop(ctx context.Context, path string) {
	var (
		file   *os.File
		offset int64
		buf    []byte
	)
	closeFile := func() {
		if file != nil {
			_ = file.Close()
			file = nil
		}
	}
	defer closeFile()

	ticker := time.NewTicker(t.cfg.PollInterval)
	defer ticker.Stop()

	readPending := func() {
		if file == nil {
			f, err := os.Open(path)
			if err != nil {
				if !os.IsNotExist(err) {
					t.reportErr(fmt.Errorf("open tetragon log %q: %w", path, err))
				}
				return
			}
			file = f
			offset = 0
			buf = buf[:0]
		}

		// Detect log rotation or truncation.
		openInfo, err := file.Stat()
		if err != nil {
			closeFile()
			return
		}
		if pathInfo, err := os.Stat(path); err == nil && !os.SameFile(openInfo, pathInfo) {
			closeFile()
			return
		}
		if openInfo.Size() < offset {
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				closeFile()
				return
			}
			offset = 0
			buf = buf[:0]
		}

		chunk := make([]byte, 32*1024)
		for {
			if ctx.Err() != nil {
				return
			}
			n, err := file.Read(chunk)
			if n > 0 {
				offset += int64(n)
				buf = append(buf, chunk[:n]...)
				for {
					idx := bytes.IndexByte(buf, '\n')
					if idx < 0 {
						break
					}
					line := buf[:idx]
					if _, ierr := t.IngestLine(ctx, line); ierr != nil {
						t.reportErr(fmt.Errorf("ingest tetragon log line: %w", ierr))
					}
					buf = buf[idx+1:]
				}
				if len(buf) > maxNDJSONLineBytes {
					buf = buf[:0]
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					t.reportErr(fmt.Errorf("read tetragon log %q: %w", path, err))
					closeFile()
				}
				return
			}
		}
	}

	// Perform an immediate initial read before waiting on the ticker.
	readPending()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			readPending()
		}
	}
}

func (t *TetragonIngestor) streamHTTPLoop(ctx context.Context, endpoint string) {
	for {
		if ctx.Err() != nil {
			return
		}
		if err := t.streamHTTPOnce(ctx, endpoint); err != nil {
			t.reportErr(err)
		}
		timer := time.NewTimer(t.cfg.PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (t *TetragonIngestor) streamHTTPOnce(ctx context.Context, endpoint string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("create tetragon request: %w", err)
	}
	req.Header.Set("Accept", "application/x-ndjson, application/json")

	resp, err := t.cfg.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("fetch tetragon endpoint %q: %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("tetragon endpoint %q returned status %d", endpoint, resp.StatusCode)
	}

	reader := bufio.NewReaderSize(resp.Body, 64*1024)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, err := readLineLimited(reader, maxNDJSONLineBytes)
		if len(line) > 0 {
			if _, ierr := t.IngestLine(ctx, line); ierr != nil {
				t.reportErr(fmt.Errorf("ingest tetragon http event: %w", ierr))
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read tetragon stream: %w", err)
		}
	}
}

func readLineLimited(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var out []byte
	for {
		frag, isPrefix, err := r.ReadLine()
		if len(frag) > 0 {
			if len(out)+len(frag) <= maxBytes {
				out = append(out, frag...)
			}
		}
		if err != nil {
			return out, err
		}
		if !isPrefix {
			return out, nil
		}
	}
}
