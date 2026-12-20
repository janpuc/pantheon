package spotlight

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLexicalScorerFindsPlantedErrorInLog(t *testing.T) {
	lines := make([]string, 0, 250)
	for i := 1; i <= 250; i++ {
		if i == 147 {
			lines = append(lines, "081110 012835 ERROR dfs.DataNode: 10.251.67.4:50010 java.io.IOException: No space left on device")
		} else {
			lines = append(lines, fmt.Sprintf("081110 0125%02d INFO dfs.PacketResponder: block blk_%d terminating normally", i%60, i))
		}
	}
	res, err := (LexicalScorer{}).Score(t.Context(), ScoreRequest{
		Query: "Which datanode ran out of disk space?",
		Items: lines,
	})
	if err != nil {
		t.Fatal(err)
	}
	bestIdx := 0
	for i, sc := range res.Scores {
		if sc > res.Scores[bestIdx] {
			bestIdx = i
		}
	}
	if bestIdx != 146 {
		t.Fatalf("expected planted error at index 146 to rank #1, got index %d (score=%.3f vs %.3f)", bestIdx, res.Scores[bestIdx], res.Scores[146])
	}
}

func TestShapeFoldsColdOutputSpillsAndRecovers(t *testing.T) {
	state := NewShapeState()
	var b strings.Builder
	for i := 1; i <= 180; i++ {
		if i == 92 {
			b.WriteString("FAIL: TestGlobTimeout (20.01s): glob timed out after 20s waiting on future.result\n")
		} else {
			fmt.Fprintf(&b, "ok   github.com/example/pkg/mod%03d\t0.012s\tpassing unit test suite line %d\n", i, i)
		}
	}
	raw := b.String()
	res := Shape(t.Context(), LexicalScorer{}, state, ShapeInput{
		Tool:   "run",
		Source: "go test ./...",
		Text:   raw,
		State:  State{Task: "Fix GLOB_TIMEOUT blocking wall clock", Intent: "find failing glob timeout test"},
	})
	if !res.Shaped {
		t.Fatalf("expected long test log to be shaped, got plain=%d shaped=%d", res.PlainTokens, res.ShapedTokens)
	}
	if res.SavedTokens < minSavedTokens {
		t.Fatalf("expected meaningful savings, got saved=%d", res.SavedTokens)
	}
	if !strings.Contains(res.Text, "FAIL: TestGlobTimeout") {
		t.Fatalf("shaped output lost the planted failure:\n%s", res.Text)
	}
	if !strings.Contains(res.Text, "read_output(id="+fmt.Sprintf("%q", res.SpillID)) {
		t.Fatalf("shaped output missing read_output pointer:\n%s", res.Text)
	}
	recovered, err := state.ReadSpill(res.SpillID, 40, 5)
	if err != nil || !strings.Contains(recovered, "mod040") || !strings.Contains(recovered, "mod044") {
		t.Fatalf("ReadSpill failed: err=%v out=%q", err, recovered)
	}

	// Re-ask detection: an output containing lines hidden earlier passes whole.
	reask := strings.Join(strings.Split(raw, "\n")[30:55], "\n")
	res2 := Shape(t.Context(), LexicalScorer{}, state, ShapeInput{
		Tool: "run", Source: "sed -n 31,55p", Text: reask,
	})
	if res2.Shaped || res2.Text != reask {
		t.Fatalf("re-ask of folded lines should pass whole, shaped=%v", res2.Shaped)
	}
}

func TestShapeReadFileBypassAndRecovery(t *testing.T) {
	state := NewShapeState()
	var lines []string
	for i := 1; i <= 220; i++ {
		if i == 110 {
			lines = append(lines, "func verifyHandoffCode(code string) error { return checkHMAC(code) }")
		} else {
			lines = append(lines, fmt.Sprintf("var fillerLine%03d = \"some boilerplate configuration entry %d\"", i, i))
		}
	}
	raw := strings.Join(lines, "\n")

	// Instruction docs are never folded.
	inst := Shape(t.Context(), LexicalScorer{}, state, ShapeInput{
		Tool: "read_file", Path: "AGENTS.md", FirstLine: 1, Text: raw,
	})
	if inst.Shaped {
		t.Fatal("instruction docs must pass whole")
	}

	// Unbounded read of a normal code file folds cold lines and keeps verifyHandoffCode.
	state2 := NewShapeState()
	shaped := Shape(t.Context(), LexicalScorer{}, state2, ShapeInput{
		Tool: "read_file", Path: "internal/auth/handoff.go", FirstLine: 1, Text: raw,
		State: State{Intent: "where does verifyHandoffCode check HMAC"},
	})
	if !shaped.Shaped || !strings.Contains(shaped.Text, "verifyHandoffCode") || !strings.Contains(shaped.Text, `read_file("internal/auth/handoff.go"`) {
		t.Fatalf("expected shaped read_file keeping target and read_file marker, got shaped=%v:\n%s", shaped.Shaped, shaped.Text)
	}

	// Explicit bounded read overlapping folded range passes whole.
	rec := Shape(t.Context(), LexicalScorer{}, state2, ShapeInput{
		Tool: "read_file", Path: "internal/auth/handoff.go", BoundedRead: true, FirstLine: 20, Text: strings.Join(lines[19:60], "\n"),
	})
	if rec.Shaped {
		t.Fatal("bounded read recovering folded lines must pass whole")
	}
}

func TestShapeCollapsesAlreadySeenRuns(t *testing.T) {
	state := NewShapeState()
	var block []string
	for i := 1; i <= 30; i++ {
		block = append(block, fmt.Sprintf("constant repeated context line number %02d with plenty of text to pass the witness check", i))
	}
	first := strings.Join(block, "\n")
	// Record initial exposure.
	Shape(t.Context(), LexicalScorer{}, state, ShapeInput{Tool: "run", Text: first})
	// Second output repeats the same 30 lines plus one fresh line.
	second := first + "\nbrand new error line: database connection reset by peer"
	res := Shape(t.Context(), LexicalScorer{}, state, ShapeInput{Tool: "run", Text: second})
	if !res.Shaped || res.SeenCollapsed < 20 || !strings.Contains(res.Text, "already shown earlier") || !strings.Contains(res.Text, "database connection reset") {
		t.Fatalf("expected already-seen lines collapsed while preserving new line, got shaped=%v seen=%d:\n%s", res.Shaped, res.SeenCollapsed, res.Text)
	}
}

// TestShapeKeepsOriginalLineNumbersThroughSeenCollapse covers the case where earlier seen lines
// are collapsed before folding. The fold marker must still name the original source lines.
func TestShapeKeepsOriginalLineNumbersThroughSeenCollapse(t *testing.T) {
	state := NewShapeState()
	seen := make([]string, 0, 40)
	for i := 1; i <= 40; i++ {
		seen = append(seen, fmt.Sprintf("repeated context line %02d with enough text to pass the witness check", i))
	}
	// Record the exposure of the first run so the next output collapses it.
	Shape(t.Context(), LexicalScorer{}, state, ShapeInput{Tool: "run", Text: strings.Join(seen, "\n")})

	var lines []string
	lines = append(lines, seen...)
	for i := 1; i <= 260; i++ {
		lines = append(lines, fmt.Sprintf("fresh output line %03d reporting ordinary background progress", i))
	}
	res := Shape(t.Context(), LexicalScorer{}, state, ShapeInput{
		Tool:   "run",
		Source: "go test ./...",
		Text:   strings.Join(lines, "\n"),
		State:  State{Intent: "find the failing background progress line"},
	})
	if res.SeenCollapsed < 30 {
		t.Fatalf("expected the seen run to collapse, got seen=%d shaped=%v", res.SeenCollapsed, res.Shaped)
	}
	if !res.Shaped {
		t.Fatalf("expected the long tail to fold, got shaped=%v saved=%d", res.Shaped, res.SavedTokens)
	}
	if !strings.Contains(res.Text, "lines 1-40]") {
		t.Fatalf("expected the seen marker to name original lines 1-40:\n%s", res.Text)
	}
	start, end, ok := firstFoldedRange(res.Text)
	if !ok {
		t.Fatalf("expected a fold marker with a line range in shaped output:\n%s", res.Text)
	}
	if start < 41 {
		t.Fatalf("fold marker line range starts at %d, which is inside the collapsed range, want >= 41:\n%s", start, res.Text)
	}
	lastLine := 40 + 260
	if start > lastLine || end < start {
		t.Fatalf("fold marker range %d-%d is outside the original line space 1-%d:\n%s", start, end, lastLine, res.Text)
	}
}

// firstFoldedRange returns the line range printed by the last spotlight fold marker, skipping
// the seen-collapse marker because it has no recoverable range.
func firstFoldedRange(text string) (int, int, bool) {
	matches := foldedRangePattern.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return 0, 0, false
	}
	last := matches[len(matches)-1]
	start, err1 := strconv.Atoi(last[1])
	end, err2 := strconv.Atoi(last[2])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return start, end, true
}

var foldedRangePattern = regexp.MustCompile(`\[spotlight: \d+ lines folded, lines (\d+)-(\d+)`)

// TestCompactTurnsSkipsOversizedOlderTurn keeps the budget honest: one huge older turn that no
// longer fits is skipped instead of being force included or ending the selection early.
func TestCompactTurnsSkipsOversizedOlderTurn(t *testing.T) {
	turns := []Turn{
		{Index: 0, Role: "user", Content: "postgres migration lock timeout on startup " + strings.Repeat("lock ", 1600)},
		{Index: 1, Role: "user", Content: "migration lock retry counter reset needed " + strings.Repeat("lock ", 40)},
		{Index: 2, Role: "user", Content: "migration lock telemetry should include the table name " + strings.Repeat("lock ", 40)},
		{Index: 3, Role: "user", Content: "postgres advisory lock retry needs a backoff " + strings.Repeat("lock ", 40)},
		{Index: 4, Role: "user", Content: "migration lock history should mention blocked startups " + strings.Repeat("lock ", 40)},
		{Index: 5, Role: "user", Content: "next step please"},
	}
	const target = 900
	// Pin the numbers the test depends on so a change to the token estimate cannot silently
	// turn this into a test of nothing.
	if got := EstimateTokens(turns[0].Content); got <= target {
		t.Fatalf("oversized turn estimate %d must exceed the %d token budget", got, target)
	}
	for _, turn := range turns[1:5] {
		if got := EstimateTokens(turn.Content); got*3 > target {
			t.Fatalf("turn %d estimate %d is too large for three of them to fit %d", turn.Index, got, target)
		}
	}
	res := CompactTurns(t.Context(), LexicalScorer{}, turns, "why did the migration lock time out?", target, 1)
	if res.Dropped == 0 {
		t.Fatalf("expected the oversized older turn to be dropped, got %+v", res)
	}
	kept := map[int]bool{}
	for _, turn := range res.Kept {
		kept[turn.Index] = true
	}
	if kept[0] {
		t.Fatalf("oversized older turn 0 must be skipped, kept=%v", kept)
	}
	fitted := 0
	for _, idx := range []int{1, 2, 3, 4} {
		if kept[idx] {
			fitted++
		}
	}
	if fitted == 0 {
		t.Fatalf("expected smaller older turns to still fit the budget, kept=%v", kept)
	}
	if !kept[5] {
		t.Fatalf("the most recent turn must always stay, kept=%v", kept)
	}
}

func TestRankPathsSemanticFind(t *testing.T) {
	paths := []string{
		"apps/web/src/routes/about.tsx",
		"apps/auth/handoff.go",
		"lib/stencilkit/identity/codes.go",
		"apps/auth/callback_test.go",
		"docs/readme.md",
	}
	got, backend, err := RankPaths(t.Context(), LexicalScorer{}, "where does handoff verify codes?", paths, 3)
	if err != nil || backend != "lexical" || len(got) != 3 {
		t.Fatalf("RankPaths = %+v, backend=%q, err=%v", got, backend, err)
	}
	if got[0].Text != "apps/auth/handoff.go" && got[0].Text != "lib/stencilkit/identity/codes.go" {
		t.Fatalf("expected handoff.go or codes.go first, got %+v", got)
	}
}

func TestCompactTurnsVerbatimOrder(t *testing.T) {
	turns := []Turn{
		{Index: 0, Role: "user", Content: "The postgres migration lock timed out on table runs after 30s " + strings.Repeat("details ", 40)},
		{Index: 1, Role: "user", Content: "Can we change the button padding to 12px on mobile CSS " + strings.Repeat("style ", 40)},
		{Index: 2, Role: "user", Content: "Also update the favicon color to cyan in index.html " + strings.Repeat("icon ", 40)},
		{Index: 3, Role: "user", Content: "Advisory lock pg_advisory_lock in migration 004 blocked concurrent startup " + strings.Repeat("lock ", 40)},
		{Index: 4, Role: "user", Content: "Latest turn stays always"},
	}
	res := CompactTurns(t.Context(), LexicalScorer{}, turns, "why did the migration lock time out?", 160, 1)
	if res.Dropped == 0 {
		t.Fatalf("expected cold detours to be dropped, got %+v", res)
	}
	hasLock := false
	for i, kt := range res.Kept {
		if i > 0 && kt.Index < res.Kept[i-1].Index {
			t.Fatalf("kept turns out of chronological order: %+v", res.Kept)
		}
		if kt.Index == 0 || kt.Index == 3 {
			hasLock = true
		}
	}
	if !hasLock || res.Kept[len(res.Kept)-1].Index != 4 {
		t.Fatalf("expected migration lock turn and latest turn kept, got %+v", res.Kept)
	}
}

func TestHTTPClientWireProtocolGzipAndBackoff(t *testing.T) {
	var calls atomic.Int32
	var sawGzip atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.URL.Path != "/v1/spotlight" || r.Header.Get("Authorization") != "Bearer tok-123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			sawGzip.Store(true)
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			defer gz.Close()
			body = gz
		}
		var req struct {
			Items     []string          `json:"items"`
			Questions map[string]string `json:"questions"`
		}
		if err := json.NewDecoder(body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if n == 2 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		scores := make([]float64, len(req.Items))
		scores[0] = 0.99
		w.Header().Set("Stencil-Cost-Usd", "0.00012")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"scores":       map[string][]float64{"line": scores},
			"input_tokens": 512,
		})
	}))
	defer srv.Close()

	client := NewHTTPClient(srv.URL, "tok-123", "low", 2*time.Second)
	bigItems := make([]string, 300)
	for i := range bigItems {
		bigItems[i] = strings.Repeat("x", 80)
	}
	res, err := client.Score(t.Context(), ScoreRequest{Query: "find bug", Items: bigItems})
	if err != nil || !sawGzip.Load() || res.InputTokens != 512 || res.CostUSD <= 0 || res.Scores[0] != 0.99 {
		t.Fatalf("unexpected HTTPClient result: res=%+v err=%v gzip=%v", res, err, sawGzip.Load())
	}

	// Second call gets 429 and pauses; third call fails immediately without hitting server.
	if _, err := client.Score(t.Context(), ScoreRequest{Query: "q", Items: []string{"a"}}); err == nil {
		t.Fatal("expected 429 error")
	}
	if _, err := client.Score(t.Context(), ScoreRequest{Query: "q", Items: []string{"a"}}); err == nil {
		t.Fatal("expected paused error")
	}
	if calls.Load() != 2 {
		t.Fatalf("expected backoff to skip 3rd HTTP request, got %d calls", calls.Load())
	}
}

func TestRerankScorerWindowedAndFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Documents []string `json:"documents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		results := make([]map[string]any, len(req.Documents))
		for i, doc := range req.Documents {
			sc := -2.0
			if strings.Contains(doc, "TARGET_NEEDLE") {
				sc = 5.0
			}
			results[i] = map[string]any{"index": i, "relevance_score": sc}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer srv.Close()

	items := make([]string, 80)
	for i := range items {
		items[i] = fmt.Sprintf("ordinary line %d", i)
	}
	items[52] = "critical TARGET_NEEDLE failure here"
	rr := NewRerankScorer(srv.URL+"/v1", "bge-reranker-v2-m3", "", time.Second)
	res, err := rr.Score(t.Context(), ScoreRequest{Query: "find target needle", Items: items})
	if err != nil || !strings.HasPrefix(res.Backend, "rerank:") {
		t.Fatalf("rerank failed: res=%+v err=%v", res, err)
	}
	if res.Scores[52] < 0.9 {
		t.Fatalf("expected needle line 52 near 1.0, got %.3f", res.Scores[52])
	}

	// ChainScorer falls back cleanly to lexical when rerank fails.
	chain := NewScorer(Config{RerankURL: "http://127.0.0.1:1/v1", RerankModel: "down", Timeout: 50 * time.Millisecond})
	fb, err := chain.Score(context.Background(), ScoreRequest{Query: "TARGET_NEEDLE", Items: items})
	if err != nil || fb.Backend != "lexical" || fb.Scores[52] < 0.9 {
		t.Fatalf("expected lexical fallback, got res=%+v err=%v", fb, err)
	}
}
