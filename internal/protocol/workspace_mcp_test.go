package protocol

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/workflow"
)

func TestWorkspaceMCPBackendErrorsArraysValidationAndSpark(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	bEng := brain.NewEngine(store, "", "")
	rt := router.New(store, "test/model")
	wf := workflow.NewManager(workflow.Manager{
		Brain:   bEng,
		Router:  rt,
		Engines: engine.NewRegistry(),
	})
	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:     bEng,
		Router:    rt,
		Workflows: wf,
		Auth:      au,
		Broker:    NewBroker(),
		Version:   "v1.16.1-test",
	}
	wb := &protocolWorkspaceBackend{srv: srv}

	// 1. Clean domain errors instead of raw sql.ErrNoRows leakage.
	if _, err := wb.GetProject(ctx, "missing-proj"); err == nil || err.Error() != `project "missing-proj" not found` {
		t.Fatalf("expected clean project not found error, got %v", err)
	}
	if _, err := wb.InspectInboxCard(ctx, "missing-card"); err == nil || err.Error() != `inbox card "missing-card" not found` {
		t.Fatalf("expected clean inbox card not found error, got %v", err)
	}
	if _, err := wb.SteerRun(ctx, "missing-run", "keep going"); err == nil || err.Error() != `run "missing-run" not found` {
		t.Fatalf("expected clean run not found error, got %v", err)
	}

	// 2. GetProject returns non-null JSON arrays ([]), never null.
	_ = store.UpsertProject(ctx, &brain.Project{ID: "alpha", Name: "Alpha", Stage: brain.StageSpark})
	projResp, err := wb.GetProject(ctx, "alpha")
	if err != nil {
		t.Fatalf("GetProject alpha: %v", err)
	}
	rawJSON, _ := json.Marshal(projResp)
	jsonStr := string(rawJSON)
	for _, want := range []string{`"tasks":[]`, `"claims":[]`, `"runs":[]`} {
		if !strings.Contains(jsonStr, want) {
			t.Fatalf("expected non-null empty array %s in GetProject JSON, got %s", want, jsonStr)
		}
	}

	// 3. Retain validates layer (empty -> world_fact, all 7 valid layers accepted, invalid rejected) and confidence [0,1].
	cDefault, err := wb.Retain(ctx, "global", "", "Default layer becomes world_fact.", 0)
	if err != nil || cDefault.Layer != brain.LayerWorldFact || cDefault.Confidence != 0.85 {
		t.Fatalf("unexpected default retain result: claim=%+v err=%v", cDefault, err)
	}
	for _, layer := range []string{"world_fact", "experience", "preference", "decision", "constraint", "procedure", "mental_model"} {
		c, rerr := wb.Retain(ctx, "global", layer, "Claim for layer "+layer, 0.7)
		if rerr != nil || string(c.Layer) != layer {
			t.Fatalf("expected valid layer %q to succeed, got claim=%+v err=%v", layer, c, rerr)
		}
	}
	if _, err := wb.Retain(ctx, "global", "fact", "Invalid layer name", 0.8); err == nil || !strings.Contains(err.Error(), "valid layers:") || !strings.Contains(err.Error(), "mental_model") {
		t.Fatalf("expected invalid layer error listing all 7 valid layers, got %v", err)
	}
	if _, err := wb.Retain(ctx, "global", "decision", "Negative confidence", -0.1); err == nil {
		t.Fatalf("expected error for confidence < 0")
	}
	if _, err := wb.Retain(ctx, "global", "decision", "Overflow confidence", 1.2); err == nil {
		t.Fatalf("expected error for confidence > 1")
	}

	// 4. Spark passes project_id into SubmitSpark, validates project exists when build=true, and surfaces StartRun errors.
	sparkOut, err := wb.Spark(ctx, "alpha", "New feature", "Add health endpoint", false, "")
	if err != nil {
		t.Fatalf("Spark with project_id: %v", err)
	}
	sparkMap := sparkOut.(map[string]any)
	task := sparkMap["task"].(*brain.Task)
	if task.ProjectID != "alpha" {
		t.Fatalf("expected Spark to preserve project_id 'alpha', got %q", task.ProjectID)
	}
	if _, err := wb.Spark(ctx, "ghost-project", "Build", "Start run", true, ""); err == nil || err.Error() != `project "ghost-project" not found` {
		t.Fatalf("expected clean project not found error on build spark for missing project, got %v", err)
	}
}
