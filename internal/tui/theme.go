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
	UserBandBg lipgloss.Color

	TabActive    lipgloss.Style
	TabInactive  lipgloss.Style
	Divider      lipgloss.Style
	UserBar      lipgloss.Style
	UserBand         lipgloss.Style
	UserLabel        lipgloss.Style
	AsstLabel        lipgloss.Style
	ThinkingText     lipgloss.Style
	MemoryLine       lipgloss.Style
	MemoryBlock      lipgloss.Style
	ToolBar          lipgloss.Style
	ToolBlock        lipgloss.Style
	ToolHeader       lipgloss.Style
	CodeText         lipgloss.Style
	MetaText         lipgloss.Style
	FooterStyle      lipgloss.Style
	JumpPill         lipgloss.Style
	ScopePill        lipgloss.Style
	ScopePillMounted lipgloss.Style
	KeyCap           lipgloss.Style
	AmberPill        lipgloss.Style
	CyanPill         lipgloss.Style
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
	command := lipgloss.Color("#dc2626")    // Crimson Red (Local Command Mode)
	danger := lipgloss.Color("#dc2626")     // Destructive Red
	purple := lipgloss.Color("#0891b2")     // Deep Cyan secondary tag
	surface := lipgloss.Color("#ffffff")    // Alabaster Surface
	userBandBg := lipgloss.Color("#e6ebf1") // Light Basalt-Oculus User Band
	toolBg := lipgloss.Color("#f0f3f7")     // Light Subtle Tool Block
	modalBg := lipgloss.Color("#f8fafc")    // Light Modal Frame Surface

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
		UserBandBg: userBandBg,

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
		UserBand: lipgloss.NewStyle().
			Background(userBandBg).
			Foreground(text).
			Padding(1, 2),
		UserLabel: lipgloss.NewStyle().
			Bold(true).
			Foreground(accent),
		AsstLabel: lipgloss.NewStyle().
			Bold(true).
			Foreground(text),
		ThinkingText: lipgloss.NewStyle().
			Italic(true).
			Foreground(muted),
		MemoryLine: lipgloss.NewStyle().
			Foreground(success),
		MemoryBlock: lipgloss.NewStyle().
			BorderLeft(true).
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(success).
			Background(toolBg).
			Padding(0, 1),
		ToolBar: lipgloss.NewStyle().
			BorderLeft(true).
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(faint).
			PaddingLeft(1),
		ToolBlock: lipgloss.NewStyle().
			BorderLeft(true).
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(faint).
			Background(toolBg).
			Padding(0, 1),
		ToolHeader: lipgloss.NewStyle().
			Foreground(muted).
			Bold(true),
		CodeText: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#0369a1")),
		MetaText: lipgloss.NewStyle().
			Foreground(muted),
		FooterStyle: lipgloss.NewStyle().
			Foreground(muted).
			Padding(0, 1),
		JumpPill: lipgloss.NewStyle().
			Background(userBandBg).
			Foreground(accent).
			Bold(true).
			Padding(0, 2),
		ScopePill: lipgloss.NewStyle().
			Foreground(text).
			Bold(true),
		ScopePillMounted: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#0284c7")).
			Bold(true),
		KeyCap: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#334155")).
			Bold(true),
		AmberPill: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#b45309")).
			Bold(true),
		CyanPill: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#0e7490")).
			Bold(true),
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
			Border(lipgloss.NormalBorder()).
			BorderForeground(faint).
			Background(modalBg).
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

// HoverColor returns the bright Oculus cyan/ice highlight used for visibly hovered interactive targets.
func (t Theme) HoverColor() lipgloss.Color {
	if t.Light {
		return lipgloss.Color("#0284c7")
	}
	return lipgloss.Color("#7dd3fc")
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
	command := lipgloss.Color("#ef4444")    // Crimson Red (Local Command Mode)
	danger := lipgloss.Color("#ef4444")     // Destructive Red
	purple := lipgloss.Color("#22d3ee")     // Cyber Cyan secondary tag
	surface := lipgloss.Color("#111319")    // Basalt Surface
	userBandBg := lipgloss.Color("#172033") // Dark Basalt-Oculus User Band
	toolBg := lipgloss.Color("#131824")     // Dark Subtle Tool Block
	modalBg := lipgloss.Color("#111827")    // Dark Monolithic Basalt Modal Surface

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
		UserBandBg: userBandBg,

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
		UserBand: lipgloss.NewStyle().
			Background(userBandBg).
			Foreground(text).
			Padding(1, 2),
		UserLabel: lipgloss.NewStyle().
			Bold(true).
			Foreground(accent),
		AsstLabel: lipgloss.NewStyle().
			Bold(true).
			Foreground(text),
		ThinkingText: lipgloss.NewStyle().
			Italic(true).
			Foreground(muted),
		MemoryLine: lipgloss.NewStyle().
			Foreground(success),
		MemoryBlock: lipgloss.NewStyle().
			BorderLeft(true).
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(success).
			Background(toolBg).
			Padding(0, 1),
		ToolBar: lipgloss.NewStyle().
			BorderLeft(true).
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(faint).
			PaddingLeft(1),
		ToolBlock: lipgloss.NewStyle().
			BorderLeft(true).
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(faint).
			Background(toolBg).
			Padding(0, 1),
		ToolHeader: lipgloss.NewStyle().
			Foreground(muted).
			Bold(true),
		CodeText: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#7dd3fc")),
		MetaText: lipgloss.NewStyle().
			Foreground(muted),
		FooterStyle: lipgloss.NewStyle().
			Foreground(muted).
			Padding(0, 1),
		JumpPill: lipgloss.NewStyle().
			Background(userBandBg).
			Foreground(accent).
			Bold(true).
			Padding(0, 2),
		ScopePill: lipgloss.NewStyle().
			Foreground(text).
			Bold(true),
		ScopePillMounted: lipgloss.NewStyle().
			Foreground(accent).
			Bold(true),
		KeyCap: lipgloss.NewStyle().
			Foreground(lipgloss.Color("#cbd5e1")).
			Bold(true),
		AmberPill: lipgloss.NewStyle().
			Foreground(warning).
			Bold(true),
		CyanPill: lipgloss.NewStyle().
			Foreground(accent).
			Bold(true),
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
			Border(lipgloss.NormalBorder()).
			BorderForeground(lipgloss.Color("#334155")).
			Background(modalBg).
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

// cyberRomanGlamourStyle builds a static editorial glamour stylesheet with ZERO runtime terminal queries
// and ZERO hardcoded background patches so it adapts cleanly to Catppuccin, Ghostty, and transparent terminals.
func cyberRomanGlamourStyle() ansi.StyleConfig {
	return editorialGlamourStyle(false)
}

func editorialGlamourStyle(light bool) ansi.StyleConfig {
	cfg := styles.DarkStyleConfig
	textCol := "#f4f4f6"
	subHeadCol := "#d9dde5"
	codeCol := "#7dd3fc"
	linkCol := "#22d3ee"
	if light {
		cfg = styles.LightStyleConfig
		textCol = "#111319"
		subHeadCol = "#333945"
		codeCol = "#0369a1"
		linkCol = "#0891b2"
	}
	cfg.Document.Margin = uintPtr(0)
	cfg.Document.Color = strPtr(textCol)
	cfg.Document.BackgroundColor = nil

	cfg.Heading.Color = strPtr(textCol)
	cfg.Heading.Bold = boolPtr(true)
	cfg.H1.Prefix = ""
	cfg.H1.Suffix = ""
	cfg.H1.BackgroundColor = nil
	cfg.H1.Color = strPtr(textCol)
	cfg.H2.Prefix = ""
	cfg.H2.Color = strPtr(textCol)
	cfg.H3.Prefix = ""
	cfg.H3.Color = strPtr(subHeadCol)

	cfg.Code.Prefix = ""
	cfg.Code.Suffix = ""
	cfg.Code.Color = strPtr(codeCol)
	cfg.Code.BackgroundColor = nil

	cfg.CodeBlock.Margin = uintPtr(1)
	cfg.CodeBlock.Color = strPtr(subHeadCol)
	cfg.CodeBlock.BackgroundColor = nil
	if cfg.CodeBlock.Chroma != nil {
		cp := *cfg.CodeBlock.Chroma
		cp.Background.BackgroundColor = nil
		cp.Text.Color = strPtr(textCol)
		cfg.CodeBlock.Chroma = &cp
	}

	cfg.Link.Color = strPtr(linkCol)
	cfg.LinkText.Color = strPtr(linkCol)
	cfg.Strong.Color = strPtr(textCol)
	cfg.BlockQuote.IndentToken = strPtr("│ ")

	// Calm editorial Markdown tables: crisp normal text cells (#e2e8f0 dark / #1e293b light) instead of loud cyan code highlights.
	tableTextCol := "#e2e8f0"
	if light {
		tableTextCol = "#1e293b"
	}
	cfg.Table.Color = strPtr(tableTextCol)
	cfg.Table.BackgroundColor = nil
	cfg.Table.CenterSeparator = strPtr("┼")
	cfg.Table.ColumnSeparator = strPtr("│")
	cfg.Table.RowSeparator = strPtr("─")
	return cfg
}

// RenderMarkdown renders assistant prose and code blocks cleanly via static dark editorial glamour styles.
func RenderMarkdown(md string, width int) string {
	return RenderMarkdownWithTheme(md, width, false)
}

// RenderMarkdownWithTheme renders assistant prose and code blocks cleanly for dark or light terminals.
// Prose stays transparent with soft sky-ice inline code, while fenced code blocks get a crisp tinted rail.
func RenderMarkdownWithTheme(md string, width int, light bool) string {
	md = strings.TrimSpace(md)
	if md == "" {
		return ""
	}
	if width < 24 {
		width = 24
	}
	if !strings.Contains(md, "```") {
		return renderGlamourProse(md, width, light)
	}
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var parts []string
	var proseBuf []string
	var codeBuf []string
	inFence := false
	fenceLang := ""

	flushProse := func() {
		if len(proseBuf) == 0 {
			return
		}
		chunk := strings.TrimSpace(strings.Join(proseBuf, "\n"))
		proseBuf = nil
		if chunk != "" {
			parts = append(parts, renderGlamourProse(chunk, width, light))
		}
	}
	flushCode := func() {
		parts = append(parts, renderFencedCodeBlock(strings.Join(codeBuf, "\n"), fenceLang, width, light))
		codeBuf = nil
		fenceLang = ""
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if !inFence {
				flushProse()
				inFence = true
				fenceLang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			} else {
				flushCode()
				inFence = false
			}
			continue
		}
		if inFence {
			codeBuf = append(codeBuf, line)
		} else {
			proseBuf = append(proseBuf, line)
		}
	}
	if inFence {
		flushCode()
	} else {
		flushProse()
	}
	return strings.Join(parts, "\n\n")
}

func renderGlamourProse(md string, width int, light bool) string {
	md = normalizeMarkdownTableCells(md)
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(editorialGlamourStyle(light)),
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

// normalizeMarkdownTableCells strips inline backticks inside markdown pipe-table rows so regular
// table cells render in calm normal text (#e2e8f0) instead of highlighting entire columns in bright code blue.
func normalizeMarkdownTableCells(md string) string {
	if !strings.Contains(md, "|") || !strings.Contains(md, "`") {
		return md
	}
	lines := strings.Split(md, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") && strings.Count(trimmed, "|") >= 3 {
			lines[i] = strings.ReplaceAll(line, "`", "")
		}
	}
	return strings.Join(lines, "\n")
}

func renderFencedCodeBlock(code, lang string, width int, light bool) string {
	bg := lipgloss.Color("#131824")
	fg := lipgloss.Color("#d9dde5")
	railCol := lipgloss.Color("#22d3ee")
	langCol := lipgloss.Color("#8b92a1")
	if light {
		bg = lipgloss.Color("#f0f3f7")
		fg = lipgloss.Color("#111319")
		railCol = lipgloss.Color("#0891b2")
		langCol = lipgloss.Color("#5b6270")
	}
	rail := lipgloss.NewStyle().Foreground(railCol).Render("▎")
	codeLineStyle := lipgloss.NewStyle().Background(bg).Foreground(fg).Width(maxInt(16, width-1)).Padding(0, 1)
	langStyle := lipgloss.NewStyle().Background(bg).Foreground(langCol).Width(maxInt(16, width-1)).Padding(0, 1)

	var out []string
	if lang != "" {
		out = append(out, rail+langStyle.Render(lang))
	}
	for _, cl := range strings.Split(strings.TrimRight(code, "\n"), "\n") {
		out = append(out, rail+codeLineStyle.Render(cl))
	}
	return strings.Join(out, "\n")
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

// RenderContextMeter draws a 6-cell hairline context micro-meter (▪▪▫▫▫▫) colored by fullness:
// muted Oculus cyan (<70%), amber (70-87%), crimson (>=88%).
func (t Theme) RenderContextMeter(pct float64) string {
	const cells = 6
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := int((pct/100.0)*float64(cells) + 0.5)
	if filled > cells {
		filled = cells
	}
	var fillCol lipgloss.Color
	switch {
	case pct >= 88:
		fillCol = t.Danger
	case pct >= 70:
		fillCol = t.Warning
	default:
		if t.Light {
			fillCol = lipgloss.Color("#0284c7")
		} else {
			fillCol = lipgloss.Color("#38bdf8")
		}
	}
	fillStyle := lipgloss.NewStyle().Foreground(fillCol)
	if pct >= 70 {
		fillStyle = fillStyle.Bold(true)
	}
	emptyStyle := t.Divider
	var b strings.Builder
	if filled > 0 {
		b.WriteString(fillStyle.Render(strings.Repeat("▪", filled)))
	}
	if filled < cells {
		b.WriteString(emptyStyle.Render(strings.Repeat("▫", cells-filled)))
	}
	return b.String()
}

var oculusArcFrames = []string{"◜", "◠", "◝", "◞", "◡", "◟"}

// OculusArcSpinner returns the 6-frame single-cell rotating Oculus arc glyph for frame.
func OculusArcSpinner(frame int) string {
	if frame < 0 {
		frame = 0
	}
	return oculusArcFrames[frame%len(oculusArcFrames)]
}

// ChevronPulse returns the canonical 1-cell calm chevron pulse ("›" <-> "»") for tight inline slots
// (terminal tab titles, compact uploading attachment tokens, narrow inline badges).
// Runs at 1.25Hz on the 10Hz TUI tick (400ms per phase) so motion stays calm and readable.
func ChevronPulse(frame int) string {
	if frame < 0 {
		frame = 0
	}
	if (frame/4)%2 == 0 {
		return "›"
	}
	return "»"
}

// RenderChevronPulse renders the 1-cell calm chevron pulse ("›" <-> "»") in luminous Oculus cyan (or col).
func (t Theme) RenderChevronPulse(frame int, col lipgloss.Color) string {
	c := col
	if c == "" || c == t.Accent {
		if t.Light {
			c = lipgloss.Color("#0284c7")
		} else {
			c = lipgloss.Color("#38bdf8")
		}
	}
	return lipgloss.NewStyle().Foreground(c).Bold(true).Render(ChevronPulse(frame))
}

// RenderUploadingToken renders a compact inline uploading attachment token:
// "[#1 › dolomiti.webp]" <-> "[#1 » dolomiti.webp]" pulsing calmly in Oculus cyan.
func (t Theme) RenderUploadingToken(index int, filename string, frame int) string {
	if index < 1 {
		index = 1
	}
	name := strings.TrimSpace(filename)
	if name == "" {
		name = "file"
	}
	accentCol := lipgloss.Color("#38bdf8")
	if t.Light {
		accentCol = lipgloss.Color("#0284c7")
	}
	st := lipgloss.NewStyle().Foreground(accentCol)
	chev := lipgloss.NewStyle().Foreground(accentCol).Bold(true).Render(ChevronPulse(frame))
	return st.Render(fmt.Sprintf("[#%d ", index)) + chev + st.Render(" "+name+"]")
}

// FormatCompactElapsed formats an active work duration compactly for the embedded hairline notch.
func FormatCompactElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := d.Seconds()
	if secs < 10 {
		return fmt.Sprintf("%.1fs", secs)
	}
	totalSecs := int(secs)
	if totalSecs < 60 {
		return fmt.Sprintf("%ds", totalSecs)
	}
	return fmt.Sprintf("%dm %02ds", totalSecs/60, totalSecs%60)
}

// RenderSpecularSweep renders label with a smooth 3-character bright specular peak gliding across
// the word at 10Hz using pure foreground colors (zero background fills).
func (t Theme) RenderSpecularSweep(label string, frame int, accentCol lipgloss.Color) string {
	runes := []rune(label)
	if len(runes) == 0 {
		return ""
	}
	// Smooth sweep across word + 5-frame calm breathing pause between sweeps.
	cycle := len(runes) + 6
	pos := (frame % cycle) - 1

	baseCol := t.Muted
	peakCol := lipgloss.Color("#f2f4f8")
	shoulderCol := lipgloss.Color("#7dd3fc")
	if t.Light {
		peakCol = lipgloss.Color("#0f172a")
		shoulderCol = lipgloss.Color("#0284c7")
	}
	switch accentCol {
	case t.Command, t.Danger:
		if t.Light {
			shoulderCol = lipgloss.Color("#dc2626")
		} else {
			shoulderCol = lipgloss.Color("#fca5a5")
		}
	case t.Warning:
		if t.Light {
			shoulderCol = lipgloss.Color("#d97706")
		} else {
			shoulderCol = lipgloss.Color("#fcd34d")
		}
	}

	baseStyle := lipgloss.NewStyle().Foreground(baseCol)
	shoulderStyle := lipgloss.NewStyle().Foreground(shoulderCol)
	peakStyle := lipgloss.NewStyle().Foreground(peakCol).Bold(true)

	var b strings.Builder
	for i, r := range runes {
		dist := i - pos
		if dist < 0 {
			dist = -dist
		}
		ch := string(r)
		switch {
		case dist == 0:
			b.WriteString(peakStyle.Render(ch))
		case dist == 1:
			b.WriteString(shoulderStyle.Render(ch))
		default:
			b.WriteString(baseStyle.Render(ch))
		}
	}
	return b.String()
}

// renderShimmerSpan renders an exact spanW-column hairline with a gliding 10-column gradient light beam.
func (t Theme) renderShimmerSpan(spanW int, frame int, pulseColor lipgloss.Color) string {
	if spanW <= 0 {
		return ""
	}
	if spanW < 4 {
		return t.Divider.Render(strings.Repeat("─", spanW))
	}
	const pulseW = 10
	cycle := spanW + pulseW
	if cycle < 1 {
		cycle = 1
	}
	pos := ((frame * 2) % cycle) - pulseW
	pStart := maxInt(0, pos)
	pEnd := minInt(spanW, pos+pulseW)
	if pEnd <= pStart {
		return t.Divider.Render(strings.Repeat("─", spanW))
	}

	leftLen := pStart
	pulseLen := pEnd - pStart
	rightLen := spanW - pEnd

	shoulderCol := t.Muted
	if pulseColor == t.Command {
		shoulderCol = t.Warning
	}
	shoulderStyle := lipgloss.NewStyle().Foreground(shoulderCol)
	coreStyle := lipgloss.NewStyle().Foreground(pulseColor).Bold(true)

	var b strings.Builder
	if leftLen > 0 {
		b.WriteString(t.Divider.Render(strings.Repeat("─", leftLen)))
	}
	if pulseLen <= 2 {
		b.WriteString(coreStyle.Render(strings.Repeat("━", pulseLen)))
	} else {
		leftS := minInt(2, pulseLen/4)
		rightS := minInt(2, pulseLen/4)
		if leftS == 0 {
			leftS = 1
		}
		if rightS == 0 {
			rightS = 1
		}
		coreLen := pulseLen - leftS - rightS
		if coreLen < 1 {
			coreLen = 1
			leftS = 0
			rightS = pulseLen - 1
		}
		if leftS > 0 {
			b.WriteString(shoulderStyle.Render(strings.Repeat("─", leftS)))
		}
		b.WriteString(coreStyle.Render(strings.Repeat("━", coreLen)))
		if rightS > 0 {
			b.WriteString(shoulderStyle.Render(strings.Repeat("─", rightS)))
		}
	}
	if rightLen > 0 {
		b.WriteString(t.Divider.Render(strings.Repeat("─", rightLen)))
	}
	return b.String()
}

// OculusStatusRule renders a single-line zero-height-jump embedded status notch inside the composer
// top hairline: "── ◜ Thinking ──────[beam]────── 1.2s  Esc ──" at exact display width.
// Uses pure foreground colors with zero background fills to preserve terminal transparency.
func (t Theme) OculusStatusRule(width, frame int, phase string, elapsed string, accentCol lipgloss.Color, showEsc bool) string {
	if width <= 0 {
		return ""
	}
	if width < 14 {
		return t.Divider.Render(strings.Repeat("─", width))
	}

	luminousCol := accentCol
	if accentCol == t.Accent || accentCol == "" {
		if t.Light {
			luminousCol = lipgloss.Color("#0284c7")
		} else {
			luminousCol = lipgloss.Color("#38bdf8")
		}
	}
	phase = strings.TrimSpace(phase)
	if phase == "" {
		phase = "Thinking"
	}
	elapsed = strings.TrimSpace(elapsed)

	includeEsc := showEsc && width >= 64
	includeElapsed := elapsed != ""

	buildRight := func(withElapsed, withEsc bool) (string, int) {
		var parts []string
		if withElapsed {
			parts = append(parts, t.MetaText.Render(elapsed))
		}
		if withEsc {
			escCol := lipgloss.Color("#e2e8f0")
			if t.Light {
				escCol = lipgloss.Color("#111319")
			}
			parts = append(parts, lipgloss.NewStyle().Foreground(escCol).Bold(true).Render("Esc"))
		}
		if len(parts) == 0 {
			s := t.Divider.Render("──")
			return s, 2
		}
		joined := " " + strings.Join(parts, "  ") + " " + t.Divider.Render("──")
		return joined, lipgloss.Width(joined)
	}

	rightStr, rightW := buildRight(includeElapsed, includeEsc)

	// Lead "── " (3) + arc (1) + " " (1) + phase + " " (1) = 6 + len(phase)
	const minMid = 2
	maxPhaseW := width - 6 - rightW - minMid
	if maxPhaseW < 4 && includeEsc {
		includeEsc = false
		rightStr, rightW = buildRight(includeElapsed, false)
		maxPhaseW = width - 6 - rightW - minMid
	}
	if maxPhaseW < 4 && includeElapsed {
		includeElapsed = false
		rightStr, rightW = buildRight(false, false)
		maxPhaseW = width - 6 - rightW - minMid
	}
	if maxPhaseW < 1 {
		return t.renderShimmerSpan(width, frame, luminousCol)
	}
	if lipgloss.Width(phase) > maxPhaseW {
		r := []rune(phase)
		if len(r) > maxPhaseW {
			phase = string(r[:maxPhaseW])
		}
	}

	arcStr := lipgloss.NewStyle().Foreground(luminousCol).Bold(true).Render(OculusArcSpinner(frame))
	phaseStr := t.RenderSpecularSweep(phase, frame, accentCol)
	leftStr := t.Divider.Render("──") + " " + arcStr + " " + phaseStr + " "
	leftW := lipgloss.Width(leftStr)

	midW := width - leftW - rightW
	if midW < 0 {
		midW = 0
	}
	midStr := t.renderShimmerSpan(midW, frame, luminousCol)
	return leftStr + midStr + rightStr
}

// RenderMicroBeam renders a crisp 4-cell traveling Oculus micro-beam (┄━┄┄ -> ┄┄━┄ -> ┄┄┄━)
// for active running rows (cyan) or a calm steady warm amber beam (┄━━┄) for waiting approvals.
func (t Theme) RenderMicroBeam(frame int, col lipgloss.Color, animated bool) string {
	if !animated {
		dim := t.Divider.Render("┄")
		core := lipgloss.NewStyle().Foreground(col).Bold(true).Render("━━")
		return dim + core + dim
	}
	if frame < 0 {
		frame = 0
	}
	pos := (frame / 2) % 4
	peakCol := lipgloss.Color("#e0f2fe")
	if t.Light {
		peakCol = col
	}
	if col == t.Warning {
		peakCol = lipgloss.Color("#fef3c7")
		if t.Light {
			peakCol = col
		}
	}
	var b strings.Builder
	for i := 0; i < 4; i++ {
		if i == pos {
			b.WriteString(lipgloss.NewStyle().Foreground(peakCol).Bold(true).Render("━"))
		} else if i == (pos+3)%4 {
			b.WriteString(lipgloss.NewStyle().Foreground(col).Render("┄"))
		} else {
			b.WriteString(t.Divider.Render("┄"))
		}
	}
	return b.String()
}

// RenderVerticalRailGlyph renders a 1-cell vertical left rail ("▎") for line idx out of total lines.
// While running, a bright specular cyan highlight travels vertically down the rail; on completion
// it locks solid emerald (success) or crimson (error).
func (t Theme) RenderVerticalRailGlyph(lineIdx, totalLines, frame int, running, isErr bool) string {
	if !running {
		col := t.Success
		if isErr {
			col = t.Danger
		}
		return lipgloss.NewStyle().Foreground(col).Render("▎")
	}
	if totalLines < 1 {
		totalLines = 1
	}
	pos := frame % (totalLines + 2)
	dist := lineIdx - pos
	if dist < 0 {
		dist = -dist
	}
	peakCol := lipgloss.Color("#e0f2fe")
	midCol := lipgloss.Color("#38bdf8")
	if t.Light {
		peakCol = lipgloss.Color("#0284c7")
		midCol = lipgloss.Color("#0891b2")
	}
	switch {
	case dist == 0:
		return lipgloss.NewStyle().Foreground(peakCol).Bold(true).Render("▎")
	case dist == 1:
		return lipgloss.NewStyle().Foreground(midCol).Render("▎")
	default:
		return t.Divider.Render("▎")
	}
}

// ShimmerRule draws a kinetic hairline divider with a smooth 10-column glowing pulse gliding across width.
func (t Theme) ShimmerRule(width int, frame int, pulseColor lipgloss.Color) string {
	if width < 4 {
		width = 4
	}
	return t.renderShimmerSpan(width, frame, pulseColor)
}
