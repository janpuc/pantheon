package workflow

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
)

func newSparkLiveManager(t *testing.T) (*Manager, *brain.Store) {
	t.Helper()
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	dir := t.TempDir()
	m.Forge = forge.NewManager(store, filepath.Join(dir, "repos"), "", nil)
	return m, store
}

func TestMakeSpaceLiveManifestRenderingAndDryRun(t *testing.T) {
	m, store := newSparkLiveManager(t)
	ctx := context.Background()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BUILDKIT_HOST", "tcp://buildkit.example:1234")
	checkCalled := false
	m.LiveCheck = func(context.Context, brain.LiveCheck, string) (LiveCheckResult, error) {
		checkCalled = true
		return LiveCheckResult{Healthy: true}, nil
	}
	result, err := m.MakeSpaceLive(ctx, MakeLiveInput{
		SpaceID: "space-a", Slug: "hello-app", Registry: "registry.example.com/apps",
		Port: 3000, HealthPath: "ready", NeedsPostgres: true, DryRun: true,
	})
	if err != nil {
		t.Fatalf("MakeSpaceLive dry run: %v", err)
	}
	if checkCalled {
		t.Fatal("dry run should not run a live check")
	}
	if result.URL != "https://hello-app.apps.pantheon.janpuc.com" {
		t.Fatalf("URL = %q", result.URL)
	}
	if !strings.HasPrefix(result.Image, "registry.example.com/apps/hello-app:") {
		t.Fatalf("Image = %q", result.Image)
	}
	if result.Built || result.Verified || !result.DryRun {
		t.Fatalf("dry run flags = %+v", result)
	}
	deploy := result.Manifests["deployment.yaml"]
	for _, want := range []string{
		"kind: Deployment", "image: " + result.Image, "containerPort: 3000", "path: /ready",
		"runAsNonRoot: true", "allowPrivilegeEscalation: false", "readOnlyRootFilesystem: true",
		"runAsUser: 10001", "drop:", "- ALL", "readinessProbe:", "livenessProbe:",
	} {
		if !strings.Contains(deploy, want) {
			t.Fatalf("deployment manifest missing %q:\n%s", want, deploy)
		}
	}
	if svc := result.Manifests["service.yaml"]; !strings.Contains(svc, "kind: Service") || !strings.Contains(svc, "targetPort: http") {
		t.Fatalf("service manifest = %s", svc)
	}
	route := result.Manifests["httproute.yaml"]
	for _, want := range []string{
		"kind: HTTPRoute", "hello-app.apps.pantheon.janpuc.com", "pantheon.io/auth: oidc-passkey",
		"pantheon.io/auth-middleware: " + sharedAuthMWName, "kind: HTTPRouteFilter", "name: " + sharedAuthMWName,
	} {
		if !strings.Contains(route, want) {
			t.Fatalf("httproute missing %q:\n%s", want, route)
		}
	}
	if db := result.Manifests["database.yaml"]; !strings.Contains(db, "kind: Cluster") || !strings.Contains(db, "database: hello-app") {
		t.Fatalf("database manifest = %s", db)
	}
	if kust := result.Manifests["kustomization.yaml"]; !strings.Contains(kust, "database.yaml") {
		t.Fatalf("kustomization missing database resource:\n%s", kust)
	}
	if flux := result.Manifests["flux-kustomization.yaml"]; !strings.Contains(flux, "path: ./deploy/pantheon-app") || !strings.Contains(flux, "kind: Kustomization") {
		t.Fatalf("flux kustomization = %s", flux)
	}
	// Dry run commits nothing and attaches no watcher.
	if watchers, err := store.ListWatchers(ctx, "space-a"); err != nil || len(watchers) != 0 {
		t.Fatalf("dry run watchers = %+v, %v", watchers, err)
	}
}

func TestMakeSpaceLiveCustomDomainAndSlugValidation(t *testing.T) {
	m, store := newSparkLiveManager(t)
	ctx := context.Background()
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	result, err := m.MakeSpaceLive(ctx, MakeLiveInput{
		SpaceID: "space-a", Slug: "notes", AppsDomain: "apps.example.com", DryRun: true,
	})
	if err != nil {
		t.Fatalf("custom domain dry run: %v", err)
	}
	if result.URL != "https://notes.apps.example.com" {
		t.Fatalf("custom domain URL = %q", result.URL)
	}
	if !strings.Contains(result.Manifests["httproute.yaml"], "notes.apps.example.com") {
		t.Fatalf("httproute did not use custom domain:\n%s", result.Manifests["httproute.yaml"])
	}
	if _, ok := result.Manifests["database.yaml"]; ok {
		t.Fatal("database manifest emitted without needs_postgres")
	}
	invalid := []string{"Upper", "-leading", "under_score", "a/b", "c" + strings.Repeat("d", 41)}
	for _, slug := range invalid {
		if _, err := m.MakeSpaceLive(ctx, MakeLiveInput{SpaceID: "space-a", Slug: slug, DryRun: true}); err == nil {
			t.Fatalf("slug %q was accepted, want validation error", slug)
		}
	}
	if _, err := m.MakeSpaceLive(ctx, MakeLiveInput{SpaceID: "space-a", Slug: "ok-1", Port: 70000, DryRun: true}); err == nil {
		t.Fatal("invalid port was accepted")
	}
}

func TestMakeSpaceLiveCommitsAttachesWatcherAndTransitionsStage(t *testing.T) {
	m, store := newSparkLiveManager(t)
	ctx := context.Background()
	t.Setenv("BUILDKIT_HOST", "")
	m.BuildKitHost = ""
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	m.LiveCheck = func(_ context.Context, check brain.LiveCheck, _ string) (LiveCheckResult, error) {
		if check.Target != "https://hello-app.apps.pantheon.janpuc.com" {
			t.Fatalf("live check target = %q", check.Target)
		}
		return LiveCheckResult{Healthy: true, Detail: "HTTP 200"}, nil
	}
	result, err := m.MakeSpaceLive(ctx, MakeLiveInput{SpaceID: "space-a", Slug: "hello-app", Registry: "registry.example.com/apps"})
	if err != nil {
		t.Fatalf("MakeSpaceLive: %v", err)
	}
	if !result.Verified || result.Built || result.Commit == "" || result.Stage != brain.StageLive {
		t.Fatalf("unexpected result: %+v", result)
	}
	files, err := m.Forge.ReadHeadFiles(ctx, "space-a")
	if err != nil {
		t.Fatalf("ReadHeadFiles: %v", err)
	}
	deploy, ok := files["deploy/pantheon-app/deployment.yaml"]
	if !ok || !strings.Contains(deploy, "image: registry.example.com/apps/hello-app:") {
		t.Fatalf("committed deployment manifest = %q", deploy)
	}
	route, ok := files["deploy/pantheon-app/httproute.yaml"]
	if !ok || !strings.Contains(route, "hello-app.apps.pantheon.janpuc.com") {
		t.Fatalf("committed httproute = %q", route)
	}
	if _, ok := files["deploy/pantheon-app/database.yaml"]; ok {
		t.Fatal("unexpected database manifest in committed bundle")
	}
	watchers, err := store.ListWatchers(ctx, "space-a")
	if err != nil || len(watchers) != 1 {
		t.Fatalf("watchers = %+v, %v", watchers, err)
	}
	if watchers[0].ID != result.WatcherID || watchers[0].Kind != "live" || !watchers[0].Enabled || watchers[0].EverySec != 300 {
		t.Fatalf("unexpected live watcher: %+v", watchers[0])
	}
	var cfg map[string]any
	if err := json.Unmarshal(watchers[0].Config, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["url"] != "https://hello-app.apps.pantheon.janpuc.com" {
		t.Fatalf("watcher config = %+v", cfg)
	}
	project, err := store.GetProject(ctx, "space-a")
	if err != nil || project.Stage != brain.StageLive {
		t.Fatalf("project stage = %+v, %v", project, err)
	}
	events, err := store.ListEventsAfterSeq(ctx, 0, "space-a", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	stageFound := false
	for _, ev := range events {
		if ev.Kind != brain.EventSpaceStage {
			continue
		}
		var data struct {
			Stage string `json:"stage"`
			URL   string `json:"url"`
		}
		if err := json.Unmarshal(ev.Data, &data); err != nil {
			t.Fatal(err)
		}
		if data.Stage == "live" && data.URL == "https://hello-app.apps.pantheon.janpuc.com" {
			stageFound = true
		}
	}
	if !stageFound {
		t.Fatalf("space.stage live event missing: %+v", events)
	}
}

func TestMakeSpaceLiveDoesNotTransitionWhenVerificationFails(t *testing.T) {
	m, store := newSparkLiveManager(t)
	ctx := context.Background()
	t.Setenv("BUILDKIT_HOST", "")
	if err := store.UpsertProject(ctx, &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	m.LiveCheck = func(context.Context, brain.LiveCheck, string) (LiveCheckResult, error) {
		return LiveCheckResult{Healthy: false, Detail: "HTTP 502"}, nil
	}
	if _, err := m.MakeSpaceLive(ctx, MakeLiveInput{SpaceID: "space-a", Slug: "hello-app"}); err == nil {
		t.Fatal("unhealthy live verification did not return an error")
	}
	project, _ := store.GetProject(ctx, "space-a")
	if project.Stage != brain.StageBuilding {
		t.Fatalf("project stage changed on failed verification: %s", project.Stage)
	}
	if watchers, _ := store.ListWatchers(ctx, "space-a"); len(watchers) != 0 {
		t.Fatalf("watcher attached on failed verification: %+v", watchers)
	}
}
