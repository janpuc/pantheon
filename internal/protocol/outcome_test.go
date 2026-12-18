package protocol

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestRunOutcomeEndpoint(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	ctx := t.Context()
	started := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	finished := started.Add(42 * time.Second)
	run := &brain.Run{
		ID: "run-outcome-api", ProjectID: "demo-space", Status: "succeeded", Model: "test/model",
		InputTokens: 10, OutputTokens: 5, StartedAt: started, FinishedAt: &finished,
		Verdict: &brain.RunVerdict{Success: true, Summary: "Done", Sensors: []brain.SensorVerdict{{Name: "go test", Passed: true}}},
	}
	if err := srv.Brain.Store.UpsertRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := srv.Brain.Store.UpsertForgeChange(ctx, &brain.ForgeChange{ID: "chg-api", SpaceID: "demo-space", RunID: run.ID, Status: brain.ForgeStatusLanded, Title: "Done"}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+run.ID+"/outcome", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("outcome status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got brain.RunOutcome
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "succeeded" || !got.VerdictSuccess || got.ChangeStatus != "landed" || got.SensorsPassed != 1 || got.WallTimeSeconds != 42 {
		t.Fatalf("unexpected outcome payload: %+v", got)
	}
	missing := httptest.NewRecorder()
	h.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/api/v1/runs/missing/outcome", nil))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing run outcome status=%d body=%s", missing.Code, missing.Body.String())
	}
}
