package brain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Claims use project:<Space ID> for a Space and global for shared memory.
func canonicalClaimScope(scope string) string {
	scope = strings.TrimSpace(scope)
	if scope == "" || scope == "global" || strings.ContainsRune(scope, ':') {
		return scope
	}
	return scopeForProject(scope)
}

// claimScopePair returns the canonical claim scope and its bare Space alias.
// Only a bare Space id and "project:<id>" are aliases. A custom scope that already
// carries a colon such as "team:ops" is never rewritten and never aliased.
func claimScopePair(scope string) (canonical, legacy string) {
	canonical = canonicalClaimScope(scope)
	legacy = canonical
	if id, ok := strings.CutPrefix(canonical, "project:"); ok && id != "" && id != "global" && !strings.ContainsRune(id, ':') {
		legacy = id
	}
	return
}

// NextActionForSpace describes what the Space's Forge changes actually need now.
func (s *Store) NextActionForSpace(ctx context.Context, spaceID string) (string, error) {
	var status ForgeChangeStatus
	var updated time.Time
	err := s.queryRow(ctx, `SELECT status, updated_at FROM forge_changes
		WHERE space_id = ? AND status IN ('gate', 'conflict', 'ready', 'forging', 'frozen', 'landed')
		ORDER BY CASE status WHEN 'conflict' THEN 0 WHEN 'gate' THEN 1 WHEN 'ready' THEN 2
			WHEN 'forging' THEN 3 WHEN 'frozen' THEN 4 ELSE 5 END, updated_at DESC, id LIMIT 1`, spaceID).Scan(&status, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return "Nothing is waiting in Forge.", nil
	}
	if err != nil {
		return "", err
	}
	switch status {
	case ForgeStatusConflict:
		return "Resolve the conflicting change in Forge.", nil
	case ForgeStatusGate:
		return "Decide the change waiting for your input in Forge.", nil
	case ForgeStatusReady:
		return "Review the change that is ready to land in Forge.", nil
	case ForgeStatusForging:
		return "A change is building in Forge.", nil
	case ForgeStatusFrozen:
		return "A change is paused and can be resumed in Forge.", nil
	default:
		age := time.Since(updated)
		var elapsed string
		switch {
		case age < time.Minute:
			return "Nothing is waiting. The last change just landed.", nil
		case age < time.Hour:
			elapsed = fmt.Sprintf("%d min", int(age/time.Minute))
		case age < 24*time.Hour:
			elapsed = fmt.Sprintf("%d h", int(age/time.Hour))
		default:
			elapsed = fmt.Sprintf("%d d", int(age/(24*time.Hour)))
		}
		return "Nothing is waiting. The last change landed " + elapsed + " ago.", nil
	}
}
