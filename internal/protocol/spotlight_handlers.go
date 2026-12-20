package protocol

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/spotlight"
)

const (
	spotlightColdIdleGap    = 5 * time.Minute
	spotlightColdMinHistory = 12
	spotlightColdKeepRecent = 4
	spotlightColdTargetToks = 4000
)

type spotlightScoreRequest struct {
	Query    string          `json:"query"`
	Items    []string        `json:"items"`
	Source   string          `json:"source,omitempty"`
	State    spotlight.State `json:"state,omitempty"`
	Thinking string          `json:"thinking,omitempty"`
}

func (s *Server) activeSpotlight() spotlight.Scorer {
	if s != nil && s.Spotlight != nil {
		return s.Spotlight
	}
	return spotlight.LexicalScorer{}
}

// spotlightGuard reports the error returned when Spotlight is disabled. Explicit Spotlight
// endpoints and cold resume compaction must say so instead of quietly scoring lexically, so a
// caller can tell a real backend from a fallback.
func (s *Server) spotlightGuard() error {
	if s == nil || s.Spotlight == nil {
		return errStatus(http.StatusServiceUnavailable, "spotlight is disabled (set spotlight.enabled=true)")
	}
	return nil
}

func (s *Server) handleSpotlightScore() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req spotlightScoreRequest) (any, error) {
		if err := s.spotlightGuard(); err != nil {
			return nil, err
		}
		if len(req.Items) == 0 {
			return nil, errStatus(http.StatusBadRequest, "items are required")
		}
		if len(req.Items) > 20000 {
			return nil, errStatus(http.StatusBadRequest, "too many items (max 20000)")
		}
		res, err := s.activeSpotlight().Score(r.Context(), spotlight.ScoreRequest{
			State:    req.State,
			Source:   strings.TrimSpace(req.Source),
			Query:    strings.TrimSpace(req.Query),
			Items:    req.Items,
			Thinking: strings.TrimSpace(req.Thinking),
		})
		if err != nil {
			return nil, errStatus(http.StatusBadGateway, "%s", err.Error())
		}
		return res, nil
	})
}

type spotlightCompactRequest struct {
	ProjectID    string `json:"project_id"`
	Query        string `json:"query"`
	TargetTokens int    `json:"target_tokens"`
}

func (s *Server) handleSpotlightCompact() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req spotlightCompactRequest) (any, error) {
		if err := s.spotlightGuard(); err != nil {
			return nil, err
		}
		query := strings.TrimSpace(req.Query)
		if query == "" {
			return nil, errStatus(http.StatusBadRequest, "query is required")
		}
		if s.Brain == nil || s.Brain.Store == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "brain store unavailable")
		}
		past, err := s.Brain.Store.ListEvents(r.Context(), strings.TrimSpace(req.ProjectID), chatHistoryEvents)
		if err != nil {
			return nil, err
		}
		history := buildMouthHistory(past)
		target := req.TargetTokens
		if target <= 0 {
			target = spotlightColdTargetToks
		}
		res := compactHistoryTurns(r.Context(), s.activeSpotlight(), history, query, target, spotlightColdKeepRecent)
		kept := make([]map[string]any, 0, len(res.Kept))
		for _, t := range res.Kept {
			kept = append(kept, map[string]any{"index": t.Index, "role": t.Role, "content": t.Content})
		}
		return map[string]any{
			"kept":         kept,
			"dropped":      res.Dropped,
			"saved_tokens": res.SavedTokens,
			"backend":      res.Backend,
		}, nil
	})
}

// compactColdResumeHistory applies verbatim Spotlight turn selection only when the session
// has gone cold (past the provider prompt cache TTL) and history is long. Active warm
// conversations keep their exact history untouched so prefix caching always hits.
func (s *Server) compactColdResumeHistory(ctx context.Context, past []brain.Event, history []engine.Message, query string, now time.Time) []engine.Message {
	if s.Spotlight == nil || len(history) <= spotlightColdMinHistory || strings.TrimSpace(query) == "" {
		return history
	}
	var newest time.Time
	for _, ev := range past {
		if ev.CreatedAt.After(newest) {
			newest = ev.CreatedAt
		}
	}
	if newest.IsZero() || now.Sub(newest) < spotlightColdIdleGap {
		return history
	}
	res := compactHistoryTurns(ctx, s.Spotlight, history, query, spotlightColdTargetToks, spotlightColdKeepRecent)
	if res.Dropped == 0 {
		return history
	}
	out := make([]engine.Message, 0, len(res.Kept))
	for _, t := range res.Kept {
		out = append(out, engine.Message{Role: t.Role, Content: t.Content})
	}
	return out
}

func compactHistoryTurns(ctx context.Context, scorer spotlight.Scorer, history []engine.Message, query string, targetTokens, keepRecent int) spotlight.CompactResult {
	turns := make([]spotlight.Turn, len(history))
	for i, m := range history {
		turns[i] = spotlight.Turn{Index: i, Role: m.Role, Content: m.Content}
	}
	return spotlight.CompactTurns(ctx, scorer, turns, query, targetTokens, keepRecent)
}
