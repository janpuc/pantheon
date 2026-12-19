package brain

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
)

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

const EventRunCard EventKind = "run_card"

type RunCard struct {
	RunID        string `json:"run_id,omitempty"`
	URL          string `json:"url,omitempty"`
	SpaceID      string `json:"space_id"`
	TurnID       string `json:"turn_id,omitempty"`
	State        string `json:"state"`
	Text         string `json:"text"`
	Model        string `json:"model,omitempty"`
	ForkKind     string `json:"fork_kind,omitempty"`
	Attempt      int    `json:"attempt,omitempty"`
	RelatedRunID string `json:"related_run_id,omitempty"`
	ChangeID     string `json:"change_id,omitempty"`
	ChangeNumber int64  `json:"change_number,omitempty"`
	DisplayID    string `json:"display_id,omitempty"`
	DiffStat     string `json:"diff_stat,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// AppendRunCard writes one card milestone into the conversation where the work was asked for
// and into the conversation of its Space, so the card shows in both places. Work started
// without a conversation (a watcher, a cook) shows in its Space only. Replays are idempotent.
func (s *Store) AppendRunCard(ctx context.Context, origin *RunOrigin, key string, card RunCard) error {
	for _, entry := range runCardEntries(origin, key, card) {
		inserted, err := entry.insert(ctx, s.exec)
		if err != nil {
			return err
		}
		if inserted {
			s.notify(ctx, PulseStreamEvent, entry.project, entry.id)
		}
	}
	return nil
}

type runCardEntry struct {
	id, project string
	card        RunCard
}

func (e runCardEntry) insert(ctx context.Context, exec func(context.Context, string, ...any) (sql.Result, error)) (bool, error) {
	res, err := exec(ctx, `INSERT INTO events (`+eventCols+`) VALUES (?, 'default', '', ?, ?, ?, ?, TRUE, ?) ON CONFLICT(id) DO NOTHING`,
		e.id, e.project, e.card.RunID, EventRunCard, marshalJSON(e.card), time.Now().UTC())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func runCardEntries(origin *RunOrigin, key string, card RunCard) []runCardEntry {
	var entries []runCardEntry
	id := "run-card-" + card.RunID + "-" + key
	if origin != nil {
		inTurn := card
		inTurn.TurnID = origin.TurnID
		entries = append(entries, runCardEntry{id, origin.ProjectID, inTurn})
	}
	if card.SpaceID != "" && (origin == nil || origin.ProjectID != card.SpaceID) {
		entries = append(entries, runCardEntry{id + "-space", card.SpaceID, card})
	}
	return entries
}

func (ch *ForgeChange) DiffStat() string {
	return fmt.Sprintf("%d files changed, +%d/-%d", len(ch.Files)+len(ch.DeletedFiles), ch.Additions, ch.Deletions)
}

func (c *RunCard) SetChange(change *ForgeChange) {
	if change != nil {
		c.ChangeID, c.ChangeNumber, c.DisplayID = change.ID, change.Number, change.DisplayID
	}
}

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
