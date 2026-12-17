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
