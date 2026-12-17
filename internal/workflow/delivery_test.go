package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/serverconfig"
)

func TestVerifiedRunUsesSpaceDeliveryMode(t *testing.T) {
	for _, tc := range []struct {
		delivery brain.DeliveryMode
		status   brain.ForgeChangeStatus
		outcome  string
	}{
		{brain.DeliveryAuto, brain.ForgeStatusLanded, "delivered"},
		{brain.DeliveryReview, brain.ForgeStatusReady, "ready"},
	} {
		t.Run(string(tc.delivery), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				respondBundle(w, "Add a Go entry point", map[string]string{"main.go": "package main\n"})
			}))
			defer srv.Close()
			m := buildTestManager(t, srv)
			if _, err := m.Brain.Store.SetProjectDelivery(t.Context(), "test-space", tc.delivery); err != nil {
				t.Fatal(err)
			}
			in := testBuildInput(t, m, "Add a Go entry point")
			in.Origin = &brain.RunOrigin{SessionID: "conversation", ProjectID: "mounted", TurnID: "turn"}
			verdict, err := m.executeRunSteps(t.Context(), in, nil)
			if err != nil || !verdict.Success {
				t.Fatalf("verification: %+v %v", verdict, err)
			}
			ch, err := m.Brain.Store.GetForgeChangeByRun(t.Context(), in.RunID)
			if err != nil || ch.Status != tc.status || tc.delivery == brain.DeliveryAuto && ch.StatusActor != "pantheon" {
				t.Fatalf("change: %+v %v", ch, err)
			}
			files, err := m.Forge.ReadHeadFiles(t.Context(), in.ProjectID)
			if err != nil || (files["main.go"] != "") != (tc.delivery == brain.DeliveryAuto) {
				t.Fatalf("main: %+v %v", files, err)
			}
			items, err := m.Brain.Store.ListEvents(t.Context(), "conversation", "mounted", 10)
			if err != nil || len(items) != 2 || items[0].Kind != brain.EventRunCard || items[1].Kind != brain.EventRunCard {
				t.Fatalf("conversation: %+v %v", items, err)
			}
			var started, outcome brain.RunCard
			_ = json.Unmarshal(items[0].Payload, &started)
			_ = json.Unmarshal(items[1].Payload, &outcome)
			if started.State != "started" || outcome.State != tc.outcome || outcome.ChangeNumber != ch.Number || outcome.TurnID != "turn" || outcome.DiffStat == "" {
				t.Fatalf("unexpected conversation cards: %+v %+v", started, outcome)
			}
		})
	}
}

func TestRedCIStartsOneRepairThenReverts(t *testing.T) {
	for _, failRepairBuild := range []bool{false, true} {
		t.Run(fmt.Sprintf("repair-verification-fails=%t", failRepairBuild), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Messages []struct{ Content string } }
				_ = json.NewDecoder(r.Body).Decode(&req)
				for _, msg := range req.Messages {
					if strings.Contains(msg.Content, "Repair the GitHub CI failures") {
						if !strings.Contains(msg.Content, "Failing job: integration") || !strings.Contains(msg.Content, "check log tail") {
							t.Error("repair brief lost the failing job and log tail")
						}
						if failRepairBuild {
							respondBundle(w, "No patch", nil)
						} else {
							respondBundle(w, "Repair CI", map[string]string{"main.go": "package main\n// Try a repair.\n"})
						}
						return
					}
				}
				respondBundle(w, "Add a Go entry point", map[string]string{"main.go": "package main\n"})
			}))
			defer srv.Close()
			m := buildTestManager(t, srv)
			m.Runtime = &freshLocalRuntime{root: t.TempDir()}
			m.CIPollInterval, m.CIWatchTimeout = 5*time.Millisecond, 10*time.Second
			ctx := t.Context()
			in := testBuildInput(t, m, "Add a Go entry point")
			in.JournalVersion, in.Mode = deliveryJournalVersion, serverconfig.WorkerModeBundle
			in.Origin = &brain.RunOrigin{SessionID: "conversation"}
			repo, err := m.Forge.EnsureRepo(ctx, in.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			base, err := m.Forge.HeadCommit(ctx, in.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			in.BaseCommit = base
			remote := filepath.Join(t.TempDir(), "mirror.git")
			git := func(args ...string) string {
				t.Helper()
				out, err := exec.CommandContext(ctx, "git", args...).CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %s %v", args, out, err)
				}
				return strings.TrimSpace(string(out))
			}
			git("clone", "--bare", repo, remote)
			m.Forge.MirrorEndpoint = func(context.Context, string) (string, error) { return remote, nil }
			if err := m.Brain.Store.UpsertProject(ctx, &brain.Project{ID: in.ProjectID, Delivery: brain.DeliveryAuto, RepoURL: "https://github.com/example/fixture.git"}); err != nil {
				t.Fatal(err)
			}
			var watched []string
			m.CheckCommitCI = func(_ context.Context, slug, sha string) (CIResult, error) {
				if slug != "example/fixture" || sha != git("--git-dir", remote, "rev-parse", "refs/heads/main") {
					t.Errorf("CI watched the wrong commit: %s %s", slug, sha)
				}
				watched = append(watched, sha)
				return CIResult{Complete: true, Failures: []CICheckFailure{{Name: "integration", LogTail: "check log tail"}}}, nil
			}
			if v, err := m.executeRunSteps(ctx, in, nil); err != nil || !v.Success {
				t.Fatalf("original run: %+v %v", v, err)
			}
			journal := make(map[string][]byte)
			step := func(name string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
				if result, ok := journal[name]; ok {
					return result, nil
				}
				result, err := fn(ctx)
				if err == nil {
					journal[name] = result
				}
				return result, err
			}
			sleep := func(delay time.Duration) error { time.Sleep(delay); return ctx.Err() }
			if err := m.followDeliveryCI(in, step, sleep); err != nil {
				t.Fatal(err)
			}
			if err := m.followDeliveryCI(in, step, sleep); err != nil {
				t.Fatalf("journal replay: %v", err)
			}
			m.followDeliveryCIInline(ctx, in)
			wantChecks := 2
			if failRepairBuild {
				wantChecks = 1
			}
			if len(watched) != wantChecks {
				t.Fatalf("checks watched: %v", watched)
			}
			ch, err := m.Brain.Store.GetForgeChangeByRun(ctx, in.RunID)
			if err != nil || ch.Status != brain.ForgeStatusReady || ch.StatusActor != "pantheon" {
				t.Fatalf("original was not reverted: %+v %v", ch, err)
			}
			events, err := m.Brain.Store.ListDeliveryEvents(ctx, ch.ID)
			var kinds []string
			for _, event := range events {
				kinds = append(kinds, event.Kind)
			}
			if err != nil || strings.Join(kinds, ",") != "landed,ci_watching,ci_failed,ci_repair_started,ci_repair_failed,ci_reverted" {
				t.Fatalf("delivery events: %+v %v", events, err)
			}
			ordered, err := m.Brain.Store.ListEventsAfterSeq(ctx, 0, in.ProjectID, "", 1000)
			if err != nil {
				t.Fatalf("ordered delivery events: %v", err)
			}
			seen := map[string]bool{}
			for _, ev := range ordered {
				seen[ev.Kind] = true
			}
			for _, want := range []string{brain.EventResultReady, brain.EventResultLanded, brain.EventResultPublished, brain.EventResultUndone} {
				if !seen[want] {
					t.Fatalf("missing ordered event %q in %+v", want, ordered)
				}
			}
			runs, err := m.Brain.Store.ListRuns(ctx, in.ProjectID, 10)
			if err != nil || len(runs) != 2 {
				t.Fatalf("expected one repair: %+v %v", runs, err)
			}
			if diff := git("--git-dir", remote, "diff", base, "refs/heads/main"); diff != "" {
				t.Fatalf("revert left differences: %s", diff)
			}
			for _, sha := range watched {
				git("--git-dir", remote, "merge-base", "--is-ancestor", sha, "refs/heads/main")
			}
		})
	}
}

func setDeliveryTestProject(t *testing.T, m *Manager, mode brain.DeliveryMode, excludes []string, live *brain.LiveCheck) *brain.Project {
	t.Helper()
	ctx := t.Context()
	proj, err := m.Brain.Store.GetProject(ctx, "test-space")
	if err != nil {
		t.Fatal(err)
	}
	proj.Delivery = mode
	proj.DeliveryExcludePaths = excludes
	proj.LiveCheck = live
	if err := m.Brain.Store.UpsertProject(ctx, proj); err != nil {
		t.Fatal(err)
	}
	updated, err := m.Brain.Store.GetProject(ctx, "test-space")
	if err != nil {
		t.Fatal(err)
	}
	return updated
}

func deliveryTestChange(t *testing.T, m *Manager, files map[string]string) *brain.ForgeChange {
	t.Helper()
	ch, err := m.Forge.SyncChange(t.Context(), &brain.ForgeChange{
		SpaceID: "test-space", Title: "Delivery test change", Summary: "Test change",
		Status: brain.ForgeStatusReady, Files: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func orderedEventKinds(t *testing.T, m *Manager, spaceID string) []string {
	t.Helper()
	events, err := m.Brain.Store.ListEventsAfterSeq(t.Context(), 0, spaceID, "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range events {
		if strings.HasPrefix(ev.Kind, "result.") {
			out = append(out, ev.Kind)
		}
	}
	return out
}

func TestDeliveryFourModesEmitOrderedEvents(t *testing.T) {
	dummy := httptest.NewServer(http.NotFoundHandler())
	defer dummy.Close()
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		mode  brain.DeliveryMode
		want  []string
		stage func(t *testing.T, m *Manager)
	}{
		{name: "manual", mode: brain.DeliveryManual, want: []string{brain.EventResultReady}},
		{name: "land", mode: brain.DeliveryLand, want: []string{brain.EventResultReady, brain.EventResultLanded}},
		{name: "publish", mode: brain.DeliveryPublish, want: []string{brain.EventResultReady, brain.EventResultLanded, brain.EventResultPublished}},
		{name: "deploy", mode: brain.DeliveryDeploy, want: []string{brain.EventResultReady, brain.EventResultLanded, brain.EventResultPublished, brain.EventResultDeployed}, stage: func(t *testing.T, m *Manager) {
			repoPath, err := m.Forge.RepoPath("test-space")
			if err != nil {
				t.Fatal(err)
			}
			live := &brain.LiveCheck{Kind: "command", Target: fmt.Sprintf("git --git-dir=%q rev-parse refs/heads/main", repoPath), TimeoutSec: 10}
			setDeliveryTestProject(t, m, brain.DeliveryDeploy, nil, live)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := buildTestManager(t, dummy)
			if tc.stage != nil {
				tc.stage(t, m)
			} else {
				setDeliveryTestProject(t, m, tc.mode, nil, nil)
			}
			ch := deliveryTestChange(t, m, map[string]string{"main.go": "package main\n// " + tc.name + "\n"})
			in := RunInput{RunID: "run-" + tc.name, ProjectID: "test-space"}
			delivered, detail, err := m.deliverChangeWithVerdict(ctx, ch, in, &brain.RunVerdict{Success: true, Summary: "Verified " + tc.name})
			if err != nil || detail != "" {
				t.Fatalf("deliverChange(%s) = detail %q err %v", tc.name, detail, err)
			}
			kinds := orderedEventKinds(t, m, "test-space")
			if strings.Join(kinds, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("%s ordered events = %v, want %v", tc.name, kinds, tc.want)
			}
			if tc.mode == brain.DeliveryManual {
				if delivered.Status != brain.ForgeStatusReady {
					t.Fatalf("manual delivery changed status to %s", delivered.Status)
				}
				return
			}
			if delivered.Status != brain.ForgeStatusLanded {
				t.Fatalf("%s delivery status = %s", tc.name, delivered.Status)
			}
			if tc.mode == brain.DeliveryDeploy {
				var deployed struct {
					PublishedCommit string `json:"published_commit"`
					Revision        string `json:"revision"`
				}
				events, _ := m.Brain.Store.ListEventsAfterSeq(ctx, 0, "test-space", "", 100)
				for _, ev := range events {
					if ev.Kind == brain.EventResultDeployed {
						if err := json.Unmarshal(ev.Data, &deployed); err != nil {
							t.Fatal(err)
						}
					}
				}
				if deployed.PublishedCommit == "" || deployed.Revision != deployed.PublishedCommit {
					t.Fatalf("deployed event not revision bound: %+v", deployed)
				}
			}
		})
	}
}

func TestDeliveryPathExclusionOpensBlockedItem(t *testing.T) {
	dummy := httptest.NewServer(http.NotFoundHandler())
	defer dummy.Close()
	m := buildTestManager(t, dummy)
	ctx := context.Background()
	setDeliveryTestProject(t, m, brain.DeliveryPublish, []string{"migrations/**", "kubernetes/apps/kube-system/**"}, nil)
	ch := deliveryTestChange(t, m, map[string]string{
		"migrations/001.sql": "create table t (id int);",
		"main.go":            "package main\n",
	})
	_, detail, err := m.deliverChange(ctx, ch, RunInput{RunID: "run-policy", ProjectID: "test-space"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "migrations/001.sql") {
		t.Fatalf("path exclusion detail = %q", detail)
	}
	items, err := m.Brain.Store.ListOpenBlockedItems(ctx, "test-space")
	if err != nil || len(items) != 1 {
		t.Fatalf("blocked items = %+v, %v", items, err)
	}
	item := items[0]
	if item.Kind != "delivery_policy" || !strings.Contains(item.Body, "migrations/001.sql") || !strings.Contains(item.Body, "migrations/**") || strings.TrimSpace(item.Resume) == "" {
		t.Fatalf("unexpected delivery policy blocked item: %+v", item)
	}
	stored, err := m.Brain.Store.GetForgeChange(ctx, ch.ID)
	if err != nil || stored.Status != brain.ForgeStatusReady {
		t.Fatalf("excluded change must not land: %+v, %v", stored, err)
	}
	kinds := orderedEventKinds(t, m, "test-space")
	if strings.Join(kinds, ",") != brain.EventResultReady {
		t.Fatalf("excluded delivery events = %v", kinds)
	}
	for _, tc := range []struct {
		pattern, file string
		want          bool
	}{
		{"migrations/**", "migrations/001.sql", true},
		{"migrations/**", "migrations/nested/002.sql", true},
		{"migrations/**", "main.go", false},
		{"kubernetes/apps/kube-system/**", "kubernetes/apps/kube-system/core.yaml", true},
		{"kubernetes/apps/kube-system", "kubernetes/apps/kube-system/core.yaml", true},
		{"**/*.sql", "db/migrations/001.sql", true},
		{"**/*.sql", "db/main.go", false},
	} {
		if got := MatchDeliveryExclude(tc.pattern, tc.file); got != tc.want {
			t.Fatalf("MatchDeliveryExclude(%q, %q) = %v, want %v", tc.pattern, tc.file, got, tc.want)
		}
	}
}

func TestDeliveryLiveCheckRejectsStaleRevisionAndAcceptsExact(t *testing.T) {
	dummy := httptest.NewServer(http.NotFoundHandler())
	defer dummy.Close()
	m := buildTestManager(t, dummy)
	ctx := context.Background()
	setDeliveryTestProject(t, m, brain.DeliveryDeploy, nil, &brain.LiveCheck{Kind: "command", Target: "unused", TimeoutSec: 5})
	calls := 0
	m.LiveCheck = func(_ context.Context, _ brain.LiveCheck, expectedCommit string) (LiveCheckResult, error) {
		calls++
		if calls == 1 {
			return LiveCheckResult{Healthy: true, Revision: "1111111111111111111111111111111111111111"}, nil
		}
		return LiveCheckResult{Healthy: true, Revision: expectedCommit}, nil
	}
	first := deliveryTestChange(t, m, map[string]string{"main.go": "package main\n// stale rejection\n"})
	_, detail, err := m.deliverChange(ctx, first, RunInput{RunID: "run-stale", ProjectID: "test-space"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "instead of published commit") {
		t.Fatalf("stale live check detail = %q", detail)
	}
	kinds := orderedEventKinds(t, m, "test-space")
	if strings.Join(kinds, ",") != strings.Join([]string{brain.EventResultReady, brain.EventResultLanded, brain.EventResultPublished}, ",") {
		t.Fatalf("stale live check emitted deployed: %v", kinds)
	}
	if _, err := m.Brain.Store.GetDeliveryEvent(ctx, first.ID, "live_check_failed"); err != nil {
		t.Fatalf("missing live_check_failed delivery event: %v", err)
	}

	second := deliveryTestChange(t, m, map[string]string{"main.go": "package main\n// exact revision\n"})
	delivered, detail, err := m.deliverChange(ctx, second, RunInput{RunID: "run-exact", ProjectID: "test-space"})
	if err != nil || detail != "" {
		t.Fatalf("exact delivery = detail %q err %v", detail, err)
	}
	published := firstNonEmpty(delivered.PostLandOpID, delivered.CommitID)
	events, err := m.Brain.Store.ListEventsAfterSeq(ctx, 0, "test-space", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var deployed struct {
		PublishedCommit string `json:"published_commit"`
		Revision        string `json:"revision"`
	}
	for _, ev := range events {
		if ev.Kind == brain.EventResultDeployed {
			_ = json.Unmarshal(ev.Data, &deployed)
		}
	}
	if deployed.PublishedCommit != published || deployed.Revision != published || calls != 2 {
		t.Fatalf("exact deploy = %+v published=%s calls=%d", deployed, published, calls)
	}
}
