package brain

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	rrfK   = 60.0
	bm25K1 = 1.2
	bm25B  = 0.75
)

// DetectSearchCapabilities inspects available database search extensions once at startup,
// enables pg_trgm/vector when permitted, creates GIN trigram/tsvector/HNSW/DiskANN indexes,
// and caches the active engine list for /api/v1/status and pantheon doctor.
func (s *Store) DetectSearchCapabilities(ctx context.Context) SearchCapabilities {
	caps := SearchCapabilities{Driver: s.driver}
	if s.driver != DriverPostgres || s.db == nil {
		caps.Engines = []string{"sqlite-trigram", "bm25-rrf"}
		s.searchCaps = caps
		return caps
	}

	// Best-effort enable extensions (ignore permission errors on managed Postgres).
	_, _ = s.db.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector`)
	_, _ = s.db.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS pg_trgm`)

	installed := map[string]bool{}
	if rows, err := s.db.QueryContext(ctx, `SELECT extname FROM pg_extension WHERE extname IN ('vector', 'vectorscale', 'pg_trgm', 'pg_search')`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var name string
			if rows.Scan(&name) == nil {
				installed[strings.ToLower(strings.TrimSpace(name))] = true
			}
		}
	}
	caps.PgVector = installed["vector"] || s.hasPgVector
	caps.VectorScale = installed["vectorscale"]
	caps.PgTrgm = installed["pg_trgm"]
	caps.PgSearch = installed["pg_search"]
	s.hasPgVector = caps.PgVector

	if caps.PgTrgm {
		_, _ = s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_claims_statement_trgm ON claims USING GIN (statement gin_trgm_ops)`)
		_, _ = s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_space_symbols_name_trgm ON space_symbols USING GIN (symbol_name gin_trgm_ops)`)
	}
	_, _ = s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_claims_fts ON claims USING GIN (to_tsvector('english', statement))`)
	_, _ = s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_space_symbols_fts ON space_symbols USING GIN (to_tsvector('simple', symbol_name || ' ' || signature))`)

	if caps.PgVector {
		if caps.VectorScale {
			caps.Engines = append(caps.Engines, "pgvectorscale+diskann")
		} else {
			caps.Engines = append(caps.Engines, "pgvector+hnsw")
		}
	}
	if caps.PgSearch {
		caps.Engines = append(caps.Engines, "paradedb-bm25")
	}
	if caps.PgTrgm {
		caps.Engines = append(caps.Engines, "pg_trgm")
	}
	caps.Engines = append(caps.Engines, "bm25-rrf")
	s.searchCaps = caps
	return caps
}

// SearchCapabilities returns the cached search engine capabilities for this store.
func (s *Store) SearchCapabilities() SearchCapabilities {
	if len(s.searchCaps.Engines) == 0 {
		return SearchCapabilities{Driver: s.driver, Engines: []string{"bm25-rrf"}}
	}
	return s.searchCaps
}

// SearchEngines returns the active Brain search engine descriptors for status/doctor output.
func (s *Store) SearchEngines() []string {
	return s.SearchCapabilities().Engines
}

// searchClaimsRRF ranks active claims using Reciprocal Rank Fusion (RRF, k=60) over:
//  1. Lexical BM25 + fuzzy trigram similarity (catching typos cleanly)
//  2. Dense vector cosine similarity (when queryVec and claim embeddings are present)
//  3. Recency decay + confidence boost
func (s *Store) searchClaimsRRF(ctx context.Context, scope, query string, queryVec []float32, limit int) ([]Claim, error) {
	if limit <= 0 {
		limit = 10
	}
	claims, err := s.ListClaims(ctx, scope, true)
	if err != nil {
		return nil, err
	}
	if board, berr := s.ListBoard(ctx, scope, 50); berr == nil {
		claims = append(claims, board...)
	}
	if len(claims) == 0 {
		return []Claim{}, nil
	}

	qTokens := tokenizeSearch(query)
	qTrigrams := buildTrigrams(strings.ToLower(strings.TrimSpace(query)))

	// Optional PostgreSQL pg_trgm / tsvector native score boost map.
	pgScores := s.pgLexicalBoosts(ctx, scope, query)

	// Precompute BM25 document frequency and average doc length.
	nDocs := float64(len(claims))
	docTokens := make([][]string, len(claims))
	df := make(map[string]int, len(qTokens))
	totalLen := 0
	for i, c := range claims {
		toks := tokenizeSearch(c.Statement)
		docTokens[i] = toks
		totalLen += len(toks)
		seen := make(map[string]struct{}, len(toks))
		for _, tok := range toks {
			if _, ok := seen[tok]; !ok {
				seen[tok] = struct{}{}
				df[tok]++
			}
		}
	}
	avgLen := max(float64(totalLen)/nDocs, 1.0)

	type scoredIdx struct {
		idx   int
		score float64
	}
	lexRanked := make([]scoredIdx, len(claims))
	vecRanked := make([]scoredIdx, 0, len(claims))
	lexRaw := make([]float64, len(claims))
	vecRaw := make([]float64, len(claims))

	for i, c := range claims {
		bm25 := scoreBM25(qTokens, docTokens[i], df, nDocs, avgLen)
		fuzzy := trigramSimilarity(qTrigrams, buildTrigrams(strings.ToLower(c.Statement)))
		pgBoost := pgScores[c.ID]
		lexScore := bm25 + 1.8*fuzzy + 1.5*pgBoost
		lexRaw[i] = lexScore
		lexRanked[i] = scoredIdx{idx: i, score: lexScore}

		if len(queryVec) > 0 && len(c.Embedding) > 0 {
			sim := cosineSimilarity(queryVec, c.Embedding)
			vecRaw[i] = sim
			vecRanked = append(vecRanked, scoredIdx{idx: i, score: sim})
		}
	}

	sort.SliceStable(lexRanked, func(i, j int) bool { return lexRanked[i].score > lexRanked[j].score })
	sort.SliceStable(vecRanked, func(i, j int) bool { return vecRanked[i].score > vecRanked[j].score })

	lexRank := make([]int, len(claims))
	for r, it := range lexRanked {
		lexRank[it.idx] = r + 1
	}
	vecRank := make([]int, len(claims))
	for r, it := range vecRanked {
		vecRank[it.idx] = r + 1
	}

	now := time.Now().UTC()
	for i := range claims {
		rrf := 0.0
		if len(qTokens) > 0 || len(qTrigrams) > 0 {
			if lexRaw[i] > 0 {
				rrf += 1.0 / (rrfK + float64(lexRank[i]))
			}
		}
		if vecRank[i] > 0 && vecRaw[i] > 0 {
			rrf += 1.0 / (rrfK + float64(vecRank[i]))
		}
		// Recency decay (gentle half-life ~45 days) and confidence boost scaled to complement RRF.
		ageDays := max(now.Sub(claims[i].UpdatedAt).Hours()/24.0, 0)
		recency := 1.0 / (1.0 + ageDays/45.0)
		claims[i].Score = rrf*100.0 + 0.25*claims[i].Confidence + 0.12*recency + 0.15*lexRaw[i] + 0.35*vecRaw[i]
	}

	sort.SliceStable(claims, func(i, j int) bool {
		if claims[i].Score != claims[j].Score {
			return claims[i].Score > claims[j].Score
		}
		return claims[i].UpdatedAt.After(claims[j].UpdatedAt)
	})
	return claims[:min(len(claims), limit)], nil
}

func (s *Store) pgLexicalBoosts(ctx context.Context, scope, query string) map[string]float64 {
	out := map[string]float64{}
	q := strings.TrimSpace(query)
	if s.driver != DriverPostgres || s.db == nil || q == "" {
		return out
	}
	canonical, legacy := claimScopePair(scope)
	var sqlStr string
	var args []any
	switch {
	case s.searchCaps.PgSearch && canonical != "":
		sqlStr = `SELECT id, paradedb.score(id) FROM claims WHERE scope IN ($1, $3) AND status = 'active' AND statement @@@ $2 ORDER BY 2 DESC LIMIT 40`
		args = []any{canonical, q, legacy}
	case s.searchCaps.PgTrgm && canonical != "":
		sqlStr = `SELECT id, GREATEST(similarity(statement, $2), ts_rank_cd(to_tsvector('english', statement), plainto_tsquery('english', $2))) AS s FROM claims WHERE scope IN ($1, $3) AND status = 'active' AND (statement % $2 OR to_tsvector('english', statement) @@ plainto_tsquery('english', $2)) ORDER BY s DESC LIMIT 40`
		args = []any{canonical, q, legacy}
	case s.searchCaps.PgTrgm:
		sqlStr = `SELECT id, GREATEST(similarity(statement, $1), ts_rank_cd(to_tsvector('english', statement), plainto_tsquery('english', $1))) AS s FROM claims WHERE status = 'active' AND (statement % $1 OR to_tsvector('english', statement) @@ plainto_tsquery('english', $1)) ORDER BY s DESC LIMIT 40`
		args = []any{q}
	default:
		return out
	}
	rows, err := s.db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var score float64
		if rows.Scan(&id, &score) == nil && score > 0 {
			out[id] = score
		}
	}
	return out
}

func tokenizeSearch(s string) []string {
	var out []string
	for _, f := range strings.Fields(strings.ToLower(s)) {
		f = strings.Trim(f, ".,:;!?()[]{}\"'`/_-")
		if len(f) >= 2 {
			out = append(out, f)
		}
	}
	return out
}

func scoreBM25(qTokens, docTokens []string, df map[string]int, nDocs, avgLen float64) float64 {
	if len(qTokens) == 0 || len(docTokens) == 0 {
		return 0
	}
	tf := make(map[string]int, len(docTokens))
	for _, tok := range docTokens {
		tf[tok]++
	}
	dl := float64(len(docTokens))
	score := 0.0
	for _, qt := range qTokens {
		freq := float64(tf[qt])
		if freq == 0 {
			// Substring prefix/partial match gets partial credit for identifier queries.
			for dt, c := range tf {
				if strings.Contains(dt, qt) {
					freq += 0.5 * float64(c)
				}
			}
		}
		if freq == 0 {
			continue
		}
		docFreq := float64(df[qt])
		idf := math.Log(1.0 + (nDocs-docFreq+0.5)/(docFreq+0.5))
		num := freq * (bm25K1 + 1.0)
		den := freq + bm25K1*(1.0-bm25B+bm25B*(dl/avgLen))
		score += idf * (num / den)
	}
	return score
}

func buildTrigrams(s string) map[string]struct{} {
	s = strings.TrimSpace(s)
	if len(s) < 3 {
		return nil
	}
	padded := "  " + s + " "
	out := make(map[string]struct{}, len(padded))
	r := []rune(padded)
	for i := 0; i+3 <= len(r); i++ {
		out[string(r[i:i+3])] = struct{}{}
	}
	return out
}

func trigramSimilarity(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if _, ok := b[k]; ok {
			inter++
		}
	}
	if inter == 0 {
		return 0
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}
