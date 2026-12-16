package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/telemetry"
	"github.com/prometheus/client_golang/prometheus"
)

func TestV135TracesEndpointsMetricsAndLandClosesInbox(t *testing.T) {
	const tok = "test-v135-token"
	srv, _ := newTestForgeServer(t, tok)
	store := srv.Brain.Store
	reg := prometheus.NewRegistry()
	srv.Metrics = NewMetrics(reg)

	tr := telemetry.NewTracer(telemetry.TracerConfig{
		Service: "pantheond-test",
		Stdout:  io.Discard,
		Sink:    StoreSpanSink{Store: store},
	})
	defer tr.Close()
	telemetry.SetDefaultTracer(tr)
	defer telemetry.SetDefaultTracer(nil)

	h := srv.Handler()
	ctx := context.Background()

	// 1. Create space + legacy Inbox task + Forge change and Land it with an explicit W3C traceparent.
	_ = store.UpsertProject(ctx, &brain.Project{ID: "todo-go", Name: "todo-go"})
	runID := brain.NewID()
	_ = store.UpsertRun(ctx, &brain.Run{ID: runID, ProjectID: "todo-go", Model: "sub/codex/gpt-6.2-sol", Status: "running", StartedAt: time.Now().UTC()})
	_ = store.CreateTask(ctx, &brain.Task{
		ProjectID:      "todo-go",
		Title:          "Review todo-go",
		Kind:           brain.TaskKindHumanGate,
		Status:         brain.TaskStatusWaitingHuman,
		ClaimedByRunID: runID,
		Card:           &brain.InboxCard{RunID: runID, Summary: "ready"},
	})
	ch, err := srv.forge().SyncChange(ctx, &brain.ForgeChange{
		SpaceID: "todo-go",
		RunID:   runID,
		Title:   "# `todo-go` Build SQLite CLI\nSecond line",
		Status:  brain.ForgeStatusReady,
		Files:   map[string]string{"main.go": "package main\nfunc main() {}\n"},
	})
	if err != nil {
		t.Fatalf("SyncChange: %v", err)
	}

	traceID := "4bf92f3577b34da6a3ce929d0e0e4736"
	tpIn := "00-" + traceID + "-00f067aa0ba902b7-01"
	req := httptest.NewRequest(http.MethodPost, "/api/v1/forge/changes/"+ch.ID+"/land", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("traceparent", tpIn)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("land expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(rec.Header().Get("traceparent"), "00-"+traceID+"-") {
		t.Fatalf("expected traceparent response header preserving trace_id, got %q", rec.Header().Get("traceparent"))
	}

	// Verify legacy Inbox task was closed atomically.
	openTasks, err := store.ListTasks(ctx, "todo-go", brain.TaskStatusWaitingHuman)
	if err != nil || len(openTasks) != 0 {
		t.Fatalf("expected 0 waiting_human tasks after Land, got %d (err=%v)", len(openTasks), err)
	}

	// 2. Verify GET /api/v1/traces/{trace_id} returns the recorded forge.land span.
	tReq := httptest.NewRequest(http.MethodGet, "/api/v1/traces/"+traceID, nil)
	tReq.Header.Set("Authorization", "Bearer "+tok)
	tRec := httptest.NewRecorder()
	h.ServeHTTP(tRec, tReq)
	if tRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/traces expected 200, got %d: %s", tRec.Code, tRec.Body.String())
	}
	var traceResp struct {
		TraceID string            `json:"trace_id"`
		Spans   []brain.TraceSpan `json:"spans"`
	}
	if err := json.Unmarshal(tRec.Body.Bytes(), &traceResp); err != nil {
		t.Fatalf("decode trace response: %v", err)
	}
	if traceResp.TraceID != traceID || len(traceResp.Spans) == 0 || traceResp.Spans[0].Op != "forge.land" {
		t.Fatalf("expected forge.land span for trace %s, got %+v", traceID, traceResp)
	}

	// 3. Verify GET /api/v1/runs/{id}/trace returns spans for run_id.
	_ = store.InsertTraceSpan(ctx, &brain.TraceSpan{
		TraceID: traceID, SpanID: "1111111111111111", RunID: runID, SpaceID: "todo-go",
		Op: "worker.run", Service: "pantheond", Status: "ok", DurationMs: 420,
	})
	rReq := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+runID+"/trace", nil)
	rReq.Header.Set("Authorization", "Bearer "+tok)
	rRec := httptest.NewRecorder()
	h.ServeHTTP(rRec, rReq)
	if rRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/runs/{id}/trace expected 200, got %d: %s", rRec.Code, rRec.Body.String())
	}
	if !strings.Contains(rRec.Body.String(), `"worker.run"`) {
		t.Fatalf("expected worker.run span in response: %s", rRec.Body.String())
	}

	// 4. Verify POST /api/v1/runs/{id}/steer accepts immediate=true.
	steerReq := httptest.NewRequest(http.MethodPost, "/api/v1/runs/"+runID+"/steer", bytes.NewBufferString(`{"message":"Use pure Go sqlite","immediate":true}`))
	steerReq.Header.Set("Authorization", "Bearer "+tok)
	steerRec := httptest.NewRecorder()
	h.ServeHTTP(steerRec, steerReq)
	if steerRec.Code != http.StatusAccepted {
		t.Fatalf("steer expected 202, got %d: %s", steerRec.Code, steerRec.Body.String())
	}
	if !strings.Contains(steerRec.Body.String(), `"immediate":true`) {
		t.Fatalf("expected immediate:true in steer response, got %s", steerRec.Body.String())
	}

	// 5. Verify calcTurnSpeed never emits bogus 2206.5 t/s on single-chunk final emissions.
	_, rate := calcTurnSpeed(time.Now().Add(-5*time.Second), time.Now().Add(-2*time.Millisecond), 440, 0)
	if rate > 500 || rate <= 0 {
		t.Fatalf("expected realistic bounded tok/s (<=500, >0), got %.2f", rate)
	}

	// 6. Verify Prometheus registry contains new pantheon_* metrics.
	mRec := httptest.NewRecorder()
	telemetry.HandlerFor(reg).ServeHTTP(mRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := mRec.Body.String()
	for _, want := range []string{
		"pantheon_forge_land_duration_seconds_bucket",
		"pantheon_forge_changes_total{status=\"landed\"} 1",
		"pantheon_http_requests_total{",
		"pantheon_http_request_duration_seconds_bucket{",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in Prometheus output", want)
		}
	}
}
