package spotlight

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
)

// ScoredItem pairs a ranked path or item with its normalized score in [0, 1].
type ScoredItem struct {
	Text  string  `json:"text"`
	Score float64 `json:"score"`
}

// ScoredLine pairs a 1-based line number and text with its normalized heat score in [0, 1].
type ScoredLine struct {
	Line  int     `json:"line"`
	Text  string  `json:"text"`
	Score float64 `json:"score"`
}

// RankPaths scores every candidate path in a single pass against a natural-language query.
// When a repository has many files, fast lexical path scoring selects the top 200 candidates
// before handing them to the active Scorer so ranking stays sub-second with zero index.
func RankPaths(ctx context.Context, scorer Scorer, query string, paths []string, limit int) ([]ScoredItem, string, error) {
	if len(paths) == 0 || strings.TrimSpace(query) == "" {
		return nil, "empty", nil
	}
	if limit <= 0 {
		limit = 20
	}
	if scorer == nil {
		scorer = LexicalScorer{}
	}

	candidates := paths
	if len(candidates) > 200 {
		lex, _ := LexicalScorer{}.Score(ctx, ScoreRequest{Query: query, Source: "find", Items: candidates})
		order := make([]int, len(candidates))
		for i := range order {
			order[i] = i
		}
		slices.SortFunc(order, func(a, b int) int {
			switch {
			case lex.Scores[a] > lex.Scores[b]:
				return -1
			case lex.Scores[a] < lex.Scores[b]:
				return 1
			default:
				return a - b
			}
		})
		trimmed := make([]string, 200)
		for i := range trimmed {
			trimmed[i] = candidates[order[i]]
		}
		candidates = trimmed
	}

	res, err := scorer.Score(ctx, ScoreRequest{
		Query:  query,
		Source: "find",
		Items:  candidates,
		State:  State{Intent: query},
	})
	if err != nil || res == nil || len(res.Scores) != len(candidates) {
		res, err = LexicalScorer{}.Score(ctx, ScoreRequest{Query: query, Source: "find", Items: candidates})
		if err != nil {
			return nil, "", err
		}
	}

	qLower := strings.ToLower(query)
	qTerms := tokenizeCode(qLower)
	items := make([]ScoredItem, 0, len(candidates))
	for i, p := range candidates {
		sc := res.Scores[i]
		// Slight basename boost when the query directly names the filename stem.
		base := strings.ToLower(strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)))
		for _, qt := range qTerms {
			if len(qt) >= 3 && base == qt {
				sc = min(1.0, sc+0.15)
				break
			}
		}
		items = append(items, ScoredItem{Text: p, Score: sc})
	}
	slices.SortFunc(items, func(a, b ScoredItem) int {
		switch {
		case a.Score > b.Score:
			return -1
		case a.Score < b.Score:
			return 1
		default:
			return strings.Compare(a.Text, b.Text)
		}
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items, res.Backend, nil
}

// SpotLines scores every non-blank line of text against query and returns either all non-blank
// lines in source order (when limit <= 0) or the top limit lines sorted by score.
func SpotLines(ctx context.Context, scorer Scorer, query, source, text string, limit int) ([]ScoredLine, string, error) {
	if strings.TrimSpace(text) == "" {
		return nil, "empty", nil
	}
	if scorer == nil {
		scorer = LexicalScorer{}
	}
	raw := strings.Split(text, "\n")
	var items []string
	var lineNos []int
	for i, l := range raw {
		if strings.TrimSpace(l) == "" {
			continue
		}
		items = append(items, l)
		lineNos = append(lineNos, i+1)
	}
	if len(items) == 0 {
		return nil, "empty", nil
	}
	res, err := scorer.Score(ctx, ScoreRequest{
		Query:  query,
		Source: source,
		Items:  items,
		State:  State{Intent: query},
	})
	if err != nil || res == nil || len(res.Scores) != len(items) {
		res, err = LexicalScorer{}.Score(ctx, ScoreRequest{Query: query, Source: source, Items: items})
		if err != nil {
			return nil, "", err
		}
	}
	out := make([]ScoredLine, len(items))
	for i := range items {
		out[i] = ScoredLine{Line: lineNos[i], Text: items[i], Score: res.Scores[i]}
	}
	if limit > 0 && len(out) > limit {
		slices.SortFunc(out, func(a, b ScoredLine) int {
			switch {
			case a.Score > b.Score:
				return -1
			case a.Score < b.Score:
				return 1
			default:
				return a.Line - b.Line
			}
		})
		out = out[:limit]
	}
	return out, res.Backend, nil
}
