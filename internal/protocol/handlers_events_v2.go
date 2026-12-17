package protocol

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/usage"
)

const v2EventPageSize = 500

// v2Snapshot is the complete state projection clients load before replaying events after watermark_seq.
type v2Snapshot struct {
	WatermarkSeq int64                      `json:"watermark_seq"`
	Spaces       []brain.Project            `json:"spaces"`
	Agents       []brain.Agent              `json:"agents"`
	Blocked      []brain.BlockedItem        `json:"blocked"`
	Previews     []brain.Preview            `json:"previews"`
	Usage        map[string]usage.PlanQuota `json:"usage"`
}

// handleV2Snapshot returns state with a watermark read before the state queries.
// A state write that commits after the watermark is replayed by the event stream, so no event is skipped.
func (s *Server) handleV2Snapshot() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		ctx := r.Context()
		store := s.Brain.Store
		watermark, err := store.CurrentEventWatermark(ctx)
		if err != nil {
			return nil, err
		}
		spaces, err := s.listProjectsWithNextAction(ctx)
		if err != nil {
			return nil, err
		}
		agents, err := store.ListAgents(ctx, "")
		if err != nil {
			return nil, err
		}
		blocked, err := store.ListOpenBlockedItems(ctx, "")
		if err != nil {
			return nil, err
		}
		previews, err := store.ListPreviews(ctx, "")
		if err != nil {
			return nil, err
		}
		quota := s.quotaSnapshot()
		if quota == nil {
			quota = map[string]usage.PlanQuota{}
		}
		return v2Snapshot{
			WatermarkSeq: watermark,
			Spaces:       nonNil(spaces),
			Agents:       nonNil(agents),
			Blocked:      nonNil(blocked),
			Previews:     nonNil(previews),
			Usage:        quota,
		}, nil
	})
}

// handleEventsV2 replays persisted ordered events after the requested cursor and then streams live wakeups.
func (s *Server) handleEventsV2() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		afterSeq, err := resolveEventsAfterCursor(r)
		if err != nil {
			writeDomainError(w, http.StatusBadRequest, err)
			return
		}
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		agentID := strings.TrimSpace(r.URL.Query().Get("agent_id"))

		// Subscribe before the first read so any event committed during replay produces a wakeup.
		hub := s.Realtime()
		ch := hub.Subscribe()
		defer hub.Unsubscribe(ch)

		_, sendRaw, ok := startSSE(w)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		if s.Metrics != nil && s.Metrics.Telemetry != nil {
			s.Metrics.Telemetry.RealtimeSubscribers.Inc()
			defer s.Metrics.Telemetry.RealtimeSubscribers.Dec()
		}
		sendRaw(": connected\n\n")

		lastSent := afterSeq
		drain := func() error {
			for {
				events, err := s.Brain.Store.ListEventsAfterSeq(r.Context(), lastSent, spaceID, agentID, v2EventPageSize)
				if err != nil {
					return err
				}
				for _, ev := range events {
					if ev.Seq <= lastSent {
						continue
					}
					data := ev.Data
					if len(data) == 0 {
						data = []byte("{}")
					}
					sendRaw(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Kind, data))
					lastSent = ev.Seq
				}
				if len(events) < v2EventPageSize {
					return nil
				}
			}
		}
		if err := drain(); err != nil {
			return
		}

		keepalive := time.NewTicker(25 * time.Second)
		defer keepalive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-keepalive.C:
				if err := drain(); err != nil {
					return
				}
				sendRaw(": keepalive\n\n")
			case _, ok := <-ch:
				if !ok {
					return
				}
				if err := drain(); err != nil {
					return
				}
			}
		}
	}
}

func resolveEventsAfterCursor(r *http.Request) (int64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("after"))
	if raw == "" {
		raw = strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	}
	if raw == "" {
		return 0, nil
	}
	seq, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seq < 0 {
		return 0, fmt.Errorf("after must be a non-negative event seq")
	}
	return seq, nil
}
