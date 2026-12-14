package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/lipgloss"
)

// Theme defines a calm, Pi-inspired adaptive dark/light palette with minimal chrome.
type Theme struct {
	Accent       lipgloss.AdaptiveColor
	AccentSoft   lipgloss.AdaptiveColor
	Muted        lipgloss.AdaptiveColor
	Faint        lipgloss.AdaptiveColor
	Text         lipgloss.AdaptiveColor
	Success      lipgloss.AdaptiveColor
	Warning      lipgloss.AdaptiveColor
	Danger       lipgloss.AdaptiveColor
	Purple       lipgloss.AdaptiveColor
	Surface      lipgloss.AdaptiveColor

	TabActive    lipgloss.Style
	TabInactive  lipgloss.Style
	Divider      lipgloss.Style
	UserBar      lipgloss.Style
	UserLabel    lipgloss.Style
	AsstLabel    lipgloss.Style
	ToolBar      lipgloss.Style
	ToolHeader   lipgloss.Style
	CodeText     lipgloss.Style
	MetaText     lipgloss.Style
	FooterStyle  lipgloss.Style
	BadgeOK      lipgloss.Style
	BadgeWarn    lipgloss.Style
	BadgeErr     lipgloss.Style
	BadgeInfo    lipgloss.Style
	BadgeSub     lipgloss.Style
	OverlayFrame lipgloss.Style
	SelectedRow  lipgloss.Style
	DiffAdd      lipgloss.Style
	DiffDel      lipgloss.Style
	DiffHunk     lipgloss.Style
}

// DefaultTheme constructs the adaptive dark/light Pantheon TUI theme.
func DefaultTheme() Theme {
	accent := lipgloss.AdaptiveColor{Light: "#2563eb", Dark: "#60a5fa"}
	accentSoft := lipgloss.AdaptiveColor{Light: "#dbeafe", Dark: "#1e293b"}
	muted := lipgloss.AdaptiveColor{Light: "#6b7280", Dark: "#9ca3af"}
	faint := lipgloss.AdaptiveColor{Light: "#d1d5db", Dark: "#374151"}
	text := lipgloss.AdaptiveColor{Light: "#111827", Dark: "#f3f4f6"}
	success := lipgloss.AdaptiveColor{Light: "#059669", Dark: "#34d399"}
	warning := lipgloss.AdaptiveColor{Light: "#d97706", Dark: "#fbbf24"}
	danger := lipgloss.AdaptiveColor{Light: "#dc2626", Dark: "#f87171"}
	purple := lipgloss.AdaptiveColor{Light: "#7c3aed", Dark: "#c084fc"}
	surface := lipgloss.AdaptiveColor{Light: "#f3f4f6", Dark: "#181c24"}

	return Theme{
		Accent:     accent,
		AccentSoft: accentSoft,
		Muted:      muted,
		Faint:      faint,
		Text:       text,
		Success:    success,
		Warning:    warning,
		Danger:     danger,
		Purple:     purple,
		Surface:    surface,

		TabActive: lipgloss.NewStyle().
			Bold(true).
			Foreground(text).
			Background(accentSoft).
			Padding(0, 1),
		TabInactive: lipgloss.NewStyle().
			Foreground(muted).
			Padding(0, 1),
		Divider: lipgloss.NewStyle().
			Foreground(faint),
		UserBar: lipgloss.NewStyle().
			BorderLeft(true).
			BorderStyle(lipgloss.ThickBorder()).
			BorderForeground(accent).
			PaddingLeft(1),
		UserLabel: lipgloss.NewStyle().
			Bold(true).
			Foreground(accent),
		AsstLabel: lipgloss.NewStyle().
			Bold(true).
			Foreground(text),
		ToolBar: lipgloss.NewStyle().
			BorderLeft(true).
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(faint).
			PaddingLeft(1),
		ToolHeader: lipgloss.NewStyle().
			Foreground(muted).
			Bold(true),
		CodeText: lipgloss.NewStyle().
			Foreground(accent),
		MetaText: lipgloss.NewStyle().
			Foreground(muted),
		FooterStyle: lipgloss.NewStyle().
			Foreground(muted).
			Background(surface).
			Padding(0, 1),
		BadgeOK: lipgloss.NewStyle().
			Foreground(success).
			Bold(true),
		BadgeWarn: lipgloss.NewStyle().
			Foreground(warning).
			Bold(true),
		BadgeErr: lipgloss.NewStyle().
			Foreground(danger).
			Bold(true),
		BadgeInfo: lipgloss.NewStyle().
			Foreground(accent).
			Bold(true),
		BadgeSub: lipgloss.NewStyle().
			Foreground(purple).
			Bold(true),
		OverlayFrame: lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(faint).
			Padding(1, 2),
		SelectedRow: lipgloss.NewStyle().
			Bold(true).
			Foreground(text).
			Background(accentSoft),
		DiffAdd: lipgloss.NewStyle().
			Foreground(success),
		DiffDel: lipgloss.NewStyle().
			Foreground(danger),
		DiffHunk: lipgloss.NewStyle().
			Foreground(accent),
	}
}

// RenderMarkdown renders assistant prose and code blocks cleanly via glamour.
func RenderMarkdown(md string, width int) string {
	md = strings.TrimSpace(md)
	if md == "" {
		return ""
	}
	if width < 24 {
		width = 24
	}
	r, err := glamour.NewTermRenderer(
		glamour.WithAutoStyle(),
		glamour.WithWordWrap(width),
	)
	if err != nil {
		return md
	}
	out, err := r.Render(md)
	if err != nil {
		return md
	}
	return strings.Trim(out, "\n")
}

// RenderSegmentedGauge draws an N-cell ▰/▱ gauge colored by used percentage (<70 green, 70-84 yellow, >=85 red).
func (t Theme) RenderSegmentedGauge(usedPct float64, cells int) string {
	if cells < 4 {
		cells = 4
	}
	if usedPct < 0 {
		usedPct = 0
	}
	if usedPct > 100 {
		usedPct = 100
	}
	filled := int((usedPct/100.0)*float64(cells) + 0.5)
	if filled > cells {
		filled = cells
	}
	bar := strings.Repeat("▰", filled) + strings.Repeat("▱", cells-filled)
	switch {
	case usedPct >= 85:
		return t.BadgeErr.Render(bar)
	case usedPct >= 70:
		return t.BadgeWarn.Render(bar)
	default:
		return t.BadgeOK.Render(bar)
	}
}

// RenderQuotaBar draws a crisp horizontal ▰/▱ bar for remaining quota percentage using the same color bands.
func (t Theme) RenderQuotaBar(remPct float64, width int) string {
	if width < 4 {
		width = 8
	}
	if remPct < 0 {
		remPct = 0
	}
	if remPct > 100 {
		remPct = 100
	}
	usedPct := 100 - remPct
	filled := int((remPct/100.0)*float64(width) + 0.5)
	if filled > width {
		filled = width
	}
	bar := strings.Repeat("▰", filled) + strings.Repeat("▱", width-filled)
	switch {
	case usedPct >= 85:
		return t.BadgeErr.Render(bar)
	case usedPct >= 70:
		return t.BadgeWarn.Render(bar)
	default:
		return t.BadgeOK.Render(bar)
	}
}

// FormatCountdown formats a compact human countdown until reset.
func FormatCountdown(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	d := time.Until(*t)
	if d <= time.Minute {
		return "soon"
	}
	mins := int(d.Minutes())
	days := mins / 1440
	hours := (mins % 1440) / 60
	rem := mins % 60
	if days > 0 {
		return fmt.Sprintf("%dd%dh", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh%dm", hours, rem)
	}
	return fmt.Sprintf("%dm", rem)
}

// Rule draws a subtle muted horizontal divider matching width.
func (t Theme) Rule(width int) string {
	if width < 4 {
		width = 4
	}
	return t.Divider.Render(strings.Repeat("─", width))
}
