package forge

import (
	"context"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestLandChangeRSIProtectedPathLockRequiresExplicitHumanActor(t *testing.T) {
	ctx := context.Background()
	m, store := newTestForge(t)
	change := func(id string) *brain.ForgeChange {
		t.Helper()
		ch := &brain.ForgeChange{
			ID: id, SpaceID: "pantheon", Title: "Attempt protected edit", Status: brain.ForgeStatusReady,
			Files: map[string]string{"internal/router/guard.go": "package router\n"},
		}
		if err := store.UpsertForgeChange(ctx, ch); err != nil {
			t.Fatal(err)
		}
		return ch
	}
	for _, tc := range []struct {
		name  string
		actor string
	}{
		{"agent", "agent"},
		{"pantheon automation", "pantheon"},
		{"default actor", "user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := change("chg-" + strings.ReplaceAll(tc.name, " ", "-"))
			_, err := m.LandChangeAs(ctx, ch.ID, tc.actor)
			if err == nil || !strings.Contains(err.Error(), "RSI protected path lock") {
				t.Fatalf("actor %q landed protected path: %v", tc.actor, err)
			}
			stored, err := store.GetForgeChange(ctx, ch.ID)
			if err != nil || stored.Status != brain.ForgeStatusFailed {
				t.Fatalf("denied change status = %+v, %v", stored, err)
			}
		})
	}
	human := change("chg-human")
	res, err := m.LandChangeAs(ctx, human.ID, "human")
	if err != nil || res.Change.Status != brain.ForgeStatusLanded || res.Change.StatusActor != "human" {
		t.Fatalf("explicit human land failed: %+v, %v", res, err)
	}
}
