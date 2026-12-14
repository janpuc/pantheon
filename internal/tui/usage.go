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

	var lines []string
	title := theme.AsstLabel.Render("Subscription and Flat-Rate Quotas")
	hint := theme.MetaText.Render("r refresh  ·  Esc close")
	if refreshing {
		hint = theme.BadgeInfo.Render("probing providers...")
	}
	pad := maxInt(1, innerW-lipgloss.Width(title)-lipgloss.Width(hint))
	lines = append(lines, title+strings.Repeat(" ", pad)+hint)
	lines = append(lines, theme.Rule(innerW))

	var active []usage.PlanQuota
	for _, q := range quotas {
		if q.Status != usage.StatusUnconfigured {
			active = append(active, q)
		}
	}

	if len(active) == 0 {
		lines = append(lines, "")
		lines = append(lines, theme.MetaText.Render("No quota pools probed yet. Press r to refresh configured providers."))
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
					lbl = "parse_error · stale"
				}
				badge = theme.BadgeErr.Render(lbl)
			case q.Stale || q.Status == usage.StatusStale:
				badge = theme.BadgeWarn.Render("stale")
			default:
				badge = theme.BadgeOK.Render("ok")
			}
			headLeft := theme.AsstLabel.Render(q.Label) + planTag
			gap := maxInt(1, innerW-lipgloss.Width(headLeft)-lipgloss.Width(badge))
			lines = append(lines, headLeft+strings.Repeat(" ", gap)+badge)

			if q.LimitedUntil != nil {
				lines = append(lines, theme.BadgeErr.Render("  rate-limited · resets in "+FormatCountdown(q.LimitedUntil)))
			}
			if len(q.Windows) == 0 && q.Error != "" {
				lines = append(lines, theme.MetaText.Render("  "+truncateStr(q.Error, innerW-2)))
			}
			for _, w := range q.Windows {
				winName := w.Label
				if w.ModelScope != "" {
					winName += " (" + w.ModelScope + ")"
				}
				bar := theme.RenderQuotaBar(w.RemainingPct, barW)
				reset := FormatCountdown(w.ResetAt)
				if reset != "" {
					reset = " · " + reset
				}
				row := fmt.Sprintf("  %-18s %s  %5.1f%% left%s", truncateStr(winName, 18), bar, w.RemainingPct, reset)
				lines = append(lines, row)
			}
			if q.Pool == "google" {
				lines = append(lines, theme.MetaText.Render("  note: pi sub/google-ai-ultra/* shares a lower subset than agy"))
			}
			lines = append(lines, "")
		}
	}

	if len(ledger) > 0 {
		var metered, saved float64
		for _, u := range ledger {
			metered += u.CostUSD
			saved += u.SavedUSD
		}
		lines = append(lines, theme.Rule(innerW))
		lines = append(lines, fmt.Sprintf("%s  %s   %s  %s",
			theme.MetaText.Render("Included saved:"),
			theme.BadgeOK.Render(fmt.Sprintf("$%.4f ($0 actual)", saved)),
			theme.MetaText.Render("Metered API:"),
			theme.AsstLabel.Render(fmt.Sprintf("$%.4f", metered)),
		))
	}

	content := strings.Join(lines, "\n")
	box := theme.OverlayFrame.Width(boxW).Render(content)
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}
