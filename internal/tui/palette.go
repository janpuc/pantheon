package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
)

// PaletteItem is one selectable entry in the fuzzy Command & Model Picker.
type PaletteItem struct {
	Group   string // Stream | Model | View | Action
	Label   string
	Detail  string
	Kind    string // select_model | view | leave_project | mount_project | refresh_quotas | usage | shortcuts | fork | toggle_tools | quit
	Payload string
}

// PaletteState holds interactive filter and cursor state for the Command Picker.
type PaletteState struct {
	Open   bool
	Query  string
	Cursor int
	Items  []PaletteItem
}

// BuildPaletteItems constructs the searchable list of models (with tier, quota, and rolling speed) and actions,
// rendering all shortcut hints dynamically from the active KeyMap.
func BuildPaletteItems(status *StatusPayload, kb ...config.KeyMap) []PaletteItem {
	return BuildPaletteItemsWithAutocomplete(status, true, kb...)
}

// BuildPaletteItemsWithAutocomplete builds palette items reflecting live autocomplete enabled state.
func BuildPaletteItemsWithAutocomplete(status *StatusPayload, autocomplete bool, kb ...config.KeyMap) []PaletteItem {
	return BuildPaletteItemsWithContext(status, autocomplete, "", nil, kb...)
}

// BuildPaletteItemsWithContext builds palette items including mounted-project orientation actions
// (Return to global stream via /out, quick Switch to /in <project>), views, actions, and models.
func BuildPaletteItemsWithContext(status *StatusPayload, autocomplete bool, mountedProject string, projects []brain.Project, kb ...config.KeyMap) []PaletteItem {
	keys := config.DefaultKeyMap()
	if len(kb) > 0 {
		keys = kb[0].Merge()
	}
	acState := "on"
	if !autocomplete {
		acState = "off"
	}
	mounted := strings.TrimSpace(mountedProject)
	var items []PaletteItem
	if mounted != "" {
		items = append(items, PaletteItem{
			Group:  "Stream",
			Label:  "Return to global stream (/out)",
			Detail: "leave /in " + mounted,
			Kind:   "leave_project",
		})
	}
	for _, p := range projects {
		if p.ID == "" || p.ID == mounted {
			continue
		}
		detail := string(p.Stage)
		if p.Name != "" && p.Name != p.ID {
			detail = p.Name + " (" + string(p.Stage) + ")"
		}
		items = append(items, PaletteItem{
			Group:   "Stream",
			Label:   fmt.Sprintf("Switch to /in %s", p.ID),
			Detail:  detail,
			Kind:    "mount_project",
			Payload: p.ID,
		})
	}
	items = append(items,
		PaletteItem{Group: "View", Label: "Stream", Detail: displayKey(keys.ViewStream), Kind: "view", Payload: "stream"},
		PaletteItem{Group: "View", Label: "Inbox", Detail: displayKey(keys.ViewInbox), Kind: "view", Payload: "inbox"},
		PaletteItem{Group: "View", Label: "Projects and Brain", Detail: displayKey(keys.ViewProjects), Kind: "view", Payload: "projects"},
		PaletteItem{Group: "Action", Label: "Keyboard Shortcuts", Detail: displayKey(keys.Shortcuts), Kind: "shortcuts"},
		PaletteItem{Group: "Action", Label: "Open /usage Quotas", Detail: displayKey(keys.Usage), Kind: "usage"},
		PaletteItem{Group: "Action", Label: "Refresh Live Quotas", Detail: "POST /api/v1/tanks/refresh", Kind: "refresh_quotas"},
		PaletteItem{Group: "Action", Label: "Toggle Tool Block Details", Detail: displayKey(keys.ToggleOut), Kind: "toggle_tools"},
		PaletteItem{Group: "Action", Label: "Toggle ? Side-Fork", Detail: displayKey(keys.ForkMode), Kind: "fork"},
		PaletteItem{Group: "Action", Label: fmt.Sprintf("Toggle Autocomplete (%s)", acState), Detail: "/suggest", Kind: "toggle_autocomplete"},
	)
	if status != nil {
		seen := make(map[string]bool)
		for _, t := range status.Tanks {
			if !t.Enabled || seen[t.LogicalModel] {
				continue
			}
			seen[t.LogicalModel] = true
			var parts []string
			parts = append(parts, t.CostTier)
			if t.Pool != "" {
				parts = append(parts, fmt.Sprintf("%.0f%%", t.RemainingPct))
			}
			if t.AvgTokPerSec > 0 {
				parts = append(parts, fmt.Sprintf("%.1f tok/s", t.AvgTokPerSec))
			}
			if t.LogicalModel == status.ForegroundModel {
				parts = append(parts, "active")
			}
			items = append(items, PaletteItem{
				Group:   "Model",
				Label:   t.LogicalModel,
				Detail:  strings.Join(parts, "  "),
				Kind:    "select_model",
				Payload: t.LogicalModel,
			})
		}
	}
	return items
}

// Filtered returns items matching the current fuzzy substring query.
func (p *PaletteState) Filtered() []PaletteItem {
	q := strings.ToLower(strings.TrimSpace(p.Query))
	if q == "" {
		return p.Items
	}
	terms := strings.Fields(q)
	var out []PaletteItem
	for _, it := range p.Items {
		hay := strings.ToLower(it.Group + " " + it.Label + " " + it.Detail)
		matched := true
		for _, term := range terms {
			if !strings.Contains(hay, term) {
				matched = false
				break
			}
		}
		if matched {
			out = append(out, it)
		}
	}
	return out
}

// paletteLayout computes deterministic geometry for RenderPalette and mouse click hit-testing.
func paletteLayout(p *PaletteState, width, height int) (boxW, boxH, startX, startY, startIdx, endIdx int) {
	boxW = minInt(width-4, 92)
	if boxW < 40 {
		boxW = maxInt(width-2, 34)
	}
	filtered := p.Filtered()
	if p.Cursor >= len(filtered) {
		p.Cursor = maxInt(0, len(filtered)-1)
	}
	maxRows := minInt(14, maxInt(4, height-12))
	startIdx = 0
	if p.Cursor >= maxRows {
		startIdx = p.Cursor - maxRows + 1
	}
	endIdx = minInt(len(filtered), startIdx+maxRows)
	rowCount := endIdx - startIdx
	if rowCount == 0 {
		rowCount = 1
	}
	// Content lines: header(1) + input(1) + rule(1) + rows(rowCount).
	// OverlayFrame adds border(2) + top/bottom padding(2) = 4 vertical rows.
	boxH = 3 + rowCount + 4
	startX = maxInt(0, (width-boxW)/2)
	startY = maxInt(0, (height-boxH)/2)
	return boxW, boxH, startX, startY, startIdx, endIdx
}

// RenderPalette draws the fuzzy Command & Model Picker overlay.
func RenderPalette(theme Theme, p *PaletteState, width, height int) string {
	boxW, _, _, _, start, end := paletteLayout(p, width, height)
	innerW := boxW - 6

	var lines []string
	lines = append(lines, theme.AsstLabel.Render("Command and Model Picker")+"  "+theme.MetaText.Render("Enter or click select   Esc close"))
	lines = append(lines, theme.BadgeInfo.Render("› ")+p.Query+renderGhostCaret(theme))
	lines = append(lines, theme.Rule(innerW))

	filtered := p.Filtered()
	if len(filtered) == 0 {
		lines = append(lines, theme.MetaText.Render("No matching commands or models."))
	} else {
		for i := start; i < end; i++ {
			it := filtered[i]
			groupTag := fmt.Sprintf("%-6s", it.Group)
			right := truncateStr(it.Detail, minInt(40, innerW/2))
			labelMax := maxInt(12, innerW-len(groupTag)-len(right)-5)
			left := fmt.Sprintf(" %s  %s", groupTag, truncateStr(it.Label, labelMax))
			pad := maxInt(1, innerW-lipgloss.Width(left)-lipgloss.Width(right))
			row := left + strings.Repeat(" ", pad) + right
			if i == p.Cursor {
				lines = append(lines, theme.SelectedRow.Width(innerW).Render(row))
			} else {
				lines = append(lines, theme.MetaText.Render(" "+groupTag)+"  "+truncateStr(it.Label, labelMax)+strings.Repeat(" ", pad)+theme.MetaText.Render(right))
			}
		}
	}

	box := theme.OverlayFrame.Width(boxW).Render(strings.Join(lines, "\n"))
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}
