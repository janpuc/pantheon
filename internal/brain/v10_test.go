//go:build e2e

package brain

import (
	"context"
	"encoding/json"
	"testing"
)

func TestV10PushMetaMultiRepoSplitAndAutoCompact(t *testing.T) {
	ctx := context.Background()
	store, err := OpenStore(ctx, DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	// 1. Metadata KV round-trip.
	if err := store.SetMeta(ctx, "vapid_public_key", "pub123"); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if got, err := store.GetMeta(ctx, "vapid_public_key"); err != nil || got != "pub123" {
		t.Fatalf("GetMeta = %q, %v", got, err)
	}

	// 2. Push subscriptions upsert / list / delete.
	if err := store.UpsertPushSubscription(ctx, &PushSubscriptionRecord{
		Endpoint:  "https://web.push.apple.com/sub-1",
		P256DH:    "p256dh-val",
		Auth:      "auth-val",
		UserAgent: "iOS Safari",
	}); err != nil {
		t.Fatalf("UpsertPushSubscription: %v", err)
	}
	subs, err := store.ListPushSubscriptionRecords(ctx)
	if err != nil || len(subs) != 1 {
		t.Fatalf("expected 1 push subscription, got %d (%v)", len(subs), err)
	}
	if err := store.DeletePushSubscription(ctx, "https://web.push.apple.com/sub-1"); err != nil {
		t.Fatalf("DeletePushSubscription: %v", err)
	}
	subs, _ = store.ListPushSubscriptionRecords(ctx)
	if len(subs) != 0 {
		t.Fatalf("expected 0 push subscriptions after delete, got %d", len(subs))
	}

	// 3. Multi-repo + transactional SplitProject.
	if err := store.UpsertProject(ctx, &Project{
		ID:            "monolith",
		Name:          "Monolith",
		Stage:         StageBuilding,
		RepoURL:       "https://github.com/octocat/core",
		DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
	updated, err := store.UpdateProjectRepos(ctx, "monolith", []ProjectRepo{
		{Name: "core", URL: "https://github.com/octocat/core", DefaultBranch: "main", Role: "primary"},
		{Name: "web", URL: "https://github.com/octocat/web", DefaultBranch: "main", Role: "service"},
	})
	if err != nil || len(updated.Manifest.Repos) != 2 {
		t.Fatalf("expected 2 repos, got %+v err=%v", updated, err)
	}
	task := &Task{ProjectID: "monolith", Title: "Build web UI", Brief: "UI", Kind: TaskKindWork, Status: TaskStatusReady}
	if err := store.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	claim := &Claim{Scope: "project:monolith", Layer: LayerDecision, Statement: "Use Vite for web frontend", Confidence: 0.9}
	if err := store.CreateClaim(ctx, claim); err != nil {
		t.Fatal(err)
	}

	splitRes, err := store.SplitProject(ctx, "monolith", SplitProjectRequest{
		NewProjectID: "monolith-web",
		NewName:      "Monolith Web",
		RepoURLs:     []string{"https://github.com/octocat/web"},
		TaskIDs:      []string{task.ID},
		ClaimIDs:     []string{claim.ID},
	})
	if err != nil {
		t.Fatalf("SplitProject: %v", err)
	}
	if splitRes.MovedRepos != 1 || splitRes.MovedTasks != 1 || splitRes.MovedClaims != 1 {
		t.Fatalf("unexpected split counts: %+v", splitRes)
	}
	if len(splitRes.SourceProject.Manifest.Repos) != 1 || len(splitRes.NewProject.Manifest.Repos) != 1 {
		t.Fatalf("unexpected repo split: src=%+v new=%+v", splitRes.SourceProject.Manifest.Repos, splitRes.NewProject.Manifest.Repos)
	}
	movedTask, err := store.GetTask(ctx, task.ID)
	if err != nil || movedTask.ProjectID != "monolith-web" {
		t.Fatalf("expected task moved to monolith-web, got %+v", movedTask)
	}

	// 4. AutoCompact compiles WAL events once threshold is reached.
	eng := NewEngine(store, "", "")
	for i := 0; i < 6; i++ {
		payload, _ := json.Marshal(map[string]any{"text": "step update"})
		_ = store.AppendEvent(ctx, &Event{
			SessionID: "default",
			ProjectID: "monolith-web",
			Kind:      EventUserMsg,
			Payload:   payload,
		})
	}
	compactRes, err := eng.AutoCompact(ctx, 5)
	if err != nil {
		t.Fatalf("AutoCompact: %v", err)
	}
	if len(compactRes.ScopesCompacted) != 1 || compactRes.EventsCompiled < 6 {
		t.Fatalf("unexpected auto-compact result: %+v", compactRes)
	}
	remaining, _ := store.ListUncompiledEvents(ctx, "monolith-web", 50)
	if len(remaining) != 0 {
		t.Fatalf("expected 0 uncompiled events after auto-compact, got %d", len(remaining))
	}
}
