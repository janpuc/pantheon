package brain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Engine provides retain, recall, reindex, and sleep-time context reflection on top of Store.
type Engine struct {
	Store               *Store
	EmbedURL            string
	EmbedModel          string
	EmbedAPIKey         string
	EmbedQueryPrefix    string
	EmbedDocumentPrefix string
	EmbedDimensions     int
	RerankURL           string
	RerankModel         string
	RerankAPIKey        string
	HTTPClient          *http.Client
	MaxPacketTok        int
}

// ReindexResult summarizes a brain.reindex pass across active claims.
type ReindexResult struct {
	Scope     string `json:"scope,omitempty"`
	Model     string `json:"model"`
	Total     int    `json:"total"`
	Reindexed int    `json:"reindexed"`
	Failed    int    `json:"failed"`
}

// NewEngine creates a Brain Engine with optional local embedding and reranking endpoints.
func NewEngine(store *Store, embedURL, rerankURL string) *Engine {
	return &Engine{
		Store:        store,
		EmbedURL:     strings.TrimRight(embedURL, "/"),
		RerankURL:    strings.TrimRight(rerankURL, "/"),
		HTTPClient:   &http.Client{Timeout: 8 * time.Second},
		MaxPacketTok: 12000,
	}
}

// Retain persists a new distilled claim and enriches it with a vector embedding when configured.
// If an active claim with the same scope, layer, and normalized statement already exists, Retain
// returns nil without inserting a duplicate row.
func (e *Engine) Retain(ctx context.Context, c *Claim) error {
	if c == nil {
		return nil
	}
	c.Statement = strings.TrimSpace(c.Statement)
	if c.Statement == "" {
		return nil
	}
	if c.Scope == "" {
		c.Scope = "global"
	}
	if c.Layer == "" {
		c.Layer = LayerWorldFact
	}
	if existing, err := e.Store.ListClaims(ctx, c.Scope, true); err == nil {
		for _, ex := range existing {
			if ex.Layer == c.Layer && strings.EqualFold(strings.TrimSpace(ex.Statement), c.Statement) {
				c.ID = ex.ID
				return nil
			}
		}
	}
	if len(c.Embedding) == 0 && e.EmbedURL != "" && e.EmbedModel != "" {
		if vec, err := e.embed(ctx, c.Statement, false); err == nil {
			c.Embedding = vec
		}
	}
	return e.Store.CreateClaim(ctx, c)
}

// Recall retrieves relevant active claims via hybrid lexical + vector search and optional reranking.
func (e *Engine) Recall(ctx context.Context, scope, query string, limit int) ([]Claim, error) {
	if limit <= 0 {
		limit = 10
	}
	var qVec []float32
	if e.EmbedURL != "" && e.EmbedModel != "" && strings.TrimSpace(query) != "" {
		if vec, err := e.embed(ctx, query, true); err == nil {
			qVec = vec
		}
	}
	candidates, err := e.Store.SearchClaims(ctx, scope, query, qVec, limit*2)
	if err != nil {
		return nil, err
	}
	if e.RerankURL != "" && e.RerankModel != "" && len(candidates) > 1 && strings.TrimSpace(query) != "" {
		if reranked, err := e.rerank(ctx, query, candidates); err == nil {
			candidates = reranked
		}
	}
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	return candidates, nil
}

// Reindex re-embeds all active claims (filtered by optional scope) using the active embedding config.
func (e *Engine) Reindex(ctx context.Context, scope string) (ReindexResult, error) {
	res := ReindexResult{
		Scope: strings.TrimSpace(scope),
		Model: strings.TrimSpace(e.EmbedModel),
	}
	if e.Store == nil {
		return res, fmt.Errorf("brain store not configured")
	}
	if strings.TrimSpace(e.EmbedURL) == "" || strings.TrimSpace(e.EmbedModel) == "" {
		return res, fmt.Errorf("embedding endpoint and model are not configured")
	}
	claims, err := e.Store.ListClaims(ctx, res.Scope, true)
	if err != nil {
		return res, err
	}
	res.Total = len(claims)
	for _, c := range claims {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		vec, err := e.embed(ctx, c.Statement, false)
		if err != nil || len(vec) == 0 {
			res.Failed++
			continue
		}
		if err := e.Store.UpdateClaimEmbedding(ctx, c.ID, vec); err != nil {
			res.Failed++
			continue
		}
		res.Reindexed++
	}
	return res, nil
}

// Reflect compiles uncompiled WAL events, tasks, claims, and approved recipes into a cache-stable Context Packet (<12k tokens).
func (e *Engine) Reflect(ctx context.Context, projectID string) (*CompiledContext, error) {
	scope := "global"
	if projectID != "" {
		scope = "project:" + projectID
	}

	version := 1
	if prev, err := e.Store.GetCompiledContext(ctx, scope); err == nil && prev != nil {
		version = prev.Version + 1
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("# Compiled Context Packet (%s, v%d)\n\n", scope, version))

	if projectID != "" {
		if proj, err := e.Store.GetProject(ctx, projectID); err == nil {
			b.WriteString("## Project\n")
			b.WriteString(fmt.Sprintf("- ID: %s\n- Name: %s\n- Stage: %s\n", proj.ID, proj.Name, proj.Stage))
			if proj.RepoURL != "" {
				b.WriteString(fmt.Sprintf("- Repo: %s (branch %s)\n", proj.RepoURL, proj.DefaultBranch))
			}
			if len(proj.Manifest.Sensors) > 0 {
				names := make([]string, 0, len(proj.Manifest.Sensors))
				for _, s := range proj.Manifest.Sensors {
					names = append(names, s.Name)
				}
				b.WriteString(fmt.Sprintf("- Sensors: %s\n", strings.Join(names, ", ")))
			}
			b.WriteString("\n")
		}
	}

	tasks, _ := e.Store.ListTasks(ctx, projectID, "")
	if len(tasks) > 0 {
		b.WriteString("## Open Tasks and Gates\n")
		count := 0
		for _, t := range tasks {
			if t.Status == TaskStatusDone || t.Status == TaskStatusCancelled {
				continue
			}
			b.WriteString(fmt.Sprintf("- [%s] (%s) %s\n", t.Status, t.Kind, t.Title))
			count++
			if count >= 20 {
				break
			}
		}
		if count == 0 {
			b.WriteString("- None\n")
		}
		b.WriteString("\n")
	}

	claims, _ := e.Store.ListClaims(ctx, scope, true)
	if len(claims) > 0 {
		b.WriteString("## Active Claims\n")
		for i, c := range claims {
			if i >= 40 {
				break
			}
			b.WriteString(fmt.Sprintf("- (%s, %.2f) %s\n", c.Layer, c.Confidence, c.Statement))
		}
		b.WriteString("\n")
	}

	recipes, _ := e.Store.ListRecipes(ctx, true)
	if len(recipes) > 0 {
		b.WriteString("## Approved Recipes\n")
		for i, r := range recipes {
			if i >= 20 {
				break
			}
			sig := r.TypeScriptSig
			if sig == "" {
				sig = fmt.Sprintf("recipes.%s(args: any): any", r.Name)
			}
			b.WriteString(fmt.Sprintf("- %s // %s\n", sig, r.Description))
		}
		b.WriteString("\n")
	}

	events, _ := e.Store.ListUncompiledEvents(ctx, projectID, 50)
	var lastEventID string
	var compiledIDs []string
	if len(events) > 0 {
		b.WriteString("## Folded Recent Activity\n")
		for _, ev := range events {
			compiledIDs = append(compiledIDs, ev.ID)
			lastEventID = ev.ID
			snippet := string(ev.Payload)
			if len(snippet) > 180 {
				snippet = snippet[:180] + " [truncated]"
			}
			b.WriteString(fmt.Sprintf("- %s %s: %s\n", ev.CreatedAt.UTC().Format(time.RFC3339), ev.Kind, snippet))
		}
		b.WriteString("\n")
	}

	packet := b.String()
	// Enforce <12k token budget (~4 chars per token).
	maxChars := e.MaxPacketTok * 4
	if maxChars > 0 && len(packet) > maxChars {
		packet = packet[:maxChars]
	}

	cc := &CompiledContext{
		Scope:          scope,
		Version:        version,
		PacketMarkdown: packet,
		TokenCount:     EstimateTokens(packet),
		LastEventID:    lastEventID,
		CompiledAt:     time.Now().UTC(),
	}
	if err := e.Store.UpsertCompiledContext(ctx, cc); err != nil {
		return nil, err
	}
	if len(compiledIDs) > 0 {
		_ = e.Store.MarkEventsCompiled(ctx, compiledIDs)
	}
	return cc, nil
}

// EstimateTokens provides a fast deterministic token estimate.
func EstimateTokens(text string) int {
	if len(text) == 0 {
		return 0
	}
	return (len(text) + 3) / 4
}

// resolveEmbedPrefixes returns query and document prefixes for the active embedding model.
// Explicit operator prefixes always win; built-in asymmetric defaults apply only when both are empty.
func (e *Engine) resolveEmbedPrefixes() (queryPrefix, docPrefix string) {
	if e.EmbedQueryPrefix != "" || e.EmbedDocumentPrefix != "" {
		return e.EmbedQueryPrefix, e.EmbedDocumentPrefix
	}
	m := strings.ToLower(strings.TrimSpace(e.EmbedModel))
	switch {
	case strings.Contains(m, "nomic-embed"):
		return "search_query: ", "search_document: "
	case strings.Contains(m, "e5-"):
		return "query: ", "passage: "
	case strings.Contains(m, "bge-m3"):
		return "", ""
	case (strings.Contains(m, "bge-small") || strings.Contains(m, "bge-base") || strings.Contains(m, "bge-large")) && strings.Contains(m, "-en"):
		return "Represent this sentence for searching relevant passages: ", ""
	case strings.Contains(m, "qwen3-embedding"):
		return "Instruct: Retrieve relevant memories\nQuery: ", ""
	default:
		return "", ""
	}
}

func (e *Engine) embedEndpoint() string {
	base := strings.TrimRight(strings.TrimSpace(e.EmbedURL), "/")
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, "/embeddings") || strings.HasSuffix(lower, "/api/embed") {
		return base
	}
	return base + "/embeddings"
}

func (e *Engine) embed(ctx context.Context, text string, isQuery bool) ([]float32, error) {
	if strings.TrimSpace(e.EmbedModel) == "" {
		return nil, fmt.Errorf("embed model not configured")
	}
	qPrefix, dPrefix := e.resolveEmbedPrefixes()
	input := text
	if isQuery {
		if qPrefix != "" && !strings.HasPrefix(input, qPrefix) {
			input = qPrefix + input
		}
	} else {
		if dPrefix != "" && !strings.HasPrefix(input, dPrefix) {
			input = dPrefix + input
		}
	}

	endpoint := e.embedEndpoint()
	payload := map[string]any{
		"model": e.EmbedModel,
	}
	if strings.HasSuffix(strings.ToLower(endpoint), "/api/embeddings") {
		payload["prompt"] = input
	} else {
		payload["input"] = input
	}
	if e.EmbedDimensions > 0 {
		payload["dimensions"] = e.EmbedDimensions
	}
	body, _ := json.Marshal(payload)
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(150 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if key := strings.TrimSpace(e.EmbedAPIKey); key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := e.HTTPClient.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return nil, err
			}
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			lastErr = rerr
			continue
		}
		if resp.StatusCode >= 500 && attempt == 0 {
			lastErr = fmt.Errorf("embed status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
			continue
		}
		if resp.StatusCode >= 300 {
			return nil, fmt.Errorf("embed status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		return decodeEmbeddingResponse(raw)
	}
	return nil, lastErr
}

func decodeEmbeddingResponse(raw []byte) ([]float32, error) {
	// Support OpenAI (data[0].embedding), Ollama /api/embed (embeddings[0]), and Ollama /api/embeddings (embedding).
	var out struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
		Embeddings [][]float32 `json:"embeddings"`
		Embedding  []float32   `json:"embedding"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if len(out.Data) > 0 && len(out.Data[0].Embedding) > 0 {
		return out.Data[0].Embedding, nil
	}
	if len(out.Embeddings) > 0 && len(out.Embeddings[0]) > 0 {
		return out.Embeddings[0], nil
	}
	if len(out.Embedding) > 0 {
		return out.Embedding, nil
	}
	return nil, fmt.Errorf("empty embedding response")
}

func (e *Engine) rerankEndpoint() string {
	base := strings.TrimRight(strings.TrimSpace(e.RerankURL), "/")
	if strings.HasSuffix(strings.ToLower(base), "/rerank") {
		return base
	}
	return base + "/rerank"
}

func (e *Engine) rerank(ctx context.Context, query string, claims []Claim) ([]Claim, error) {
	if strings.TrimSpace(e.RerankModel) == "" {
		return nil, fmt.Errorf("rerank model not configured")
	}
	docs := make([]string, len(claims))
	for i, c := range claims {
		docs[i] = c.Statement
	}
	endpoint := e.rerankEndpoint()
	doRerank := func(payload map[string]any) (int, []byte, error) {
		body, _ := json.Marshal(payload)
		var lastStatus int
		var lastRaw []byte
		var lastErr error
		for attempt := 0; attempt < 2; attempt++ {
			if attempt > 0 {
				timer := time.NewTimer(150 * time.Millisecond)
				select {
				case <-ctx.Done():
					timer.Stop()
					return 0, nil, ctx.Err()
				case <-timer.C:
				}
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
			if err != nil {
				return 0, nil, err
			}
			req.Header.Set("Content-Type", "application/json")
			if key := strings.TrimSpace(e.RerankAPIKey); key != "" {
				req.Header.Set("Authorization", "Bearer "+key)
			}
			resp, err := e.HTTPClient.Do(req)
			if err != nil {
				lastErr = err
				if ctx.Err() != nil {
					return 0, nil, err
				}
				continue
			}
			raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
			_ = resp.Body.Close()
			if rerr != nil {
				lastErr = rerr
				continue
			}
			lastStatus, lastRaw, lastErr = resp.StatusCode, raw, nil
			if resp.StatusCode >= 500 && attempt == 0 {
				continue
			}
			return resp.StatusCode, raw, nil
		}
		return lastStatus, lastRaw, lastErr
	}

	status, raw, err := doRerank(map[string]any{
		"model":     e.RerankModel,
		"query":     query,
		"documents": docs,
	})
	if err != nil {
		return nil, err
	}
	// HuggingFace TEI /rerank expects "texts" instead of "documents" and returns 422 on "documents".
	if status == http.StatusUnprocessableEntity {
		status, raw, err = doRerank(map[string]any{
			"query": query,
			"texts": docs,
		})
		if err != nil {
			return nil, err
		}
	}
	if status >= 300 {
		return nil, fmt.Errorf("rerank status %d: %s", status, strings.TrimSpace(string(raw)))
	}
	items, err := decodeRerankResponse(raw)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return claims, nil
	}
	scored := make([]Claim, 0, len(items))
	for _, r := range items {
		if r.index >= 0 && r.index < len(claims) {
			c := claims[r.index]
			c.Score = r.score
			scored = append(scored, c)
		}
	}
	sort.Slice(scored, func(i, j int) bool { return scored[i].Score > scored[j].Score })
	return scored, nil
}

type rerankItem struct {
	index int
	score float64
}

func decodeRerankResponse(raw []byte) ([]rerankItem, error) {
	type wireItem struct {
		Index          int      `json:"index"`
		RelevanceScore *float64 `json:"relevance_score"`
		Score          *float64 `json:"score"`
	}
	extract := func(ws []wireItem) []rerankItem {
		out := make([]rerankItem, 0, len(ws))
		for _, w := range ws {
			sc := 0.0
			if w.RelevanceScore != nil {
				sc = *w.RelevanceScore
			} else if w.Score != nil {
				sc = *w.Score
			}
			out = append(out, rerankItem{index: w.Index, score: sc})
		}
		return out
	}

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	// HuggingFace TEI top-level JSON array: [{ "index": 0, "score": 0.91 }]
	if trimmed[0] == '[' {
		var arr []wireItem
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, err
		}
		return extract(arr), nil
	}
	// Cohere / llama.cpp / Jina object: { "results": [{ "index": 0, "relevance_score": 0.91 }] }
	var obj struct {
		Results []wireItem `json:"results"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, err
	}
	return extract(obj.Results), nil
}
