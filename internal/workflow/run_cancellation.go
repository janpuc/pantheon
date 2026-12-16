package workflow

import (
	"context"
	"database/sql"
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

func (m *Manager) stopCancelledExecution(ctx context.Context, id string) error {
	run, err := m.Brain.Store.GetRun(ctx, id)
	if err != nil {
		return err
	}
	if run.RestateInvocationID == "" {
		payload, err := m.Brain.Store.GetRunDispatch(ctx, id)
		if err == nil {
			// The same workflow key recovers the invocation ID if the send response was lost.
			run, err = m.sendRecordedRun(ctx, id, payload)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	killErr := m.CancelInvocation(ctx, run.RestateInvocationID)
	var sandboxErr error
	if runtime, ok := m.Runtime.(interface {
		DestroyRun(context.Context, string, string) error
	}); ok {
		sandboxErr = runtime.DestroyRun(ctx, m.Namespace, id)
	}
	return errors.Join(killErr, sandboxErr)
}
