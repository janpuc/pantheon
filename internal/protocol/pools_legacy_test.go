package protocol

import (
	"context"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/usage"
)

func TestDescribePoolsHidesTheAggregateGooglePoolOnceSplit(t *testing.T) {
	store, err := brain.OpenStore(context.Background(), brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{Router: router.New(store, "")}
	pools := func(snap map[string]usage.PlanQuota) map[string]bool {
		got := map[string]bool{}
		for _, q := range s.describePools(snap, nil, "") {
			got[q.Pool] = true
		}
		return got
	}
	split := pools(map[string]usage.PlanQuota{
		"google":            {Pool: "google"},
		"google-gemini":     {Pool: "google-gemini"},
		"google-claude-gpt": {Pool: "google-claude-gpt"},
		"claude":            {Pool: "claude"},
	})
	if split["google"] || !split["google-gemini"] || !split["google-claude-gpt"] || !split["claude"] {
		t.Fatalf("split pools = %v, want the aggregate hidden and the rest kept", split)
	}
	if legacy := pools(map[string]usage.PlanQuota{"google": {Pool: "google"}}); !legacy["google"] {
		t.Fatalf("an older runner that only reports the aggregate must keep it, got %v", legacy)
	}
}
