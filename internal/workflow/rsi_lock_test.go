package workflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func TestRSIPathLockBlocksProtectedDeliveryAndOpensBlockedItem(t *testing.T) {
	dummy := httptest.NewServer(http.NotFoundHandler())
	defer dummy.Close()
	ctx := context.Background()
	cases := []struct {
		name    string
		space   string
		purpose string
		files   map[string]string
		deleted []string
	}{
		{"self guard edit", "test-space", "self", map[string]string{"internal/router/guard.go": "package router\n"}, nil},
		{"self bench delete", "test-space", "self", nil, []string{"tools/rsi/bench.go"}},
		{"pantheon tend evaluator edit", "pantheon", "tend", map[string]string{"internal/brain/friction_v2.go": "package brain\n"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := buildTestManager(t, dummy)
			if tc.space != "test-space" {
				if err := m.Brain.Store.UpsertProject(ctx, &brain.Project{ID: tc.space, Name: tc.space, Stage: brain.StageLive, Delivery: brain.DeliveryManual}); err != nil {
					t.Fatal(err)
				}
			}
			ch := &brain.ForgeChange{
				ID: "chg-" + strings.ReplaceAll(tc.name, " ", "-"), SpaceID: tc.space,
				ChangeID: "change-" + strings.ReplaceAll(tc.name, " ", "-"), RunID: "run-rsi-lock",
				Title: "Attempt protected edit", Summary: "Attempt protected edit",
				Status: brain.ForgeStatusReady, Files: tc.files, DeletedFiles: tc.deleted,
			}
			if err := m.Brain.Store.UpsertForgeChange(ctx, ch); err != nil {
				t.Fatal(err)
			}
			in := RunInput{RunID: "run-rsi-lock", ProjectID: tc.space, Purpose: tc.purpose}
			delivered, detail, err := m.deliverChangeWithVerdict(ctx, ch, in, &brain.RunVerdict{Success: true, Summary: "Attempted"})
			if err != nil {
				t.Fatalf("deliverChangeWithVerdict: %v", err)
			}
			if delivered.Status == brain.ForgeStatusLanded || !strings.Contains(detail, "RSI protected path lock") {
				t.Fatalf("protected delivery not rejected: status=%s detail=%q", delivered.Status, detail)
			}
			items, err := m.Brain.Store.ListOpenBlockedItems(ctx, tc.space)
			if err != nil || len(items) != 1 || items[0].Kind != "rsi_protected_path" {
				t.Fatalf("open Blocked items = %+v, %v", items, err)
			}
			events, err := m.Brain.Store.ListEventsAfterSeq(ctx, 0, tc.space, "", 100)
			if err != nil {
				t.Fatal(err)
			}
			var readyFailure, landed bool
			for _, ev := range events {
				if ev.Kind == brain.EventResultLanded || ev.Kind == brain.EventResultPublished {
					landed = true
				}
				if ev.Kind != brain.EventResultReady {
					continue
				}
				var data map[string]any
				if err := json.Unmarshal(ev.Data, &data); err != nil {
					t.Fatal(err)
				}
				if data["failure_class"] == "rsi_protected_path" {
					readyFailure = true
				}
			}
			if landed || !readyFailure {
				t.Fatalf("events: landed=%v ready_failure=%v events=%+v", landed, readyFailure, events)
			}
		})
	}
}

func TestRSIPathLockAllowsUnprotectedAndNormalRuns(t *testing.T) {
	dummy := httptest.NewServer(http.NotFoundHandler())
	defer dummy.Close()
	m := buildTestManager(t, dummy)
	ctx := context.Background()
	setDeliveryTestProject(t, m, brain.DeliveryManual, nil, nil)
	ch := deliveryTestChange(t, m, map[string]string{"docs/notes.md": "safe change\n"})
	_, detail, err := m.deliverChangeWithVerdict(ctx, ch, RunInput{RunID: "run-self-safe", ProjectID: "test-space", Purpose: "self"}, &brain.RunVerdict{Success: true, Summary: "Safe"})
	if err != nil || detail != "" {
		t.Fatalf("unprotected self change blocked: detail=%q err=%v", detail, err)
	}
	items, err := m.Brain.Store.ListOpenBlockedItems(ctx, "test-space")
	if err != nil || len(items) != 0 {
		t.Fatalf("unexpected Blocked items: %+v, %v", items, err)
	}
	if err := m.Brain.Store.UpsertProject(ctx, &brain.Project{ID: "pantheon", Name: "Pantheon", Stage: brain.StageLive, Delivery: brain.DeliveryManual}); err != nil {
		t.Fatal(err)
	}
	normal := &brain.ForgeChange{
		ID: "chg-normal", SpaceID: "pantheon", ChangeID: "change-normal", RunID: "run-normal",
		Title: "Normal build", Status: brain.ForgeStatusReady, Files: map[string]string{"internal/router/guard.go": "package router\n"},
	}
	if err := m.Brain.Store.UpsertForgeChange(ctx, normal); err != nil {
		t.Fatal(err)
	}
	_, detail, err = m.deliverChangeWithVerdict(ctx, normal, RunInput{RunID: "run-normal", ProjectID: "pantheon", Purpose: "build"}, &brain.RunVerdict{Success: true, Summary: "Normal"})
	if err != nil || detail != "" {
		t.Fatalf("normal build on pantheon blocked: detail=%q err=%v", detail, err)
	}
}
