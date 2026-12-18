package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type memSink struct {
	mu    sync.Mutex
	spans []SpanRecord
}

func (m *memSink) RecordSpan(_ context.Context, sp SpanRecord) error {
	m.mu.Lock()
	m.spans = append(m.spans, sp)
	m.mu.Unlock()
	return nil
}

func TestW3CTraceParentRoundTripAndHierarchy(t *testing.T) {
	in := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	tc, ok := ParseTraceParent(in)
	if !ok {
		t.Fatalf("expected valid traceparent")
	}
	if tc.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" || tc.SpanID != "00f067aa0ba902b7" {
		t.Fatalf("unexpected parsed tc: %+v", tc)
	}
	if got := tc.FormatTraceParent(); got != in {
		t.Fatalf("roundtrip mismatch: got %q want %q", got, in)
	}
	if _, ok := ParseTraceParent("00-00000000000000000000000000000000-00f067aa0ba902b7-01"); ok {
		t.Fatal("all-zero trace id must be rejected")
	}
	if _, ok := ParseTraceParent("invalid"); ok {
		t.Fatal("garbage traceparent must be rejected")
	}

	var stdout bytes.Buffer
	sink := &memSink{}
	var otlpMu sync.Mutex
	var otlpBodies []string
	otlpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		otlpMu.Lock()
		otlpBodies = append(otlpBodies, string(raw))
		otlpMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer otlpSrv.Close()

	tr := NewTracer(TracerConfig{
		Service:      "pantheond-test",
		Stdout:       &stdout,
		Sink:         sink,
		OTLPEndpoint: otlpSrv.URL,
	})
	defer tr.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/stream/chat", nil)
	req.Header.Set("traceparent", in)
	rootTC := ExtractOrNewTrace(req)
	ctx := WithTraceContext(context.Background(), rootTC)

	ctx, sp := tr.Start(ctx, "model.turn", map[string]any{
		"run_id":   "run-123",
		"space_id": "todo-go",
		"secret":   "Bearer " + "sk-" + "secret-value-1234567890",
	})
	outReq := httptest.NewRequest(http.MethodPost, "http://pantheon-sub-runner:9090/v1/turn", nil)
	InjectHTTPHeader(ctx, outReq)
	if !strings.HasPrefix(outReq.Header.Get("traceparent"), "00-4bf92f3577b34da6a3ce929d0e0e4736-") {
		t.Fatalf("expected propagated traceparent header, got %q", outReq.Header.Get("traceparent"))
	}
	sp.End(errors.New("temporary failure"))

	if len(sink.spans) != 1 {
		t.Fatalf("expected 1 persisted span, got %d", len(sink.spans))
	}
	got := sink.spans[0]
	if got.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" || got.ParentSpanID != rootTC.SpanID {
		t.Fatalf("unexpected span lineage: %+v", got)
	}
	if got.RunID != "run-123" || got.SpaceID != "todo-go" || got.Status != "error" {
		t.Fatalf("unexpected span metadata: %+v", got)
	}
	var line SpanRecord
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &line); err != nil {
		t.Fatalf("stdout span JSON invalid: %v (%q)", err, stdout.String())
	}
	if line.Kind != "span" || line.Op != "model.turn" {
		t.Fatalf("unexpected stdout span record: %+v", line)
	}

	// Wait briefly for async OTLP delivery.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		otlpMu.Lock()
		n := len(otlpBodies)
		otlpMu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	otlpMu.Lock()
	defer otlpMu.Unlock()
	if len(otlpBodies) == 0 || !strings.Contains(otlpBodies[0], "4bf92f3577b34da6a3ce929d0e0e4736") {
		t.Fatalf("expected OTLP/HTTP export containing trace_id, got %v", otlpBodies)
	}
}

func TestPrometheusMetricsExposure(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	m.ObserveTurn("code", "sub/codex/gpt-6.2-sol", "codex-cli", "ok", 1800*time.Millisecond, 320*time.Millisecond, 1200, 400, 350)
	m.QuotaPoolRemaining.WithLabelValues("chatgpt").Set(82.5)
	m.ObserveSandboxClaim("agent-sandbox", 85*time.Millisecond)
	m.ObserveWorkerRun("agent-sandbox", "sub/codex/gpt-6.2-sol", "succeeded")
	m.ForgeChangesTotal.WithLabelValues("ready").Set(2)
	m.ObserveForgeLand(140 * time.Millisecond)
	m.ObserveCodeMode(true, 42*time.Millisecond)
	m.CodeModePoolReady.Set(4)
	m.RealtimeSubscribers.Set(3)
	m.ObserveHTTP("GET", "/api/v1/traces/4bf92f3577b34da6a3ce929d0e0e4736", 200, 12*time.Millisecond)
	m.ObserveAgentRepeatGuard("fail")
	m.ObserveAgentRepeatGuard("verify")

	rec := httptest.NewRecorder()
	HandlerFor(reg).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"pantheon_turns_total{",
		"pantheon_turn_duration_seconds_bucket{",
		"pantheon_turn_ttft_seconds_bucket{",
		"pantheon_tokens_total{",
		"pantheon_quota_pool_remaining_pct{pool=\"chatgpt\"} 82.5",
		"pantheon_worker_runs_total{",
		"pantheon_sandbox_claim_duration_seconds_bucket{",
		"pantheon_forge_changes_total{status=\"ready\"} 2",
		"pantheon_forge_land_duration_seconds_bucket{",
		"pantheon_codemode_exec_duration_seconds_bucket{",
		"pantheon_codemode_pool_ready 4",
		"pantheon_realtime_subscribers 3",
		"pantheon_http_requests_total{method=\"GET\",route=\"/api/v1/traces/{id}\",status=\"200\"} 1",
		"pantheon_http_request_duration_seconds_bucket{",
		"pantheon_agent_repeat_guard_total{kind=\"fail\"} 1",
		"pantheon_agent_repeat_guard_total{kind=\"verify\"} 1",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing metric %q in /metrics output", want)
		}
	}
}
