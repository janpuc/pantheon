package brain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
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
		_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO tasks (`+taskCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`),
			t.ID, t.ProjectID, t.Title, t.Brief, string(t.Kind), string(t.Status), t.Priority, t.ClaimedByRunID, marshalJSON(t.Card), now, now)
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
	tasks, err := queryAll(ctx, s, `SELECT id, project_id, claimed_by_run_id, card_json FROM tasks WHERE status IN ('waiting_human','blocked') AND kind='human_gate'`, func(r rowScanner) (candidate, error) {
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
		res, err := s.exec(ctx, `UPDATE tasks SET status='done', card_json=?, updated_at=? WHERE id=? AND project_id=? AND status IN ('waiting_human','blocked') AND kind='human_gate' AND claimed_by_run_id=? AND card_json=? AND `+condition,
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

func forgeFileCount(files map[string]string, diffText, diffAST string) int {
	if len(files) > 0 {
		return len(files)
	}
	if n := diffFileCount(diffText); n > 0 {
		return n
	}
	return diffFileCount(diffAST)
}

// diffFileCount counts the file headers of a unified diff.
func diffFileCount(diff string) int {
	return strings.Count("\n"+diff, "\ndiff --git ")
}

// countJSONKeys counts the keys of a JSON object without decoding the values.
func countJSONKeys(raw string) int {
	dec := json.NewDecoder(strings.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return 0
	}
	count := 0
	for dec.More() {
		if _, err := dec.Token(); err != nil {
			return count
		}
		count++
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return count
		}
	}
	return count
}

// BackfillForgeFileCounts fills the file count of the changes written before the column
// existed. It runs at start up and in the periodic reconcile.
func (s *Store) BackfillForgeFileCounts(ctx context.Context) error {
	type row struct {
		id, filesJSON, diffText, diffAST string
	}
	rows, err := queryAll(ctx, s, `SELECT id, files_json, diff_text, diff_ast FROM forge_changes WHERE file_count=0`, func(r rowScanner) (row, error) {
		var out row
		err := r.Scan(&out.id, &out.filesJSON, &out.diffText, &out.diffAST)
		return out, err
	})
	if err != nil {
		return err
	}
	for _, r := range rows {
		count := 0
		if filesJSON := strings.TrimSpace(r.filesJSON); filesJSON != "" && filesJSON != "{}" && filesJSON != "null" {
			count = countJSONKeys(filesJSON)
		}
		if count == 0 {
			count = diffFileCount(r.diffText)
		}
		if count == 0 {
			count = diffFileCount(r.diffAST)
		}
		if count == 0 {
			continue
		}
		if err := s.execErr(ctx, `UPDATE forge_changes SET file_count=? WHERE id=? AND file_count=0`, count, r.id); err != nil {
			return fmt.Errorf("fill the file count of %s: %w", r.id, err)
		}
	}
	return nil
}

// addColumn adds a column once and ignores only the error of a column that already exists.
func (s *Store) addColumn(ctx context.Context, table, column, definition string) error {
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+definition); err != nil {
		if isDuplicateColumn(err) {
			return nil
		}
		return fmt.Errorf("add the column %s.%s: %w", table, column, err)
	}
	return nil
}

// isDuplicateColumn reports whether the error says that the column already exists.
func isDuplicateColumn(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate column") || strings.Contains(msg, "already exists")
}

type ForgeChangeSummary struct {
	ForgeChange
	FileCount   int
	Model       string
	RouteReason string
	StepDone    int
	CurrentStep string
	RunStarted  *time.Time
	RunFinished *time.Time
	Tokens      int
	Checks      []CheckFact
}

// CheckFact is one verification result of a change, short enough for a card line.
type CheckFact struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// checkFacts turns a run verdict into card facts. Outputs stay in the agent view.
func checkFacts(v *RunVerdict) []CheckFact {
	if v == nil {
		return nil
	}
	out := make([]CheckFact, 0, len(v.Sensors))
	for _, sv := range v.Sensors {
		st := "passed"
		switch {
		case sv.Status == "skipped":
			st = "skipped"
		case !sv.Passed:
			st = "failed"
		}
		reason := strings.Join(strings.Fields(sv.Reason), " ")
		if len(reason) > 160 {
			reason = reason[:160]
		}
		out = append(out, CheckFact{Name: sv.Name, Status: st, Reason: reason})
	}
	return out
}

// ListForgeChangeSummaries loads change and rail metadata without transferring file bodies or diffs.
func (s *Store) ListForgeChangeSummaries(ctx context.Context, spaceID string, status ForgeChangeStatus, limit int) ([]ForgeChangeSummary, error) {
	if limit <= 0 {
		limit = 80
	}
	spaceID = strings.TrimSpace(spaceID)
	status = ForgeChangeStatus(strings.TrimSpace(string(status)))
	return queryAll(ctx, s, forgeChangeSummaryQuery(), func(r rowScanner) (ForgeChangeSummary, error) {
		var out ForgeChangeSummary
		var verdict string
		var err error
		out.ForgeChange, err = scanForgeChangeWith(r, &out.FileCount, &out.Model, &out.RouteReason, &out.StepDone, &out.CurrentStep, &out.RunStarted, &out.RunFinished, &out.Tokens, &verdict)
		out.Checks = checkFacts(unmarshalPtr[RunVerdict](verdict))
		return out, err
	}, spaceID, spaceID, status, status, limit)
}

// forgeChangeSummaryQuery builds the list query. The stored file bodies are never parsed
// by it: Postgres rejects a NUL character when it converts them to jsonb, and one such
// change would fail the whole list. The file count comes from the column filled on write.
func forgeChangeSummaryQuery() string {
	cols := strings.NewReplacer("diff_ast", "'' AS diff_ast", "diff_text", "'' AS diff_text", ", files_json,", ", '{}' AS files_json,", ", brief,", ", '' AS brief,").Replace(forgeChangeCols)
	return `WITH selected AS (
		SELECT ` + cols + `, file_count
		FROM forge_changes WHERE (?='' OR space_id=?) AND (?='' OR status=?)
		ORDER BY updated_at DESC, id LIMIT ?
	), steps AS (
		SELECT run_id, phase, finished_at, status, step_name, model, route_reason,
		ROW_NUMBER() OVER (PARTITION BY run_id, status ORDER BY seq DESC, started_at DESC, id DESC) AS step_rank
		FROM run_steps WHERE run_id IN (SELECT run_id FROM selected WHERE run_id<>'')
	), rail AS (
		SELECT run_id, COUNT(DISTINCT CASE WHEN finished_at IS NOT NULL AND phase IN ('sandbox','generate','verify','finish') THEN phase END) AS step_done
		FROM steps GROUP BY run_id
	)
	SELECT selected.*, COALESCE(NULLIF(st.model,''), r.model, ''),
		CASE WHEN st.model<>'' THEN st.route_reason ELSE COALESCE(r.route_reason,'') END,
		COALESCE(rail.step_done,0), COALESCE(st.step_name,''), r.started_at, r.finished_at,
		COALESCE(r.input_tokens+r.output_tokens,0), COALESCE(r.verdict_json,'')
	FROM selected LEFT JOIN runs r ON r.id=selected.run_id
	LEFT JOIN rail ON rail.run_id=r.id
	LEFT JOIN steps st ON r.status IN ('queued','running') AND st.run_id=r.id AND st.step_rank=1 AND st.status='running'
	ORDER BY selected.updated_at DESC, selected.id`
}

func ForgeDisplayID(number int64) string {
	if number <= 0 {
		return ""
	}
	return "#" + strconv.FormatInt(number, 10)
}

func (c ForgeChange) QualifiedDisplayID() string {
	if c.Number <= 0 {
		return c.ID
	}
	return c.SpaceID + " " + ForgeDisplayID(c.Number)
}

// ParseForgeNumber separates a numbered reference from its Space or uses the supplied context.
func ParseForgeNumber(ref, space string) (string, int64, bool) {
	ref = strings.TrimSpace(ref)
	if prefix, suffix, ok := strings.Cut(ref, "#"); ok {
		if prefix != "" {
			space = strings.TrimSpace(prefix)
		}
		ref = suffix
	}
	if ref == "" || strings.Trim(ref, "0123456789") != "" {
		return "", 0, false
	}
	number, err := strconv.ParseInt(ref, 10, 64)
	return space, number, err == nil && number > 0
}

// QualifyForgeReference adds Space context to a number without changing other references.
func QualifyForgeReference(ref, space string) string {
	ref = strings.TrimSpace(ref)
	if space, number, ok := ParseForgeNumber(ref, strings.TrimSpace(space)); ok && space != "" {
		return space + ForgeDisplayID(number)
	}
	return ref
}

func (s *Store) migrateForgeNumbers(ctx context.Context) error {
	if err := s.addColumn(ctx, "forge_changes", "number", "BIGINT CHECK (number > 0)"); err != nil {
		return err
	}
	if err := s.execErr(ctx, `CREATE TABLE IF NOT EXISTS forge_change_numbers (space_id TEXT PRIMARY KEY, last_number BIGINT NOT NULL)`); err != nil {
		return err
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		// Lock allocation before ranking unnumbered rows. SQLite takes a write lock on UPDATE.
		lock := `UPDATE forge_change_numbers SET last_number=last_number WHERE 1=0`
		if s.driver == DriverPostgres {
			lock = `LOCK TABLE forge_change_numbers IN SHARE ROW EXCLUSIVE MODE`
		}
		for _, stmt := range []string{
			lock,
			`WITH ranked AS (
				SELECT c.id, COALESCE(n.last_number, 0) + ROW_NUMBER() OVER (PARTITION BY c.space_id ORDER BY c.created_at, c.id) AS assigned
				FROM forge_changes c LEFT JOIN forge_change_numbers n ON n.space_id=c.space_id WHERE c.number IS NULL
			)
			UPDATE forge_changes SET number=ranked.assigned FROM ranked WHERE forge_changes.id=ranked.id`,
			`INSERT INTO forge_change_numbers (space_id, last_number)
			SELECT space_id, MAX(number) FROM forge_changes WHERE number IS NOT NULL GROUP BY space_id
			ON CONFLICT(space_id) DO UPDATE SET last_number=excluded.last_number WHERE excluded.last_number > forge_change_numbers.last_number`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_forge_changes_space_number ON forge_changes(space_id, number)`,
		} {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("migrate Forge change numbers: %w", err)
			}
		}
		return nil
	})
}

// lockForgeNumber serializes allocation within a Space until the change write commits.
func (s *Store) lockForgeNumber(ctx context.Context, tx *sql.Tx, space string) (int64, error) {
	var last int64
	err := tx.QueryRowContext(ctx, s.rebind(`INSERT INTO forge_change_numbers (space_id, last_number) VALUES (?, 0)
		ON CONFLICT(space_id) DO UPDATE SET last_number=forge_change_numbers.last_number RETURNING last_number`), space).Scan(&last)
	return last, err
}

type DeliveryEvent struct {
	ChangeID     string    `json:"change_id"`
	Kind         string    `json:"kind"`
	CommitID     string    `json:"commit_id,omitempty"`
	Mirrored     bool      `json:"mirrored,omitempty"`
	RelatedRunID string    `json:"related_run_id,omitempty"`
	Detail       string    `json:"detail,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

const deliveryEventCols = `change_id, kind, commit_id, mirrored, related_run_id, detail, created_at`

func scanDeliveryEvent(r rowScanner) (DeliveryEvent, error) {
	var e DeliveryEvent
	err := r.Scan(&e.ChangeID, &e.Kind, &e.CommitID, &e.Mirrored, &e.RelatedRunID, &e.Detail, &e.CreatedAt)
	return e, err
}

func (s *Store) RecordDeliveryEvent(ctx context.Context, e DeliveryEvent) error {
	if err := s.execErr(ctx, `INSERT INTO forge_delivery_events (`+deliveryEventCols+`) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(change_id, kind) DO NOTHING`,
		e.ChangeID, e.Kind, e.CommitID, e.Mirrored, e.RelatedRunID, e.Detail, time.Now().UTC()); err != nil {
		return err
	}
	s.notify(ctx, PulseForgeUpdated, "", e.ChangeID)
	return nil
}

func (s *Store) GetDeliveryEvent(ctx context.Context, changeID, kind string) (*DeliveryEvent, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+deliveryEventCols+` FROM forge_delivery_events WHERE change_id=? AND kind=?`, changeID, kind), scanDeliveryEvent)
}

func (s *Store) ListDeliveryEvents(ctx context.Context, changeID string) ([]DeliveryEvent, error) {
	return queryAll(ctx, s, `SELECT `+deliveryEventCols+` FROM forge_delivery_events WHERE change_id=? ORDER BY created_at, kind`, scanDeliveryEvent, changeID)
}
