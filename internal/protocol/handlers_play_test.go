package protocol

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

func TestGuardOverrideEndpointAndBlockedAnswerAutoGrant(t *testing.T) {
	srv, handler := newTestForgeServer(t, "")
	ctx := context.Background()
	store := srv.Brain.Store
	const cmd = "kubectl delete pvc data-0"
	if err := store.RecordGuardRefusal(ctx, "test-space", "agent-a", cmd, "kubectl-delete-persistent", "deleting persistent volumes is blocked"); err != nil {
		t.Fatal(err)
	}
	items, err := store.ListOpenBlockedItems(ctx, "test-space")
	if err != nil || len(items) != 1 {
		t.Fatalf("blocked items = %+v, %v", items, err)
	}
	blocked := items[0]
	rec := forgeRequest(handler, http.MethodPost, "/api/v1/blocked/"+blocked.ID+"/answer", `{"approve":true,"reason":"Jan approved one-off cleanup"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("auto-grant status=%d body=%s", rec.Code, rec.Body.String())
	}
	var closed brain.BlockedItem
	if err := json.Unmarshal(rec.Body.Bytes(), &closed); err != nil || closed.ClosedAt == nil {
		t.Fatalf("closed blocked item = %+v, %v", closed, err)
	}
	override, err := store.GetGuardOverride(ctx, "agent-a", cmd)
	if err != nil || override.Consumed || override.Reason != "Jan approved one-off cleanup" {
		t.Fatalf("auto-granted override = %+v, %v", override, err)
	}
	events, _ := store.ListEventsAfterSeq(ctx, 0, "test-space", "agent-a", 100)
	seen := map[string]bool{}
	for _, ev := range events {
		seen[ev.Kind] = true
	}
	if !seen[brain.EventGuardRefused] || !seen[brain.EventGuardOverridden] || !seen[brain.EventBlockedOpened] || !seen[brain.EventBlockedClosed] {
		t.Fatalf("guard audit events = %+v", events)
	}

	if err := store.RecordGuardRefusal(ctx, "test-space", "agent-b", "gh repo delete example/repo", "gh-repo-delete", "repo deletion is blocked"); err != nil {
		t.Fatal(err)
	}
	rec = forgeRequest(handler, http.MethodPost, "/api/v1/guard/override", `{"space_id":"test-space","agent_id":"agent-b","command":"gh repo delete example/repo","rule":"gh-repo-delete","reason":"Jan approved repo deletion"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"granted":true`) || !strings.Contains(rec.Body.String(), router.CommandHash("gh repo delete example/repo")) {
		t.Fatalf("guard override endpoint status=%d body=%s", rec.Code, rec.Body.String())
	}
	override, err = store.GetGuardOverride(ctx, "agent-b", "gh repo delete example/repo")
	if err != nil || override.Reason == "" || override.CommandHash != router.CommandHash("gh repo delete example/repo") {
		t.Fatalf("endpoint override = %+v, %v", override, err)
	}
}
