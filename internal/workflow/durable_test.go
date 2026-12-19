package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

// A run that a restart interrupted replays the steps it finished and carries on from the
// first one it did not. This is the guarantee Restate gave, now held by Postgres.
func TestJournaledStepsReplayAfterARestart(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	m := buildTestManager(t, srv)
	ctx := context.Background()
	run := &brain.Run{ID: brain.NewID(), ProjectID: "test-space", Status: "running", Brief: "x", StartedAt: time.Now().UTC()}
	if err := m.Brain.Store.UpsertRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	build := func(failAt string) []string {
		step := m.journaledStep(ctx, run.ID)
		var done []string
		for _, name := range []string{"create_sandbox", "generate", "verify"} {
			_, err := step(name, func(context.Context) ([]byte, error) {
				calls[name]++
				if name == failAt {
					return nil, errors.New("pod killed")
				}
				return []byte(name), nil
			})
			if err != nil {
				return done
			}
			done = append(done, name)
		}
		return done
	}
	if got := build("verify"); len(got) != 2 {
		t.Fatalf("first attempt finished %v, want two steps", got)
	}
	if got := build(""); len(got) != 3 {
		t.Fatalf("resumed attempt finished %v, want three steps", got)
	}
	if calls["create_sandbox"] != 1 || calls["generate"] != 1 || calls["verify"] != 2 {
		t.Fatalf("finished steps must not run again, the failed one must: %v", calls)
	}
}

// Resuming starts runs with a stored input and no live lease, once, and never a finished run.
func TestResumeRunsPicksUpInterruptedRunsOnce(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	m := buildTestManager(t, srv)
	ctx := context.Background()
	var mu sync.Mutex
	var started []string
	m.RunExecutor = func(in RunInput) { mu.Lock(); started = append(started, in.RunID); mu.Unlock() }
	dispatch := func(id, status string) {
		t.Helper()
		if err := m.Brain.Store.ReserveQueuedRun(ctx, &brain.Run{ID: id, ProjectID: "test-space", Status: "queued", Brief: "x", StartedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(RunInput{RunID: id, ProjectID: "test-space", Brief: "x"})
		if _, err := m.Brain.Store.RecordRunDispatch(ctx, id, string(payload)); err != nil {
			t.Fatal(err)
		}
		if err := m.Brain.Store.ActivateQueuedRun(ctx, id); err != nil {
			t.Fatal(err)
		}
		if status != "running" {
			if _, err := m.Brain.Store.CancelRun(ctx, id, "done"); err != nil {
				t.Fatal(err)
			}
		}
	}
	dispatch("run-interrupted", "running")
	dispatch("run-cancelled", "cancelled")
	n, err := m.ResumeRuns(ctx)
	if err != nil || n != 1 || len(started) != 1 || started[0] != "run-interrupted" {
		t.Fatalf("resumed %d %v, err %v, want only run-interrupted", n, started, err)
	}
}
