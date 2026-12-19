//go:build e2e

package brain

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreLifecycleAndReflect(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "test.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	eng := NewEngine(store, "", "")

	// 1. Project lifecycle.
	p := &Project{ID: "todo-demo", Name: "Todo Demo", Stage: StageSpark}
	if err := store.UpsertProject(ctx, p); err != nil {
		t.Fatalf("UpsertProject: %v", err)
	}
	if err := store.UpdateProjectStage(ctx, "todo-demo", StageBuilding, ""); err != nil {
		t.Fatalf("UpdateProjectStage: %v", err)
	}
	gotP, err := store.GetProject(ctx, "todo-demo")
	if err != nil || gotP.Stage != StageBuilding {
		t.Fatalf("GetProject: %+v err=%v", gotP, err)
	}

	// 2. Tasks + dependency edges.
	t1 := &Task{ProjectID: "todo-demo", Title: "Design schema", Status: TaskStatusReady}
	if err := store.CreateTask(ctx, t1); err != nil {
		t.Fatalf("CreateTask t1: %v", err)
	}
	t2 := &Task{ProjectID: "todo-demo", Title: "Build API", Status: TaskStatusReady, DependsOn: []string{t1.ID}}
	if err := store.CreateTask(ctx, t2); err != nil {
		t.Fatalf("CreateTask t2: %v", err)
	}
	ready, err := store.ListReadyTasks(ctx, "todo-demo")
	if err != nil || len(ready) != 1 || ready[0].ID != t1.ID {
		t.Fatalf("expected only t1 ready, got %+v (err=%v)", ready, err)
	}
	t1.Status = TaskStatusDone
	if err := store.UpdateTask(ctx, t1); err != nil {
		t.Fatalf("UpdateTask t1: %v", err)
	}
	ready, err = store.ListReadyTasks(ctx, "todo-demo")
	if err != nil || len(ready) != 1 || ready[0].ID != t2.ID {
		t.Fatalf("expected t2 ready after t1 done, got %+v (err=%v)", ready, err)
	}

	// 3. Retain + Recall claims.
	if err := eng.Retain(ctx, &Claim{
		Scope:      "project:todo-demo",
		Layer:      LayerDecision,
		Statement:  "Use pure Go SQLite driver modernc.org/sqlite for zero CGO builds.",
		Confidence: 0.95,
	}); err != nil {
		t.Fatalf("Retain: %v", err)
	}
	recalled, err := eng.Recall(ctx, "project:todo-demo", "sqlite driver", 5)
	if err != nil || len(recalled) != 1 {
		t.Fatalf("Recall: got %d claims err=%v", len(recalled), err)
	}

	// 4. WAL events + Sleep-Time Compiler Reflect.
	if err := store.AppendEvent(ctx, &Event{
		SessionID: "default",
		ProjectID: "todo-demo",
		Kind:      EventUserMsg,
		Payload:   json.RawMessage(`{"text":"Build a clean Go SQLite todo app"}`),
	}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	cc, err := eng.Reflect(ctx, "todo-demo")
	if err != nil {
		t.Fatalf("Reflect: %v", err)
	}
	if cc.Version != 1 || cc.TokenCount == 0 || cc.TokenCount > 12000 {
		t.Fatalf("unexpected compiled context: version=%d tokens=%d", cc.Version, cc.TokenCount)
	}

	// 5. Artifacts.
	art, err := store.SaveArtifact(ctx, "run-1", "text/plain", []byte("hello world artifact"))
	if err != nil {
		t.Fatalf("SaveArtifact: %v", err)
	}
	_, slice, err := store.ReadArtifact(ctx, art.ID, 6, 5)
	if err != nil || string(slice) != "world" {
		t.Fatalf("ReadArtifact slice: got %q err=%v", string(slice), err)
	}
}

func TestRetainDeduplicatesActiveClaims(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "dedup.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	eng := NewEngine(store, "", "")
	c1 := &Claim{Scope: "project:demo", Layer: LayerExperience, Statement: "Demo verified via go-test (2 files).", Confidence: 0.95}
	if err := eng.Retain(ctx, c1); err != nil {
		t.Fatalf("Retain 1: %v", err)
	}
	c2 := &Claim{Scope: "project:demo", Layer: LayerExperience, Statement: "  demo verified via go-test (2 files). ", Confidence: 0.95}
	if err := eng.Retain(ctx, c2); err != nil {
		t.Fatalf("Retain 2: %v", err)
	}
	if c2.ID != c1.ID {
		t.Fatalf("expected duplicate Retain to reuse ID %q, got %q", c1.ID, c2.ID)
	}
	active, err := store.ListClaims(ctx, "project:demo", true)
	if err != nil || len(active) != 1 {
		t.Fatalf("expected 1 active claim after dedup, got %d (err=%v)", len(active), err)
	}
}

func TestBrainUsesConfiguredEmbedAndRerankModels(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "models.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	var seenEmbedModel, seenRerankModel string
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		model, _ := payload["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/embeddings":
			seenEmbedModel = model
			_, _ = w.Write([]byte(`{"data":[{"embedding":[0.1,0.2,0.3]}]}`))
		case "/rerank":
			seenRerankModel = model
			_, _ = w.Write([]byte(`{"results":[{"index":0,"relevance_score":0.99},{"index":1,"relevance_score":0.5}]}`))
		}
	}))
	defer srv.Close()

	// 1. Without EmbedModel/RerankModel configured, zero HTTP calls are made (clean lexical fallback).
	eng := NewEngine(store, srv.URL, srv.URL)
	if err := eng.Retain(ctx, &Claim{Scope: "global", Layer: LayerDecision, Statement: "Lexical fallback works."}); err != nil {
		t.Fatalf("Retain without model: %v", err)
	}
	if calls != 0 {
		t.Fatalf("expected 0 HTTP calls when EmbedModel/RerankModel unset, got %d", calls)
	}

	// 2. With EmbedModel and RerankModel configured, exact configured models are sent.
	eng.EmbedModel = "custom-embed-v2"
	eng.RerankModel = "custom-rerank-v2"
	if err := eng.Retain(ctx, &Claim{Scope: "global", Layer: LayerDecision, Statement: "Semantic recall uses custom embed model."}); err != nil {
		t.Fatalf("Retain with model: %v", err)
	}
	if _, err := eng.Recall(ctx, "global", "semantic recall", 5); err != nil {
		t.Fatalf("Recall with models: %v", err)
	}
	if seenEmbedModel != "custom-embed-v2" || seenRerankModel != "custom-rerank-v2" {
		t.Fatalf("expected custom embed/rerank models, got embed=%q rerank=%q", seenEmbedModel, seenRerankModel)
	}
}

func TestBrainAuthPrefixesOllamaTEIRerankAndReindex(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "brain-v16.db"), filepath.Join(tmp, "art"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	var seenEmbedAuth, seenRerankAuth string
	var seenInputs []string
	var seenDims int
	var teiFallbackHit bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/embed":
			seenEmbedAuth = r.Header.Get("Authorization")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if s, ok := body["input"].(string); ok {
				seenInputs = append(seenInputs, s)
			}
			if d, ok := body["dimensions"].(float64); ok {
				seenDims = int(d)
			}
			// Ollama /api/embed response format: { "embeddings": [[...]] }
			_ = json.NewEncoder(w).Encode(map[string]any{
				"embeddings": [][]float32{{0.6, 0.8}},
			})
		case "/rerank":
			seenRerankAuth = r.Header.Get("Authorization")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, hasDocs := body["documents"]; hasDocs {
				// Simulate HuggingFace TEI rejecting "documents" with 422 so engine retries with "texts".
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"error":"missing field texts"}`))
				return
			}
			if _, hasTexts := body["texts"]; hasTexts {
				teiFallbackHit = true
				// TEI top-level JSON array response: [{ "index": 1, "score": 0.98 }, { "index": 0, "score": 0.12 }]
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"index": 1, "score": 0.98},
					{"index": 0, "score": 0.12},
				})
				return
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	eng := NewEngine(store, srv.URL+"/api/embed", srv.URL)
	eng.EmbedModel = "test-embed-a"
	eng.EmbedQueryPrefix, eng.EmbedDocumentPrefix = "search_query: ", "search_document: "
	eng.EmbedAPIKey = "embed-secret"
	eng.EmbedDimensions = 256
	eng.RerankModel = "bge-reranker-v2"
	eng.RerankAPIKey = "rerank-secret"

	if err := eng.Retain(ctx, &Claim{Scope: "global", Layer: LayerWorldFact, Statement: "Flux reconciles Kubernetes manifests."}); err != nil {
		t.Fatalf("Retain 1: %v", err)
	}
	if err := eng.Retain(ctx, &Claim{Scope: "global", Layer: LayerWorldFact, Statement: "Restate handles durable workflow timers."}); err != nil {
		t.Fatalf("Retain 2: %v", err)
	}
	recalled, err := eng.Recall(ctx, "global", "workflow timers", 5)
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if seenEmbedAuth != "Bearer embed-secret" || seenRerankAuth != "Bearer rerank-secret" {
		t.Fatalf("expected Bearer auth headers, got embed=%q rerank=%q", seenEmbedAuth, seenRerankAuth)
	}
	if seenDims != 256 {
		t.Fatalf("expected dimensions=256 sent, got %d", seenDims)
	}
	if len(seenInputs) < 3 || !strings.HasPrefix(seenInputs[0], "search_document: ") || !strings.HasPrefix(seenInputs[2], "search_query: ") {
		t.Fatalf("expected nomic asymmetric prefixes (search_document / search_query), got %+v", seenInputs)
	}
	if !teiFallbackHit || len(recalled) < 2 || recalled[0].Score < 0.9 {
		t.Fatalf("expected TEI array rerank fallback to promote top score, tei=%v recalled=%+v", teiFallbackHit, recalled)
	}

	// Verify decodeEmbeddingResponse supports all 3 formats (OpenAI, Ollama /api/embed, Ollama /api/embeddings).
	for _, sample := range []string{
		`{"data":[{"embedding":[0.1,0.2]}]}`,
		`{"embeddings":[[0.3,0.4]]}`,
		`{"embedding":[0.5,0.6]}`,
	} {
		vec, derr := decodeEmbeddingResponse([]byte(sample))
		if derr != nil || len(vec) != 2 {
			t.Fatalf("decodeEmbeddingResponse(%s) failed: vec=%v err=%v", sample, vec, derr)
		}
	}

	// Verify Reindex re-embeds all active claims.
	eng.EmbedModel = "test-embed-b"
	eng.EmbedQueryPrefix, eng.EmbedDocumentPrefix = "", ""
	seenInputs = nil
	res, err := eng.Reindex(ctx, "global")
	if err != nil {
		t.Fatalf("Reindex: %v", err)
	}
	if res.Total != 2 || res.Reindexed != 2 || res.Failed != 0 || res.Model != "test-embed-b" {
		t.Fatalf("unexpected ReindexResult: %+v", res)
	}
	// bge-m3 must remain raw with zero prefix.
	if len(seenInputs) != 2 || strings.HasPrefix(seenInputs[0], "search_document:") {
		t.Fatalf("expected bge-m3 to send raw text without prefix, got %+v", seenInputs)
	}
}

func TestEmbedAndRerankTransientRetryAndGracefulDegradation(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store, err := OpenStore(ctx, DriverSQLite, filepath.Join(tmp, "brain-retry.db"), filepath.Join(tmp, "artifacts"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	var embedHits, rerankHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/embeddings":
			embedHits++
			if embedHits == 1 {
				http.Error(w, "temporary overload", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"embedding": []float64{0.6, 0.8}}},
			})
		case "/rerank":
			rerankHits++
			if rerankHits == 1 {
				http.Error(w, "bad gateway", http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{"index": 0, "relevance_score": 0.91}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	eng := NewEngine(store, srv.URL+"/v1/embeddings", srv.URL)
	eng.EmbedModel = "test-embed-b"
	eng.EmbedQueryPrefix, eng.EmbedDocumentPrefix = "", ""
	eng.RerankModel = "bge-reranker"

	vec, err := eng.embed(ctx, "hello world", false)
	if err != nil || len(vec) != 2 {
		t.Fatalf("expected embed to succeed on retry 2, got vec=%v err=%v hits=%d", vec, err, embedHits)
	}
	if embedHits != 2 {
		t.Fatalf("expected exactly 2 embed attempts, got %d", embedHits)
	}

	claims := []Claim{{ID: "c1", Statement: "Restate durable workflow"}}
	reranked, err := eng.rerank(ctx, "durable workflow", claims)
	if err != nil || len(reranked) != 1 || reranked[0].Score < 0.9 {
		t.Fatalf("expected rerank to succeed on retry 2, got %+v err=%v hits=%d", reranked, err, rerankHits)
	}
	if rerankHits != 2 {
		t.Fatalf("expected exactly 2 rerank attempts, got %d", rerankHits)
	}

	// Now point both at an always-503 server and verify Retain + Recall degrade cleanly to lexical FTS.
	alwaysFail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "still down", http.StatusServiceUnavailable)
	}))
	defer alwaysFail.Close()

	degraded := NewEngine(store, alwaysFail.URL+"/v1/embeddings", alwaysFail.URL)
	if err := degraded.Retain(ctx, &Claim{Scope: "global", Layer: LayerDecision, Statement: "Use lexical fallback when embedder fails"}); err != nil {
		t.Fatalf("Retain should degrade cleanly without failing: %v", err)
	}
	got, err := degraded.Recall(ctx, "global", "lexical fallback", 5)
	if err != nil || len(got) == 0 {
		t.Fatalf("Recall should return lexical hits even when embed/rerank return 503, got=%+v err=%v", got, err)
	}
}
