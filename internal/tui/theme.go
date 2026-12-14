package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
)

// Theme defines a calm, static Cyber-Roman palette with zero runtime OSC 11 terminal queries.
type Theme struct {
	Light      bool
	Accent     lipgloss.Color
	AccentSoft lipgloss.Color
	Muted      lipgloss.Color
	Faint      lipgloss.Color
	Text       lipgloss.Color
	Success    lipgloss.Color
	Warning    lipgloss.Color
	Command    lipgloss.Color
	Danger     lipgloss.Color
	Purple     lipgloss.Color
	Surface    lipgloss.Color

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
	BadgeCmd     lipgloss.Style
	BadgeErr     lipgloss.Style
	BadgeInfo    lipgloss.Style
	BadgeSub     lipgloss.Style
	OverlayFrame lipgloss.Style
	SelectedRow  lipgloss.Style
	DiffAdd      lipgloss.Style
	DiffDel      lipgloss.Style
	DiffHunk     lipgloss.Style
}

// ThemeByName returns LightTheme when name is "light", otherwise DefaultTheme (dark Cyber-Roman).
func ThemeByName(name string) Theme {
	if strings.EqualFold(strings.TrimSpace(name), "light") {
		return LightTheme()
	}
	return DefaultTheme()
}

// LightTheme constructs the static Modern Cyber-Roman Light palette matching web/src/index.css.
func LightTheme() Theme {
	accent := lipgloss.Color("#0891b2")     // Deep Architectural Cyan
	accentSoft := lipgloss.Color("#ecece8") // Light Elevated Stone
	muted := lipgloss.Color("#5b6270")      // Slate Muted
	faint := lipgloss.Color("#d4d6dc")      // 1px Hairline Divider
	text := lipgloss.Color("#111319")       // Carved Obsidian Ink
	success := lipgloss.Color("#059669")    // Emerald
	warning := lipgloss.Color("#d97706")    // Amber
	command := lipgloss.Color("#ea580c")    // Coral/Orange (Local Command Mode)
	danger := lipgloss.Color("#dc2626")     // Destructive Red
	purple := lipgloss.Color("#0891b2")     // Deep Cyan secondary tag
	surface := lipgloss.Color("#ffffff")    // Alabaster Surface

	return Theme{
		Light:      true,
		Accent:     accent,
		AccentSoft: accentSoft,
		Muted:      muted,
		Faint:      faint,
		Text:       text,
		Success:    success,
		Warning:    warning,
		Command:    command,
		Danger:     danger,
		Purple:     purple,
		Surface:    surface,

		TabActive: lipgloss.NewStyle().
			Bold(true).
			Foreground(accent).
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
			Padding(0, 1),
		BadgeOK: lipgloss.NewStyle().
			Foreground(success).
			Bold(true),
		BadgeWarn: lipgloss.NewStyle().
			Foreground(warning).
			Bold(true),
		BadgeCmd: lipgloss.NewStyle().
			Foreground(command).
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
			Foreground(text),
		DiffAdd: lipgloss.NewStyle().
			Foreground(success),
		DiffDel: lipgloss.NewStyle().
			Foreground(danger),
		DiffHunk: lipgloss.NewStyle().
			Foreground(accent),
	}
}

// DefaultTheme constructs the static Modern Cyber-Roman (1A Obsidian + Cyber Cyan) TUI theme.
// Never calls lipgloss.HasDarkBackground() or AdaptiveColor at runtime (zero OSC 11 queries).
func DefaultTheme() Theme {
	accent := lipgloss.Color("#22d3ee")     // Cyber Cyan
	accentSoft := lipgloss.Color("#171a22") // Elevated Basalt
	muted := lipgloss.Color("#8b92a1")      // Muted Slate
	faint := lipgloss.Color("#2a2f3a")      // 1px Hairline Divider
	text := lipgloss.Color("#f4f4f6")       // Carved Alabaster
	success := lipgloss.Color("#34d399")    // Emerald
	warning := lipgloss.Color("#f59e0b")    // Amber (Waiting/Attention)
	command := lipgloss.Color("#fb923c")    // Coral/Orange (Local Command Mode)
	danger := lipgloss.Color("#ef4444")     // Destructive Red
	purple := lipgloss.Color("#22d3ee")     // Cyber Cyan secondary tag
	surface := lipgloss.Color("#111319")    // Basalt Surface

	return Theme{
		Accent:     accent,
		AccentSoft: accentSoft,
		Muted:      muted,
		Faint:      faint,
		Text:       text,
		Success:    success,
		Warning:    warning,
		Command:    command,
		Danger:     danger,
		Purple:     purple,
		Surface:    surface,

		TabActive: lipgloss.NewStyle().
			Bold(true).
			Foreground(accent).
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
			Padding(0, 1),
		BadgeOK: lipgloss.NewStyle().
			Foreground(success).
			Bold(true),
		BadgeWarn: lipgloss.NewStyle().
			Foreground(warning).
			Bold(true),
		BadgeCmd: lipgloss.NewStyle().
			Foreground(command).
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
			Foreground(text),
		DiffAdd: lipgloss.NewStyle().
			Foreground(success),
		DiffDel: lipgloss.NewStyle().
			Foreground(danger),
		DiffHunk: lipgloss.NewStyle().
			Foreground(accent),
	}
}

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }
func uintPtr(u uint) *uint    { return &u }

// cyberRomanGlamourStyle builds a static Cyber-Roman glamour stylesheet with ZERO runtime terminal queries
// and ZERO hardcoded background patches so it adapts cleanly to Catppuccin, Ghostty, and transparent terminals.
func cyberRomanGlamourStyle() ansi.StyleConfig {
	cfg := styles.DarkStyleConfig
	cfg.Document.Margin = uintPtr(0)
	cfg.Document.Color = strPtr("#f4f4f6")
	cfg.Document.BackgroundColor = nil

	cfg.Heading.Color = strPtr("#f4f4f6")
	cfg.Heading.Bold = boolPtr(true)
	cfg.H1.Prefix = ""
	cfg.H1.Suffix = ""
	cfg.H1.BackgroundColor = nil
	cfg.H1.Color = strPtr("#f4f4f6")
	cfg.H2.Prefix = ""
	cfg.H2.Color = strPtr("#f4f4f6")
	cfg.H3.Prefix = ""
	cfg.H3.Color = strPtr("#d9dde5")

	cfg.Code.Prefix = ""
	cfg.Code.Suffix = ""
	cfg.Code.Color = strPtr("#22d3ee")
	cfg.Code.BackgroundColor = nil

	cfg.CodeBlock.Margin = uintPtr(1)
	cfg.CodeBlock.Color = strPtr("#d9dde5")
	cfg.CodeBlock.BackgroundColor = nil
	if cfg.CodeBlock.Chroma != nil {
		cp := *cfg.CodeBlock.Chroma
		cp.Background.BackgroundColor = nil
		cp.Text.Color = strPtr("#f4f4f6")
		cfg.CodeBlock.Chroma = &cp
	}

	cfg.Link.Color = strPtr("#22d3ee")
	cfg.LinkText.Color = strPtr("#22d3ee")
	cfg.Strong.Color = strPtr("#f4f4f6")
	cfg.BlockQuote.IndentToken = strPtr("│ ")
	return cfg
}

// RenderMarkdown renders assistant prose and code blocks cleanly via static Cyber-Roman glamour styles.
func RenderMarkdown(md string, width int) string {
	md = strings.TrimSpace(md)
	if md == "" {
		return ""
	}
	if width < 24 {
		width = 24
	}
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(cyberRomanGlamourStyle()),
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

// RuleColored draws a horizontal divider tinted with col (used for ? and ! modal composer modes).
func (t Theme) RuleColored(width int, col lipgloss.Color) string {
	if width < 4 {
		width = 4
	}
	return lipgloss.NewStyle().Foreground(col).Render(strings.Repeat("─", width))
}
