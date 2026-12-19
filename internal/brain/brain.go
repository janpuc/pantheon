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

	"github.com/janpuc/pantheon/internal/httpclient"
)

const DefaultAutoCompactThreshold = 24

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Engine provides retain, recall, reindex, auto-compact, and sleep-time reflection on top of Store.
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

type ReindexResult struct {
	Scope     string `json:"scope,omitempty"`
	Model     string `json:"model"`
	Total     int    `json:"total"`
	Reindexed int    `json:"reindexed"`
	Failed    int    `json:"failed"`
}

type AutoCompactResult struct {
	ScopesCompacted []string `json:"scopes_compacted"`
	EventsCompiled  int      `json:"events_compiled"`
}

func NewEngine(store *Store, embedURL, rerankURL string) *Engine {
	return &Engine{
		Store:        store,
		EmbedURL:     strings.TrimRight(embedURL, "/"),
		RerankURL:    strings.TrimRight(rerankURL, "/"),
		HTTPClient:   httpclient.New(8 * time.Second),
		MaxPacketTok: 12000,
	}
}

func scopeForProject(projectID string) string {
	if projectID == "" {
		return "global"
	}
	return "project:" + projectID
}

func EstimateTokens(text string) int {
	if len(text) == 0 {
		return 0
	}
	return (len(text) + 3) / 4
}

func (e *Engine) Retain(ctx context.Context, c *Claim) error {
	if c == nil {
		return nil
	}
	if c.Statement = strings.TrimSpace(c.Statement); c.Statement == "" {
		return nil
	}
	c.Scope = defaultStr(canonicalClaimScope(c.Scope), "global")
	setDefault(&c.Layer, LayerWorldFact)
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
	// A Space also remembers what you told Pantheon globally. Its own claims rank first.
	if canonicalClaimScope(scope) != "global" && strings.TrimSpace(scope) != "" {
		if global, gerr := e.Store.SearchClaims(ctx, "global", query, qVec, limit); gerr == nil {
			candidates = append(candidates, global...)
		}
	}
	if e.RerankURL != "" && e.RerankModel != "" && len(candidates) > 1 && strings.TrimSpace(query) != "" {
		if reranked, err := e.rerank(ctx, query, candidates); err == nil {
			candidates = reranked
		}
	}
	return candidates[:min(len(candidates), limit)], nil
}

func (e *Engine) Reindex(ctx context.Context, scope string) (ReindexResult, error) {
	res := ReindexResult{Scope: strings.TrimSpace(scope), Model: strings.TrimSpace(e.EmbedModel)}
	if e.Store == nil {
		return res, fmt.Errorf("brain store not configured")
	}
	if strings.TrimSpace(e.EmbedURL) == "" || res.Model == "" {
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
		if vec, err := e.embed(ctx, c.Statement, false); err != nil || len(vec) == 0 || e.Store.UpdateClaimEmbedding(ctx, c.ID, vec) != nil {
			res.Failed++
		} else {
			res.Reindexed++
		}
	}
	return res, nil
}

func (e *Engine) Reflect(ctx context.Context, projectID string) (*CompiledContext, error) {
	scope, version := scopeForProject(projectID), 1
	if prev, err := e.Store.GetCompiledContext(ctx, scope); err == nil && prev != nil {
		version = prev.Version + 1
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Compiled Context Packet (%s, v%d)\n\n", scope, version)
	if projectID != "" {
		if proj, err := e.Store.GetProject(ctx, projectID); err == nil {
			fmt.Fprintf(&b, "## Project\n- ID: %s\n- Name: %s\n- Stage: %s\n", proj.ID, proj.Name, proj.Stage)
			if proj.RepoURL != "" {
				fmt.Fprintf(&b, "- Repo: %s (branch %s)\n", proj.RepoURL, proj.DefaultBranch)
			}
			if len(proj.Manifest.Sensors) > 0 {
				names := make([]string, len(proj.Manifest.Sensors))
				for i, s := range proj.Manifest.Sensors {
					names[i] = s.Name
				}
				fmt.Fprintf(&b, "- Sensors: %s\n", strings.Join(names, ", "))
			}
			b.WriteByte('\n')
		}
	}
	if rules, _ := e.Store.ListCheckedRules(ctx, projectID); len(rules) > 0 {
		var active []string
		for _, rule := range rules {
			if rule.Enabled {
				active = append(active, fmt.Sprintf("- %s (%s)\n", rule.Title, rule.Kind))
			}
		}
		if len(active) > 0 {
			b.WriteString("## Active Checked Rules\n")
			for _, line := range active {
				b.WriteString(line)
			}
			b.WriteByte('\n')
		}
	}
	if tasks, _ := e.Store.ListTasks(ctx, projectID, ""); len(tasks) > 0 {
		b.WriteString("## Open Tasks and Gates\n")
		count := 0
		for _, t := range tasks {
			if t.Status != TaskStatusDone && t.Status != TaskStatusCancelled {
				fmt.Fprintf(&b, "- [%s] (%s) %s\n", t.Status, t.Kind, t.Title)
				if count++; count >= 20 {
					break
				}
			}
		}
		if count == 0 {
			b.WriteString("- None\n")
		}
		b.WriteByte('\n')
	}
	if claims, _ := e.Store.ListClaims(ctx, scope, true); len(claims) > 0 {
		b.WriteString("## Active Claims\n")
		for _, c := range claims[:min(len(claims), 40)] {
			fmt.Fprintf(&b, "- (%s, %.2f) %s\n", c.Layer, c.Confidence, c.Line(scope))
		}
		b.WriteByte('\n')
	}
	if board, _ := e.Store.ListBoard(ctx, scope, boardLimit); len(board) > 0 {
		b.WriteString("## Notes left for this Space by other Spaces\n")
		for _, c := range board {
			fmt.Fprintf(&b, "- %s\n", c.Line(scope))
		}
		b.WriteByte('\n')
	}
	if recipes, _ := e.Store.ListRecipes(ctx, true); len(recipes) > 0 {
		b.WriteString("## Approved Recipes\n")
		for _, r := range recipes[:min(len(recipes), 20)] {
			fmt.Fprintf(&b, "- %s // %s\n", defaultStr(r.TypeScriptSig, fmt.Sprintf("recipes.%s(args: any): any", r.Name)), r.Description)
		}
		b.WriteByte('\n')
	}
	events, _ := e.Store.ListUncompiledEvents(ctx, projectID, 50)
	var lastEventID string
	compiledIDs := make([]string, 0, len(events))
	if len(events) > 0 {
		b.WriteString("## Folded Recent Activity\n")
		for _, ev := range events {
			compiledIDs, lastEventID = append(compiledIDs, ev.ID), ev.ID
			snippet := string(ev.Payload)
			if len(snippet) > 180 {
				snippet = snippet[:180] + " [truncated]"
			}
			fmt.Fprintf(&b, "- %s %s: %s\n", ev.CreatedAt.UTC().Format(time.RFC3339), ev.Kind, snippet)
		}
		b.WriteByte('\n')
	}

	packet := b.String()
	if maxChars := e.MaxPacketTok * 4; maxChars > 0 && len(packet) > maxChars {
		packet = packet[:maxChars]
	}
	cc := &CompiledContext{
		Scope: scope, Version: version, PacketMarkdown: packet,
		TokenCount: EstimateTokens(packet), LastEventID: lastEventID, CompiledAt: time.Now().UTC(),
	}
	if err := e.Store.UpsertCompiledContext(ctx, cc); err != nil {
		return nil, err
	}
	if len(compiledIDs) > 0 {
		_ = e.Store.MarkEventsCompiled(ctx, compiledIDs)
	}
	return cc, nil
}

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
		scope := scopeForProject(pid)
		var highlights []string
		for _, ev := range events {
			if (ev.Kind != EventUserMsg && ev.Kind != EventCardDecision) || len(highlights) >= 4 {
				continue
			}
			var payload map[string]any
			if json.Unmarshal(ev.Payload, &payload) != nil {
				continue
			}
			if t := strings.TrimSpace(fmt.Sprint(payload["text"])); payload["text"] != nil && t != "" {
				highlights = append(highlights, t[:min(len(t), 90)])
			} else if choice, _ := payload["choice"].(string); choice != "" {
				highlights = append(highlights, "decision:"+choice)
			}
		}
		if len(highlights) > 0 {
			_ = e.Retain(ctx, &Claim{
				Scope: scope, Layer: LayerExperience, Confidence: 0.75,
				Statement:  fmt.Sprintf("Auto-compacted %d WAL events (%s).", len(events), strings.Join(highlights, " / ")),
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

func (e *Engine) postJSON(ctx context.Context, endpoint, apiKey string, payload any, maxBytes int64) (int, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	client := e.HTTPClient
	if client == nil {
		client = httpclient.New(8 * time.Second)
	}
	var lastStatus int
	var lastRaw []byte
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return 0, nil, ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if key := strings.TrimSpace(apiKey); key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			if ctx.Err() != nil {
				return 0, nil, err
			}
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
		_ = resp.Body.Close()
		if rerr != nil {
			lastErr = rerr
			continue
		}
		lastStatus, lastRaw, lastErr = resp.StatusCode, raw, nil
		if resp.StatusCode < 500 || attempt > 0 {
			return resp.StatusCode, raw, nil
		}
	}
	return lastStatus, lastRaw, lastErr
}

func (e *Engine) resolveEmbedPrefixes() (string, string) {
	if e.EmbedQueryPrefix != "" || e.EmbedDocumentPrefix != "" {
		return e.EmbedQueryPrefix, e.EmbedDocumentPrefix
	}
	m := strings.ToLower(strings.TrimSpace(e.EmbedModel))
	switch {
	case strings.Contains(m, "nomic-embed"):
		return "search_query: ", "search_document: "
	case strings.Contains(m, "e5-"):
		return "query: ", "passage: "
	case (strings.Contains(m, "bge-small") || strings.Contains(m, "bge-base") || strings.Contains(m, "bge-large")) && strings.Contains(m, "-en"):
		return "Represent this sentence for searching relevant passages: ", ""
	case strings.Contains(m, "qwen"+"3-embedding"):
		return "Instruct: Retrieve relevant memories\nQuery: ", ""
	}
	return "", ""
}

func (e *Engine) embed(ctx context.Context, text string, isQuery bool) ([]float32, error) {
	if strings.TrimSpace(e.EmbedModel) == "" {
		return nil, fmt.Errorf("embed model not configured")
	}
	qPrefix, prefix := e.resolveEmbedPrefixes()
	if isQuery {
		prefix = qPrefix
	}
	input := text
	if prefix != "" && !strings.HasPrefix(input, prefix) {
		input = prefix + input
	}
	endpoint := strings.TrimRight(strings.TrimSpace(e.EmbedURL), "/")
	if low := strings.ToLower(endpoint); !strings.HasSuffix(low, "/embeddings") && !strings.HasSuffix(low, "/api/embed") {
		endpoint += "/embeddings"
	}
	payload := map[string]any{"model": e.EmbedModel}
	if strings.HasSuffix(strings.ToLower(endpoint), "/api/embeddings") {
		payload["prompt"] = input
	} else {
		payload["input"] = input
	}
	if e.EmbedDimensions > 0 {
		payload["dimensions"] = e.EmbedDimensions
	}
	status, raw, err := e.postJSON(ctx, endpoint, e.EmbedAPIKey, payload, 4<<20)
	if err != nil {
		return nil, err
	}
	if status >= 300 {
		return nil, fmt.Errorf("embed status %d: %s", status, strings.TrimSpace(string(raw)))
	}
	return decodeEmbeddingResponse(raw)
}

func decodeEmbeddingResponse(raw []byte) ([]float32, error) {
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
	switch {
	case len(out.Data) > 0 && len(out.Data[0].Embedding) > 0:
		return out.Data[0].Embedding, nil
	case len(out.Embeddings) > 0 && len(out.Embeddings[0]) > 0:
		return out.Embeddings[0], nil
	case len(out.Embedding) > 0:
		return out.Embedding, nil
	}
	return nil, fmt.Errorf("empty embedding response")
}

func (e *Engine) rerank(ctx context.Context, query string, claims []Claim) ([]Claim, error) {
	if strings.TrimSpace(e.RerankModel) == "" {
		return nil, fmt.Errorf("rerank model not configured")
	}
	docs := make([]string, len(claims))
	for i, c := range claims {
		docs[i] = c.Statement
	}
	endpoint := strings.TrimRight(strings.TrimSpace(e.RerankURL), "/")
	if !strings.HasSuffix(strings.ToLower(endpoint), "/rerank") {
		endpoint += "/rerank"
	}
	status, raw, err := e.postJSON(ctx, endpoint, e.RerankAPIKey, map[string]any{"model": e.RerankModel, "query": query, "documents": docs}, 2<<20)
	if err == nil && status == http.StatusUnprocessableEntity {
		status, raw, err = e.postJSON(ctx, endpoint, e.RerankAPIKey, map[string]any{"query": query, "texts": docs}, 2<<20)
	}
	if err != nil {
		return nil, err
	}
	if status >= 300 {
		return nil, fmt.Errorf("rerank status %d: %s", status, strings.TrimSpace(string(raw)))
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
		return claims, err
	}
	scored := make([]Claim, 0, len(wire))
	for _, w := range wire {
		if w.Index < 0 || w.Index >= len(claims) {
			continue
		}
		c := claims[w.Index]
		if w.RelevanceScore != nil {
			c.Score = *w.RelevanceScore
		} else if w.Score != nil {
			c.Score = *w.Score
		}
		scored = append(scored, c)
	}
	sort.Slice(scored, func(i, j int) bool { return scored[i].Score > scored[j].Score })
	return scored, nil
}
