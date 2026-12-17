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

// AppendRunCard writes one conversation item per milestone, including on workflow replay.
func (s *Store) AppendRunCard(ctx context.Context, origin *RunOrigin, key string, card RunCard) error {
	if origin == nil || origin.SessionID == "" {
		return nil
	}
	id := "run-card-" + card.RunID + "-" + key
	card.TurnID = origin.TurnID
	res, err := s.exec(ctx, `INSERT INTO events (`+eventCols+`) VALUES (?, ?, '', ?, ?, ?, ?, TRUE, ?) ON CONFLICT(id) DO NOTHING`,
		id, origin.SessionID, origin.ProjectID, card.RunID, EventRunCard, marshalJSON(card), time.Now().UTC())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		s.notify(ctx, PulseStreamEvent, origin.ProjectID, id)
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
