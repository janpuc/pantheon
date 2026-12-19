package protocol

import (
	"context"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

type forgeListRow struct {
	brain.ForgeChange
	FileCount   int               `json:"file_count"`
	Model       string            `json:"model,omitempty"`
	Tier        string            `json:"tier,omitempty"`
	RouteReason string            `json:"route_reason,omitempty"`
	StepDone    int               `json:"step_done"`
	StepTotal   int               `json:"step_total"`
	CurrentStep string            `json:"current_step,omitempty"`
	ElapsedMs   *int64            `json:"elapsed_ms,omitempty"`
	Tokens      int               `json:"tokens,omitempty"`
	Checks      []brain.CheckFact `json:"checks,omitempty"`
}

func (s *Server) listForgeRows(ctx context.Context, spaceID string, status brain.ForgeChangeStatus, limit int) ([]forgeListRow, error) {
	changes, err := s.Brain.Store.ListForgeChangeSummaries(ctx, spaceID, status, limit)
	if err != nil {
		return nil, err
	}
	out := make([]forgeListRow, 0, len(changes))
	now := time.Now()
	for _, ch := range changes {
		row := forgeListRow{
			ForgeChange: ch.ForgeChange, FileCount: ch.FileCount, StepTotal: len(workerStepPlan),
			Model: ch.Model, RouteReason: ch.RouteReason, StepDone: ch.StepDone, CurrentStep: ch.CurrentStep,
			Tokens: ch.Tokens, Checks: ch.Checks,
		}
		if ch.RunStarted != nil {
			end := now
			if ch.RunFinished != nil {
				end = *ch.RunFinished
			}
			elapsed := max(0, end.Sub(*ch.RunStarted).Milliseconds())
			row.ElapsedMs = &elapsed
		}
		if s.Router != nil && row.Model != "" {
			row.Tier = string(s.Router.ModelTier(row.Model))
		}
		out = append(out, row)
	}
	return out, nil
}
