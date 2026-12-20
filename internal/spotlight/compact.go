package spotlight

import (
	"context"
	"slices"
	"strings"
)

// Turn represents one atomic conversation exchange (user + assistant, or a standalone message)
// scored verbatim during Spotlight compaction.
type Turn struct {
	Index   int
	Role    string
	Content string
}

// CompactResult holds the kept turns in chronological order and compaction accounting.
type CompactResult struct {
	Kept        []Turn
	Dropped     int
	SavedTokens int
	Backend     string
}

// CompactTurns scores earlier turns against query (typically the user's new follow-up message
// after an idle gap) and keeps the hottest turns verbatim in chronological order alongside
// the most recent keepRecent turns, staying within targetTokens.
func CompactTurns(ctx context.Context, scorer Scorer, turns []Turn, query string, targetTokens, keepRecent int) CompactResult {
	if len(turns) == 0 {
		return CompactResult{Backend: "empty"}
	}
	if keepRecent < 0 {
		keepRecent = 0
	}
	if keepRecent >= len(turns) {
		return CompactResult{Kept: slices.Clone(turns), Backend: "recent"}
	}
	totalTokens := 0
	for _, t := range turns {
		totalTokens += EstimateTokens(t.Content)
	}
	if targetTokens > 0 && totalTokens <= targetTokens {
		return CompactResult{Kept: slices.Clone(turns), Backend: "under-budget"}
	}

	split := len(turns) - keepRecent
	older := turns[:split]
	recent := turns[split:]

	recentTokens := 0
	for _, t := range recent {
		recentTokens += EstimateTokens(t.Content)
	}
	olderBudget := targetTokens - recentTokens
	if targetTokens <= 0 {
		olderBudget = max(400, totalTokens/2-recentTokens)
	}
	if olderBudget <= 0 {
		return CompactResult{
			Kept:        slices.Clone(recent),
			Dropped:     len(older),
			SavedTokens: totalTokens - recentTokens,
			Backend:     "recent-only",
		}
	}

	items := make([]string, len(older))
	for i, t := range older {
		items[i] = t.Role + ": " + clipChars(strings.TrimSpace(t.Content), 1200)
	}
	if scorer == nil {
		scorer = LexicalScorer{}
	}
	res, err := scorer.Score(ctx, ScoreRequest{
		Query:  query,
		Source: "compact",
		Items:  items,
		State:  State{Task: query, Intent: query},
	})
	if err != nil || res == nil || len(res.Scores) != len(older) {
		res, _ = LexicalScorer{}.Score(ctx, ScoreRequest{Query: query, Source: "compact", Items: items})
	}

	order := make([]int, len(older))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		switch {
		case res.Scores[a] > res.Scores[b]:
			return -1
		case res.Scores[a] < res.Scores[b]:
			return 1
		default:
			return b - a // prefer newer turn on tie
		}
	})

	selected := make([]bool, len(older))
	used := 0
	for _, idx := range order {
		toks := EstimateTokens(older[idx].Content)
		// An older turn that does not fit the remaining budget is skipped, never forced in,
		// so smaller lower ranked turns can still use the space that is left.
		if used+toks > olderBudget {
			continue
		}
		selected[idx] = true
		used += toks
	}

	kept := make([]Turn, 0, len(recent)+len(older))
	keptTokens := recentTokens
	dropped := 0
	for i, t := range older {
		if selected[i] {
			kept = append(kept, t)
			keptTokens += EstimateTokens(t.Content)
		} else {
			dropped++
		}
	}
	kept = append(kept, recent...)
	return CompactResult{
		Kept:        kept,
		Dropped:     dropped,
		SavedTokens: max(0, totalTokens-keptTokens),
		Backend:     res.Backend,
	}
}
