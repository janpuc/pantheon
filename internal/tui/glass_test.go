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
	if strings.Contains(plain, "say your answer") || !strings.Contains(plain, "Need permission for the deploy") {
		t.Fatalf("a Blocked item shows in its Space without a hint:\n%s", plain)
	}
	// Agents are told by work cards and the header count, never by rows above the composer.
	if strings.Contains(plain, "preview-b") || strings.Contains(plain, "Wrote index.html") {
		t.Fatalf("agent rows no longer exist in the Stream, got:\n%s", plain)
	}
	if got := len(m.liveAgents()); got != 2 {
		t.Fatalf("the model still tracks both live agents, got %d", got)
	}

	// A live agent.step event updates the agent the read only view shows.
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 8, Kind: brain.EventAgentStep, Data: json.RawMessage(`{"agent_id":"run-fix","tool":"write_file","status":"done","output":"Built index.html"}`)}})
	m = next.(Model)
	if ag := m.agentByRef("run-fix"); ag == nil || !strings.Contains(ag.LatestStepSummary, "Built index.html") {
		t.Fatalf("expected the step event to update the agent summary, got %+v", ag)
	}

	// preview.updated swaps the inline preview URL and preview.expired clears it.
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 9, Kind: brain.EventPreviewUpdated, Data: json.RawMessage(`{"id":"p1","agent_id":"run-fix","url":"/preview/run-fix/v2/","status":"ready","artifact_id":"art-2"}`)}})
	m = next.(Model)
	plain = stripOSCAndCSI(m.View())
	if strings.Contains(plain, "Preview  fix-ci") {
		t.Fatalf("a preview link lives on the work card, not as a Stream line, got:\n%s", plain)
	}
	if p := m.previews["p1"]; p.URL != "/preview/run-fix/v2/" {
		t.Fatalf("expected the updated preview URL in the model, got %+v", m.previews)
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
	if strings.Contains(plain, "Result  fix-ci") {
		t.Fatalf("a result is told by its work card, not by a Stream line, got:\n%s", plain)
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
		t.Fatalf("expected the Blocked item shown in its Space, got:\n%s", plain)
	}
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 14, Kind: brain.EventBlockedClosed, Data: json.RawMessage(`{"id":"b1"}`)}})
	m = next.(Model)
	plain = stripOSCAndCSI(m.View())
	if !strings.Contains(plain, "Confirm the deploy") || strings.Contains(plain, "Need permission for the deploy") {
		t.Fatalf("expected only the second Blocked item after closing b1, got:\n%s", plain)
	}
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 15, Kind: brain.EventBlockedClosed, Data: json.RawMessage(`{"id":"b2"}`)}})
	m = next.(Model)
	plain = stripOSCAndCSI(m.View())
	if strings.Contains(plain, "◆ Blocked") || strings.Contains(plain, "say your answer") {
		t.Fatalf("expected the Blocked banner to hide when empty, got:\n%s", plain)
	}

	// agent.finished removes the live row, result and space events project cleanly.
	next, _ = m.Update(v2EventMsg{ev: V2Event{Seq: 16, Kind: brain.EventAgentFinished, Data: json.RawMessage(`{"agent_id":"run-fix","status":"succeeded"}`)}})
	m = next.(Model)
	if live := m.liveAgents(); len(live) != 1 || agentDisplayName(live[0]) != "preview-b" {
		t.Fatalf("expected only the child live Agent after finish, got %+v", live)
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

	// Naming the agent dives IN.
	m.setComposerValue("/in fix-ci")
	next, cmd := m.handleComposerEnter()
	m = next.(Model)
	if m.focusedAgentID != "run-fix" {
		t.Fatalf("expected /in fix-ci to dive in, got %q", m.focusedAgentID)
	}
	for _, msg := range runBatchCmds(cmd) {
		next, _ = m.Update(msg)
		m = next.(Model)
	}
	plain := stripOSCAndCSI(m.View())
	for _, want := range []string{"fix-ci", "Wrote index.html", "/preview/run-fix/"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in the focused Agent pane, got:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "Message Pantheon") {
		t.Fatalf("the agent view is read only and has no composer, got:\n%s", plain)
	}

	// Typing does nothing: words in the Stream reach the work, the agent view only reads.
	for _, r := range "focus on the lint" {
		next, _ = m.Update(runeKey(r))
		m = next.(Model)
	}
	if steerHit.Load() != 0 || m.composer.Value() != "" {
		t.Fatalf("the agent view must not steer or take a draft, steers=%d draft=%q", steerHit.Load(), m.composer.Value())
	}
	_ = steerMessage
	_ = &mu

	// Esc steps OUT back to the parent Stream.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.focusedAgentID != "" || m.project != "demo" {
		t.Fatalf("expected Esc to step out to the Space Stream, focused=%q project=%q", m.focusedAgentID, m.project)
	}
	if plain = stripOSCAndCSI(m.View()); strings.Contains(plain, "in demo / fix-ci") {
		t.Fatalf("expected the Agent breadcrumb to clear after stepping out, got:\n%s", plain)
	}

	// /in opens an Agent and Esc returns to the Space.
	m.setComposerValue("/in fix-ci")
	next, _ = m.handleComposerEnter()
	m = next.(Model)
	if m.focusedAgentID != "run-fix" {
		t.Fatalf("expected /in fix-ci to dive in, got %q", m.focusedAgentID)
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(Model)
	if m.focusedAgentID != "" || m.project != "demo" {
		t.Fatalf("expected Esc to return to the Space, focused=%q project=%q", m.focusedAgentID, m.project)
	}
	m.setComposerValue("/out")
	next, _ = m.handleComposerEnter()
	m = next.(Model)
	if m.project != "" {
		t.Fatalf("expected /out from a Space to return to the global Stream, got %q", m.project)
	}
}

// A Space record is authoritative for its live site: its LiveURL wins when set, and an empty
// LiveURL after an undeploy hides an older live RunCard. Without a Space record the newest
// live RunCard still provides the preview URL.
func TestLiveURLPrefersTheSpaceRecordOverRunCards(t *testing.T) {
	liveCard := ChatItem{RunCard: &RunCardView{RunID: "run-old", SpaceID: "demo", State: "live", PreviewURL: "/preview/run-old/"}}

	m := testModel(t, 120, 36)
	m.spaces = []Space{{Project: brain.Project{ID: "demo", Name: "demo"}, LiveURL: " https://demo.example.com "}}
	m.items = []ChatItem{liveCard}
	if got := m.liveURL("demo"); got != "https://demo.example.com" {
		t.Fatalf("expected the Space LiveURL, got %q", got)
	}

	m.spaces = []Space{{Project: brain.Project{ID: "demo", Name: "demo"}, LiveURL: ""}}
	if got := m.liveURL("demo"); got != "" {
		t.Fatalf("an undeployed Space must hide the older live RunCard, got %q", got)
	}

	m.spaces = nil
	if got := m.liveURL("demo"); got != "/preview/run-old/" {
		t.Fatalf("expected the RunCard preview fallback, got %q", got)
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
		assertFrameFits(t, fm, size[0], size[1])
		assertCopyLaw(t, fmt.Sprintf("glass trace %dx%d", size[0], size[1]), fm.View())
	}
}

func TestSameNamedAgentsAcrossSpacesDoNotBleedPreviews(t *testing.T) {
	m := testModel(t, 120, 36)
	m.agents = []V2Agent{
		{
			Agent:                brain.Agent{ID: "run-spark", SpaceID: "space-spark", Name: "mvp-build-dogfood", Status: "done"},
			PreviewURL:           "/preview/run-spark/",
			ScreenshotArtifactID: "art-spark",
		},
	}
	m.previews = map[string]brain.Preview{
		"p-spark": {ID: "p-spark", AgentID: "run-spark", SpaceID: "space-spark", URL: "/preview/run-spark/", ArtifactID: "art-spark", Status: "ready"},
	}
	m.project = "space-provider"
	next, _ := m.diveAgent(V2Agent{Agent: brain.Agent{ID: "run-provider", SpaceID: "space-provider", Name: "mvp-build-dogfood", Status: "done"}})
	m = next.(Model)
	next, _ = m.handleV2AgentDetail(v2AgentDetailMsg{
		ref: "run-provider",
		detail: &V2AgentDetail{
			Agent: V2Agent{Agent: brain.Agent{ID: "run-provider", SpaceID: "space-provider", Name: "mvp-build-dogfood", Status: "done"}},
		},
	})
	m = next.(Model)
	if ag := m.agentByRef("run-provider"); ag == nil || ag.PreviewURL != "" || ag.ScreenshotArtifactID != "" {
		t.Fatalf("run-provider inherited spark preview: %+v", ag)
	}
	if ag := m.agentByRef("run-spark"); ag == nil || ag.PreviewURL != "/preview/run-spark/" {
		t.Fatalf("run-spark lost its preview: %+v", ag)
	}
	if ps := m.focusedAgentPreviews(); len(ps) != 0 {
		t.Fatalf("focused run-provider must not show run-spark previews: %+v", ps)
	}
}
