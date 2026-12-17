package brain

import (
	"context"
	"time"
)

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
