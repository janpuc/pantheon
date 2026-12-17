package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
)

func glassSnapshot() *V2Snapshot {
	return &V2Snapshot{
		WatermarkSeq: 7,
		Spaces:       []V2Space{{Project: brain.Project{ID: "demo", Name: "demo", Stage: brain.StageBuilding, DefaultBranch: "main"}}},
		Agents: []V2Agent{
			{
				Agent: brain.Agent{
					ID: "run-fix", SpaceID: "demo", Name: "fix-ci", Purpose: "build", Intent: "Fix the failing CI",
					Model: "sub/agy/gemini-4-neon", Status: "running", StartedAt: testClock.Add(-42 * time.Second),
				},
				PreviewURL: "/preview/run-fix/", ScreenshotArtifactID: "artifact://shot-fix", LatestStepSummary: "Wrote index.html",
			},
			{
				Agent: brain.Agent{
					ID: "run-child", SpaceID: "demo", ParentID: "run-fix", Name: "preview-b", Purpose: "build",
					Intent: "Try a parallel preview", Model: "test/model-b", Status: "running", StartedAt: testClock.Add(-20 * time.Second),
				},
				LatestStepSummary: "Testing the preview",
			},
			{
				Agent: brain.Agent{
					ID: "run-old", SpaceID: "demo", Name: "old-fix", Purpose: "build", Intent: "Ship the earlier fix",
					Model: "test/model", Status: "succeeded", StartedAt: testClock.Add(-3 * time.Hour),
				},
				LatestStepSummary: "Shipped the fix",
			},
		},
		Blocked: []brain.BlockedItem{{
			ID: "b1", SpaceID: "demo", AgentID: "run-fix", Kind: "question",
			Title: "Need permission for the deploy", Resume: "Grant access to the staging namespace", OpenedAt: testClock.Add(-time.Minute),
		}},
		Previews: []brain.Preview{{
			ID: "p1", AgentID: "run-fix", SpaceID: "demo", Kind: "static", URL: "/preview/run-fix/",
			ArtifactID: "shot-fix", Status: "ready", UpdatedAt: testClock.Add(-time.Minute),
		}},
	}
}

func TestV2ClientSnapshotAgentsActionsAndEvents(t *testing.T) {
	var mu sync.Mutex
	var steerBody, answerBody map[string]any
	var stopHit bool
	var connects atomic.Int32
	var secondLastID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/snapshot":
			_ = json.NewEncoder(w).Encode(glassSnapshot())
		case "/api/v1/agents":
			if r.URL.Query().Get("space_id") != "demo" || r.URL.Query().Get("limit") != "2" {
				http.Error(w, "bad query", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"agents": glassSnapshot().Agents[:1], "count": 1})
		case "/api/v1/agents/fix-ci":
			_ = json.NewEncoder(w).Encode(V2AgentDetail{
				Agent:  glassSnapshot().Agents[0],
				Steps:  []brain.RunStep{{RunID: "run-fix", Seq: 1, StepName: "generate", Phase: "generate", Status: "done", Summary: "Wrote index.html"}},
				Result: &brain.Run{ID: "run-fix", Status: "succeeded"},
			})
		case "/api/v1/agents/run-fix/steer":
			_ = json.NewDecoder(r.Body).Decode(&steerBody)
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"agent_id": "run-fix"})
		case "/api/v1/agents/run-fix/stop":
			stopHit = true
			_ = json.NewEncoder(w).Encode(map[string]any{"agent_id": "run-fix", "cancelled": true})
		case "/api/v1/blocked/b1/answer":
			_ = json.NewDecoder(r.Body).Decode(&answerBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "b1", "closed_at": testClock})
		case "/api/v1/events":
			w.Header().Set("Content-Type", "text/event-stream")
			n := connects.Add(1)
			flusher, _ := w.(http.Flusher)
			if n == 1 {
				if r.URL.Query().Get("after") != "1" {
					t.Errorf("first after query = %q, want 1", r.URL.Query().Get("after"))
				}
				fmt.Fprint(w, "id: 2\nevent: agent.step\ndata: {\"agent_id\":\"run-fix\",\"tool\":\"write_file\",\"status\":\"done\",\"output\":\"Wrote index.html\"}\n\n")
				if flusher != nil {
					flusher.Flush()
				}
				return
			}
			secondLastID = r.Header.Get("Last-Event-ID")
			fmt.Fprint(w, "id: 3\nevent: preview.ready\ndata: {\"id\":\"p1\",\"agent_id\":\"run-fix\",\"url\":\"/preview/run-fix/\",\"status\":\"ready\"}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "tok")
	cli.RealtimeRetryMin = 5 * time.Millisecond
	cli.RealtimeRetryMax = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	snap, err := cli.GetSnapshot(ctx)
	if err != nil || snap.WatermarkSeq != 7 || len(snap.Agents) != 3 || snap.Agents[0].Name != "fix-ci" ||
		snap.Agents[0].PreviewURL != "/preview/run-fix/" || snap.Agents[0].LatestStepSummary != "Wrote index.html" ||
		len(snap.Blocked) != 1 || snap.Blocked[0].Resume == "" || len(snap.Previews) != 1 || len(snap.Spaces) != 1 {
		t.Fatalf("snapshot = %+v err=%v", snap, err)
	}
	agents, err := cli.ListAgents(ctx, "demo", 2)
	if err != nil || len(agents) != 1 || agents[0].Name != "fix-ci" {
		t.Fatalf("agents = %+v err=%v", agents, err)
	}
	detail, err := cli.GetAgent(ctx, "fix-ci", "demo")
	if err != nil || detail.Agent.ID != "run-fix" || len(detail.Steps) != 1 || detail.Result == nil {
		t.Fatalf("detail = %+v err=%v", detail, err)
	}
	if err := cli.SteerAgent(ctx, "run-fix", "focus on the lint"); err != nil {
		t.Fatalf("steer: %v", err)
	}
	if err := cli.StopAgent(ctx, "run-fix"); err != nil || !stopHit {
		t.Fatalf("stop err=%v hit=%v", err, stopHit)
	}
	if err := cli.AnswerBlocked(ctx, "b1", "yes go ahead"); err != nil {
		t.Fatalf("answer: %v", err)
	}
	mu.Lock()
	if steerBody["message"] != "focus on the lint" || answerBody["answer"] != "yes go ahead" {
		t.Fatalf("action bodies steer=%v answer=%v", steerBody, answerBody)
	}
	mu.Unlock()

	eventsCh := cli.StreamEventsV2(ctx, 1)
	var got []V2Event
	for len(got) < 2 {
		select {
		case ev, ok := <-eventsCh:
			if !ok {
				t.Fatalf("events closed early, got %+v", got)
			}
			got = append(got, ev)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for events, got %+v", got)
		}
	}
	if got[0].Seq != 2 || got[0].Kind != "agent.step" || got[0].AgentID != "run-fix" {
		t.Fatalf("first event = %+v", got[0])
	}
	if got[1].Seq != 3 || got[1].Kind != "preview.ready" || got[1].Event != "preview.ready" {
		t.Fatalf("second event = %+v", got[1])
	}
	if connects.Load() < 2 || secondLastID != "2" {
		t.Fatalf("reconnect expected Last-Event-ID 2, connects=%d lastID=%q", connects.Load(), secondLastID)
	}
	cancel()
}

func TestGlassSnapshotEventsUpdateRowsPreviewsAndBanner(t *testing.T) {
	m := testModel(t, 160, 40)
	m.project = "demo"
	next, _ := m.Update(v2SnapshotMsg{snap: glassSnapshot()})
	m = next.(Model)
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{
		"◆ Blocked", "Need permission for the deploy", "Grant access to the staging namespace", "/answer <text>",
		"fix-ci", "preview-b", "gemini-4-neon", "0:42", "Wrote index.html", "/preview/run-fix/", "Preview", "ready",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in snapshot view, got:\n%s", want, plain)
		}
	}
	rowsFix := ""
	rowsChild := ""
	for _, line := range strings.Split(plain, "\n") {
		if strings.Contains(line, "fix-ci") && strings.Contains(line, "gemini-4-neon") {
			rowsFix = line
		}
		if strings.Contains(line, "preview-b") && strings.Contains(line, "model-b") {
			rowsChild = line
		}
	}
	if rowsFix == "" || rowsChild == "" {
		t.Fatalf("expected both live Agent rows, fix=%q child=%q", rowsFix, rowsChild)
	}
	fixIndent := len([]rune(rowsFix[:strings.Index(rowsFix, "fix-ci")]))
	childIndent := len([]rune(rowsChild[:strings.Index(rowsChild, "preview-b")]))
	if childIndent <= fixIndent {
		t.Fatalf("expected the child Agent row indented under its parent: fix=%q child=%q", rowsFix, rowsChild)
	}

	// Live agent.step event updates the kinetic row and focused narration.
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 8, Kind: brain.EventAgentStep, Data: json.RawMessage(`{"agent_id":"run-fix","tool":"write_file","status":"done","output":"Built index.html"}`)}})
	m = next.(Model)
	if plain = stripOSCAndCSI(m.View()); !strings.Contains(plain, "Built index.html") {
		t.Fatalf("expected step event to update the live Agent row, got:\n%s", plain)
	}

	// preview.updated swaps the inline preview URL and preview.expired clears it.
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 9, Kind: brain.EventPreviewUpdated, Data: json.RawMessage(`{"id":"p1","agent_id":"run-fix","url":"/preview/run-fix/v2/","status":"ready","artifact_id":"art-2"}`)}})
	m = next.(Model)
	plain = stripOSCAndCSI(m.View())
	if !strings.Contains(plain, "/preview/run-fix/v2/") {
		t.Fatalf("expected updated preview URL, got:\n%s", plain)
	}
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 10, Kind: brain.EventPreviewExpired, Data: json.RawMessage(`{"id":"p1"}`)}})
	m = next.(Model)
	if plain = stripOSCAndCSI(m.View()); strings.Contains(plain, "/preview/run-fix/v2/") || strings.Contains(plain, "Preview  fix-ci") {
		t.Fatalf("expected preview.expired to clear the living preview, got:\n%s", plain)
	}
	// result.landed renders an inline readable result line, never the agent ULID-like id.
	ulid := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	m.agents[0].ID = ulid
	m.previews = map[string]brain.Preview{}
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 11, Kind: brain.EventResultLanded, Data: json.RawMessage(`{"agent_id":"` + ulid + `","summary":"Landed the fix"}`)}})
	m = next.(Model)
	plain = stripOSCAndCSI(m.View())
	if !strings.Contains(plain, "Result") || !strings.Contains(plain, "fix-ci") || !strings.Contains(plain, "Landed the fix") {
		t.Fatalf("expected an inline readable Result line, got:\n%s", plain)
	}
	if strings.Contains(plain, ulid) {
		t.Fatalf("expected no raw ULID in the Stream, got:\n%s", plain)
	}
	m.agents[0].ID = "run-fix"
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 12, Kind: brain.EventPreviewReady, Data: json.RawMessage(`{"id":"p1","agent_id":"run-fix","url":"/preview/run-fix/v2/","status":"ready"}`)}})
	m = next.(Model)

	// blocked.opened adds a second item, blocked.closed clears each.
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 13, Kind: brain.EventBlockedOpened, Data: json.RawMessage(`{"id":"b2","agent_id":"run-fix","title":"Confirm the deploy","resume":"Reply with go to deploy"}`)}})
	m = next.(Model)
	plain = stripOSCAndCSI(m.View())
	if !strings.Contains(plain, "+1 more") || len(m.blocked) != 2 {
		t.Fatalf("expected the second Blocked item counted in the banner, got:\n%s", plain)
	}
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 14, Kind: brain.EventBlockedClosed, Data: json.RawMessage(`{"id":"b1"}`)}})
	m = next.(Model)
	plain = stripOSCAndCSI(m.View())
	if !strings.Contains(plain, "Confirm the deploy") || !strings.Contains(plain, "Reply with go to deploy") || strings.Contains(plain, "Need permission for the deploy") {
		t.Fatalf("expected only the second Blocked item after closing b1, got:\n%s", plain)
	}
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 15, Kind: brain.EventBlockedClosed, Data: json.RawMessage(`{"id":"b2"}`)}})
	m = next.(Model)
	plain = stripOSCAndCSI(m.View())
	if strings.Contains(plain, "◆ Blocked") || strings.Contains(plain, "/answer <text>") {
		t.Fatalf("expected the Blocked banner to hide when empty, got:\n%s", plain)
	}

	// agent.finished removes the live row, result and space events project cleanly.
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 16, Kind: brain.EventAgentFinished, Data: json.RawMessage(`{"agent_id":"run-fix","status":"succeeded"}`)}})
	m = next.(Model)
	if rows, _ := m.liveAgentRows(160); len(rows) != 1 || !strings.Contains(rows[0], "preview-b") {
		t.Fatalf("expected only the child live Agent row after finish, got %v", rows)
	}
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 17, Kind: brain.EventSpaceUpdated, Data: json.RawMessage(`{"id":"demo","name":"demo-two","stage":"live"}`)}})
	m = next.(Model)
	if len(m.spaces) != 1 || m.spaces[0].Stage != brain.StageLive {
		t.Fatalf("expected space.updated to update the Space, got %+v", m.spaces)
	}
}

func TestGlassAgentDiveSteerTraceAndOut(t *testing.T) {
	var steerHit atomic.Int32
	var steerMessage string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/agents/run-fix":
			_ = json.NewEncoder(w).Encode(V2AgentDetail{
				Agent: glassSnapshot().Agents[0],
				Events: []brain.OrderedEvent{{
					Seq: 6, Kind: brain.EventAgentStep, AgentID: "run-fix",
					Data: json.RawMessage(`{"agent_id":"run-fix","tool":"write_file","status":"done","output":"Wrote index.html"}`),
				}},
				Steps:    []brain.RunStep{{RunID: "run-fix", Seq: 1, StepName: "generate", Phase: "generate", Status: "done", Summary: "Wrote index.html", ElapsedMs: 900}},
				Previews: []brain.Preview{{ID: "p1", AgentID: "run-fix", URL: "/preview/run-fix/", ArtifactID: "shot-fix", Status: "ready"}},
				Result:   &brain.Run{ID: "run-fix", Status: "succeeded"},
			})
		case "/api/v1/agents/run-fix/steer":
			steerHit.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			steerMessage, _ = body["message"].(string)
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"agent_id": "run-fix"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := testModel(t, 120, 36)
	m.project = "demo"
	m.client = NewClient(srv.URL, "tok")
	next, _ := m.Update(v2SnapshotMsg{snap: glassSnapshot()})
	m = next.(Model)
	if m.client == nil {
		t.Fatal("expected the client")
	}

	// Enter on the selected live Agent row dives IN.
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if m.focusedAgentID != "run-fix" {
		t.Fatalf("expected Enter on the selected live Agent row to dive in, got %q", m.focusedAgentID)
	}
	for _, msg := range runBatchCmds(cmd) {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{"in demo / fix-ci", "Agent", "fix-ci", "generate", "Wrote index.html", "/preview/run-fix/", "Result", "succeeded"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in the focused Agent pane, got:\n%s", want, plain)
		}
	}

	// Typing in the composer steers the focused running Agent.
	m.setComposerValue("focus on the lint")
	next, cmd = m.handleComposerEnter()
	m = next.(Model)
	if m.composer.Value() != "" {
		t.Fatalf("expected the composer to clear after steering, got %q", m.composer.Value())
	}
	for _, msg := range runBatchCmds(cmd) {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	if steerHit.Load() != 1 {
		t.Fatalf("expected one steer request, got %d", steerHit.Load())
	}
	mu.Lock()
	if steerMessage != "focus on the lint" {
		t.Fatalf("steer message = %q", steerMessage)
	}
	mu.Unlock()
	if !strings.Contains(m.View(), "Steered fix-ci") {
		t.Fatalf("expected a steer notice, got %q", m.notice)
	}

	// x toggles the raw trace view for the focused Agent.
	next, _ = m.Update(runeKey('x'))
	m = next.(Model)
	if !m.focusedTraceOpen {
		t.Fatal("expected x to open the trace view")
	}
	tracePlain := stripOSCAndCSI(m.View())
	if !strings.Contains(tracePlain, "Trace") || !strings.Contains(tracePlain, "agent.step") {
		t.Fatalf("expected the raw trace in the focused Agent pane, got:\n%s", tracePlain)
	}
	next, _ = m.Update(runeKey('x'))
	m = next.(Model)
	if m.focusedTraceOpen {
		t.Fatal("expected x to close the trace view")
	}

	// Esc steps OUT back to the parent Stream.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.focusedAgentID != "" || m.project != "demo" {
		t.Fatalf("expected Esc to step out to the Space Stream, focused=%q project=%q", m.focusedAgentID, m.project)
	}
	if plain = stripOSCAndCSI(m.View()); strings.Contains(plain, "in demo / fix-ci") {
		t.Fatalf("expected the Agent breadcrumb to clear after stepping out, got:\n%s", plain)
	}

	// /in <agent-name> dives IN and /out steps OUT.
	m.setComposerValue("/in fix-ci")
	next, _ = m.handleComposerEnter()
	m = next.(Model)
	if m.focusedAgentID != "run-fix" {
		t.Fatalf("expected /in fix-ci to dive in, got %q", m.focusedAgentID)
	}
	m.setComposerValue("/out")
	next, _ = m.handleComposerEnter()
	m = next.(Model)
	if m.focusedAgentID != "" || m.project != "demo" {
		t.Fatalf("expected /out to step out to the Space, focused=%q project=%q", m.focusedAgentID, m.project)
	}
	m.setComposerValue("/out")
	next, _ = m.handleComposerEnter()
	m = next.(Model)
	if m.project != "" {
		t.Fatalf("expected /out from a Space to return to the global Stream, got %q", m.project)
	}
}

func TestGlassHistoryDiveAndOut(t *testing.T) {
	m := testModel(t, 120, 36)
	m.project = "demo"
	next, _ := m.Update(v2SnapshotMsg{snap: glassSnapshot()})
	m = next.(Model)

	m.setComposerValue("/history")
	next, _ = m.handleComposerEnter()
	m = next.(Model)
	if !m.palette.Open || !m.palette.History {
		t.Fatalf("expected /history to open the Agent history picker, open=%v history=%v", m.palette.Open, m.palette.History)
	}
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{"Agents", "old-fix", "fix-ci", "preview-b"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in the Agent history picker, got:\n%s", want, plain)
		}
	}
	// Move to old-fix and dive with Enter.
	filtered := m.palette.Filtered()
	idx := -1
	for i, it := range filtered {
		if it.Label == "old-fix" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatalf("expected old-fix in the history, got %+v", filtered)
	}
	m.palette.Cursor = idx
	next, _ = m.handlePaletteKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if m.focusedAgentID != "run-old" {
		t.Fatalf("expected Enter on the history row to dive in, got %q", m.focusedAgentID)
	}
	if plain = stripOSCAndCSI(m.View()); !strings.Contains(plain, "in demo / old-fix") {
		t.Fatalf("expected the historical Agent breadcrumb, got:\n%s", plain)
	}
	m.setComposerValue("/out")
	next, _ = m.handleComposerEnter()
	m = next.(Model)
	if m.focusedAgentID != "" || m.project != "demo" {
		t.Fatalf("expected /out to leave the historical Agent, focused=%q project=%q", m.focusedAgentID, m.project)
	}
}

func TestGlassBlockedBannerHiddenAndAnswerClears(t *testing.T) {
	empty := testModel(t, 120, 36)
	if plain := stripOSCAndCSI(empty.View()); strings.Contains(plain, "◆ Blocked") || strings.Contains(plain, "/answer <text>") {
		t.Fatalf("expected the Blocked banner hidden when empty, got:\n%s", plain)
	}

	var answerHit atomic.Int32
	var answerText string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/blocked/b1/answer" {
			http.NotFound(w, r)
			return
		}
		answerHit.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		answerText, _ = body["answer"].(string)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "b1", "closed_at": testClock})
	}))
	defer srv.Close()

	m := testModel(t, 120, 36)
	m.project = "demo"
	m.client = NewClient(srv.URL, "tok")
	next, _ := m.Update(v2SnapshotMsg{snap: glassSnapshot()})
	m = next.(Model)
	if plain := stripOSCAndCSI(m.View()); !strings.Contains(plain, "◆ Blocked") || !strings.Contains(plain, "Grant access to the staging namespace") {
		t.Fatalf("expected the Blocked banner visible with its resume point, got:\n%s", plain)
	}
	m.setComposerValue("/answer yes go")
	next, cmd := m.handleComposerEnter()
	m = next.(Model)
	for _, msg := range runBatchCmds(cmd) {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	if answerHit.Load() != 1 {
		t.Fatalf("expected one answer request, got %d", answerHit.Load())
	}
	mu.Lock()
	if answerText != "yes go" {
		t.Fatalf("answer text = %q", answerText)
	}
	mu.Unlock()
	if plain := stripOSCAndCSI(m.View()); strings.Contains(plain, "◆ Blocked") || strings.Contains(plain, "/answer <text>") {
		t.Fatalf("expected the Blocked banner to clear after answering, got:\n%s", plain)
	}
	// blocked.closed event is also idempotent.
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 9, Kind: brain.EventBlockedClosed, Data: json.RawMessage(`{"id":"b1"}`)}})
	m = next.(Model)
	if len(m.blocked) != 0 {
		t.Fatalf("expected no Blocked items left, got %+v", m.blocked)
	}
}

func TestGlassCopyLawAndFramesWithAgentsPreviewsAndBlocked(t *testing.T) {
	for _, size := range [][2]int{{160, 48}, {120, 36}, {80, 24}, {60, 18}, {50, 15}, {40, 10}} {
		m := testModel(t, size[0], size[1])
		m.project = "demo"
		next, _ := m.Update(v2SnapshotMsg{snap: glassSnapshot()})
		m = next.(Model)
		assertFrameFits(t, m, size[0], size[1])
		assertCopyLaw(t, fmt.Sprintf("glass %dx%d", size[0], size[1]), m.View())

		focused, _ := m.diveAgent(glassSnapshot().Agents[0])
		fm := focused.(Model)
		next, _ = fm.Update(runeKey('x'))
		fm = next.(Model)
		assertFrameFits(t, fm, size[0], size[1])
		assertCopyLaw(t, fmt.Sprintf("glass trace %dx%d", size[0], size[1]), fm.View())
	}
}

func TestGlassPlaySketchPromoteAndIrreversibleOverride(t *testing.T) {
	var mu sync.Mutex
	var sketchBody, promoteBody, overrideBody map[string]any
	var eventsHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sketches":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sketchBody = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(Sketch{
				ID: "sk-1", AgentID: "ag-sk", Name: "sketch-retro-clock", SpaceID: "sketch-sk-1",
				Prompt: "retro clock", Model: "test/model", Kind: "static", Status: "active",
				Summary: "A retro clock", PreviewID: "p-sk", PreviewURL: "/preview/ag-sk/",
				CreatedAt: testClock, UpdatedAt: testClock,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sketches/sk-1/promote":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			promoteBody = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(Sketch{
				ID: "sk-1", AgentID: "ag-sk", Name: "sketch-retro-clock", Status: "promoted",
				PreviewURL: "/preview/ag-sk/", PromotedSpaceID: "clock",
				PromotedSpace: &brain.Project{ID: "clock", Name: "Clock", Stage: brain.StageBuilding, DefaultBranch: "main"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/guard/override":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			overrideBody = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"granted": true, "blocked_id": "b-ir", "reason": body["reason"]})
		case r.URL.Path == "/api/v1/stream/events":
			eventsHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"events": []StreamEventPayload{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := testModel(t, 120, 36)
	m.project = "demo"
	m.client = NewClient(srv.URL, "tok")
	m.items = []ChatItem{{Role: "user", Text: "sketch a retro clock"}}
	m.refreshViewportContent()

	m.setComposerValue("/sketch retro clock")
	next, cmd := m.handleComposerEnter()
	m = next.(Model)
	for _, msg := range runBatchCmds(cmd) {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	mu.Lock()
	if sketchBody["prompt"] != "retro clock" {
		t.Fatalf("sketch body = %v", sketchBody)
	}
	mu.Unlock()
	if m.activeSketch == nil || m.activeSketch.ID != "sk-1" {
		t.Fatalf("expected active sketch sk-1, got %+v", m.activeSketch)
	}
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{"sketch-retro-clock", "/preview/ag-sk/", "A retro clock"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in the Stream after /sketch, got:\n%s", want, plain)
		}
	}

	m.setComposerValue("/promote clock")
	next, cmd = m.handleComposerEnter()
	m = next.(Model)
	for _, msg := range runBatchCmds(cmd) {
		next, follow := m.Update(msg)
		m = next.(Model)
		for _, nextMsg := range runBatchCmds(follow) {
			next, _ = m.Update(nextMsg)
			m = next.(Model)
		}
	}
	mu.Lock()
	if promoteBody["space_id"] != "clock" || promoteBody["name"] != "clock" {
		t.Fatalf("promote body = %v", promoteBody)
	}
	mu.Unlock()
	if m.project != "clock" {
		t.Fatalf("expected /promote to step into the new Space, project=%q", m.project)
	}
	if m.activeSketch == nil || m.activeSketch.Status != "promoted" {
		t.Fatalf("expected promoted active sketch, got %+v", m.activeSketch)
	}
	if eventsHits.Load() == 0 {
		t.Fatal("expected /promote to refresh the new Space events")
	}

	// An irreversible Blocked item answers through the single-use guard override.
	m.blocked = []brain.BlockedItem{{
		ID: "b-ir", SpaceID: "clock", AgentID: "ag-sk", Kind: "irreversible",
		Title: "Hard-deny: kubectl-delete-persistent", Resume: "Approve a single-use override with a reason",
		Command: "kubectl delete pvc data-0", Rule: "kubectl-delete-persistent", OpenedAt: testClock,
	}}
	m.refreshViewportContent()
	plain = stripOSCAndCSI(m.View())
	for _, want := range []string{"kubectl-delete-persistent", "kubectl delete pvc data-0", "/answer <reason>"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in the irreversible Blocked banner, got:\n%s", want, plain)
		}
	}
	m.setComposerValue("/answer Jan approved one-off cleanup")
	next, cmd = m.handleComposerEnter()
	m = next.(Model)
	for _, msg := range runBatchCmds(cmd) {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	mu.Lock()
	if overrideBody["space_id"] != "clock" || overrideBody["agent_id"] != "ag-sk" || overrideBody["blocked_id"] != "b-ir" ||
		overrideBody["command"] != "kubectl delete pvc data-0" || overrideBody["rule"] != "kubectl-delete-persistent" ||
		overrideBody["reason"] != "Jan approved one-off cleanup" {
		t.Fatalf("override body = %v", overrideBody)
	}
	mu.Unlock()
	if len(m.blocked) != 0 {
		t.Fatalf("expected the irreversible Blocked item to clear after override, got %+v", m.blocked)
	}
	if plain = stripOSCAndCSI(m.View()); strings.Contains(plain, "◆ Blocked") {
		t.Fatalf("expected no Blocked banner after override, got:\n%s", plain)
	}
}

func TestGlassPlayArenaRemixPickAndFold(t *testing.T) {
	var mu sync.Mutex
	var arenaBody, pickBody, remixBody map[string]any
	variants := []ArenaVariant{
		{AgentID: "ag-a", Label: "A", Name: "arena-a", Model: "vendor/model-a", Status: "ready", Summary: "Bold layout", PreviewURL: "/preview/ag-a/"},
		{AgentID: "ag-b", Label: "B", Name: "arena-b", Model: "vendor/model-b", Status: "ready", Summary: "Smooth motion", PreviewURL: "/preview/ag-b/"},
		{AgentID: "ag-c", Label: "C", Name: "arena-c", Model: "vendor/model-c", Status: "ready", Summary: "Tiny footprint", PreviewURL: "/preview/ag-c/"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/arenas":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			arenaBody = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(Arena{ID: "ar-1", SpaceID: "demo", Prompt: "three landing pages", Status: "open", Variants: variants})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/arenas/ar-1/pick":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			if _, ok := body["remix_prompt"]; ok {
				remixBody = body
			} else {
				pickBody = body
			}
			mu.Unlock()
			if prompt, _ := body["remix_prompt"].(string); prompt != "" {
				remix := ArenaVariant{AgentID: "ag-remix", Label: "R", Name: "arena-remix", Model: "vendor/model-b", Status: "ready", Summary: prompt, PreviewURL: "/preview/ag-remix/"}
				_ = json.NewEncoder(w).Encode(Arena{
					ID: "ar-1", SpaceID: "demo", Prompt: "three landing pages", Status: "remixed",
					Variants: variants, Remixes: []ArenaVariant{remix}, RemixAgentID: remix.AgentID, RemixPreviewURL: remix.PreviewURL,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(Arena{
				ID: "ar-1", SpaceID: "demo", Prompt: "three landing pages", Status: "picked",
				Variants: variants, WinnerAgentID: "ag-a", WinnerModel: "vendor/model-a",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := testModel(t, 140, 44)
	m.project = "demo"
	m.client = NewClient(srv.URL, "tok")
	m.items = []ChatItem{{Role: "user", Text: "try 3 variants of a landing page"}}
	m.refreshViewportContent()

	m.setComposerValue("/arena three landing pages")
	next, cmd := m.handleComposerEnter()
	m = next.(Model)
	for _, msg := range runBatchCmds(cmd) {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	mu.Lock()
	if arenaBody["space_id"] != "demo" || arenaBody["prompt"] != "three landing pages" {
		t.Fatalf("arena body = %v", arenaBody)
	}
	mu.Unlock()
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{"Arena", "arena-a", "arena-b", "arena-c", "model-a", "model-b", "model-c", "/preview/ag-a/", "/preview/ag-b/", "/preview/ag-c/"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in the inline Arena card, got:\n%s", want, plain)
		}
	}

	m.setComposerValue("/remix take B's motion with A's speed")
	next, cmd = m.handleComposerEnter()
	m = next.(Model)
	for _, msg := range runBatchCmds(cmd) {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	mu.Lock()
	if remixBody["remix_prompt"] != "take B's motion with A's speed" {
		t.Fatalf("remix body = %v", remixBody)
	}
	mu.Unlock()
	plain = stripOSCAndCSI(m.View())
	for _, want := range []string{"arena-remix", "/preview/ag-remix/", "take B's motion with A's speed"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in the remixed Arena card, got:\n%s", want, plain)
		}
	}

	m.setComposerValue("/pick arena-a")
	next, cmd = m.handleComposerEnter()
	m = next.(Model)
	for _, msg := range runBatchCmds(cmd) {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	mu.Lock()
	if pickBody["winner_agent_id"] != "ag-a" {
		t.Fatalf("pick body = %v", pickBody)
	}
	mu.Unlock()
	if m.activePlayArena() != nil {
		t.Fatalf("expected the picked Arena card to fold away, got %+v", m.playArena)
	}
	if plain = stripOSCAndCSI(m.View()); strings.Contains(plain, "compare variants side by side") || strings.Contains(plain, "/preview/ag-b/") {
		t.Fatalf("expected the Arena card hidden after pick, got:\n%s", plain)
	}
}

func TestGlassMorningRevealCardRenderingAndDismissal(t *testing.T) {
	m := testModel(t, 120, 40)
	m.project = "demo"
	m.items = []ChatItem{{Role: "user", Text: "cook this overnight"}, {Role: "assistant", Text: "I will cook it."}}
	reveal := MorningReveal{
		SpaceID: "demo", Goal: "Polish onboarding",
		Shipped: []string{"Landed onboarding polish"}, Previews: []string{"/preview/ag-cook/"},
		RolledBack: []string{"Theme regression"}, ParkedNotes: []string{"cloud is parked"},
		QuotaSpent:    MorningRevealQuota{Tokens: 1234, CostUSD: 0.42, PoolUsedPct: map[string]float64{"spare": 12}},
		MythDiscovery: "A nice discovery", Summary: "Morning Reveal for demo.",
		GeneratedAt: testClock,
	}
	raw, _ := json.Marshal(reveal)
	next, _ := m.Update(v2EventMsg{ev: V2Event{Seq: 30, Kind: brain.EventMsgReveal, SpaceID: "demo", Data: raw}})
	m = next.(Model)
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{
		"Morning Reveal", "Polish onboarding", "1 shipped", "Landed onboarding polish",
		"/preview/ag-cook/", "Rolled back", "Theme regression", "Parked", "cloud is parked",
		"1234 tokens", "$0.42", "spare 12%", "Discovery", "A nice discovery", "Esc dismiss",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in the Morning Reveal card, got:\n%s", want, plain)
		}
	}
	assertCopyLaw(t, "Morning Reveal", m.View())

	// Esc dismisses the unread card cleanly.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.reveal != nil {
		t.Fatalf("expected Esc to dismiss the Morning Reveal, got %+v", m.reveal)
	}
	if plain = stripOSCAndCSI(m.View()); strings.Contains(plain, "Morning Reveal") {
		t.Fatalf("expected the Morning Reveal card to leave the Stream, got:\n%s", plain)
	}

	// A snapshot carrying the same dismissed reveal stays hidden.
	next, _ = m.Update(v2SnapshotMsg{snap: &V2Snapshot{WatermarkSeq: 31, Spaces: []V2Space{}, LatestReveal: &reveal}})
	m = next.(Model)
	if m.reveal != nil {
		t.Fatalf("expected a dismissed reveal not to return from snapshot, got %+v", m.reveal)
	}

	// A newer reveal event shows the card again and /dismiss hides it.
	reveal.GeneratedAt = testClock.Add(time.Hour)
	reveal.Summary = "Morning Reveal for demo, second pass."
	raw, _ = json.Marshal(reveal)
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 32, Kind: brain.EventMsgReveal, SpaceID: "demo", Data: raw}})
	m = next.(Model)
	if m.reveal == nil {
		t.Fatal("expected a new msg.reveal event to show the card")
	}
	m.setComposerValue("/dismiss")
	next, cmd := m.handleComposerEnter()
	m = next.(Model)
	for _, msg := range runBatchCmds(cmd) {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	if m.reveal != nil {
		t.Fatalf("expected /dismiss to hide the Morning Reveal, got %+v", m.reveal)
	}
}

func TestGlassWhereWeAreBannerOnInAndFoldOnTyping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/spaces/demo/resume":
			_ = json.NewEncoder(w).Encode(brain.WhereWeAreCard{
				SpaceID: "demo", Stage: brain.StageBuilding, LastLanded: "Shipped the first landing",
				ActiveAgents: []string{"fix-ci"}, LatestPreview: "/preview/run-fix/",
				Summary: "Demo is building.", UpdatedAt: testClock,
			})
		case "/api/v1/stream/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"events": []StreamEventPayload{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := testModel(t, 120, 36)
	m.spaces = []brain.Project{{ID: "demo", Name: "Demo", Stage: brain.StageBuilding, DefaultBranch: "main"}}
	m.client = NewClient(srv.URL, "tok")
	m.setComposerValue("/in demo")
	next, cmd := m.handleComposerEnter()
	m = next.(Model)
	for _, msg := range runBatchCmds(cmd) {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	if m.whereWeAre == nil {
		t.Fatal("expected /in demo to load the Where-We-Are resume card")
	}
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{"Where we are", "building", "Last landed  Shipped the first landing", "Active  fix-ci", "Next  Watch active Agents"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in the Where-We-Are banner, got:\n%s", want, plain)
		}
	}
	assertCopyLaw(t, "Where-We-Are", m.View())

	// Typing folds the resume banner away.
	next, _ = m.Update(runeKey('h'))
	m = next.(Model)
	if m.whereWeAre != nil {
		t.Fatalf("expected typing to fold the Where-We-Are banner, got %+v", m.whereWeAre)
	}
	if plain = stripOSCAndCSI(m.View()); strings.Contains(plain, "Where we are") {
		t.Fatalf("expected the Where-We-Are banner to fold away after typing, got:\n%s", plain)
	}
}

func TestGlassFlowCommandsCookLiveRuleRulesWatchReveal(t *testing.T) {
	var mu sync.Mutex
	var cookBody, liveBody, ruleBody, patchRuleBody, watcherBody map[string]any
	rules := []brain.CheckedRule{}
	reveal := MorningReveal{
		SpaceID: "demo", Goal: "Polish onboarding", Shipped: []string{"Landed onboarding polish"},
		Previews: []string{"/preview/ag-cook/"}, Summary: "Morning Reveal for demo.",
		GeneratedAt: testClock,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/cook":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			cookBody = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(reveal)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/reveal/latest":
			if r.URL.Query().Get("space_id") != "demo" {
				http.Error(w, "bad space", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(reveal)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/spaces/demo/make-live":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			liveBody = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(MakeLiveResult{
				SpaceID: "demo", Slug: "demo-app", URL: "https://demo-app.apps.pantheon.janpuc.com", Stage: brain.StageLive,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/rules":
			var body struct {
				SpaceID string         `json:"space_id"`
				Title   string         `json:"title"`
				Kind    string         `json:"kind"`
				Spec    map[string]any `json:"spec"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			ruleBody = map[string]any{"space_id": body.SpaceID, "title": body.Title, "kind": body.Kind, "spec": body.Spec}
			rule := brain.CheckedRule{ID: "rule-1", SpaceID: body.SpaceID, Title: body.Title, Kind: body.Kind, Spec: json.RawMessage(`{"pattern":"FORBIDDEN"}`), Enabled: true}
			rules = []brain.CheckedRule{rule}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"rule": rule})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/rules":
			mu.Lock()
			list := append([]brain.CheckedRule(nil), rules...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"rules": list, "count": len(list)})
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/rules/rule-1":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			patchRuleBody = body
			enabled, _ := body["enabled"].(bool)
			if len(rules) > 0 {
				rules[0].Enabled = enabled
			}
			updated := rules[0]
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"rule": updated, "enabled": enabled})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/watchers":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			watcherBody = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"watcher": brain.Watcher{ID: "w-1", SpaceID: "demo", Kind: "ci", Enabled: true, Config: json.RawMessage(`{"target":"main"}`)}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	m := testModel(t, 120, 40)
	m.project = "demo"
	m.client = NewClient(srv.URL, "tok")
	runSlash := func(text string) {
		t.Helper()
		m.setComposerValue(text)
		next, cmd := m.handleComposerEnter()
		m = next.(Model)
		for _, msg := range runBatchCmds(cmd) {
			next, follow := m.Update(msg)
			m = next.(Model)
			for _, nextMsg := range runBatchCmds(follow) {
				next, _ = m.Update(nextMsg)
				m = next.(Model)
			}
		}
	}

	runSlash("/cook Polish onboarding --until 07:30 --cap 35")
	mu.Lock()
	gotCook := map[string]any{}
	for k, v := range cookBody {
		gotCook[k] = v
	}
	mu.Unlock()
	if gotCook["space_id"] != "demo" || gotCook["goal"] != "Polish onboarding" || gotCook["until_at"] != "2026-03-05T07:30:00Z" || gotCook["max_pool_used_pct"] != float64(35) {
		t.Fatalf("cook body = %v", gotCook)
	}
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{"Morning Reveal", "Polish onboarding", "Landed onboarding polish", "/preview/ag-cook/"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q after /cook, got:\n%s", want, plain)
		}
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.reveal != nil {
		t.Fatal("expected Esc to dismiss the cook Morning Reveal")
	}

	runSlash("/reveal")
	if m.reveal == nil {
		t.Fatal("expected /reveal to show the latest Morning Reveal card")
	}
	runSlash("/dismiss")
	if m.reveal != nil {
		t.Fatal("expected /dismiss to hide the Morning Reveal card")
	}

	runSlash("/live demo-app")
	mu.Lock()
	gotLive := map[string]any{}
	for k, v := range liveBody {
		gotLive[k] = v
	}
	mu.Unlock()
	if gotLive["slug"] != "demo-app" {
		t.Fatalf("make-live body = %v", gotLive)
	}
	plain = stripOSCAndCSI(m.View())
	for _, want := range []string{"Live at https://demo-app.apps.pantheon.janpuc.com"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q after /live, got:\n%s", want, plain)
		}
	}

	runSlash("/rule No forbidden tokens | FORBIDDEN")
	mu.Lock()
	gotRule := map[string]any{}
	for k, v := range ruleBody {
		gotRule[k] = v
	}
	mu.Unlock()
	spec, _ := gotRule["spec"].(map[string]any)
	if gotRule["space_id"] != "demo" || gotRule["title"] != "No forbidden tokens" || gotRule["kind"] != "regex_forbid" || spec["pattern"] != "FORBIDDEN" {
		t.Fatalf("rule body = %v", gotRule)
	}
	plain = stripOSCAndCSI(m.View())
	if !strings.Contains(plain, "Rule added: No forbidden tokens") {
		t.Fatalf("expected rule confirmation, got:\n%s", plain)
	}

	runSlash("/rules")
	plain = stripOSCAndCSI(m.View())
	if !strings.Contains(plain, "1. [enabled] No forbidden tokens (regex_forbid)") {
		t.Fatalf("expected /rules list to show the rule, got:\n%s", plain)
	}
	runSlash("/rules 1 off")
	mu.Lock()
	gotPatch := map[string]any{}
	for k, v := range patchRuleBody {
		gotPatch[k] = v
	}
	mu.Unlock()
	if gotPatch["enabled"] != false {
		t.Fatalf("rule patch body = %v", gotPatch)
	}
	plain = stripOSCAndCSI(m.View())
	if !strings.Contains(plain, "1. [disabled] No forbidden tokens (regex_forbid)") {
		t.Fatalf("expected /rules toggle to show the rule disabled, got:\n%s", plain)
	}

	runSlash("/watch ci main")
	mu.Lock()
	gotWatch := map[string]any{}
	for k, v := range watcherBody {
		gotWatch[k] = v
	}
	mu.Unlock()
	cfg, _ := gotWatch["config"].(map[string]any)
	if gotWatch["space_id"] != "demo" || gotWatch["kind"] != "ci" || cfg["target"] != "main" {
		t.Fatalf("watcher body = %v", gotWatch)
	}
	plain = stripOSCAndCSI(m.View())
	if !strings.Contains(plain, "Watcher added: ci") {
		t.Fatalf("expected watcher confirmation, got:\n%s", plain)
	}
}
