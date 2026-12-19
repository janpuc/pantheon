//go:build e2e

package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/modelinfo"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/usage"
)

func statusJSON(t *testing.T, h http.Handler, query string) (map[string]json.RawMessage, time.Duration) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/status"+query, nil)
	start := time.Now()
	h.ServeHTTP(rec, req)
	elapsed := time.Since(start)
	var got map[string]json.RawMessage
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("bad status response %d: %s", rec.Code, rec.Body.String())
	}
	return got, elapsed
}

func TestStatusSnapshotDoesNotWaitForSlowProbes(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var started = make(chan struct{}, 2)
	slow := func(ctx context.Context) {
		started <- struct{}{}
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
		}
	}
	srv.startStatusRefresh(ctx, statusProbes{
		buildkit: func(ctx context.Context) runtime.BuildKitStatus {
			slow(ctx)
			return runtime.BuildKitStatus{Enabled: true, Reachable: true}
		},
		runner: func(ctx context.Context) engine.SubRunnerStatus {
			slow(ctx)
			return engine.SubRunnerStatus{Enabled: true, Reachable: true}
		},
	})
	for range 2 {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("probes did not start independently")
		}
	}
	first, cold := statusJSON(t, h, "")
	if cold >= 50*time.Millisecond || string(first["warming"]) != "true" {
		t.Fatalf("cold request took %v, warming=%s", cold, first["warming"])
	}
	deadline := time.Now().Add(4 * time.Second)
	var warm map[string]json.RawMessage
	for time.Now().Before(deadline) {
		result, latency := statusJSON(t, h, "")
		if latency >= 50*time.Millisecond {
			t.Fatalf("status blocked for %v", latency)
		}
		if string(result["warming"]) == "false" {
			warm = result
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if warm == nil || !strings.Contains(string(warm["subscription_runner"]), `"reachable":true`) || len(warm["generated_at"]) == 0 || len(warm["stale_ms"]) == 0 {
		t.Fatalf("snapshot did not warm: %+v", warm)
	}
	t.Logf("first response %s with both probes still pending", cold)
}

func TestStatusAttentionAndQuotaPulseUsesLiveForgeChanges(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store := srv.Brain.Store
	if err := store.UpsertProject(ctx, &brain.Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	sub := srv.Realtime().Subscribe()
	defer srv.Realtime().Unsubscribe(sub)
	srv.StartStatusRefresh(ctx)
	for i, status := range []brain.ForgeChangeStatus{brain.ForgeStatusGate, brain.ForgeStatusConflict, brain.ForgeStatusForging, brain.ForgeStatusReady, brain.ForgeStatusAbandoned} {
		id := fmt.Sprintf("change-%d", i)
		if err := store.UpsertRun(ctx, &brain.Run{ID: id, ProjectID: "demo", Status: "running"}); err != nil {
			t.Fatal(err)
		}
		ch := &brain.ForgeChange{ID: id, RunID: id, SpaceID: "demo", Status: status, CreatedAt: time.Unix(int64(i)+1, 0).UTC()}
		if status == brain.ForgeStatusAbandoned {
			ch.Status = brain.ForgeStatusForging
		}
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
		if status == brain.ForgeStatusAbandoned {
			if _, err := store.CancelRun(ctx, id, "Cancelled by you."); err != nil {
				t.Fatal(err)
			}
		}
		if status == brain.ForgeStatusGate || status == brain.ForgeStatusAbandoned {
			if err := store.CreateTask(ctx, &brain.Task{ProjectID: "demo", Status: brain.TaskStatusWaitingHuman, Card: &brain.InboxCard{RunID: id}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	deadline := time.After(time.Second)
	for {
		select {
		case ev := <-sub:
			if ev.Kind != brain.PulseStatus {
				continue
			}
			var pulse struct {
				Counters brain.AttentionCounters `json:"counters"`
				Inbox    int                     `json:"inbox_open_count"`
			}
			if err := json.Unmarshal(ev.Data, &pulse); err != nil {
				t.Fatal(err)
			}
			if pulse.Counters.Ready.Count != 1 || pulse.Inbox != 2 {
				continue
			}
			if pulse.Counters.NeedsYou != (brain.ChangeCounter{Count: 2, ID: "change-0", SpaceID: "demo"}) || pulse.Counters.Running.Count != 1 {
				t.Fatalf("bad attention pulse: %+v", pulse)
			}
			result, _ := statusJSON(t, h, "")
			if string(result["inbox_open_count"]) != "2" || !strings.Contains(string(result["counters"]), `"id":"change-0"`) {
				t.Fatalf("status disagrees with pulse: %+v", result)
			}
			return
		case <-deadline:
			t.Fatal("no refreshed attention pulse within a second of Forge updates")
		}
	}
}

func TestStatusRoutingTruthAndTankVisibility(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const first = "sub/agy/gemini-demo"
	const second = "sub/google-ai-ultra/gemini-demo"
	const deep = "sub/claude/claude-demo"
	srv.Router.SetRolesConfig(router.RolesConfig{
		Chat: router.RoleConfig{Primary: first, Fallbacks: []string{deep}},
		Deep: router.RoleConfig{Primary: deep},
	})
	if err := srv.Router.SeedConfiguredModels(ctx, "http://api.example.test", "http://runner.example.test", []router.ModelConfig{
		{ID: first, Tier: router.TierWorkhorse}, {ID: second, Tier: router.TierWorkhorse},
		{ID: deep, Tier: router.TierFrontier, DisplayName: "Demo Deep", ContextWindow: 200_000},
		{ID: "api/untiered", Info: modelinfo.Info{Price: &modelinfo.Pricing{InputPerMTok: 2, CachedPerMTok: 0.2, OutputPerMTok: 8}}},
	}); err != nil {
		t.Fatal(err)
	}
	store := srv.Brain.Store
	if err := store.UpsertTank(ctx, &brain.Tank{ID: "ghost", LogicalModel: "other/ghost", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertModelPolicy(ctx, brain.ModelPolicy{Role: "chat", Scope: "global", PrimaryModel: second, Fallbacks: []string{deep}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordTankUsage(ctx, "api/untiered", 1000, 0, 0, 0.0019999999999999996); err != nil {
		t.Fatal(err)
	}
	quotaProbe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"quotas":{"google-gemini":{"pool":"google-gemini","status":"ok","windows":[{"label":"week","remaining_pct":8.9,"reset_at":null}]},"claude":{"pool":"claude","status":"ok","windows":[{"label":"week","remaining_pct":87,"reset_at":"2027-01-03T00:00:00Z"}]}}}`)
	}))
	defer quotaProbe.Close()
	srv.Usage = usage.NewManager(usage.Config{SubRunnerURL: quotaProbe.URL, Store: store, PoolForModel: srv.Router.PoolForModel})
	srv.Usage.Refresh(ctx)
	snapshot := srv.collectStatusSnapshot(ctx, new(statusProbeResults))
	if snapshot == nil {
		t.Fatal("no snapshot")
	}
	srv.status.latest.Store(snapshot)
	got, _ := statusJSON(t, h, "")
	all, _ := statusJSON(t, h, "?all=true")
	var tanks, allTanks []EnrichedTank
	_ = json.Unmarshal(got["tanks"], &tanks)
	_ = json.Unmarshal(all["tanks"], &allTanks)
	if len(tanks) != 3 || len(allTanks) != 5 || strings.Contains(string(got["tanks"]), `"id":"ghost"`) || !strings.Contains(string(all["tanks"]), `"status":"unconfigured"`) {
		t.Fatalf("bad tank lists: %s and %s", got["tanks"], all["tanks"])
	}
	if tanks[0].Status != "low" || tanks[0].DisplayName == tanks[1].DisplayName || strings.Count(string(got["status_line"]), "(google-ai-ultra)") != 1 {
		t.Fatalf("bad tank names or status line: %s, %s", got["tanks"], got["status_line"])
	}
	for _, suffix := range []string{"/status", "/policy"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1"+suffix, nil))
		var doc struct{ Policies []router.PolicyView }
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || len(doc.Policies) < 4 {
			t.Fatalf("policy read failed: %v %s", err, rec.Body.String())
		}
		chat, deepPolicy := doc.Policies[0], doc.Policies[3]
		if !chat.IsOverride || chat.PrimaryModel != second || chat.ConfigPrimary != first || chat.OverrideUpdatedAt == nil || chat.OverrideScope == nil || *chat.OverrideScope != "global" {
			t.Fatalf("override provenance missing: %+v", chat)
		}
		if deepPolicy.CostHint == nil || deepPolicy.CostHint.LeftPct == nil || *deepPolicy.CostHint.LeftPct != 87 || deepPolicy.CostHint.DisplayName != "Demo Deep" {
			t.Fatalf("deep quota hint missing: %+v", deepPolicy.CostHint)
		}
	}
	// second is sub/google-ai-ultra/gemini-demo (separate Pi per-user quota), so agy google-gemini at 8.9% does not warn on it.
	if string(got["low_pool_warning"]) != "null" && string(got["low_pool_warning"]) != "" {
		t.Fatalf("sub/google-ai-ultra should not inherit agy google-gemini warning: %s", got["low_pool_warning"])
	}
	if !strings.Contains(string(got["usage"]), `"saved_usd":0`) || !strings.Contains(string(got["usage"]), `"list_cost_usd":0.002`) {
		t.Fatalf("bad rounding: %s", got["usage"])
	}
	if testing.Verbose() {
		raw, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("status example:\n%s", raw)
	}
}

func TestClientLocationUsesBodyHeaderAndStoredSessionZone(t *testing.T) {
	s := &Server{DefaultTimezone: "Etc/GMT+5"}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set(ClientTimezoneHeader, "Europe/Paris")
	if loc := ClientLocation(s.requestWithClientLocation(r, "one", "America/New_York")); loc.String() != "America/New_York" {
		t.Fatalf("location = %v", loc)
	}
	r.Header.Set(ClientTimezoneHeader, "invalid/zone")
	if loc := ClientLocation(s.requestWithClientLocation(r, "one", "")); loc.String() != "America/New_York" {
		t.Fatalf("remembered location = %v", loc)
	}
	if loc := ClientLocation(s.requestWithClientLocation(r, "two", "")); loc.String() != "Etc/GMT+5" {
		t.Fatalf("default location = %v", loc)
	}
}

func TestStatusContextMeterUsesLastMouthTurnInSessionAndSpace(t *testing.T) {
	s, h := newTestForgeServer(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.Router.SetModelsConfig([]router.ModelConfig{{ID: "test/model", ContextWindow: 30_000}})
	store := s.Brain.Store
	for _, e := range []brain.Event{
		{SessionID: "s", ProjectID: "one", Kind: brain.EventAssistantMsg, Payload: json.RawMessage(`{"model":"test/model","input_tokens":1500}`)},
		{SessionID: "s", ProjectID: "two", Kind: brain.EventAssistantMsg, Payload: json.RawMessage(`{"model":"test/model","input_tokens":9000}`)},
		{SessionID: "another", ProjectID: "one", Kind: brain.EventAssistantMsg, Payload: json.RawMessage(`{"model":"test/model","input_tokens":25000}`)},
		{SessionID: "s", ProjectID: "one", Kind: brain.EventAssistantMsg, Payload: json.RawMessage(`{"model":"test/model","input_tokens":2400}`)},
		{SessionID: "s", ProjectID: "one", Kind: brain.EventAssistantMsg, Payload: json.RawMessage(`{"text":"Promoted Side Peek"}`)},
	} {
		if err := store.AppendEvent(ctx, &e); err != nil {
			t.Fatal(err)
		}
	}
	s.StartStatusRefresh(ctx)
	deadline := time.Now().Add(time.Second)
	for s.status.contexts.Load() == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got, _ := statusJSON(t, h, "?session_id=s&project_id=one")
	want := ContextMeter{InputTokens: 2400, Window: 30_000, Pct: 8}
	var meter ContextMeter
	if err := json.Unmarshal(got["context"], &meter); err != nil || meter != want || s.ContextForTurn("test/model", 2400) != want {
		t.Fatalf("context meter %s, want %+v", got["context"], want)
	}
	other, _ := statusJSON(t, h, "?session_id=s&project_id=two")
	if err := json.Unmarshal(other["context"], &meter); err != nil || meter.Pct != 30 {
		t.Fatalf("scope leaked: %s", other["context"])
	}
}

func TestStatusSectionFailureKeepsOnlyItsOwnPreviousValue(t *testing.T) {
	srv, _ := newTestForgeServer(t, "")
	ctx := t.Context()
	store := srv.Brain.Store
	if err := store.UpsertProject(ctx, &brain.Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRun(ctx, &brain.Run{ID: "run-1", ProjectID: "demo", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertForgeChange(ctx, &brain.ForgeChange{ID: "change-1", RunID: "run-1", SpaceID: "demo", Status: brain.ForgeStatusGate}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTask(ctx, &brain.Task{ID: "card-1", ProjectID: "demo", Status: brain.TaskStatusWaitingHuman, Card: &brain.InboxCard{Summary: "card", RunID: "run-1"}}); err != nil {
		t.Fatal(err)
	}
	srv.status.latest.Store(srv.collectStatusSnapshot(ctx, new(statusProbeResults)))
	first := srv.currentStatus()
	if first.payload["inbox_open_count"] != 1 {
		t.Fatalf("unexpected first inbox count: %v", first.payload["inbox_open_count"])
	}
	counters, ok := first.payload["counters"].(brain.AttentionCounters)
	if !ok || counters.NeedsYou.Count != 1 {
		t.Fatalf("unexpected first counters: %+v", first.payload["counters"])
	}

	// The inbox section fails while the attention section keeps working.
	srv.statusSectionOverrides.inbox = func(context.Context) (int, error) {
		return 0, errors.New("inbox read failed")
	}
	if err := store.UpsertForgeChange(ctx, &brain.ForgeChange{ID: "change-2", RunID: "run-1", SpaceID: "demo", Status: brain.ForgeStatusReady}); err != nil {
		t.Fatal(err)
	}
	srv.status.latest.Store(srv.collectStatusSnapshot(ctx, new(statusProbeResults)))
	next := srv.currentStatus()
	if next.payload["inbox_open_count"] != 1 {
		t.Fatalf("failed inbox section did not keep its previous value: %v", next.payload["inbox_open_count"])
	}
	counters, ok = next.payload["counters"].(brain.AttentionCounters)
	if !ok || counters.Ready.Count != 1 || counters.NeedsYou.Count != 1 {
		t.Fatalf("working section did not publish its new value: %+v", next.payload["counters"])
	}
}

func TestStatusKeepsLegacyModelsWithoutDeclarativeCatalog(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx := t.Context()
	store := srv.Brain.Store
	for _, tank := range []brain.Tank{
		{ID: "api-gateway-model", LogicalModel: "vendor/gateway-model", EngineAdapter: "api", CostTier: "metered", RemainingPct: 100, Enabled: true},
		{ID: "sub-legacy-model", LogicalModel: "sub/legacy/model", EngineAdapter: "acp", CostTier: "included", RemainingPct: 100, Enabled: true},
		{ID: "api-disabled-model", LogicalModel: "vendor/disabled-model", EngineAdapter: "api", CostTier: "metered", RemainingPct: 100, Enabled: false},
	} {
		tank := tank
		if err := store.UpsertTank(ctx, &tank); err != nil {
			t.Fatal(err)
		}
	}
	srv.Router.SetForegroundModel("sub/legacy/model")
	srv.status.latest.Store(srv.collectStatusSnapshot(ctx, new(statusProbeResults)))
	got, _ := statusJSON(t, h, "")
	var tanks []EnrichedTank
	if err := json.Unmarshal(got["tanks"], &tanks); err != nil {
		t.Fatal(err)
	}
	if len(tanks) != 2 {
		t.Fatalf("legacy tank list = %s", got["tanks"])
	}
	seen := map[string]bool{}
	for _, tank := range tanks {
		seen[tank.LogicalModel] = true
		if !tank.Configured {
			t.Fatalf("legacy tank not configured: %+v", tank)
		}
	}
	if !seen["vendor/gateway-model"] || !seen["sub/legacy/model"] || seen["vendor/disabled-model"] {
		t.Fatalf("legacy tank list = %s", got["tanks"])
	}
	if !strings.Contains(string(got["status_line"]), "gateway-model") {
		t.Fatalf("status line misses the legacy models: %s", got["status_line"])
	}
}

func TestStatusReadAfterModelSelectShowsTheNewForegroundModel(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx := t.Context()
	srv.Broker = NewBroker()
	srv.Router.SetRolesConfig(router.RolesConfig{Chat: router.RoleConfig{Primary: "test/first"}})
	srv.status.latest.Store(srv.collectStatusSnapshot(ctx, new(statusProbeResults)))
	sub := srv.Realtime().Subscribe()
	defer srv.Realtime().Unsubscribe(sub)

	before, _ := statusJSON(t, h, "")
	if string(before["foreground_model"]) != `"test/first"` {
		t.Fatalf("foreground model = %s", before["foreground_model"])
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tanks/select", strings.NewReader(`{"model":"test/second"}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("select failed: %d %s", rec.Code, rec.Body.String())
	}

	after, _ := statusJSON(t, h, "")
	if string(after["foreground_model"]) != `"test/second"` {
		t.Fatalf("stale foreground model after select: %s", after["foreground_model"])
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-sub:
			if ev.Kind != brain.PulseStatus {
				continue
			}
			var pulse struct {
				ForegroundModel string `json:"foreground_model"`
				DisplayName     string `json:"display_name"`
			}
			if err := json.Unmarshal(ev.Data, &pulse); err != nil {
				t.Fatal(err)
			}
			if pulse.ForegroundModel != "test/second" {
				continue
			}
			if pulse.DisplayName == "" {
				t.Fatalf("pulse misses the display name: %s", ev.Data)
			}
			return
		case <-deadline:
			t.Fatal("no status pulse with the new foreground model")
		}
	}
}

func TestStatusReadAfterPolicySaveAndForgeWriteShowsTheNewValues(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx := t.Context()
	srv.Broker = NewBroker()
	srv.Router.SetRolesConfig(router.RolesConfig{
		Chat: router.RoleConfig{Primary: "test/first"},
		Code: router.RoleConfig{Primary: "test/code-a", Fallbacks: []string{"test/code-b"}},
	})
	srv.status.latest.Store(srv.collectStatusSnapshot(ctx, new(statusProbeResults)))
	srv.Realtime().Subscribe()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/policy", strings.NewReader(`{"role":"code","primary_model":"test/code-c","fallbacks":["test/code-d"],"enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("policy save failed: %d %s", rec.Code, rec.Body.String())
	}
	got, _ := statusJSON(t, h, "")
	if !strings.Contains(string(got["policies"]), `"primary_model":"test/code-c"`) {
		t.Fatalf("stale policy after save: %s", got["policies"])
	}

	if err := srv.Brain.Store.UpsertProject(ctx, &brain.Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.Brain.Store.UpsertForgeChange(ctx, &brain.ForgeChange{ID: "change-1", SpaceID: "demo", Status: brain.ForgeStatusGate, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	got, _ = statusJSON(t, h, "")
	if !strings.Contains(string(got["counters"]), `"needs_you":{"count":1`) {
		t.Fatalf("stale attention counters after a Forge write: %s", got["counters"])
	}
}

func TestStatusSlowSectionKeepsTheOtherCountersAlive(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx := t.Context()
	store := srv.Brain.Store
	if err := store.UpsertProject(ctx, &brain.Project{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertForgeChange(ctx, &brain.ForgeChange{ID: "change-1", SpaceID: "demo", Status: brain.ForgeStatusReady, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	srv.status.latest.Store(srv.collectStatusSnapshot(ctx, new(statusProbeResults)))
	first := srv.currentStatus()
	if first.payload["inbox_open_count"] != 0 {
		t.Fatalf("unexpected first inbox count: %v", first.payload["inbox_open_count"])
	}
	// The inbox section always times out, the other sections keep working.
	srv.statusSectionOverrides.inbox = func(ctx context.Context) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	if err := store.UpsertForgeChange(ctx, &brain.ForgeChange{ID: "change-2", SpaceID: "demo", Status: brain.ForgeStatusReady, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	budget, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	snap := srv.collectStatusSnapshot(budget, new(statusProbeResults))
	if snap == nil {
		t.Fatal("the whole refresh was discarded because one section timed out")
	}
	if snap.payload["inbox_open_count"] != 0 {
		t.Fatalf("the timed out section did not keep its previous value: %v", snap.payload["inbox_open_count"])
	}
	counters, ok := snap.payload["counters"].(brain.AttentionCounters)
	if !ok || counters.Ready.Count != 2 {
		t.Fatalf("the working section did not publish its new value: %+v", snap.payload["counters"])
	}
	if snap.payload["project_count"] != 1 {
		t.Fatalf("the space counts did not publish: %v", snap.payload["project_count"])
	}
	got, _ := statusJSON(t, h, "")
	var stale struct {
		StaleMs      int64            `json:"stale_ms"`
		SectionStale map[string]int64 `json:"section_stale_ms"`
	}
	if err := json.Unmarshal(got["stale_ms"], &stale.StaleMs); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got["section_stale_ms"], &stale.SectionStale); err != nil {
		t.Fatal(err)
	}
	if stale.StaleMs < 300 {
		t.Fatalf("the snapshot hides the age of the retained section: %+v", stale)
	}
	if stale.SectionStale["inbox_open_count"] < 300 {
		t.Fatalf("the retained section is not stamped with its age: %+v", stale)
	}
	if stale.SectionStale["counters"] > 100 {
		t.Fatalf("a fresh section is stamped as stale: %+v", stale)
	}
}
