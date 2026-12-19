//go:build e2e

package protocol

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/router"
)

func TestRealtimeHubFanOutAndUnsubscribe(t *testing.T) {
	hub := NewRealtimeHub()
	ch1 := hub.Subscribe()
	ch2 := hub.Subscribe()

	ev := brain.PulseEvent{Kind: brain.PulseProjectUpdated, ProjectID: "alpha", ID: "alpha"}
	hub.Broadcast(ev)

	for i, ch := range []chan brain.PulseEvent{ch1, ch2} {
		select {
		case got := <-ch:
			if got.Kind != brain.PulseProjectUpdated || got.ProjectID != "alpha" || got.Timestamp == 0 {
				t.Fatalf("subscriber %d unexpected pulse: %+v", i, got)
			}
		case <-time.After(time.Second):
			t.Fatalf("subscriber %d timed out waiting for pulse", i)
		}
	}

	hub.Unsubscribe(ch1)
	hub.Unsubscribe(ch1) // idempotent

	if _, open := <-ch1; open {
		t.Fatalf("expected unsubscribed channel to be closed")
	}

	hub.Broadcast(brain.PulseEvent{Kind: brain.PulseInboxUpdated, ProjectID: "alpha", ID: "task-1"})
	select {
	case got := <-ch2:
		if got.Kind != brain.PulseInboxUpdated || got.ID != "task-1" {
			t.Fatalf("remaining subscriber unexpected pulse: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatalf("remaining subscriber timed out after sibling unsubscribe")
	}

	hub.Unsubscribe(ch2)
}

func TestRealtimeSSEEndpointLiveStorePulses(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "realtime.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	bEng := brain.NewEngine(store, "", "")
	authn, err := auth.New(ctx, auth.Config{Mode: "token", BearerToken: "secret-realtime-token"})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	srv := &Server{
		Brain:    bEng,
		Router:   router.New(store, "gemini/gemini-4-neon"),
		CodeMode: codemode.NewEngine(bEng, nil, nil),
		Auth:     authn,
		Version:  "v1.31.0",
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Unauthenticated request must be rejected.
	unauthResp, err := http.Get(ts.URL + "/api/v1/realtime")
	if err != nil {
		t.Fatalf("unauth GET /api/v1/realtime: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated realtime request, got %d", unauthResp.StatusCode)
	}

	// 2. OpenAPI spec advertises GET /api/v1/realtime (realtime.stream, tag realtime).
	specReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/openapi.json", nil)
	specReq.Header.Set("Authorization", "Bearer secret-realtime-token")
	specResp, err := http.DefaultClient.Do(specReq)
	if err != nil {
		t.Fatalf("GET /api/v1/openapi.json: %v", err)
	}
	var spec struct {
		Paths map[string]map[string]struct {
			OperationID string   `json:"operationId"`
			Tags        []string `json:"tags"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(specResp.Body).Decode(&spec); err != nil {
		_ = specResp.Body.Close()
		t.Fatalf("decode openapi: %v", err)
	}
	_ = specResp.Body.Close()
	rtOp := spec.Paths["/api/v1/realtime"]["get"]
	if rtOp.OperationID != "realtime.stream" || len(rtOp.Tags) != 1 || rtOp.Tags[0] != "realtime" {
		t.Fatalf("unexpected openapi realtime operation: %+v", rtOp)
	}

	// 3. Authenticated SSE connection (explicitly advertising gzip to verify gzip skip).
	streamCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, ts.URL+"/api/v1/realtime", nil)
	req.Header.Set("Authorization", "Bearer secret-realtime-token")
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/realtime: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected Content-Type text/event-stream, got %q", ct)
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("expected X-Accel-Buffering=no, got %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("expected Cache-Control=no-cache, got %q", got)
	}
	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("realtime SSE must not be gzipped, got Content-Encoding=%q", got)
	}

	pulses := make(chan brain.PulseEvent, 32)
	connectedCh := make(chan struct{}, 1)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		var curEvent string
		for scanner.Scan() {
			line := scanner.Text()
			if line == ": connected" {
				select {
				case connectedCh <- struct{}{}:
				default:
				}
				continue
			}
			if after, ok := strings.CutPrefix(line, "event:"); ok {
				curEvent = strings.TrimSpace(after)
				continue
			}
			if after, ok := strings.CutPrefix(line, "data:"); ok && curEvent == "pulse" {
				var ev brain.PulseEvent
				if json.Unmarshal([]byte(strings.TrimSpace(after)), &ev) == nil {
					pulses <- ev
				}
				curEvent = ""
			}
		}
	}()

	select {
	case <-connectedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for initial : connected SSE flush")
	}

	expectPulse := func(wantKind, wantProject, wantID string) {
		t.Helper()
		select {
		case got := <-pulses:
			if got.Kind != wantKind {
				t.Fatalf("pulse kind=%q want %q (full=%+v)", got.Kind, wantKind, got)
			}
			if wantProject != "" && got.ProjectID != wantProject {
				t.Fatalf("pulse project_id=%q want %q (full=%+v)", got.ProjectID, wantProject, got)
			}
			if wantID != "" && got.ID != wantID {
				t.Fatalf("pulse id=%q want %q (full=%+v)", got.ID, wantID, got)
			}
			if got.Timestamp == 0 {
				t.Fatalf("expected non-zero pulse timestamp: %+v", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for pulse kind=%q project=%q id=%q", wantKind, wantProject, wantID)
		}
	}

	// a) Create project -> project_updated
	if err := store.UpsertProject(ctx, &brain.Project{ID: "p-live", Name: "Live Project", Stage: brain.StageBuilding}); err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}
	expectPulse(brain.PulseProjectUpdated, "p-live", "p-live")

	// b) Append stream event -> stream_event
	ev := &brain.Event{SessionID: "default", ProjectID: "p-live", Kind: brain.EventUserMsg, Payload: json.RawMessage(`{"text":"hello"}`)}
	if err := store.AppendEvent(ctx, ev); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	expectPulse(brain.PulseStreamEvent, "p-live", ev.ID)

	// c) Create & update run -> run_updated
	run := &brain.Run{ProjectID: "p-live", Status: "running", Model: "gemini/gemini-4-neon"}
	if err := store.UpsertRun(ctx, run); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	expectPulse(brain.PulseRunUpdated, "p-live", run.ID)

	run.Status = "succeeded"
	if err := store.UpsertRun(ctx, run); err != nil {
		t.Fatalf("UpsertRun update: %v", err)
	}
	expectPulse(brain.PulseRunUpdated, "p-live", run.ID)

	// d) Upsert run step & steer -> run_step
	step := &brain.RunStep{RunID: run.ID, ProjectID: "p-live", Seq: 1, StepName: "test", Phase: "verify", Status: "running"}
	if err := store.UpsertRunStep(ctx, step); err != nil {
		t.Fatalf("UpsertRunStep: %v", err)
	}
	expectPulse(brain.PulseRunStep, "p-live", run.ID)

	if _, err := store.AddRunSteer(ctx, run.ID, "focus on race tests"); err != nil {
		t.Fatalf("AddRunSteer: %v", err)
	}
	expectPulse(brain.PulseRunStep, "", run.ID)

	// e) Create & update inbox card -> inbox_updated
	task := &brain.Task{
		ProjectID: "p-live",
		Title:     "Review PR",
		Kind:      brain.TaskKindHumanGate,
		Status:    brain.TaskStatusWaitingHuman,
		Card:      &brain.InboxCard{Summary: "Ready for approval"},
	}
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	expectPulse(brain.PulseInboxUpdated, "p-live", task.ID)

	task.Status = brain.TaskStatusDone
	if err := store.UpdateTask(ctx, task); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
	expectPulse(brain.PulseInboxUpdated, "p-live", task.ID)

	// f) Delete project -> project_updated
	if err := store.DeleteProject(ctx, "p-live"); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	expectPulse(brain.PulseProjectUpdated, "p-live", "p-live")
}
