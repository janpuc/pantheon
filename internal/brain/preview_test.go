package brain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestExpireStalePreviewsEmitsEventsAndDestroysSandbox(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	past := time.Now().UTC().Add(-time.Minute)
	future := time.Now().UTC().Add(time.Hour)

	stale := &Preview{
		AgentID: "agent-dyn", SpaceID: "space-a", Kind: "dynamic", URL: "/preview/agent-dyn/",
		TargetURL: "http://localhost:9000", SandboxJSON: json.RawMessage(`{"pod_name":"pod-a","driver":"agent-sandbox"}`), ExpiresAt: &past,
	}
	if err := s.UpsertPreview(ctx, stale); err != nil {
		t.Fatalf("UpsertPreview stale: %v", err)
	}
	static := &Preview{AgentID: "agent-static", SpaceID: "space-a", Kind: "static", URL: "/preview/agent-static/", BlobHash: "hash-a"}
	if err := s.UpsertPreview(ctx, static); err != nil {
		t.Fatalf("UpsertPreview static: %v", err)
	}
	fresh := &Preview{AgentID: "agent-fresh", SpaceID: "space-a", Kind: "dynamic", URL: "/preview/agent-fresh/", ExpiresAt: &future}
	if err := s.UpsertPreview(ctx, fresh); err != nil {
		t.Fatalf("UpsertPreview fresh: %v", err)
	}

	var destroyed []string
	expired, err := s.ExpireStalePreviews(ctx, func(_ context.Context, raw json.RawMessage) error {
		destroyed = append(destroyed, string(raw))
		return nil
	})
	if err != nil {
		t.Fatalf("ExpireStalePreviews: %v", err)
	}
	if len(expired) != 1 || expired[0].ID != stale.ID || expired[0].Status != "expired" {
		t.Fatalf("expired = %+v, want stale preview %s", expired, stale.ID)
	}
	if len(destroyed) != 1 || !strings.Contains(destroyed[0], "pod-a") {
		t.Fatalf("destroyed sandbox handles = %v, want one pod-a handle", destroyed)
	}
	active, err := s.ListPreviews(ctx, "space-a")
	if err != nil || len(active) != 2 {
		t.Fatalf("active previews = %+v, %v, want 2", active, err)
	}
	events, err := s.ListEventsAfterSeq(ctx, 0, "space-a", "", 0)
	if err != nil || len(events) == 0 {
		t.Fatalf("ListEventsAfterSeq = %+v, %v", events, err)
	}
	last := events[len(events)-1]
	if last.Kind != EventPreviewExpired || last.Seq != 4 {
		t.Fatalf("last event = %+v, want preview.expired at seq 4", last)
	}
	var eventPreview Preview
	if err := json.Unmarshal(last.Data, &eventPreview); err != nil || eventPreview.ID != stale.ID || eventPreview.Status != "expired" {
		t.Fatalf("preview.expired data = %s, %v", last.Data, err)
	}
	expired, err = s.ExpireStalePreviews(ctx, nil)
	if err != nil || len(expired) != 0 {
		t.Fatalf("second ExpireStalePreviews = %+v, %v, want none", expired, err)
	}
}

func TestPreviewLookupTouchAndResponseFlag(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	p := &Preview{AgentID: "agent-dyn", SpaceID: "space-a", Kind: "dynamic", URL: "/preview/agent-dyn/", TargetURL: "http://localhost:9000"}
	if err := s.UpsertPreview(ctx, p); err != nil {
		t.Fatalf("UpsertPreview: %v", err)
	}
	byAgent, err := s.GetPreview(ctx, "agent-dyn")
	if err != nil || byAgent.ID != p.ID || !byAgent.IsActive(time.Now().UTC()) {
		t.Fatalf("GetPreview(agent) = %+v, %v", byAgent, err)
	}
	if err := s.TouchPreview(ctx, p.ID, DefaultPreviewTTL); err != nil {
		t.Fatalf("TouchPreview: %v", err)
	}
	touched, err := s.GetPreviewByID(ctx, p.ID)
	if err != nil || touched.ExpiresAt == nil {
		t.Fatalf("touched preview = %+v, %v", touched, err)
	}
	remaining := time.Until(*touched.ExpiresAt)
	if remaining < DefaultPreviewTTL-time.Minute || remaining > DefaultPreviewTTL+time.Minute {
		t.Fatalf("touch TTL remaining = %s, want about %s", remaining, DefaultPreviewTTL)
	}
	past := time.Now().UTC().Add(-time.Minute)
	p.ExpiresAt = &past
	if err := s.UpsertPreview(ctx, p); err != nil {
		t.Fatalf("expire via upsert: %v", err)
	}
	expired, err := s.GetPreview(ctx, "agent-dyn")
	if err != nil || expired.ID != p.ID || expired.IsActive(time.Now().UTC()) {
		t.Fatalf("GetPreview(expired) = %+v, %v", expired, err)
	}
	p.Status = "expired"
	p.ExpiresAt = nil
	if err := s.UpsertPreview(ctx, p); err != nil {
		t.Fatalf("mark expired: %v", err)
	}
	got, err := s.GetPreview(ctx, p.ID)
	if err != nil || got.IsActive(time.Now().UTC()) {
		t.Fatalf("explicitly expired preview = %+v, %v", got, err)
	}
}

func TestPreviewSchemaMigrationAddsColumns(t *testing.T) {
	s := newSpineTestStore(t)
	ctx := context.Background()
	if s.Driver() == DriverPostgres {
		t.Skip("SQLite schema introspection")
	}
	var cols int
	if err := s.queryRow(ctx, `SELECT COUNT(*) FROM pragma_table_info('previews') WHERE name IN ('blob_hash', 'target_url', 'sandbox_json')`).Scan(&cols); err != nil || cols != 3 {
		t.Fatalf("preview new columns = %d, %v, want 3", cols, err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
}
