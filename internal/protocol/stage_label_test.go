package protocol

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

// TestSpaceLabelSaysLiveOnlyWithALiveApp checks that a Space with a working result reads
// Built, and reads Live only while its app answers at a URL under a live watcher.
func TestSpaceLabelSaysLiveOnlyWithALiveApp(t *testing.T) {
	_, store, handler := newFlowTestServer(t)
	ctx := context.Background()
	for _, id := range []string{"built", "served"} {
		if err := store.UpsertProject(ctx, &brain.Project{ID: id, Name: id, Stage: brain.StageLive}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.UpsertWatcher(ctx, &brain.Watcher{ID: "live-app-apps.served", SpaceID: "served", Kind: "live", Config: json.RawMessage(`{"url":"https://served.example"}`), EverySec: 300, Enabled: true, MaxAttempts: 2}); err != nil {
		t.Fatal(err)
	}
	rec := osCall(t, handler, http.MethodGet, "/api/v1/projects", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Projects []brain.Project `json:"projects"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{}
	for _, p := range body.Projects {
		labels[p.ID] = p.StageLabel
	}
	if labels["built"] != "Built" || labels["served"] != "Live" {
		t.Fatalf("labels %v", labels)
	}
}
