package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
)

type fakeSubAdapter struct {
	name  string
	fail  bool
	calls []string
}

func (f *fakeSubAdapter) Name() string { return f.name }

func (f *fakeSubAdapter) RunTurn(_ context.Context, req engine.TurnRequest, _ func(engine.StreamEvent)) (*engine.TurnResult, error) {
	f.calls = append(f.calls, req.Model)
	if f.fail {
		return nil, errors.New("subscription runner unavailable")
	}
	return &engine.TurnResult{Text: "ok from " + req.Model}, nil
}

func roleLLMTestRouter(t *testing.T, deep router.RoleConfig) *router.Router {
	t.Helper()
	dir := t.TempDir()
	store, err := brain.OpenStore(t.Context(), brain.DriverSQLite, filepath.Join(dir, "state.db"), filepath.Join(dir, "art"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r := router.New(store, "openai/api-test")
	r.SetRolesConfig(router.RolesConfig{Deep: deep, Fast: router.RoleConfig{Primary: "openai/api-test"}, EscalateToFrontier: "never"})
	if err := r.SeedConfiguredModels(t.Context(), "http://127.0.0.1:1", "http://127.0.0.1:2", []router.ModelConfig{
		{ID: "sub/agy/opus-test", Tier: router.TierFrontier},
		{ID: "sub/codex/astra-test", Tier: router.TierFrontier},
		{ID: "openai/api-test", Tier: router.TierWorkhorse},
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRoleLLMCallerRunsSubModelsThroughTheRegistry(t *testing.T) {
	acp := &fakeSubAdapter{name: "acp"}
	caller := &roleLLMCaller{
		router:  roleLLMTestRouter(t, router.RoleConfig{Primary: "sub/agy/opus-test"}),
		api:     engine.NewAPIAdapter("http://127.0.0.1:1", "", nil),
		engines: engine.NewRegistry(acp),
	}
	out, err := caller.Query(t.Context(), "deep", "say ok", "")
	if err != nil || out != "ok from sub/agy/opus-test" || len(acp.calls) != 1 {
		t.Fatalf("deep query on a sub model: %q %v %v", out, err, acp.calls)
	}
}

func TestRoleLLMCallerMovesToTheNextModelAfterAFailure(t *testing.T) {
	acp := &fakeSubAdapter{name: "acp", fail: true}
	codex := &fakeSubAdapter{name: "codex-cli"}
	caller := &roleLLMCaller{
		router:  roleLLMTestRouter(t, router.RoleConfig{Primary: "sub/agy/opus-test", Fallbacks: []string{"sub/codex/astra-test"}}),
		api:     engine.NewAPIAdapter("http://127.0.0.1:1", "", nil),
		engines: engine.NewRegistry(acp, codex),
	}
	out, err := caller.Query(t.Context(), "deep", "say ok", "")
	if err != nil || out != "ok from sub/codex/astra-test" {
		t.Fatalf("want the fallback answer: %q %v (acp %v, codex %v)", out, err, acp.calls, codex.calls)
	}
	if len(acp.calls) != 1 || len(codex.calls) != 1 {
		t.Fatalf("each model must be called once: acp %v codex %v", acp.calls, codex.calls)
	}
}
