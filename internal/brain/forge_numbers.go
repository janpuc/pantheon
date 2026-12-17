package brain

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
)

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
