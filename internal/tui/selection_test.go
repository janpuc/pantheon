package tui

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/localai"
	"github.com/janpuc/pantheon/internal/usage"
	"github.com/muesli/termenv"
)

func TestDragToSelectAutoCopyAndClickPassthrough(t *testing.T) {
	// 1. Unit test gutter & right-padding stripping in ExtractSelectionText.
	rendered := []string{
		"▌  Deploy the updated service                    ",
		"  ▎ first code line                              ",
		"  ▎ second code line                             ",
		"  plain markdown paragraph                       ",
	}
	sel := TextSelection{Active: true, View: "stream", AnchorRow: 0, AnchorCol: 0, EndRow: 3, EndCol: 40}
	got := ExtractSelectionText(rendered, sel)
	want := "Deploy the updated service\nfirst code line\nsecond code line\n  plain markdown paragraph"
	if got != want {
		t.Fatalf("unexpected extracted selection:\ngot:  %q\nwant: %q", got, want)
	}
	// Uniform 2-space markdown indent is stripped cleanly when all selected lines share it.
	mdLines := []string{
		"  alpha line    ",
		"  beta line     ",
	}
	gotMD := ExtractSelectionText(mdLines, TextSelection{Active: true, AnchorRow: 0, AnchorCol: 0, EndRow: 1, EndCol: 20})
	if gotMD != "alpha line\nbeta line" {
		t.Fatalf("expected uniform 2-space markdown indent stripped, got %q", gotMD)
	}

	// 2. End-to-end drag-to-select in Stream viewport copies via OSC 52 + local clipboard and shows ✓ Copied.
	var oscBuf bytes.Buffer
	var sysCopied string
	prevCopy := copyToSystemClipboardFn
	copyToSystemClipboardFn = func(text string) error {
		sysCopied = text
		return nil
	}
	defer func() { copyToSystemClipboardFn = prevCopy }()

	m := NewModel(nil, "")
	m.statusReporter = NewStatusReporter(&oscBuf, true)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 28})
	m = updated.(Model)
	m.items = []ChatItem{
		{Role: "user", Text: "Explain Flux reconciliation"},
		{Role: "assistant", Text: "Flux reconciles Git and OCI sources continuously."},
	}
	m.refreshViewportContent()

	// Find the line containing "Flux reconciles".
	targetLine := -1
	for i, ln := range m.streamDocLines {
		if strings.Contains(ansi.Strip(ln), "Flux reconciles") {
			targetLine = i
			break
		}
	}
	if targetLine < 0 {
		t.Fatalf("could not locate assistant text in streamDocLines: %v", m.streamDocLines)
	}
	screenY := m.bodyTopY() + targetLine - m.viewport.YOffset

	// Press -> Drag Motion -> Release.
	updated, _ = m.Update(tea.MouseMsg{X: 2, Y: screenY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	updated, _ = m.Update(tea.MouseMsg{X: 17, Y: screenY, Action: tea.MouseActionMotion, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.selection.IsNonEmpty() {
		t.Fatalf("expected active non-empty selection while dragging")
	}
	updated, cmd := m.Update(tea.MouseMsg{X: 17, Y: screenY, Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !strings.HasPrefix(m.notice, "✓ Copied") {
		t.Fatalf("expected '✓ Copied' notice after drag release, got %q", m.notice)
	}
	if !strings.Contains(oscBuf.String(), "\x1b]52;c;") {
		t.Fatalf("expected OSC 52 clipboard sequence emitted, got %q", oscBuf.String())
	}
	// Run returned batch/cmds to trigger async local clipboard hook.
	if cmd != nil {
		if batch, ok := cmd().(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub != nil {
					_ = sub()
				}
			}
		}
	}
	if !strings.Contains(sysCopied, "Flux reconciles") {
		t.Fatalf("expected local OS clipboard copy to receive selected text, got %q", sysCopied)
	}

	// 3. Zero-drag stationary click still clears selection without copying.
	oscBuf.Reset()
	m.notice = ""
	updated, _ = m.Update(tea.MouseMsg{X: 5, Y: screenY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	updated, _ = m.Update(tea.MouseMsg{X: 5, Y: screenY, Action: tea.MouseActionRelease, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if m.notice != "" || oscBuf.Len() != 0 {
		t.Fatalf("stationary 0-drag click must NOT copy text; notice=%q osc=%q", m.notice, oscBuf.String())
	}
}

func TestClickLocalFileAndArtifactDownloadOpen(t *testing.T) {
	dir := t.TempDir()
	readme := filepath.Join(dir, "README.md")
	if err := os.WriteFile(readme, []byte("# Hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var opened []string
	prevOpen := openLocalTargetFn
	openLocalTargetFn = func(target string) error {
		opened = append(opened, target)
		return nil
	}
	defer func() { openLocalTargetFn = prevOpen }()

	// Serve authenticated artifact download.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/api/v1/artifacts/01TESTART1234/download" {
			w.Header().Set("Content-Disposition", `attachment; filename="report.txt"`)
			_, _ = w.Write([]byte("verified report"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	// LinkifyStreamContent wraps local existing files and artifacts in OSC 8 links.
	linked := LinkifyStreamContent("See README.md and artifact://01TESTART1234 and https://pantheon.is", srv.URL, dir)
	if !strings.Contains(linked, "\x1b]8;;file://") || !strings.Contains(linked, "/api/v1/artifacts/01TESTART1234/download") || !strings.Contains(linked, "\x1b]8;;https://pantheon.is") {
		t.Fatalf("expected OSC 8 links for local file, artifact, and URL, got %q", linked)
	}
	hits := ExtractRenderedLinks(linked, srv.URL, dir)
	if len(hits) != 3 {
		t.Fatalf("expected 3 extracted link hits, got %+v", hits)
	}

	m := NewModel(NewClient(srv.URL, "secret-tok"), "")
	m.pinnedDir = dir
	// Clicking local file hit opens absolute path.
	updated, cmd := m.openClickedLink(hits[0])
	m = updated.(Model)
	if cmd == nil {
		t.Fatalf("expected cmd to open local file")
	}
	res := cmd()
	updated, _ = m.Update(res)
	m = updated.(Model)
	if m.notice != "Opened README.md" || len(opened) != 1 || opened[0] != readme {
		t.Fatalf("expected Opened README.md on %q, got notice=%q opened=%v", readme, m.notice, opened)
	}

	// Clicking artifact hit performs authenticated download and opens saved file.
	updated, cmd = m.openClickedLink(hits[1])
	m = updated.(Model)
	if cmd == nil {
		t.Fatalf("expected cmd to download and open artifact")
	}
	res = cmd()
	updated, _ = m.Update(res)
	m = updated.(Model)
	if !strings.HasPrefix(m.notice, "Opened ") || len(opened) != 2 {
		t.Fatalf("expected Opened <artifact> after authenticated download, got notice=%q opened=%v", m.notice, opened)
	}
	_ = os.Remove(opened[1])
}

func TestStatefulSplitRuneSGRMouseLeakBlocker(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 28})
	m = updated.(Model)

	// 1. Single-rune split SGR sequence "[<64;43;26M[<65;43;26m" must be 100% swallowed.
	for _, r := range "[<64;43;26M[<65;43;26m" {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(Model)
	}
	if got := m.composer.Value(); got != "" {
		t.Fatalf("split-rune SGR mouse leak must be 100%% swallowed, got composer=%q", got)
	}

	// 2. Normal human typing "[a]" flushes '[' cleanly on 'a' with zero dropped characters.
	for _, r := range "[a]" {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(Model)
	}
	if got := m.composer.Value(); got != "[a]" {
		t.Fatalf("normal human '[a]' must pass through intact, got %q", got)
	}

	// 3. Also blocks split-rune SGR inside Command Picker and Side-Peek.
	m.palette.Open = true
	m.palette.Query = ""
	for _, r := range "[<65;10;12M" {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(Model)
	}
	if m.palette.Query != "" {
		t.Fatalf("split-rune SGR leak entered palette query: %q", m.palette.Query)
	}
	m.palette.Open = false

	m.peek.Open = true
	m.peek.Input = ""
	for _, r := range "[<65;10;12M" {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(Model)
	}
	if m.peek.Input != "" {
		t.Fatalf("split-rune SGR leak entered peek input: %q", m.peek.Input)
	}
}

func TestTopBarFixedXTitleCaseTransparentAndShiftTab(t *testing.T) {
	// 1. Zero .Background on KeyCap, AmberPill, and CyanPill in both dark and light themes.
	for _, th := range []Theme{DefaultTheme(), LightTheme()} {
		if _, isNoColor := th.KeyCap.GetBackground().(lipgloss.NoColor); !isNoColor {
			t.Fatalf("KeyCap must have zero background (light=%v), got %#v", th.Light, th.KeyCap.GetBackground())
		}
		if _, isNoColor := th.AmberPill.GetBackground().(lipgloss.NoColor); !isNoColor {
			t.Fatalf("AmberPill must have zero background (light=%v), got %#v", th.Light, th.AmberPill.GetBackground())
		}
		if _, isNoColor := th.CyanPill.GetBackground().(lipgloss.NoColor); !isNoColor {
			t.Fatalf("CyanPill must have zero background (light=%v), got %#v", th.Light, th.CyanPill.GetBackground())
		}
	}

	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m = updated.(Model)

	// 2. Consistent Title Case in top bar without ⇧Tab clutter (6 exact hitzones).
	topL, topR, zonesStream := m.topBarLayout(120)
	plainTop := ansi.Strip(topL + "  " + topR)
	for _, want := range []string{"Φ Pantheon", "Stream", "Inbox", "Projects", "^K Picker", "^U Quotas", "^/ Keys"} {
		if !strings.Contains(plainTop, want) {
			t.Fatalf("top bar missing Title Case element %q, got %q", want, plainTop)
		}
	}
	if strings.Contains(plainTop, "⇧Tab") {
		t.Fatalf("top bar must omit ⇧Tab, got %q", plainTop)
	}
	if len(zonesStream) != 6 {
		t.Fatalf("expected 6 exact top bar hitzones, got %d", len(zonesStream))
	}

	// 3. Fixed horizontal X coordinates across all 3 tabs (zero button layout shift).
	xOf := func(zones []HitZone, id string) int {
		for _, z := range zones {
			if z.ID == id {
				return z.X1
			}
		}
		return -1
	}
	streamX := [3]int{xOf(zonesStream, "tab:stream"), xOf(zonesStream, "tab:inbox"), xOf(zonesStream, "tab:projects")}
	m.activeTab = TabInbox
	_, _, zonesInbox := m.topBarLayout(120)
	inboxX := [3]int{xOf(zonesInbox, "tab:stream"), xOf(zonesInbox, "tab:inbox"), xOf(zonesInbox, "tab:projects")}
	m.activeTab = TabProjects
	_, _, zonesProj := m.topBarLayout(120)
	projX := [3]int{xOf(zonesProj, "tab:stream"), xOf(zonesProj, "tab:inbox"), xOf(zonesProj, "tab:projects")}
	if streamX != inboxX || inboxX != projX {
		t.Fatalf("tab X coordinates shifted on tab switch: stream=%v inbox=%v projects=%v", streamX, inboxX, projX)
	}

	// 4. Shift+Tab cycles Stream -> Inbox -> Projects -> Stream from anywhere.
	m.activeTab = TabStream
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	m = updated.(Model)
	if m.activeTab != TabInbox {
		t.Fatalf("1st Shift+Tab expected TabInbox, got %v", m.activeTab)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	m = updated.(Model)
	if m.activeTab != TabProjects {
		t.Fatalf("2nd Shift+Tab expected TabProjects, got %v", m.activeTab)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	m = updated.(Model)
	if m.activeTab != TabStream {
		t.Fatalf("3rd Shift+Tab expected TabStream, got %v", m.activeTab)
	}
}

func TestCompositeOverlayQuarterScreenAndScrollableModals(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 18})
	m = updated.(Model)
	m.items = []ChatItem{
		{Role: "user", Text: "Background context visible behind modal"},
		{Role: "assistant", Text: "Steady workspace content."},
	}
	m.status = &StatusPayload{
		Quotas: []usage.PlanQuota{
			{Pool: "p1", Label: "Codex", Plan: "plus", Status: usage.StatusOK, Windows: []usage.QuotaWindow{{Label: "5h", RemainingPct: 80}, {Label: "7d", RemainingPct: 70}}},
			{Pool: "p2", Label: "Claude", Plan: "max", Status: usage.StatusOK, Windows: []usage.QuotaWindow{{Label: "5h", RemainingPct: 90}, {Label: "7d", RemainingPct: 85}}},
			{Pool: "p3", Label: "Gemini", Plan: "ultra", Status: usage.StatusOK, Windows: []usage.QuotaWindow{{Label: "5h", RemainingPct: 95}, {Label: "7d", RemainingPct: 92}}},
		},
	}
	m.refreshViewportContent()

	// 1. Shortcuts overlay at quarter-screen 60x18 composites over dimmed base view & scrolls cleanly.
	m.shortcutsOpen = true
	v := m.View()
	lines := strings.Split(v, "\n")
	if len(lines) != 18 {
		t.Fatalf("expected composited overlay height 18 at 60x18, got %d", len(lines))
	}
	plain := ansi.Strip(v)
	if !strings.Contains(plain, "Φ Shortcuts") || !strings.Contains(plain, "Φ │ Stream") {
		t.Fatalf("expected Shortcuts modal composited over visible dimmed top bar, got:\n%s", plain)
	}
	if !strings.Contains(plain, "↓ more") {
		t.Fatalf("expected scrollable ↓ more cue on 60x18 Shortcuts modal, got:\n%s", plain)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m = updated.(Model)
	if m.shortcutsScroll != 1 {
		t.Fatalf("expected Down key to scroll Shortcuts modal, got scroll=%d", m.shortcutsScroll)
	}
	m.shortcutsOpen = false

	// 2. Quotas overlay at 60x18 has no square brackets on plans and scrolls via mouse wheel.
	m.usageOpen = true
	uv := ansi.Strip(m.View())
	if !strings.Contains(uv, "Φ Quotas") || strings.Contains(uv, "[plus]") || strings.Contains(uv, "[max]") {
		t.Fatalf("expected clean Φ Quotas without square brackets, got:\n%s", uv)
	}
	updated, _ = m.Update(tea.MouseMsg{X: 30, Y: 9, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	m = updated.(Model)
	if m.usageScroll == 0 {
		t.Fatalf("expected wheel down to scroll Quotas modal on 60x18")
	}
	m.usageOpen = false

	// 3. Picker overlay at 60x18 fits strictly inside 60x18 with clean copy.
	m.palette.Open = true
	m.palette.Items = BuildPaletteItemsWithContext(m.status, true, "", nil, m.keys)
	pv := ansi.Strip(m.View())
	if strings.Contains(pv, "POST /api/v1/tanks/refresh") || strings.Contains(pv, "Side-Fork") {
		t.Fatalf("picker leaked internal endpoint or legacy Side-Fork copy:\n%s", pv)
	}
	if len(strings.Split(pv, "\n")) != 18 {
		t.Fatalf("expected Picker composited height 18, got %d", len(strings.Split(pv, "\n")))
	}
}

func TestSidePeekBreathingGapAndPositionAwareScroll(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)

	for i := 0; i < 10; i++ {
		m.items = append(m.items,
			ChatItem{Role: "user", Text: "Stream question line"},
			ChatItem{Role: "assistant", Text: "Stream answer line one.\n\nStream answer line two."},
		)
	}
	m.refreshViewportContent()
	m.viewport.GotoBottom()
	m.autoScroll = false

	m.peek.Open = true
	m.peek.Turns = []PeekTurn{{
		Question: "Quick question",
		Answer:   strings.Repeat("Detailed peek answer line.\n\n", 12),
	}}
	peekY := m.peekTopY(30)
	viewLines := strings.Split(ansi.Strip(m.View()), "\n")
	if peekY <= 3 || peekY >= len(viewLines) {
		t.Fatalf("unexpected peekTopY=%d for height=30", peekY)
	}
	if strings.TrimSpace(viewLines[peekY-1]) != "" {
		t.Fatalf("expected 1 clean breathing blank line directly above Side-Peek amber hairline (row %d), got %q", peekY-1, viewLines[peekY-1])
	}

	// Wheel above peekTopY scrolls Stream viewport without touching peek.Scroll.
	beforeVP := m.viewport.YOffset
	updated, _ = m.Update(tea.MouseMsg{X: 20, Y: peekY - 2, Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	m = updated.(Model)
	if m.viewport.YOffset >= beforeVP || m.peek.Scroll != 0 {
		t.Fatalf("wheel above Side-Peek must scroll Stream viewport only: vp %d->%d peekScroll=%d", beforeVP, m.viewport.YOffset, m.peek.Scroll)
	}

	// Wheel inside Side-Peek (>= peekTopY) scrolls Side-Peek without touching Stream viewport.
	afterVP := m.viewport.YOffset
	updated, _ = m.Update(tea.MouseMsg{X: 20, Y: peekY + 2, Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	m = updated.(Model)
	if m.peek.Scroll == 0 || m.viewport.YOffset != afterVP {
		t.Fatalf("wheel inside Side-Peek must scroll Side-Peek only: peekScroll=%d vp %d->%d", m.peek.Scroll, afterVP, m.viewport.YOffset)
	}
}

func TestLocalCmdClickableExpandRowAndHover(t *testing.T) {
	prevProfile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prevProfile)

	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updated.(Model)

	var outLines []string
	for i := 1; i <= 16; i++ {
		outLines = append(outLines, "file-entry-line")
	}
	m.items = []ChatItem{{
		Role:     "local_cmd",
		Command:  "ls -la",
		Text:     strings.Join(outLines, "\n"),
		ExitCode: 0,
	}}
	m.refreshViewportContent()

	vpPlain := ansi.Strip(m.viewport.View())
	if !strings.Contains(vpPlain, "▸ 12 more lines") {
		t.Fatalf("expected clean '▸ 12 more lines' expand row, got:\n%s", vpPlain)
	}
	if strings.Contains(vpPlain, "Ctrl+O to expand") {
		t.Fatalf("must not render tutorial parenthetical (Ctrl+O to expand), got:\n%s", vpPlain)
	}

	// Locate the expand row hitzone and verify hover highlight + click expansion.
	var expandZone *LineRange
	for i := range m.streamToolLines {
		if m.streamToolLines[i].Kind == "tools_expand" && m.streamToolLines[i].ItemIdx == 0 {
			expandZone = &m.streamToolLines[i]
			break
		}
	}
	if expandZone == nil {
		t.Fatalf("expected tools_expand hitzone on collapsed ! command, got %+v", m.streamToolLines)
	}
	screenY := m.bodyTopY() + expandZone.Start - m.viewport.YOffset
	updated, _ = m.Update(tea.MouseMsg{X: 10, Y: screenY, Action: tea.MouseActionMotion})
	m = updated.(Model)
	if m.hoveredTarget != "stream:tools_expand:0" {
		t.Fatalf("expected hover target stream:tools_expand:0, got %q", m.hoveredTarget)
	}
	vpLines := strings.Split(m.viewport.View(), "\n")
	if !strings.Contains(vpLines[expandZone.Start-m.viewport.YOffset], "38;2;125;211;252") {
		t.Fatalf("expected hovered expand row to highlight in Oculus ice #7dd3fc, got %q", vpLines[expandZone.Start-m.viewport.YOffset])
	}

	// Clicking the expand row expands the full output.
	updated, _ = m.Update(tea.MouseMsg{X: 10, Y: screenY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.isItemExpanded(0) {
		t.Fatalf("clicking ▸ 12 more lines row must expand local_cmd item 0")
	}
}

func TestGhostAntiLabelAndSingleLetterFirewall(t *testing.T) {
	cases := []struct {
		prefix string
		raw    string
		want   string
	}{
		{"Pl", ": Pantheon memory store light", ""},
		{"P", ": summary bullet", ""},
		{"P", " active claims across experience layer", ""},
		{"c", " pod status", ""},
		{"I", " think we should deploy", " think we should deploy"},
		{"a", " quick check on flux", " quick check on flux"},
		{"Pl", "ease check the git diff", "ease check the git diff"},
		{"P", "lease summarize the changes", "lease summarize the changes"},
	}
	for _, tc := range cases {
		if got := localai.SanitizeGhostSuffix(tc.prefix, tc.raw); got != tc.want {
			t.Fatalf("SanitizeGhostSuffix(%q, %q) = %q, want %q", tc.prefix, tc.raw, got, tc.want)
		}
	}
}

func TestInlineAttachmentAtomicCursorPendingSubmitAndUserBandPills(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 28})
	m = updated.(Model)

	art := brain.Artifact{ID: "01TESTART9999", Filename: "screen.png", SizeBytes: 2048}
	m.composerAttachments = []ComposerAttachment{{ID: 1, Filename: "screen.png", Uploading: true}}
	m.uploadingFiles = 1
	m.uploadingNames = []string{"screen.png"}
	m.uploadStart = time.Now()
	m.composer.SetValue("Check [#1 screen.png] now")
	m.composer.SetCursor(len([]rune("Check [#1 screen.png]")))

	// 1. Atomic Left arrow jumps cleanly over the entire [#1 screen.png] token to col 6.
	updated, _ = m.handleStreamKey(tea.KeyMsg{Type: tea.KeyLeft})
	m = updated.(Model)
	if got := m.composer.LineInfo().CharOffset; got != 6 {
		t.Fatalf("expected atomic Left jump across [#1 screen.png] to col 6, got %d", got)
	}
	// Atomic Right arrow jumps cleanly over the entire token back to col 21.
	updated, _ = m.handleStreamKey(tea.KeyMsg{Type: tea.KeyRight})
	m = updated.(Model)
	if got := m.composer.LineInfo().CharOffset; got != 21 {
		t.Fatalf("expected atomic Right jump across [#1 screen.png] to col 21, got %d", got)
	}

	// 2. Pressing Enter while uploading sets pendingSubmit and updates the Oculus hairline notch.
	updated, _ = m.handleStreamKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if !m.pendingSubmit {
		t.Fatalf("expected Enter while uploading to arm pendingSubmit")
	}
	dock := ansi.Strip(m.renderStreamBottomDock(100))
	if !strings.Contains(dock, "Sending once upload finishes") {
		t.Fatalf("expected 'Sending once upload finishes' in Oculus hairline notch, got:\n%s", dock)
	}

	// 3. Rendered user prompt band turns expanded "[Attachment #1: screen.png (artifact://01TESTART9999)]" into clean OSC 8 filename pill with zero raw ULID.
	band := renderUserBand(DefaultTheme(), ChatItem{
		Role:        "user",
		Text:        "Check [Attachment #1: screen.png (artifact://01TESTART9999)] now",
		Attachments: []brain.Artifact{art},
	}, 90, "https://pantheon.example")
	plainBand := ansi.Strip(band)
	if strings.Contains(plainBand, "01TESTART9999") || strings.Contains(plainBand, "Attachment #1") {
		t.Fatalf("user band must hide raw ULIDs and Attachment #N wrapper, got:\n%s", plainBand)
	}
	if !strings.Contains(plainBand, "Check screen.png now") || !strings.Contains(band, "\x1b]8;;https://pantheon.example/api/v1/artifacts/01TESTART9999/download") {
		t.Fatalf("expected clean clickable OSC 8 filename pill in user band, got plain=%q raw=%q", plainBand, band)
	}
}

func TestDeepAuditViewsCopyAndMarkdownTables(t *testing.T) {
	th := DefaultTheme()

	// 1. Centered Inbox empty state with compact 9-line Monolithic Temple Basilica.
	emptyInbox := ansi.Strip(RenderInboxView(th, &InboxState{}, 100, 20))
	for _, want := range []string{"▐▌", "Inbox clear", "No decisions waiting", "⇧Tab to Stream"} {
		if !strings.Contains(emptyInbox, want) {
			t.Fatalf("Inbox empty state missing %q:\n%s", want, emptyInbox)
		}
	}

	// 2. Projects split view: │ divider, zero square brackets on stage/layer, Summary/Runs/Memory, Mount in Stream hint.
	projSt := &ProjectsState{
		Projects: []brain.Project{{
			ID:            "demo",
			Name:          "Demo App",
			Stage:         brain.StageBuilding,
			DefaultBranch: "main",
			Resume:        &brain.ProjectResume{CurrentState: "Ready", NextSuggestedAction: "Deploy"},
		}},
		Claims: []brain.Claim{{Layer: brain.LayerExperience, Statement: "Always verify Flux sync."}},
	}
	projView := ansi.Strip(RenderProjectsView(th, projSt, nil, 100, 24))
	for _, want := range []string{"│", "Summary", "Runs", "Memory (1)", "Mount in Stream", "experience"} {
		if !strings.Contains(projView, want) {
			t.Fatalf("Projects view missing %q:\n%s", want, projView)
		}
	}
	if strings.Contains(projView, "[building]") || strings.Contains(projView, "[experience]") {
		t.Fatalf("Projects view must drop square brackets around stage/layer:\n%s", projView)
	}

	// 3. Markdown tables strip inline backticks inside cells so columns don't turn loud inline-code cyan.
	prevProfile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prevProfile)
	mdTable := "| Name | Status | Updated |\n| --- | --- | --- |\n| `pantheon` | `ready` | 2m ago |"
	renderedTable := RenderMarkdownWithTheme(mdTable, 80, false)
	if strings.Contains(renderedTable, "38;2;125;211;252") {
		t.Fatalf("markdown table cells must render in calm normal text instead of inline-code cyan #7dd3fc, got %q", renderedTable)
	}
}
