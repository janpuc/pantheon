package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

const forkPollInterval = 50 * time.Millisecond

// forkAgent spawns a child Agent in the target Space and waits for its terminal result.
// The child run carries ParentID and is bound to the target Space's compiled Brain packet,
// repositories, and MCP route allowlist through its normal StartRun path.
func (m *Manager) forkAgent(ctx context.Context, parent RunInput, spaceID, intent, model string) (string, error) {
	intent = strings.TrimSpace(intent)
	if intent == "" {
		return "", fmt.Errorf("intent is required")
	}
	targetSpace := strings.TrimSpace(spaceID)
	if targetSpace == "" {
		targetSpace = strings.TrimSpace(parent.ProjectID)
	}
	if targetSpace == "" {
		return "", fmt.Errorf("space_id is required")
	}
	if m.Brain == nil || m.Brain.Store == nil {
		return "", fmt.Errorf("brain store is not configured")
	}
	if _, err := m.Brain.Store.GetProject(ctx, targetSpace); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("Space %s not found", targetSpace)
		}
		return "", err
	}
	if cc, err := m.Brain.Store.GetCompiledContext(ctx, "project:"+targetSpace); err != nil || cc == nil {
		if _, cerr := m.CompileProjectContext(ctx, targetSpace); cerr != nil && m.Logger != nil {
			m.Logger.Warn("fork could not compile target Space Brain packet", "space_id", targetSpace, "err", cerr)
		}
	}
	childID := brain.NewID()
	in := RunInput{
		RunID: childID, ProjectID: targetSpace, Title: intent, Brief: intent,
		Role: strings.TrimSpace(parent.Role), Model: strings.TrimSpace(model),
		Purpose: "build", Origin: parent.Origin, Mode: parent.Mode,
		ParentID: strings.TrimSpace(parent.RunID),
	}
	if in.Role == "" {
		in.Role = string(router.RoleCode)
	}
	run, err := m.StartRun(ctx, in)
	if err != nil {
		return "", err
	}
	if run == nil {
		return "", fmt.Errorf("child Agent did not start")
	}
	ticker := time.NewTicker(forkPollInterval)
	defer ticker.Stop()
	for {
		current, err := m.Brain.Store.GetRun(ctx, run.ID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", fmt.Errorf("child Agent %s could not be read", run.ID)
			}
			return "", err
		}
		switch current.Status {
		case "queued", "running":
		default:
			return m.forkResult(ctx, targetSpace, current)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func (m *Manager) forkResult(ctx context.Context, targetSpace string, run *brain.Run) (string, error) {
	name := run.ID
	resultID := run.ID
	if ag, err := m.Brain.Store.GetAgent(ctx, run.ID); err == nil && ag != nil {
		if strings.TrimSpace(ag.Name) != "" {
			name = ag.Name
		}
		if strings.TrimSpace(ag.ResultID) != "" {
			resultID = ag.ResultID
		}
	}
	summary := strings.TrimSpace(run.Brief)
	if run.Verdict != nil && strings.TrimSpace(run.Verdict.Summary) != "" {
		summary = strings.TrimSpace(run.Verdict.Summary)
	}
	if summary == "" {
		summary = run.Status
	}
	if run.Status != "succeeded" {
		return "", fmt.Errorf("child Agent %s (%s) in Space %s %s: %s", name, run.ID, targetSpace, run.Status, summary)
	}
	return fmt.Sprintf("Child Agent %s (%s) in Space %s succeeded: %s. Result ID: %s", name, run.ID, targetSpace, summary, resultID), nil
}
