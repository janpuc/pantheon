package workflow

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

func TestCycle5RunBestOf2RaceValidationFailureAndEngines(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	br := brain.NewEngine(store, "", "")
	rt := router.New(store, "gemini/gemini-4-neon")
	mgr := NewManager(Manager{
		Brain:  br,
		Router: rt,
	})

	// 1. Nonexistent project returns clean domain error wrapping sql.ErrNoRows without creating runs.
	_, err = mgr.RunBestOf2Race(ctx, RaceInput{
		ProjectID: "missing-proj",
		Title:     "Test race",
		Brief:     "Implement feature",
		ModelA:    "sub/agy/gemini-4-neon",
		ModelB:    "sub/claude/claude-sonnet-5-5",
	})
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows wrapped error for nonexistent project, got %v", err)
	}
	if err.Error() != `project "missing-proj" not found` {
		t.Fatalf("unexpected error text: %q", err.Error())
	}

	// 2. Engine resolution maps subscription models to their real adapters vs api.
	engineCases := map[string]string{
		"sub/agy/gemini-4-neon":            "acp",
		"sub/claude/claude-sonnet-5-5":     "claude-cli",
		"sub/codex/gpt-6.3-astra":          "codex-cli",
		"sub/google-ai-ultra/gemini-4-pro": "pi-rpc",
		"openai/gpt-6.2-sol":               "api",
	}
	for model, want := range engineCases {
		got, _ := mgr.resolveEngineForModel(ctx, router.RoleCode, "p1", model)
		if got != want {
			t.Fatalf("resolveEngineForModel(%q) = %q, want %q", model, got, want)
		}
	}

	// 3. When both arms fail (Runtime nil -> sandbox step fails on both arms), WinnerModel and WinnerRunID
	// remain empty, both engines are resolved, and the failed builds do not ask for a decision.
	if err := store.UpsertProject(ctx, &brain.Project{ID: "race-proj", Name: "Race Proj"}); err != nil {
		t.Fatalf("upsert project: %v", err)
	}
	out, err := mgr.RunBestOf2Race(ctx, RaceInput{
		ProjectID: "race-proj",
		Title:     "Verify failure card",
		Brief:     "Build endpoint",
		ModelA:    "sub/agy/gemini-4-neon",
		ModelB:    "sub/claude/claude-sonnet-5-5",
	})
	if err != nil {
		t.Fatalf("RunBestOf2Race unexpected error: %v", err)
	}
	if out.WinnerModel != "" || out.WinnerRunID != "" {
		t.Fatalf("expected empty winner when 0/2 arms pass, got winner_model=%q winner_run_id=%q", out.WinnerModel, out.WinnerRunID)
	}
	if out.RunA == nil || out.RunA.Engine != "acp" {
		t.Fatalf("expected RunA engine 'acp', got %+v", out.RunA)
	}
	if out.RunB == nil || out.RunB.Engine != "claude-cli" {
		t.Fatalf("expected RunB engine 'claude-cli', got %+v", out.RunB)
	}
	if out.CardID != "" || out.RunA.Status != "failed" || out.RunB.Status != "failed" {
		t.Fatalf("expected two failed runs and no decision card: %+v", out)
	}
}
