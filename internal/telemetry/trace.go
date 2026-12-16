package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/redact"
)

// SpanRecord is the canonical compact span payload written to stdout, Postgres, and OTLP/HTTP JSON.
type SpanRecord struct {
	Kind         string         `json:"kind"`
	TraceID      string         `json:"trace_id"`
	SpanID       string         `json:"span_id"`
	ParentSpanID string         `json:"parent_span_id,omitempty"`
	RunID        string         `json:"run_id,omitempty"`
	SpaceID      string         `json:"space_id,omitempty"`
	Op           string         `json:"op"`
	Service      string         `json:"service"`
	Status       string         `json:"status"`
	StartedAt    time.Time      `json:"started_at"`
	DurationMs   int64          `json:"duration_ms"`
	Attrs        map[string]any `json:"attrs,omitempty"`
}

// SpanSink persists finished spans (for example into Postgres trace_spans).
type SpanSink interface {
	RecordSpan(ctx context.Context, sp SpanRecord) error
}

// TraceContext holds W3C Trace Context fields propagated across processes and HTTP headers.
type TraceContext struct {
	TraceID      string
	SpanID       string
	ParentSpanID string
	Flags        string
	RunID        string
	SpaceID      string
}

type traceCtxKey struct{}

// NewTraceID returns a lowercase 32-hex-character (128-bit) W3C trace ID.
func NewTraceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// NewSpanID returns a lowercase 16-hex-character (64-bit) W3C span ID.
func NewSpanID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ParseTraceParent parses a W3C traceparent header (`00-<32hex>-<16hex>-<2hex>`).
func ParseTraceParent(header string) (TraceContext, bool) {
	parts := strings.Split(strings.TrimSpace(header), "-")
	if len(parts) != 4 || parts[0] != "00" {
		return TraceContext{}, false
	}
	if !isLowerHex(parts[1], 32) || isAllZero(parts[1]) {
		return TraceContext{}, false
	}
	if !isLowerHex(parts[2], 16) || isAllZero(parts[2]) {
		return TraceContext{}, false
	}
	if !isLowerHex(parts[3], 2) {
		return TraceContext{}, false
	}
	return TraceContext{
		TraceID: parts[1],
		SpanID:  parts[2],
		Flags:   parts[3],
	}, true
}

func isLowerHex(s string, want int) bool {
	if len(s) != want {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isAllZero(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return false
		}
	}
	return true
}

// FormatTraceParent formats a TraceContext as a W3C traceparent header value.
func (tc TraceContext) FormatTraceParent() string {
	if tc.TraceID == "" || tc.SpanID == "" {
		return ""
	}
	flags := tc.Flags
	if flags == "" {
		flags = "01"
	}
	return fmt.Sprintf("00-%s-%s-%s", tc.TraceID, tc.SpanID, flags)
}

// WithTraceContext attaches tc to ctx.
func WithTraceContext(ctx context.Context, tc TraceContext) context.Context {
	return context.WithValue(ctx, traceCtxKey{}, tc)
}

// FromContext retrieves the current TraceContext from ctx.
func FromContext(ctx context.Context) (TraceContext, bool) {
	if ctx == nil {
		return TraceContext{}, false
	}
	tc, ok := ctx.Value(traceCtxKey{}).(TraceContext)
	return tc, ok && tc.TraceID != ""
}

// TraceIDFromContext returns the active trace_id or empty string.
func TraceIDFromContext(ctx context.Context) string {
	tc, ok := FromContext(ctx)
	if !ok {
		return ""
	}
	return tc.TraceID
}

// TraceParentFromContext returns the formatted W3C traceparent header value or empty string.
func TraceParentFromContext(ctx context.Context) string {
	tc, ok := FromContext(ctx)
	if !ok {
		return ""
	}
	return tc.FormatTraceParent()
}

// WithScope enriches the active TraceContext with runID and/or spaceID.
func WithScope(ctx context.Context, runID, spaceID string) context.Context {
	tc, ok := FromContext(ctx)
	if !ok {
		tc = TraceContext{TraceID: NewTraceID(), SpanID: NewSpanID(), Flags: "01"}
	}
	if strings.TrimSpace(runID) != "" {
		tc.RunID = strings.TrimSpace(runID)
	}
	if strings.TrimSpace(spaceID) != "" {
		tc.SpaceID = strings.TrimSpace(spaceID)
	}
	return WithTraceContext(ctx, tc)
}

// ExtractOrNewTrace parses W3C traceparent from an HTTP request or mints a fresh trace context.
func ExtractOrNewTrace(r *http.Request) TraceContext {
	if r != nil {
		if tc, ok := ParseTraceParent(r.Header.Get("traceparent")); ok {
			return TraceContext{
				TraceID:      tc.TraceID,
				ParentSpanID: tc.SpanID,
				SpanID:       NewSpanID(),
				Flags:        tc.Flags,
			}
		}
	}
	return TraceContext{
		TraceID: NewTraceID(),
		SpanID:  NewSpanID(),
		Flags:   "01",
	}
}

// InjectHTTPHeader writes the W3C traceparent header from ctx onto req if present.
func InjectHTTPHeader(ctx context.Context, req *http.Request) {
	if req == nil {
		return
	}
	if tp := TraceParentFromContext(ctx); tp != "" {
		req.Header.Set("traceparent", tp)
	}
}

// Tracer emits spans to stdout JSON (VictoriaLogs), optional Postgres SpanSink, and optional OTLP/HTTP JSON.
type Tracer struct {
	service      string
	stdout       io.Writer
	stdoutMu     sync.Mutex
	sink         SpanSink
	otlpEndpoint string
	httpClient   *http.Client
	otlpCh       chan SpanRecord
	stopOnce     sync.Once
	stopCh       chan struct{}
	logger       *slog.Logger
}

// TracerConfig configures a Tracer instance.
type TracerConfig struct {
	Service      string
	Stdout       io.Writer // defaults to os.Stdout; set io.Discard to silence stdout span lines
	Sink         SpanSink
	OTLPEndpoint string // defaults to OTEL_EXPORTER_OTLP_ENDPOINT env var
	Logger       *slog.Logger
}

var (
	defaultTracerMu sync.RWMutex
	defaultTracer   *Tracer
)

// SetDefaultTracer installs the process-wide tracer used by StartSpan.
func SetDefaultTracer(t *Tracer) {
	defaultTracerMu.Lock()
	defaultTracer = t
	defaultTracerMu.Unlock()
}

// DefaultTracer returns the process-wide tracer (or nil if unset).
func DefaultTracer() *Tracer {
	defaultTracerMu.RLock()
	t := defaultTracer
	defaultTracerMu.RUnlock()
	return t
}

// NewTracer constructs a Tracer and starts its optional async OTLP exporter goroutine.
func NewTracer(cfg TracerConfig) *Tracer {
	svc := strings.TrimSpace(cfg.Service)
	if svc == "" {
		svc = "pantheond"
	}
	out := cfg.Stdout
	if out == nil {
		out = os.Stdout
	}
	otlp := strings.TrimSpace(cfg.OTLPEndpoint)
	if otlp == "" {
		otlp = strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	t := &Tracer{
		service:      svc,
		stdout:       out,
		sink:         cfg.Sink,
		otlpEndpoint: strings.TrimRight(otlp, "/"),
		httpClient:   &http.Client{Timeout: 4 * time.Second},
		stopCh:       make(chan struct{}),
		logger:       logger,
	}
	if t.otlpEndpoint != "" {
		t.otlpCh = make(chan SpanRecord, 512)
		go t.otlpWorker()
	}
	return t
}

// Close shuts down the background OTLP worker cleanly.
func (t *Tracer) Close() {
	if t == nil {
		return
	}
	t.stopOnce.Do(func() {
		close(t.stopCh)
	})
}

// Span represents an active in-flight span.
type Span struct {
	tracer *Tracer
	ctx    context.Context
	rec    SpanRecord
	mu     sync.Mutex
	ended  bool
}

// Start creates a child span derived from ctx (or starts a new trace if ctx has none).
func (t *Tracer) Start(ctx context.Context, op string, attrs map[string]any) (context.Context, *Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	parent, hasParent := FromContext(ctx)
	tc := TraceContext{
		TraceID: NewTraceID(),
		SpanID:  NewSpanID(),
		Flags:   "01",
	}
	if hasParent {
		tc.TraceID = parent.TraceID
		tc.ParentSpanID = parent.SpanID
		tc.Flags = parent.Flags
		tc.RunID = parent.RunID
		tc.SpaceID = parent.SpaceID
	}
	cleanAttrs := make(map[string]any, len(attrs))
	for k, v := range attrs {
		if k == "run_id" {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				tc.RunID = strings.TrimSpace(s)
			}
		}
		if k == "space_id" {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				tc.SpaceID = strings.TrimSpace(s)
			}
		}
		cleanAttrs[k] = sanitizeAttr(v)
	}
	svc := "pantheond"
	if t != nil && t.service != "" {
		svc = t.service
	}
	childCtx := WithTraceContext(ctx, tc)
	sp := &Span{
		tracer: t,
		ctx:    childCtx,
		rec: SpanRecord{
			Kind:         "span",
			TraceID:      tc.TraceID,
			SpanID:       tc.SpanID,
			ParentSpanID: tc.ParentSpanID,
			RunID:        tc.RunID,
			SpaceID:      tc.SpaceID,
			Op:           op,
			Service:      svc,
			Status:       "ok",
			StartedAt:    time.Now().UTC(),
			Attrs:        cleanAttrs,
		},
	}
	return childCtx, sp
}

// StartSpan starts a span using the process-wide DefaultTracer (safe even when nil).
func StartSpan(ctx context.Context, op string, attrs map[string]any) (context.Context, *Span) {
	return DefaultTracer().Start(ctx, op, attrs)
}

// SetAttr records an attribute on the span before End is called.
func (s *Span) SetAttr(key string, val any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	if s.rec.Attrs == nil {
		s.rec.Attrs = map[string]any{}
	}
	if key == "run_id" {
		if str, ok := val.(string); ok && strings.TrimSpace(str) != "" {
			s.rec.RunID = strings.TrimSpace(str)
		}
	}
	if key == "space_id" {
		if str, ok := val.(string); ok && strings.TrimSpace(str) != "" {
			s.rec.SpaceID = strings.TrimSpace(str)
		}
	}
	s.rec.Attrs[key] = sanitizeAttr(val)
}

// TraceID returns the span's trace_id.
func (s *Span) TraceID() string {
	if s == nil {
		return ""
	}
	return s.rec.TraceID
}

// End finalizes the span and emits it to stdout, Postgres SpanSink, and OTLP/HTTP.
func (s *Span) End(err error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	s.rec.DurationMs = time.Since(s.rec.StartedAt).Milliseconds()
	if err != nil {
		s.rec.Status = "error"
		if s.rec.Attrs == nil {
			s.rec.Attrs = map[string]any{}
		}
		s.rec.Attrs["err"] = redact.RedactText(err.Error())
	}
	rec := s.rec
	t := s.tracer
	s.mu.Unlock()

	if t == nil {
		return
	}
	t.emit(rec)
}

func (t *Tracer) emit(rec SpanRecord) {
	// 1. Compact structured JSON line to stdout for VictoriaLogs ingestion.
	if t.stdout != nil && t.stdout != io.Discard {
		if raw, err := json.Marshal(rec); err == nil {
			t.stdoutMu.Lock()
			_, _ = t.stdout.Write(append(raw, '\n'))
			t.stdoutMu.Unlock()
		}
	}
	// 2. Persist into Postgres/SQLite trace_spans table when configured.
	if t.sink != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = t.sink.RecordSpan(ctx, rec)
		cancel()
	}
	// 3. Non-blocking OTLP/HTTP JSON export when configured.
	if t.otlpCh != nil {
		select {
		case t.otlpCh <- rec:
		default:
		}
	}
}

func (t *Tracer) otlpWorker() {
	endpoint := t.otlpEndpoint
	if !strings.HasSuffix(endpoint, "/v1/traces") {
		endpoint += "/v1/traces"
	}
	for {
		select {
		case <-t.stopCh:
			return
		case rec := <-t.otlpCh:
			payload := buildOTLPPayload(rec)
			raw, err := json.Marshal(payload)
			if err != nil {
				continue
			}
			req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(raw))
			if err != nil {
				continue
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := t.httpClient.Do(req)
			if err == nil && resp != nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
			}
		}
	}
}

func buildOTLPPayload(rec SpanRecord) map[string]any {
	startNano := rec.StartedAt.UnixNano()
	endNano := rec.StartedAt.Add(time.Duration(rec.DurationMs) * time.Millisecond).UnixNano()
	attrs := make([]map[string]any, 0, len(rec.Attrs)+2)
	if rec.RunID != "" {
		attrs = append(attrs, map[string]any{"key": "pantheon.run_id", "value": map[string]any{"stringValue": rec.RunID}})
	}
	if rec.SpaceID != "" {
		attrs = append(attrs, map[string]any{"key": "pantheon.space_id", "value": map[string]any{"stringValue": rec.SpaceID}})
	}
	for k, v := range rec.Attrs {
		attrs = append(attrs, map[string]any{
			"key":   k,
			"value": map[string]any{"stringValue": fmt.Sprint(v)},
		})
	}
	statusCode := 1 // STATUS_CODE_OK
	if rec.Status == "error" {
		statusCode = 2 // STATUS_CODE_ERROR
	}
	return map[string]any{
		"resourceSpans": []map[string]any{
			{
				"resource": map[string]any{
					"attributes": []map[string]any{
						{"key": "service.name", "value": map[string]any{"stringValue": rec.Service}},
					},
				},
				"scopeSpans": []map[string]any{
					{
						"scope": map[string]any{"name": "pantheon/telemetry"},
						"spans": []map[string]any{
							{
								"traceId":           rec.TraceID,
								"spanId":            rec.SpanID,
								"parentSpanId":      rec.ParentSpanID,
								"name":              rec.Op,
								"kind":              1,
								"startTimeUnixNano": fmt.Sprintf("%d", startNano),
								"endTimeUnixNano":   fmt.Sprintf("%d", endNano),
								"attributes":        attrs,
								"status":            map[string]any{"code": statusCode},
							},
						},
					},
				},
			},
		},
	}
}

func sanitizeAttr(v any) any {
	switch x := v.(type) {
	case string:
		s := redact.RedactText(x)
		if len(s) > 512 {
			s = s[:512]
		}
		return s
	case error:
		if x == nil {
			return ""
		}
		return redact.RedactText(x.Error())
	default:
		return v
	}
}
