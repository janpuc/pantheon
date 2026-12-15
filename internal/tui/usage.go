package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/usage"
)

// RenderUsageOverlay renders the multi-window quota overlay centered in width x height.
func RenderUsageOverlay(theme Theme, quotas []usage.PlanQuota, ledger []TankUsageLedger, refreshing bool, width, height int) string {
	box, _ := RenderUsageBox(theme, quotas, ledger, refreshing, width, height, 0)
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}

// RenderUsageBox renders the framed Monolithic Basalt Quotas modal box strictly clamped within
// (width-4) x (height-4) with vertical scrolling and quiet status cues, returning the box and maxScroll.
func RenderUsageBox(theme Theme, quotas []usage.PlanQuota, ledger []TankUsageLedger, refreshing bool, width, height, scroll int) (string, int) {
	maxBoxW := maxInt(32, width-4)
	boxW := minInt(maxBoxW, 84)
	innerW := maxInt(22, boxW-6)

	var headerLines []string
	title := theme.BadgeInfo.Render(BrandGlyph) + " " + theme.AsstLabel.Render("Quotas")
	hint := theme.MetaText.Render("r refresh   Esc")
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
		bodyLines = append(bodyLines, theme.MetaText.Render("No quota pools probed yet. Press r to refresh."))
	} else {
		barW := 18
		if innerW < 58 {
			barW = 10
		}
		if innerW < 44 {
			barW = 6
		}
		for _, q := range active {
			planTag := ""
			if q.Plan != "" {
				planTag = "  " + theme.MetaText.Render(q.Plan)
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
				// Quiet when healthy: dim muted ok instead of shouting green.
				badge = theme.MetaText.Render("ok")
			}
			headLeft := theme.AsstLabel.Render(q.Label) + planTag
			gap := maxInt(1, innerW-lipgloss.Width(headLeft)-lipgloss.Width(badge))
			bodyLines = append(bodyLines, headLeft+strings.Repeat(" ", gap)+badge)

			if q.LimitedUntil != nil {
				bodyLines = append(bodyLines, theme.BadgeErr.Render("  rate-limited, resets in "+FormatCountdown(q.LimitedUntil)))
			}
			if len(q.Windows) == 0 && q.Error != "" {
				bodyLines = append(bodyLines, theme.MetaText.Render("  "+truncateStr(q.Error, maxInt(12, innerW-2))))
			}
			nameW := 18
			if innerW < 52 {
				nameW = 12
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
				row := fmt.Sprintf("  %-*s %s  %5.1f%%%s", nameW, truncateStr(winName, nameW), bar, w.RemainingPct, reset)
				bodyLines = append(bodyLines, row)
			}
			bodyLines = append(bodyLines, "")
		}
		if len(bodyLines) > 0 && bodyLines[len(bodyLines)-1] == "" {
			bodyLines = bodyLines[:len(bodyLines)-1]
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
		footerLines = append(footerLines, fmt.Sprintf("%s %s   %s %s",
			theme.MetaText.Render("Included saved:"),
			theme.BadgeOK.Render(fmt.Sprintf("$%.4f", saved)),
			theme.MetaText.Render("Metered:"),
			theme.AsstLabel.Render(fmt.Sprintf("$%.4f", metered)),
		))
	}

	maxBoxH := maxInt(10, height-4)
	// OverlayFrame adds border(2) + vertical padding(2) = 4 lines.
	maxInner := maxInt(4, maxBoxH-4)
	maxBody := maxInt(2, maxInner-len(headerLines)-len(footerLines))
	maxScroll := maxInt(0, len(bodyLines)-maxBody)
	if scroll < 0 {
		scroll = 0
	}
	if scroll > maxScroll {
		scroll = maxScroll
	}
	visibleBody := bodyLines
	if len(bodyLines) > maxBody {
		end := minInt(len(bodyLines), scroll+maxBody)
		if end < len(bodyLines) && maxBody > 1 {
			visibleBody = append(append([]string(nil), bodyLines[scroll:end-1]...), theme.MetaText.Render("  ↓ more"))
		} else {
			visibleBody = bodyLines[scroll:end]
		}
	}

	lines := make([]string, 0, len(headerLines)+len(visibleBody)+len(footerLines))
	lines = append(lines, headerLines...)
	lines = append(lines, visibleBody...)
	lines = append(lines, footerLines...)

	return theme.OverlayFrame.Width(boxW).Render(strings.Join(lines, "\n")), maxScroll
}
