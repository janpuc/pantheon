package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
	"github.com/janpuc/pantheon/internal/workflow"
)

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

func TestFlowRoutesResumeMakeLiveRulesWatchersIncidents(t *testing.T) {
	srv, store, h := newFlowTestServer(t)
	ctx := context.Background()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	landed, _ := json.Marshal(map[string]any{"summary": "Shipped the first landing"})
	if _, err := store.AppendOrderedEvent(ctx, brain.OrderedEventInput{SpaceID: "space-a", Kind: brain.EventResultLanded, Data: landed}); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		var reader *bytes.Buffer
		if body != "" {
			reader = bytes.NewBufferString(body)
		} else {
			reader = bytes.NewBuffer(nil)
		}
		req := httptest.NewRequest(method, path, reader)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Where-We-Are resume card.
	rec := call(http.MethodGet, "/api/v1/spaces/space-a/resume", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET resume status=%d body=%s", rec.Code, rec.Body.String())
	}
	var card brain.WhereWeAreCard
	if err := json.Unmarshal(rec.Body.Bytes(), &card); err != nil {
		t.Fatal(err)
	}
	if card.SpaceID != "space-a" || card.Stage != brain.StageBuilding || card.LastLanded != "Shipped the first landing" || card.Summary == "" {
		t.Fatalf("resume card = %+v", card)
	}
	if rec := call(http.MethodGet, "/api/v1/spaces/missing-space/resume", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("GET missing resume status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Spark-to-Live make-live dry run and validation.
	srv.Workflows.WorkerImage = "registry.example.org/worker:cached"
	srv.Workflows.LiveApps.GitBaseURL = "http://pantheon.example.svc.cluster.local:8080"
	srv.Workflows.LiveApps.AppsDomain = "apps.example.org"
	change, err := srv.Forge.SyncChange(ctx, &brain.ForgeChange{SpaceID: "space-a", Title: "App source", Files: map[string]string{"index.html": "Hello"}, Status: brain.ForgeStatusReady})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Forge.AutoLandChange(ctx, change.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	rec = call(http.MethodPost, "/api/v1/spaces/space-a/make-live", `{"slug":"hello-app","dry_run":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST make-live status=%d body=%s", rec.Code, rec.Body.String())
	}
	var live map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &live); err != nil {
		t.Fatal(err)
	}
	if len(live) != 4 || live["space_id"] != "space-a" || live["stage"] != "building" ||
		live["url"] != "https://hello-app.apps.example.org" || live["warning"] != "" {
		t.Fatalf("make-live result = %+v", live)
	}
	if _, ok := live["warning"]; !ok {
		t.Fatal("make-live omitted warning")
	}
	if rec := call(http.MethodPost, "/api/v1/spaces/space-a/make-live", `{"slug":"Bad Slug","dry_run":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("POST invalid make-live status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. Checked rules CRUD and instant disable.
	rec = call(http.MethodPost, "/api/v1/rules", `{"space_id":"space-a","title":"No forbidden tokens","kind":"regex_forbid","spec":{"pattern":"FORBIDDEN"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST rules status=%d body=%s", rec.Code, rec.Body.String())
	}
	var createdRule struct {
		Rule brain.CheckedRule `json:"rule"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createdRule); err != nil || createdRule.Rule.ID == "" || !createdRule.Rule.Enabled {
		t.Fatalf("created rule = %+v, %v", createdRule, err)
	}
	ruleID := createdRule.Rule.ID
	rec = call(http.MethodGet, "/api/v1/rules?space_id=space-a", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), ruleID) {
		t.Fatalf("GET rules status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodPatch, "/api/v1/rules/"+ruleID, `{"enabled":false}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("PATCH rule status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := call(http.MethodPatch, "/api/v1/rules/"+ruleID, `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH rule without enabled status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodDelete, "/api/v1/rules/"+ruleID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE rule status=%d body=%s", rec.Code, rec.Body.String())
	}
	events, err := store.ListEventsAfterSeq(ctx, 0, "space-a", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	ruleEvents := 0
	for _, ev := range events {
		if ev.Kind == brain.EventRuleUpdated {
			ruleEvents++
		}
	}
	if ruleEvents != 3 {
		t.Fatalf("rule.updated events = %d, want 3", ruleEvents)
	}

	// 4. Watchers CRUD and run.
	rec = call(http.MethodPost, "/api/v1/watchers", `{"space_id":"space-a","kind":"deps","every_sec":60,"config":{}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST watchers status=%d body=%s", rec.Code, rec.Body.String())
	}
	var createdWatcher struct {
		Watcher brain.Watcher `json:"watcher"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createdWatcher); err != nil || createdWatcher.Watcher.ID == "" || !createdWatcher.Watcher.Enabled {
		t.Fatalf("created watcher = %+v, %v", createdWatcher, err)
	}
	watcherID := createdWatcher.Watcher.ID
	rec = call(http.MethodGet, "/api/v1/watchers?space_id=space-a", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), watcherID) {
		t.Fatalf("GET watchers status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodPost, "/api/v1/watchers/"+watcherID+"/run", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST watchers run status=%d body=%s", rec.Code, rec.Body.String())
	}
	var runResult workflow.WatcherTickResult
	if err := json.Unmarshal(rec.Body.Bytes(), &runResult); err != nil || runResult.Action != "skipped" || runResult.WatcherID != watcherID {
		t.Fatalf("watcher run result = %+v, %v", runResult, err)
	}
	if rec := call(http.MethodPost, "/api/v1/watchers/missing-watcher/run", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("POST missing watcher run status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = call(http.MethodDelete, "/api/v1/watchers/"+watcherID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE watcher status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Incidents list.
	if _, err := store.RecordIncidentFinding(ctx, "space-a", "watcher-ci", "ci:space-a:red", "CI is red"); err != nil {
		t.Fatal(err)
	}
	rec = call(http.MethodGet, "/api/v1/incidents?space_id=space-a", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ci:space-a:red") {
		t.Fatalf("GET incidents status=%d body=%s", rec.Code, rec.Body.String())
	}

}
