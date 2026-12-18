package brain

import (
	"testing"
	"time"
)

func TestGetRunOutcomeAggregatesExistingTables(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	started := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	finished := started.Add(90 * time.Second)
	run := &Run{
		ID: "run-outcome", ProjectID: "test-space", Status: "failed", Model: "test/model",
		InputTokens: 120, CachedTokens: 100, OutputTokens: 45, StartedAt: started, FinishedAt: &finished,
		Verdict: &RunVerdict{
			Success: false, Summary: "Verification failed", BudgetHit: "turns",
			FilesCreated: []string{"web/src/App.tsx"},
			Sensors: []SensorVerdict{
				{Name: "go test", Passed: true, Status: "passed"},
				{Name: "go vet", Passed: false, Status: "failed"},
				{Name: "docs", Status: "skipped"},
			},
		},
	}
	if err := s.UpsertRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRunStep(ctx, &RunStep{RunID: run.ID, ProjectID: run.ProjectID, Seq: 1, StepName: "agent_turn_1_1", Phase: "generate", Status: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRunStep(ctx, &RunStep{RunID: run.ID, ProjectID: run.ProjectID, Seq: 2, StepName: "agent_turn_1_2", Phase: "generate", Status: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRunStep(ctx, &RunStep{RunID: run.ID, ProjectID: run.ProjectID, Seq: 3, StepName: "agent_tools_1_2_1", Phase: "tool", Status: "failed", Summary: "run false", Detail: "Output:\nPantheon repeat guard: this identical call already failed 2 times"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertForgeChange(ctx, &ForgeChange{
		ID: "chg-outcome", SpaceID: run.ProjectID, RunID: run.ID, Title: "Fix outcome",
		Status: ForgeStatusReady, Files: map[string]string{"internal/brain/outcome.go": "package brain"},
		DeletedFiles: []string{"docs/old.md"},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for seq, tc := range []struct{ tool, status string }{{"read_file", ToolCallStatusDone}, {"run", ToolCallStatusFailed}, {"run", ToolCallStatusFailed}} {
		if err := s.execErr(ctx, `INSERT INTO tool_calls (agent_id, seq, lease_epoch, tool, args_json, effect, status, result_json, created_at, updated_at) VALUES (?, ?, ?, ?, '{}', 'read', ?, '{}', ?, ?)`,
			run.ID, seq+1, 1, tc.tool, tc.status, now, now); err != nil {
			t.Fatal(err)
		}
	}
	out, err := s.GetRunOutcome(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != "failed" || out.VerdictSuccess || out.VerdictSummary != "Verification failed" || out.BudgetHit != "turns" {
		t.Fatalf("unexpected verdict outcome: %+v", out)
	}
	if out.Turns != 2 || out.ToolCalls != 3 || out.FailedToolCalls != 2 || out.ToolFailuresByTool["run"] != 2 {
		t.Fatalf("unexpected step or tool counts: %+v", out)
	}
	if out.RepeatGuardHits != 1 {
		t.Fatalf("repeat guard hits = %d, want 1", out.RepeatGuardHits)
	}
	if out.SensorsPassed != 1 || out.SensorsFailed != 1 {
		t.Fatalf("unexpected sensor counts: %+v", out)
	}
	if out.FilesChanged != 2 || out.ChangeID != "chg-outcome" || out.ChangeStatus != "ready" {
		t.Fatalf("unexpected change outcome: %+v", out)
	}
	if out.InputTokens != 120 || out.CachedTokens != 100 || out.OutputTokens != 45 || out.Model != "test/model" || out.WallTimeSeconds != 90 {
		t.Fatalf("unexpected run metrics: %+v", out)
	}
}

func TestGetRunOutcomeFallsBackToToolSteps(t *testing.T) {
	s, ctx := forgeStateTestStore(t), t.Context()
	run := &Run{ID: "run-tool-steps", ProjectID: "test-space", Status: "succeeded", Model: "test/model"}
	if err := s.UpsertRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRunStep(ctx, &RunStep{RunID: run.ID, ProjectID: run.ProjectID, Seq: 1, StepName: "agent_tools_1_1_1", Phase: "tool", Status: "done", Summary: "read_file path"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertRunStep(ctx, &RunStep{RunID: run.ID, ProjectID: run.ProjectID, Seq: 2, StepName: "agent_tools_1_1_2", Phase: "tool", Status: "failed", Summary: "edit_file path"}); err != nil {
		t.Fatal(err)
	}
	out, err := s.GetRunOutcome(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.ToolCalls != 2 || out.FailedToolCalls != 1 || out.ToolFailuresByTool["edit_file"] != 1 {
		t.Fatalf("unexpected tool step fallback: %+v", out)
	}
}
