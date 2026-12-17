package protocol

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/notify"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/runtime"
	"github.com/janpuc/pantheon/internal/workflow"
)

func TestV10PushMultiRepoSplitAndCompactAPI(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	b := brain.NewEngine(store, "", "")
	r := router.New(store, "gemini/gemini-4-neon")
	_ = r.SeedDefaultTanks(ctx, "http://gw/v1", nil)
	cm := codemode.NewEngine(b, nil, nil)
	authN, _ := auth.New(ctx, auth.Config{Mode: "none"})
	broker := NewBroker()

	vapidKeys, err := notify.GenerateVAPIDKeys("mailto:test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	wp := notify.NewWebPushNotifier(vapidKeys, StorePushAdapter{Store: store})

	wf := workflow.NewManager(workflow.Manager{
		Brain:   b,
		Router:  r,
		Engines: engine.NewRegistry(),
		Runtime: &runtime.LocalRuntime{BaseDir: t.TempDir()},
		Publish: broker.Publish,
	})
	srv := &Server{
		Brain:     b,
		Router:    r,
		CodeMode:  cm,
		Engines:   engine.NewRegistry(),
		Workflows: wf,
		Auth:      authN,
		Broker:    broker,
		WebPush:   wp,
		Version:   "v1.0.0-test",
	}
	h := srv.Handler()

	// 1. Create project, attach multi-repo list, and split into a second project.
	_ = store.UpsertProject(ctx, &brain.Project{ID: "suite", Name: "Suite", Stage: brain.StageBuilding, RepoURL: "https://github.com/octocat/demo", DefaultBranch: "main"})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/projects/suite/repos", bytes.NewBufferString(`{
		"repos": [
			{"name":"demo","url":"https://github.com/octocat/demo","default_branch":"main","role":"primary"},
			{"name":"docs","url":"https://github.com/octocat/docs","default_branch":"main","role":"docs"}
		]
	}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT repos status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/projects/suite/split", bytes.NewBufferString(`{
		"new_project_id": "suite-docs",
		"new_name": "Suite Docs",
		"repo_urls": ["https://github.com/octocat/docs"]
	}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST split status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Native Web Push endpoints (VAPID key, subscribe, unsubscribe).
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/push/vapid-public-key", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), vapidKeys.PublicKey) {
		t.Fatalf("GET vapid-public-key status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/push/subscribe", bytes.NewBufferString(`{
		"endpoint":"https://web.push.apple.com/test-sub",
		"keys":{"p256dh":"pub","auth":"sec"}
	}`)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST push/subscribe status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/push/subscribe?endpoint=https://web.push.apple.com/test-sub", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE push/subscribe status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 4. Brain AutoCompact endpoint.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/brain/compact", bytes.NewBufferString(`{"threshold":1}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST brain/compact status=%d body=%s", rec.Code, rec.Body.String())
	}
}
