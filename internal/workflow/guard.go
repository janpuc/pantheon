package workflow

import (
	"context"
	"database/sql"
	"errors"

	"github.com/janpuc/pantheon/internal/agenttools"
	"github.com/janpuc/pantheon/internal/router"
)

// authorizeAgentCommand enforces the hard-deny guard and consumes a durable single-use override
// only for the exact Agent and command it was granted for.
func (m *Manager) authorizeAgentCommand(ctx context.Context, in RunInput, cmd string) (context.Context, error) {
	violation := router.CheckCommandWithOverride(cmd, nil)
	if violation == nil {
		return ctx, nil
	}
	if m.Brain != nil && m.Brain.Store != nil {
		agentID := in.RunID
		if override, err := m.Brain.Store.GetGuardOverride(ctx, agentID, cmd); err == nil && override != nil {
			scoped := &router.GuardOverride{Reason: override.Reason, CommandHash: override.CommandHash, Consumed: override.Consumed}
			if router.CheckCommandWithOverride(cmd, scoped) == nil {
				consumed, cerr := m.Brain.Store.ConsumeGuardOverride(ctx, agentID, cmd)
				if cerr == nil && consumed {
					return router.WithGuardApproval(ctx, override.CommandHash), nil
				}
			}
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) && m.Logger != nil {
			m.Logger.Warn("read guard override failed", "run_id", agentID, "err", err)
		}
		if err := m.Brain.Store.RecordGuardRefusal(ctx, in.ProjectID, agentID, cmd, violation.Rule, violation.Reason); err != nil && m.Logger != nil {
			m.Logger.Warn("record guard refusal failed", "run_id", agentID, "err", err)
		}
	}
	violation.Message = agenttools.PolicyRefusalMessage("hard-deny [%s]: %s. Use a different command or ask the operator for a single-use override", violation.Rule, violation.Reason)
	return ctx, violation
}
