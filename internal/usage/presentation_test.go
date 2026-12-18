package usage

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestGoogleQuotaBucketsAndUnknownReset(t *testing.T) {
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	raw := []byte(`{"command":{"data":{"groups":[
		{"name":"Gemini models","buckets":[
			{"window":"weekly","remaining_fraction":0.993,"reset_time":"2026-12-20T01:35:52Z"},
			{"window":"5h","remaining_fraction":0.842,"reset_time":"2026-12-16T13:30:00Z"}]},
		{"name":"Claude and GPT models","buckets":[
			{"window":"weekly","remaining_fraction":0.025,"reset_time":"2026-12-20T01:35:52Z"},
			{"window":"5h","remaining_fraction":1,"reset_time":null}]}]}}}`)
	parsed, err := ParseAgyQuota(raw, now)
	if err != nil {
		t.Fatal(err)
	}
	q := splitGoogleQuota(*parsed, now)
	if p := q[PoolForModel("sub/agy/gemini-demo")]; p.EffectiveRemainingPct != 84.2 || len(p.Windows) != 2 {
		t.Errorf("sub/agy/gemini-demo wrongly limited: %+v", p)
	}
	if got := PoolForModel("sub/google-ai-ultra/gemini-demo"); got != "google-ai-ultra" {
		t.Errorf("sub/google-ai-ultra/gemini-demo pool = %q, want google-ai-ultra (separate from agy google-gemini)", got)
	}
	p := q[PoolForModel("sub/agy/claude-demo")]
	if p.EffectiveRemainingPct != 2.5 || len(p.Windows) != 2 || p.Windows[1].DisplayLabel != "5h, Claude and GPT models" {
		t.Fatalf("Claude and GPT bucket: %+v", p)
	}
	encoded, err := json.Marshal(p.Windows[1])
	if err != nil || !strings.Contains(string(encoded), `"reset_at":null`) || !strings.Contains(string(encoded), `"reset_status":"unknown"`) {
		t.Fatalf("unknown reset not serialized: %s (%v)", encoded, err)
	}
}

func TestQuotaBurnUsesOnlySamplesFromTheSameWindow(t *testing.T) {
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	reset := now.Add(5 * time.Hour)
	window := QuotaWindow{Label: "week", RemainingPct: 8, ResetAt: &reset}
	old := window
	old.RemainingPct = 12
	samples := []quotaSample{{now.Add(-30 * time.Minute), old}, {now, window}}
	rate, empty := sampleBurn(samples, window, now)
	if rate == nil || *rate != 8 || empty == nil || !empty.Equal(now.Add(time.Hour)) {
		t.Fatalf("unexpected estimate %v and %v", rate, empty)
	}
	window.ResetAt = nil
	if r, e := sampleBurn(samples, window, now); r != nil || e != nil {
		t.Fatal("burn cannot be estimated for an unidentified reset")
	}
}
