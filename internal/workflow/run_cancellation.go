package workflow

import (
	"context"
	"errors"
	"fmt"
)

// ReconcileRunCancellations retries incomplete cleanup using state shared by all replicas.
func (m *Manager) ReconcileRunCancellations(ctx context.Context) error {
	ids, err := m.Brain.Store.PendingRunCancellations(ctx)
	if err != nil {
		return err
	}
	var failures error
	for _, id := range ids {
		if ctx.Err() != nil {
			return errors.Join(failures, ctx.Err())
		}
		if err := m.cleanupCancelledRun(ctx, id); err != nil {
			failures = errors.Join(failures, fmt.Errorf("clean up cancelled run %s: %w", id, err))
		}
	}
	return failures
}

func (m *Manager) cleanupCancelledRun(ctx context.Context, id string) error {
	pending, err := m.Brain.Store.RunCancellationPending(ctx, id)
	if err != nil || !pending {
		return err
	}
	err = m.stopCancelledExecution(ctx, id)
	return errors.Join(err, m.Brain.Store.RecordRunCancellationAttempt(ctx, id, err == nil))
}

// stopCancelledExecution stops what a cancelled run left behind: the execution in this
// process, and its sandbox. Another process notices the cancelled status at its next step.
func (m *Manager) stopCancelledExecution(ctx context.Context, id string) error {
	if _, err := m.Brain.Store.GetRun(ctx, id); err != nil {
		return err
	}
	if m.inflight != nil {
		m.inflight.mu.Lock()
		cancel := m.inflight.runCancel[id]
		m.inflight.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
	if runtime, ok := m.Runtime.(interface {
		DestroyRun(context.Context, string, string) error
	}); ok {
		return runtime.DestroyRun(ctx, m.Namespace, id)
	}
	return nil
}
