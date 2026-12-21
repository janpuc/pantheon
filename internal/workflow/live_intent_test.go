//go:build e2e

package workflow

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/serverconfig"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"go.yaml.in/yaml/v3"
)

func TestLiveIntentResumesAfterLanding(t *testing.T) {
	for _, delivery := range []brain.DeliveryMode{brain.DeliveryLand, brain.DeliveryManual} {
		t.Run(string(delivery), func(t *testing.T) {
			ctx := t.Context()
			llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				respondBundle(w, "Built a site", map[string]string{"index.html": "<h1>Hi</h1>"})
			}))
			defer llm.Close()
			m, _ := newSparkLiveManager(t)
			m.LLM = buildTestManager(t, llm).LLM
			m.Runtime = &freshLocalRuntime{root: t.TempDir()}
			fake := fakeLiveApps(t, m, 1)
			m.LiveApps.httpClient = okLiveHTTP()
			if _, err := m.Brain.Store.SetProjectDelivery(ctx, "space-a", delivery); err != nil {
				t.Fatal(err)
			}
			var in RunInput
			m.RunExecutor = func(dispatch RunInput) { in = dispatch }
			run, err := m.StartRun(ctx, RunInput{
				ProjectID: "space-a", Brief: "Build and go live", Live: true, Mode: serverconfig.WorkerModeBundle,
				Origin:  &brain.RunOrigin{TurnID: "chat-turn"},
				Sensors: []brain.SensorSpec{{Name: "page exists", Command: []string{"test", "-f", "index.html"}}},
			})
			if err != nil || run.ID != in.RunID || !in.Live || in.JournalVersion != liveIntentJournalVersion {
				t.Fatalf("dispatch = %+v, %v", in, err)
			}

			if delivery == brain.DeliveryManual {
				m.runDurably(ctx, in)
			} else {
				// Stop after the build lands but before its live step, as if the server crashed.
				verdict, err := m.executeRunSteps(ctx, in, m.journaledStep(ctx, run.ID))
				if err != nil || verdict == nil || !verdict.Success {
					t.Fatalf("build = %+v, %v", verdict, err)
				}
			}
			if len(fake.Actions()) != 0 {
				t.Fatal("deployment started before the live step")
			}
			window := time.Time{}
			if delivery == brain.DeliveryManual {
				ready, err := m.Brain.Store.GetForgeChangeByRun(ctx, run.ID)
				if err != nil || ready.Status != brain.ForgeStatusReady {
					t.Fatalf("change did not wait for review: %+v, %v", ready, err)
				}
				if pending, err := m.Brain.Store.ListResumableRuns(ctx, time.Time{}, 20); err != nil || len(pending) != 0 {
					t.Fatalf("waiting intent should not be replayed before landing: %+v, %v", pending, err)
				}
				if _, err := m.Forge.LandChange(ctx, ready.ID); err != nil {
					t.Fatal(err)
				}
				window = time.Now().Add(time.Hour)
			}
			pending, err := m.Brain.Store.ListResumableRuns(ctx, window, 20)
			if err != nil || len(pending) != 1 {
				t.Fatalf("resumable = %+v, %v", pending, err)
			}
			var resumed RunInput
			if err := json.Unmarshal([]byte(pending[0].Input), &resumed); err != nil || !resumed.Live {
				t.Fatalf("resumed input = %+v, %v", resumed, err)
			}
			m.runDurably(ctx, resumed)
			project, err := m.Brain.Store.GetProject(ctx, "space-a")
			if err != nil || project.LiveURL != "https://space-a.apps.example.org" || project.StageLabel != "Live" {
				t.Fatalf("Space did not go live: %+v, %v", project, err)
			}
			steps, err := m.Brain.Store.ListRunSteps(ctx, run.ID)
			if err != nil || len(steps) == 0 || steps[len(steps)-1].StepName != "spark_to_live" || steps[len(steps)-1].Status != "done" {
				t.Fatalf("live step missing: %+v, %v", steps, err)
			}
			if pending, err := m.Brain.Store.ListResumableRuns(ctx, time.Time{}, 20); err != nil || len(pending) != 0 {
				t.Fatalf("dispatch did not complete: %+v, %v", pending, err)
			}
			assertLiveStreamCard(t, m, "", "space-a", project.LiveURL, "chat-turn")
			assertLiveStreamCard(t, m, "space-a", "space-a", project.LiveURL, "")
		})
	}
}

func TestLiveSpaceRedeploysAfterLaterLanding(t *testing.T) {
	ctx := t.Context()
	m, store := newSparkLiveManager(t)
	m.LiveApps.httpClient = okLiveHTTP()
	fake := fakeLiveApps(t, m, 1)
	landLiveSource(t, m, "space-a", map[string]string{"index.html": "First page"})
	first, err := m.MakeSpaceLive(ctx, MakeLiveInput{SpaceID: "space-a", Slug: "demo-app"})
	if err != nil {
		t.Fatal(err)
	}
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		respondBundle(w, "Updated the site", map[string]string{"index.html": "Second page"})
	}))
	defer llm.Close()
	m.LLM = buildTestManager(t, llm).LLM
	m.Runtime = &freshLocalRuntime{root: t.TempDir()}
	if _, err := store.SetProjectDelivery(ctx, "space-a", brain.DeliveryLand); err != nil {
		t.Fatal(err)
	}
	m.RunExecutor = func(in RunInput) { m.runDurably(ctx, in) }
	run, err := m.StartRun(ctx, RunInput{
		ProjectID: "space-a", Brief: "Update the page", Mode: serverconfig.WorkerModeBundle,
		Sensors: []brain.SensorSpec{{Name: "page exists", Command: []string{"test", "-f", "index.html"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	change, err := store.GetForgeChangeByRun(ctx, run.ID)
	if err != nil || change.Status != brain.ForgeStatusLanded {
		t.Fatalf("second change did not land: %+v, %v", change, err)
	}
	deployed := func() string {
		obj, err := fake.Resource(liveDeployments).Namespace(m.LiveApps.withDefaults().Namespace).Get(ctx, first.Slug, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := yaml.Marshal(obj.Object)
		if err != nil {
			t.Fatal(err)
		}
		return recordedLiveCommit(string(raw))
	}
	if got := deployed(); got == "" || got != change.PostLandOpID || got == first.SourceCommit {
		t.Fatalf("deployment commit = %q, want %q", got, change.PostLandOpID)
	}

	// A landing outside a worker run is reconciled by the same live watcher.
	third := landLiveSource(t, m, "space-a", map[string]string{"index.html": "Third page"})
	if result, err := m.RunWatcherByID(ctx, first.WatcherID); err != nil || result.Action != "redeployed" {
		t.Fatalf("redeploy watcher = %+v, %v", result, err)
	}
	if got := deployed(); got != third {
		t.Fatalf("watcher deployed %q, want %q", got, third)
	}
	assertLiveStreamCard(t, m, "space-a", "space-a", first.URL, "")

	if err := m.RemoveSpaceLive(ctx, "space-a"); err != nil {
		t.Fatal(err)
	}
	project, err := store.GetProject(ctx, "space-a")
	if err != nil || project.LiveURL != "" || project.Stage != brain.StageBuilding {
		t.Fatalf("Space did not clear its live URL: %+v, %v", project, err)
	}
	deployments, err := fake.Resource(liveDeployments).Namespace(m.LiveApps.withDefaults().Namespace).List(ctx, metav1.ListOptions{})
	if err != nil || len(deployments.Items) != 0 {
		t.Fatalf("custom app deployment remained after removal: %+v, %v", deployments, err)
	}
}

func okLiveHTTP() *http.Client {
	return &http.Client{Transport: liveHTTPFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
}

func assertLiveStreamCard(t *testing.T, m *Manager, project, space, url, turn string) {
	t.Helper()
	events, err := m.Brain.Store.ListEvents(t.Context(), project, 100)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range events {
		var card brain.RunCard
		if event.Kind != brain.EventRunCard || json.Unmarshal([]byte(event.Payload), &card) != nil || card.State != "live" {
			continue
		}
		count++
		if card.SpaceID != space || card.URL != url || card.TurnID != turn || card.Text == "" {
			t.Fatalf("unexpected live card: %+v", card)
		}
	}
	if count != 1 {
		t.Fatalf("got %d live cards, want exactly one", count)
	}
}
