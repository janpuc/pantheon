package tui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/usage"
)

func TestTUIStreamingDeltasSpeedAndOverlays(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	m := NewModel(NewClient(srv.URL, "tok"), "demo")

	// 1. Resize to narrow and wide terminals cleanly.
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	m = updated.(Model)
	if v := m.View(); !strings.Contains(v, "Stream") || !strings.Contains(v, "demo") {
		t.Fatalf("narrow view missing expected chrome: %s", v)
	}
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 160, Height: 50})
	m = updated.(Model)

	// 2. Load status with quotas and rolling speed, check Pi footer.
	resetAt := time.Now().UTC().Add(2*time.Hour + 14*time.Minute)
	updated, _ = m.Update(statusMsg{status: &StatusPayload{
		Version:         "v0.7.0",
		ForegroundModel: "sub/agy/gemini-4-neon",
		InboxOpenCount:  2,
		ActiveRuns:      1,
		Tanks: []EnrichedTank{
			{
				Tank: brain.Tank{
					ID:           "sub-agy-neon",
					LogicalModel: "sub/agy/gemini-4-neon",
					CostTier:     "included",
					RemainingPct: 82,
					ResetAt:      &resetAt,
					Enabled:      true,
				},
				Pool:         "google",
				Windows:      []usage.QuotaWindow{{Label: "5h", RemainingPct: 82, ResetAt: &resetAt}},
				AvgTokPerSec: 68.4,
			},
		},
		Quotas: []usage.PlanQuota{
			{
				Pool:                  "google",
				Label:                 "Google AI Ultra",
				Plan:                  "ultra",
				Status:                usage.StatusOK,
				EffectiveRemainingPct: 82,
				Windows:               []usage.QuotaWindow{{Label: "5h", RemainingPct: 82, UsedPct: 18, ResetAt: &resetAt, ModelScope: "gemini"}},
			},
		},
	}})
	m = updated.(Model)
	v := m.View()
	if !strings.Contains(v, "gemini-4-neon [included]") || !strings.Contains(v, "2 waiting") || !strings.Contains(v, "1 running") || !strings.Contains(v, "brain demo") || !strings.Contains(v, "▰") || !strings.Contains(v, "ctx ") {
		t.Fatalf("2-line pi-footer missing expected fields: %s", v)
	}

	// 3. Stream deltas + tool call + done speed metrics.
	m.streaming = true
	m.streamStart = time.Now().Add(-1500 * time.Millisecond)
	m.items = append(m.items, ChatItem{Role: "assistant", Model: "sub/agy/gemini-4-neon", Streaming: true})

	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:    "tool_start",
		ToolName: "execute_code",
		ToolArgs: `{"code":"return llm.query('bulk','hi');"}`,
	}})
	m = updated.(Model)
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:      "tool_result",
		ToolName:   "execute_code",
		ToolResult: `{"result":42}`,
	}})
	m = updated.(Model)
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event:        "delta",
		Text:         "Hello **Pantheon**",
		TTFTMs:       380,
		TokPerSec:    68.4,
		ApproxTokens: 20,
	}})
	m = updated.(Model)
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{
		Event: "done",
		Final: &engine.TurnResult{
			Model:        "sub/agy/gemini-4-neon",
			Text:         "Hello **Pantheon**",
			InputTokens:  100,
			OutputTokens: 50,
			TTFTMs:       380,
			DurationMs:   1200,
			TokensPerSec: 68.4,
			ToolTraces: []engine.ToolTrace{{
				Name:       "execute_code",
				Arguments:  json.RawMessage(`{"code":"return llm.query('bulk','hi');"}`),
				Output:     `{"result":42}`,
				DurationMs: 12,
			}},
		},
	}})
	m = updated.(Model)
	if m.streaming || m.lastTokSec != 68.4 || m.lastTTFTMs != 380 {
		t.Fatalf("expected finished stream with 68.4 tok/s and 380ms TTFT, got streaming=%v tok/s=%v ttft=%v", m.streaming, m.lastTokSec, m.lastTTFTMs)
	}
	v = m.View()
	if !strings.Contains(v, "68.4 tok/s") || !strings.Contains(v, "RLM x1") {
		t.Fatalf("expected tok/s and RLM badge in rendered stream: %s", v)
	}

	// 4. Ctrl+O toggles tool block expand/collapse.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	if !m.toolsExpanded {
		t.Fatal("expected Ctrl+O to expand tool blocks")
	}

	// 5. Switch views via Alt+2 (Inbox) and Alt+3 (Projects).
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}, Alt: true})
	m = updated.(Model)
	if m.activeTab != TabInbox {
		t.Fatalf("expected TabInbox, got %v", m.activeTab)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}, Alt: true})
	m = updated.(Model)
	if m.activeTab != TabProjects {
		t.Fatalf("expected TabProjects, got %v", m.activeTab)
	}

	// 6. Open Ctrl+K picker and filter for "neon", then Esc closes it.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	m = updated.(Model)
	if !m.palette.Open {
		t.Fatal("expected Ctrl+K to open palette")
	}
	m.palette.Query = "neon"
	if got := m.palette.Filtered(); len(got) != 1 || got[0].Payload != "sub/agy/gemini-4-neon" {
		t.Fatalf("unexpected palette filter results: %+v", got)
	}
	if pv := m.View(); !strings.Contains(pv, "68.4 tok/s") {
		t.Fatalf("expected rolling speed in Ctrl+K picker: %s", pv)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.palette.Open {
		t.Fatal("expected Esc to close palette")
	}

	// 7. Open /usage overlay and verify Google AI Ultra multi-window bars.
	m.usageOpen = true
	if uv := m.View(); !strings.Contains(uv, "Google AI Ultra") || !strings.Contains(uv, "82.0% left") {
		t.Fatalf("expected /usage overlay quota bars: %s", uv)
	}

	// 8. Verify Esc cancels an active stream instead of exiting.
	cancelled := false
	_, cancel := context.WithCancel(context.Background())
	m.usageOpen = false
	m.streaming = true
	m.streamCancel = func() { cancelled = true; cancel() }
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if !cancelled || m.streaming {
		t.Fatal("expected Esc to cancel active stream")
	}

	// 9. Zero waiting/running badges and >30m stale quota gauge hide cleanly.
	oldOK := time.Now().UTC().Add(-45 * time.Minute)
	m.status.InboxOpenCount = 0
	m.status.ActiveRuns = 0
	m.status.Quotas[0].LastOKAt = &oldOK
	m.status.Quotas[0].Stale = true
	zeroView := m.View()
	if strings.Contains(zeroView, "waiting") || strings.Contains(zeroView, "running") {
		t.Fatalf("expected waiting/running badges hidden at 0: %s", zeroView)
	}
	if strings.Contains(zeroView, "5h ") {
		t.Fatalf("expected >30m stale quota gauge hidden: %s", zeroView)
	}
}

func TestStreamChatSSEClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: start\ndata: {\"model\":\"gemini/gemini-4-neon\",\"engine\":\"api\"}\n\n"))
		_, _ = w.Write([]byte("event: delta\ndata: {\"text\":\"Hi \",\"ttft_ms\":120,\"tok_per_sec\":42.5}\n\n"))
		_, _ = w.Write([]byte("event: delta\ndata: {\"text\":\"there\",\"ttft_ms\":120,\"tok_per_sec\":55.0}\n\n"))
		_, _ = w.Write([]byte("event: done\ndata: {\"model\":\"gemini/gemini-4-neon\",\"text\":\"Hi there\",\"output_tokens\":2,\"ttft_ms\":120,\"tokens_per_sec\":55.0}\n\n"))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	ch := c.StreamChat(context.Background(), "", "hello", "", false)
	var deltas strings.Builder
	var gotDone *engine.TurnResult
	for chunk := range ch {
		if chunk.Event == "delta" {
			deltas.WriteString(chunk.Text)
		}
		if chunk.Event == "done" {
			gotDone = chunk.Final
		}
	}
	if deltas.String() != "Hi there" || gotDone == nil || gotDone.TokensPerSec != 55.0 {
		t.Fatalf("unexpected SSE stream client result: deltas=%q done=%+v", deltas.String(), gotDone)
	}
}
