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
