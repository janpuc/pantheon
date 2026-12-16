package brain

import (
	"context"
	"encoding/json"
)

// ChangeCounter counts Forge changes and identifies the oldest one in that state.
type ChangeCounter struct {
	Count   int    `json:"count"`
	ID      string `json:"id,omitempty"`
	SpaceID string `json:"space_id,omitempty"`
}

type AttentionCounters struct {
	Running  ChangeCounter `json:"running"`
	NeedsYou ChangeCounter `json:"needs_you"`
	Ready    ChangeCounter `json:"ready"`
}

// SpaceCounts returns the number of Spaces and the number of active runs.
func (s *Store) SpaceCounts(ctx context.Context) (projects, activeRuns int, err error) {
	err = s.queryRow(ctx, `SELECT (SELECT COUNT(*) FROM projects), (SELECT COUNT(*) FROM runs WHERE finished_at IS NULL AND status IN ('queued', 'running'))`).Scan(&projects, &activeRuns)
	return
}

// AttentionCounters counts the Forge changes that need attention and identifies the oldest one in each state.
func (s *Store) AttentionCounters(ctx context.Context) (c AttentionCounters, err error) {
	const states = `SELECT CASE WHEN status IN ('gate', 'conflict') THEN 'needs_you' ELSE status END AS kind,
		id, space_id, created_at FROM forge_changes WHERE status IN ('forging', 'gate', 'conflict', 'ready')`
	rows, queryErr := queryAll(ctx, s, `SELECT kind, n, id, space_id FROM (
		SELECT kind, COUNT(*) OVER (PARTITION BY kind) AS n, id, space_id,
		ROW_NUMBER() OVER (PARTITION BY kind ORDER BY created_at, id) AS pos FROM (`+states+`) AS relevant
	) AS ranked WHERE pos = 1`, func(r rowScanner) (struct {
		kind string
		ChangeCounter
	}, error) {
		var row struct {
			kind string
			ChangeCounter
		}
		return row, r.Scan(&row.kind, &row.Count, &row.ID, &row.SpaceID)
	})
	if queryErr != nil {
		return c, queryErr
	}
	for _, row := range rows {
		switch row.kind {
		case "forging":
			c.Running = row.ChangeCounter
		case "needs_you":
			c.NeedsYou = row.ChangeCounter
		case "ready":
			c.Ready = row.ChangeCounter
		}
	}
	return c, nil
}

// InboxOpenCount counts the open Inbox decision cards that wait for a decision.
func (s *Store) InboxOpenCount(ctx context.Context) (int, error) {
	var count int
	err := s.queryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE card_json <> '' AND status = 'waiting_human'`).Scan(&count)
	return count, err
}

// MouthContextInput identifies the latest recorded Mouth usage in one session and Space.
type MouthContextInput struct {
	SessionID     string
	SpaceID       string
	Model         string `json:"model"`
	InputTokens   int    `json:"input_tokens"`
	ContextTokens int    `json:"context_tokens"`
}

// MouthContextInputs excludes side peeks and promoted messages that carry no usage.
func (s *Store) MouthContextInputs(ctx context.Context) ([]MouthContextInput, error) {
	return queryAll(ctx, s, `SELECT session_id, project_id, payload_json FROM (
		SELECT session_id, project_id, payload_json, ROW_NUMBER() OVER (
			PARTITION BY session_id, project_id ORDER BY created_at DESC, id DESC
		) AS pos FROM events WHERE kind = 'assistant_msg' AND payload_json LIKE '%"input_tokens":%'
	) AS ranked WHERE pos = 1`, func(r rowScanner) (MouthContextInput, error) {
		var input MouthContextInput
		var payload string
		if err := r.Scan(&input.SessionID, &input.SpaceID, &payload); err != nil {
			return input, err
		}
		err := json.Unmarshal([]byte(payload), &input)
		return input, err
	})
}

// ForgeStatusCounts counts every change without loading its diff or files.
func (s *Store) ForgeStatusCounts(ctx context.Context) (map[ForgeChangeStatus]int, error) {
	counts := make(map[ForgeChangeStatus]int)
	rows, err := s.query(ctx, `SELECT status, COUNT(*) FROM forge_changes GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var status ForgeChangeStatus
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, err
		}
		counts[status] = count
	}
	return counts, rows.Err()
}
