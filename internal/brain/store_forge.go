package brain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// --- Forge Changes & Space Symbols ---

const forgeChangeCols = `id, space_id, change_id, commit_id, parent_ids_json, run_id, title, summary, status, has_conflict, behavior_changed, diff_ast, diff_text, additions, deletions, preview_url, screenshot_artifact_id, pre_land_op_id, post_land_op_id, files_json, created_at, updated_at, short_id, brief, retry_of, prev_status, status_reason, status_actor, status_changed_at, gate_json, deleted_files_json, repo_ops_json, number`

func scanForgeChange(r rowScanner) (ForgeChange, error) {
	return scanForgeChangeWith(r)
}

func scanForgeChangeWith(r rowScanner, extra ...any) (ForgeChange, error) {
	var c ForgeChange
	var parentsJSON, status, filesJSON, gateJSON, deletedFilesJSON, repoOpsJSON string
	var number sql.NullInt64
	if err := r.Scan(append([]any{
		&c.ID, &c.SpaceID, &c.ChangeID, &c.CommitID, &parentsJSON, &c.RunID,
		&c.Title, &c.Summary, &status, &c.HasConflict, &c.BehaviorChanged,
		&c.DiffAST, &c.DiffText, &c.Additions, &c.Deletions,
		&c.PreviewURL, &c.ScreenshotArtifactID, &c.PreLandOpID, &c.PostLandOpID,
		&filesJSON, &c.CreatedAt, &c.UpdatedAt, &c.ShortID, &c.Brief, &c.RetryOf, &c.PrevStatus,
		&c.StatusReason, &c.StatusActor, &c.StatusChangedAt, &gateJSON, &deletedFilesJSON, &repoOpsJSON, &number,
	}, extra...)...); err != nil {
		return c, err
	}
	c.Number, c.DisplayID = number.Int64, ForgeDisplayID(number.Int64)
	c.Status = ForgeChangeStatus(status)
	unmarshalInto(parentsJSON, &c.ParentIDs)
	if c.ParentIDs == nil {
		c.ParentIDs = []string{}
	}
	unmarshalInto(filesJSON, &c.Files)
	unmarshalInto(deletedFilesJSON, &c.DeletedFiles)
	unmarshalInto(repoOpsJSON, &c.RepoOps)
	if c.Status == ForgeStatusGate {
		c.Gate = unmarshalPtr[ForgeGate](gateJSON)
	}
	return c, nil
}

// UpsertForgeChange inserts or updates a ForgeChange node and emits a forge_updated pulse.
// RetitleForgeChange swaps a change title only while it still equals from. It
// reports whether a row changed. Landed changes keep the title their commit has.
func (s *Store) RetitleForgeChange(ctx context.Context, id, from, to string) (bool, error) {
	to = strings.TrimSpace(to)
	if to == "" || to == from {
		return false, nil
	}
	res, err := s.exec(ctx, `UPDATE forge_changes SET title=?, updated_at=? WHERE id=? AND title=? AND status<>?`,
		to, time.Now().UTC(), id, from, string(ForgeStatusLanded))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) UpsertForgeChange(ctx context.Context, c *ForgeChange) error {
	return s.SaveForgeChange(ctx, c, "")
}

func (s *Store) SaveForgeChange(ctx context.Context, c *ForgeChange, expected ForgeChangeStatus) error {
	now := time.Now().UTC()
	setDefault(&c.ID, NewID())
	setDefault(&c.SpaceID, "global")
	setDefault(&c.ChangeID, strings.ToLower(c.ID[:min(12, len(c.ID))]))
	setDefault(&c.Status, ForgeStatusForging)
	setTerminalStatusMetadata(string(c.Status), "change", &c.StatusReason, &c.StatusActor, &c.StatusChangedAt, now)
	if c.ParentIDs == nil {
		c.ParentIDs = []string{}
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	filesJSON := "{}"
	if len(c.Files) > 0 {
		filesJSON = marshalJSON(c.Files)
	}
	repoOpsJSON := "{}"
	if len(c.RepoOps) > 0 {
		repoOpsJSON = marshalJSON(c.RepoOps)
	}
	const q = `INSERT INTO forge_changes (` + forgeChangeCols + `, file_count) SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
		COALESCE((SELECT number FROM forge_changes WHERE id=?), ?), ?
		WHERE NOT EXISTS (SELECT 1 FROM runs WHERE id = ? AND status IN ('cancelled', 'timed_out'))
		ON CONFLICT(id) DO UPDATE SET
			change_id=excluded.change_id,
			commit_id=excluded.commit_id,
			parent_ids_json=excluded.parent_ids_json,
			run_id=excluded.run_id,
			title=excluded.title,
			summary=excluded.summary,
			status=excluded.status,
			has_conflict=excluded.has_conflict,
			behavior_changed=excluded.behavior_changed,
			diff_ast=excluded.diff_ast,
			diff_text=excluded.diff_text,
			additions=excluded.additions,
			deletions=excluded.deletions,
			preview_url=excluded.preview_url,
			screenshot_artifact_id=excluded.screenshot_artifact_id,
			pre_land_op_id=excluded.pre_land_op_id,
			post_land_op_id=excluded.post_land_op_id,
			files_json=excluded.files_json,
			deleted_files_json=excluded.deleted_files_json,
			repo_ops_json=excluded.repo_ops_json,
			updated_at=excluded.updated_at,
			brief=CASE WHEN excluded.brief <> '' THEN excluded.brief ELSE forge_changes.brief END,
			prev_status=excluded.prev_status, status_reason=excluded.status_reason,
			status_actor=excluded.status_actor, status_changed_at=excluded.status_changed_at,
			gate_json=CASE WHEN excluded.gate_json <> 'null' THEN excluded.gate_json ELSE forge_changes.gate_json END,
			short_id=CASE WHEN forge_changes.short_id = '' THEN excluded.short_id ELSE forge_changes.short_id END,
			number=COALESCE(forge_changes.number, excluded.number),
			file_count=CASE WHEN excluded.file_count > 0 THEN excluded.file_count ELSE forge_changes.file_count END
		WHERE forge_changes.space_id = excluded.space_id
		AND forge_changes.status NOT IN ('abandoned', 'failed', 'declined')
		AND (forge_changes.status <> 'landed' OR ? = 'landed' OR ? = 'landed')
		AND (? = '' OR forge_changes.status = ?)
		RETURNING short_id, number`
	fileCount := len(c.Files) + len(c.DeletedFiles)
	if fileCount == 0 {
		fileCount = forgeFileCount(c.Files, c.DiffText, c.DiffAST)
	}
	var number int64
	var savedShortID string
	err := s.withForgeShortID(ctx, c.ID, func(shortID string) error {
		return s.inTx(ctx, func(tx *sql.Tx) error {
			last, err := s.lockForgeNumber(ctx, tx, c.SpaceID)
			if err != nil {
				return err
			}
			err = tx.QueryRowContext(ctx, s.rebind(q),
				c.ID, c.SpaceID, c.ChangeID, c.CommitID, marshalJSON(c.ParentIDs), c.RunID,
				c.Title, c.Summary, string(c.Status), c.HasConflict, c.BehaviorChanged,
				c.DiffAST, c.DiffText, c.Additions, c.Deletions,
				c.PreviewURL, c.ScreenshotArtifactID, c.PreLandOpID, c.PostLandOpID,
				filesJSON, c.CreatedAt, c.UpdatedAt, shortID, c.Brief, c.RetryOf, c.PrevStatus,
				c.StatusReason, c.StatusActor, c.StatusChangedAt, marshalJSON(c.Gate), marshalJSON(c.DeletedFiles), repoOpsJSON,
				c.ID, last+1, fileCount, c.RunID, c.Status, expected, expected, expected,
			).Scan(&savedShortID, &number)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrStateChanged
			}
			if err == nil && number > last {
				_, err = tx.ExecContext(ctx, s.rebind(`UPDATE forge_change_numbers SET last_number=? WHERE space_id=?`), number, c.SpaceID)
			}
			return err
		})
	})
	if err != nil {
		return err
	}
	c.ShortID, c.Number, c.DisplayID = savedShortID, number, ForgeDisplayID(number)
	s.notify(ctx, PulseForgeUpdated, c.SpaceID, c.ID)
	return nil
}

func (s *Store) GetForgeChange(ctx context.Context, id string) (*ForgeChange, error) {
	if space, number, ok := ParseForgeNumber(id, ""); ok && space != "" {
		return scanOne(s.queryRow(ctx, `SELECT `+forgeChangeCols+` FROM forge_changes WHERE space_id=? AND number=?`, space, number), scanForgeChange)
	}
	if space, shortID, ok := strings.Cut(id, ":"); ok {
		return scanOne(s.queryRow(ctx, `SELECT `+forgeChangeCols+` FROM forge_changes WHERE space_id=? AND short_id=? AND short_id<>''`, space, shortID), scanForgeChange)
	}
	return scanOne(s.queryRow(ctx, `SELECT `+forgeChangeCols+` FROM forge_changes WHERE id=? OR change_id=? OR (short_id=? AND short_id<>'') ORDER BY CASE WHEN id=? THEN 0 WHEN short_id=? THEN 1 ELSE 2 END LIMIT 1`, id, id, id, id, id), scanForgeChange)
}

func (s *Store) GetForgeChangeByRun(ctx context.Context, runID string) (*ForgeChange, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+forgeChangeCols+` FROM forge_changes WHERE run_id = ? ORDER BY updated_at DESC LIMIT 1`, runID), scanForgeChange)
}

func (s *Store) ListForgeChanges(ctx context.Context, spaceID string, status ForgeChangeStatus, limit int) ([]ForgeChange, error) {
	if limit <= 0 {
		limit = 80
	}
	return queryFiltered(ctx, s, `SELECT `+forgeChangeCols+` FROM forge_changes`, `ORDER BY updated_at DESC`, limit, scanForgeChange,
		filterCond{"space_id = ?", strings.TrimSpace(spaceID), strings.TrimSpace(spaceID) != ""},
		filterCond{"status = ?", string(status), strings.TrimSpace(string(status)) != ""})
}

func (s *Store) DeleteForgeChange(ctx context.Context, id string) error {
	ch, _ := s.GetForgeChange(ctx, id)
	if ch != nil {
		id = ch.ID
	}
	res, err := s.exec(ctx, `DELETE FROM forge_changes WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	spaceID := ""
	if ch != nil {
		spaceID = ch.SpaceID
	}
	s.notify(ctx, PulseForgeUpdated, spaceID, id)
	return nil
}

const spaceSymbolCols = `id, space_id, file_path, symbol_name, kind, signature, line, callers_json, updated_at`

func scanSpaceSymbol(r rowScanner) (SpaceSymbol, error) {
	var sym SpaceSymbol
	var callersJSON string
	if err := r.Scan(&sym.ID, &sym.SpaceID, &sym.FilePath, &sym.SymbolName, &sym.Kind, &sym.Signature, &sym.Line, &callersJSON, &sym.UpdatedAt); err != nil {
		return sym, err
	}
	unmarshalInto(callersJSON, &sym.Callers)
	if sym.Callers == nil {
		sym.Callers = []string{}
	}
	return sym, nil
}

// ReplaceSpaceSymbols atomically refreshes the indexed SCIP/AST symbols for a Space.
func (s *Store) ReplaceSpaceSymbols(ctx context.Context, spaceID string, symbols []SpaceSymbol) error {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return fmt.Errorf("space_id is required")
	}
	now := time.Now().UTC()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM space_symbols WHERE space_id = ?`), spaceID); err != nil {
			return err
		}
		stmt := s.rebind(`INSERT INTO space_symbols (` + spaceSymbolCols + `) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		for _, sym := range symbols {
			setDefault(&sym.ID, NewID())
			sym.SpaceID = spaceID
			setDefault(&sym.Kind, "symbol")
			if sym.Callers == nil {
				sym.Callers = []string{}
			}
			sym.UpdatedAt = now
			if _, err := tx.ExecContext(ctx, stmt,
				sym.ID, sym.SpaceID, sym.FilePath, sym.SymbolName, sym.Kind, sym.Signature, sym.Line, marshalJSON(sym.Callers), sym.UpdatedAt,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// SearchSpaceSymbols returns matching indexed symbols for a Space in under 30ms.
func (s *Store) SearchSpaceSymbols(ctx context.Context, spaceID, query string, limit int) ([]SpaceSymbol, error) {
	spaceID = strings.TrimSpace(spaceID)
	query = strings.TrimSpace(query)
	if limit <= 0 {
		limit = 30
	}
	if query == "" {
		return queryFiltered(ctx, s, `SELECT `+spaceSymbolCols+` FROM space_symbols`, `ORDER BY file_path ASC, line ASC`, limit, scanSpaceSymbol,
			filterCond{"space_id = ?", spaceID, spaceID != ""})
	}
	pat := "%" + strings.ToLower(query) + "%"
	return queryAll(ctx, s,
		`SELECT `+spaceSymbolCols+` FROM space_symbols WHERE space_id = ? AND (LOWER(symbol_name) LIKE ? OR LOWER(file_path) LIKE ? OR LOWER(signature) LIKE ?) ORDER BY CASE WHEN LOWER(symbol_name) = ? THEN 0 WHEN LOWER(symbol_name) LIKE ? THEN 1 ELSE 2 END, file_path ASC, line ASC LIMIT ?`,
		scanSpaceSymbol, spaceID, pat, pat, pat, strings.ToLower(query), strings.ToLower(query)+"%", limit)
}

const forgeXRayCols = `id, change_id, run_id, source, kind, bin_name, target, detail, created_at`

func scanForgeXRayEvent(r rowScanner) (ForgeXRayEvent, error) {
	var ev ForgeXRayEvent
	return ev, r.Scan(&ev.ID, &ev.ChangeID, &ev.RunID, &ev.Source, &ev.Kind, &ev.Binary, &ev.Target, &ev.Detail, &ev.CreatedAt)
}

// InsertXRayEvent persists one kernel/worker X-Ray security telemetry event and emits a forge_updated pulse.
func (s *Store) InsertXRayEvent(ctx context.Context, ev *ForgeXRayEvent) error {
	if ev == nil || strings.TrimSpace(ev.ChangeID) == "" {
		return fmt.Errorf("change_id is required")
	}
	setDefault(&ev.ID, NewID())
	setDefault(&ev.Source, "worker")
	setDefault(&ev.Kind, "exec")
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	if err := s.execErr(ctx, `INSERT INTO forge_xray_events (`+forgeXRayCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, ev.ChangeID, ev.RunID, ev.Source, ev.Kind, ev.Binary, ev.Target, ev.Detail, ev.CreatedAt); err != nil {
		return err
	}
	spaceID := ""
	if ch, err := s.GetForgeChange(ctx, ev.ChangeID); err == nil && ch != nil {
		spaceID = ch.SpaceID
	}
	s.notify(ctx, PulseForgeUpdated, spaceID, ev.ChangeID)
	return nil
}

// ListXRayEvents returns ordered X-Ray telemetry events for a Forge Change (by change_id or linked run_id).
func (s *Store) ListXRayEvents(ctx context.Context, changeID, runID string, limit int) ([]ForgeXRayEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	changeID, runID = strings.TrimSpace(changeID), strings.TrimSpace(runID)
	if changeID != "" && runID != "" {
		return queryAll(ctx, s, `SELECT `+forgeXRayCols+xrayObservedEvents+` WHERE change_id = ? OR run_id = ? ORDER BY created_at ASC, id LIMIT ?`, scanForgeXRayEvent, changeID, runID, limit)
	}
	return queryFiltered(ctx, s, `SELECT `+forgeXRayCols+xrayObservedEvents, `ORDER BY created_at ASC, id`, limit, scanForgeXRayEvent,
		filterCond{"change_id = ?", changeID, changeID != ""},
		filterCond{"run_id = ?", runID, runID != ""})
}

// --- Forge Checkpoints ---

const forgeCheckpointCols = `id, change_id, run_id, step_num, kind, blake3_hash, commit_id, state_json, size_bytes, created_at`

func scanForgeCheckpoint(r rowScanner) (ForgeCheckpoint, error) {
	var cp ForgeCheckpoint
	return cp, r.Scan(&cp.ID, &cp.ChangeID, &cp.RunID, &cp.StepNum, &cp.Kind, &cp.Blake3Hash, &cp.CommitID, &cp.StateJSON, &cp.SizeBytes, &cp.CreatedAt)
}

func (s *Store) CreateForgeCheckpoint(ctx context.Context, cp *ForgeCheckpoint) error {
	if cp == nil || strings.TrimSpace(cp.ChangeID) == "" {
		return fmt.Errorf("change_id is required")
	}
	setDefault(&cp.ID, NewID())
	setDefault(&cp.Kind, "workspace")
	setDefault(&cp.StateJSON, "{}")
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	if err := s.execErr(ctx, `INSERT INTO forge_checkpoints (`+forgeCheckpointCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cp.ID, cp.ChangeID, cp.RunID, cp.StepNum, cp.Kind, cp.Blake3Hash, cp.CommitID, cp.StateJSON, cp.SizeBytes, cp.CreatedAt); err != nil {
		return err
	}
	spaceID := ""
	if ch, err := s.GetForgeChange(ctx, cp.ChangeID); err == nil && ch != nil {
		spaceID = ch.SpaceID
	}
	s.notify(ctx, PulseForgeUpdated, spaceID, cp.ChangeID)
	return nil
}

func (s *Store) ListForgeCheckpoints(ctx context.Context, changeID string, limit int) ([]ForgeCheckpoint, error) {
	if limit <= 0 {
		limit = 50
	}
	return queryFiltered(ctx, s, `SELECT `+forgeCheckpointCols+` FROM forge_checkpoints`, `ORDER BY created_at DESC`, limit, scanForgeCheckpoint,
		filterCond{"change_id = ?", strings.TrimSpace(changeID), strings.TrimSpace(changeID) != ""})
}

func (s *Store) GetLatestForgeCheckpoint(ctx context.Context, changeID string) (*ForgeCheckpoint, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+forgeCheckpointCols+` FROM forge_checkpoints WHERE change_id = ? ORDER BY created_at DESC LIMIT 1`, strings.TrimSpace(changeID)), scanForgeCheckpoint)
}
