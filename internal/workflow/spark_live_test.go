//go:build e2e

package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
	"github.com/janpuc/pantheon/internal/serverconfig"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic/fake"
	kubetest "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"
)

func newSparkLiveManager(t *testing.T) (*Manager, *brain.Store) {
	t.Helper()
	models, roles := defaultWatcherRoles()
	m, store := newWatcherTestManager(t, models, roles)
	m.Forge = forge.NewManager(store, filepath.Join(t.TempDir(), "repos"), "", nil)
	m.WorkerImage = "registry.example.org/worker:cached"
	m.LiveApps = LiveAppsConfig{
		Enabled: true, GitBaseURL: "http://pantheon.example.svc.cluster.local:8080", AppsDomain: "apps.example.org",
		Credentials: auth.NewDeployCredentials([]byte("fixture-" + t.Name())),
	}
	if err := store.UpsertProject(t.Context(), &brain.Project{ID: "space-a", Name: "Space A", Stage: brain.StageBuilding}); err != nil {
		t.Fatal(err)
	}
	return m, store
}

func landLiveSource(t *testing.T, m *Manager, spaceID string, files map[string]string) string {
	t.Helper()
	change, err := m.Forge.SyncChange(t.Context(), &brain.ForgeChange{SpaceID: spaceID, Title: "App source", Files: files, Status: brain.ForgeStatusReady})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Forge.AutoLandChange(t.Context(), change.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	commit, err := m.Forge.HeadCommit(t.Context(), spaceID)
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

func TestMakeSpaceLiveManifestRenderingPerStack(t *testing.T) {
	for _, tc := range []struct {
		name, dir, build string
		command          []string
		files            map[string]string
	}{
		{"go", "/data", "mkdir -p /app/.bin\ngo build -o /app/.bin/app .", []string{"/app/.bin/app"}, map[string]string{"go.mod": "module example.org/app\n", "main.go": "// Command app.\npackage main\n\nfunc main() {}\n"}},
		{"node build", "/app", "npm ci\nnpm run build", []string{"npm", "start"}, map[string]string{"package.json": `{"scripts":{"start":"node app.js","build":"node build.js"}}`, "package-lock.json": "{}"}},
		{"node no lock", "/app", "npm install", []string{"npm", "start"}, map[string]string{"package.json": `{"scripts":{"start":"node app.js"}}`}},
		{"static", "/app", "find /app -type l -delete", []string{"sh", "-ec", `exec python3 -m http.server "$PORT"`}, map[string]string{"index.html": "Hello"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, store := newSparkLiveManager(t)
			commit := landLiveSource(t, m, "space-a", tc.files)
			result, err := m.MakeSpaceLive(t.Context(), MakeLiveInput{SpaceID: "space-a", Slug: "hello-app", DryRun: true})
			if err != nil {
				t.Fatal(err)
			}
			if result.SourceCommit != commit || result.Image != m.WorkerImage || !result.DryRun || result.Built || result.Verified || len(result.Manifests) != 4 {
				t.Fatalf("dry run result: %+v", result)
			}
			var d appsv1.Deployment
			if err := yaml.UnmarshalStrict([]byte(result.Manifests["deployment.yaml"]), &d); err != nil {
				t.Fatal(err)
			}
			p := d.Spec.Template.Spec
			if d.Namespace != "pantheon-apps" || *d.Spec.Replicas != 1 || d.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType ||
				*p.AutomountServiceAccountToken || *p.SecurityContext.RunAsUser != 1000 || *p.SecurityContext.FSGroup != 1000 || !*p.SecurityContext.RunAsNonRoot {
				t.Fatalf("deployment spec: %+v", d.Spec)
			}
			init, app := p.InitContainers[0], p.Containers[0]
			if init.WorkingDir != "/app" || app.WorkingDir != tc.dir || !reflect.DeepEqual(app.Command, tc.command) ||
				app.StartupProbe.TCPSocket.Port.IntVal != 8080 || app.StartupProbe.FailureThreshold*app.StartupProbe.PeriodSeconds != 300 ||
				app.ReadinessProbe.TCPSocket == nil || app.LivenessProbe.TCPSocket == nil {
				t.Fatalf("container commands or probes: %+v", app)
			}
			for c, memory := range map[*corev1.Container]string{&init: "2Gi", &app: "512Mi"} {
				if c.Image != m.WorkerImage || !*c.SecurityContext.ReadOnlyRootFilesystem || *c.SecurityContext.AllowPrivilegeEscalation ||
					!reflect.DeepEqual(c.SecurityContext.Capabilities.Drop, []corev1.Capability{"ALL"}) ||
					len(c.VolumeMounts) != 3 || c.VolumeMounts[2].MountPath != "/data" || c.Resources.Limits.Memory().String() != memory ||
					c.Resources.Limits.StorageEphemeral().IsZero() {
					t.Fatalf("container isolation: %+v", *c)
				}
			}
			if p.EnableServiceLinks == nil || *p.EnableServiceLinks || p.AutomountServiceAccountToken == nil || *p.AutomountServiceAccountToken ||
				p.SecurityContext.SeccompProfile == nil || p.SecurityContext.RunAsNonRoot == nil || !*p.SecurityContext.RunAsNonRoot {
				t.Fatalf("pod isolation: %+v", p)
			}
			for _, v := range p.Volumes {
				if v.EmptyDir != nil && v.EmptyDir.SizeLimit == nil {
					t.Fatalf("emptyDir %s has no size limit", v.Name)
				}
			}
			initEnv := map[string]corev1.EnvVar{}
			for _, env := range init.Env {
				initEnv[env.Name] = env
			}
			if initEnv["LIVE_BUILD"].Value != tc.build || initEnv["LIVE_COMMIT"].Value != commit ||
				initEnv["LIVE_GIT_URL"].Value != m.LiveApps.GitBaseURL+"/git/space-a.git" || initEnv["LIVE_GIT_CREDENTIAL"].ValueFrom.SecretKeyRef.Name != "hello-app" ||
				initEnv["PORT"].Value != "8080" || initEnv["DATA_DIR"].Value != "/data" {
				t.Fatalf("init env: %+v", initEnv)
			}
			for _, env := range app.Env {
				if env.ValueFrom != nil {
					t.Fatal("runtime container must not receive the deploy credential")
				}
			}
			var pvc corev1.PersistentVolumeClaim
			if err := yaml.UnmarshalStrict([]byte(result.Manifests["pvc.yaml"]), &pvc); err != nil || pvc.Spec.StorageClassName != nil || pvc.Spec.Resources.Requests.Storage().String() != "1Gi" {
				t.Fatalf("claim: %+v, %v", pvc, err)
			}
			route := result.Manifests["httproute.yaml"]
			for _, want := range []string{"hello-app.apps.example.org", "name: envoy-internal", "namespace: network", "port: 80"} {
				if !strings.Contains(route, want) {
					t.Fatalf("HTTPRoute missing %q", want)
				}
			}
			if strings.Contains(route, "filters:") || strings.Contains(route, "sectionName:") {
				t.Fatal("unexpected HTTPRoute filters or section")
			}
			if head, _ := m.Forge.HeadCommit(t.Context(), "space-a"); head != commit {
				t.Fatal("dry run changed HEAD")
			}
			if watchers, _ := store.ListWatchers(t.Context(), "space-a"); len(watchers) != 0 {
				t.Fatal("dry run attached a watcher")
			}
		})
	}
}

func fakeLiveApps(t *testing.T, m *Manager, availableAfter int) *fake.FakeDynamicClient {
	t.Helper()
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		liveDeployments: "DeploymentList", liveServices: "ServiceList", liveClaims: "PersistentVolumeClaimList", liveSecrets: "SecretList", liveRoutes: "HTTPRouteList",
	})
	m.LiveApps.Client = client
	client.PrependReactor("patch", "*", func(action kubetest.Action) (bool, runtime.Object, error) {
		patch := action.(kubetest.PatchActionImpl)
		opts := patch.GetPatchOptions()
		if patch.GetPatchType() != types.ApplyPatchType || opts.FieldManager != "pantheon" || patch.GetNamespace() != m.LiveApps.withDefaults().Namespace {
			return true, nil, errors.New("expected server-side apply in apps namespace as pantheon")
		}
		// Model a field another manager owns: a non-forced apply conflicts.
		if opts.Force == nil || !*opts.Force {
			return true, nil, apierrors.NewConflict(action.GetResource().GroupResource(), patch.GetName(), errors.New("spec.replicas is owned by kubectl"))
		}
		obj := &unstructured.Unstructured{}
		if err := obj.UnmarshalJSON(patch.GetPatch()); err != nil {
			return true, nil, err
		}
		obj.SetUID(types.UID(obj.GetKind() + "-" + obj.GetName()))
		obj.SetGeneration(2)
		if _, err := client.Tracker().Get(action.GetResource(), action.GetNamespace(), obj.GetName()); apierrors.IsNotFound(err) {
			return true, obj, client.Tracker().Create(action.GetResource(), obj, action.GetNamespace())
		}
		return true, obj, client.Tracker().Update(action.GetResource(), obj, action.GetNamespace())
	})
	gets := 0
	client.PrependReactor("get", "deployments", func(action kubetest.Action) (bool, runtime.Object, error) {
		obj, err := client.Tracker().Get(action.GetResource(), action.GetNamespace(), action.(kubetest.GetAction).GetName())
		if err != nil {
			return true, nil, err
		}
		gets++
		d := obj.(*unstructured.Unstructured)
		generation := d.GetGeneration() - 1
		if gets >= availableAfter {
			generation = d.GetGeneration()
		}
		d.Object["status"] = map[string]any{
			"observedGeneration": generation, "updatedReplicas": int64(1), "availableReplicas": int64(1),
			"conditions": []any{map[string]any{"type": "Available", "status": "True"}},
		}
		return true, d, nil
	})
	return client
}

type liveHTTPFunc func(*http.Request) (*http.Response, error)

func (f liveHTTPFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestMakeSpaceLiveAppliesWaitsAndWarnsOnPublicFailure(t *testing.T) {
	m, store := newSparkLiveManager(t)
	m.LiveApps.Namespace, m.LiveApps.AppsDomain = "app-test", "apps.example.org"
	m.LiveApps.GatewayNamespace, m.LiveApps.GatewayName = "edge", "internal"
	m.LiveApps.StorageClass, m.LiveApps.StorageSize = "fixture-storage", "2Gi"
	commit := landLiveSource(t, m, "space-a", map[string]string{"index.html": "Hello", liveDeployPath + "/flux-kustomization.yaml": "old"})
	fake := fakeLiveApps(t, m, 2)
	var checked []string
	m.LiveApps.httpClient = &http.Client{Transport: liveHTTPFunc(func(r *http.Request) (*http.Response, error) {
		checked = append(checked, r.URL.String())
		if r.URL.Scheme == "https" {
			return nil, errors.New("DNS not ready")
		}
		var polls int
		for _, action := range fake.Actions() {
			if action.Matches("get", "deployments") {
				polls++
			}
		}
		if polls < 3 {
			t.Error("Service was probed before the available generation was observed")
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	result, err := m.MakeSpaceLive(t.Context(), MakeLiveInput{SpaceID: "space-a", Slug: "hello-app"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Verified || result.Built || result.Stage != brain.StageLive || result.Commit == "" || result.SourceCommit != commit || !strings.Contains(result.Warning, "DNS not ready") {
		t.Fatalf("result: %+v", result)
	}
	wantChecks := []string{"http://hello-app.app-test.svc.cluster.local/", "https://hello-app.apps.example.org"}
	if !reflect.DeepEqual(checked, wantChecks) {
		t.Fatalf("checked %v, want %v", checked, wantChecks)
	}
	for _, resource := range []schema.GroupVersionResource{liveDeployments, liveServices, liveClaims, liveRoutes, liveSecrets} {
		obj, err := fake.Resource(resource).Namespace("app-test").Get(t.Context(), result.Slug, metav1.GetOptions{})
		if err != nil || obj.GetLabels()[liveOwnerLabel] != liveOwner("space-a") {
			t.Fatalf("applied %s: %v", resource, err)
		}
	}
	if !strings.Contains(result.Manifests["pvc.yaml"], "storageClassName: fixture-storage") || !strings.Contains(result.Manifests["pvc.yaml"], "storage: 2Gi") ||
		!strings.Contains(result.Manifests["httproute.yaml"], "namespace: edge") || !strings.Contains(result.Manifests["httproute.yaml"], "name: internal") {
		t.Fatal("configured storage or Gateway not rendered")
	}
	files, err := m.Forge.ReadHeadFiles(t.Context(), "space-a")
	if _, legacy := files[liveDeployPath+"/flux-kustomization.yaml"]; err != nil || legacy {
		t.Fatalf("obsolete manifests not removed: %v", err)
	}
	for path, manifest := range result.Manifests {
		if files[liveDeployPath+"/"+path] != manifest || strings.Contains(manifest, m.LiveApps.Credentials.ForSpace("space-a")) {
			t.Fatalf("manifest %s was not recorded safely", path)
		}
	}
	watchers, err := store.ListWatchers(t.Context(), "space-a")
	if err != nil || len(watchers) != 1 || watchers[0].ID != result.WatcherID || !watchers[0].Enabled || watchers[0].EverySec != 300 {
		t.Fatalf("watchers: %+v, %v", watchers, err)
	}
	events, err := store.ListEventsAfterSeq(t.Context(), 0, "space-a", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		var data map[string]any
		if event.Kind == brain.EventSpaceStage && json.Unmarshal(event.Data, &data) == nil && data["stage"] == "live" && data["warning"] == result.Warning {
			found = true
		}
	}
	if !found {
		t.Fatal("live stage event with warning is missing")
	}
	if err := m.RemoveSpaceLive(t.Context(), "space-a"); err != nil {
		t.Fatal(err)
	}
	for _, resource := range []schema.GroupVersionResource{liveDeployments, liveServices, liveClaims, liveRoutes, liveSecrets} {
		if _, err := fake.Resource(resource).Namespace("app-test").Get(t.Context(), result.Slug, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("resource %s not removed: %v", resource, err)
		}
	}
	project, _ := store.GetProject(t.Context(), "space-a")
	watchers, _ = store.ListWatchers(t.Context(), "space-a")
	if project.Stage != brain.StageBuilding || len(watchers) != 0 {
		t.Fatalf("stage=%s watchers=%+v", project.Stage, watchers)
	}
}

func TestMakeSpaceLiveRejectsUnknownStackWithoutKubernetesWrites(t *testing.T) {
	m, _ := newSparkLiveManager(t)
	commit := landLiveSource(t, m, "space-a", map[string]string{"README.md": "Not an app"})
	fake := fakeLiveApps(t, m, 1)
	if result, err := m.MakeSpaceLive(t.Context(), MakeLiveInput{SpaceID: "space-a"}); result != nil || !errors.Is(err, errLiveStack) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if head, _ := m.Forge.HeadCommit(t.Context(), "space-a"); head != commit || len(fake.Actions()) != 0 {
		t.Fatal("unsupported app changed HEAD or touched Kubernetes")
	}
}

func TestMakeSpaceLiveDoesNotTransitionWhenVerificationFails(t *testing.T) {
	for _, available := range []bool{false, true} {
		t.Run(fmt.Sprintf("available=%t", available), func(t *testing.T) {
			m, store := newSparkLiveManager(t)
			landLiveSource(t, m, "space-a", map[string]string{"index.html": "Hello"})
			after := 1000
			if available {
				after = 1
			}
			fakeLiveApps(t, m, after)
			m.LiveApps.waitTimeout = 20 * time.Millisecond
			checks := 0
			m.LiveApps.httpClient = &http.Client{Transport: liveHTTPFunc(func(r *http.Request) (*http.Response, error) {
				checks++
				return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader(""))}, nil
			})}
			result, err := m.MakeSpaceLive(t.Context(), MakeLiveInput{SpaceID: "space-a"})
			if err == nil || result.Verified || available != (checks == 1) {
				t.Fatalf("result=%+v err=%v checks=%d", result, err, checks)
			}
			project, _ := store.GetProject(t.Context(), "space-a")
			watchers, _ := store.ListWatchers(t.Context(), "space-a")
			if project.Stage != brain.StageBuilding || len(watchers) != 0 {
				t.Fatalf("stage=%s watchers=%+v", project.Stage, watchers)
			}
		})
	}
}

func TestAutoLiveSparkBuildLeavesBuildSuccessfulOnDeploymentFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondBundle(w, "Build a web app", map[string]string{"main.go": "package main\n", "index.html": "Hello"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	m.WorkerImage = "registry.example.org/worker:cached"
	m.LiveApps = LiveAppsConfig{Enabled: true, GitBaseURL: "http://pantheon.example.svc.cluster.local:8080", AppsDomain: "apps.example.org"}
	if _, err := m.Brain.Store.SetProjectDelivery(t.Context(), "test-space", brain.DeliveryLand); err != nil {
		t.Fatal(err)
	}
	task := &brain.Task{ProjectID: "test-space", Title: "Spark", Kind: brain.TaskKindSpark}
	if err := m.Brain.Store.CreateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	in := testBuildInput(t, m, "Build a web app")
	in.JournalVersion, in.TaskID, in.Mode = sparkLiveJournalVersion, task.ID, serverconfig.WorkerModeBundle
	if _, err := m.Forge.EnsureRepo(t.Context(), in.ProjectID); err != nil {
		t.Fatal(err)
	}
	base, err := m.Forge.HeadCommit(t.Context(), in.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	in.BaseCommit = base
	verdict, err := m.executeRunSteps(t.Context(), in, nil)
	if err != nil || !verdict.Success {
		t.Fatalf("build: %+v, %v", verdict, err)
	}
	if err := m.deployLandedRun(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	steps, _ := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
	last := steps[len(steps)-1]
	run, _ := m.Brain.Store.GetRun(t.Context(), in.RunID)
	project, _ := m.Brain.Store.GetProject(t.Context(), in.ProjectID)
	if last.StepName != "spark_to_live" || !strings.Contains(last.Summary, "Could not go live:") || run.Status != "succeeded" || project.Stage != brain.StageShipping {
		t.Fatalf("step=%+v run=%s stage=%s", last, run.Status, project.Stage)
	}
}

func TestAutoLiveRemovesAFirstDeployThatNeverBecomesHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondBundle(w, "Build a web app", map[string]string{"main.go": "package main\n", "index.html": "Hello"})
	}))
	defer srv.Close()
	m := buildTestManager(t, srv)
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	m.WorkerImage = "registry.example.org/worker:cached"
	m.LiveApps = LiveAppsConfig{Enabled: true, GitBaseURL: "http://pantheon.example.svc.cluster.local:8080", AppsDomain: "apps.example.org"}
	m.LiveApps.Credentials = auth.NewDeployCredentials([]byte("fixture-" + t.Name()))
	fake := fakeLiveApps(t, m, 1000)
	m.LiveApps.waitTimeout = 20 * time.Millisecond
	if _, err := m.Brain.Store.SetProjectDelivery(t.Context(), "test-space", brain.DeliveryLand); err != nil {
		t.Fatal(err)
	}
	task := &brain.Task{ProjectID: "test-space", Title: "Spark", Kind: brain.TaskKindSpark}
	if err := m.Brain.Store.CreateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	in := testBuildInput(t, m, "Build a web app")
	in.JournalVersion, in.TaskID, in.Mode = sparkLiveJournalVersion, task.ID, serverconfig.WorkerModeBundle
	if _, err := m.Forge.EnsureRepo(t.Context(), in.ProjectID); err != nil {
		t.Fatal(err)
	}
	base, err := m.Forge.HeadCommit(t.Context(), in.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	in.BaseCommit = base
	verdict, err := m.executeRunSteps(t.Context(), in, nil)
	if err != nil || !verdict.Success {
		t.Fatalf("build: %+v, %v", verdict, err)
	}
	if err := m.deployLandedRun(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	steps, _ := m.Brain.Store.ListRunSteps(t.Context(), in.RunID)
	last := steps[len(steps)-1]
	project, _ := m.Brain.Store.GetProject(t.Context(), in.ProjectID)
	if last.StepName != "spark_to_live" || !strings.Contains(last.Summary, "The failed app was removed") || project.Stage != brain.StageShipping {
		t.Fatalf("step=%+v stage=%s", last, project.Stage)
	}
	for _, gvr := range []schema.GroupVersionResource{liveDeployments, liveServices, liveRoutes, liveSecrets, liveClaims} {
		list, err := fake.Resource(gvr).Namespace(m.LiveApps.withDefaults().Namespace).List(t.Context(), metav1.ListOptions{})
		if err != nil || len(list.Items) != 0 {
			t.Fatalf("%s left behind: %v %v", gvr.Resource, list, err)
		}
	}
}

func TestSparkToLiveStepIsGatedByJournalVersion(t *testing.T) {
	m, _ := newSparkLiveManager(t)
	var names []string
	step := func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
		names = append(names, name)
		return nil, nil
	}
	m.sparkToLiveStep(RunInput{ProjectID: "space-a", TaskID: "task", JournalVersion: deliveryJournalVersion}, step)
	if len(names) != 0 {
		t.Fatalf("journal version %d replayed a new step: %v", deliveryJournalVersion, names)
	}
	m.sparkToLiveStep(RunInput{ProjectID: "space-a", JournalVersion: sparkLiveJournalVersion}, step)
	if len(names) != 0 {
		t.Fatalf("a run without a Spark task ran the step: %v", names)
	}
	m.sparkToLiveStep(RunInput{ProjectID: "space-a", TaskID: "task", JournalVersion: sparkLiveJournalVersion}, step)
	if !reflect.DeepEqual(names, []string{"spark_to_live"}) {
		t.Fatalf("steps %v", names)
	}
}

func TestMakeSpaceLiveRepeatIsIdempotent(t *testing.T) {
	m, _ := newSparkLiveManager(t)
	landLiveSource(t, m, "space-a", map[string]string{"index.html": "Hello"})
	fake := fakeLiveApps(t, m, 1)
	m.LiveApps.httpClient = &http.Client{Transport: liveHTTPFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	first, err := m.MakeSpaceLive(t.Context(), MakeLiveInput{SpaceID: "space-a", Slug: "hello-app"})
	if err != nil {
		t.Fatal(err)
	}
	head, _ := m.Forge.HeadCommit(t.Context(), "space-a")
	deployment, err := fake.Resource(liveDeployments).Namespace(m.LiveApps.withDefaults().Namespace).Get(t.Context(), "hello-app", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	firstSpec, _ := json.Marshal(deployment.Object["spec"])
	second, err := m.MakeSpaceLive(t.Context(), MakeLiveInput{SpaceID: "space-a", Slug: "hello-app"})
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := m.Forge.HeadCommit(t.Context(), "space-a"); again != head {
		t.Fatalf("a repeat make-live made a commit: %s then %s", head, again)
	}
	deployment, _ = fake.Resource(liveDeployments).Namespace(m.LiveApps.withDefaults().Namespace).Get(t.Context(), "hello-app", metav1.GetOptions{})
	secondSpec, _ := json.Marshal(deployment.Object["spec"])
	if !bytes.Equal(firstSpec, secondSpec) || first.SourceCommit != second.SourceCommit {
		t.Fatalf("a repeat make-live changed the pod template, which would roll out again")
	}
	// A source change after the record is a new rollout.
	landLiveSource(t, m, "space-a", map[string]string{"index.html": "Hello again"})
	third, err := m.MakeSpaceLive(t.Context(), MakeLiveInput{SpaceID: "space-a", Slug: "hello-app"})
	if err != nil || third.SourceCommit == second.SourceCommit {
		t.Fatalf("a new source commit must deploy: %+v %v", third, err)
	}
}

func TestMakeSpaceLiveRejectsAGoLibrary(t *testing.T) {
	m, _ := newSparkLiveManager(t)
	commit := landLiveSource(t, m, "space-a", map[string]string{
		"go.mod": "module example.com/calc\n", "calc.go": "package calc\n\nfunc Add(a, b int) int { return a + b }\n",
		"main_test.go": "package main\n",
	})
	fake := fakeLiveApps(t, m, 1)
	result, err := m.MakeSpaceLive(t.Context(), MakeLiveInput{SpaceID: "space-a"})
	if result != nil || !errors.Is(err, errLiveStack) || !strings.Contains(err.Error(), "library") {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if head, _ := m.Forge.HeadCommit(t.Context(), "space-a"); head != commit || len(fake.Actions()) != 0 {
		t.Fatal("a Go library changed HEAD or touched Kubernetes")
	}
}

// TestMakeSpaceLiveWaitsForTheServiceToCatchUp checks that a refused connection right after the
// Deployment turns Available is tried again until the Service answers, while an HTTP error
// answer stays final.
func TestMakeSpaceLiveWaitsForTheServiceToCatchUp(t *testing.T) {
	m, _ := newSparkLiveManager(t)
	landLiveSource(t, m, "space-a", map[string]string{"index.html": "Hello"})
	fakeLiveApps(t, m, 1)
	m.LiveApps.settleWindow, m.LiveApps.settleEvery = 2*time.Second, time.Millisecond
	inCluster := 0
	m.LiveApps.httpClient = &http.Client{Transport: liveHTTPFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme == "http" {
			inCluster++
			if inCluster < 3 {
				return nil, errors.New("dial tcp 10.43.0.1:80: connect: connection refused")
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	result, err := m.MakeSpaceLive(t.Context(), MakeLiveInput{SpaceID: "space-a"})
	if err != nil || !result.Verified || inCluster != 3 {
		t.Fatalf("result=%+v err=%v in-cluster checks=%d", result, err, inCluster)
	}

	m.LiveApps.settleWindow = 20 * time.Millisecond
	refused := 0
	m.LiveApps.httpClient = &http.Client{Transport: liveHTTPFunc(func(r *http.Request) (*http.Response, error) {
		refused++
		return nil, errors.New("connect: connection refused")
	})}
	if _, err := m.MakeSpaceLive(t.Context(), MakeLiveInput{SpaceID: "space-a"}); err == nil || refused < 2 {
		t.Fatalf("expected the check to give up after the window, err=%v tries=%d", err, refused)
	}
}
