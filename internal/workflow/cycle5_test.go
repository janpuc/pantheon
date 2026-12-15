package workflow

import (
	"context"
	"database/sql"
	"errors"
	"strings"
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
	// remain empty, both arm engines are dynamically resolved, and an honest "Race failed (0/2 passed)" card is emitted.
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
	if out.CardID == "" {
		t.Fatalf("expected honest failure Inbox card ID")
	}
	cardTask, err := store.GetTask(ctx, out.CardID)
	if err != nil || cardTask == nil || cardTask.Card == nil {
		t.Fatalf("load race card %q: %v", out.CardID, err)
	}
	if cardTask.Title != "Race failed (0/2 passed)" {
		t.Fatalf("expected title 'Race failed (0/2 passed)', got %q", cardTask.Title)
	}
	if !strings.Contains(cardTask.Card.Summary, "Both models failed verification") {
		t.Fatalf("expected failure summary, got %q", cardTask.Card.Summary)
	}
	if len(cardTask.Card.Options) != 2 || cardTask.Card.Options[0].Key != "retry" || cardTask.Card.Options[1].Key != "park" {
		t.Fatalf("expected retry/park options on failed race card, got %+v", cardTask.Card.Options)
	}
}
