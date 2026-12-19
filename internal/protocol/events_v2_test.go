//go:build e2e

package protocol

import (
	"bufio"
	"bytes"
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

func newEventsV2TestServer(t *testing.T) (*Server, *brain.Store, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	store, err := brain.OpenStore(context.Background(), brain.DriverSQLite, filepath.Join(dir, "events.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	eng := brain.NewEngine(store, "", "")
	r := router.New(store, "test/model")
	authN, err := auth.New(context.Background(), auth.Config{Mode: "none"})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	srv := &Server{
		Brain:    eng,
		Router:   r,
		CodeMode: codemode.NewEngine(eng, nil, nil),
		Auth:     authN,
		Broker:   NewBroker(),
		Version:  "v2-spine-test",
	}
	return srv, store, srv.Handler()
}

func TestV2SnapshotWatermarkAndState(t *testing.T) {
	_, store, handler := newEventsV2TestServer(t)
	ctx := context.Background()

	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}
	agent := &brain.Agent{ID: "agent-a", SpaceID: "space-a", Name: "fix-ci", Purpose: "build", Model: "test/model"}
	if err := store.CreateAgent(ctx, agent); err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}
	if err := store.OpenBlockedItem(ctx, &brain.BlockedItem{SpaceID: "space-a", AgentID: "agent-a", Title: "Need approval"}); err != nil {
		t.Fatalf("OpenBlockedItem: %v", err)
	}
	if err := store.UpsertPreview(ctx, &brain.Preview{AgentID: "agent-a", SpaceID: "space-a", Kind: "static", URL: "/preview/agent-a/"}); err != nil {
		t.Fatalf("UpsertPreview: %v", err)
	}
	if _, err := store.AppendOrderedEvent(ctx, brain.OrderedEventInput{
		SpaceID: "space-a", AgentID: "agent-a", Kind: brain.EventMsgUser, Data: json.RawMessage(`{"text":"hello"}`),
	}); err != nil {
		t.Fatalf("AppendOrderedEvent: %v", err)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/snapshot", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/snapshot status=%d body=%s", rec.Code, rec.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	for _, key := range []string{"watermark_seq", "spaces", "agents", "blocked", "previews", "usage"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("snapshot missing key %q: %s", key, rec.Body.String())
		}
	}
	var snap v2Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode typed snapshot: %v", err)
	}
	if snap.WatermarkSeq != 3 {
		t.Fatalf("watermark_seq = %d, want 3", snap.WatermarkSeq)
	}
	if len(snap.Spaces) != 1 || snap.Spaces[0].ID != "space-a" {
		t.Fatalf("unexpected spaces: %+v", snap.Spaces)
	}
	if len(snap.Agents) != 1 || snap.Agents[0].ID != "agent-a" {
		t.Fatalf("unexpected agents: %+v", snap.Agents)
	}
	if len(snap.Blocked) != 1 || snap.Blocked[0].Title != "Need approval" {
		t.Fatalf("unexpected blocked: %+v", snap.Blocked)
	}
	if len(snap.Previews) != 1 || snap.Previews[0].AgentID != "agent-a" {
		t.Fatalf("unexpected previews: %+v", snap.Previews)
	}
	if snap.Usage == nil {
		t.Fatal("snapshot usage must be a JSON object")
	}
	if strings.Contains(rec.Body.String(), `"blocked":null`) || strings.Contains(rec.Body.String(), `"previews":null`) {
		t.Fatalf("snapshot arrays must not be null: %s", rec.Body.String())
	}
}

type sseOrderedEvent struct {
	ID    string
	Event string
	Data  string
}

func openV2EventStream(t *testing.T, baseURL, query, lastEventID string) (context.CancelFunc, <-chan sseOrderedEvent, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/events"+query, nil)
	if err != nil {
		cancel()
		t.Fatalf("new stream request: %v", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("open stream: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		cancel()
		_ = resp.Body.Close()
		t.Fatalf("unexpected stream response status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	events := make(chan sseOrderedEvent, 32)
	errs := make(chan error, 1)
	go func() {
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		var id, event, data string
		flush := func() {
			if event == "" && data == "" {
				return
			}
			events <- sseOrderedEvent{ID: id, Event: event, Data: data}
			id, event, data = "", "", ""
		}
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case line == "":
				flush()
			case strings.HasPrefix(line, ":"):
			case strings.HasPrefix(line, "id:"):
				id = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
			case strings.HasPrefix(line, "event:"):
				event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				data = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
		if err := scanner.Err(); err != nil && ctx.Err() == nil {
			errs <- err
		}
	}()
	return cancel, events, errs
}

func readSSEEvent(t *testing.T, events <-chan sseOrderedEvent, errs <-chan error) sseOrderedEvent {
	t.Helper()
	select {
	case ev := <-events:
		return ev
	case err := <-errs:
		t.Fatalf("event stream error: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ordered SSE event")
	}
	return sseOrderedEvent{}
}

func TestV2EventsReplayAndLiveWakeupWithoutGaps(t *testing.T) {
	_, store, handler := newEventsV2TestServer(t)
	ts := httptest.NewServer(handler)
	defer ts.Close()
	ctx := context.Background()

	for i, kind := range []string{brain.EventSpaceCreated, brain.EventSpaceUpdated, brain.EventSpaceStage} {
		if _, err := store.AppendOrderedEvent(ctx, brain.OrderedEventInput{
			SpaceID: "space-a", Kind: kind, Data: json.RawMessage(`{"n":` + jsonNumber(i+1) + `}`),
		}); err != nil {
			t.Fatalf("append replay event %d: %v", i, err)
		}
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/events?after=bad", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid after status=%d, want 400", rec.Code)
	}

	cancel, events, errs := openV2EventStream(t, ts.URL, "?after=0", "")
	defer cancel()
	wantReplay := []struct {
		id, event, data string
	}{
		{"1", brain.EventSpaceCreated, `{"n":1}`},
		{"2", brain.EventSpaceUpdated, `{"n":2}`},
		{"3", brain.EventSpaceStage, `{"n":3}`},
	}
	for _, want := range wantReplay {
		got := readSSEEvent(t, events, errs)
		if got.ID != want.id || got.Event != want.event || got.Data != want.data {
			t.Fatalf("replay event = %+v, want %+v", got, want)
		}
	}

	// Live appends wake the stream and drain every committed event after the cursor.
	for i := 4; i <= 5; i++ {
		if _, err := store.AppendOrderedEvent(ctx, brain.OrderedEventInput{
			SpaceID: "space-a", AgentID: "agent-a", Kind: brain.EventAgentStep, Data: json.RawMessage(`{"n":` + jsonNumber(i) + `}`),
		}); err != nil {
			t.Fatalf("append live event %d: %v", i, err)
		}
	}
	for i := 4; i <= 5; i++ {
		got := readSSEEvent(t, events, errs)
		if got.ID != jsonNumber(i) || got.Event != brain.EventAgentStep || got.Data != `{"n":`+jsonNumber(i)+`}` {
			t.Fatalf("live event = %+v, want seq %d", got, i)
		}
	}

	// Last-Event-ID resumes from the committed cursor without reconnect gaps.
	cancel2, events2, errs2 := openV2EventStream(t, ts.URL, "", "3")
	defer cancel2()
	for i := 4; i <= 5; i++ {
		got := readSSEEvent(t, events2, errs2)
		if got.ID != jsonNumber(i) || got.Event != brain.EventAgentStep {
			t.Fatalf("resume event = %+v, want seq %d", got, i)
		}
	}
}

func jsonNumber(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestAgentsV2ListDetailAndSnapshotEnrichment(t *testing.T) {
	_, store, handler := newEventsV2TestServer(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAgent(ctx, &brain.Agent{ID: "run-fix", SpaceID: "space-a", Name: "fix-ci", Purpose: "build", Intent: "fix ci", Model: "test/model", Status: "running", StartedAt: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAgent(ctx, &brain.Agent{ID: "run-done", SpaceID: "space-a", Name: "preview-b", Purpose: "build", Intent: "preview build", Model: "test/model", Status: "succeeded", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRun(ctx, &brain.Run{ID: "run-fix", ProjectID: "space-a", Engine: "api", Status: "running", Model: "test/model", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRunStep(ctx, &brain.RunStep{RunID: "run-fix", ProjectID: "space-a", Seq: 1, StepName: "generate", Phase: "generate", Status: "done", Summary: "Wrote index.html"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertPreview(ctx, &brain.Preview{AgentID: "run-fix", SpaceID: "space-a", Kind: "static", URL: "/preview/run-fix/", ArtifactID: "artifact://shot-fix"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: "space-a", AgentID: "run-fix", Kind: brain.EventAgentStep, Data: json.RawMessage(`{"tool":"write_file"}`)}); err != nil {
		t.Fatal(err)
	}

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	var list struct {
		Agents []agentV2 `json:"agents"`
		Count  int       `json:"count"`
	}
	rec := get("/api/v1/agents?space_id=space-a")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /agents status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode agents: %v", err)
	}
	if list.Count != 2 || len(list.Agents) != 2 {
		t.Fatalf("agents list = %+v", list)
	}
	var fix *agentV2
	for i := range list.Agents {
		if list.Agents[i].ID == "run-fix" {
			fix = &list.Agents[i]
		}
	}
	if fix == nil || fix.Name != "fix-ci" || fix.PreviewURL != "/preview/run-fix/" ||
		fix.ScreenshotArtifactID != "artifact://shot-fix" || fix.LatestStepSummary != "Wrote index.html" {
		t.Fatalf("enriched agent = %+v", fix)
	}
	var filtered struct {
		Agents []agentV2 `json:"agents"`
	}
	rec = get("/api/v1/agents?space_id=space-a&status=running&limit=1")
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || len(filtered.Agents) != 1 || filtered.Agents[0].ID != "run-fix" {
		t.Fatalf("filtered agents status=%d body=%s", rec.Code, rec.Body.String())
	}

	var detail struct {
		Agent    agentV2              `json:"agent"`
		Events   []brain.OrderedEvent `json:"events"`
		Steps    []brain.RunStep      `json:"steps"`
		Previews []brain.Preview      `json:"previews"`
		Result   *brain.Run           `json:"result"`
	}
	rec = get("/api/v1/agents/fix-ci?space_id=space-a")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /agents/fix-ci status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode agent detail: %v", err)
	}
	if detail.Agent.ID != "run-fix" || len(detail.Events) != 2 || detail.Events[1].Kind != brain.EventAgentStep || len(detail.Steps) != 1 || len(detail.Previews) != 1 || detail.Result == nil || detail.Result.ID != "run-fix" {
		t.Fatalf("agent detail = %+v", detail)
	}
	rec = get("/api/v1/agents/run-fix")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"fix-ci"`) {
		t.Fatalf("GET /agents/run-fix status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := get("/api/v1/agents/missing-agent"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing agent status=%d body=%s", rec.Code, rec.Body.String())
	}

	var snap v2Snapshot
	rec = get("/api/v1/snapshot")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET snapshot status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if len(snap.Previews) != 1 || snap.Previews[0].URL != "/preview/run-fix/" || snap.Previews[0].ArtifactID != "artifact://shot-fix" {
		t.Fatalf("snapshot previews = %+v", snap.Previews)
	}
	var snapFix *agentV2
	for i := range snap.Agents {
		if snap.Agents[i].ID == "run-fix" {
			snapFix = &snap.Agents[i]
		}
	}
	if snapFix == nil || snapFix.Name != "fix-ci" || snapFix.PreviewURL != "/preview/run-fix/" ||
		snapFix.ScreenshotArtifactID != "artifact://shot-fix" || snapFix.LatestStepSummary != "Wrote index.html" {
		t.Fatalf("snapshot agent enrichment = %+v", snapFix)
	}
}

func TestAgentsV2SteerAndStop(t *testing.T) {
	_, store, handler := newEventsV2TestServer(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := store.CreateAgent(ctx, &brain.Agent{ID: "run-steer", SpaceID: "space-a", Name: "steer-me", Purpose: "build", Model: "test/model", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAgent(ctx, &brain.Agent{ID: "run-ended", SpaceID: "space-a", Name: "done-agent", Purpose: "build", Model: "test/model", Status: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRun(ctx, &brain.Run{ID: "run-steer", ProjectID: "space-a", Engine: "api", Status: "running", Model: "test/model", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRun(ctx, &brain.Run{ID: "run-ended", ProjectID: "space-a", Engine: "api", Status: "succeeded", Model: "test/model", StartedAt: now}); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/agents/steer-me/steer", bytes.NewBufferString(`{"message":"focus on tests","immediate":true}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("steer status=%d body=%s", rec.Code, rec.Body.String())
	}
	var steerResp struct {
		AgentID   string          `json:"agent_id"`
		Steer     *brain.RunSteer `json:"steer"`
		Immediate bool            `json:"immediate"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &steerResp); err != nil {
		t.Fatal(err)
	}
	if steerResp.AgentID != "run-steer" || steerResp.Steer == nil || steerResp.Steer.Message != "focus on tests" || !steerResp.Immediate {
		t.Fatalf("steer response = %+v", steerResp)
	}
	steers, err := store.ListRunSteers(ctx, "run-steer")
	if err != nil || len(steers) != 1 || steers[0].Message != "focus on tests" {
		t.Fatalf("queued steers = %+v, %v", steers, err)
	}
	events, err := store.ListEventsAfterSeq(ctx, 0, "", "run-steer", 0)
	if err != nil || len(events) != 1 || events[0].Kind != brain.EventAgentSteered || !strings.Contains(string(events[0].Data), "focus on tests") {
		t.Fatalf("agent.steered events = %+v, %v", events, err)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/agents/done-agent/steer", bytes.NewBufferString(`{"message":"too late"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("steer finished agent status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/agents/steer-me/steer", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("steer missing message status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/agents/steer-me/stop", bytes.NewBufferString(`{"reason":"changed mind"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("stop status=%d body=%s", rec.Code, rec.Body.String())
	}
	var stopResp struct {
		AgentID   string     `json:"agent_id"`
		Run       *brain.Run `json:"run"`
		Cancelled bool       `json:"cancelled"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &stopResp); err != nil {
		t.Fatal(err)
	}
	if stopResp.AgentID != "run-steer" || !stopResp.Cancelled || stopResp.Run == nil || stopResp.Run.Status != "cancelled" {
		t.Fatalf("stop response = %+v", stopResp)
	}
	run, err := store.GetRun(ctx, "run-steer")
	if err != nil || run.Status != "cancelled" {
		t.Fatalf("run after stop = %+v, %v", run, err)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/agents/missing-agent/stop", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("stop missing agent status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestBlockedAnswerV2ConflictAndClose(t *testing.T) {
	_, store, handler := newEventsV2TestServer(t)
	ctx := context.Background()
	item := &brain.BlockedItem{SpaceID: "space-a", AgentID: "run-1", Title: "Need a key", Resume: "verify deploy"}
	if err := store.OpenBlockedItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	post := func(id, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		var reader *bytes.Buffer
		if body == "" {
			reader = bytes.NewBuffer(nil)
		} else {
			reader = bytes.NewBufferString(body)
		}
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/blocked/"+id+"/answer", reader))
		return rec
	}
	rec := post(item.ID, `{"answer":"ship it"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("answer status=%d body=%s", rec.Code, rec.Body.String())
	}
	var closed brain.BlockedItem
	if err := json.Unmarshal(rec.Body.Bytes(), &closed); err != nil {
		t.Fatal(err)
	}
	if closed.ID != item.ID || closed.ClosedAt == nil || strings.TrimSpace(string(closed.AnswerJSON)) != `"ship it"` {
		t.Fatalf("closed blocked item = %+v answer=%s", closed, closed.AnswerJSON)
	}
	if rec := post(item.ID, `{"answer":"again"}`); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate answer status=%d body=%s, want 409", rec.Code, rec.Body.String())
	}
	if rec := post("missing-blocked", `{"answer":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing blocked status=%d body=%s, want 404", rec.Code, rec.Body.String())
	}
	if rec := post(item.ID, `{not-json`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid answer status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

func TestV2EventsLastEventIDOverridesStaleAfterQuery(t *testing.T) {
	_, store, handler := newEventsV2TestServer(t)
	ts := httptest.NewServer(handler)
	defer ts.Close()
	ctx := context.Background()
	for i := 1; i <= 5; i++ {
		if _, err := store.AppendOrderedEvent(ctx, brain.OrderedEventInput{
			SpaceID: "space-a", Kind: brain.EventSpaceUpdated, Data: json.RawMessage(`{"n":` + jsonNumber(i) + `}`),
		}); err != nil {
			t.Fatalf("append event %d: %v", i, err)
		}
	}
	cancel, events, errs := openV2EventStream(t, ts.URL, "?after=1", "3")
	defer cancel()
	for _, want := range []string{"4", "5"} {
		got := readSSEEvent(t, events, errs)
		if got.ID != want || got.Event != brain.EventSpaceUpdated {
			t.Fatalf("resumed event = %+v, want seq %s strictly after Last-Event-ID 3", got, want)
		}
	}
}
