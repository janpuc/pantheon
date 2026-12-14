package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// PaletteItem is one selectable entry in the Ctrl+K fuzzy Command & Model Picker.
type PaletteItem struct {
	Group   string // Model | View | Action
	Label   string
	Detail  string
	Kind    string // select_model | view | refresh_quotas | usage | fork | toggle_tools | quit
	Payload string
}

// PaletteState holds interactive filter and cursor state for Ctrl+K.
type PaletteState struct {
	Open   bool
	Query  string
	Cursor int
	Items  []PaletteItem
}

// BuildPaletteItems constructs the searchable list of models (with tier, quota, and rolling speed) and actions.
func BuildPaletteItems(status *StatusPayload) []PaletteItem {
	items := []PaletteItem{
		{Group: "View", Label: "Stream", Detail: "Alt+1", Kind: "view", Payload: "stream"},
		{Group: "View", Label: "Inbox", Detail: "Alt+2", Kind: "view", Payload: "inbox"},
		{Group: "View", Label: "Projects and Brain", Detail: "Alt+3", Kind: "view", Payload: "projects"},
		{Group: "Action", Label: "Open /usage Quotas", Detail: "multi-window bars", Kind: "usage"},
		{Group: "Action", Label: "Refresh Live Quotas", Detail: "POST /api/v1/tanks/refresh", Kind: "refresh_quotas"},
		{Group: "Action", Label: "Toggle Tool Block Details", Detail: "Ctrl+O", Kind: "toggle_tools"},
		{Group: "Action", Label: "Toggle ? Side-Fork", Detail: "1-turn disposable", Kind: "fork"},
	}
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
				Detail:  strings.Join(parts, " · "),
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

// RenderPalette draws the Ctrl+K fuzzy Command & Model Picker overlay.
func RenderPalette(theme Theme, p *PaletteState, width, height int) string {
	boxW := minInt(width-4, 92)
	if boxW < 40 {
		boxW = maxInt(width-2, 34)
	}
	innerW := boxW - 6

	var lines []string
	lines = append(lines, theme.AsstLabel.Render("Command and Model Picker")+"  "+theme.MetaText.Render("Enter select · Esc close"))
	lines = append(lines, theme.BadgeInfo.Render("> ")+p.Query+"█")
	lines = append(lines, theme.Rule(innerW))

	filtered := p.Filtered()
	if p.Cursor >= len(filtered) {
		p.Cursor = maxInt(0, len(filtered)-1)
	}

	maxRows := minInt(14, maxInt(4, height-12))
	start := 0
	if p.Cursor >= maxRows {
		start = p.Cursor - maxRows + 1
	}
	end := minInt(len(filtered), start+maxRows)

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
