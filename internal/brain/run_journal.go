package brain

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"time"
)

// The run journal makes a run durable on Postgres alone. Every step of a run records its
// output under its position, so a run that was interrupted by a restart replays the steps it
// finished and carries on from the first one it did not.

// JournalStep returns the output recorded for step seq of a run, and whether there is one.
func (s *Store) JournalStep(ctx context.Context, runID string, seq int) ([]byte, string, bool, error) {
	var name, enc string
	err := s.queryRow(ctx, `SELECT name, output_b64 FROM run_journal WHERE run_id=? AND seq=?`, runID, seq).Scan(&name, &enc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	out, err := base64.StdEncoding.DecodeString(enc)
	return out, name, err == nil, err
}

// RecordJournalStep records the output of step seq. The first write wins.
func (s *Store) RecordJournalStep(ctx context.Context, runID string, seq int, name string, out []byte) error {
	return s.RecordJournalStepFenced(ctx, runID, seq, name, out, 0)
}

// RecordJournalStepFenced records a journal step only if epoch matches the Agent's current
// lease epoch (when epoch > 0), fencing stale executors from corrupting the journal.
func (s *Store) RecordJournalStepFenced(ctx context.Context, runID string, seq int, name string, out []byte, epoch int64) error {
	enc := base64.StdEncoding.EncodeToString(out)
	now := time.Now().UTC()
	if epoch <= 0 {
		return s.execErr(ctx, `INSERT INTO run_journal (run_id, seq, name, output_b64, created_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(run_id, seq) DO NOTHING`,
			runID, seq, name, enc, now)
	}
	return s.writeTx(ctx, func(tx *sql.Tx) error {
		var currentEpoch int64
		if err := tx.QueryRowContext(ctx, s.rebind(s.agentEpochLockQuery()), runID).Scan(&currentEpoch); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrLeaseLost
			}
			return err
		}
		if currentEpoch != epoch {
			return ErrLeaseLost
		}
		_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO run_journal (run_id, seq, name, output_b64, created_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(run_id, seq) DO NOTHING`),
			runID, seq, name, enc, now)
		return err
	})
}

// CompleteRunDispatch marks the workflow (execution, delivery and cleanup) finished so
// recovery no longer picks this run up.
func (s *Store) CompleteRunDispatch(ctx context.Context, runID string) error {
	return s.execErr(ctx, `UPDATE run_dispatches SET completed_at = ? WHERE run_id = ? AND completed_at IS NULL`, time.Now().UTC(), runID)
}

// WaitRunDispatchForLand sets aside a go-live intent until its review is resolved.
func (s *Store) WaitRunDispatchForLand(ctx context.Context, runID string) error {
	return s.execErr(ctx, `UPDATE run_dispatches SET awaiting_land = TRUE WHERE run_id = ? AND completed_at IS NULL`, runID)
}

// DeleteRunJournal drops the journal of a run that has finished.
func (s *Store) DeleteRunJournal(ctx context.Context, runID string) error {
	return s.execErr(ctx, `DELETE FROM run_journal WHERE run_id=?`, runID)
}

// ResumableRun is a run that was dispatched and has not finished, with the input it started from.
type ResumableRun struct {
	RunID, Input string
}

// ListResumableRuns lists dispatched runs whose workflow has not yet completed (including
// runs that saved a verdict right before crashing during delivery or cleanup).
func (s *Store) ListResumableRuns(ctx context.Context, newerThan time.Time, limit int) ([]ResumableRun, error) {
	return queryAll(ctx, s, `SELECT r.id, d.input_json FROM runs r JOIN run_dispatches d ON d.run_id = r.id
		WHERE d.completed_at IS NULL AND r.status NOT IN ('cancelled', 'timed_out')
			AND ((NOT d.awaiting_land AND r.started_at > ?) OR (d.awaiting_land AND EXISTS (
				SELECT 1 FROM forge_changes ch WHERE ch.run_id = r.id AND ch.status IN ('landed', 'abandoned', 'failed', 'declined')
			))) ORDER BY r.started_at LIMIT ?`, func(rs rowScanner) (ResumableRun, error) {
		var rr ResumableRun
		err := rs.Scan(&rr.RunID, &rr.Input)
		return rr, err
	}, newerThan, limit)
}
