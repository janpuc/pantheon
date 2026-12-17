package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

var errWallBudgetExceeded = errors.New("Run exceeded its wall clock budget")

type budgetedStepResult struct {
	Output   []byte `json:"output,omitempty"`
	TimedOut bool   `json:"timed_out,omitempty"`
}

func (m *Manager) runBudgetedStep(runStep stepRunner, name, runID string, deadline time.Time, fn func(context.Context) ([]byte, error)) ([]byte, error) {
	result, err := runStepJSON(runStep, name, func(ctx context.Context) (budgetedStepResult, error) {
		finalizing := strings.HasPrefix(name, "finalize_")
		if !time.Now().Before(deadline) {
			if !finalizing {
				return budgetedStepResult{TimedOut: true}, nil
			}
			// Complete a finalization step that already saved its verdict before replay.
			run, err := m.getWorkflowRun(ctx, runID)
			if err != nil {
				return budgetedStepResult{}, err
			}
			if !finalizedRunVerdict(run) {
				return budgetedStepResult{TimedOut: true}, nil
			}
		}
		// Generation uses the deadline on its model call, not on usage recording.
		if !finalizing && !strings.HasPrefix(name, "generate_code_") {
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, deadline)
			defer cancel()
		}
		out, err := fn(ctx)
		if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && !time.Now().Before(deadline) {
			return budgetedStepResult{TimedOut: true}, nil
		}
		return budgetedStepResult{Output: out}, err
	})
	if result.TimedOut {
		return nil, errWallBudgetExceeded
	}
	return result.Output, err
}

func (m *Manager) finalizeWallBudget(ctx context.Context, in RunInput, usage runUsage) (brain.RunVerdict, error) {
	run, err := m.getWorkflowRun(ctx, in.RunID)
	if err != nil {
		return brain.RunVerdict{}, err
	}
	if run.Status == "cancelled" {
		return brain.RunVerdict{}, context.Canceled
	}
	if run.Verdict != nil && (run.Status == "timed_out" || finalizedRunVerdict(run)) {
		return *run.Verdict, nil
	}
	summary := fmt.Sprintf("Pantheon stopped this build after reaching its %d-second wall clock budget.", in.Budget.MaxWallSec)
	verdict := brain.RunVerdict{Summary: summary, Error: summary}
	now := time.Now().UTC()
	run.Status, run.StatusReason, run.StatusActor = "timed_out", summary, "system"
	run.FinishedAt, run.StatusChangedAt, run.Verdict = &now, &now, &verdict
	run.Role, run.Model, run.RouteReason = in.Role, in.Model, in.RouteReason
	run.InputTokens, run.CachedTokens, run.OutputTokens = usage.InputTokens, usage.CachedTokens, usage.OutputTokens
	run.CostUSD = router.EstimateCostUSD(in.Model, usage.InputTokens, usage.CachedTokens, usage.OutputTokens)
	if err := m.Brain.Store.FinalizeRun(ctx, run); err != nil {
		if errors.Is(err, brain.ErrStateChanged) {
			if stopErr := m.runStopError(ctx, in.RunID); stopErr != nil {
				return brain.RunVerdict{}, stopErr
			}
		}
		return brain.RunVerdict{}, err
	}
	m.emit("RUN_FINISHED", map[string]any{"run_id": in.RunID, "project_id": in.ProjectID, "role": in.Role, "model": in.Model, "route_reason": in.RouteReason, "success": false})
	return verdict, nil
}
