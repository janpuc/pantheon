package spotlight

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// State carries the conversation context around a scoring call.
type State struct {
	Task     string   `json:"task,omitempty"`
	Commands []string `json:"commands,omitempty"`
	Said     string   `json:"said,omitempty"`
	Intent   string   `json:"intent,omitempty"`
}

// ScoreRequest asks a Scorer to assign one relevance score in [0, 1] per item.
type ScoreRequest struct {
	State    State    `json:"state,omitempty"`
	Source   string   `json:"source,omitempty"`
	Query    string   `json:"query,omitempty"`
	Items    []string `json:"items"`
	Thinking string   `json:"thinking,omitempty"`
}

// ScoreResult holds one normalized score per requested item and accounting metadata.
type ScoreResult struct {
	Scores      []float64 `json:"scores"`
	Backend     string    `json:"backend"`
	LatencyMs   int64     `json:"latency_ms"`
	InputTokens int       `json:"input_tokens,omitempty"`
	CostUSD     float64   `json:"cost_usd,omitempty"`
}

// Scorer ranks items relative to a query and conversation state.
type Scorer interface {
	Score(ctx context.Context, req ScoreRequest) (*ScoreResult, error)
}

// Config configures Pantheon's chained Spotlight scorer.
type Config struct {
	Enabled      bool
	URL          string
	Token        string
	Thinking     string
	Timeout      time.Duration
	RerankURL    string
	RerankModel  string
	RerankAPIKey string
}

// NewScorer returns a chained Scorer that tries an explicit Spotlight HTTP endpoint first,
// then the cluster reranker when configured, and always falls back to the local lexical scorer.
func NewScorer(cfg Config) Scorer {
	var chain []Scorer
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 1200 * time.Millisecond
	}
	if strings.TrimSpace(cfg.URL) != "" {
		chain = append(chain, NewHTTPClient(cfg.URL, cfg.Token, cfg.Thinking, timeout))
	}
	if strings.TrimSpace(cfg.RerankURL) != "" && strings.TrimSpace(cfg.RerankModel) != "" {
		chain = append(chain, NewRerankScorer(cfg.RerankURL, cfg.RerankModel, cfg.RerankAPIKey, min(timeout, 900*time.Millisecond)))
	}
	chain = append(chain, LexicalScorer{})
	if len(chain) == 1 {
		return chain[0]
	}
	return &ChainScorer{Scorers: chain}
}

// ChainScorer tries each Scorer in order and returns the first valid result.
type ChainScorer struct {
	Scorers []Scorer
}

func (c *ChainScorer) Score(ctx context.Context, req ScoreRequest) (*ScoreResult, error) {
	if len(req.Items) == 0 {
		return &ScoreResult{Scores: []float64{}, Backend: "empty"}, nil
	}
	var lastErr error
	for _, s := range c.Scorers {
		if s == nil {
			continue
		}
		res, err := s.Score(ctx, req)
		if err == nil && res != nil && len(res.Scores) == len(req.Items) {
			return res, nil
		}
		if err != nil {
			lastErr = err
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return LexicalScorer{}.Score(ctx, req)
}

// LexicalScorer scores items in memory using BM25 over code-aware tokens plus structural
// signals (errors, stack traces, diff hunks, definitions). It finishes in a few milliseconds.
type LexicalScorer struct{}

func (LexicalScorer) Score(_ context.Context, req ScoreRequest) (*ScoreResult, error) {
	start := time.Now()
	n := len(req.Items)
	if n == 0 {
		return &ScoreResult{Scores: []float64{}, Backend: "lexical"}, nil
	}

	queryText := buildQueryText(req)
	qTokens := tokenizeWeighted(queryText)

	docTokens := make([][]string, n)
	docFreq := make(map[string]int, 256)
	totalLen := 0
	for i, item := range req.Items {
		toks := tokenizeCode(item)
		docTokens[i] = toks
		totalLen += len(toks)
		seen := make(map[string]struct{}, len(toks))
		for _, tok := range toks {
			if _, ok := seen[tok]; !ok {
				seen[tok] = struct{}{}
				docFreq[tok]++
			}
		}
	}
	avgLen := float64(totalLen) / float64(max(1, n))
	if avgLen < 1 {
		avgLen = 1
	}

	const k1, b = 1.5, 0.75
	raw := make([]float64, n)
	maxScore := 0.0
	for i, item := range req.Items {
		toks := docTokens[i]
		tf := make(map[string]int, len(toks))
		for _, tok := range toks {
			tf[tok]++
		}
		dl := float64(len(toks))
		score := 0.0
		for qt, qw := range qTokens {
			freq := tf[qt]
			if freq == 0 {
				continue
			}
			df := docFreq[qt]
			idf := math.Log(1.0 + (float64(n-df)+0.5)/(float64(df)+0.5))
			num := float64(freq) * (k1 + 1.0)
			den := float64(freq) + k1*(1.0-b+b*(dl/avgLen))
			score += qw * idf * (num / den)
		}
		score += structuralBoost(item)
		raw[i] = score
		if score > maxScore {
			maxScore = score
		}
	}
	scores := normalizeScores(raw, maxScore)
	return &ScoreResult{
		Scores:    scores,
		Backend:   "lexical",
		LatencyMs: time.Since(start).Milliseconds(),
	}, nil
}

func buildQueryText(req ScoreRequest) string {
	// When an explicit query is given (spot, find, compact), score directly against it so
	// the file path in Source never drowns out what the caller asked for.
	if q := strings.TrimSpace(req.Query); q != "" {
		return q
	}
	var b strings.Builder
	for _, part := range []string{req.State.Intent, req.State.Task, req.Source, req.State.Said} {
		if p := strings.TrimSpace(part); p != "" {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(p)
		}
	}
	return b.String()
}

var stopWords = map[string]bool{
	"the": true, "and": true, "for": true, "that": true, "this": true, "with": true,
	"from": true, "into": true, "have": true, "what": true, "where": true, "when": true,
	"which": true, "will": true, "your": true, "line": true, "lines": true, "file": true,
	"files": true, "code": true, "output": true, "true": true, "false": true, "null": true,
}

func tokenizeWeighted(s string) map[string]float64 {
	toks := tokenizeCode(s)
	out := make(map[string]float64, len(toks))
	for _, tok := range toks {
		if len(tok) < 2 || stopWords[tok] {
			continue
		}
		w := 1.0
		if len(tok) >= 6 {
			w = 1.25
		}
		if existing, ok := out[tok]; !ok || w > existing {
			out[tok] = w
		}
	}
	return out
}

// tokenizeCode splits identifiers on punctuation, underscores, hyphens and camelCase edges.
func tokenizeCode(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) == 0 {
			return
		}
		tok := strings.ToLower(string(cur))
		if len(tok) >= 2 {
			out = append(out, tok)
		}
		cur = cur[:0]
	}
	var prev rune
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			prev = 0
			continue
		}
		if len(cur) > 0 && unicode.IsLower(prev) && unicode.IsUpper(r) {
			flush()
		}
		cur = append(cur, r)
		prev = r
	}
	flush()
	return out
}

func structuralBoost(line string) float64 {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return 0
	}
	lower := strings.ToLower(trimmed)
	boost := 0.0
	switch {
	case strings.Contains(lower, "panic:"),
		strings.Contains(lower, "fatal"),
		strings.Contains(lower, "traceback"),
		strings.Contains(lower, "exception"),
		strings.Contains(lower, "segfault"),
		strings.Contains(lower, "assertionerror"),
		strings.HasPrefix(trimmed, "--- FAIL:"),
		strings.HasPrefix(trimmed, "FAIL\t"),
		strings.HasPrefix(trimmed, "FAIL "):
		boost += 3.0
	case strings.Contains(lower, "error:") || strings.Contains(lower, "error[") ||
		strings.Contains(lower, "failed") || strings.Contains(lower, "undefined:") ||
		strings.Contains(lower, "cannot find") || strings.Contains(lower, "no space left") ||
		strings.Contains(lower, "permission denied") || strings.Contains(lower, "connection refused"):
		boost += 2.0
	case strings.HasPrefix(trimmed, "diff --git ") || strings.HasPrefix(trimmed, "@@ "):
		boost += 1.2
	case strings.HasPrefix(trimmed, "func ") || strings.HasPrefix(trimmed, "type ") ||
		strings.HasPrefix(trimmed, "def ") || strings.HasPrefix(trimmed, "class ") ||
		strings.HasPrefix(trimmed, "export ") || strings.HasPrefix(trimmed, "## "):
		boost += 0.5
	}
	return boost
}

func normalizeScores(raw []float64, maxVal float64) []float64 {
	out := make([]float64, len(raw))
	if maxVal <= 0 {
		return out
	}
	for i, v := range raw {
		if v <= 0 {
			continue
		}
		out[i] = math.Min(1.0, v/maxVal)
	}
	return out
}

// RerankScorer scores items using an OpenAI/TEI-compatible /rerank server such as the
// cluster's bge-reranker-v2-m3 InferenceService. Long line lists are packed into compact
// windows so one request stays fast and within the reranker's context budget.
type RerankScorer struct {
	Endpoint string
	Model    string
	APIKey   string
	Client   *http.Client
}

func NewRerankScorer(baseURL, model, apiKey string, timeout time.Duration) *RerankScorer {
	endpoint := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if !strings.HasSuffix(strings.ToLower(endpoint), "/rerank") {
		endpoint += "/rerank"
	}
	if timeout <= 0 {
		timeout = 900 * time.Millisecond
	}
	return &RerankScorer{
		Endpoint: endpoint,
		Model:    strings.TrimSpace(model),
		APIKey:   strings.TrimSpace(apiKey),
		Client:   &http.Client{Timeout: timeout},
	}
}

const (
	rerankMaxDocs       = 48
	rerankWindowLines   = 8
	rerankMaxDocChars   = 700
	rerankMaxQueryChars = 400
)

func (r *RerankScorer) Score(ctx context.Context, req ScoreRequest) (*ScoreResult, error) {
	start := time.Now()
	n := len(req.Items)
	if n == 0 {
		return &ScoreResult{Scores: []float64{}, Backend: "rerank"}, nil
	}
	query := strings.TrimSpace(buildQueryText(req))
	if query == "" {
		return LexicalScorer{}.Score(ctx, req)
	}
	if len(query) > rerankMaxQueryChars {
		query = query[:rerankMaxQueryChars]
	}

	lexRes, _ := LexicalScorer{}.Score(ctx, req)
	lex := lexRes.Scores

	// Small item sets (filenames, turns, short files) go straight to /rerank.
	if n <= rerankMaxDocs {
		docs := make([]string, n)
		for i, item := range req.Items {
			docs[i] = clipChars(item, rerankMaxDocChars)
		}
		scores, err := r.callRerank(ctx, query, docs)
		if err != nil {
			return nil, err
		}
		blended := blendScores(scores, lex, 0.75)
		return &ScoreResult{Scores: blended, Backend: "rerank:" + r.Model, LatencyMs: time.Since(start).Milliseconds()}, nil
	}

	// Larger outputs: group into 8-line windows, pick the top lexical candidates to stay
	// inside the reranker batch cap, and project neural window scores back onto lines.
	type win struct {
		start, end int
		text       string
		lexPeak    float64
	}
	var wins []win
	for s := 0; s < n; s += rerankWindowLines {
		e := min(n, s+rerankWindowLines)
		peak := 0.0
		var b strings.Builder
		for i := s; i < e; i++ {
			if lex[i] > peak {
				peak = lex[i]
			}
			if b.Len() < rerankMaxDocChars {
				if b.Len() > 0 {
					b.WriteByte('\n')
				}
				b.WriteString(strings.TrimSpace(req.Items[i]))
			}
		}
		wins = append(wins, win{start: s, end: e, text: clipChars(b.String(), rerankMaxDocChars), lexPeak: peak})
	}
	order := make([]int, len(wins))
	for i := range order {
		order[i] = i
	}
	if len(order) > rerankMaxDocs {
		slices.SortFunc(order, func(a, b int) int {
			switch {
			case wins[a].lexPeak > wins[b].lexPeak:
				return -1
			case wins[a].lexPeak < wins[b].lexPeak:
				return 1
			default:
				return a - b
			}
		})
		order = order[:rerankMaxDocs]
	}
	docs := make([]string, len(order))
	for i, idx := range order {
		docs[i] = wins[idx].text
	}
	winScores, err := r.callRerank(ctx, query, docs)
	if err != nil {
		return nil, err
	}
	neural := make([]float64, n)
	for i, idx := range order {
		sc := winScores[i]
		for line := wins[idx].start; line < wins[idx].end; line++ {
			if sc > neural[line] {
				neural[line] = sc
			}
		}
	}
	blended := blendScores(neural, lex, 0.70)
	return &ScoreResult{Scores: blended, Backend: "rerank:" + r.Model, LatencyMs: time.Since(start).Milliseconds()}, nil
}

func (r *RerankScorer) callRerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	status, raw, err := r.postJSON(ctx, map[string]any{"model": r.Model, "query": query, "documents": docs})
	if err == nil && status == http.StatusUnprocessableEntity {
		status, raw, err = r.postJSON(ctx, map[string]any{"query": query, "texts": docs})
	}
	if err != nil {
		return nil, err
	}
	if status >= 300 {
		return nil, fmt.Errorf("rerank HTTP %d", status)
	}
	type wireItem struct {
		Index          int      `json:"index"`
		RelevanceScore *float64 `json:"relevance_score"`
		Score          *float64 `json:"score"`
	}
	trimmed := bytes.TrimSpace(raw)
	var wire []wireItem
	if len(trimmed) > 0 && trimmed[0] == '[' {
		err = json.Unmarshal(trimmed, &wire)
	} else if len(trimmed) > 0 {
		var obj struct {
			Results []wireItem `json:"results"`
		}
		err = json.Unmarshal(trimmed, &obj)
		wire = obj.Results
	}
	if err != nil || len(wire) == 0 {
		return nil, fmt.Errorf("invalid rerank response")
	}
	scores := make([]float64, len(docs))
	minV, maxV := math.Inf(1), math.Inf(-1)
	for _, w := range wire {
		if w.Index < 0 || w.Index >= len(docs) {
			continue
		}
		v := 0.0
		if w.RelevanceScore != nil {
			v = *w.RelevanceScore
		} else if w.Score != nil {
			v = *w.Score
		}
		// Sigmoid maps raw cross-encoder logits into (0, 1).
		if v < 0 || v > 1 {
			v = 1.0 / (1.0 + math.Exp(-v))
		}
		scores[w.Index] = v
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
	}
	if maxV > minV && maxV > 0 {
		for i, v := range scores {
			scores[i] = (v - minV) / (maxV - minV)
		}
	}
	return scores, nil
}

func (r *RerankScorer) postJSON(ctx context.Context, body any) (int, []byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if r.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+r.APIKey)
	}
	resp, err := r.Client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, raw, err
}

func blendScores(neural, lex []float64, neuralWeight float64) []float64 {
	out := make([]float64, len(neural))
	maxV := 0.0
	for i := range neural {
		l := 0.0
		if i < len(lex) {
			l = lex[i]
		}
		v := neuralWeight*neural[i] + (1.0-neuralWeight)*l
		out[i] = v
		if v > maxV {
			maxV = v
		}
	}
	return normalizeScores(out, maxV)
}

func clipChars(s string, maxChars int) string {
	if len(s) <= maxChars {
		return s
	}
	return s[:maxChars]
}

// HTTPClient calls a Spotlight attention-model endpoint speaking the POST /v1/spotlight
// protocol (Stencil Cloud Whiskers 1.0 or a self-hosted compatible server).
type HTTPClient struct {
	Endpoint string
	Token    string
	Thinking string
	Client   *http.Client

	mu        sync.Mutex
	pauseTill time.Time
	pauseErr  string
}

func NewHTTPClient(baseURL, token, thinking string, timeout time.Duration) *HTTPClient {
	ep := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if !strings.HasSuffix(strings.ToLower(ep), "/v1/spotlight") && !strings.HasSuffix(strings.ToLower(ep), "/spotlight") {
		ep += "/v1/spotlight"
	}
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	if strings.TrimSpace(thinking) == "" {
		thinking = "low"
	}
	return &HTTPClient{
		Endpoint: ep,
		Token:    strings.TrimSpace(token),
		Thinking: strings.TrimSpace(thinking),
		Client:   &http.Client{Timeout: timeout},
	}
}

func (c *HTTPClient) Score(ctx context.Context, req ScoreRequest) (*ScoreResult, error) {
	if len(req.Items) == 0 {
		return &ScoreResult{Scores: []float64{}, Backend: "spotlight-http"}, nil
	}
	c.mu.Lock()
	if time.Now().Before(c.pauseTill) {
		msg := c.pauseErr
		c.mu.Unlock()
		return nil, errors.New(msg)
	}
	c.mu.Unlock()

	start := time.Now()
	probe := strings.TrimSpace(req.Query)
	if probe == "" {
		probe = "Which lines are most relevant to the current task or error?"
	}
	thinking := req.Thinking
	if thinking == "" {
		thinking = c.Thinking
	}
	wireReq := map[string]any{
		"state":     req.State,
		"source":    req.Source,
		"items":     req.Items,
		"questions": map[string]string{"line": probe},
		"thinking":  thinking,
	}
	payload, err := json.Marshal(wireReq)
	if err != nil {
		return nil, err
	}
	var body io.Reader = bytes.NewReader(payload)
	gzipped := false
	if len(payload) > 16*1024 {
		var gz bytes.Buffer
		w := gzip.NewWriter(&gz)
		if _, werr := w.Write(payload); werr == nil && w.Close() == nil {
			body = &gz
			gzipped = true
		}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, body)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if gzipped {
		httpReq.Header.Set("Content-Encoding", "gzip")
	}
	if c.Token != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.Client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		c.pause(60*time.Second, fmt.Sprintf("spotlight HTTP %d", resp.StatusCode))
		return nil, fmt.Errorf("spotlight HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
		c.pause(15*time.Minute, fmt.Sprintf("spotlight denied (%d)", resp.StatusCode))
		return nil, fmt.Errorf("spotlight HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("spotlight HTTP %d", resp.StatusCode)
	}

	var reply struct {
		Scores      map[string][]float64 `json:"scores"`
		InputTokens int                  `json:"input_tokens"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, err
	}
	scores := reply.Scores["line"]
	if len(scores) != len(req.Items) {
		return nil, fmt.Errorf("spotlight returned %d scores for %d items", len(scores), len(req.Items))
	}
	cost, _ := strconv.ParseFloat(strings.TrimSpace(resp.Header.Get("Stencil-Cost-Usd")), 64)
	return &ScoreResult{
		Scores:      scores,
		Backend:     "spotlight-http",
		LatencyMs:   time.Since(start).Milliseconds(),
		InputTokens: reply.InputTokens,
		CostUSD:     cost,
	}, nil
}

func (c *HTTPClient) pause(d time.Duration, msg string) {
	c.mu.Lock()
	c.pauseTill = time.Now().Add(d)
	c.pauseErr = msg
	c.mu.Unlock()
}
