package brain

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sort"
	"strings"
	"time"
)

// RunOutcome is a compact outcome card derived from existing run, step, Forge,
// and tool-call rows without adding a new table.
type RunOutcome struct {
	RunID           string `json:"run_id"`
	Status          string `json:"status"`
	VerdictSuccess  bool   `json:"verdict_success"`
	VerdictSummary  string `json:"verdict_summary,omitempty"`
	BudgetHit       string `json:"budget_hit,omitempty"`
	Turns           int    `json:"turns"`
	ToolCalls       int    `json:"tool_calls"`
	FailedToolCalls int    `json:"failed_tool_calls"`
	// RepeatGuardHits counts calls the repeat guard refused or replayed. They never run,
	// so they have no durable tool call row and are not in ToolCalls.
	RepeatGuardHits    int            `json:"repeat_guard_hits"`
	ToolFailuresByTool map[string]int `json:"tool_failures_by_tool"`
	SensorsPassed      int            `json:"sensors_passed"`
	SensorsFailed      int            `json:"sensors_failed"`
	FilesChanged       int            `json:"files_changed"`
	ChangedFiles       []string       `json:"changed_files"`
	ChangeID           string         `json:"change_id,omitempty"`
	ChangeStatus       string         `json:"change_status,omitempty"`
	InputTokens        int            `json:"input_tokens"`
	CachedTokens       int            `json:"cached_tokens"`
	OutputTokens       int            `json:"output_tokens"`
	WallTimeSeconds    float64        `json:"wall_time_seconds"`
	Model              string         `json:"model"`
}

// GetRunOutcome computes one compact run outcome card from existing tables.
func (s *Store) GetRunOutcome(ctx context.Context, id string) (*RunOutcome, error) {
	run, err := s.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	steps, err := s.ListRunSteps(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	out := &RunOutcome{
		RunID:              run.ID,
		Status:             run.Status,
		ToolFailuresByTool: map[string]int{},
		ChangedFiles:       []string{},
		InputTokens:        run.InputTokens,
		CachedTokens:       run.CachedTokens,
		OutputTokens:       run.OutputTokens,
		Model:              run.Model,
	}
	if run.Verdict != nil {
		out.VerdictSuccess = run.Verdict.Success
		out.VerdictSummary = run.Verdict.Summary
		out.BudgetHit = run.Verdict.BudgetHit
		for _, sensor := range run.Verdict.Sensors {
			if sensor.Status == "skipped" {
				continue
			}
			if sensor.Passed {
				out.SensorsPassed++
			} else {
				out.SensorsFailed++
			}
		}
	}
	for _, st := range steps {
		if st.Phase == "generate" {
			out.Turns++
		}
	}
	if err := s.aggregateRunToolCalls(ctx, run.ID, steps, out); err != nil {
		return nil, err
	}
	for _, st := range steps {
		if st.Phase == "tool" && strings.Contains(st.Detail, "Pantheon repeat guard:") {
			out.RepeatGuardHits++
		}
	}
	change, err := s.GetForgeChangeByRun(ctx, run.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	files := map[string]struct{}{}
	if change != nil {
		out.ChangeID = change.ID
		out.ChangeStatus = string(change.Status)
		for name := range change.Files {
			files[name] = struct{}{}
		}
		for _, name := range change.DeletedFiles {
			files[name] = struct{}{}
		}
	}
	// Only the Forge diff and the verdict list real changes. Tool steps also record the
	// paths of reads and failed writes, so they are not evidence of a change.
	if len(files) == 0 && run.Verdict != nil {
		for _, name := range run.Verdict.FilesCreated {
			files[name] = struct{}{}
		}
	}
	for name := range files {
		out.ChangedFiles = append(out.ChangedFiles, name)
	}
	sort.Strings(out.ChangedFiles)
	out.FilesChanged = len(out.ChangedFiles)
	end := time.Now().UTC()
	if run.FinishedAt != nil {
		end = *run.FinishedAt
	}
	if sec := end.Sub(run.StartedAt).Seconds(); sec > 0 {
		out.WallTimeSeconds = math.Round(sec*1000) / 1000
	}
	return out, nil
}

func (s *Store) aggregateRunToolCalls(ctx context.Context, runID string, steps []RunStep, out *RunOutcome) error {
	type toolStatus struct {
		tool, status string
		count        int
	}
	rows, err := queryAll(ctx, s, `SELECT tool, status, COUNT(*) FROM tool_calls WHERE agent_id = ? GROUP BY tool, status`, func(r rowScanner) (toolStatus, error) {
		var row toolStatus
		return row, r.Scan(&row.tool, &row.status, &row.count)
	}, runID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		out.ToolCalls += row.count
		if row.status == ToolCallStatusFailed {
			out.FailedToolCalls += row.count
			if name := strings.TrimSpace(row.tool); name != "" {
				out.ToolFailuresByTool[name] += row.count
			}
		}
	}
	if out.ToolCalls > 0 {
		return nil
	}
	for _, st := range steps {
		if st.Phase != "tool" {
			continue
		}
		out.ToolCalls++
		if st.Status != "failed" {
			continue
		}
		out.FailedToolCalls++
		name := ""
		if fields := strings.Fields(st.Summary); len(fields) > 0 {
			name = fields[0]
		}
		if name == "" {
			name = st.StepName
		}
		if name != "" {
			out.ToolFailuresByTool[name]++
		}
	}
	return nil
}
