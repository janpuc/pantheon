package brain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

var ErrStateChanged = errors.New("The item is no longer in the expected state.")

func statusReasonSentence(raw, fallback string) string {
	s := strings.Join(strings.Fields(strings.NewReplacer("—", ",", "–", ",", ";", ",", "…", " ", "...", " ").Replace(raw)), " ")
	end := len(s)
	for _, stop := range []string{". ", "! ", "? "} {
		if i := strings.Index(s, stop); i >= 0 {
			end = min(end, i)
		}
	}
	s = strings.TrimRight(s[:end], ".,!? ")
	if s == "" {
		return fallback
	}
	return s + "."
}

func setTerminalStatusMetadata(status, noun string, reason, actor *string, changedAt **time.Time, now time.Time) {
	switch status {
	case "abandoned", "cancelled", "failed", "declined":
		*reason = statusReasonSentence(*reason, fmt.Sprintf("The %s was %s.", noun, status))
		setDefault(actor, "system")
		setDefault(changedAt, &now)
	}
}

func affectedStatus(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrStateChanged
	}
	return err
}

// withForgeShortID maintains the deprecated API identifier for legacy clients.
func (s *Store) withForgeShortID(ctx context.Context, id string, save func(string) error) error {
	var existing string
	if err := s.queryRow(ctx, `SELECT short_id FROM forge_changes WHERE id=?`, id).Scan(&existing); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if existing != "" {
		return save(existing)
	}
	const alphabet = "bcdfghjklmnpqrstvwxyz"
	sum := sha256.Sum256([]byte(id))
	letters := make([]byte, 0, len(sum))
	for n := 3; ; n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if n > len(letters) {
			for _, b := range sum {
				letters = append(letters, alphabet[int(b)%len(alphabet)])
			}
			sum = sha256.Sum256(sum[:])
		}
		err := save(string(letters[:n]))
		if err == nil {
			return nil
		}
		msg := err.Error()
		if !strings.Contains(msg, "idx_forge_short_id") && !strings.Contains(msg, "forge_changes.short_id") {
			return err
		}
	}
}

// BackfillForgeShortIDs gives every change without a short id one. It runs at start up and
// in the periodic reconcile, so a row written by an older replica gets its id in time.
func (s *Store) BackfillForgeShortIDs(ctx context.Context) error {
	ids, err := queryAll(ctx, s, `SELECT id FROM forge_changes WHERE short_id='' ORDER BY created_at, id`, scanString)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.withForgeShortID(ctx, id, func(shortID string) error {
			return s.execErr(ctx, `UPDATE forge_changes SET short_id=? WHERE id=? AND short_id=''`, shortID, id)
		}); err != nil {
			return err
		}
	}
	return nil
}

// RecordForgeDecisionWait attaches the closed gate's wait to the run's finish step.
func (s *Store) RecordForgeDecisionWait(ctx context.Context, ch *ForgeChange, closedAt time.Time) error {
	if ch.StatusChangedAt == nil || ch.RunID == "" {
		return nil
	}
	wait := closedAt.Sub(*ch.StatusChangedAt)
	if wait <= 2*time.Second {
		return nil
	}
	return s.execErr(ctx, `UPDATE run_steps SET wait_reason='decision', wait_ms=? WHERE id=(SELECT id FROM run_steps WHERE run_id=? AND phase='finish' ORDER BY seq DESC LIMIT 1) AND NOT EXISTS (SELECT 1 FROM runs WHERE id=? AND status IN ('cancelled','timed_out'))`, wait.Milliseconds(), ch.RunID, ch.RunID)
}

func (s *Store) AbandonForgeChange(ctx context.Context, ch *ForgeChange) error {
	now := time.Now().UTC()
	var taskID string
	if ch.Gate != nil {
		taskID = ch.Gate.TaskID
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE forge_changes SET status='abandoned', prev_status=status, status_reason=?, status_actor=?, status_changed_at=?, updated_at=? WHERE id=? AND status=? AND status NOT IN ('landed','abandoned') AND NOT EXISTS (SELECT 1 FROM runs WHERE id=forge_changes.run_id AND status IN ('queued','running'))`), ch.StatusReason, ch.StatusActor, ch.StatusChangedAt, ch.StatusChangedAt, ch.ID, ch.PrevStatus)
		if err := affectedStatus(res, err); err != nil {
			return err
		}
		_, err = s.resolveTasksForForgeChange(ctx, tx, ch.SpaceID, ch.RunID, taskID, "abandoned", now)
		return err
	})
	if err == nil {
		s.notify(ctx, PulseForgeUpdated, ch.SpaceID, ch.ID)
		s.recordForgeLessonByIDBestEffort(ctx, ch.ID)
		s.notify(ctx, PulseInboxUpdated, ch.SpaceID, "")
	}
	return err
}

func (s *Store) GetForgeGateRetry(ctx context.Context, id string) (choice, input string, err error) {
	err = s.queryRow(ctx, `SELECT choice, input_json FROM forge_gate_retries WHERE change_id=?`, id).Scan(&choice, &input)
	return
}

// ReserveForgeGateRetry saves the replacement input before dispatch and shares it across requests.
func (s *Store) ReserveForgeGateRetry(ctx context.Context, id, choice, inputJSON string) (string, error) {
	var input string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE forge_changes SET status=status WHERE id=? AND status='gate'`), id)
		if err := affectedStatus(res, err); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO forge_gate_retries (change_id, choice, input_json) VALUES (?, ?, ?) ON CONFLICT(change_id) DO NOTHING`), id, choice, inputJSON)
		if err != nil {
			return err
		}
		var existingChoice string
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT choice, input_json FROM forge_gate_retries WHERE change_id=?`), id).Scan(&existingChoice, &input); err != nil {
			return err
		}
		if existingChoice != choice {
			return ErrStateChanged
		}
		return nil
	})
	return input, err
}

func (s *Store) SealForgeGate(ctx context.Context, ch *ForgeChange, choice string) error {
	now := time.Now().UTC()
	var taskID string
	if ch.Gate != nil {
		taskID = ch.Gate.TaskID
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE forge_changes SET status=status WHERE id=? AND status='gate'`), ch.ID)
		if err := affectedStatus(res, err); err != nil {
			return err
		}
		var reserved string
		err = tx.QueryRowContext(ctx, s.rebind(`SELECT choice FROM forge_gate_retries WHERE change_id=?`), ch.ID).Scan(&reserved)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if (choice == "decline" && reserved != "") || (choice != "decline" && reserved != choice) {
			return ErrStateChanged
		}
		_, err = tx.ExecContext(ctx, s.rebind(`UPDATE forge_changes SET status=?, status_reason=?, status_actor=?, status_changed_at=?, updated_at=? WHERE id=?`), ch.Status, ch.StatusReason, ch.StatusActor, ch.StatusChangedAt, now, ch.ID)
		if err != nil {
			return err
		}
		_, err = s.resolveTasksForForgeChange(ctx, tx, ch.SpaceID, ch.RunID, taskID, choice, now)
		return err
	})
	if err == nil {
		s.notify(ctx, PulseForgeUpdated, ch.SpaceID, ch.ID)
		s.recordForgeLessonByIDBestEffort(ctx, ch.ID)
		s.notify(ctx, PulseInboxUpdated, ch.SpaceID, "")
	}
	return err
}

// CreateForgeDecisionTask serializes publishing a decision with closure of its change.
func (s *Store) CreateForgeDecisionTask(ctx context.Context, changeID string, t *Task) error {
	now := time.Now().UTC()
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE forge_changes SET status=status WHERE id=? AND status IN ('gate','conflict','ready')`), changeID)
		if err := affectedStatus(res, err); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO tasks (`+taskCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`),
			t.ID, t.ProjectID, t.Title, t.Brief, string(t.Kind), string(t.Status), t.Priority, t.ClaimedByRunID, t.RestateAwakeableID, marshalJSON(t.Card), now, now)
		return err
	})
	if err == nil {
		s.notify(ctx, PulseInboxUpdated, t.ProjectID, t.ID)
	}
	return err
}

func (s *Store) RestoreForgeChange(ctx context.Context, id string) (*ForgeChange, error) {
	ch, err := s.GetForgeChange(ctx, id)
	if err != nil {
		return nil, err
	}
	switch ch.PrevStatus {
	case ForgeStatusReady, ForgeStatusGate, ForgeStatusConflict, ForgeStatusFrozen:
	default:
		return nil, ErrStateChanged
	}
	now := time.Now().UTC()
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE forge_changes SET status=prev_status, prev_status='', status_reason='Restored by you.', status_actor='user', status_changed_at=?, updated_at=? WHERE id=? AND status='abandoned' AND prev_status=? AND NOT EXISTS (SELECT 1 FROM runs WHERE id=forge_changes.run_id AND status IN ('cancelled', 'timed_out'))`), now, now, ch.ID, ch.PrevStatus)
		if err := affectedStatus(res, err); err != nil {
			return err
		}
		if ch.PrevStatus == ForgeStatusGate {
			var tc string
			if err := tx.QueryRowContext(ctx, s.rebind(`SELECT gate_json FROM forge_changes WHERE id=?`), ch.ID).Scan(&tc); err != nil {
				return err
			}
			if gate := unmarshalPtr[ForgeGate](tc); gate != nil && gate.TaskID != "" {
				t, err := scanTask(tx.QueryRowContext(ctx, s.rebind(`SELECT `+taskCols+` FROM tasks WHERE id=?`), gate.TaskID))
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				}
				if err != nil {
					return err
				}
				if t.Card != nil {
					t.Card.ChosenOption, t.Card.DecisionNotes = "", ""
				}
				return execTaskState(ctx, tx, s, t.ID, TaskStatusWaitingHuman, t.Card, now)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.notify(ctx, PulseForgeUpdated, ch.SpaceID, ch.ID)
	return s.GetForgeChange(ctx, ch.ID)
}

func execTaskState(ctx context.Context, tx *sql.Tx, s *Store, id string, status TaskStatus, card *InboxCard, now time.Time) error {
	_, err := tx.ExecContext(ctx, s.rebind(`UPDATE tasks SET status=?, card_json=?, updated_at=? WHERE id=?`), status, marshalJSON(card), now, id)
	return err
}

type RecentForgeChange struct {
	Number    int64             `json:"number"`
	Title     string            `json:"title"`
	Status    ForgeChangeStatus `json:"status"`
	UpdatedAt time.Time         `json:"updated_at"`
}

func (s *Store) RecentForgeChanges(ctx context.Context, spaceID string, limit int) ([]RecentForgeChange, error) {
	return queryAll(ctx, s, `SELECT COALESCE(number, 0), title, status, updated_at FROM forge_changes WHERE space_id=? ORDER BY updated_at DESC, id LIMIT ?`, func(r rowScanner) (RecentForgeChange, error) {
		var change RecentForgeChange
		err := r.Scan(&change.Number, &change.Title, &change.Status, &change.UpdatedAt)
		return change, err
	}, spaceID, limit)
}

type ForgeXRaySummary struct {
	Counts     map[string]int `json:"counts"`
	Blocked    int            `json:"blocked"`
	Landlock   string         `json:"landlock"`
	ObservedBy string         `json:"observed_by"`
}

// Retain the timestamp and source of legacy sandbox claims without presenting them as processes.
const xrayObservedEvents = ` FROM (
	SELECT id, change_id, run_id, source, created_at,
	CASE WHEN legacy_sandbox THEN 'sandbox' ELSE kind END AS kind,
	CASE WHEN legacy_sandbox THEN '' ELSE bin_name END AS bin_name,
	CASE WHEN legacy_sandbox THEN 'landlock' ELSE target END AS target,
	CASE WHEN legacy_sandbox AND detail LIKE '%landlock=true' THEN 'on'
	     WHEN legacy_sandbox AND detail LIKE '%landlock=false' THEN 'off'
	     ELSE detail END AS detail
	FROM (SELECT *, (source='worker' AND kind='exec' AND detail LIKE 'driver=% claim_ms=% landlock=%') AS legacy_sandbox FROM forge_xray_events) AS raw_events
) AS observed_events`

func (s *Store) SummarizeForgeXRay(ctx context.Context, changeID, runID string) (ForgeXRaySummary, error) {
	out := ForgeXRaySummary{Counts: make(map[string]int), Landlock: "unknown", ObservedBy: "none"}
	const filter = xrayObservedEvents + ` WHERE (change_id=? OR (run_id=? AND run_id<>''))`
	rows, err := s.query(ctx, `SELECT kind, source, COUNT(*)`+filter+` GROUP BY kind, source`, changeID, runID)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var kind, source string
		var count int
		if err := rows.Scan(&kind, &source, &count); err != nil {
			rows.Close()
			return out, err
		}
		out.Counts[kind] += count
		if source == "kernel" || source == "tetragon" {
			out.ObservedBy = "kernel"
		} else if out.ObservedBy == "none" {
			out.ObservedBy = "worker"
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	out.Blocked = out.Counts["blocked"]
	err = s.queryRow(ctx, `SELECT detail`+filter+` AND kind='sandbox' AND target='landlock' ORDER BY created_at DESC LIMIT 1`, changeID, runID).Scan(&out.Landlock)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return out, err
}

// ReconcileForgeTasks closes cards that no longer represent an actionable Forge decision.
func (s *Store) ReconcileForgeTasks(ctx context.Context, logger *slog.Logger) (int, error) {
	type candidate struct {
		id, spaceID, claimedRunID, rawCard string
	}
	tasks, err := queryAll(ctx, s, `SELECT id, project_id, claimed_by_run_id, card_json FROM tasks WHERE status IN ('waiting_human','blocked') AND kind='human_gate' AND restate_awakeable_id=''`, func(r rowScanner) (candidate, error) {
		var t candidate
		err := r.Scan(&t.id, &t.spaceID, &t.claimedRunID, &t.rawCard)
		return t, err
	})
	if err != nil {
		return 0, err
	}
	type taskLink struct {
		id, spaceID, runID, rawGate string
	}
	links, err := queryAll(ctx, s, `SELECT id, space_id, run_id, gate_json FROM forge_changes WHERE gate_json NOT IN ('','null') ORDER BY updated_at DESC, id`, func(r rowScanner) (taskLink, error) {
		var link taskLink
		err := r.Scan(&link.id, &link.spaceID, &link.runID, &link.rawGate)
		return link, err
	})
	if err != nil {
		return 0, err
	}
	direct := make(map[string]taskLink)
	for _, link := range links {
		if gate := unmarshalPtr[ForgeGate](link.rawGate); gate != nil && gate.TaskID != "" && direct[gate.TaskID].id == "" {
			direct[gate.TaskID] = link
		}
	}
	closed := 0
	for _, t := range tasks {
		card := unmarshalPtr[InboxCard](t.rawCard)
		runID := t.claimedRunID
		var linkPredicate string
		var linkArgs []any
		if link := direct[t.id]; link.id != "" && link.spaceID == t.spaceID {
			runID = link.runID
			linkPredicate, linkArgs = `id=? AND gate_json=?`, []any{link.id, link.rawGate}
		} else {
			if runID == "" && isForgeReviewCard(t.id, card) {
				runID = card.RunID
			}
			if runID == "" {
				continue
			}
			linkPredicate = `id=(SELECT id FROM forge_changes WHERE space_id=? AND run_id=? ORDER BY updated_at DESC, id LIMIT 1)`
			linkArgs = []any{t.spaceID, runID}
		}

		var reason, condition string
		var args []any
		var runStatus string
		err := s.queryRow(ctx, `SELECT status FROM runs WHERE id=? AND project_id=? AND status IN ('cancelled','timed_out')`, runID, t.spaceID).Scan(&runStatus)
		switch {
		case err == nil:
			reason = fmt.Sprintf("The linked run is %s.", runStatus)
			condition = `EXISTS (SELECT 1 FROM runs WHERE id=? AND project_id=? AND status=?)`
			args = []any{runID, t.spaceID, runStatus}
			if link := direct[t.id]; link.id != "" && link.spaceID == t.spaceID {
				condition += ` AND EXISTS (SELECT 1 FROM forge_changes WHERE ` + linkPredicate + `)`
				args = append(args, linkArgs...)
			}
		case !errors.Is(err, sql.ErrNoRows):
			return closed, err
		default:
			var status ForgeChangeStatus
			err = s.queryRow(ctx, `SELECT status FROM forge_changes WHERE `+linkPredicate+` AND status NOT IN ('gate','conflict','ready')`, linkArgs...).Scan(&status)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return closed, err
			}
			reason = fmt.Sprintf("The linked change is %s.", status)
			condition = `EXISTS (SELECT 1 FROM forge_changes WHERE ` + linkPredicate + ` AND status=?)`
			args = append(linkArgs, status)
		}
		rawCard := t.rawCard
		if card != nil && card.ChosenOption == "" {
			card.ChosenOption, card.DecisionNotes = "closed", reason
			rawCard = marshalJSON(card)
		}
		res, err := s.exec(ctx, `UPDATE tasks SET status='done', card_json=?, updated_at=? WHERE id=? AND project_id=? AND status IN ('waiting_human','blocked') AND kind='human_gate' AND restate_awakeable_id='' AND claimed_by_run_id=? AND card_json=? AND `+condition,
			append([]any{rawCard, time.Now().UTC(), t.id, t.spaceID, t.claimedRunID, t.rawCard}, args...)...)
		if err := affectedStatus(res, err); errors.Is(err, ErrStateChanged) {
			continue
		} else if err != nil {
			return closed, err
		}
		closed++
		s.notify(ctx, PulseInboxUpdated, t.spaceID, t.id)
		if logger != nil {
			logger.Info("forge_task_reconciled", "task_id", t.id, "reason", reason)
		}
	}
	return closed, nil
}

func isForgeReviewCard(taskID string, card *InboxCard) bool {
	if card == nil || card.RunID == "" {
		return false
	}
	if taskID == "review-"+card.RunID {
		return true
	}
	// Prior releases did not assign a stable review task ID.
	opts := card.Options
	return len(opts) == 2 && opts[0].Label == "Retry Run" && opts[1].Label == "Park" ||
		len(opts) == 3 && opts[0].Label == "Approve & Ship" && opts[1].Label == "Request Changes" && opts[2].Label == "Park Project"
}
