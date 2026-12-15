package tui

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/janpuc/pantheon/internal/engine"
)

func TestZeroRebuildHairlineBeamTicks(t *testing.T) {
	m := NewModel(nil, "pantheon")
	m.width, m.height, m.ready = 120, 40, true

	// 1. Empty Sovereign Basilica canvas MUST rebuild on ticks to animate the Oculus beam.
	if !m.needsViewportTickRebuild() {
		t.Fatal("expected empty canvas to require viewport rebuild on tick")
	}

	// 2. Streaming prose tokens: viewport content does NOT depend on animFrame, so tick skips rebuild!
	m.items = []ChatItem{
		{Role: "user", Text: "hello"},
		{Role: "assistant", Text: "streaming response text", Streaming: true},
	}
	m.streaming = true
	if m.needsViewportTickRebuild() {
		t.Fatal("expected prose-streaming tick to skip viewport rebuild (zero-rebuild hairline beam)")
	}
	// Verify tickMsg still advances animFrame without touching streamDocLines.
	m.streamDocLines = []string{"sentinel-untouched"}
	next, _ := m.Update(tickMsg{gen: m.tickGen, at: time.Now()})
	m = next.(Model)
	if m.animFrame != 1 {
		t.Fatalf("expected animFrame to advance to 1, got %d", m.animFrame)
	}
	if len(m.streamDocLines) != 1 || m.streamDocLines[0] != "sentinel-untouched" {
		t.Fatalf("expected tickMsg to skip refreshViewportContent during prose streaming, got %v", m.streamDocLines)
	}

	// 3. Active live thinking phase (no text/tools yet) MUST rebuild to spin the thinking arc.
	m.items[1] = ChatItem{Role: "assistant", Thinking: "reasoning...", Streaming: true}
	if !m.needsViewportTickRebuild() {
		t.Fatal("expected live thinking phase to require viewport rebuild on tick")
	}

	// 4. In-flight streaming tool trace MUST rebuild to animate tool spinner + elapsed timer.
	m.items[1] = ChatItem{
		Role: "assistant", Streaming: true,
		ToolTraces: []engine.ToolTrace{{Name: "execute_code", Output: ""}},
	}
	if !m.needsViewportTickRebuild() {
		t.Fatal("expected in-flight live tool trace to require viewport rebuild on tick")
	}

	// 5. Completed tool trace + prose streaming does NOT need tick rebuild.
	m.items[1].ToolTraces[0].Output = "ok"
	m.items[1].ToolTraces[0].DurationMs = 12
	m.items[1].Text = "done"
	if m.needsViewportTickRebuild() {
		t.Fatal("expected completed tool + prose streaming to skip viewport rebuild on tick")
	}

	// 6. Running local ! command MUST rebuild to update running spinner/elapsed.
	m.streaming, m.localCmdRunning = false, true
	if !m.needsViewportTickRebuild() {
		t.Fatal("expected running local command to require viewport rebuild on tick")
	}
}

func TestStreamItemCacheMatchesUncached(t *testing.T) {
	theme := DefaultTheme()
	items := buildBenchmarkTranscript(5)
	// Clear wall-clock timestamps on the live tail so elapsed-time formatting is deterministic under -race.
	items[len(items)-1].StartedAt = time.Time{}
	items[len(items)-1].ToolStarts = nil
	uncachedDoc, uncachedZones, uncachedTurns := RenderStreamDocument(theme, items, StreamRenderOptions{
		Width: 100, Project: "pantheon", SpinnerView: OculusArcSpinner(2),
	})
	cache := newStreamItemCache()
	// First call warms cache, second call hits cache for all 10 historical items.
	_, _, _ = RenderStreamDocument(theme, items, StreamRenderOptions{
		Width: 100, Project: "pantheon", SpinnerView: OculusArcSpinner(1), Cache: cache,
	})
	cachedDoc, cachedZones, cachedTurns := RenderStreamDocument(theme, items, StreamRenderOptions{
		Width: 100, Project: "pantheon", SpinnerView: OculusArcSpinner(2), Cache: cache,
	})
	if cachedDoc != uncachedDoc {
		t.Fatal("cached stream render diverged from uncached render")
	}
	if len(cachedZones) != len(uncachedZones) || len(cachedTurns) != len(uncachedTurns) {
		t.Fatalf("zones/turns mismatch: cached=(%d,%d) uncached=(%d,%d)", len(cachedZones), len(cachedTurns), len(uncachedZones), len(uncachedTurns))
	}
}

func buildBenchmarkTranscript(turns int) []ChatItem {
	items := make([]ChatItem, 0, turns*2+2)
	for i := 0; i < turns; i++ {
		items = append(items, ChatItem{
			Role:      "user",
			ProjectID: "pantheon",
			Text:      fmt.Sprintf("Inspect cluster pod rollout #%d and summarize key changes in `internal/tui/stream.go`.", i+1),
		})
		items = append(items, ChatItem{
			Role:            "assistant",
			WorkRole:        "chat",
			Model:           "sub/agy/gemini-4-neon",
			Thinking:        fmt.Sprintf("Reviewing rollout #%d metrics and diff lines carefully before replying.", i+1),
			ThinkDurationMs: 420,
			RecalledClaims:  []string{"Cluster uses Flux GitOps with OCI HelmReleases."},
			ToolTraces: []engine.ToolTrace{
				{
					Name:       "execute_code",
					Arguments:  json.RawMessage(`{"code":"local.readFile('internal/tui/stream.go')"}`),
					Output:     `{"ok":true}`,
					DurationMs: 18,
				},
			},
			Text: fmt.Sprintf("## Rollout %d Summary\n\nAll pods are **healthy** and serving `HTTP 200`.\n\n- Replica set updated cleanly\n- Zero error-rate regression\n\n```go\nfunc rolloutStatus(id int) string {\n\treturn fmt.Sprintf(\"rollout-%%d-ok\", id)\n}\n```", i+1),
		})
	}
	// Active streaming tail turn (never cached; simulates live token streaming + ticking).
	items = append(items, ChatItem{
		Role:      "user",
		ProjectID: "pantheon",
		Text:      "Now verify the live tail and stream the final status.",
	})
	items = append(items, ChatItem{
		Role:      "assistant",
		WorkRole:  "chat",
		Model:     "sub/agy/gemini-4-neon",
		Streaming: true,
		StartedAt: time.Now().Add(-800 * time.Millisecond),
		ToolTraces: []engine.ToolTrace{
			{Name: "execute_code", Arguments: json.RawMessage(`{"code":"local.exec('go test ./internal/tui/...')"}`), Output: ""},
		},
		ToolStarts: []time.Time{time.Now().Add(-300 * time.Millisecond)},
		Text:       "Streaming live verification output for the latest rollout",
	})
	return items
}

func BenchmarkRenderStreamUncached(b *testing.B) {
	theme := DefaultTheme()
	items := buildBenchmarkTranscript(30)
	opts := StreamRenderOptions{Width: 120, Project: "pantheon", SpinnerView: OculusArcSpinner(0)}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		opts.SpinnerView = OculusArcSpinner(i)
		_, _, _ = RenderStreamDocument(theme, items, opts)
	}
}

func BenchmarkRenderStreamCached(b *testing.B) {
	theme := DefaultTheme()
	items := buildBenchmarkTranscript(30)
	cache := newStreamItemCache()
	opts := StreamRenderOptions{Width: 120, Project: "pantheon", SpinnerView: OculusArcSpinner(0), Cache: cache}
	// Warm the cache on the completed 30 historical turns.
	_, _, _ = RenderStreamDocument(theme, items, opts)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		opts.SpinnerView = OculusArcSpinner(i)
		_, _, _ = RenderStreamDocument(theme, items, opts)
	}
}
