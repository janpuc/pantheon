package brain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Watcher is one bounded self-tending check attached to a Space.
type Watcher struct {
	ID          string          `json:"id"`
	SpaceID     string          `json:"space_id"`
	Kind        string          `json:"kind"`
	Config      json.RawMessage `json:"config"`
	EverySec    int             `json:"every_sec"`
	NextAt      *time.Time      `json:"next_at,omitempty"`
	CooldownSec int             `json:"cooldown_sec"`
	MaxAttempts int             `json:"max_attempts"`
	Enabled     bool            `json:"enabled"`
}

// Incident is one coalesced watcher finding with bounded repair attempts.
type Incident struct {
	Fingerprint   string     `json:"fingerprint"`
	SpaceID       string     `json:"space_id"`
	WatcherID     string     `json:"watcher_id"`
	FirstAt       time.Time  `json:"first_at"`
	LastAt        time.Time  `json:"last_at"`
	Attempts      int        `json:"attempts"`
	AgentID       string     `json:"agent_id,omitempty"`
	State         string     `json:"state"`
	Finding       string     `json:"finding,omitempty"`
	Coalesced     int        `json:"coalesced"`
	BlockedID     string     `json:"blocked_id,omitempty"`
	LastAttemptAt *time.Time `json:"last_attempt_at,omitempty"`
}

const watcherCols = `id, space_id, kind, config_json, every_sec, next_at, cooldown_sec, max_attempts, enabled`

func scanWatcher(r rowScanner) (Watcher, error) {
	var w Watcher
	var raw string
	if err := r.Scan(&w.ID, &w.SpaceID, &w.Kind, &raw, &w.EverySec, &w.NextAt, &w.CooldownSec, &w.MaxAttempts, &w.Enabled); err != nil {
		return w, err
	}
	if strings.TrimSpace(raw) == "" {
		raw = "{}"
	}
	w.Config = json.RawMessage(raw)
	return w, nil
}

func normalizeWatcher(w *Watcher) {
	w.ID = strings.TrimSpace(w.ID)
	w.SpaceID = strings.TrimSpace(w.SpaceID)
	w.Kind = strings.ToLower(strings.TrimSpace(w.Kind))
	if len(strings.TrimSpace(string(w.Config))) == 0 {
		w.Config = json.RawMessage(`{}`)
	}
	if w.MaxAttempts <= 0 {
		w.MaxAttempts = 2
	}
	if w.CooldownSec < 0 {
		w.CooldownSec = 0
	}
	if w.EverySec < 0 {
		w.EverySec = 0
	}
}

// UpsertWatcher creates or updates one watcher row.
func (s *Store) UpsertWatcher(ctx context.Context, w *Watcher) error {
	if w == nil {
		return fmt.Errorf("watcher is required")
	}
	normalizeWatcher(w)
	if w.Kind == "" {
		return fmt.Errorf("watcher kind is required")
	}
	if w.ID == "" {
		w.ID = NewID()
	}
	return s.execErr(ctx, `INSERT INTO watchers (`+watcherCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET space_id=excluded.space_id, kind=excluded.kind, config_json=excluded.config_json,
		every_sec=excluded.every_sec, next_at=excluded.next_at, cooldown_sec=excluded.cooldown_sec,
		max_attempts=excluded.max_attempts, enabled=excluded.enabled`,
		w.ID, w.SpaceID, w.Kind, jsonText(w.Config, "{}"), w.EverySec, w.NextAt, w.CooldownSec, w.MaxAttempts, w.Enabled)
}

// ListWatchers returns watchers ordered by Space and ID, optionally filtered to one Space.
func (s *Store) ListWatchers(ctx context.Context, spaceID string) ([]Watcher, error) {
	q := `SELECT ` + watcherCols + ` FROM watchers`
	var args []any
	if space := strings.TrimSpace(spaceID); space != "" {
		q += ` WHERE space_id = ?`
		args = append(args, space)
	}
	q += ` ORDER BY space_id ASC, id ASC`
	out, err := queryAll(ctx, s, q, scanWatcher, args...)
	if out == nil {
		out = []Watcher{}
	}
	return out, err
}

// DeleteWatcher removes one watcher row.
func (s *Store) DeleteWatcher(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return sql.ErrNoRows
	}
	return s.execErr(ctx, `DELETE FROM watchers WHERE id = ?`, id)
}

// ListDueWatchers returns enabled watchers whose next_at is due at now.
func (s *Store) ListDueWatchers(ctx context.Context, now time.Time) ([]Watcher, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out, err := queryAll(ctx, s, `SELECT `+watcherCols+` FROM watchers WHERE enabled = TRUE AND (next_at IS NULL OR next_at <= ?) ORDER BY next_at ASC, id ASC`, scanWatcher, now.UTC())
	if out == nil {
		out = []Watcher{}
	}
	return out, err
}

// AdvanceWatcherNextAt moves one watcher's next due time forward.
func (s *Store) AdvanceWatcherNextAt(ctx context.Context, id string, nextAt time.Time) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return sql.ErrNoRows
	}
	var value any
	if !nextAt.IsZero() {
		value = nextAt.UTC()
	}
	return s.execErr(ctx, `UPDATE watchers SET next_at = ? WHERE id = ?`, value, id)
}

const incidentCols = `fingerprint, space_id, watcher_id, first_at, last_at, attempts, agent_id, state, finding, coalesced, blocked_id, last_attempt_at`

func scanIncident(r rowScanner) (Incident, error) {
	var inc Incident
	if err := r.Scan(&inc.Fingerprint, &inc.SpaceID, &inc.WatcherID, &inc.FirstAt, &inc.LastAt, &inc.Attempts, &inc.AgentID, &inc.State,
		&inc.Finding, &inc.Coalesced, &inc.BlockedID, &inc.LastAttemptAt); err != nil {
		return inc, err
	}
	return inc, nil
}

func incidentEventData(action string, inc Incident) (json.RawMessage, error) {
	return json.Marshal(map[string]any{
		"action": action, "incident": inc, "fingerprint": inc.Fingerprint, "space_id": inc.SpaceID,
		"watcher_id": inc.WatcherID, "finding": inc.Finding, "coalesced": inc.Coalesced,
		"attempts": inc.Attempts, "state": inc.State, "agent_id": inc.AgentID, "blocked_id": inc.BlockedID,
	})
}

func watcherLimits(ctx context.Context, s *Store, watcherID string) (int, int) {
	maxAttempts, cooldown := 2, 0
	watcherID = strings.TrimSpace(watcherID)
	if watcherID == "" {
		return maxAttempts, cooldown
	}
	var maxA, cool sql.NullInt64
	if err := s.queryRow(ctx, `SELECT max_attempts, cooldown_sec FROM watchers WHERE id = ?`, watcherID).Scan(&maxA, &cool); err == nil {
		if maxA.Valid && maxA.Int64 > 0 {
			maxAttempts = int(maxA.Int64)
		}
		if cool.Valid && cool.Int64 > 0 {
			cooldown = int(cool.Int64)
		}
	}
	return maxAttempts, cooldown
}

func oneLineIncidentText(text string, limit int) string {
	fields := strings.Fields(text)
	out := strings.Join(fields, " ")
	if limit > 0 && len(out) > limit {
		out = strings.TrimSpace(out[:limit]) + " [truncated]"
	}
	return out
}

// RecordIncidentFinding upserts a coalesced incident keyed by fingerprint, emits watch.fired,
// and opens at most one Blocked item once max_attempts and cooldown are exhausted.
func (s *Store) RecordIncidentFinding(ctx context.Context, spaceID, watcherID, fingerprint, finding string) (*Incident, error) {
	spaceID, watcherID, fingerprint = strings.TrimSpace(spaceID), strings.TrimSpace(watcherID), strings.TrimSpace(fingerprint)
	finding = strings.TrimSpace(finding)
	if fingerprint == "" {
		return nil, fmt.Errorf("incident fingerprint is required")
	}
	now := time.Now().UTC()
	maxAttempts, cooldownSec := watcherLimits(ctx, s, watcherID)
	var out Incident
	var pulses []OrderedEvent
	err := s.writeTx(ctx, func(tx *sql.Tx) error {
		inc, err := scanIncident(tx.QueryRowContext(ctx, s.rebind(`SELECT `+incidentCols+` FROM incidents WHERE fingerprint = ?`), fingerprint))
		exists := err == nil
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if !exists {
			inc = Incident{
				Fingerprint: fingerprint, SpaceID: spaceID, WatcherID: watcherID,
				FirstAt: now, LastAt: now, Attempts: 0, State: "open",
				Finding: finding, Coalesced: 1,
			}
			if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO incidents (`+incidentCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
				inc.Fingerprint, inc.SpaceID, inc.WatcherID, inc.FirstAt, inc.LastAt, inc.Attempts, inc.AgentID, inc.State,
				inc.Finding, inc.Coalesced, inc.BlockedID, inc.LastAttemptAt); err != nil {
				return err
			}
		} else {
			prevLastAt := inc.LastAt
			if inc.SpaceID == "" {
				inc.SpaceID = spaceID
			}
			if inc.WatcherID == "" {
				inc.WatcherID = watcherID
			}
			if inc.State == "resolved" || inc.State == "cooled_down" {
				inc.Attempts, inc.AgentID, inc.BlockedID, inc.State, inc.LastAttemptAt = 0, "", "", "open", nil
			}
			inc.Coalesced++
			inc.LastAt, inc.Finding = now, finding
			if inc.State == "open" && inc.BlockedID == "" && inc.Attempts >= maxAttempts {
				anchor := inc.FirstAt
				if inc.LastAttemptAt != nil {
					anchor = *inc.LastAttemptAt
				} else if !prevLastAt.IsZero() {
					anchor = prevLastAt
				}
				if cooldownSec <= 0 || now.Sub(anchor) >= time.Duration(cooldownSec)*time.Second {
					item := &BlockedItem{
						ID: NewID(), SpaceID: inc.SpaceID, AgentID: inc.AgentID, Kind: "watcher_incident",
						Title: "Watcher needs you: " + oneLineIncidentText(firstNonEmptyText(inc.WatcherID, inc.Fingerprint), 80),
						Body:  finding,
						Resume: "Resume " + firstNonEmptyText(inc.SpaceID, "this Space") + " and retry the tend repair for " +
							oneLineIncidentText(inc.Fingerprint, 120) + ".",
						OpenedAt: now,
					}
					if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO blocked_items (`+blockedCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?)`),
						item.ID, item.SpaceID, item.AgentID, item.Kind, item.Title, item.Body, item.Resume, item.OpenedAt, "", "", ""); err != nil {
						return err
					}
					inc.BlockedID, inc.State = item.ID, "blocked"
					blockedData, err := json.Marshal(item)
					if err != nil {
						return err
					}
					ev, err := s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: item.SpaceID, AgentID: item.AgentID, Kind: EventBlockedOpened, Data: blockedData})
					if err != nil {
						return err
					}
					pulses = append(pulses, ev)
				}
			}
			if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE incidents SET space_id=?, watcher_id=?, last_at=?, attempts=?, agent_id=?, state=?, finding=?, coalesced=?, blocked_id=?, last_attempt_at=? WHERE fingerprint=?`),
				inc.SpaceID, inc.WatcherID, inc.LastAt, inc.Attempts, inc.AgentID, inc.State, inc.Finding, inc.Coalesced, inc.BlockedID, inc.LastAttemptAt, inc.Fingerprint); err != nil {
				return err
			}
		}
		watchData, err := incidentEventData("found", inc)
		if err != nil {
			return err
		}
		ev, err := s.appendOrderedEventTx(ctx, tx, OrderedEventInput{SpaceID: inc.SpaceID, AgentID: inc.AgentID, Kind: EventWatchFired, Data: watchData})
		if err != nil {
			return err
		}
		pulses = append([]OrderedEvent{ev}, pulses...)
		out = inc
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, ev := range pulses {
		s.emitOrderedPulse(ev)
	}
	return &out, nil
}

// ResolveIncident sets an incident to resolved, cooled_down, or blocked.
func (s *Store) ResolveIncident(ctx context.Context, fingerprint, state string) error {
	fingerprint = strings.TrimSpace(fingerprint)
	state = strings.ToLower(strings.TrimSpace(state))
	if fingerprint == "" {
		return fmt.Errorf("incident fingerprint is required")
	}
	switch state {
	case "resolved", "cooled_down", "blocked":
	default:
		return fmt.Errorf("incident state must be resolved, cooled_down, or blocked")
	}
	res, err := s.exec(ctx, `UPDATE incidents SET state = ?, last_at = ? WHERE fingerprint = ?`, state, time.Now().UTC(), fingerprint)
	if err := affectedStatus(res, err); errors.Is(err, ErrStateChanged) {
		return sql.ErrNoRows
	} else {
		return err
	}
}

// ListIncidents returns incidents ordered by most recent finding.
func (s *Store) ListIncidents(ctx context.Context, spaceID string) ([]Incident, error) {
	q := `SELECT ` + incidentCols + ` FROM incidents`
	var args []any
	if space := strings.TrimSpace(spaceID); space != "" {
		q += ` WHERE space_id = ?`
		args = append(args, space)
	}
	q += ` ORDER BY last_at DESC, fingerprint ASC`
	out, err := queryAll(ctx, s, q, scanIncident, args...)
	if out == nil {
		out = []Incident{}
	}
	return out, err
}
