package brain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// DefaultAutoCompactThreshold is the uncompiled WAL event count per scope that triggers invisible background auto-compaction.
const DefaultAutoCompactThreshold = 24

// AutoCompactResult summarizes one background compaction pass.
type AutoCompactResult struct {
	ScopesCompacted []string `json:"scopes_compacted"`
	EventsCompiled  int      `json:"events_compiled"`
}

// AutoCompact inspects all scopes whose uncompiled WAL event count reaches threshold,
// distills a compact summary claim from recent decisions/messages, marks the events compiled,
// and refreshes the cache-stable CompiledContext packet cleanly.
func (e *Engine) AutoCompact(ctx context.Context, threshold int) (*AutoCompactResult, error) {
	if threshold <= 0 {
		threshold = DefaultAutoCompactThreshold
	}
	projectIDs, err := e.Store.ListScopesWithUncompiledEvents(ctx, threshold)
	if err != nil {
		return nil, err
	}
	res := &AutoCompactResult{}
	for _, pid := range projectIDs {
		events, err := e.Store.ListUncompiledEvents(ctx, pid, 200)
		if err != nil || len(events) < threshold {
			continue
		}
		scope := "global"
		if pid != "" {
			scope = "project:" + pid
		}

		// Extract a concise deterministic summary of user/decision activity from the batch.
		var highlights []string
		for _, ev := range events {
			if ev.Kind != EventUserMsg && ev.Kind != EventCardDecision {
				continue
			}
			var payload map[string]any
			if json.Unmarshal(ev.Payload, &payload) == nil {
				if text, ok := payload["text"].(string); ok && strings.TrimSpace(text) != "" {
					t := strings.TrimSpace(text)
					if len(t) > 90 {
						t = t[:90]
					}
					highlights = append(highlights, t)
				} else if choice, ok := payload["choice"].(string); ok && choice != "" {
					highlights = append(highlights, "decision:"+choice)
				}
			}
			if len(highlights) >= 4 {
				break
			}
		}
		if len(highlights) > 0 {
			stmt := fmt.Sprintf("Auto-compacted %d WAL events (%s).", len(events), strings.Join(highlights, " / "))
			_ = e.Retain(ctx, &Claim{
				Scope:      scope,
				Layer:      LayerExperience,
				Statement:  stmt,
				Confidence: 0.75,
				Provenance: ClaimProvenance{EventID: events[len(events)-1].ID},
			})
		}

		if _, err := e.Reflect(ctx, pid); err == nil {
			res.ScopesCompacted = append(res.ScopesCompacted, scope)
			res.EventsCompiled += len(events)
		}
	}
	return res, nil
}
