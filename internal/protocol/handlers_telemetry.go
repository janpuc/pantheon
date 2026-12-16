package protocol

import (
	"context"
	"net/http"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/telemetry"
)

// StoreSpanSink persists telemetry spans into brain.Store without creating an import cycle.
type StoreSpanSink struct {
	Store *brain.Store
}

func (s StoreSpanSink) RecordSpan(ctx context.Context, sp telemetry.SpanRecord) error {
	if s.Store == nil {
		return nil
	}
	return s.Store.InsertTraceSpan(ctx, &brain.TraceSpan{
		TraceID:      sp.TraceID,
		SpanID:       sp.SpanID,
		ParentSpanID: sp.ParentSpanID,
		RunID:        sp.RunID,
		SpaceID:      sp.SpaceID,
		Op:           sp.Op,
		Service:      sp.Service,
		Status:       sp.Status,
		StartedAt:    sp.StartedAt,
		DurationMs:   sp.DurationMs,
		Attrs:        sp.Attrs,
	})
}

func (s *Server) handleGetTrace() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		traceID := strings.TrimSpace(r.PathValue("trace_id"))
		if traceID == "" {
			return nil, errStatus(http.StatusBadRequest, "trace_id is required")
		}
		spans, err := s.Brain.Store.ListTraceSpansByTraceID(r.Context(), traceID, parseLimitQuery(r, 200))
		if err != nil {
			return nil, err
		}
		spans = nonNil(spans)
		return map[string]any{
			"trace_id": traceID,
			"spans":    spans,
			"count":    len(spans),
		}, nil
	})
}

func (s *Server) handleGetRunTrace() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		runID := strings.TrimSpace(r.PathValue("id"))
		if runID == "" {
			return nil, errStatus(http.StatusBadRequest, "run id is required")
		}
		spans, err := s.Brain.Store.ListTraceSpansByRunID(r.Context(), runID, parseLimitQuery(r, 200))
		if err != nil {
			return nil, err
		}
		spans = nonNil(spans)
		traceID := ""
		if len(spans) > 0 {
			traceID = spans[0].TraceID
		}
		return map[string]any{
			"run_id":   runID,
			"trace_id": traceID,
			"spans":    spans,
			"count":    len(spans),
		}, nil
	})
}

func (s *Server) refreshForgeMetrics(ctx context.Context) {
	if s.Metrics == nil || s.Metrics.Telemetry == nil || s.Brain == nil || s.Brain.Store == nil {
		return
	}
	changes, err := s.Brain.Store.ListForgeChanges(ctx, "", "", 500)
	if err != nil {
		return
	}
	counts := map[brain.ForgeChangeStatus]int{
		brain.ForgeStatusForging:   0,
		brain.ForgeStatusFrozen:    0,
		brain.ForgeStatusGate:      0,
		brain.ForgeStatusReady:     0,
		brain.ForgeStatusLanded:    0,
		brain.ForgeStatusAbandoned: 0,
		brain.ForgeStatusConflict:  0,
	}
	for _, ch := range changes {
		counts[ch.Status]++
	}
	for st, n := range counts {
		s.Metrics.Telemetry.ForgeChangesTotal.WithLabelValues(string(st)).Set(float64(n))
	}
	openHuman := counts[brain.ForgeStatusGate] + counts[brain.ForgeStatusReady]
	s.Metrics.InboxOpen.Set(float64(openHuman))
}
