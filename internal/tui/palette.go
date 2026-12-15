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
		PaletteItem{Group: "View", Label: "Inspect Cluster Workers", Detail: "/workers", Kind: "workers"},
		PaletteItem{Group: "View", Label: "Ambient Sanctuary", Detail: "/sanctuary", Kind: "sanctuary"},
		PaletteItem{Group: "Stream", Label: "Clear Stream Canvas", Detail: "/clear", Kind: "clear_canvas"},
		PaletteItem{Group: "Action", Label: "Keyboard Shortcuts", Detail: displayKey(keys.Shortcuts), Kind: "shortcuts"},
		PaletteItem{Group: "Action", Label: "Open /usage Quotas", Detail: displayKey(keys.Usage), Kind: "usage"},
		PaletteItem{Group: "Action", Label: "Refresh Live Quotas", Detail: "Refresh quota gauges", Kind: "refresh_quotas"},
		PaletteItem{Group: "Action", Label: "Toggle Tool Block Details", Detail: displayKey(keys.ToggleOut), Kind: "toggle_tools"},
		PaletteItem{Group: "Action", Label: "Quick Ask (?)", Detail: displayKey(keys.ForkMode), Kind: "fork"},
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

// paletteLayout computes deterministic fixed-height geometry for RenderPaletteBox and mouse click hit-testing.
// Strictly clamps within (width-4) x (height-4) so half and quarter terminals never clip, and keeps boxH
// and startY constant across scrolling and query filtering so the overlay never jumps vertically.
func paletteLayout(p *PaletteState, width, height int) (boxW, boxH, startX, startY, startIdx, endIdx int) {
	maxBoxW := maxInt(28, width-4)
	boxW = minInt(maxBoxW, 88)
	filtered := p.Filtered()
	if p.Cursor >= len(filtered) {
		p.Cursor = maxInt(0, len(filtered)-1)
	}
	maxBoxH := maxInt(11, height-4)
	// Fixed vertical chrome inside OverlayFrame: border(2) + padding(2) + header(1) + query(1) + rule(1) + scrollFooter(1) = 8 lines.
	maxRows := minInt(14, maxInt(3, maxBoxH-8))
	startIdx = 0
	if p.Cursor >= maxRows {
		startIdx = p.Cursor - maxRows + 1
	}
	endIdx = minInt(len(filtered), startIdx+maxRows)
	boxH = minInt(maxBoxH, 8+maxRows)
	startX = maxInt(0, (width-boxW)/2)
	startY = maxInt(0, (height-boxH)/2)
	return boxW, boxH, startX, startY, startIdx, endIdx
}

// RenderPalette draws the Platinum Monolithic Basalt & Oculus Command and Model Picker overlay.
func RenderPalette(theme Theme, p *PaletteState, width, height int) string {
	return RenderPaletteWithHover(theme, p, width, height, "")
}

// RenderPaletteWithHover draws the Command and Model Picker centered in width x height.
func RenderPaletteWithHover(theme Theme, p *PaletteState, width, height int, hoveredTarget string) string {
	box := RenderPaletteBox(theme, p, width, height, hoveredTarget)
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}

// RenderPaletteBox draws the framed Monolithic Basalt Command & Model Picker box ready for CompositeOverlay.
func RenderPaletteBox(theme Theme, p *PaletteState, width, height int, hoveredTarget string) string {
	boxW, boxH, _, _, start, end := paletteLayout(p, width, height)
	innerW := maxInt(20, boxW-6)
	maxRows := maxInt(3, boxH-8)

	filtered := p.Filtered()
	titleLeft := theme.BadgeInfo.Render(BrandGlyph) + " " + theme.AsstLabel.Render("Picker")
	if strings.TrimSpace(p.Query) != "" {
		titleLeft += "  " + theme.MetaText.Render(fmt.Sprintf("%d of %d", len(filtered), len(p.Items)))
	}
	titleRight := theme.MetaText.Render("↑↓  ↵  Esc")
	if innerW >= 54 {
		titleRight = theme.MetaText.Render("↑↓ move   ↵ select   Esc")
	}
	hdrPad := maxInt(2, innerW-lipgloss.Width(titleLeft)-lipgloss.Width(titleRight))
	headerLine := titleLeft + strings.Repeat(" ", hdrPad) + titleRight

	var lines []string
	lines = append(lines, headerLine)
	queryPlaceholder := ""
	if p.Query == "" {
		queryPlaceholder = theme.MetaText.Render("Filter models, projects, or actions")
	}
	lines = append(lines, theme.BadgeInfo.Render("› ")+p.Query+renderGhostCaret(theme)+queryPlaceholder)
	lines = append(lines, theme.Rule(innerW))

	activeStyle := lipgloss.NewStyle().Foreground(theme.Text).Bold(true)
	hoverCol := theme.HoverColor()
	hoverStyle := lipgloss.NewStyle().Foreground(hoverCol).Bold(true)
	hoverTagStyle := lipgloss.NewStyle().Foreground(hoverCol)
	hoverRail := lipgloss.NewStyle().Foreground(hoverCol).Render("▏")
	normalStyle := lipgloss.NewStyle().Foreground(theme.Text)
	rail := theme.BadgeInfo.Render("▎")

	if len(filtered) == 0 {
		lines = append(lines, "  "+theme.MetaText.Render("No matching commands or models."))
		for padRow := 1; padRow < maxRows; padRow++ {
			lines = append(lines, "")
		}
	} else {
		for i := start; i < end; i++ {
			it := filtered[i]
			groupTag := fmt.Sprintf("%-6s", it.Group)
			rawDetail := it.Detail
			isActiveModel := it.Kind == "select_model" && strings.Contains(rawDetail, "active")
			if isActiveModel {
				rawDetail = strings.TrimSpace(strings.ReplaceAll(rawDetail, "active", ""))
			}
			rightPlain := truncateStr(rawDetail, minInt(32, maxInt(10, innerW/2-4)))
			if isActiveModel {
				if rightPlain != "" {
					rightPlain = "● " + rightPlain
				} else {
					rightPlain = "● active"
				}
			}
			labelMax := maxInt(10, innerW-len(groupTag)-lipgloss.Width(rightPlain)-7)
			lbl := truncateStr(it.Label, labelMax)

			leftPlainW := 2 + len(groupTag) + 2 + lipgloss.Width(lbl)
			pad := maxInt(2, innerW-leftPlainW-lipgloss.Width(rightPlain))

			var rightStyled string
			if isActiveModel {
				rightStyled = theme.BadgeInfo.Render("●") + " " + theme.MetaText.Render(strings.TrimPrefix(rightPlain, "● "))
			} else if rightPlain != "" {
				rightStyled = theme.MetaText.Render(rightPlain)
			}

			isHovered := hoveredTarget == fmt.Sprintf("palette:%d", i)
			if i == p.Cursor {
				lblStyle := activeStyle
				tagStyle := theme.BadgeInfo
				if isHovered {
					lblStyle = hoverStyle
					tagStyle = hoverTagStyle
				}
				row := rail + " " + tagStyle.Render(groupTag) + "  " + lblStyle.Render(lbl) + strings.Repeat(" ", pad) + rightStyled
				lines = append(lines, row)
			} else if isHovered {
				row := hoverRail + " " + hoverTagStyle.Render(groupTag) + "  " + hoverStyle.Render(lbl) + strings.Repeat(" ", pad) + rightStyled
				lines = append(lines, row)
			} else {
				row := "  " + theme.MetaText.Render(groupTag) + "  " + normalStyle.Render(lbl) + strings.Repeat(" ", pad) + rightStyled
				lines = append(lines, row)
			}
		}
		for padRow := end - start; padRow < maxRows; padRow++ {
			lines = append(lines, "")
		}
	}

	// Always reserve 1 fixed scroll footer line so overlay height never jumps.
	var scrollCue []string
	if start > 0 {
		scrollCue = append(scrollCue, fmt.Sprintf("↑ %d above", start))
	}
	if end < len(filtered) {
		scrollCue = append(scrollCue, fmt.Sprintf("↓ %d below", len(filtered)-end))
	}
	if len(scrollCue) > 0 {
		lines = append(lines, "  "+theme.MetaText.Render(strings.Join(scrollCue, "   ")))
	} else {
		lines = append(lines, "")
	}

	return theme.OverlayFrame.Width(boxW).Render(strings.Join(lines, "\n"))
}
