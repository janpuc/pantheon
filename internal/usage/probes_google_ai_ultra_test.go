package usage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProbeGoogleAIUltraReadsOnlyCredentialKeyPresence(t *testing.T) {
	ctx := context.Background()
	agentDir := t.TempDir()
	homeDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("HOME", homeDir)

	absent := ProbeGoogleAIUltra(ctx)
	if absent.Pool != "google-ai-ultra" || absent.Status != StatusUnconfigured || absent.Label != "Google AI Ultra (Pi per-user)" || len(absent.Windows) != 0 {
		t.Fatalf("absent credential probe = %+v", absent)
	}

	sentinel := strings.Repeat("z", 24)
	authJSON := []byte(`{"google-ai-ultra":{"access":"` + sentinel + `"}}`)
	if err := os.WriteFile(filepath.Join(agentDir, "auth.json"), authJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	got := ProbeGoogleAIUltra(ctx)
	if got.Pool != "google-ai-ultra" || got.Label != "Google AI Ultra (Pi per-user)" || got.Plan != "ultra-pi" || got.Status != StatusOK {
		t.Fatalf("present credential probe = %+v", got)
	}
	if got.EffectiveRemainingPct != 100 || got.EffectiveUsedPct != 0 || got.LastOKAt == nil || !got.CheckedAt.Equal(*got.LastOKAt) || len(got.Windows) != 0 || got.Error != "" {
		t.Fatalf("present credential reading = %+v", got)
	}
	if rendered := fmt.Sprintf("%+v", got); strings.Contains(rendered, sentinel) {
		t.Fatalf("probe result exposed credential content: %s", rendered)
	}
}

func TestProbeGoogleAIUltraUsesHomeFallbackAndIgnoresMalformedFile(t *testing.T) {
	ctx := context.Background()
	homeDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("HOME", homeDir)
	authDir := filepath.Join(homeDir, ".pi", "agent")
	if err := os.MkdirAll(authDir, 0o750); err != nil {
		t.Fatal(err)
	}
	authPath := filepath.Join(authDir, "auth.json")
	if err := os.WriteFile(authPath, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ProbeGoogleAIUltra(ctx); got.Status != StatusUnconfigured {
		t.Fatalf("malformed auth file probe = %+v", got)
	}
	if err := os.WriteFile(authPath, []byte(`{"google-ai-ultra":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ProbeGoogleAIUltra(ctx); got.Status != StatusOK || got.Plan != "ultra-pi" {
		t.Fatalf("home fallback credential probe = %+v", got)
	}
}

func TestManagerKeepsGoogleAIUltraSeparateFromAgyGoogleBuckets(t *testing.T) {
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	mgr := NewManager(Config{SubRunnerURL: "http://sub-runner.test"})
	mgr.nowFn = func() time.Time { return now }
	mgr.probeMinimaxFn = func(context.Context) PlanQuota { return PlanQuota{Pool: "minimax", Status: StatusUnconfigured} }
	mgr.probeOpencodeFn = func(context.Context) PlanQuota { return PlanQuota{Pool: "opencode-go", Status: StatusUnconfigured} }
	mgr.fetchSubFn = func(context.Context) (map[string]PlanQuota, error) {
		return map[string]PlanQuota{
			"google": {
				Pool: "google", Status: StatusOK,
				Windows: []QuotaWindow{{Label: "week", RemainingPct: 60, UsedPct: 40}},
			},
			"google-gemini": {
				Pool: "google-gemini", Status: StatusOK,
				Windows: []QuotaWindow{{Label: "week", RemainingPct: 20, UsedPct: 80}},
			},
			"google-claude-gpt": {
				Pool: "google-claude-gpt", Status: StatusOK,
				Windows: []QuotaWindow{{Label: "week", RemainingPct: 40, UsedPct: 60}},
			},
			"google-ai-ultra": {
				Pool: "google-ai-ultra", Plan: "ultra-pi", Status: StatusOK,
				EffectiveRemainingPct: 100, EffectiveUsedPct: 0,
			},
		}, nil
	}
	snap := mgr.Refresh(context.Background())
	pi, ok := snap["google-ai-ultra"]
	if !ok || pi.Pool != "google-ai-ultra" || pi.Label != "Google AI Ultra (Pi per-user)" || pi.Status != StatusOK || pi.EffectiveRemainingPct != 100 || len(pi.Windows) != 0 {
		t.Fatalf("google-ai-ultra was missing or merged: %+v", pi)
	}
	if pi.Plan != "ultra-pi" || pi.LastOKAt == nil {
		t.Fatalf("google-ai-ultra live tracking metadata missing: %+v", pi)
	}
	gemini, ok := snap["google-gemini"]
	if !ok || gemini.Pool != "google-gemini" || gemini.EffectiveRemainingPct != 20 || gemini.Windows[0].RemainingPct != 20 {
		t.Fatalf("google-gemini changed: %+v", gemini)
	}
	claudeGPT, ok := snap["google-claude-gpt"]
	if !ok || claudeGPT.Pool != "google-claude-gpt" || claudeGPT.EffectiveRemainingPct != 40 {
		t.Fatalf("google-claude-gpt changed: %+v", claudeGPT)
	}
	legacy, ok := snap["google"]
	if !ok || legacy.Pool != "google" || legacy.EffectiveRemainingPct != 60 {
		t.Fatalf("legacy google aggregate changed: %+v", legacy)
	}
}

func TestManagerDoesNotSplitGoogleAIUltraWhenItAloneIsReported(t *testing.T) {
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	mgr := NewManager(Config{SubRunnerURL: "http://sub-runner.test"})
	mgr.nowFn = func() time.Time { return now }
	mgr.probeMinimaxFn = func(context.Context) PlanQuota { return PlanQuota{Pool: "minimax", Status: StatusUnconfigured} }
	mgr.probeOpencodeFn = func(context.Context) PlanQuota { return PlanQuota{Pool: "opencode-go", Status: StatusUnconfigured} }
	mgr.fetchSubFn = func(context.Context) (map[string]PlanQuota, error) {
		return map[string]PlanQuota{
			"google-ai-ultra": {
				Pool: "google-ai-ultra", Label: "Google AI Ultra (Pi per-user)", Plan: "ultra-pi",
				Status: StatusOK, EffectiveRemainingPct: 100,
			},
		}, nil
	}
	snap := mgr.Refresh(context.Background())
	if _, ok := snap["google-ai-ultra"]; !ok {
		t.Fatalf("google-ai-ultra missing from snapshot: %+v", snap)
	}
	for _, pool := range []string{"google", "google-gemini", "google-claude-gpt"} {
		if _, ok := snap[pool]; ok {
			t.Fatalf("google-ai-ultra was merged into %s: %+v", pool, snap[pool])
		}
	}
}
