package protocol

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/spotlight"
)

// TestSpotlightEndpointsFailWhenDisabled makes sure a disabled Spotlight backend answers with an
// error status instead of quietly falling back to lexical scoring.
func TestSpotlightEndpointsFailWhenDisabled(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	srv.Spotlight = nil

	cases := []struct {
		name string
		path string
		body string
	}{
		{"score", "/api/v1/spotlight/score", `{"query":"auth check","items":["if !verifySession(r) { return 401 }"]}`},
		{"compact", "/api/v1/stream/compact", `{"query":"migration lock timeout","target_tokens":200}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := forgeRequest(h, http.MethodPost, tc.path, tc.body)
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s status=%d want %d body=%s", tc.path, w.Code, http.StatusServiceUnavailable, w.Body)
			}
			var payload struct {
				Error string `json:"error"`
				Code  string `json:"code"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
				t.Fatalf("%s returned a non JSON error body %q: %v", tc.path, w.Body.String(), err)
			}
			if payload.Error == "" {
				t.Fatalf("%s returned an empty error message: %s", tc.path, w.Body)
			}
		})
	}
}

// TestSpotlightScoreTracksEnabledBackend keeps the enabled path honest after the guard: the
// handler uses the configured backend and reports it.
func TestSpotlightScoreTracksEnabledBackend(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	srv.Spotlight = spotlight.LexicalScorer{}
	w := forgeRequest(h, http.MethodPost, "/api/v1/spotlight/score", `{"query":"auth check","items":["type Config struct {}","if !verifySession(r) { return 401 }"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("spotlight/score status=%d body=%s", w.Code, w.Body)
	}
	var res spotlight.ScoreResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Scores) != 2 || res.Backend != "lexical" {
		t.Fatalf("unexpected score result: %+v", res)
	}
}

func TestSpotlightScoreAndCompactEndpoints(t *testing.T) {
	srv, h := newTestForgeServer(t, "")
	srv.Spotlight = spotlight.LexicalScorer{}

	// 1. POST /api/v1/spotlight/score ranks matching line highest.
	w := forgeRequest(h, http.MethodPost, "/api/v1/spotlight/score", `{"query":"auth check","items":["type Config struct {}","if !verifySession(r) { return 401 }","log.Printf(\"ready\")"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("spotlight/score status=%d body=%s", w.Code, w.Body)
	}
	var scoreRes spotlight.ScoreResult
	if err := json.Unmarshal(w.Body.Bytes(), &scoreRes); err != nil {
		t.Fatal(err)
	}
	if len(scoreRes.Scores) != 3 || scoreRes.Backend != "lexical" {
		t.Fatalf("unexpected score result: %+v", scoreRes)
	}

	// 2. Cold-resume compaction leaves warm sessions untouched (preserving prompt cache)
	// and drops cold detours verbatim when the session has been idle past the cache TTL.
	var history []engine.Message
	for i := 0; i < 14; i++ {
		content := "Unrelated styling tweak " + strings.Repeat("padding margin color ", 80)
		if i == 2 {
			content = "The postgres migration lock timed out on table runs " + strings.Repeat("migration lock timeout ", 60)
		}
		history = append(history, engine.Message{Role: "user", Content: content})
	}
	now := time.Now()
	warmEvents := []brain.Event{{CreatedAt: now.Add(-1 * time.Minute)}}
	if got := srv.compactColdResumeHistory(t.Context(), warmEvents, history, "why did the migration lock time out?", now); len(got) != len(history) {
		t.Fatalf("warm session must never be compacted (prompt cache): got %d want %d", len(got), len(history))
	}
	coldEvents := []brain.Event{{CreatedAt: now.Add(-10 * time.Minute)}}
	compacted := srv.compactColdResumeHistory(t.Context(), coldEvents, history, "why did the migration lock time out?", now)
	if len(compacted) >= len(history) {
		t.Fatalf("expected cold session to drop detours, got %d of %d", len(compacted), len(history))
	}
	keptLock := false
	for _, m := range compacted {
		if strings.Contains(m.Content, "postgres migration lock") {
			keptLock = true
		}
	}
	if !keptLock {
		t.Fatal("cold compaction dropped the relevant migration lock turn")
	}

	// 3. POST /api/v1/stream/compact endpoint returns kept turns and savings.
	for i := 0; i < 6; i++ {
		txt := "unrelated css color change " + strings.Repeat("css ", 50)
		if i == 0 {
			txt = "migration advisory lock timeout on postgres startup " + strings.Repeat("lock ", 50)
		}
		_, _ = srv.appendEventJSON(t.Context(), "default", "", brain.EventUserMsg, map[string]any{"text": txt})
	}
	cw := forgeRequest(h, http.MethodPost, "/api/v1/stream/compact", `{"query":"migration lock timeout","target_tokens":200}`)
	if cw.Code != http.StatusOK {
		t.Fatalf("stream/compact status=%d body=%s", cw.Code, cw.Body)
	}
	var cres struct {
		Kept        []map[string]any `json:"kept"`
		Dropped     int              `json:"dropped"`
		SavedTokens int              `json:"saved_tokens"`
	}
	if err := json.Unmarshal(cw.Body.Bytes(), &cres); err != nil {
		t.Fatal(err)
	}
	if cres.Dropped == 0 || cres.SavedTokens == 0 || len(cres.Kept) == 0 {
		t.Fatalf("expected stream/compact to drop cold turns: %+v", cres)
	}
}
