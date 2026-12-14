package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/usage"
)

// RenderUsageOverlay renders the pi-usage inspired multi-window quota overlay.
func RenderUsageOverlay(theme Theme, quotas []usage.PlanQuota, ledger []TankUsageLedger, refreshing bool, width, height int) string {
	boxW := minInt(width-4, 86)
	if boxW < 42 {
		boxW = maxInt(width-2, 36)
	}
	innerW := boxW - 6

	var headerLines []string
	title := theme.AsstLabel.Render("Subscription and Flat-Rate Quotas")
	hint := theme.MetaText.Render("r refresh   Esc close")
	if refreshing {
		hint = theme.BadgeInfo.Render("probing providers")
	}
	pad := maxInt(1, innerW-lipgloss.Width(title)-lipgloss.Width(hint))
	headerLines = append(headerLines, title+strings.Repeat(" ", pad)+hint)
	headerLines = append(headerLines, theme.Rule(innerW))

	var active []usage.PlanQuota
	for _, q := range quotas {
		if q.Status != usage.StatusUnconfigured {
			active = append(active, q)
		}
	}

	var bodyLines []string
	if len(active) == 0 {
		bodyLines = append(bodyLines, "")
		bodyLines = append(bodyLines, theme.MetaText.Render("No quota pools probed yet. Press r to refresh configured providers."))
	} else {
		barW := 18
		if innerW < 58 {
			barW = 10
		}
		for _, q := range active {
			planTag := ""
			if q.Plan != "" {
				planTag = " " + theme.MetaText.Render("["+q.Plan+"]")
			}
			var badge string
			switch {
			case q.Status == usage.StatusParseError:
				lbl := "parse_error"
				if q.Stale {
					lbl = "parse_error (stale)"
				}
				badge = theme.BadgeErr.Render(lbl)
			case q.Stale || q.Status == usage.StatusStale:
				badge = theme.BadgeWarn.Render("stale")
			default:
				badge = theme.BadgeOK.Render("ok")
			}
			headLeft := theme.AsstLabel.Render(q.Label) + planTag
			gap := maxInt(1, innerW-lipgloss.Width(headLeft)-lipgloss.Width(badge))
			bodyLines = append(bodyLines, headLeft+strings.Repeat(" ", gap)+badge)

			if q.LimitedUntil != nil {
				bodyLines = append(bodyLines, theme.BadgeErr.Render("  rate-limited, resets in "+FormatCountdown(q.LimitedUntil)))
			}
			if len(q.Windows) == 0 && q.Error != "" {
				bodyLines = append(bodyLines, theme.MetaText.Render("  "+truncateStr(q.Error, innerW-2)))
			}
			for _, w := range q.Windows {
				winName := w.Label
				if w.ModelScope != "" {
					winName += " (" + w.ModelScope + ")"
				}
				bar := theme.RenderQuotaBar(w.RemainingPct, barW)
				reset := FormatCountdown(w.ResetAt)
				if reset != "" {
					reset = "  " + reset
				}
				row := fmt.Sprintf("  %-18s %s  %5.1f%% left%s", truncateStr(winName, 18), bar, w.RemainingPct, reset)
				bodyLines = append(bodyLines, row)
			}
			bodyLines = append(bodyLines, "")
		}
	}

	var footerLines []string
	if len(ledger) > 0 {
		var metered, saved float64
		for _, u := range ledger {
			metered += u.CostUSD
			saved += u.SavedUSD
		}
		footerLines = append(footerLines, theme.Rule(innerW))
		footerLines = append(footerLines, fmt.Sprintf("%s  %s   %s  %s",
			theme.MetaText.Render("Included saved:"),
			theme.BadgeOK.Render(fmt.Sprintf("$%.4f ($0 actual)", saved)),
			theme.MetaText.Render("Metered API:"),
			theme.AsstLabel.Render(fmt.Sprintf("$%.4f", metered)),
		))
	}

	// Clamp body lines cleanly so header and footer stay visible even on narrow 24-row terminals.
	maxInner := maxInt(6, height-6)
	maxBody := maxInt(2, maxInner-len(headerLines)-len(footerLines))
	if len(bodyLines) > maxBody {
		hidden := len(bodyLines) - (maxBody - 1)
		bodyLines = append(bodyLines[:maxBody-1], theme.MetaText.Render(fmt.Sprintf("  +%d more lines (resize terminal to view all)", hidden)))
	}

	lines := make([]string, 0, len(headerLines)+len(bodyLines)+len(footerLines))
	lines = append(lines, headerLines...)
	lines = append(lines, bodyLines...)
	lines = append(lines, footerLines...)

	content := strings.Join(lines, "\n")
	box := theme.OverlayFrame.Width(boxW).Render(content)
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}
