package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/muesli/termenv"
)

func TestForgeTwoSurfaceTopBarNavigationTitleAndSpaces(t *testing.T) {
	var createdProj atomic.Pointer[brain.Project]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects":
			var p brain.Project
			_ = json.NewDecoder(r.Body).Decode(&p)
			createdProj.Store(&p)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(p)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/stream/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"events": []StreamEventPayload{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/forge/changes":
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": []brain.ForgeChange{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	m := NewModel(NewClient(srv.URL, "tok"), "")
	var titleBuf bytes.Buffer
	m.statusReporter = NewStatusReporter(&titleBuf, true)
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)

	// 1. Two-surface top bar: Φ Pantheon │ Stream Forge + 5 exact hitzones.
	topL, topR, zones := m.topBarLayout(120)
	plainTop := stripOSCAndCSI(topL + "  " + topR)
	for _, want := range []string{"Φ Pantheon", "│", "Stream", "Forge", "^K Picker", "^U Quotas", "^/ Keys"} {
		if !strings.Contains(plainTop, want) {
			t.Fatalf("expected top bar to contain %q, got %q", want, plainTop)
		}
	}
	for _, forbidden := range []string{"Inbox", "Projects", "·", "—", "–"} {
		if strings.Contains(plainTop, forbidden) {
			t.Fatalf("top bar must not contain %q, got %q", forbidden, plainTop)
		}
	}
	if len(zones) != 5 {
		t.Fatalf("expected 5 exact hitzones when idle, got %d: %+v", len(zones), zones)
	}

	// 2. Pulsing cyan chevron when forging + active worker pill + amber count when ready/gate.
	m.forgeChanges = []brain.ForgeChange{
		{ID: "c1", SpaceID: "api", ChangeID: "kmno1234", Title: "Add OAuth", Status: brain.ForgeStatusForging},
		{ID: "c2", SpaceID: "web", ChangeID: "pqrs5678", Title: "Fix navbar", Status: brain.ForgeStatusReady},
		{ID: "c3", SpaceID: "web", ChangeID: "tuvw9012", Title: "Approve deploy", Status: brain.ForgeStatusGate},
	}
	m.animFrame = 0
	topL0, topR0, zonesActive := m.topBarLayout(120)
	plain0 := stripOSCAndCSI(topL0 + "  " + topR0)
	if !strings.Contains(plain0, "Forge › 2") {
		t.Fatalf("expected 'Forge › 2' at frame 0, got %q", plain0)
	}
	if len(zonesActive) != 6 {
		t.Fatalf("expected 6 hitzones (5 base + active worker pill) when forging, got %d: %+v", len(zonesActive), zonesActive)
	}
	m.animFrame = 4
	topL4, _, _ := m.topBarLayout(120)
	if !strings.Contains(stripOSCAndCSI(topL4), "Forge » 2") {
		t.Fatalf("expected pulsing chevron 'Forge » 2' at frame 4, got %q", stripOSCAndCSI(topL4))
	}

	// 3. Shift+Tab toggles cleanly Stream <-> Forge, and legacy TabInbox/TabProjects returns to Stream.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	m = updated.(Model)
	if m.activeTab != TabForge {
		t.Fatalf("expected Shift+Tab from Stream -> TabForge, got %v", m.activeTab)
	}
	// OSC 0 tab title on TabForge: Φ (2) Pantheon › Forge (zero '/' or '·').
	if !strings.Contains(titleBuf.String(), "\x1b]0;Φ (2) Pantheon › Forge\x1b\\") {
		t.Fatalf("expected OSC 0 title 'Φ (2) Pantheon › Forge', got %q", titleBuf.String())
	}
	// Zero-count Forge title: Φ Pantheon › Forge.
	m.forgeChanges = nil
	titleBuf.Reset()
	m.syncProgramStatus()
	if !strings.Contains(titleBuf.String(), "\x1b]0;Φ Pantheon › Forge\x1b\\") {
		t.Fatalf("expected OSC 0 title 'Φ Pantheon › Forge', got %q", titleBuf.String())
	}
	if strings.Contains(titleBuf.String(), "/") || strings.Contains(titleBuf.String(), "·") {
		t.Fatalf("Forge title must not contain '/' or '·', got %q", titleBuf.String())
	}

	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	m = updated.(Model)
	if m.activeTab != TabStream {
		t.Fatalf("expected Shift+Tab from Forge -> TabStream, got %v", m.activeTab)
	}
	m.activeTab = TabProjects
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	m = updated.(Model)
	if m.activeTab != TabStream {
		t.Fatalf("expected Shift+Tab from legacy TabProjects -> TabStream, got %v", m.activeTab)
	}

	// 4. /forge slash command switches to TabForge.
	updated, _ = m.submitComposerText("/forge")
	m = updated.(Model)
	if m.activeTab != TabForge {
		t.Fatalf("expected /forge to switch to TabForge, got %v", m.activeTab)
	}

	// 5. /in <new-space> auto-creates Space via POST /api/v1/projects and mounts it seamlessly.
	updated, mountCmd := m.submitComposerText("/in payments-v2")
	m = updated.(Model)
	if m.project != "payments-v2" || m.activeTab != TabStream {
		t.Fatalf("expected /in payments-v2 to mount space and return to Stream, got project=%q tab=%v", m.project, m.activeTab)
	}
	for _, msg := range runBatchCmds(mountCmd) {
		updated, _ = m.Update(msg)
		m = updated.(Model)
	}
	if cp := createdProj.Load(); cp == nil || cp.ID != "payments-v2" {
		t.Fatalf("expected /in payments-v2 to auto-create Space via POST /api/v1/projects, got %+v", cp)
	}

	// 6. Ctrl+K Picker lists "Space: <id>" and allows creating a new Space directly.
	m.projects.Projects = append(m.projects.Projects, brain.Project{ID: "analytics", Name: "Analytics", Stage: brain.StageBuilding})
	m.openOverlay("picker")
	foundSpaceItem := false
	for _, it := range m.palette.Items {
		if it.Kind == "mount_project" && it.Label == "Space: analytics" {
			foundSpaceItem = true
		}
	}
	if !foundSpaceItem {
		t.Fatalf("expected Ctrl+K picker to include 'Space: analytics', got %+v", m.palette.Items)
	}
	m.palette.Query = "billing-edge"
	filtered := m.palette.Filtered()
	if len(filtered) == 0 || filtered[0].Kind != "create_space" || filtered[0].Payload != "billing-edge" {
		t.Fatalf("expected Ctrl+K picker to offer Create Space for unknown query, got %+v", filtered)
	}
	updated, createCmd := m.executePaletteSelection()
	m = updated.(Model)
	if m.project != "billing-edge" {
		t.Fatalf("expected selecting create_space to mount billing-edge, got %q", m.project)
	}
	runBatchCmds(createCmd)
	if cp := createdProj.Load(); cp == nil || cp.ID != "billing-edge" {
		t.Fatalf("expected Picker create_space to POST /api/v1/projects for billing-edge, got %+v", cp)
	}
}

func TestForgeChangeGraphDiamondForkBadgesAndEmptyBasilica(t *testing.T) {
	m := NewModel(nil, "")
	m.activeTab = TabForge
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)

	// 1. Empty Forge State: compact 9-line Basilica + Forge quiet + No changes in flight + ⇧Tab to Stream.
	emptyView := stripOSCAndCSI(m.View())
	for _, want := range []string{"Forge quiet", "No changes in flight", "⇧Tab to Stream", "▐▌"} {
		if !strings.Contains(emptyView, want) {
			t.Fatalf("expected empty Forge view to contain %q, got:\n%s", want, emptyView)
		}
	}
	// Empty Forge continues ticking for Basilica animation.
	_, tickCmd := m.Update(tickMsg{gen: m.tickGen, at: time.Now()})
	if tickCmd == nil {
		t.Fatal("expected empty Forge view to keep animation tick active")
	}

	// 2. Populated Living Change Graph with diamond fork (shared parent), AST vs fmt-only badges, and status glyphs.
	m.forgeChanges = []brain.ForgeChange{
		{
			ID:              "chg-1",
			SpaceID:         "pantheon",
			ChangeID:        "kmno1234",
			ParentIDs:       []string{"root-0"},
			Title:           "Wire Forge graph",
			Summary:         "Adds living change graph and inspector",
			Status:          brain.ForgeStatusReady,
			BehaviorChanged: true,
			Additions:       142,
			Deletions:       18,
			DiffAST:         "@@ func RenderForgeView @@\n+ return graph + inspector\n- return oldView",
			DiffText:        "--- a/forge.go\n+++ b/forge.go\n@@ -1,2 +1,2 @@\n-old\n+new",
			PreviewURL:      "/preview/chg-1/",
		},
		{
			ID:              "chg-2",
			SpaceID:         "pantheon",
			ChangeID:        "pqrs5678",
			ParentIDs:       []string{"root-0"},
			Title:           "Format imports",
			Status:          brain.ForgeStatusLanded,
			BehaviorChanged: false,
			Additions:       5,
			Deletions:       5,
			PreLandOpID:     "op-999",
		},
		{
			ID:        "chg-3",
			SpaceID:   "api",
			ChangeID:  "tuvw9012",
			Title:     "Conflict fix",
			Status:    brain.ForgeStatusConflict,
			Additions: 3,
			Deletions: 1,
		},
		{
			ID:       "chg-4",
			SpaceID:  "worker",
			ChangeID: "wxyz3456",
			RunID:    "run-42",
			Title:    "Index AST symbols",
			Status:   brain.ForgeStatusForging,
		},
	}

	wideView := m.View()
	plainWide := stripOSCAndCSI(wideView)
	for _, want := range []string{"▌", "◇", "├", "╰", "│", "◆", "✓", "⊘", "+142", "-18", "AST", "fmt-only", "Wire Forge graph", "/preview/chg-1/", "AST diff", "l Land", "e Export", "c Clone", "Diff  Steps  X-Ray"} {
		if !strings.Contains(plainWide, want) {
			t.Fatalf("expected wide Forge view to contain %q, got:\n%s", want, plainWide)
		}
	}
	// OSC 8 hyperlink for /preview/chg-1/.
	if !strings.Contains(wideView, "\x1b]8;;") || !strings.Contains(wideView, "/preview/chg-1/") {
		t.Fatalf("expected OSC 8 preview hyperlink in Forge inspector")
	}
	if len(strings.Split(wideView, "\n")) != 34 {
		t.Fatalf("expected exact height 34 in wide Forge view, got %d", len(strings.Split(wideView, "\n")))
	}

	// 3. Narrow stacked layout (< 96 cols) renders cleanly with exact terminal height.
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 26})
	m = updated.(Model)
	narrowView := m.View()
	if len(strings.Split(narrowView, "\n")) != 26 {
		t.Fatalf("expected exact height 26 in narrow Forge view, got %d", len(strings.Split(narrowView, "\n")))
	}
	if !strings.Contains(stripOSCAndCSI(narrowView), "Wire Forge graph") || !strings.Contains(stripOSCAndCSI(narrowView), "◇") {
		t.Fatalf("expected narrow Forge view to show change graph and inspector")
	}
}

func TestForgeActionsKeybindingsClicksKittyPreviewAndRealtimePulse(t *testing.T) {
	var listHits, landHits, undoHits, abandonHits, resolveHits, steerHits, cancelHits, stepsHits, symbolsHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/forge/changes":
			listHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": []brain.ForgeChange{
				{ID: "chg-1", SpaceID: "pantheon", ChangeID: "kmno1234", Title: "Ready change", Status: brain.ForgeStatusReady},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/forge/changes/chg-1/land":
			landHits.Add(1)
			_ = json.NewEncoder(w).Encode(ForgeLandResult{
				Change:         brain.ForgeChange{ID: "chg-1", Status: brain.ForgeStatusLanded, PreLandOpID: "op-1"},
				SymbolsIndexed: 14,
				Mirrored:       true,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/forge/changes/chg-2/undo":
			undoHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"change": brain.ForgeChange{ID: "chg-2", Status: brain.ForgeStatusReady}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/forge/changes/chg-3/abandon":
			abandonHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"change": brain.ForgeChange{ID: "chg-3", Status: brain.ForgeStatusAbandoned}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/forge/changes/chg-3/resolve":
			resolveHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"change": brain.ForgeChange{ID: "chg-3", Status: brain.ForgeStatusReady}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/runs/run-9/steer":
			steerHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"steer": brain.RunSteer{ID: "st-1", RunID: "run-9", Message: "use table tests"}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/runs/run-9/cancel":
			cancelHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/runs/run-9/steps":
			stepsHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"steps":  []brain.RunStep{{ID: "s1", RunID: "run-9", Seq: 1, Phase: "code", StepName: "edit_forge", Status: "running", Summary: "Wiring living inspector"}},
				"steers": []brain.RunSteer{},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/spaces/pantheon/symbols":
			symbolsHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"symbols": []brain.SpaceSymbol{{ID: "sym-1", SpaceID: "pantheon", SymbolName: "RenderForgeView", Kind: "func"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/status":
			_ = json.NewEncoder(w).Encode(&StatusPayload{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "tok")
	// Verify SearchSpaceSymbols REST contract.
	syms, err := cli.SearchSpaceSymbols(context.Background(), "pantheon", "RenderForgeView")
	if err != nil || len(syms) != 1 || syms[0].SymbolName != "RenderForgeView" || symbolsHits.Load() != 1 {
		t.Fatalf("expected SearchSpaceSymbols to return 1 symbol, got syms=%+v err=%v", syms, err)
	}

	// Build a tiny 8x8 PNG for inline Kitty Graphics preview verification.
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 34, G: 211, B: 238, A: 255})
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)

	m := NewModel(cli, "")
	m.inlineImagesEnabled = true
	m.activeTab = TabForge
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)

	m.forgeChanges = []brain.ForgeChange{
		{
			ID:                   "chg-1",
			SpaceID:              "pantheon",
			ChangeID:             "kmno1234",
			Title:                "Ready change",
			Status:               brain.ForgeStatusReady,
			BehaviorChanged:      true,
			Additions:            12,
			Deletions:            2,
			DiffAST:              "+AST_NODE_ADDED",
			DiffText:             "+RAW_LINE_ADDED",
			PreviewURL:           "/preview/chg-1/",
			ScreenshotArtifactID: "art-shot-1",
			Files:                map[string]string{"hello.txt": "hello forge"},
		},
		{
			ID:          "chg-2",
			SpaceID:     "pantheon",
			ChangeID:    "pqrs5678",
			Title:       "Landed change",
			Status:      brain.ForgeStatusLanded,
			PreLandOpID: "op-land-1",
		},
		{
			ID:          "chg-3",
			SpaceID:     "api",
			ChangeID:    "tuvw9012",
			Title:       "Conflicted change",
			Status:      brain.ForgeStatusConflict,
			HasConflict: true,
		},
		{
			ID:       "chg-4",
			SpaceID:  "worker",
			ChangeID: "wxyz3456",
			RunID:    "run-9",
			Title:    "Forging change",
			Status:   brain.ForgeStatusForging,
		},
	}

	// Pre-populate Kitty cache for screenshot thumbnail and verify inline Kitty APC G renders in inspector.
	g := computeForgeGeo(len(m.forgeChanges), 0, m.bodyTopY(), 120, 34-m.bodyTopY()-3, false)
	maxCols := inlineImageMaxCols(g.detailW)
	seq, cols, rows, ow, oh, kerr := RenderKittyThumbnail(pngBuf.Bytes(), kittyImageIDForArtifact("art-shot-1"), maxCols, kittyMaxRows)
	if kerr != nil {
		t.Fatalf("RenderKittyThumbnail failed: %v", kerr)
	}
	m.kittyCache.Put(kittyImgCacheKey{artifactID: "art-shot-1", maxCols: maxCols}, kittyImgEntry{
		seq: seq, cols: cols, rows: rows, origW: ow, origH: oh, filename: "preview.png",
	})
	rawView := m.View()
	if !strings.Contains(rawView, "\x1b_Ga=T") || !strings.Contains(stripOSCAndCSI(rawView), "preview.png") {
		t.Fatalf("expected inline Kitty Graphics screenshot in Forge inspector")
	}

	// 1. Toggle AST diff <-> Raw diff with 'v'.
	if !strings.Contains(stripOSCAndCSI(rawView), "AST_NODE_ADDED") {
		t.Fatalf("expected AST diff shown by default")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'v'}})
	m = updated.(Model)
	if !m.forgeShowRawDiff || !strings.Contains(stripOSCAndCSI(m.View()), "RAW_LINE_ADDED") {
		t.Fatalf("expected 'v' to toggle to Raw diff")
	}

	// 2. Interactive Export with 'e' -> edit dest -> Enter preserves folders without touching cwd.
	exportDir := filepath.Join(t.TempDir(), "exported-space")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	m = updated.(Model)
	if !m.forgeExportMode || m.forgeExportInput != "~/Downloads/pantheon/pantheon/" {
		t.Fatalf("expected 'e' to open Export prompt with ~/Downloads/pantheon/pantheon/, got mode=%v input=%q", m.forgeExportMode, m.forgeExportInput)
	}
	m.forgeExportInput = exportDir
	updated, exportCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	for _, msg := range runBatchCmds(exportCmd) {
		updated, _ = m.Update(msg)
		m = updated.(Model)
	}
	gotBytes, rerr := os.ReadFile(filepath.Join(exportDir, "hello.txt"))
	if rerr != nil || string(gotBytes) != "hello forge" {
		t.Fatalf("expected 'e' + Enter to export hello.txt to %s, got content=%q err=%v", exportDir, string(gotBytes), rerr)
	}

	// 3. Land to main via 'l' key AND Enter key AND mouse click on Land action button.
	updated, landCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	m = updated.(Model)
	runBatchCmds(landCmd)
	if landHits.Load() != 1 {
		t.Fatalf("expected 'l' to call POST /api/v1/forge/changes/chg-1/land, got %d", landHits.Load())
	}
	m.forgeActionPending = ""
	m.forgeStatusNote = ""
	updated, enterLandCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	runBatchCmds(enterLandCmd)
	if landHits.Load() != 2 {
		t.Fatalf("expected Enter to call Land, got %d", landHits.Load())
	}

	// Mouse click on [l] Land to main action pill.
	m.forgeActionPending = ""
	m.forgeStatusNote = ""
	topY := m.bodyTopY()
	bodyH := 34 - topY - lipglossHeight(m.renderPiFooter(120))
	g = computeForgeGeo(len(m.forgeChanges), 0, topY, 120, bodyH, false)
	_, meta := renderForgeInspectorPane(m.theme, &m, m.forgeChanges[0], g.detailW, g.detailH, "")
	if meta.actionRowY < 0 || len(meta.pills) == 0 || meta.pills[0].ID != "land" {
		t.Fatalf("expected first pill to be 'land', got meta=%+v", meta)
	}
	updated, clickLandCmd := m.Update(tea.MouseMsg{X: g.detailX + 2, Y: g.detailStartY + meta.actionRowY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	runBatchCmds(clickLandCmd)
	if landHits.Load() != 3 {
		t.Fatalf("expected mouse click on Land pill to trigger Land, got %d", landHits.Load())
	}

	// 4. Navigate to chg-2 (landed) via 'j' and Undo with 'u'.
	m.forgeActionPending, m.forgeStatusNote = "", ""
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = updated.(Model)
	if m.forgeIdx != 1 {
		t.Fatalf("expected 'j' to move forgeIdx to 1, got %d", m.forgeIdx)
	}
	updated, undoCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
	m = updated.(Model)
	runBatchCmds(undoCmd)
	if undoHits.Load() != 1 {
		t.Fatalf("expected 'u' to call POST /api/v1/forge/changes/chg-2/undo, got %d", undoHits.Load())
	}

	// 5. Navigate to chg-3 (conflict) -> Resolve with 'r' and Abandon with 'a'.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = updated.(Model)
	updated, resolveCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	m = updated.(Model)
	runBatchCmds(resolveCmd)
	if resolveHits.Load() != 1 {
		t.Fatalf("expected 'r' on conflict change to call Resolve, got %d", resolveHits.Load())
	}
	updated, abandonCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	m = updated.(Model)
	runBatchCmds(abandonCmd)
	if abandonHits.Load() != 1 {
		t.Fatalf("expected 'a' to call Abandon, got %d", abandonHits.Load())
	}

	// 6. Navigate to chg-4 (forging) -> Step Rail fetches, 's' Steer and 'x' Cancel work.
	updated, stepCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = updated.(Model)
	for _, msg := range runBatchCmds(stepCmd) {
		updated, _ = m.Update(msg)
		m = updated.(Model)
	}
	if stepsHits.Load() != 1 || !strings.Contains(stripOSCAndCSI(m.View()), "Wiring living inspector") {
		t.Fatalf("expected live Step Rail for forging change, stepsHits=%d", stepsHits.Load())
	}
	// Steer with 's' -> type note -> Enter.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	m = updated.(Model)
	if !m.forgeSteerMode {
		t.Fatal("expected 's' on forging change to open steer input")
	}
	m.forgeSteerInput = "use table tests"
	updated, steerCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	runBatchCmds(steerCmd)
	if steerHits.Load() != 1 {
		t.Fatalf("expected Enter in steer mode to POST /steer, got %d", steerHits.Load())
	}
	// Cancel with 'x' -> confirm with 'y'.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m = updated.(Model)
	if !m.forgeCancelConfirm {
		t.Fatal("expected 'x' on forging change to open cancel confirmation")
	}
	updated, cancelCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	m = updated.(Model)
	runBatchCmds(cancelCmd)
	if cancelHits.Load() != 1 {
		t.Fatalf("expected 'y' in cancel confirm to POST /cancel, got %d", cancelHits.Load())
	}

	// 7. Realtime forge_updated pulse immediately reloads Forge changes + active Step Rail!
	beforeList := listHits.Load()
	beforeSteps := stepsHits.Load()
	updated, pulseCmd := m.Update(realtimePulseMsg{pulse: RealtimePulse{Kind: brain.PulseForgeUpdated, ProjectID: "worker", ID: "chg-4"}})
	m = updated.(Model)
	runBatchCmds(pulseCmd)
	if listHits.Load() != beforeList+1 {
		t.Fatalf("expected forge_updated pulse to reload Forge changes, got delta=%d", listHits.Load()-beforeList)
	}
	if stepsHits.Load() != beforeSteps+1 {
		t.Fatalf("expected forge_updated pulse on forging change to refresh Step Rail, got delta=%d", stepsHits.Load()-beforeSteps)
	}
}

func TestSanctuaryReflectsLiveForgeState(t *testing.T) {
	m := NewModel(nil, "")
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)
	m.items = nil

	// 1. When a Change is forging: empty Stream Basilica AND full-screen Sanctuary show bright cyan Forging: <title>.
	updated, _ = m.Update(forgeChangesMsg{changes: []brain.ForgeChange{
		{ID: "c1", SpaceID: "pantheon", Title: "Build Forge Graph", Status: brain.ForgeStatusForging},
		{ID: "c2", SpaceID: "pantheon", Title: "Pending gate", Status: brain.ForgeStatusReady},
	}})
	m = updated.(Model)
	streamPlain := stripOSCAndCSI(m.View())
	if !strings.Contains(streamPlain, "Forging: Build Forge Graph") {
		t.Fatalf("expected empty Stream Basilica to show 'Forging: Build Forge Graph', got:\n%s", streamPlain)
	}

	m.sanctuaryActive = true
	sancPlain := stripOSCAndCSI(m.View())
	if !strings.Contains(sancPlain, "Forging: Build Forge Graph") {
		t.Fatalf("expected full-screen Sanctuary to show 'Forging: Build Forge Graph', got:\n%s", sancPlain)
	}
	m.sanctuaryActive = false

	// 2. When no Change is forging but 1 Change is ready -> singular '1 change ready in Forge' + warm amber dome.
	updated, _ = m.Update(forgeChangesMsg{changes: []brain.ForgeChange{
		{ID: "c2", SpaceID: "pantheon", Title: "Pending gate", Status: brain.ForgeStatusReady},
	}})
	m = updated.(Model)
	streamReady1 := m.View()
	if !strings.Contains(stripOSCAndCSI(streamReady1), "1 change ready in Forge") {
		t.Fatalf("expected '1 change ready in Forge' in empty Stream Sanctuary, got:\n%s", stripOSCAndCSI(streamReady1))
	}

	// 3. When 2 Changes are gate/ready -> plural '2 changes ready in Forge'.
	updated, _ = m.Update(forgeChangesMsg{changes: []brain.ForgeChange{
		{ID: "c2", SpaceID: "pantheon", Title: "Gate review", Status: brain.ForgeStatusGate},
		{ID: "c3", SpaceID: "api", Title: "Ready fix", Status: brain.ForgeStatusReady},
	}})
	m = updated.(Model)
	streamReady2 := stripOSCAndCSI(m.View())
	if !strings.Contains(streamReady2, "2 changes ready in Forge") {
		t.Fatalf("expected '2 changes ready in Forge' in empty Stream Sanctuary, got:\n%s", streamReady2)
	}
	m.sanctuaryActive = true
	if !strings.Contains(stripOSCAndCSI(m.View()), "2 changes ready in Forge") {
		t.Fatalf("expected '2 changes ready in Forge' in full-screen Sanctuary")
	}
}

func TestForgeXRayClientToggleRenderClickAndRealtimePulse(t *testing.T) {
	var xrayHits1, xrayHits2 atomic.Int32
	baseTime := time.Date(2026, 12, 15, 14, 5, 9, 0, time.UTC)
	readyEvents := []brain.ForgeXRayEvent{
		{
			ID:        "xr-1",
			ChangeID:  "chg-ready",
			RunID:     "run-1",
			Source:    "tetragon",
			Kind:      "exec",
			Binary:    "/usr/bin/go",
			Target:    "test ./internal/tui",
			Detail:    "pid 412 exited 0",
			CreatedAt: baseTime,
		},
		{
			ID:        "xr-2",
			ChangeID:  "chg-ready",
			RunID:     "run-1",
			Source:    "kernel",
			Kind:      "file",
			Binary:    "/usr/bin/go",
			Target:    "/workspace/forge.go",
			Detail:    "open O_WRONLY",
			CreatedAt: baseTime.Add(time.Second),
		},
		{
			ID:        "xr-3",
			ChangeID:  "chg-ready",
			RunID:     "run-1",
			Source:    "worker",
			Kind:      "net",
			Binary:    "/usr/bin/curl",
			Target:    "proxy.golang.org:443",
			Detail:    "tls egress allowed",
			CreatedAt: baseTime.Add(2 * time.Second),
		},
		{
			ID:        "xr-4",
			ChangeID:  "chg-ready",
			RunID:     "run-1",
			Source:    "tetragon",
			Kind:      "blocked",
			Binary:    "/usr/bin/curl",
			Target:    "169.254.169.254:80",
			Detail:    "SIGKILL metadata egress blocked",
			CreatedAt: baseTime.Add(3 * time.Second),
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/forge/changes/chg-ready/xray":
			xrayHits1.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"events": readyEvents})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/forge/changes/chg-forging/xray":
			xrayHits2.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"events": []brain.ForgeXRayEvent{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/forge/changes":
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": []brain.ForgeChange{
				{ID: "chg-ready", SpaceID: "pantheon", ChangeID: "abcd1234", Title: "Ready X-Ray change", Status: brain.ForgeStatusReady},
				{ID: "chg-forging", SpaceID: "pantheon", ChangeID: "efgh5678", RunID: "run-99", Title: "Forging X-Ray change", Status: brain.ForgeStatusForging},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/runs/run-99/steps":
			_ = json.NewEncoder(w).Encode(map[string]any{"steps": []brain.RunStep{}, "steers": []brain.RunSteer{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/status":
			_ = json.NewEncoder(w).Encode(&StatusPayload{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. Verify ListForgeXRay REST client call directly.
	cli := NewClient(srv.URL, "tok")
	gotEvents, err := cli.ListForgeXRay(context.Background(), "chg-ready")
	if err != nil || len(gotEvents) != 4 || gotEvents[3].Kind != "blocked" {
		t.Fatalf("expected ListForgeXRay to return 4 events with blocked event, got events=%+v err=%v", gotEvents, err)
	}
	if xrayHits1.Load() != 1 {
		t.Fatalf("expected 1 xray hit from direct client call, got %d", xrayHits1.Load())
	}

	m := NewModel(cli, "")
	m.activeTab = TabForge
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)
	m.forgeChanges = []brain.ForgeChange{
		{
			ID:       "chg-ready",
			SpaceID:  "pantheon",
			ChangeID: "abcd1234",
			Title:    "Ready X-Ray change",
			Status:   brain.ForgeStatusReady,
			DiffText: "+ready diff line",
		},
		{
			ID:       "chg-forging",
			SpaceID:  "pantheon",
			ChangeID: "efgh5678",
			RunID:    "run-99",
			Title:    "Forging X-Ray change",
			Status:   brain.ForgeStatusForging,
		},
	}

	// Header shows right-aligned view tabs "Diff  Steps  X-Ray".
	initialPlain := stripOSCAndCSI(m.View())
	for _, want := range []string{"Diff  Steps  X-Ray", "l Land"} {
		if !strings.Contains(initialPlain, want) {
			t.Fatalf("expected ready Forge view to contain %q, got:\n%s", want, initialPlain)
		}
	}

	// 2. Pressing 'x' on a ready change switches inspector into X-Ray mode and renders all 4 event kinds cleanly.
	updated, xrayCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m = updated.(Model)
	if !m.forgeXRayMode || m.forgeCancelConfirm {
		t.Fatalf("expected 'x' on ready change to enable X-Ray without cancel confirm, xray=%v cancel=%v", m.forgeXRayMode, m.forgeCancelConfirm)
	}
	for _, msg := range runBatchCmds(xrayCmd) {
		updated, _ = m.Update(msg)
		m = updated.(Model)
	}
	if xrayHits1.Load() != 2 {
		t.Fatalf("expected 'x' toggle to call ListForgeXRay, got hits=%d", xrayHits1.Load())
	}
	xrayPlain := stripOSCAndCSI(m.View())
	for _, want := range []string{
		"Kernel X-Ray",
		"14:05:09",
		"EXEC",
		"[tetragon]",
		"/usr/bin/go",
		"test ./internal/tui",
		"pid 412 exited 0",
		"FILE",
		"[kernel]",
		"/workspace/forge.go",
		"NET",
		"[worker]",
		"proxy.golang.org:443",
		"⊘ BLOCKED",
		"169.254.169.254:80",
		"SIGKILL metadata egress blocked",
	} {
		if !strings.Contains(xrayPlain, want) {
			t.Fatalf("expected X-Ray view to contain %q, got:\n%s", want, xrayPlain)
		}
	}
	for _, forbidden := range []string{"·", "—", "–"} {
		if strings.Contains(xrayPlain, forbidden) {
			t.Fatalf("X-Ray view must not contain %q, got:\n%s", forbidden, xrayPlain)
		}
	}

	// 3. Realtime forge_updated pulse while X-Ray is active immediately refreshes X-Ray events.
	beforePulse := xrayHits1.Load()
	updated, pulseCmd := m.Update(realtimePulseMsg{pulse: RealtimePulse{Kind: brain.PulseForgeUpdated, ProjectID: "pantheon", ID: "chg-ready"}})
	m = updated.(Model)
	runBatchCmds(pulseCmd)
	if xrayHits1.Load() != beforePulse+1 {
		t.Fatalf("expected forge_updated pulse to refresh X-Ray events, got delta=%d", xrayHits1.Load()-beforePulse)
	}

	// 4. Navigating to forging change via 'j' refreshes X-Ray for the new selection and shows calm empty state.
	updated, navCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = updated.(Model)
	for _, msg := range runBatchCmds(navCmd) {
		updated, _ = m.Update(msg)
		m = updated.(Model)
	}
	if xrayHits2.Load() != 1 {
		t.Fatalf("expected moving selection while in X-Ray mode to fetch chg-forging xray, got %d", xrayHits2.Load())
	}
	forgingXRayPlain := stripOSCAndCSI(m.View())
	for _, want := range []string{"Diff  Steps  X-Ray", "No kernel X-Ray events recorded for this change"} {
		if !strings.Contains(forgingXRayPlain, want) {
			t.Fatalf("expected forging X-Ray view to contain %q, got:\n%s", want, forgingXRayPlain)
		}
	}

	// 5. Pressing 'X' (Shift+X) while forging toggles X-Ray OFF and back ON without triggering cancel.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'X'}})
	m = updated.(Model)
	if m.forgeXRayMode || m.forgeCancelConfirm {
		t.Fatalf("expected 'X' on forging change to turn off X-Ray without cancel confirm, xray=%v cancel=%v", m.forgeXRayMode, m.forgeCancelConfirm)
	}
	updated, shiftOnCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'X'}})
	m = updated.(Model)
	if !m.forgeXRayMode || m.forgeCancelConfirm {
		t.Fatalf("expected second 'X' on forging change to turn on X-Ray without cancel confirm, xray=%v cancel=%v", m.forgeXRayMode, m.forgeCancelConfirm)
	}
	for _, msg := range runBatchCmds(shiftOnCmd) {
		updated, _ = m.Update(msg)
		m = updated.(Model)
	}

	// 6. Hovering and clicking hitbox "forge:act:xray" in inspector header toggles X-Ray mode.
	topY := m.bodyTopY()
	bodyH := 34 - topY - lipglossHeight(m.renderPiFooter(120))
	g := computeForgeGeo(len(m.forgeChanges), m.forgeIdx, topY, 120, bodyH, false)
	_, meta := renderForgeInspectorPane(m.theme, &m, m.forgeChanges[m.forgeIdx], g.detailW, g.detailH, "")
	if meta.xrayRowY < 0 || meta.xrayX2 <= meta.xrayX1 {
		t.Fatalf("expected valid header xray toggle hitbox, got meta=%+v", meta)
	}
	clickX := g.detailX + meta.xrayX1 + 1
	clickY := g.detailStartY + meta.xrayRowY
	if gotHover := m.forgeHoverAt(clickX, clickY, topY, 120, 34); gotHover != "forge:act:xray" {
		t.Fatalf("expected hover target 'forge:act:xray' at (%d,%d), got %q", clickX, clickY, gotHover)
	}
	updated, _ = m.Update(tea.MouseMsg{X: clickX, Y: clickY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if m.forgeXRayMode {
		t.Fatalf("expected clicking forge:act:xray hitbox to toggle X-Ray off")
	}
	// Recompute geometry (status note may still be present) and click again to toggle X-Ray back ON.
	g = computeForgeGeo(len(m.forgeChanges), m.forgeIdx, topY, 120, bodyH, false)
	_, meta = renderForgeInspectorPane(m.theme, &m, m.forgeChanges[m.forgeIdx], g.detailW, g.detailH, "")
	clickX = g.detailX + meta.xrayX1 + 1
	clickY = g.detailStartY + meta.xrayRowY
	updated, clickOnCmd := m.Update(tea.MouseMsg{X: clickX, Y: clickY, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.forgeXRayMode {
		t.Fatalf("expected second click on forge:act:xray hitbox to toggle X-Ray on")
	}
	runBatchCmds(clickOnCmd)
}

func TestForgeFreezeResumeCheckpointsForkAndHitzones(t *testing.T) {
	var (
		freezeForgingHits atomic.Int32
		freezeReadyHits   atomic.Int32
		resumeHits        atomic.Int32
		checkpointHits    atomic.Int32
		forkHits          atomic.Int32
		listHits          atomic.Int32
		lastForkReq       atomic.Pointer[ForgeForkRequest]
		forkedCreated     atomic.Bool
	)

	t0 := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	checkpoints := []brain.ForgeCheckpoint{
		{
			ID:         "cp-old",
			ChangeID:   "chg-frozen",
			RunID:      "run-frozen",
			StepNum:    2,
			Kind:       "workspace",
			Blake3Hash: "1111222233334444",
			SizeBytes:  4096,
			CreatedAt:  t0,
		},
		{
			ID:         "cp-latest",
			ChangeID:   "chg-frozen",
			RunID:      "run-frozen",
			StepNum:    4,
			Kind:       "criu",
			Blake3Hash: "9f86d081884c7d659a2f",
			JJOpID:     "op-freeze-4",
			SizeBytes:  1048576,
			CreatedAt:  t0.Add(2 * time.Minute),
		},
	}

	baseChanges := func() []brain.ForgeChange {
		changes := []brain.ForgeChange{
			{
				ID:       "chg-forging",
				SpaceID:  "pantheon",
				ChangeID: "frg11111",
				RunID:    "run-forging",
				Title:    "Compile CRIU bridge",
				Status:   brain.ForgeStatusForging,
			},
			{
				ID:       "chg-ready",
				SpaceID:  "pantheon",
				ChangeID: "rdy22222",
				Title:    "Wire checkpoint API",
				Status:   brain.ForgeStatusReady,
				DiffText: "+freeze endpoint",
			},
			{
				ID:       "chg-frozen",
				SpaceID:  "pantheon",
				ChangeID: "frz33333",
				RunID:    "run-frozen",
				Title:    "Paused worker snapshot",
				Status:   brain.ForgeStatusFrozen,
				DiffText: "+paused state",
			},
		}
		if forkedCreated.Load() {
			changes = append(changes, brain.ForgeChange{
				ID:        "chg-forked-1",
				SpaceID:   "pantheon",
				ChangeID:  "frk44444",
				ParentIDs: []string{"chg-frozen"},
				Title:     "Forked sibling run",
				Status:    brain.ForgeStatusForging,
			})
		}
		return changes
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/forge/changes":
			listHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": baseChanges()})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/forge/changes/chg-forging/freeze":
			freezeForgingHits.Add(1)
			_ = json.NewEncoder(w).Encode(ForgeFreezeResult{
				Change:     brain.ForgeChange{ID: "chg-forging", Status: brain.ForgeStatusFrozen},
				Checkpoint: &brain.ForgeCheckpoint{ID: "cp-f1", ChangeID: "chg-forging", StepNum: 3, Kind: "criu", Blake3Hash: "abcdef1234567890", CreatedAt: t0},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/forge/changes/chg-ready/freeze":
			freezeReadyHits.Add(1)
			_ = json.NewEncoder(w).Encode(ForgeFreezeResult{
				Change:     brain.ForgeChange{ID: "chg-ready", Status: brain.ForgeStatusFrozen},
				Checkpoint: &brain.ForgeCheckpoint{ID: "cp-r1", ChangeID: "chg-ready", StepNum: 1, Kind: "workspace", Blake3Hash: "fedcba9876543210", CreatedAt: t0},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/forge/changes/chg-frozen/resume":
			resumeHits.Add(1)
			_ = json.NewEncoder(w).Encode(ForgeFreezeResult{
				Change:     brain.ForgeChange{ID: "chg-frozen", Status: brain.ForgeStatusForging},
				Checkpoint: &checkpoints[1],
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/forge/changes/chg-frozen/checkpoints":
			checkpointHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"checkpoints": checkpoints})
		case r.Method == http.MethodGet && (r.URL.Path == "/api/v1/forge/changes/chg-forging/checkpoints" || r.URL.Path == "/api/v1/forge/changes/chg-ready/checkpoints"):
			_ = json.NewEncoder(w).Encode(map[string]any{"checkpoints": []brain.ForgeCheckpoint{}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/forge/changes/chg-frozen/fork":
			forkHits.Add(1)
			var req ForgeForkRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			lastForkReq.Store(&req)
			forkedCreated.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"change": brain.ForgeChange{
					ID:        "chg-forked-1",
					SpaceID:   "pantheon",
					ChangeID:  "frk44444",
					ParentIDs: []string{"chg-frozen"},
					Title:     "Forked sibling run",
					Status:    brain.ForgeStatusForging,
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/runs/run-forging/steps":
			_ = json.NewEncoder(w).Encode(map[string]any{"steps": []brain.RunStep{}, "steers": []brain.RunSteer{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/status":
			_ = json.NewEncoder(w).Encode(&StatusPayload{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "tok")

	// 1. Verify REST client methods directly.
	gotCPs, err := cli.ListForgeCheckpoints(context.Background(), "chg-frozen")
	if err != nil || len(gotCPs) != 2 || gotCPs[1].Kind != "criu" {
		t.Fatalf("expected ListForgeCheckpoints to return 2 checkpoints, got cps=%+v err=%v", gotCPs, err)
	}

	// 2. Frozen-only Forge state keeps top bar & Sanctuary calm (no pulsing cyan or attention badge).
	calmModel := NewModel(cli, "")
	updated, _ := calmModel.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	calmModel = updated.(Model)
	calmModel.items = nil
	calmModel.forgeChanges = []brain.ForgeChange{
		{ID: "chg-frozen", SpaceID: "pantheon", ChangeID: "frz33333", Title: "Paused worker snapshot", Status: brain.ForgeStatusFrozen},
	}
	if forgingN, attentionN := calmModel.forgeCounts(); forgingN != 0 || attentionN != 0 {
		t.Fatalf("expected frozen change to keep forgeCounts calm (0,0), got (%d,%d)", forgingN, attentionN)
	}
	topL, topR, zones := calmModel.topBarLayout(120)
	plainTop := stripOSCAndCSI(topL + "  " + topR)
	if len(zones) != 5 || strings.Contains(plainTop, "active") || strings.Contains(plainTop, "Forge ›") || strings.Contains(plainTop, "Forge »") {
		t.Fatalf("expected calm top bar for frozen-only Forge, got zones=%d top=%q", len(zones), plainTop)
	}
	if ft, rc := calmModel.forgeSanctuaryState(); ft != "" || rc != 0 {
		t.Fatalf("expected calm sanctuary state for frozen-only Forge, got title=%q ready=%d", ft, rc)
	}
	calmModel.sanctuaryActive = true
	calmSanc := stripOSCAndCSI(calmModel.View())
	if strings.Contains(calmSanc, "Forging:") || strings.Contains(calmSanc, "ready in Forge") {
		t.Fatalf("expected full-screen Sanctuary to stay quiet for frozen change, got:\n%s", calmSanc)
	}

	// 3. Frozen status renders ⏸ glyph in both graph and inspector, paused 0 MB RAM subtitle, and latest checkpoint summary.
	m := NewModel(cli, "")
	m.activeTab = TabForge
	updated, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)
	m.forgeChanges = baseChanges()
	m.forgeIdx = 2 // chg-frozen

	// Prefetch checkpoints for selected frozen change.
	for _, msg := range runBatchCmds(m.maybePrefetchForgeDetails()) {
		updated, _ = m.Update(msg)
		m = updated.(Model)
	}
	if checkpointHits.Load() < 2 {
		t.Fatalf("expected maybePrefetchForgeDetails to call ListForgeCheckpoints, hits=%d", checkpointHits.Load())
	}

	viewPlain := stripOSCAndCSI(m.View())
	if strings.Count(viewPlain, "⏸") < 2 {
		t.Fatalf("expected ⏸ glyph in both Change Graph and Inspector, got:\n%s", viewPlain)
	}
	for _, want := range []string{
		"FROZEN",
		"paused 0 MB RAM",
		"checkpoint criu  blake3:9f86d081",
		"z Resume",
		"f Fork",
	} {
		if !strings.Contains(viewPlain, want) {
			t.Fatalf("expected frozen Forge view to contain %q, got:\n%s", want, viewPlain)
		}
	}
	for _, forbidden := range []string{"·", "—", "–", "…", "..."} {
		if strings.Contains(viewPlain, forbidden) {
			t.Fatalf("Forge view must not contain %q, got:\n%s", forbidden, viewPlain)
		}
	}

	// 4. Pressing 'z' on forging change calls /freeze, on ready change calls /freeze, on frozen change calls /resume.
	m.forgeIdx = 0 // chg-forging
	updated, freezeCmd1 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}})
	m = updated.(Model)
	runBatchCmds(freezeCmd1)
	if freezeForgingHits.Load() != 1 {
		t.Fatalf("expected 'z' on forging change to POST /freeze, got %d", freezeForgingHits.Load())
	}

	m.forgeIdx = 1 // chg-ready
	m.forgeActionPending, m.forgeStatusNote = "", ""
	updated, freezeCmd2 := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}})
	m = updated.(Model)
	runBatchCmds(freezeCmd2)
	if freezeReadyHits.Load() != 1 {
		t.Fatalf("expected 'z' on ready change to POST /freeze, got %d", freezeReadyHits.Load())
	}

	m.forgeIdx = 2 // chg-frozen
	m.forgeActionPending, m.forgeStatusNote = "", ""
	updated, resumeCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'z'}})
	m = updated.(Model)
	runBatchCmds(resumeCmd)
	if resumeHits.Load() != 1 {
		t.Fatalf("expected 'z' on frozen change to POST /resume, got %d", resumeHits.Load())
	}

	// 5. Click hitzones forge:act:freeze, forge:act:resume, forge:act:fork all hover and click cleanly.
	findPill := func(pills []forgeActionPill, id string) forgeActionPill {
		t.Helper()
		for _, p := range pills {
			if p.ID == id {
				return p
			}
		}
		t.Fatalf("pill %q not found in %+v", id, pills)
		return forgeActionPill{}
	}

	topY := m.bodyTopY()
	bodyH := 34 - topY - lipglossHeight(m.renderPiFooter(120))

	// 5a. Click forge:act:freeze on ready change.
	m.forgeIdx = 1
	m.forgeActionPending, m.forgeStatusNote = "", ""
	g := computeForgeGeo(len(m.forgeChanges), m.forgeIdx, topY, 120, bodyH, false)
	_, meta := renderForgeInspectorPane(m.theme, &m, m.forgeChanges[m.forgeIdx], g.detailW, g.detailH, "")
	freezePill := findPill(meta.pills, "freeze")
	fx, fy := g.detailX+freezePill.X1+1, g.detailStartY+freezePill.Row
	if got := m.forgeHoverAt(fx, fy, topY, 120, 34); got != "forge:act:freeze" {
		t.Fatalf("expected hover 'forge:act:freeze', got %q", got)
	}
	updated, clickFreezeCmd := m.Update(tea.MouseMsg{X: fx, Y: fy, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	runBatchCmds(clickFreezeCmd)
	if freezeReadyHits.Load() != 2 {
		t.Fatalf("expected clicking forge:act:freeze to POST /freeze, got %d", freezeReadyHits.Load())
	}

	// 5b. Click forge:act:resume on frozen change.
	m.forgeIdx = 2
	m.forgeActionPending, m.forgeStatusNote = "", ""
	g = computeForgeGeo(len(m.forgeChanges), m.forgeIdx, topY, 120, bodyH, false)
	_, meta = renderForgeInspectorPane(m.theme, &m, m.forgeChanges[m.forgeIdx], g.detailW, g.detailH, "")
	resumePill := findPill(meta.pills, "resume")
	rx, ry := g.detailX+resumePill.X1+1, g.detailStartY+resumePill.Row
	if got := m.forgeHoverAt(rx, ry, topY, 120, 34); got != "forge:act:resume" {
		t.Fatalf("expected hover 'forge:act:resume', got %q", got)
	}
	updated, clickResumeCmd := m.Update(tea.MouseMsg{X: rx, Y: ry, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	runBatchCmds(clickResumeCmd)
	if resumeHits.Load() != 2 {
		t.Fatalf("expected clicking forge:act:resume to POST /resume, got %d", resumeHits.Load())
	}

	// 5c. Click forge:act:fork on frozen change opens inline fork prompt.
	m.forgeActionPending, m.forgeStatusNote = "", ""
	g = computeForgeGeo(len(m.forgeChanges), m.forgeIdx, topY, 120, bodyH, false)
	_, meta = renderForgeInspectorPane(m.theme, &m, m.forgeChanges[m.forgeIdx], g.detailW, g.detailH, "")
	forkPill := findPill(meta.pills, "fork")
	kx, ky := g.detailX+forkPill.X1+1, g.detailStartY+forkPill.Row
	if got := m.forgeHoverAt(kx, ky, topY, 120, 34); got != "forge:act:fork" {
		t.Fatalf("expected hover 'forge:act:fork', got %q", got)
	}
	updated, _ = m.Update(tea.MouseMsg{X: kx, Y: ky, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	m = updated.(Model)
	if !m.forgeForkMode || m.forgeForkStepNum != 4 {
		t.Fatalf("expected clicking forge:act:fork to open inline Fork prompt at step 4, got mode=%v step=%d", m.forgeForkMode, m.forgeForkStepNum)
	}
	// Esc closes fork prompt cleanly.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.forgeForkMode {
		t.Fatal("expected Esc to close inline Fork prompt")
	}

	// 6. Pressing 'f' opens inline Fork prompt, accepts model | note + Enter, calls /fork, refreshes changes, and selects the newly forked sibling.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	m = updated.(Model)
	if !m.forgeForkMode {
		t.Fatal("expected 'f' key to open inline Fork prompt")
	}
	forkPromptPlain := stripOSCAndCSI(m.View())
	for _, want := range []string{"Fork at step 4", "model (optional):", "Enter fork  Esc cancel"} {
		if !strings.Contains(forkPromptPlain, want) {
			t.Fatalf("expected inline Fork prompt to contain %q, got:\n%s", want, forkPromptPlain)
		}
	}
	for _, forbidden := range []string{"·", "—", "–", "…", "..."} {
		if strings.Contains(forkPromptPlain, forbidden) {
			t.Fatalf("inline Fork prompt must not contain %q, got:\n%s", forbidden, forkPromptPlain)
		}
	}
	// Type "claude-opus | try streaming parser" and press Enter.
	for _, r := range "claude-opus | try streaming parser" {
		updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = updated.(Model)
	}
	beforeLists := listHits.Load()
	updated, forkCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.forgeForkMode {
		t.Fatal("expected Enter in Fork prompt to close prompt")
	}
	// Pump forkActionDoneMsg -> cmdFetchForgeChanges -> forgeChangesMsg.
	for _, msg := range runBatchCmds(forkCmd) {
		var followCmd tea.Cmd
		updated, followCmd = m.Update(msg)
		m = updated.(Model)
		for _, subMsg := range runBatchCmds(followCmd) {
			updated, _ = m.Update(subMsg)
			m = updated.(Model)
		}
	}
	if forkHits.Load() != 1 {
		t.Fatalf("expected Enter in Fork prompt to POST /fork, got %d", forkHits.Load())
	}
	req := lastForkReq.Load()
	if req == nil || req.StepNum != 4 || req.Model != "claude-opus" || req.PromptNote != "try streaming parser" {
		t.Fatalf("unexpected ForkForgeChange payload: %+v", req)
	}
	if listHits.Load() <= beforeLists {
		t.Fatalf("expected fork completion to refresh Forge changes")
	}
	sel := m.selectedForgeChange()
	if sel == nil || sel.ID != "chg-forked-1" {
		t.Fatalf("expected newly forked sibling 'chg-forked-1' to be selected after refresh, got %+v", sel)
	}
	if !strings.Contains(m.forgeStatusNote, "Forked") {
		t.Fatalf("expected confirmation notice after fork, got %q", m.forgeStatusNote)
	}
}

func TestForgePaneClampingCJKEmojiAndLeftColumnIntact(t *testing.T) {
	theme := DefaultTheme()
	leftW, rightW := 24, 30
	leftLines := []string{
		theme.ForgeEdgeWarn + " " + theme.AsstLabel.Render("世界測試 ✅🔥 超長標題不應該溢出左邊界"),
		theme.ForgeEdgeOK + " " + theme.MetaText.Render("api  +120 -5  2m ago"),
		theme.ForgeEdgeForgingA + " " + theme.TextStyle.Render("Normal ASCII row"),
	}
	rightLines := []string{
		theme.ForgeBandTitle.Render("右欄世界測試 ✅🔥 非常長的內容絕對不能蓋掉左邊欄位或超出視窗寬度"),
		theme.DiffAddTint.Render("+ func Handle世界測試() { return \"✅🔥\" + strings.Repeat(\"界\", 40) }"),
		theme.DiffDelTint.Render("- old 世界測試 line ✅🔥"),
	}

	joined := joinForgePanes(leftLines, rightLines, leftW, rightW, "│")
	rows := strings.Split(joined, "\n")
	if len(rows) != 3 {
		t.Fatalf("expected 3 joined rows, got %d", len(rows))
	}
	for i, row := range rows {
		if w := ansi.StringWidth(row); w > leftW+1+rightW {
			t.Fatalf("row %d overflowed max width %d: got %d (%q)", i, leftW+1+rightW, w, stripOSCAndCSI(row))
		}
		plain := stripOSCAndCSI(row)
		leftPart, _, ok := strings.Cut(plain, "│")
		if !ok {
			t.Fatalf("row %d missing vertical divider: %q", i, plain)
		}
		if lw := ansi.StringWidth(leftPart); lw != leftW {
			t.Fatalf("row %d left column width = %d, want exact %d (%q)", i, lw, leftW, leftPart)
		}
		if !strings.HasPrefix(leftPart, "▌ ") {
			t.Fatalf("row %d left column status edge corrupted: %q", i, leftPart)
		}
	}

	// Verify clampPaneLine directly on odd boundary with double-width CJK and emoji.
	clamped := clampPaneLine("世界測試✅🔥ABC", 7)
	if w := ansi.StringWidth(clamped); w > 7 {
		t.Fatalf("clampPaneLine exceeded width 7: got %d (%q)", w, clamped)
	}

	// Full RenderForgeView with wide CJK and emoji titles and diffs must stay within terminal width.
	m := NewModel(nil, "")
	m.activeTab = TabForge
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 110, Height: 30})
	m = updated.(Model)
	m.forgeChanges = []brain.ForgeChange{
		{
			ID:        "chg-cjk",
			SpaceID:   "global-cn",
			Title:     "世界測試 ✅🔥 超長標題與多語系支援測試案例",
			Summary:   "驗證左右面板在寬字元與表情符號下完全隔離 ✅🔥",
			Status:    brain.ForgeStatusReady,
			Additions: 42,
			Deletions: 3,
			DiffText:  "--- a/internal/store/世界測試.go\n+++ b/internal/store/世界測試.go\n@@ -1,2 +1,3 @@\n-old\n+new 世界測試 ✅🔥 " + strings.Repeat("測", 80),
			UpdatedAt: time.Now().Add(-45 * time.Second),
		},
	}
	bodyH := 30 - m.bodyTopY() - lipglossHeight(m.renderPiFooter(110))
	rendered, _ := RenderForgeView(m.theme, &m, 110, bodyH)
	for i, ln := range strings.Split(rendered, "\n") {
		if w := ansi.StringWidth(ln); w > 110 {
			t.Fatalf("RenderForgeView line %d overflowed width 110: got %d (%q)", i, w, stripOSCAndCSI(ln))
		}
	}
}

func TestForgePlatinumHeaderBandBracketFreeActionsAndRichDiff(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	var rendererBuf bytes.Buffer
	renderer := lipgloss.NewRenderer(&rendererBuf)
	renderer.SetColorProfile(termenv.TrueColor)
	m := NewModel(nil, "")
	m.theme = ThemeByNameWithRenderer("dark", renderer)
	m.nowFn = func() time.Time { return now }
	m.activeTab = TabForge
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)

	rawULID := "01JABCDEFGHJKMNPQRSTVWXYZZ"
	m.forgeChanges = []brain.ForgeChange{
		{
			ID:              rawULID,
			SpaceID:         "todo-go",
			ChangeID:        "01JABCDEFGHJKMNPQRSTVWXY99",
			Title:           "# `todo-go` — Build SQLite CLI\nRequirements:\n- Add list command",
			Summary:         "Implements SQLite storage and CLI flags",
			Status:          brain.ForgeStatusReady,
			BehaviorChanged: true,
			Additions:       257,
			Deletions:       12,
			Files: map[string]string{
				"internal/store/store.go": "package store\n",
				"cmd/todo/main.go":        "package main\n",
			},
			DiffText: "diff --git a/internal/store/store.go b/internal/store/store.go\n" +
				"--- a/internal/store/store.go\n" +
				"+++ b/internal/store/store.go\n" +
				"@@ -10,2 +10,4 @@ func Open() {\n" +
				" context line\n" +
				"-oldLine()\n" +
				"+newLineA()\n" +
				"+newLineB()\n",
			UpdatedAt: now.Add(-2 * time.Minute),
		},
		{
			ID:          "chg-landed",
			SpaceID:     "todo-go",
			ChangeID:    "01JLANDEDCHANGEID000000000",
			Title:       "Seed schema",
			Status:      brain.ForgeStatusLanded,
			PreLandOpID: "op-prev-1",
			UpdatedAt:   now.Add(-45 * time.Second),
		},
	}

	rawView := m.View()
	plain := stripOSCAndCSI(rawView)

	// Basalt surface band emits TrueColor background ANSI (48;2;) for the header band.
	if !strings.Contains(rawView, "48;2;") {
		t.Fatalf("expected subtle Basalt surface fill on Forge inspector header band")
	}

	// Sanitized single-line title, hidden raw ULIDs, relative age, rich per-file diff header, bracket-free actions.
	for _, want := range []string{
		"todo-go - Build SQLite CLI",
		"READY",
		"Diff  Steps  X-Ray",
		"+257 -12",
		"2 files",
		"2m ago",
		"45s ago",
		"l Land",
		"f Fork",
		"z Freeze",
		"e Export",
		"c Clone",
		"v AST",
		"a Abandon",
		"── internal/store/store.go  +2 -1 ──",
		"@@ -10,2 +10,4 @@",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected Platinum Forge view to contain %q, got:\n%s", want, plain)
		}
	}

	// Zero raw ULIDs, zero bracketed action pills, zero Pull to cwd, zero forbidden punctuation.
	for _, forbidden := range []string{
		rawULID,
		"01JABCDEFGHJKMNPQRSTVWXY99",
		"01JLANDEDCHANGEID000000000",
		"[l]", "[u]", "[f]", "[z]", "[a]", "[d]", "[v]", "[s]", "[x]", "[r]",
		"Pull to cwd",
		"·", "—", "–", "…", "...",
	} {
		if strings.Contains(plain, forbidden) {
			t.Fatalf("Forge view must not contain %q, got:\n%s", forbidden, plain)
		}
	}

	// View tab keyboard switching via 1/2/3 and d/t/x.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	m = updated.(Model)
	if m.effectiveForgeTab(m.forgeChanges[0]) != forgeTabSteps {
		t.Fatalf("expected '2' to switch inspector tab to Steps")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	m = updated.(Model)
	if m.effectiveForgeTab(m.forgeChanges[0]) != forgeTabXRay {
		t.Fatalf("expected '3' to switch inspector tab to X-Ray")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	m = updated.(Model)
	if m.effectiveForgeTab(m.forgeChanges[0]) != forgeTabDiff {
		t.Fatalf("expected 'd' to switch inspector tab to Diff")
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'t'}})
	m = updated.(Model)
	if m.effectiveForgeTab(m.forgeChanges[0]) != forgeTabSteps {
		t.Fatalf("expected 't' to switch inspector tab to Steps")
	}
}

func TestForgeSafeInteractiveExportAndClone(t *testing.T) {
	cwdDir := t.TempDir()
	t.Chdir(cwdDir)

	var oscBuf bytes.Buffer
	m := NewModel(NewClient("https://pantheon.example.com", "tok"), "")
	m.statusReporter = NewStatusReporter(&oscBuf, true)
	m.activeTab = TabForge
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)

	m.forgeChanges = []brain.ForgeChange{
		{
			ID:      "chg-exp",
			SpaceID: "todo-go",
			Title:   "Add SQLite store",
			Status:  brain.ForgeStatusReady,
			Files: map[string]string{
				"internal/store/store.go": "package store\n",
				"cmd/todo/main.go":        "package main\n",
			},
		},
	}

	// 1. Pressing 'e' opens inline Export prompt defaulting to ~/Downloads/pantheon/todo-go/ and writes 0 bytes.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	m = updated.(Model)
	if !m.forgeExportMode || m.forgeExportInput != "~/Downloads/pantheon/todo-go/" {
		t.Fatalf("expected export prompt with ~/Downloads/pantheon/todo-go/, got mode=%v input=%q", m.forgeExportMode, m.forgeExportInput)
	}
	promptPlain := stripOSCAndCSI(m.View())
	if !strings.Contains(promptPlain, "Export 2 files (preserving folders)") || !strings.Contains(promptPlain, "~/Downloads/pantheon/todo-go/") {
		t.Fatalf("expected inline export prompt in view, got:\n%s", promptPlain)
	}
	// Verify cwd has 0 files written.
	entries, _ := os.ReadDir(cwdDir)
	if len(entries) != 0 {
		t.Fatalf("expected 0 files written to cwd on pressing 'e', found %d", len(entries))
	}

	// 2. Pressing Esc cancels with 0 disk writes.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if m.forgeExportMode {
		t.Fatalf("expected Esc to close export prompt")
	}

	// 3. Reopen export, point to temp dest, press Enter -> preserves nested paths (NOT flattened!).
	destDir := filepath.Join(t.TempDir(), "out")
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	m = updated.(Model)
	m.forgeExportInput = destDir
	updated, expCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	for _, msg := range runBatchCmds(expCmd) {
		updated, _ = m.Update(msg)
		m = updated.(Model)
	}
	nestedBytes, err := os.ReadFile(filepath.Join(destDir, "internal", "store", "store.go"))
	if err != nil || string(nestedBytes) != "package store\n" {
		t.Fatalf("expected preserved nested path internal/store/store.go, err=%v data=%q", err, string(nestedBytes))
	}
	if _, flatErr := os.Stat(filepath.Join(destDir, "store.go")); !os.IsNotExist(flatErr) {
		t.Fatalf("export must NEVER flatten files to dest root")
	}
	if !strings.Contains(m.notice, "✓ Exported 2 files") {
		t.Fatalf("expected top-bar export notice, got %q", m.notice)
	}

	// 4. Path traversal ('..' and absolute paths) strictly blocked with 0 writes outside destDir.
	outsideRoot := t.TempDir()
	safeDest := filepath.Join(outsideRoot, "sandbox")
	evilChange := brain.ForgeChange{
		ID:      "chg-evil",
		SpaceID: "todo-go",
		Files: map[string]string{
			"internal/ok.go": "package ok\n",
			"../escaped.txt": "pwned",
		},
	}
	if _, _, _, perr := exportForgeChangeToDir(safeDest, evilChange); perr == nil {
		t.Fatalf("expected exportForgeChangeToDir to reject '..' traversal")
	}
	if _, err := os.Stat(filepath.Join(outsideRoot, "escaped.txt")); !os.IsNotExist(err) {
		t.Fatalf("traversal file must NOT be written outside destDir")
	}
	if _, err := safeExportPath(safeDest, "/etc/passwd"); err == nil {
		t.Fatalf("expected safeExportPath to block absolute paths")
	}

	// 5. Pressing 'c' copies git clone <base>/git/<space>.git and sets crisp top-bar notice.
	wantClone := "git clone https://pantheon.example.com/git/todo-go.git"
	if got := forgeCloneCommand("https://pantheon.example.com/", "todo-go"); got != wantClone {
		t.Fatalf("forgeCloneCommand = %q, want %q", got, wantClone)
	}
	oscBuf.Reset()
	updated, cloneCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	m = updated.(Model)
	runBatchCmds(cloneCmd)
	if m.notice != "✓ Copied clone command" {
		t.Fatalf("expected notice '✓ Copied clone command', got %q", m.notice)
	}
	if !strings.Contains(oscBuf.String(), FormatOSC52Copy(wantClone)) {
		t.Fatalf("expected OSC 52 clipboard sequence for %q, got %q", wantClone, oscBuf.String())
	}
}

func TestForgeGhostWaitingEliminatedAndExplicitOSC99(t *testing.T) {
	var oscBuf bytes.Buffer
	rep := NewStatusReporter(&oscBuf, true)
	rep.SetNotifyModes(true, false)

	m := NewModel(nil, "")
	m.statusReporter = rep
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)

	// Legacy InboxOpenCount > 0 and legacy inbox cards with all Forge changes landed -> ZERO waiting everywhere.
	m.status = &StatusPayload{InboxOpenCount: 5}
	m.inbox.Cards = []brain.Task{{ID: "legacy-1", ProjectID: "old", Title: "Ghost card"}}
	m.forgeChanges = []brain.ForgeChange{
		{ID: "chg-1", SpaceID: "todo-go", Title: "Landed work", Status: brain.ForgeStatusLanded},
		{ID: "chg-2", SpaceID: "api", Title: "Frozen work", Status: brain.ForgeStatusFrozen},
	}

	if title := m.terminalTitleContext(); title != "Φ Pantheon" {
		t.Fatalf("expected clean 'Φ Pantheon' title with 0 open Forge changes, got %q", title)
	}
	if st := m.computeProgramStatus(); st.State == ProgramStateBlocked {
		t.Fatalf("expected non-blocked state when all Forge changes are landed/frozen, got %+v", st)
	}
	footerPlain := stripOSCAndCSI(m.renderPiFooter(120))
	if strings.Contains(footerPlain, "waiting") {
		t.Fatalf("footer must show 0 waiting when Forge has no open ready/gate changes, got:\n%s", footerPlain)
	}

	// Opening a real Forge ready change drives Φ (1), footer '1 waiting', and OSC 7501 blocked.
	m.forgeChanges = append(m.forgeChanges, brain.ForgeChange{
		ID:      "chg-3",
		SpaceID: "todo-go",
		Title:   "Add SQLite store",
		Status:  brain.ForgeStatusReady,
	})
	if title := m.terminalTitleContext(); title != "Φ (1) Pantheon" {
		t.Fatalf("expected 'Φ (1) Pantheon' for 1 ready Forge change, got %q", title)
	}
	if st := m.computeProgramStatus(); st.State != ProgramStateBlocked || st.Message != "todo-go ready to land in Forge" {
		t.Fatalf("expected blocked status for ready Forge change, got %+v", st)
	}
	if footerPlain = stripOSCAndCSI(m.renderPiFooter(120)); !strings.Contains(footerPlain, "1 waiting") {
		t.Fatalf("expected '1 waiting' in footer for 1 ready Forge change, got:\n%s", footerPlain)
	}
}

func TestForgeGlassCockpitStepsImmediateSteerAndTraceWaterfall(t *testing.T) {
	var immediateFlag atomic.Bool
	var steerMsg atomic.Value
	var traceHits atomic.Int32

	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	appliedAt := now.Add(-10 * time.Second)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/runs/run-cockpit/steps":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"steps": []brain.RunStep{
					{
						ID:           "st-1",
						RunID:        "run-cockpit",
						Seq:          1,
						StepName:     "implement_store",
						Phase:        "code",
						Status:       "running",
						Thinking:     "Checking SQLite WAL mode and index bounds",
						FilesTouched: []string{"internal/store/store.go", "internal/store/store_test.go"},
						StdoutTail:   "=== RUN TestStoreCRUD\n--- PASS: TestStoreCRUD (0.01s)",
						OutputTokens: 420,
						TokensPerSec: 74.5,
						ElapsedMs:    5600,
					},
				},
				"steers": []brain.RunSteer{
					{ID: "sr-1", RunID: "run-cockpit", Message: "use prepared statements", AppliedAt: &appliedAt, AppliedStep: "implement_store"},
					{ID: "sr-2", RunID: "run-cockpit", Message: "add migration test"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/runs/run-cockpit/steer":
			var body struct {
				Message   string `json:"message"`
				Immediate bool   `json:"immediate"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			steerMsg.Store(body.Message)
			immediateFlag.Store(body.Immediate)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/runs/run-cockpit/trace":
			traceHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"spans": []brain.TraceSpan{
					{ID: "sp-1", TraceID: "tr-1", SpanID: "s1", RunID: "run-cockpit", Op: "worker.execute", Service: "pantheond", Status: "ok", DurationMs: 1420},
					{ID: "sp-2", TraceID: "tr-1", SpanID: "s2", ParentSpanID: "s1", RunID: "run-cockpit", Op: "llm.generate", Service: "router", Status: "ok", DurationMs: 890},
					{ID: "sp-3", TraceID: "tr-1", SpanID: "s3", ParentSpanID: "s1", RunID: "run-cockpit", Op: "sensor.go_test", Service: "sandbox", Status: "error", DurationMs: 310},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/forge/changes/chg-cockpit/xray":
			_ = json.NewEncoder(w).Encode(map[string]any{"events": []brain.ForgeXRayEvent{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/forge/changes":
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": []brain.ForgeChange{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/status":
			_ = json.NewEncoder(w).Encode(&StatusPayload{})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(srv.URL, "tok")
	m := NewModel(cli, "")
	m.nowFn = func() time.Time { return now }
	m.activeTab = TabForge
	updated, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 34})
	m = updated.(Model)
	m.forgeChanges = []brain.ForgeChange{
		{
			ID:      "chg-cockpit",
			SpaceID: "todo-go",
			RunID:   "run-cockpit",
			Title:   "Build SQLite store",
			Status:  brain.ForgeStatusForging,
		},
	}

	// Prefetch live steps and verify Glass-Cockpit telemetry renders cleanly.
	for _, msg := range runBatchCmds(m.maybePrefetchForgeDetails()) {
		updated, _ = m.Update(msg)
		m = updated.(Model)
	}
	stepsPlain := stripOSCAndCSI(m.View())
	for _, want := range []string{
		"┆ Checking SQLite WAL mode and index bounds",
		"internal/store/store.go",
		"PASS: TestStoreCRUD",
		"420 tok",
		"74.5 t/s",
		"✓ Applied steer:",
		"use prepared statements",
		"Queued steer:",
		"add migration test",
		"(applies next step)",
	} {
		if !strings.Contains(stepsPlain, want) {
			t.Fatalf("expected Glass-Cockpit Steps view to contain %q, got:\n%s", want, stepsPlain)
		}
	}

	// Shift+S triggers immediate steer interrupt with immediate: true.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'S'}})
	m = updated.(Model)
	if !m.forgeSteerMode || !m.forgeSteerImmediate {
		t.Fatalf("expected 'S' to open immediate steer mode")
	}
	m.forgeSteerInput = "switch to pure Go driver"
	updated, steerCmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	runBatchCmds(steerCmd)
	if !immediateFlag.Load() || steerMsg.Load() != "switch to pure Go driver" {
		t.Fatalf("expected immediate=true steer POST, got imm=%v msg=%v", immediateFlag.Load(), steerMsg.Load())
	}

	// Press '3' to switch to X-Ray tab and verify distributed Trace Waterfall renders.
	updated, xrayCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'3'}})
	m = updated.(Model)
	for _, msg := range runBatchCmds(xrayCmd) {
		updated, _ = m.Update(msg)
		m = updated.(Model)
	}
	if traceHits.Load() != 1 {
		t.Fatalf("expected X-Ray tab to fetch GET /api/v1/runs/run-cockpit/trace, got %d hits", traceHits.Load())
	}
	xrayPlain := stripOSCAndCSI(m.View())
	for _, want := range []string{"Distributed Trace", "3 spans", "worker.execute", "1.4s", "llm.generate", "890ms", "sensor.go_test", "310ms", "pantheond", "router", "sandbox", "OK", "ERR"} {
		if !strings.Contains(xrayPlain, want) {
			t.Fatalf("expected Trace Waterfall to contain %q, got:\n%s", want, xrayPlain)
		}
	}
}

func TestAccurateOutputTokPerSecHelper(t *testing.T) {
	// Rejects bogus >500 t/s spikes (like 2206.5 t/s).
	if got := SanitizeTokPerSec(2206.5); got != 0 {
		t.Fatalf("expected 2206.5 t/s to be rejected, got %v", got)
	}
	if got := SanitizeTokPerSec(-5); got != 0 {
		t.Fatalf("expected negative rate to be rejected, got %v", got)
	}
	// Rejects cached/input token inflation when output_tokens == 0.
	if got := ComputeTurnTokPerSec(0, 12000, 10000, 1000, 200, 2206.5); got != 0 {
		t.Fatalf("expected 0 output tokens with cached/input tokens to yield 0 t/s, got %v", got)
	}
	// Rejects sub-50ms generation windows.
	if got := ComputeOutputTokPerSec(10, 40, 0); got != 0 {
		t.Fatalf("expected <0.05s generation window to yield 0 t/s, got %v", got)
	}
	// Rejects output_tokens / genSec > 500 t/s.
	if got := ComputeOutputTokPerSec(500, 200, 0); got != 0 {
		t.Fatalf("expected 2500 t/s spike to yield 0 t/s, got %v", got)
	}
	// Computes exact output_tokens / (duration - ttft) for normal generation.
	got := ComputeOutputTokPerSec(120, 2000, 500)
	if got < 79.9 || got > 80.1 {
		t.Fatalf("expected 120 tok / 1.5s = 80.0 t/s, got %v", got)
	}
	// Footer rejects stale/bogus m.lastTokSec = 2206.5.
	m := NewModel(nil, "")
	m.lastTokSec = 2206.5
	m.lastTTFTMs = 250
	footer := stripOSCAndCSI(m.renderPiFooter(120))
	if strings.Contains(footer, "2206.5") || strings.Contains(footer, "t/s") {
		t.Fatalf("footer must never render bogus 2206.5 t/s, got:\n%s", footer)
	}
}
