package brain

import (
	"context"
	"fmt"
	"time"
)

const EventRunCard EventKind = "run_card"

type RunCard struct {
	RunID        string `json:"run_id"`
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
	type place struct{ project, turn, suffix string }
	var places []place
	if origin != nil {
		places = append(places, place{origin.ProjectID, origin.TurnID, ""})
	}
	if card.SpaceID != "" && (origin == nil || origin.ProjectID != card.SpaceID) {
		places = append(places, place{card.SpaceID, "", "-space"})
	}
	for _, p := range places {
		id := "run-card-" + card.RunID + "-" + key + p.suffix
		c := card
		c.TurnID = p.turn
		res, err := s.exec(ctx, `INSERT INTO events (`+eventCols+`) VALUES (?, 'default', '', ?, ?, ?, ?, TRUE, ?) ON CONFLICT(id) DO NOTHING`,
			id, p.project, card.RunID, EventRunCard, marshalJSON(c), time.Now().UTC())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err == nil && n > 0 {
			s.notify(ctx, PulseStreamEvent, p.project, id)
		}
	}
	return nil
}

func (ch *ForgeChange) DiffStat() string {
	return fmt.Sprintf("%d files changed, +%d/-%d", len(ch.Files)+len(ch.DeletedFiles), ch.Additions, ch.Deletions)
}

func (c *RunCard) SetChange(change *ForgeChange) {
	if change != nil {
		c.ChangeID, c.ChangeNumber, c.DisplayID = change.ID, change.Number, change.DisplayID
	}
}
