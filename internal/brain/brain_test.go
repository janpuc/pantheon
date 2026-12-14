package brain

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestStoreLifecycleAndReflect(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "test.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	eng := NewEngine(store, "", "")

	// 1. Project lifecycle.
	p := &Project{ID: "todo-demo", Name: "Todo Demo", Stage: StageSpark}
	if err := store.UpsertProject(ctx, p); err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}
	if err := store.UpdateProjectStage(ctx, "todo-demo", StageBuilding, ""); err != nil {
		t.Fatalf("UpdateProjectStage: %v", err)
	}
	gotP, err := store.GetProject(ctx, "todo-demo")
	if err != nil || gotP.Stage != StageBuilding {
		t.Fatalf("GetProject: %+v err=%v", gotP, err)
	}

	// 2. Tasks + dependency edges.
	t1 := &Task{ProjectID: "todo-demo", Title: "Design schema", Status: TaskStatusReady}
	if err := store.CreateTask(ctx, t1); err != nil {
		t.Fatalf("CreateTask t1: %v", err)
	}
	t2 := &Task{ProjectID: "todo-demo", Title: "Build API", Status: TaskStatusReady, DependsOn: []string{t1.ID}}
	if err := store.CreateTask(ctx, t2); err != nil {
		t.Fatalf("CreateTask t2: %v", err)
	}
	ready, err := store.ListReadyTasks(ctx, "todo-demo")
	if err != nil || len(ready) != 1 || ready[0].ID != t1.ID {
		t.Fatalf("expected only t1 ready, got %+v (err=%v)", ready, err)
	}
	t1.Status = TaskStatusDone
	if err := store.UpdateTask(ctx, t1); err != nil {
		t.Fatalf("UpdateTask t1: %v", err)
	}
	ready, err = store.ListReadyTasks(ctx, "todo-demo")
	if err != nil || len(ready) != 1 || ready[0].ID != t2.ID {
		t.Fatalf("expected t2 ready after t1 done, got %+v (err=%v)", ready, err)
	}

	// 3. Retain + Recall claims.
	if err := eng.Retain(ctx, &Claim{
		Scope:      "project:todo-demo",
		Layer:      LayerDecision,
		Statement:  "Use pure Go SQLite driver modernc.org/sqlite for zero CGO builds.",
		Confidence: 0.95,
	}); err != nil {
		t.Fatalf("Retain: %v", err)
	}
	recalled, err := eng.Recall(ctx, "project:todo-demo", "sqlite driver", 5)
	if err != nil || len(recalled) != 1 {
		t.Fatalf("Recall: got %d claims err=%v", len(recalled), err)
	}

	// 4. WAL events + Sleep-Time Compiler Reflect.
	if err := store.AppendEvent(ctx, &Event{
		SessionID: "default",
		ProjectID: "todo-demo",
		Kind:      EventUserMsg,
		Payload:   json.RawMessage(`{"text":"Build a clean Go SQLite todo app"}`),
	}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	cc, err := eng.Reflect(ctx, "todo-demo")
	if err != nil {
		t.Fatalf("Reflect: %v", err)
	}
	if cc.Version != 1 || cc.TokenCount == 0 || cc.TokenCount > 12000 {
		t.Fatalf("unexpected compiled context: version=%d tokens=%d", cc.Version, cc.TokenCount)
	}

	// 5. Artifacts.
	art, err := store.SaveArtifact(ctx, "run-1", "text/plain", []byte("hello world artifact"))
	if err != nil {
		t.Fatalf("SaveArtifact: %v", err)
	}
	_, slice, err := store.ReadArtifact(ctx, art.ID, 6, 5)
	if err != nil || string(slice) != "world" {
		t.Fatalf("ReadArtifact slice: got %q err=%v", string(slice), err)
	}
}

func TestRetainDeduplicatesActiveClaims(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "dedup.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	eng := NewEngine(store, "", "")
	c1 := &Claim{Scope: "project:demo", Layer: LayerExperience, Statement: "Demo verified via go-test (2 files).", Confidence: 0.95}
	if err := eng.Retain(ctx, c1); err != nil {
		t.Fatalf("Retain 1: %v", err)
	}
	c2 := &Claim{Scope: "project:demo", Layer: LayerExperience, Statement: "  demo verified via go-test (2 files). ", Confidence: 0.95}
	if err := eng.Retain(ctx, c2); err != nil {
		t.Fatalf("Retain 2: %v", err)
	}
	if c2.ID != c1.ID {
		t.Fatalf("expected duplicate Retain to reuse ID %q, got %q", c1.ID, c2.ID)
	}
	active, err := store.ListClaims(ctx, "project:demo", true)
	if err != nil || len(active) != 1 {
		t.Fatalf("expected 1 active claim after dedup, got %d (err=%v)", len(active), err)
	}
}
