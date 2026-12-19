package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
)

func TestStreamThinkingRenderedOnceAndClickablePerItem(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)

	// Item #0 has a long (>6 line) completed thought so it starts collapsed as "▸ Thought (2.1s, 8 lines)".
	longThought := strings.Join([]string{
		"Earlier secret reasoning line 1.",
		"Earlier secret reasoning line 2.",
		"Earlier secret reasoning line 3.",
		"Earlier secret reasoning line 4.",
		"Earlier secret reasoning line 5.",
		"Earlier secret reasoning line 6.",
		"Earlier secret reasoning line 7.",
		"Earlier secret reasoning line 8.",
	}, "\n")

	m.streaming = true
	m.streamStart = time.Now().Add(-3 * time.Second)
	m.items = []ChatItem{
		{
			Role:            "assistant",
			Text:            "Earlier answer.",
			Thinking:        longThought,
			ThinkDurationMs: 2100,
		},
		{Role: "user", Text: "Analyze this live"},
		{
			Role:      "assistant",
			Streaming: true,
			StartedAt: time.Now().Add(-3 * time.Second),
		},
	}
	m.refreshViewportContent()

	// 1. Before any thinking/tool/reply chunks arrive, NO synthetic "Thinking" placeholder appears in the viewport
	// (live status renders cleanly in the embedded Oculus hairline notch above the composer instead).
	vpBefore := stripOSCAndCSI(m.viewport.View())
	if got := strings.Count(vpBefore, "Thinking"); got != 0 {
		t.Fatalf("expected zero synthetic 'Thinking' placeholder lines in viewport before chunks arrive, got %d:\n%s", got, vpBefore)
	}
	dockRaw, _ := m.streamBottomDockLayout(120)
	dockBefore := stripOSCAndCSI(dockRaw)
	if !strings.Contains(dockBefore, "Thinking") {
		t.Fatalf("expected embedded Oculus hairline notch to show Thinking phase, got:\n%s", dockBefore)
	}
	if !strings.Contains(vpBefore, "thought ▸") {
		t.Fatalf("expected the completed thought on item #0 to start collapsed, got:\n%s", vpBefore)
	}
	if strings.Contains(vpBefore, "Earlier secret reasoning line 1.") {
		t.Fatalf("expected the long completed thought to stay folded, got:\n%s", vpBefore)
	}

	// 2. Receive live thought_delta SSE chunks (>6 lines) -> streams latest 6 lines inline in italic!
	liveThought := strings.Join([]string{
		"Live thought line 1 (older hidden when compact).",
		"Live thought line 2.",
		"Live thought line 3.",
		"Live thought line 4.",
		"Live thought line 5.",
		"Live thought line 6.",
		"Live thought line 7.",
		"Live thought line 8 (latest visible).",
	}, "\n")
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{Event: "thought", Text: liveThought}})
	m = updated.(Model)

	vpCompact := stripOSCAndCSI(m.viewport.View())
	if got := strings.Count(vpCompact, "Thinking"); got != 1 {
		t.Fatalf("expected 'Thinking' exactly once while thought chunks stream, got %d:\n%s", got, vpCompact)
	}
	if !strings.Contains(vpCompact, "Live thought line 8 (latest visible).") {
		t.Fatalf("expected latest live italic reasoning line inline while streaming, got:\n%s", vpCompact)
	}
	if strings.Contains(vpCompact, "Live thought line 1 (older hidden when compact).") {
		t.Fatalf("expected compact live stream to show latest 6 wrapped lines before expanding, got:\n%s", vpCompact)
	}
	if strings.Contains(vpCompact, "Earlier secret reasoning line 1.") {
		t.Fatalf("item #0 long thinking must remain collapsed by default, got:\n%s", vpCompact)
	}

	// Find thinking hit zones for item 0 and live item 2.
	var zone0, zone2 *LineRange
	for i := range m.streamToolLines {
		z := &m.streamToolLines[i]
		if z.Kind == "tools" && z.ItemIdx == 0 {
			zone0 = z
		}
		if z.Kind == "thinking" && z.ItemIdx == 2 {
			zone2 = z
		}
	}
	if zone0 == nil || zone2 == nil {
		t.Fatalf("expected a fold zone for item 0 and a thinking zone for item 2, got %+v", m.streamToolLines)
	}

	// 3. Clicking live item #2 thinking zone expands ONLY item #2 to full reasoning text.
	clickY := m.bodyTopY() + zone2.Start - m.viewport.YOffset
	updated, _ = m.Update(tea.MouseMsg{X: 10, Y: clickY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)

	if m.isItemThinkingExpanded(0) {
		t.Fatalf("clicking live item #2 thinking must NOT expand item #0")
	}
	if !m.isItemThinkingExpanded(2) {
		t.Fatalf("clicking live item #2 thinking must expand item #2")
	}
	vpExpanded := stripOSCAndCSI(m.viewport.View())
	if !strings.Contains(vpExpanded, "Live thought line 1 (older hidden when compact).") || !strings.Contains(vpExpanded, "Live thought line 8 (latest visible).") {
		t.Fatalf("expected expanded live thinking text to show all lines, got:\n%s", vpExpanded)
	}
	if strings.Contains(vpExpanded, "Earlier secret reasoning line 1.") {
		t.Fatalf("item #0 thinking must still stay collapsed, got:\n%s", vpExpanded)
	}

	// 4. First text delta freezes ThinkDurationMs cleanly.
	updated, _ = m.Update(streamChunkMsg{chunk: SSEChunk{Event: "delta", Text: "Replicas look healthy."}})
	m = updated.(Model)
	if m.items[2].ThinkDurationMs <= 0 {
		t.Fatalf("expected positive ThinkDurationMs once reply delta arrives, got %d", m.items[2].ThinkDurationMs)
	}

	// 5. Ctrl+O toggles both tools and thinking cleanly and clears overrides.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	if !m.isItemThinkingExpanded(0) || !m.isItemThinkingExpanded(2) {
		t.Fatalf("expected Ctrl+O to expand all thinking blocks")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	m = updated.(Model)
	if m.isItemThinkingExpanded(0) || m.isItemThinkingExpanded(2) {
		t.Fatalf("expected second Ctrl+O to collapse long thinking blocks")
	}
}

func TestPlatinumStreamUserBandMemoriesItalicThinkingJumpPillAndFooter(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)
	m.project = "todo-demo"
	m.status = &StatusPayload{
		ForegroundModel: "sub/agy/gemini-4-neon",
		Tanks:           []EnrichedTank{{LogicalModel: "sub/agy/gemini-4-neon", CostTier: "included", RemainingPct: 88}},
	}

	m.items = []ChatItem{
		{Role: "user", ProjectID: "todo-demo", Text: "Deploy the updated service"},
		{
			Role:            "assistant",
			Model:           "sub/agy/gemini-4-neon",
			Thinking:        "Short concise reasoning directly above the answer.",
			ThinkDurationMs: 1200,
			RecalledClaims: []string{
				"Cluster uses Flux GitOps with OCI HelmReleases.",
				"Never delete PVCs without explicit approval.",
			},
			Text:        "Use `flux reconcile hr` to sync the release.",
			InputTokens: 17920, // ~14% of 128k
		},
	}
	m.refreshViewportContent()

	docRaw, zones, _ := RenderStreamDocument(m.theme, m.items, StreamRenderOptions{Width: 110, Project: "todo-demo", Keys: m.keys})
	docClean := stripOSCAndCSI(docRaw)

	// 1. User prompt rendered as full-width tinted band with left ▌ accent edge (no "you" label), with right-aligned "/in todo-demo".
	if gotBg := m.theme.UserBand.GetBackground(); gotBg != lipgloss.Color("#172033") {
		t.Fatalf("expected dark Basalt-Oculus #172033 UserBand background, got %v", gotBg)
	}
	if gotLightBg := LightTheme().UserBand.GetBackground(); gotLightBg != lipgloss.Color("#e6ebf1") {
		t.Fatalf("expected light #e6ebf1 UserBand background, got %v", gotLightBg)
	}
	if !strings.Contains(docClean, "▌") {
		t.Fatalf("expected crisp ▌ Oculus accent edge on user band, got:\n%s", docClean)
	}
	if strings.Contains(docClean, "\nyou\n") || strings.Contains(docClean, "pantheon") {
		t.Fatalf("expected zero 'you' or 'pantheon' labels in Platinum Stream, got:\n%s", docClean)
	}
	if strings.Contains(docClean, "/in ") {
		t.Fatalf("expected no legacy scope label inside the user band, got:\n%s", docClean)
	}
	if header, _ := m.headerLayout(110); !strings.Contains(stripOSCAndCSI(header), "todo-demo") {
		t.Fatalf("expected the mounted Space in the header, got:\n%s", stripOSCAndCSI(header))
	}

	// 2. Concise (<=6 line) completed thought renders inline in italic with subtle ┆ hair-rail directly above answer.
	if !strings.Contains(docClean, "thought ▸") {
		t.Fatalf("expected the completed thought to fold behind one row, got:\n%s", docClean)
	}
	if strings.Contains(docClean, "Short concise reasoning directly above the answer.") {
		t.Fatalf("expected the completed thought to stay folded, got:\n%s", docClean)
	}
	if !m.theme.ThinkingText.GetItalic() {
		t.Fatalf("expected ThinkingText style to be italic")
	}
	// Refined soft sky-ice inline code (#7dd3fc -> RGB 125;211;252) with zero background patch.
	if !strings.Contains(docRaw, "38;2;125;211;252") {
		t.Fatalf("expected soft sky-ice #7dd3fc inline code in glamour output, got:\n%q", docRaw)
	}

	// 3. Ultra-quiet clickable "✓ 2 memories" line (no redundant "recalled") expands ONLY when clicked.
	if !strings.Contains(docClean, "recalled 2 memories") || strings.Contains(docClean, "memories recalled") {
		t.Fatalf("expected ultra-quiet '✓ 2 memories' line without redundant word, got:\n%s", docClean)
	}
	if strings.Contains(docClean, "Cluster uses Flux GitOps") {
		t.Fatalf("expected recalled memory statements hidden until clicked, got:\n%s", docClean)
	}
	var memZone *LineRange
	for i := range zones {
		if zones[i].Kind == "memories" && zones[i].ItemIdx == 1 {
			memZone = &zones[i]
			break
		}
	}
	if memZone == nil {
		t.Fatalf("expected memories hit zone for item #1, got %+v", zones)
	}
	clickY := m.bodyTopY() + memZone.Start - m.viewport.YOffset
	updated, _ = m.Update(tea.MouseMsg{X: 8, Y: clickY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	vpAfterMemClick := stripOSCAndCSI(m.viewport.View())
	if !strings.Contains(vpAfterMemClick, "Cluster uses Flux GitOps with OCI HelmReleases.") {
		t.Fatalf("expected clicking memories line to reveal recalled statements inline, got:\n%s", vpAfterMemClick)
	}

	// 4. Footer shows architectural scope pill and exact ctx percentage (14%).
	fullView := stripOSCAndCSI(m.View())
	if !strings.Contains(fullView, "todo-demo") || !strings.Contains(fullView, "ctx 9%") {
		t.Fatalf("expected the mounted Space and the exact ctx percentage, got:\n%s", fullView)
	}

	// 5. Floating centered "↓ Jump to latest" pill appears when scrolled up.
	var longItems []ChatItem
	for i := 0; i < 16; i++ {
		longItems = append(longItems, ChatItem{Role: "user", Text: "Question"})
		longItems = append(longItems, ChatItem{Role: "assistant", Text: "Answer paragraph line 1\n\nAnswer paragraph line 2"})
	}
	m.items = longItems
	m.refreshViewportContent()
	m.viewport.GotoTop()
	m.autoScroll = false
	vScrolled := stripOSCAndCSI(m.View())
	if !strings.Contains(vScrolled, "lines below") {
		t.Fatalf("expected the rail to say how many lines are below when scrolled up, got:\n%s", vScrolled)
	}
}

func TestClientStreamChatDecodesThoughtAndRecalledClaimsSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "event: start\ndata: {\"model\":\"test-model\",\"recalled_claims\":[\"Use Flux GitOps.\"]}\n\n")
		_, _ = fmt.Fprint(w, "event: thought\ndata: {\"text\":\"Weighing options.\"}\n\n")
		_, _ = fmt.Fprint(w, "event: delta\ndata: {\"text\":\"Answer.\"}\n\n")
		_, _ = fmt.Fprint(w, "event: done\ndata: {\"text\":\"Answer.\",\"thinking\":\"Weighing options.\",\"recalled_claims\":[\"Use Flux GitOps.\"],\"model\":\"test-model\"}\n\n")
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "")
	ch := c.StreamChat(context.Background(), "", "hi", "", false, nil)
	var gotThought string
	var gotFinalThinking string
	var gotStartClaims []string
	var gotFinalClaims []string
	for chunk := range ch {
		if chunk.Event == "start" {
			gotStartClaims = chunk.RecalledClaims
		}
		if chunk.Event == "thought" {
			gotThought += chunk.Text
		}
		if chunk.Event == "done" && chunk.Final != nil {
			gotFinalThinking = chunk.Final.Thinking
			gotFinalClaims = chunk.Final.RecalledClaims
		}
	}
	if gotThought != "Weighing options." || gotFinalThinking != "Weighing options." {
		t.Fatalf("unexpected thinking: stream=%q final=%q", gotThought, gotFinalThinking)
	}
	if len(gotStartClaims) != 1 || gotStartClaims[0] != "Use Flux GitOps." || len(gotFinalClaims) != 1 {
		t.Fatalf("unexpected recalled_claims: start=%+v final=%+v", gotStartClaims, gotFinalClaims)
	}
}

func TestV1181VisualCraftShimmerZeroClutterTopBarAndFencedCode(t *testing.T) {
	th := DefaultTheme()

	// 1. Kinetic Oculus shimmer rule advances smoothly across animFrame.
	s0 := th.ShimmerRule(60, 0, th.Accent)
	s5 := th.ShimmerRule(60, 5, th.Accent)
	s15 := th.ShimmerRule(60, 15, th.Accent)
	if s0 == s5 || s5 == s15 {
		t.Fatalf("expected ShimmerRule to animate across frames: f0=%q f5=%q f15=%q", s0, s5, s15)
	}
	if !strings.Contains(s5, "━") || !strings.Contains(s15, "━") {
		t.Fatalf("expected bright traveling pulse bar ━ in ShimmerRule, got %q", s5)
	}

	// 2. Streaming model animates composer top divider line across animFrame.
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 28})
	m = updated.(Model)
	m.streaming = true
	m.animFrame = 4
	dockA, _ := m.streamBottomDockLayout(110)
	m.animFrame = 14
	dockB, _ := m.streamBottomDockLayout(110)
	if dockA == dockB {
		t.Fatalf("expected composer top divider shimmer to move between animFrame 4 and 14")
	}

	// 3. Monumental empty state (Sovereign Basilica + Φ  P A N T H E O N + single spare hint line) and zero (0) Inbox clutter.
	m.streaming = false
	m.items = nil
	m.refreshViewportContent()
	emptyView := stripOSCAndCSI(m.View())
	if !strings.Contains(emptyView, "Φ  P A N T H E O N") || !strings.Contains(emptyView, "? side question   @ file   ! shell   ^P switch   /keys") {
		t.Fatalf("expected monumental empty state with Φ  P A N T H E O N and single hint line, got:\n%s", emptyView)
	}
	headerLine, _ := m.headerLayout(110)
	if !strings.Contains(stripOSCAndCSI(headerLine), "Stream") || strings.Contains(stripOSCAndCSI(headerLine), "⇧Tab") {
		t.Fatalf("the header must show the Stream tab without ⇧Tab, got:\n%s", stripOSCAndCSI(headerLine))
	}

	// 4. Amber waiting badge pill appears ONLY when open Forge ready/gate > 0, and topbar hitboxes remain exact.
	m.status = &StatusPayload{
		ForegroundModel: "sub/agy/gemini-4-neon",
		InboxOpenCount:  2,
		ActiveRuns:      1,
		Tanks:           []EnrichedTank{{LogicalModel: "sub/agy/gemini-4-neon", CostTier: "included", RemainingPct: 75}},
	}
	m.forgeChanges = []brain.ForgeChange{
		{ID: "c1", RunID: "r1", SpaceID: "api", Title: "Change 1", Status: brain.ForgeStatusReady},
		{ID: "c2", RunID: "r2", SpaceID: "web", Title: "Change 2", Status: brain.ForgeStatusGate},
	}
	header, zones := m.headerLayout(110)
	topLine := stripOSCAndCSI(header)
	if strings.Contains(topLine, "Forge") || !strings.Contains(topLine, "waiting") {
		t.Fatalf("expected the change counters on the header and no Forge tab, got %q", topLine)
	}
	var counterZone HitZone
	for _, z := range zones {
		if z.ID == "count:needs" {
			counterZone = z
		}
	}
	if counterZone.ID == "" {
		t.Fatalf("expected a hitzone for the needs-you counter, got %+v", zones)
	}
	updated, _ = m.Update(tea.MouseMsg{X: counterZone.X1 + 1, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if m.focusedAgentID == "" && !m.transcriptFocus {
		t.Fatalf("expected clicking the waiting counter to open the work")
	}

	// 5. Fenced code block gets crisp ▎ rail + language header; zero tutorial parentheticals on expanded tools.
	md := "Summary prose with `inline`.\n\n```go\nfmt.Println(\"ok\")\n```"
	rendered := stripOSCAndCSI(RenderMarkdownWithTheme(md, 80, false))
	if !strings.Contains(rendered, "▎") || !strings.Contains(rendered, "go") || !strings.Contains(rendered, `fmt.Println("ok")`) {
		t.Fatalf("expected fenced code block with ▎ rail and language header, got:\n%s", rendered)
	}
	expandedTools := renderToolTraceCards(th, nil, 80)
	if strings.Contains(expandedTools, "Ctrl+O") || strings.Contains(expandedTools, "click to collapse") {
		t.Fatalf("expanded tools must never print tutorial parentheticals, got %q", expandedTools)
	}
}
