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
	return s.execErr(ctx, `INSERT INTO run_journal (run_id, seq, name, output_b64, created_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(run_id, seq) DO NOTHING`,
		runID, seq, name, base64.StdEncoding.EncodeToString(out), time.Now().UTC())
}

// DeleteRunJournal drops the journal of a run that has finished.
func (s *Store) DeleteRunJournal(ctx context.Context, runID string) error {
	return s.execErr(ctx, `DELETE FROM run_journal WHERE run_id=?`, runID)
}

// ResumableRun is a run that was dispatched and has not finished, with the input it started from.
type ResumableRun struct {
	RunID, Input string
}

// ListResumableRuns lists dispatched runs that are still running and were not touched since
// quiet, so the ones this process is executing are not listed twice.
func (s *Store) ListResumableRuns(ctx context.Context, newerThan time.Time, limit int) ([]ResumableRun, error) {
	return queryAll(ctx, s, `SELECT r.id, d.input_json FROM runs r JOIN run_dispatches d ON d.run_id = r.id
		WHERE r.status = 'running' AND r.started_at > ? ORDER BY r.started_at LIMIT ?`, func(rs rowScanner) (ResumableRun, error) {
		var rr ResumableRun
		err := rs.Scan(&rr.RunID, &rr.Input)
		return rr, err
	}, newerThan, limit)
}
