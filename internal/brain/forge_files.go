package brain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// The file count of a change is stored instead of computed by the database. Postgres
// rejects a file body that holds a NUL character when it converts the stored JSON to
// jsonb, so the bodies are never parsed by a query. The count is computed in Go on write
// and filled for the older rows by a backfill.

// forgeFileCount counts the files of a change. A change without files falls back to the
// file headers of its diff.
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
