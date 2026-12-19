package brain

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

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
