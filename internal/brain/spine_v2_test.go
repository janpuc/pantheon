package brain

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func newSpineTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := OpenStore(context.Background(), DriverSQLite, filepath.Join(dir, "spine.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestOrderedEventsMonotonicNoGapsUnderConcurrency(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()

	const writers, perWriter = 8, 25
	total := writers * perWriter
	var wg sync.WaitGroup
	seqs := make(chan int64, total)
	errs := make(chan error, total)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				ev, err := s.AppendOrderedEvent(ctx, OrderedEventInput{
					SpaceID: "space-a",
					AgentID: "agent-a",
					Kind:    EventAgentStep,
					Data:    json.RawMessage(`{"writer":` + strconv.Itoa(w) + `}`),
				})
				if err != nil {
					errs <- err
					return
				}
				seqs <- ev.Seq
			}
		}(w)
	}
	wg.Wait()
	close(seqs)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent append failed: %v", err)
	}

	seen := make(map[int64]bool, total)
	for seq := range seqs {
		if seq <= 0 || seen[seq] {
			t.Fatalf("invalid or duplicate seq %d", seq)
		}
		seen[seq] = true
	}
	if len(seen) != total {
		t.Fatalf("got %d unique seqs, want %d", len(seen), total)
	}
	for i := int64(1); i <= int64(total); i++ {
		if !seen[i] {
			t.Fatalf("gap in ordered event seq at %d", i)
		}
	}

	watermark, err := s.CurrentEventWatermark(ctx)
	if err != nil || watermark != int64(total) {
		t.Fatalf("CurrentEventWatermark = %d, %v, want %d", watermark, err, total)
	}
	events, err := s.ListEventsAfterSeq(ctx, 0, "", "", 0)
	if err != nil || len(events) != total {
		t.Fatalf("ListEventsAfterSeq = %d events, %v, want %d", len(events), err, total)
	}
	for i, ev := range events {
		if ev.Seq != int64(i+1) {
			t.Fatalf("event[%d].Seq = %d, want %d", i, ev.Seq, i+1)
		}
	}
	after, err := s.ListEventsAfterSeq(ctx, 17, "", "", 10)
	if err != nil || len(after) != 10 || after[0].Seq != 18 {
		t.Fatalf("ListEventsAfterSeq after 17 = %+v, %v", after, err)
	}
	if _, err := s.AppendOrderedEvent(ctx, OrderedEventInput{Kind: "not.a.kind"}); err == nil {
		t.Fatal("expected invalid v2 event kind rejection")
	}
}

func TestOrderedEventsRejectLiveOnlyAgentDelta(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	const want = "live streaming only"
	if _, err := s.AppendOrderedEvent(ctx, OrderedEventInput{SpaceID: "space-a", AgentID: "agent-a", Kind: EventAgentDelta}); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("AppendOrderedEvent(agent.delta) = %v, want an explicit live-only rejection", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.AppendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: "space-a", AgentID: "agent-a", Kind: EventAgentDelta}); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("AppendOrderedEventTx(agent.delta) = %v, want an explicit live-only rejection", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if watermark, err := s.CurrentEventWatermark(ctx); err != nil || watermark != 0 {
		t.Fatalf("agent.delta changed the event watermark: %d, %v", watermark, err)
	}
}

func TestAgentLeasesFenceStaleWorkers(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()

	ag := &Agent{SpaceID: "space-a", Name: "fix-ci", Purpose: "build", Intent: "fix tests", Model: "test/model"}
	if err := s.CreateAgent(ctx, ag); err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}
	first, err := s.AcquireAgentLease(ctx, ag.ID, "worker-a", time.Minute)
	if err != nil {
		t.Fatalf("AcquireAgentLease: %v", err)
	}
	if first.LeaseEpoch != 1 || first.LeaseOwner != "worker-a" || first.LeaseUntil == nil {
		t.Fatalf("unexpected first lease: %+v", first)
	}
	if err := s.RenewAgentLease(ctx, ag.ID, "worker-a", first.LeaseEpoch, time.Minute); err != nil {
		t.Fatalf("RenewAgentLease: %v", err)
	}
	if err := s.RenewAgentLease(ctx, ag.ID, "worker-b", first.LeaseEpoch, time.Minute); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("renew with wrong owner = %v, want ErrLeaseLost", err)
	}
	if err := s.RenewAgentLease(ctx, ag.ID, "worker-a", first.LeaseEpoch+1, time.Minute); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("renew with wrong epoch = %v, want ErrLeaseLost", err)
	}
	if err := s.UpdateAgentCheckpoint(ctx, ag.ID, first.LeaseEpoch, "refs/pantheon/agents/a"); err != nil {
		t.Fatalf("UpdateAgentCheckpoint: %v", err)
	}
	if err := s.UpdateAgentCheckpoint(ctx, ag.ID, 99, "bad"); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("checkpoint with wrong epoch = %v, want ErrLeaseLost", err)
	}

	call := &ToolCall{AgentID: ag.ID, LeaseEpoch: first.LeaseEpoch, Tool: "read_file", Effect: ToolEffectRead, ArgsJSON: json.RawMessage(`{"path":"a.go"}`)}
	if err := s.RecordToolCallIntent(ctx, call); err != nil {
		t.Fatalf("RecordToolCallIntent: %v", err)
	}
	if call.Seq != 1 {
		t.Fatalf("auto tool call seq = %d, want 1", call.Seq)
	}
	if err := s.CompleteToolCall(ctx, ag.ID, call.Seq, first.LeaseEpoch, ToolCallStatusDone, json.RawMessage(`{"ok":true}`)); err != nil {
		t.Fatalf("CompleteToolCall: %v", err)
	}

	second, err := s.AcquireAgentLease(ctx, ag.ID, "worker-b", time.Minute)
	if err != nil {
		t.Fatalf("second AcquireAgentLease: %v", err)
	}
	if second.LeaseEpoch != first.LeaseEpoch+1 || second.LeaseOwner != "worker-b" {
		t.Fatalf("unexpected second lease: %+v", second)
	}
	staleCall := &ToolCall{AgentID: ag.ID, LeaseEpoch: first.LeaseEpoch, Tool: "shell", Effect: ToolEffectWorkspace}
	if err := s.RecordToolCallIntent(ctx, staleCall); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale RecordToolCallIntent = %v, want ErrLeaseLost", err)
	}
	if err := s.CompleteToolCall(ctx, ag.ID, call.Seq, first.LeaseEpoch, ToolCallStatusDone, json.RawMessage(`{}`)); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale CompleteToolCall = %v, want ErrLeaseLost", err)
	}
	if err := s.UpdateAgentCheckpoint(ctx, ag.ID, first.LeaseEpoch, "stale"); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale UpdateAgentCheckpoint = %v, want ErrLeaseLost", err)
	}
	if err := s.RenewAgentLease(ctx, ag.ID, "worker-a", first.LeaseEpoch, time.Minute); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale RenewAgentLease = %v, want ErrLeaseLost", err)
	}

	freshCall := &ToolCall{AgentID: ag.ID, LeaseEpoch: second.LeaseEpoch, Tool: "edit_file", Effect: ToolEffectWorkspace}
	if err := s.RecordToolCallIntent(ctx, freshCall); err != nil {
		t.Fatalf("fresh RecordToolCallIntent: %v", err)
	}
	if err := s.CompleteToolCall(ctx, ag.ID, freshCall.Seq, second.LeaseEpoch, ToolCallStatusDone, json.RawMessage(`{"written":true}`)); err != nil {
		t.Fatalf("fresh CompleteToolCall: %v", err)
	}
}

func TestReclaimExpiredLeaseMarksExternalAmbiguousOnly(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()

	ag := &Agent{SpaceID: "space-a", Name: "cook", Purpose: "cook", Model: "test/model"}
	if err := s.CreateAgent(ctx, ag); err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}
	lease, err := s.AcquireAgentLease(ctx, ag.ID, "worker-a", time.Minute)
	if err != nil {
		t.Fatalf("AcquireAgentLease: %v", err)
	}
	calls := []*ToolCall{
		{AgentID: ag.ID, LeaseEpoch: lease.LeaseEpoch, Tool: "read_file", Effect: ToolEffectRead},
		{AgentID: ag.ID, LeaseEpoch: lease.LeaseEpoch, Tool: "edit_file", Effect: ToolEffectWorkspace},
		{AgentID: ag.ID, LeaseEpoch: lease.LeaseEpoch, Tool: "http_post", Effect: ToolEffectExternal},
	}
	for _, tc := range calls {
		if err := s.RecordToolCallIntent(ctx, tc); err != nil {
			t.Fatalf("RecordToolCallIntent %s: %v", tc.Tool, err)
		}
	}
	// Make the lease expired deterministically.
	if err := s.execErr(ctx, `UPDATE agents SET lease_until = ? WHERE id = ?`, time.Now().UTC().Add(-time.Minute), ag.ID); err != nil {
		t.Fatalf("expire lease: %v", err)
	}

	reclaimed, ambiguous, err := s.ReclaimExpiredLeases(ctx, "reaper", time.Minute)
	if err != nil {
		t.Fatalf("ReclaimExpiredLeases: %v", err)
	}
	if len(reclaimed) != 1 || reclaimed[0].ID != ag.ID || reclaimed[0].LeaseOwner != "reaper" || reclaimed[0].LeaseEpoch != lease.LeaseEpoch+1 {
		t.Fatalf("unexpected reclaimed agents: %+v", reclaimed)
	}
	if len(ambiguous) != 1 || ambiguous[0].Tool != "http_post" || ambiguous[0].Status != ToolCallStatusAmbiguous {
		t.Fatalf("unexpected ambiguous calls: %+v", ambiguous)
	}
	rows, err := s.query(ctx, `SELECT `+toolCallCols+` FROM tool_calls WHERE agent_id = ? ORDER BY seq ASC`, ag.ID)
	stored, err := scanAll(rows, err, scanToolCall)
	if err != nil {
		t.Fatalf("list tool calls: %v", err)
	}
	if len(stored) != 3 {
		t.Fatalf("stored calls = %d, want 3", len(stored))
	}
	if stored[0].Status != ToolCallStatusIntent || stored[1].Status != ToolCallStatusIntent || stored[2].Status != ToolCallStatusAmbiguous {
		t.Fatalf("unexpected tool call statuses after reclaim: %+v", stored)
	}

	// The stale owner can no longer write tool calls or checkpoints.
	stale := &ToolCall{AgentID: ag.ID, LeaseEpoch: lease.LeaseEpoch, Tool: "shell", Effect: ToolEffectWorkspace}
	if err := s.RecordToolCallIntent(ctx, stale); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale call after reclaim = %v, want ErrLeaseLost", err)
	}
	if err := s.UpdateAgentCheckpoint(ctx, ag.ID, lease.LeaseEpoch, "stale"); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale checkpoint after reclaim = %v, want ErrLeaseLost", err)
	}
	// The reclaimed owner can rerun read and workspace tools.
	rerun := &ToolCall{AgentID: ag.ID, LeaseEpoch: reclaimed[0].LeaseEpoch, Tool: "edit_file", Effect: ToolEffectWorkspace}
	if err := s.RecordToolCallIntent(ctx, rerun); err != nil {
		t.Fatalf("reclaimed owner RecordToolCallIntent: %v", err)
	}
	if err := s.CompleteToolCall(ctx, ag.ID, rerun.Seq, reclaimed[0].LeaseEpoch, ToolCallStatusDone, json.RawMessage(`{"ok":true}`)); err != nil {
		t.Fatalf("reclaimed owner CompleteToolCall: %v", err)
	}
}

func TestBlockedItemsAndPreviewsEmitOrderedEvents(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()

	item := &BlockedItem{SpaceID: "space-a", AgentID: "agent-a", Title: "Need a key", Resume: "verify deploy"}
	if err := s.OpenBlockedItem(ctx, item); err != nil {
		t.Fatalf("OpenBlockedItem: %v", err)
	}
	open, err := s.ListOpenBlockedItems(ctx, "space-a")
	if err != nil || len(open) != 1 || open[0].ID != item.ID {
		t.Fatalf("ListOpenBlockedItems = %+v, %v", open, err)
	}
	if err := s.CloseBlockedItem(ctx, item.ID, json.RawMessage(`{"answer":"yes"}`)); err != nil {
		t.Fatalf("CloseBlockedItem: %v", err)
	}
	if err := s.CloseBlockedItem(ctx, item.ID, nil); !errors.Is(err, ErrBlockedAlreadyClosed) {
		t.Fatalf("second CloseBlockedItem = %v, want ErrBlockedAlreadyClosed", err)
	}
	open, err = s.ListOpenBlockedItems(ctx, "space-a")
	if err != nil || len(open) != 0 {
		t.Fatalf("open blocked after close = %+v, %v", open, err)
	}

	p := &Preview{AgentID: "agent-a", SpaceID: "space-a", Kind: "static", URL: "/preview/agent-a/", ArtifactID: "art-1"}
	if err := s.UpsertPreview(ctx, p); err != nil {
		t.Fatalf("UpsertPreview create: %v", err)
	}
	p.URL = "/preview/agent-a/index.html"
	if err := s.UpsertPreview(ctx, p); err != nil {
		t.Fatalf("UpsertPreview update: %v", err)
	}
	list, err := s.ListPreviews(ctx, "space-a")
	if err != nil || len(list) != 1 || list[0].URL != p.URL {
		t.Fatalf("ListPreviews = %+v, %v", list, err)
	}
	expired := time.Now().UTC().Add(-time.Minute)
	if err := s.execErr(ctx, `UPDATE previews SET expires_at = ? WHERE id = ?`, expired, p.ID); err != nil {
		t.Fatalf("expire preview: %v", err)
	}
	list, err = s.ListPreviews(ctx, "space-a")
	if err != nil || len(list) != 0 {
		t.Fatalf("expired preview still active: %+v, %v", list, err)
	}

	events, err := s.ListEventsAfterSeq(ctx, 0, "space-a", "", 0)
	if err != nil {
		t.Fatalf("ListEventsAfterSeq: %v", err)
	}
	wantKinds := []string{EventBlockedOpened, EventBlockedClosed, EventPreviewReady, EventPreviewUpdated}
	if len(events) != len(wantKinds) {
		t.Fatalf("ordered events = %d, want %d: %+v", len(events), len(wantKinds), events)
	}
	for i, want := range wantKinds {
		if events[i].Seq != int64(i+1) || events[i].Kind != want {
			t.Fatalf("event[%d] = seq %d kind %q, want seq %d kind %q", i, events[i].Seq, events[i].Kind, i+1, want)
		}
	}
	var closed BlockedItem
	if err := json.Unmarshal(events[1].Data, &closed); err != nil || closed.ClosedAt == nil {
		t.Fatalf("blocked closed event data invalid: %s, %v", events[1].Data, err)
	}
}

func TestSpineTablesExist(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	if s.Driver() == DriverPostgres {
		t.Skip("SQLite schema introspection")
	}
	for _, table := range []string{"agents", "tool_calls", "previews", "blocked_items", "checked_rules", "watchers", "incidents"} {
		var name string
		if err := s.queryRow(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&name); err != nil {
			t.Fatalf("missing v2 table %q: %v", table, err)
		}
	}
	// Re-running migrate is idempotent for additive event columns and indexes.
	if err := s.migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	var cols int
	if err := s.queryRow(ctx, `SELECT COUNT(*) FROM pragma_table_info('events') WHERE name IN ('seq', 'agent_id', 'data')`).Scan(&cols); err != nil || cols != 3 {
		t.Fatalf("events v2 columns = %d, %v, want 3", cols, err)
	}
}

func TestOrderedEventLargePayloadNotifyWakeupIsCompact(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	large := `{"blob":"` + strings.Repeat("x", 16<<10) + `"}`
	ev, err := s.AppendOrderedEvent(ctx, OrderedEventInput{
		SpaceID: "space-a", AgentID: "agent-a", Kind: EventMsgAgent, Data: json.RawMessage(large),
	})
	if err != nil {
		t.Fatalf("AppendOrderedEvent with 16 KiB payload: %v", err)
	}
	if ev.Seq != 1 || len(ev.Data) < 16<<10 {
		t.Fatalf("large ordered event = seq %d data bytes %d", ev.Seq, len(ev.Data))
	}
	wakeup, err := orderedEventWakeupPayload(ev)
	if err != nil {
		t.Fatalf("orderedEventWakeupPayload: %v", err)
	}
	if len(wakeup) >= 256 {
		t.Fatalf("notify wakeup payload is %d bytes, want under 256", len(wakeup))
	}
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(wakeup, &shape); err != nil {
		t.Fatalf("decode wakeup payload: %v", err)
	}
	if len(shape) != 2 || shape["seq"] == nil || shape["kind"] == nil {
		t.Fatalf("wakeup payload must contain only seq and kind: %s", wakeup)
	}
}

func TestOrderedEventSeqNeverRegressesAfterTailDelete(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	for i, space := range []string{"space-a", "space-a", "space-tail"} {
		ev, err := s.AppendOrderedEvent(ctx, OrderedEventInput{
			SpaceID: space, Kind: EventSpaceUpdated, Data: json.RawMessage(`{"n":` + strconv.Itoa(i+1) + `}`),
		})
		if err != nil {
			t.Fatalf("append event %d: %v", i+1, err)
		}
		if ev.Seq != int64(i+1) {
			t.Fatalf("event %d seq = %d, want %d", i+1, ev.Seq, i+1)
		}
	}
	if err := s.UpsertProject(ctx, &Project{ID: "space-tail", Name: "Tail"}); err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}
	if err := s.DeleteProject(ctx, "space-tail"); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if watermark, err := s.CurrentEventWatermark(ctx); err != nil || watermark != 3 {
		t.Fatalf("watermark after tail delete = %d, %v, want durable 3", watermark, err)
	}
	next, err := s.AppendOrderedEvent(ctx, OrderedEventInput{
		SpaceID: "space-a", Kind: EventSpaceUpdated, Data: json.RawMessage(`{"n":4}`),
	})
	if err != nil {
		t.Fatalf("append after tail delete: %v", err)
	}
	if next.Seq != 4 {
		t.Fatalf("new event seq after tail delete = %d, want 4", next.Seq)
	}
	if watermark, err := s.CurrentEventWatermark(ctx); err != nil || watermark != 4 {
		t.Fatalf("watermark after new event = %d, %v, want 4", watermark, err)
	}
	state, err := s.ReadV2State(ctx)
	if err != nil || state.WatermarkSeq != 4 {
		t.Fatalf("ReadV2State watermark = %d, %v, want 4", state.WatermarkSeq, err)
	}
}

func TestCloseBlockedItemConcurrentEmitsSingleEvent(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	item := &BlockedItem{SpaceID: "space-a", AgentID: "agent-a", Title: "Race close"}
	if err := s.OpenBlockedItem(ctx, item); err != nil {
		t.Fatalf("OpenBlockedItem: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.CloseBlockedItem(ctx, item.ID, json.RawMessage(`{"answer":"yes"}`))
		}()
	}
	wg.Wait()
	close(errs)
	successes, alreadyClosed := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrBlockedAlreadyClosed):
			alreadyClosed++
		default:
			t.Fatalf("unexpected CloseBlockedItem error: %v", err)
		}
	}
	if successes != 1 || alreadyClosed != 1 {
		t.Fatalf("concurrent closes = %d success, %d already closed, want 1 and 1", successes, alreadyClosed)
	}
	events, err := s.ListEventsAfterSeq(ctx, 0, "space-a", "agent-a", 0)
	if err != nil {
		t.Fatalf("ListEventsAfterSeq: %v", err)
	}
	closedEvents := 0
	for _, ev := range events {
		if ev.Kind == EventBlockedClosed {
			closedEvents++
		}
	}
	if closedEvents != 1 {
		t.Fatalf("blocked.closed events = %d, want exactly 1", closedEvents)
	}
}

func TestReclaimExpiredLeasesDoesNotStealRenewedLease(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	ag := &Agent{SpaceID: "space-a", Name: "cook", Purpose: "cook", Model: "test/model"}
	if err := s.CreateAgent(ctx, ag); err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}
	lease, err := s.AcquireAgentLease(ctx, ag.ID, "worker-a", 20*time.Millisecond)
	if err != nil {
		t.Fatalf("AcquireAgentLease: %v", err)
	}
	time.Sleep(40 * time.Millisecond)
	if err := s.RenewAgentLease(ctx, ag.ID, "worker-a", lease.LeaseEpoch, time.Minute); err != nil {
		t.Fatalf("RenewAgentLease before reclaim: %v", err)
	}
	reclaimed, ambiguous, err := s.ReclaimExpiredLeases(ctx, "reaper", time.Minute)
	if err != nil {
		t.Fatalf("ReclaimExpiredLeases: %v", err)
	}
	if len(reclaimed) != 0 || len(ambiguous) != 0 {
		t.Fatalf("reclaimer stole a renewed lease: reclaimed=%+v ambiguous=%+v", reclaimed, ambiguous)
	}
	current, err := s.GetAgent(ctx, ag.ID)
	if err != nil || current.LeaseOwner != "worker-a" || current.LeaseEpoch != lease.LeaseEpoch {
		t.Fatalf("renewed agent changed: %+v, %v", current, err)
	}
	if current.LeaseUntil == nil || !current.LeaseUntil.After(time.Now().UTC()) {
		t.Fatalf("renewed lease_until was not preserved: %+v", current.LeaseUntil)
	}
}

func TestFinishAgentFencesStaleEpochAndCommitsEventAtomically(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	ag := &Agent{SpaceID: "space-a", Name: "fix-ci", Purpose: "build"}
	if err := s.CreateAgent(ctx, ag); err != nil {
		t.Fatalf("CreateAgent: %v", err)
	}
	lease, err := s.AcquireAgentLease(ctx, ag.ID, "worker-a", time.Minute)
	if err != nil {
		t.Fatalf("AcquireAgentLease: %v", err)
	}
	event := OrderedEventInput{
		SpaceID: "space-a", AgentID: ag.ID, RunID: ag.ID, Kind: EventAgentFinished,
		Data: json.RawMessage(`{"status":"succeeded"}`),
	}
	if err := s.FinishAgent(ctx, ag.ID, lease.LeaseEpoch+1, "succeeded", "res-1", event); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("FinishAgent with stale epoch = %v, want ErrLeaseLost", err)
	}
	if events, err := s.ListEventsAfterSeq(ctx, 0, "space-a", ag.ID, 0); err != nil || len(events) != 0 {
		t.Fatalf("stale FinishAgent emitted events: %+v, %v", events, err)
	}
	badEvent := event
	badEvent.Kind = EventAgentDelta
	if err := s.FinishAgent(ctx, ag.ID, lease.LeaseEpoch, "succeeded", "res-1", badEvent); err == nil {
		t.Fatal("FinishAgent should roll back when the event cannot be appended")
	}
	current, err := s.GetAgent(ctx, ag.ID)
	if err != nil || current.Status != "running" || current.ResultID != "" || current.FinishedAt != nil {
		t.Fatalf("failed event append did not roll back agent update: %+v, %v", current, err)
	}
	if err := s.FinishAgent(ctx, ag.ID, lease.LeaseEpoch, "succeeded", "res-1", event); err != nil {
		t.Fatalf("FinishAgent: %v", err)
	}
	current, err = s.GetAgent(ctx, ag.ID)
	if err != nil || current.Status != "succeeded" || current.ResultID != "res-1" || current.FinishedAt == nil || current.LeaseUntil != nil {
		t.Fatalf("finished agent = %+v, %v", current, err)
	}
	events, err := s.ListEventsAfterSeq(ctx, 0, "space-a", ag.ID, 0)
	if err != nil || len(events) != 1 || events[0].Kind != EventAgentFinished || events[0].Seq != 1 {
		t.Fatalf("finished agent events = %+v, %v", events, err)
	}
}

func TestReconcileStaleRunsSkipsActiveLeaseAndRecentSteps(t *testing.T) {
	ctx := context.Background()
	s := newSpineTestStore(t)
	oldStart := time.Now().UTC().Add(-30 * time.Minute)
	if err := s.UpsertProject(ctx, &Project{ID: "p1", Name: "P1", Stage: StageLive}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRun(ctx, &Run{ID: "run-leased", ProjectID: "p1", Status: "running", StartedAt: oldStart}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAgent(ctx, &Agent{ID: "run-leased", SpaceID: "p1", Name: "active", Purpose: "build", Intent: "work", Status: "running", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcquireAgentLease(ctx, "run-leased", "owner-1", 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRun(ctx, &Run{ID: "run-stepped", ProjectID: "p1", Status: "running", StartedAt: oldStart}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRunStep(ctx, &RunStep{ID: "run-stepped:1", RunID: "run-stepped", ProjectID: "p1", Seq: 1, StepName: "s1", Phase: "tool", Status: "done", StartedAt: time.Now().UTC().Add(-2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRun(ctx, &Run{ID: "run-dead", ProjectID: "p1", Status: "running", StartedAt: oldStart}); err != nil {
		t.Fatal(err)
	}
	n, err := s.ReconcileStaleRuns(ctx, 20*time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("ReconcileStaleRuns = %d, %v, want 1", n, err)
	}
	for id, want := range map[string]string{"run-leased": "running", "run-stepped": "running", "run-dead": "timed_out"} {
		r, err := s.GetRun(ctx, id)
		if err != nil || r.Status != want {
			t.Fatalf("run %s status = %q (%v), want %q", id, r.Status, err, want)
		}
	}
}
