package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/spotlight"
)

// fakeCredential builds a token-shaped string at runtime so no literal secret lives in the
// repository. The value is obviously fake and only needs to match the redaction rules.
func fakeCredential() string {
	return strings.Join([]string{"ghp", strings.Repeat("fake", 6)}, "_")
}

// fakeBearer builds a bearer header line at runtime for the same reason.
func fakeBearer() string {
	return strings.Join([]string{"Authorization", ": ", "Bearer ", strings.Repeat("fakebearer", 3)}, "")
}

func TestSpotScorerDefaultsToLocal(t *testing.T) {
	cfg := config.Config{ServerURL: "https://app.example.test", Token: "fake-token"}
	scorer := spotScorer(cfg, false, false)
	if _, ok := scorer.(spotlight.LexicalScorer); !ok {
		t.Fatalf("default spot scorer must be local lexical, got %T", scorer)
	}
}

func TestSpotScorerRemoteOptIn(t *testing.T) {
	cfg := config.Config{ServerURL: "https://app.example.test", Token: "fake-token"}
	scorer := spotScorer(cfg, false, true)
	chain, ok := scorer.(*spotlight.ChainScorer)
	if !ok {
		t.Fatalf("--remote must select the remote chain, got %T", scorer)
	}
	if _, ok := chain.Scorers[0].(*remoteSpotlightScorer); !ok {
		t.Fatalf("remote chain must try the server first, got %T", chain.Scorers[0])
	}
	if _, ok := chain.Scorers[len(chain.Scorers)-1].(spotlight.LexicalScorer); !ok {
		t.Fatalf("remote chain must keep a local fallback, got %T", chain.Scorers[len(chain.Scorers)-1])
	}
	// --local still wins so an explicit local request never uploads file contents.
	if _, ok := spotScorer(cfg, true, true).(spotlight.LexicalScorer); !ok {
		t.Fatal("--local must override --remote")
	}
	// No server or no token means there is nowhere to upload, so stay local.
	if _, ok := spotScorer(config.Config{}, false, true).(spotlight.LexicalScorer); !ok {
		t.Fatal("--remote without a server must stay local")
	}
}

func TestRemoteSpotlightScorerRedactsItemsAndQuery(t *testing.T) {
	secret := fakeCredential()
	bearer := fakeBearer()
	var got spotlight.ScoreRequest
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/v1/spotlight/score" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		scores := make([]float64, len(got.Items))
		_ = json.NewEncoder(w).Encode(spotlight.ScoreResult{Scores: scores, Backend: "remote-stub"})
	}))
	defer srv.Close()

	scorer := &remoteSpotlightScorer{baseURL: srv.URL, token: "fake-token"}
	req := spotlight.ScoreRequest{
		Query:  "why does token=" + secret + " fail during upload?",
		Items:  []string{"plain config line", "upload header " + secret, bearer},
		Source: "app.log",
		State:  spotlight.State{Task: "token " + secret, Intent: "trace " + secret},
	}
	if _, err := scorer.Score(context.Background(), req); err != nil {
		t.Fatalf("remote score failed: %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected exactly one remote call, got %d", calls)
	}
	if strings.Contains(got.Query, secret) {
		t.Fatalf("query reached the server unredacted: %q", got.Query)
	}
	if len(got.Items) != len(req.Items) {
		t.Fatalf("redaction must not change the item count, got %d want %d", len(got.Items), len(req.Items))
	}
	for _, item := range got.Items {
		if strings.Contains(item, secret) || strings.Contains(item, "fakebearer") {
			t.Fatalf("item reached the server unredacted: %q", item)
		}
	}
	if got.Items[0] != "plain config line" {
		t.Fatalf("clean items must pass through unchanged, got %q", got.Items[0])
	}
	if strings.Contains(got.State.Task, secret) || strings.Contains(got.State.Intent, secret) {
		t.Fatalf("state reached the server unredacted: %+v", got.State)
	}
}
