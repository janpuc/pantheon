package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
)

func TestClientStreamRealtimeSSEAndReconnect(t *testing.T) {
	var connects atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/realtime" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("expected Accept: text/event-stream, got %q", r.Header.Get("Accept"))
		}
		n := connects.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if n == 1 {
			fmt.Fprint(w, ": connected\n\nevent: pulse\ndata: {\"kind\":\"run_updated\",\"project_id\":\"demo\",\"id\":\"r1\",\"ts\":1765836420000}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			// Drop connection to exercise auto-reconnect.
			return
		}
		fmt.Fprint(w, ": connected\n\nevent: pulse\ndata: {\"kind\":\"inbox_updated\",\"project_id\":\"demo\",\"id\":\"t1\",\"ts\":1765836421000}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "tok")
	cli.RealtimeRetryMin = 20 * time.Millisecond
	cli.RealtimeRetryMax = 40 * time.Millisecond

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ch := cli.StreamRealtime(ctx)

	var seenConnTrue, seenConnFalse, seenRun, seenInbox bool
	for !(seenConnTrue && seenConnFalse && seenRun && seenInbox) {
		select {
		case p, ok := <-ch:
			if !ok {
				t.Fatalf("channel closed early; states: connTrue=%v connFalse=%v run=%v inbox=%v", seenConnTrue, seenConnFalse, seenRun, seenInbox)
			}
			if p.Connected != nil {
				if *p.Connected {
					seenConnTrue = true
				} else {
					seenConnFalse = true
				}
				continue
			}
			if p.Kind == "run_updated" && p.ID == "r1" && p.Timestamp == 1765836420000 {
				seenRun = true
			}
			if p.Kind == "inbox_updated" && p.ID == "t1" && p.Timestamp == 1765836421000 {
				seenInbox = true
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for SSE pulses & reconnect; connTrue=%v connFalse=%v run=%v inbox=%v", seenConnTrue, seenConnFalse, seenRun, seenInbox)
		}
	}
	cancel()
}

func runBatchCmds(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, sub := range batch {
			out = append(out, runBatchCmds(sub)...)
		}
		return out
	}
	if msg == nil {
		return nil
	}
	return []tea.Msg{msg}
}

func TestRealtimePulseDispatchAndZeroPoll(t *testing.T) {
	var runsHits, stepsHits, statusHits, inboxHits, projectsHits, eventsHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/runs":
			runsHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"runs": []brain.Run{{ID: "r1", ProjectID: "demo", Status: "running"}}})
		case "/api/v1/runs/r1/steps":
			stepsHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"steps": []brain.RunStep{{ID: "s1", RunID: "r1", Seq: 1, Phase: "code"}}, "steers": []brain.RunSteer{}})
		case "/api/v1/status":
			statusHits.Add(1)
			_ = json.NewEncoder(w).Encode(&StatusPayload{ActiveRuns: 1})
		case "/api/v1/inbox":
			inboxHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"cards": []brain.Task{{ID: "t1", ProjectID: "demo", Title: "Ready"}}})
		case "/api/v1/projects":
			projectsHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"projects": []brain.Project{{ID: "demo", Name: "demo"}}})
		case "/api/v1/brain/claims":
			_ = json.NewEncoder(w).Encode(map[string]any{"claims": []brain.Claim{}})
		case "/api/v1/stream/events":
			eventsHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"events": []StreamEventPayload{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	m := NewModel(NewClient(srv.URL, "tok"), "demo")
	m.workers.Open = true
	m.workers.Runs = []brain.Run{{ID: "r1", ProjectID: "demo", Status: "running"}}
	m.workers.SelectedRunID = "r1"

	// 1. Connection pulse sets realtimeConnected=true and suppresses legacy 2s/4s polling!
	connTrue := true
	updated, _ := m.Update(realtimePulseMsg{pulse: RealtimePulse{Connected: &connTrue}})
	m = updated.(Model)
	if !m.realtimeConnected {
		t.Fatal("expected realtimeConnected=true after connected pulse")
	}
	if cmd := m.scheduleWorkerPoll(); cmd != nil {
		t.Fatal("expected scheduleWorkerPoll to return nil while realtimeConnected=true (zero-poll)")
	}
	// workerDetailLoadedMsg must NOT schedule worker_steps polling while realtimeConnected=true.
	updated, stepsPollCmd := m.Update(workerDetailLoadedMsg{runID: "r1", steps: []brain.RunStep{{ID: "s1", Seq: 1}}})
	m = updated.(Model)
	if stepsPollCmd != nil {
		t.Fatal("expected workerDetailLoadedMsg to skip worker_steps poll while realtimeConnected=true")
	}
	// Stale poll ticks are ignored while realtimeConnected=true.
	_, staleCmd := m.Update(seqMsg{kind: "worker_poll", seq: m.workerPollGen})
	if staleCmd != nil {
		t.Fatal("expected worker_poll tick to be a no-op while realtimeConnected=true")
	}

	// 2. run_step / run_updated refreshes worker runs, selected worker detail, and status immediately.
	updated, cmd := m.Update(realtimePulseMsg{pulse: RealtimePulse{Kind: "run_step", ProjectID: "demo", ID: "r1"}})
	m = updated.(Model)
	runBatchCmds(cmd)
	if runsHits.Load() != 1 || stepsHits.Load() != 1 || statusHits.Load() != 1 {
		t.Fatalf("expected run_step to refresh runs/steps/status, got runs=%d steps=%d status=%d", runsHits.Load(), stepsHits.Load(), statusHits.Load())
	}

	// 3. inbox_updated refreshes Inbox and status.
	updated, cmd = m.Update(realtimePulseMsg{pulse: RealtimePulse{Kind: "inbox_updated", ProjectID: "demo", ID: "t1"}})
	m = updated.(Model)
	runBatchCmds(cmd)
	if inboxHits.Load() != 1 || statusHits.Load() != 2 {
		t.Fatalf("expected inbox_updated to refresh inbox+status, got inbox=%d status=%d", inboxHits.Load(), statusHits.Load())
	}

	// 4. project_updated refreshes Projects.
	updated, cmd = m.Update(realtimePulseMsg{pulse: RealtimePulse{Kind: "project_updated", ProjectID: "demo"}})
	m = updated.(Model)
	runBatchCmds(cmd)
	if projectsHits.Load() != 1 {
		t.Fatalf("expected project_updated to refresh projects, got %d", projectsHits.Load())
	}

	// 5. stream_event reloads Stream only when idle and matching active scope.
	// Mismatched project scope -> skipped.
	updated, cmd = m.Update(realtimePulseMsg{pulse: RealtimePulse{Kind: "stream_event", ProjectID: "other"}})
	m = updated.(Model)
	runBatchCmds(cmd)
	if eventsHits.Load() != 0 {
		t.Fatalf("expected stream_event for other project to be ignored, got %d", eventsHits.Load())
	}
	// Streaming active -> skipped.
	m.streaming = true
	updated, cmd = m.Update(realtimePulseMsg{pulse: RealtimePulse{Kind: "stream_event", ProjectID: "demo"}})
	m = updated.(Model)
	runBatchCmds(cmd)
	if eventsHits.Load() != 0 {
		t.Fatalf("expected stream_event while streaming to be ignored, got %d", eventsHits.Load())
	}
	// Idle + matching scope -> reloads Stream!
	m.streaming = false
	updated, cmd = m.Update(realtimePulseMsg{pulse: RealtimePulse{Kind: "stream_event", ProjectID: "demo"}})
	m = updated.(Model)
	runBatchCmds(cmd)
	if eventsHits.Load() != 1 {
		t.Fatalf("expected stream_event when idle in matching scope to reload events, got %d", eventsHits.Load())
	}

	// 6. Disconnected pulse sets realtimeConnected=false and schedules slow 60s safety fallback poll.
	connFalse := false
	updated, fallbackCmd := m.Update(realtimePulseMsg{pulse: RealtimePulse{Connected: &connFalse}})
	m = updated.(Model)
	if m.realtimeConnected {
		t.Fatal("expected realtimeConnected=false after disconnect pulse")
	}
	if fallbackCmd == nil {
		t.Fatal("expected disconnected realtime pulse to schedule 60s safety fallback poll")
	}
}
