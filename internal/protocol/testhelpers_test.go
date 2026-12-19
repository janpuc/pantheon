package protocol

import (
	"context"
	"github.com/janpuc/pantheon/internal/usage"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/fabric"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/workflow"
)

func newTestForgeServer(t *testing.T, bearerToken string) (*Server, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	store, err := brain.OpenStore(context.Background(), brain.DriverSQLite, dir+"/test.db", dir+"/artifacts")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	mode := "none"
	if bearerToken != "" {
		mode = "token"
	}
	authenticator, err := auth.New(context.Background(), auth.Config{Mode: mode, BearerToken: bearerToken})
	if err != nil {
		t.Fatalf("auth init: %v", err)
	}
	b := brain.NewEngine(store, "", "")
	r := router.New(store, "test/model")
	fm := forge.NewManager(store, dir+"/repos", "", nil)
	blobs, _ := fabric.NewBlobStore(dir+"/blobs", fabric.IrohConfig{})
	cm := codemode.NewEngine(b, nil, nil)
	wf := workflow.NewManager(workflow.Manager{Brain: b, Router: r, Forge: fm})

	srv := &Server{
		Brain:     b,
		Router:    r,
		CodeMode:  cm,
		Engines:   engine.NewRegistry(),
		Workflows: wf,
		Forge:     fm,
		Blobs:     blobs,
		Auth:      authenticator,
		Version:   "v1.32.0",
	}
	return srv, srv.Handler()
}

func forgeRequest(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

type stubFallbackEngine struct {
	name string
	fn   func(ctx context.Context, req engine.TurnRequest, onEvent func(engine.StreamEvent)) (*engine.TurnResult, error)
}

func (s *stubFallbackEngine) Name() string { return s.name }
func (s *stubFallbackEngine) RunTurn(ctx context.Context, req engine.TurnRequest, onEvent func(engine.StreamEvent)) (*engine.TurnResult, error) {
	return s.fn(ctx, req, onEvent)
}

func newFlowTestServer(t *testing.T) (*Server, *brain.Store, http.Handler) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, filepath.Join(dir, "flow.db"), filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	eng := brain.NewEngine(store, "", "")
	r := router.New(store, "")
	if err := r.SeedConfiguredModels(ctx, "http://gw.example/v1", "http://sub.example:9090", []router.ModelConfig{
		{ID: "opencode-go/spare-model", Tier: router.TierWorkhorse},
	}); err != nil {
		t.Fatalf("SeedConfiguredModels: %v", err)
	}
	r.SetRolesConfig(router.RolesConfig{Code: router.RoleConfig{Primary: "opencode-go/spare-model"}})
	quota := usage.PlanQuota{Pool: "opencode-go", Status: usage.StatusOK, EffectiveUsedPct: 10, EffectiveRemainingPct: 90}
	r.SetQuotaLookup(func(pool string) (usage.PlanQuota, bool) {
		if pool == "opencode-go" {
			return quota, true
		}
		return usage.PlanQuota{}, false
	})
	forgeMgr := forge.NewManager(store, filepath.Join(dir, "repos"), "", nil)
	wf := workflow.NewManager(workflow.Manager{Brain: eng, Router: r, Forge: forgeMgr})
	authN, err := auth.New(ctx, auth.Config{Mode: "none"})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	srv := &Server{
		Brain: eng, Router: r, CodeMode: codemode.NewEngine(eng, nil, nil), Workflows: wf, Forge: forgeMgr,
		Auth: authN, Broker: NewBroker(), Version: "v2-r4-flow-test",
	}
	return srv, store, srv.Handler()
}
