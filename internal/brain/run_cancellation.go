package brain

import (
	"context"
	"database/sql"
	"time"
)

// RecordRunDispatch stores the input of a run in the same transaction that checks it is still
// queued, so a run cannot be cancelled and dispatched at once. The stored input is what a run
// is resumed from after a restart.
func (s *Store) RecordRunDispatch(ctx context.Context, id, payload string) (string, error) {
	var saved string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE runs SET status=status WHERE id=? AND status='queued'`), id)
		if err := affectedStatus(res, err); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO run_dispatches (run_id, input_json) VALUES (?, ?) ON CONFLICT(run_id) DO NOTHING`), id, payload); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, s.rebind(`SELECT input_json FROM run_dispatches WHERE run_id=?`), id).Scan(&saved)
	})
	return saved, err
}

// DispatchAndActivateRun stores the run input and transitions the run from queued to running
// in one transaction, so a crash cannot leave a recorded dispatch stranded in queued status.
func (s *Store) DispatchAndActivateRun(ctx context.Context, id, payload string) (string, error) {
	var saved string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE runs SET status='running' WHERE id=? AND status='queued'`), id)
		if err := affectedStatus(res, err); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO run_dispatches (run_id, input_json) VALUES (?, ?) ON CONFLICT(run_id) DO NOTHING`), id, payload); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, s.rebind(`SELECT input_json FROM run_dispatches WHERE run_id=?`), id).Scan(&saved)
	})
	return saved, err
}

func (s *Store) GetRunDispatch(ctx context.Context, id string) (string, error) {
	var payload string
	err := s.queryRow(ctx, `SELECT input_json FROM run_dispatches WHERE run_id=?`, id).Scan(&payload)
	return payload, err
}

func (s *Store) RunCancellationPending(ctx context.Context, id string) (bool, error) {
	var pending bool
	err := s.queryRow(ctx, `SELECT EXISTS (SELECT 1 FROM run_cancellation_cleanup WHERE run_id=? AND completed_at IS NULL)`, id).Scan(&pending)
	return pending, err
}

func (s *Store) PendingRunCancellations(ctx context.Context) ([]string, error) {
	return queryAll(ctx, s, `SELECT run_id FROM run_cancellation_cleanup WHERE completed_at IS NULL ORDER BY attempted_at NULLS FIRST, run_id LIMIT 20`, scanString)
}

func (s *Store) RecordRunCancellationAttempt(ctx context.Context, id string, completed bool) error {
	now := time.Now().UTC()
	var completedAt *time.Time
	if completed {
		completedAt = &now
	}
	return s.execErr(ctx, `UPDATE run_cancellation_cleanup SET attempted_at=?, completed_at=? WHERE run_id=? AND completed_at IS NULL`, now, completedAt, id)
}

func (s *Store) queueRunCancellation(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO run_cancellation_cleanup (run_id) VALUES (?) ON CONFLICT(run_id) DO NOTHING`), id)
	return err
}

func (s *Store) EnsureRunCancellation(ctx context.Context, id string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return s.queueRunCancellation(ctx, tx, id) })
}
