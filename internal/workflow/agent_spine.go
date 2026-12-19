package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/redact"
)

const (
	agentLeaseTTL         = 60 * time.Second
	agentCheckpointPrefix = "refs/pantheon/agents/"
)

var agentLeaseRenewInterval = 10 * time.Second

func runAgentPurpose(in RunInput) string {
	if purpose := strings.TrimSpace(in.Purpose); purpose != "" {
		return purpose
	}
	if in.RaceArm {
		return "arena"
	}
	return "build"
}

func runAgentIntent(in RunInput) string {
	return firstNonEmpty(strings.TrimSpace(in.Title), strings.TrimSpace(in.Brief), "Run in "+in.ProjectID)
}

// runAgentSpine owns the durable Agent row, fenced lease, and tool_calls trail for one run.
type runAgentSpine struct {
	mgr         *Manager
	in          RunInput
	agent       *brain.Agent
	owner       string
	epoch       int64
	checkpoint  string
	resumed     bool
	ambiguous   []brain.ToolCall
	prior       []brain.ToolCall
	renewCancel context.CancelFunc
	cancel      context.CancelFunc
	renewWG     sync.WaitGroup
}

func agentLeaseOwner(in RunInput) string {
	suffix := "worker"
	if id := brain.NewID(); len(id) >= 6 {
		suffix = strings.ToLower(id[len(id)-6:])
	}
	return fmt.Sprintf("pantheond-%d-%s", os.Getpid(), suffix)
}

// ensureRunAgentRecord creates or refreshes the durable Agent row for a run.
func (m *Manager) ensureRunAgentRecord(ctx context.Context, in RunInput, run *brain.Run) error {
	if m.Brain == nil || m.Brain.Store == nil {
		return nil
	}
	store := m.Brain.Store
	intent := runAgentIntent(in)
	purpose := runAgentPurpose(in)
	model := firstNonEmpty(in.Model, run.Model)
	if ag, err := store.GetAgent(ctx, in.RunID); err == nil {
		name := firstNonEmpty(strings.TrimSpace(ag.Name), DeriveAgentName(intent, nil))
		if strings.TrimSpace(in.ParentID) != "" && strings.TrimSpace(ag.ParentID) == "" {
			_ = store.UpdateAgentParent(ctx, ag.ID, in.ParentID)
		}
		return store.UpdateAgentRunInfo(ctx, ag.ID, name, firstNonEmpty(ag.Purpose, purpose), firstNonEmpty(ag.Intent, intent), firstNonEmpty(model, ag.Model), ag.Status)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	existing, err := store.ListAgents(ctx, in.ProjectID)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(existing))
	for _, ag := range existing {
		if ag.Name != "" {
			names = append(names, ag.Name)
		}
	}
	budget, _ := json.Marshal(in.Budget)
	ag := &brain.Agent{
		ID: in.RunID, SpaceID: in.ProjectID, ParentID: strings.TrimSpace(in.ParentID), Name: DeriveAgentName(intent, names),
		Purpose: purpose, Intent: intent, Status: "queued", Model: model, BudgetJSON: budget,
	}
	return store.CreateAgent(ctx, ag)
}

func (m *Manager) beginRunAgent(ctx context.Context, runCancel context.CancelFunc, in RunInput) (*runAgentSpine, error) {
	if m.Brain == nil || m.Brain.Store == nil {
		return nil, nil
	}
	store := m.Brain.Store
	existing, err := store.GetAgent(ctx, in.RunID)
	wasRunning := false
	switch {
	case errors.Is(err, sql.ErrNoRows):
		existing = nil
	case err != nil:
		return nil, err
	default:
		wasRunning = existing.Status == "running"
	}
	if existing == nil {
		if err := m.ensureRunAgentRecord(ctx, in, &brain.Run{Model: in.Model}); err != nil {
			return nil, err
		}
		if err := store.UpdateAgentRunInfo(ctx, in.RunID, DeriveAgentName(runAgentIntent(in), nil), runAgentPurpose(in), runAgentIntent(in), in.Model, "running"); err != nil {
			return nil, err
		}
	} else {
		name := firstNonEmpty(strings.TrimSpace(existing.Name), DeriveAgentName(runAgentIntent(in), nil))
		purpose := firstNonEmpty(existing.Purpose, runAgentPurpose(in))
		intent := firstNonEmpty(existing.Intent, runAgentIntent(in))
		model := firstNonEmpty(in.Model, existing.Model)
		if err := store.UpdateAgentRunInfo(ctx, existing.ID, name, purpose, intent, model, "running"); err != nil {
			return nil, err
		}
	}
	owner := agentLeaseOwner(in)
	lease, err := store.ClaimAgentLease(ctx, in.RunID, owner, agentLeaseTTL)
	if err != nil {
		return nil, err
	}
	spine := &runAgentSpine{
		mgr: m, in: in, agent: lease, owner: owner, epoch: lease.LeaseEpoch,
		checkpoint: lease.Checkpoint, resumed: wasRunning, cancel: runCancel,
	}
	if calls, err := store.ListToolCalls(ctx, in.RunID); err == nil {
		for _, tc := range calls {
			spine.prior = append(spine.prior, tc)
			if tc.Status == brain.ToolCallStatusAmbiguous && tc.Effect == brain.ToolEffectExternal {
				spine.ambiguous = append(spine.ambiguous, tc)
			}
		}
	}
	spine.startRenew()
	data, _ := json.Marshal(map[string]any{
		"agent_id": lease.ID, "name": lease.Name, "purpose": lease.Purpose, "intent": lease.Intent,
		"model": lease.Model, "lease_epoch": lease.LeaseEpoch, "lease_owner": owner,
		"resumed": wasRunning, "run_id": in.RunID,
	})
	if _, err := store.AppendOrderedEvent(ctx, brain.OrderedEventInput{
		SpaceID: in.ProjectID, AgentID: in.RunID, RunID: in.RunID, Kind: brain.EventAgentStarted, Data: data,
	}); err != nil {
		spine.stopRenew()
		return nil, err
	}
	return spine, nil
}

func (s *runAgentSpine) startRenew() {
	renewCtx, cancel := context.WithCancel(context.Background())
	s.renewCancel = cancel
	s.renewWG.Add(1)
	go func() {
		defer s.renewWG.Done()
		ticker := time.NewTicker(agentLeaseRenewInterval)
		defer ticker.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-ticker.C:
				rctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
				err := s.mgr.Brain.Store.RenewAgentLease(rctx, s.in.RunID, s.owner, s.epoch, agentLeaseTTL)
				stop()
				if err == nil {
					continue
				}
				if errors.Is(err, brain.ErrLeaseLost) {
					if s.cancel != nil {
						s.cancel()
					}
					return
				}
				if s.mgr.Logger != nil {
					s.mgr.Logger.Warn("renew agent lease failed", "run_id", s.in.RunID, "err", err)
				}
			}
		}
	}()
}

func (s *runAgentSpine) stopRenew() {
	if s == nil || s.renewCancel == nil {
		return
	}
	s.renewCancel()
	s.renewWG.Wait()
	s.renewCancel = nil
}

func (s *runAgentSpine) finish(ctx context.Context, status, resultID string) {
	if s == nil {
		return
	}
	s.stopRenew()
	store := s.mgr.Brain.Store
	data, _ := json.Marshal(map[string]any{
		"agent_id": s.in.RunID, "run_id": s.in.RunID, "status": status, "result_id": resultID,
		"lease_epoch": s.epoch, "checkpoint": s.checkpoint, "resumed": s.resumed,
	})
	event := brain.OrderedEventInput{
		SpaceID: s.in.ProjectID, AgentID: s.in.RunID, RunID: s.in.RunID, Kind: brain.EventAgentFinished, Data: data,
	}
	if err := store.FinishAgent(ctx, s.in.RunID, s.epoch, status, resultID, event); err != nil {
		if !errors.Is(err, brain.ErrLeaseLost) && s.mgr.Logger != nil {
			s.mgr.Logger.Warn("finish agent failed", "run_id", s.in.RunID, "err", err)
		}
	}
}

func (s *runAgentSpine) resumptionNotice() string {
	if s == nil || !s.resumed {
		return ""
	}
	return buildResumptionNotice(s.checkpoint, s.ambiguous, s.prior)
}

// buildResumptionNotice tells a resumed Agent where to restart and which external calls
// may already have happened so they are verified instead of replayed blindly.
func buildResumptionNotice(checkpoint string, ambiguous, prior []brain.ToolCall) string {
	lines := []string{"You are resuming this Agent after an interrupted worker lease."}
	if strings.TrimSpace(checkpoint) != "" {
		lines = append(lines, "Last checkpoint: "+strings.TrimSpace(checkpoint)+". Restart from that checkpoint state.")
	}
	var summaries []string
	for _, tc := range prior {
		if tc.Status == brain.ToolCallStatusAmbiguous {
			continue
		}
		summaries = append(summaries, fmt.Sprintf("- %s (%s): %s", tc.Tool, tc.Effect, tc.Status))
	}
	if len(summaries) > 0 {
		lines = append(lines, "Summary of prior steps:\n"+strings.Join(summaries, "\n"))
	}
	if len(ambiguous) > 0 {
		lines = append(lines, "An incomplete external tool call may already have occurred. Verify its effect first before proceeding. Never replay it blindly or assume it did not run.")
		for _, tc := range ambiguous {
			lines = append(lines, fmt.Sprintf("- %s may have occurred (status %s)", tc.Tool, tc.Status))
		}
	}
	return strings.Join(lines, "\n")
}

func agentToolEffect(name string) brain.ToolCallEffect {
	switch name {
	case "list_files", "find_files", "read_file", "search", "spot", "read_output", "git_diff", "run_sensors", "query_metrics", "query_logs", "tools":
		return brain.ToolEffectRead
	case "write_file", "edit_file", "run", "finish":
		return brain.ToolEffectWorkspace
	default:
		return brain.ToolEffectExternal
	}
}

func redactedToolArgs(raw string) json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		trimmed = "{}"
	}
	redacted := redact.RedactText(trimmed)
	if !json.Valid([]byte(redacted)) {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(redacted)
}

// priorCallByKey returns the latest durable ToolCall recorded for callKey before this
// execution resumed, so a recovered batch never blindly replays completed or ambiguous calls.
func (s *runAgentSpine) priorCallByKey(callKey string) (*brain.ToolCall, bool) {
	if s == nil || callKey == "" {
		return nil, false
	}
	for i := len(s.prior) - 1; i >= 0; i-- {
		if s.prior[i].CallKey == callKey {
			tc := s.prior[i]
			return &tc, true
		}
	}
	return nil, false
}

func (s *runAgentSpine) beginTool(ctx context.Context, callKey, tool, args string) (*brain.ToolCall, brain.ToolCallEffect, error) {
	effect := agentToolEffect(tool)
	tc := &brain.ToolCall{
		AgentID: s.in.RunID, LeaseEpoch: s.epoch, CallKey: callKey, Tool: tool,
		ArgsJSON: redactedToolArgs(args), Effect: effect, Status: brain.ToolCallStatusIntent,
	}
	if err := s.mgr.Brain.Store.RecordToolCallIntent(ctx, tc); err != nil {
		return nil, effect, err
	}
	return tc, effect, nil
}

func (s *runAgentSpine) finishTool(ctx context.Context, tc *brain.ToolCall, effect brain.ToolCallEffect, output string, failed bool) error {
	status := brain.ToolCallStatusDone
	if failed {
		status = brain.ToolCallStatusFailed
	}
	resultJSON, _ := json.Marshal(map[string]any{
		"output": agentToolExcerpt(output, 4000), "is_error": failed,
	})
	completeErr := s.mgr.Brain.Store.CompleteToolCall(ctx, s.in.RunID, tc.Seq, s.epoch, status, resultJSON)
	if completeErr == nil && effect == brain.ToolEffectWorkspace && !failed && tc.Tool != "finish" {
		s.checkpoint = agentCheckpointPrefix + s.in.RunID
		if err := s.mgr.Brain.Store.UpdateAgentCheckpoint(ctx, s.in.RunID, s.epoch, s.checkpoint); err != nil {
			completeErr = err
		}
	}
	s.emitStep(ctx, tc, effect, status, output, completeErr)
	return completeErr
}

func (s *runAgentSpine) emitStep(ctx context.Context, tc *brain.ToolCall, effect brain.ToolCallEffect, status, output string, callErr error) {
	data := map[string]any{
		"kind": "tool", "agent_id": s.in.RunID, "run_id": s.in.RunID, "tool": tc.Tool,
		"effect": string(effect), "status": status, "tool_call_seq": tc.Seq,
		"output": agentToolExcerpt(output, 1000), "timestamp": time.Now().UTC(),
	}
	if callErr != nil {
		data["error"] = redact.RedactText(callErr.Error())
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	if _, err := s.mgr.Brain.Store.AppendOrderedEvent(ctx, brain.OrderedEventInput{
		SpaceID: s.in.ProjectID, AgentID: s.in.RunID, RunID: s.in.RunID, Kind: brain.EventAgentStep, Data: raw,
	}); err != nil && s.mgr.Logger != nil {
		s.mgr.Logger.Warn("append agent step event failed", "run_id", s.in.RunID, "tool", tc.Tool, "err", err)
	}
}
