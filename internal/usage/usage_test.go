package usage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestParseAllFiveProviderFixtures(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

	// 1. Google / Antigravity agy -p /quota --output-format json
	agyRaw := []byte(`{"command":{"data":{"status":"SUCCESS","groups":[
		{"name":"Gemini Models","buckets":[
			{"window":"weekly","remaining_fraction":0.78388,"reset_time":"2026-12-20T01:35:52Z"},
			{"window":"5h","remaining_fraction":0.95938,"reset_time":"2026-12-14T12:57:07Z"}
		]},
		{"name":"Claude and GPT models","buckets":[
			{"window":"weekly","remaining_fraction":1,"reset_time":null},
			{"window":"5h","remaining_fraction":1,"reset_time":null}
		]}
	]}}}`)
	agyQ, err := ParseAgyQuota(agyRaw, now)
	if err != nil {
		t.Fatalf("ParseAgyQuota failed: %v", err)
	}
	if agyQ.Status != StatusOK || len(agyQ.Windows) != 4 {
		t.Fatalf("unexpected agy quota: %+v", agyQ)
	}
	rem, reset, matched := EffectiveForModel(*agyQ, "sub/agy/gemini-4-neon", now)
	if rem < 78.3 || rem > 78.5 || reset == nil || len(matched) != 2 {
		t.Fatalf("unexpected gemini effective: rem=%v reset=%v matched=%d", rem, reset, len(matched))
	}

	// 2. ChatGPT / Codex app-server account/rateLimits/read
	codexRaw := []byte(`{"id":1,"result":{"ordinaryUsageAllowed":true,"rateLimits":{
		"primary":{"usedPercent":1,"windowDurationMins":300,"resetsAt":1797248890},
		"secondary":{"usedPercent":14,"windowDurationMins":10080,"resetsAt":1797668818},
		"planType":"plus","rateLimitReachedType":null
	}}}`)
	codexQ, err := ParseCodexQuota(codexRaw, now)
	if err != nil {
		t.Fatalf("ParseCodexQuota failed: %v", err)
	}
	if codexQ.Plan != "plus" || codexQ.EffectiveRemainingPct != 86 || len(codexQ.Windows) != 2 {
		t.Fatalf("unexpected codex quota: %+v", codexQ)
	}

	// 3a. Claude modern limits[] schema
	claudeRaw := []byte(`{"subscription_type":"max","rate_limits_available":true,"rate_limits":{"limits":[
		{"percent":22,"group":"session","resets_at":"2026-12-14T14:00:00Z"},
		{"percent":41,"group":"weekly","resets_at":"2026-12-20T00:00:00Z"},
		{"percent":60,"group":"weekly","resets_at":"2026-12-20T00:00:00Z","scope":{"model":{"display_name":"Opus"}}}
	]}}`)
	claudeQ, err := ParseClaudeQuota(claudeRaw, now)
	if err != nil {
		t.Fatalf("ParseClaudeQuota (modern) failed: %v", err)
	}
	if claudeQ.Plan != "max" || len(claudeQ.Windows) != 3 {
		t.Fatalf("unexpected claude quota: %+v", claudeQ)
	}
	opusRem, _, _ := EffectiveForModel(*claudeQ, "sub/claude/claude-opus-5-5", now)
	sonnetRem, _, _ := EffectiveForModel(*claudeQ, "sub/claude/claude-sonnet-5-5", now)
	if opusRem != 40 || sonnetRem != 59 {
		t.Fatalf("expected opus=40 sonnet=59, got opus=%v sonnet=%v", opusRem, sonnetRem)
	}

	// 3b. Claude legacy five_hour / seven_day schema
	claudeLegacyRaw := []byte(`{"subscription_type":"max","rate_limits_available":true,"rate_limits":{
		"five_hour":{"utilization":15,"resets_at":"2026-12-14T13:00:00Z"},
		"seven_day":{"utilization":30,"resets_at":"2026-12-20T00:00:00Z"}
	}}`)
	claudeLegacyQ, err := ParseClaudeQuota(claudeLegacyRaw, now)
	if err != nil {
		t.Fatalf("ParseClaudeQuota (legacy) failed: %v", err)
	}
	if claudeLegacyQ.EffectiveRemainingPct != 70 {
		t.Fatalf("expected legacy claude remaining 70, got %v", claudeLegacyQ.EffectiveRemainingPct)
	}

	// 4. MiniMax token_plan/remains
	minimaxRaw := []byte(`{"base_resp":{"status_code":0,"status_msg":"success"},"model_remains":[
		{"model_name":"general","current_interval_remaining_percent":82,"current_interval_status":1,"end_time":1797250000000,"current_weekly_remaining_percent":65,"current_weekly_status":1,"weekly_end_time":1797668818000}
	]}`)
	mmQ, err := ParseMinimaxQuota(minimaxRaw, now)
	if err != nil {
		t.Fatalf("ParseMinimaxQuota failed: %v", err)
	}
	if mmQ.EffectiveRemainingPct != 65 || len(mmQ.Windows) != 2 {
		t.Fatalf("unexpected minimax quota: %+v", mmQ)
	}

	// 5. OpenCode Go /zen/go/v1/usage
	ocRaw := []byte(`{"plan":"plus","usage":{
		"rolling":{"percent":12,"status":"ok","resetsAt":"2026-12-14T13:30:00Z"},
		"weekly":{"percent":34,"status":"ok","resetsAt":"2026-12-21T00:00:00Z"},
		"monthly":{"percent":25,"status":"ok","resetsAt":"2027-01-01T00:00:00Z"}
	}}`)
	ocQ, err := ParseOpencodeGoQuota(ocRaw, now)
	if err != nil {
		t.Fatalf("ParseOpencodeGoQuota failed: %v", err)
	}
	if ocQ.Plan != "plus" || ocQ.EffectiveRemainingPct != 66 || len(ocQ.Windows) != 3 {
		t.Fatalf("unexpected opencode-go quota: %+v", ocQ)
	}
}

func TestSchemaDriftFaultIsolationAndStaleRetention(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)

	// Every parser returns clean error on drifted schema without panicking.
	badPayload := []byte(`{"completely":"changed","v2_schema":[1,2,3]}`)
	if _, err := ParseAgyQuota(badPayload, now); err == nil {
		t.Fatal("expected ParseAgyQuota error on drifted schema")
	}
	if _, err := ParseCodexQuota(badPayload, now); err == nil {
		t.Fatal("expected ParseCodexQuota error on drifted schema")
	}
	if _, err := ParseClaudeQuota(badPayload, now); err == nil {
		t.Fatal("expected ParseClaudeQuota error on drifted schema")
	}
	if _, err := ParseMinimaxQuota(badPayload, now); err == nil {
		t.Fatal("expected ParseMinimaxQuota error on drifted schema")
	}
	if _, err := ParseOpencodeGoQuota(badPayload, now); err == nil {
		t.Fatal("expected ParseOpencodeGoQuota error on drifted schema")
	}

	// Manager preserves last good windows marked stale when one provider drifts while others stay ok.
	mmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-mm-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"base_resp":{"status_code":0},"model_remains":[{"model_name":"general","current_interval_remaining_percent":90,"current_interval_status":1}]}`))
	}))
	defer mmSrv.Close()
	origMM := MinimaxUsageURL
	MinimaxUsageURL = mmSrv.URL
	defer func() { MinimaxUsageURL = origMM }()

	callCount := 0
	var recMetrics fakeMetrics
	mgr := NewManager(Config{
		SubRunnerURL:  "http://sub-runner.test",
		MinimaxAPIKey: "Bearer test-mm-key",
		Metrics:       &recMetrics,
	})
	mgr.nowFn = func() time.Time { return now }
	mgr.probeOpencodeFn = func(context.Context) PlanQuota {
		return PlanQuota{Pool: "opencode-go", Status: StatusUnconfigured}
	}
	mgr.fetchSubFn = func(context.Context) (map[string]PlanQuota, error) {
		callCount++
		if callCount == 1 {
			return map[string]PlanQuota{
				"google": {
					Pool: "google", Status: StatusOK,
					Windows: []QuotaWindow{{Label: "5h", RemainingPct: 80, UsedPct: 20, ModelScope: "gemini"}},
				},
				"chatgpt": {
					Pool: "chatgpt", Status: StatusOK,
					Windows: []QuotaWindow{{Label: "5h", RemainingPct: 95, UsedPct: 5}},
				},
			}, nil
		}
		// Second refresh: google CLI changed its schema -> parse_error; chatgpt remains ok!
		return map[string]PlanQuota{
			"google": {
				Pool: "google", Status: StatusParseError, Error: "agy quota missing command.data.groups",
			},
			"chatgpt": {
				Pool: "chatgpt", Status: StatusOK,
				Windows: []QuotaWindow{{Label: "5h", RemainingPct: 92, UsedPct: 8}},
			},
		}, nil
	}

	snap1 := mgr.Refresh(context.Background())
	if snap1["google-gemini"].Status != StatusOK || snap1["google-gemini"].EffectiveRemainingPct != 80 {
		t.Fatalf("expected google ok 80%%, got %+v", snap1["google-gemini"])
	}
	if snap1["minimax"].Status != StatusOK || snap1["minimax"].EffectiveRemainingPct != 90 {
		t.Fatalf("expected minimax ok 90%%, got %+v", snap1["minimax"])
	}

	now = now.Add(5 * time.Minute)
	snap2 := mgr.Refresh(context.Background())
	g := snap2["google-gemini"]
	if g.Status != StatusParseError || !g.Stale || g.EffectiveRemainingPct != 80 || len(g.Windows) != 1 {
		t.Fatalf("expected google parse_error retaining stale 80%% window, got %+v", g)
	}
	if snap2["chatgpt"].Status != StatusOK || snap2["chatgpt"].EffectiveRemainingPct != 92 {
		t.Fatalf("expected chatgpt unaffected ok 92%%, got %+v", snap2["chatgpt"])
	}
	if recMetrics.probeOK["google-gemini"] {
		t.Fatal("expected prometheus probe_ok{pool=google-gemini} to be false after parse_error")
	}
	if !recMetrics.probeOK["chatgpt"] {
		t.Fatal("expected prometheus probe_ok{pool=chatgpt} to remain true")
	}
}

func TestReactiveFallbackAndPushoverHysteresis(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(tmp, "pantheon.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	if err := store.UpsertTank(ctx, &brain.Tank{
		ID: "sub-claude-opus", LogicalModel: "sub/claude/claude-opus-5-5",
		EngineAdapter: "claude-cli", CostTier: "included", RemainingPct: 100, Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertTank: %v", err)
	}

	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	notif := &fakeNotifier{}
	usedPct := 70.0

	mgr := NewManager(Config{
		Store:        store,
		Notifier:     notif,
		SubRunnerURL: "http://sub-runner.test",
	})
	mgr.nowFn = func() time.Time { return now }
	mgr.probeMinimaxFn = func(context.Context) PlanQuota { return PlanQuota{Pool: "minimax", Status: StatusUnconfigured} }
	mgr.probeOpencodeFn = func(context.Context) PlanQuota { return PlanQuota{Pool: "opencode-go", Status: StatusUnconfigured} }
	mgr.fetchSubFn = func(context.Context) (map[string]PlanQuota, error) {
		return map[string]PlanQuota{
			"claude": {
				Pool: "claude", Status: StatusOK,
				Windows: []QuotaWindow{{Label: "5h", RemainingPct: 100 - usedPct, UsedPct: usedPct}},
			},
		}, nil
	}

	// 70% used -> no alert.
	mgr.Refresh(ctx)
	if notif.Count() != 0 {
		t.Fatalf("expected 0 alerts at 70%%, got %d", notif.Count())
	}

	// 85% used -> fires once.
	usedPct = 85
	mgr.Refresh(ctx)
	if notif.Count() != 1 {
		t.Fatalf("expected 1 alert at 85%%, got %d", notif.Count())
	}

	// 91% used -> suppressed (hysteresis).
	usedPct = 91
	mgr.Refresh(ctx)
	if notif.Count() != 1 {
		t.Fatalf("expected suppressed alert at 91%%, got %d", notif.Count())
	}

	// 78% used -> still above 75% rearm threshold, stays armed/suppressed.
	usedPct = 78
	mgr.Refresh(ctx)
	usedPct = 88
	mgr.Refresh(ctx)
	if notif.Count() != 1 {
		t.Fatalf("expected still suppressed until <75%% rearm, got %d", notif.Count())
	}

	// 60% used -> re-arms; then 86% fires a second time.
	usedPct = 60
	mgr.Refresh(ctx)
	usedPct = 86
	mgr.Refresh(ctx)
	if notif.Count() != 2 {
		t.Fatalf("expected 2nd alert after re-arming below 75%%, got %d", notif.Count())
	}

	// Independent reactive fallback overrides probe reading even if probe says 40% remaining.
	usedPct = 60
	mgr.Refresh(ctx)
	mgr.RecordLimitError(ctx, "sub/claude/claude-opus-5-5", "HTTP 429 rate limit exceeded, try again in 2h 30m")
	snap := mgr.Snapshot()
	if snap["claude"].EffectiveRemainingPct != 0 || snap["claude"].LimitedUntil == nil {
		t.Fatalf("expected reactive limit to zero claude remaining_pct, got %+v", snap["claude"])
	}
	if want := now.Add(2*time.Hour + 30*time.Minute); !snap["claude"].LimitedUntil.Equal(want) {
		t.Fatalf("expected limited_until=%v, got %v", want, snap["claude"].LimitedUntil)
	}
	tanks, _ := store.ListTanks(ctx)
	if len(tanks) != 1 || tanks[0].RemainingPct != 0 {
		t.Fatalf("expected tank remaining_pct synced to 0, got %+v", tanks)
	}
}

type fakeMetrics struct {
	mu      sync.Mutex
	probeOK map[string]bool
}

func (f *fakeMetrics) ObserveQuota(pool string, ok bool, _ []QuotaWindow, _ float64, _ *time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.probeOK == nil {
		f.probeOK = make(map[string]bool)
	}
	f.probeOK[pool] = ok
}

type fakeNotifier struct {
	mu    sync.Mutex
	count int
}

func (f *fakeNotifier) Notify(_ context.Context, _, _, _ string) error {
	f.mu.Lock()
	f.count++
	f.mu.Unlock()
	return nil
}

func (f *fakeNotifier) Count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count
}
