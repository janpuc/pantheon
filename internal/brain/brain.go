package brain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Engine provides retain, recall, and sleep-time context reflection on top of Store.
type Engine struct {
	Store        *Store
	EmbedURL     string
	EmbedModel   string
	RerankURL    string
	RerankModel  string
	HTTPClient   *http.Client
	MaxPacketTok int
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
		if vec, err := e.embed(ctx, c.Statement); err == nil {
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
		if vec, err := e.embed(ctx, query); err == nil {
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

func (e *Engine) embed(ctx context.Context, text string) ([]float32, error) {
	if strings.TrimSpace(e.EmbedModel) == "" {
		return nil, fmt.Errorf("embed model not configured")
	}
	body, _ := json.Marshal(map[string]any{
		"model": e.EmbedModel,
		"input": text,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.EmbedURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("embed status %d", resp.StatusCode)
	}
	var out struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Data) == 0 {
		return nil, fmt.Errorf("empty embedding response")
	}
	return out.Data[0].Embedding, nil
}

func (e *Engine) rerank(ctx context.Context, query string, claims []Claim) ([]Claim, error) {
	if strings.TrimSpace(e.RerankModel) == "" {
		return nil, fmt.Errorf("rerank model not configured")
	}
	docs := make([]string, len(claims))
	for i, c := range claims {
		docs[i] = c.Statement
	}
	body, _ := json.Marshal(map[string]any{
		"model":     e.RerankModel,
		"query":     query,
		"documents": docs,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.RerankURL+"/rerank", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("rerank status %d", resp.StatusCode)
	}
	var out struct {
		Results []struct {
			Index          int     `json:"index"`
			RelevanceScore float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Results) == 0 {
		return claims, nil
	}
	scored := make([]Claim, 0, len(out.Results))
	for _, r := range out.Results {
		if r.Index >= 0 && r.Index < len(claims) {
			c := claims[r.Index]
			c.Score = r.RelevanceScore
			scored = append(scored, c)
		}
	}
	sort.Slice(scored, func(i, j int) bool { return scored[i].Score > scored[j].Score })
	return scored, nil
}
