package tui

import (
	"fmt"
	"github.com/muesli/termenv"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/config"
)

// Theme defines a calm, static Cyber-Roman palette with pre-cached lipgloss styles.
type Theme struct {
	Light                                                                                      bool
	Accent, AccentSoft, Muted, Faint, Text, Success, Warning, Command, Danger, Purple, Surface lipgloss.Color
	UserBandBg, ToolBg, PeekBg, hoverCol, luminous                                             lipgloss.Color
	TabActive, TabInactive, Divider, UserBar, UserBand, UserLabel, AsstLabel, ThinkingText     lipgloss.Style
	MemoryLine, MemoryBlock, ToolBar, ToolBlock, ToolHeader, CodeText, MetaText, FooterStyle   lipgloss.Style
	JumpPill, ScopePill, ScopePillMounted, KeyCap, AmberPill, CyanPill                         lipgloss.Style
	BadgeOK, BadgeWarn, BadgeCmd, BadgeErr, BadgeInfo, BadgeSub, OverlayFrame, SelectedRow     lipgloss.Style
	DiffAdd, DiffDel, DiffHunk                                                                 lipgloss.Style
	DiffAddTint, DiffDelTint, DiffGutter, DiffFileHeader                                       lipgloss.Style
	ForgeBand, ForgeBandTitle, ForgeBandMeta, ForgeBandKeyCap                                  lipgloss.Style
	ForgeBandHover, ForgeBandHoverUL, ForgeBandTabActive, ForgeBandTabIdle                     lipgloss.Style
	ForgeBandBadgeInfo, ForgeBandBadgeWarn, ForgeBandBadgeOK, ForgeBandBadgeErr                lipgloss.Style
	ForgeBandBadgeIce, ForgeBandDiffAdd, ForgeBandDiffDel, ForgeBandRule                       lipgloss.Style
	TextStyle, WarnStyle, LuminousStyle, LuminousBold, HoverStyle, HoverBold, HoverUnderline   lipgloss.Style
	ActiveTabStyle, EscBold, DimBackdrop                                                       lipgloss.Style
	UserBandText, UserBandMeta, UserBandFork, UserBandChip                                     lipgloss.Style
	ToolBgTextBold, ToolBgMuted, ToolBgCode, ToolBgErr, ToolBgAccent, ToolBgOK, ToolBgCard     lipgloss.Style
	PeekText, PeekPrefix, PeekCard, PeakBold, ShoulderCyan, ShoulderDanger, ShoulderWarn       lipgloss.Style
	CodeBlockLine, CodeBlockLang, SubtlePill, FaintItalic, ModalDimText                        lipgloss.Style
	HoverRail, UserEdgeAccent, UserEdgeWarn, CodeRail, DividerDash2                            string
	RailPeak, RailMid, RailDoneOK, RailDoneErr, RailDim                                        string
	MicroDim, MicroBeamCyan, MicroBeamWarn, MicroPeakCyanStr, MicroPeakWarnStr                 string
	ForgeEdgeForgingA, ForgeEdgeForgingB, ForgeEdgeWarn, ForgeEdgeOK, ForgeEdgeFrozen          string
	ForgeEdgeErr                                                                               string
	PrimaryChip, RowBand, RowBandBold, RowBandMeta, RowBandAccent, RowBandWarn, OverlayFull    lipgloss.Style
	DiffFileBand                                                                               lipgloss.Style
}

type paletteSpec struct {
	light                                                                          bool
	accent, accentSoft, muted, faint, text, success, warning, danger, surface      lipgloss.Color
	userBandBg, toolBg, modalBg, modalBorder, codeFg, keyCapFg, amberFg, cyanFg    lipgloss.Color
	hoverCol, luminous, activeTabFg, escFg, dimBackdrop, peekBg                    lipgloss.Color
	peakFg, shoulderRed, shoulderWarn, microPeakCyan, microPeakWarn, railPeak, cbF lipgloss.Color
	diffAddBg, diffDelBg                                                           lipgloss.Color
}

var (
	darkPalette = paletteSpec{
		false, "#22d3ee", "#171a22", "#8b92a1", "#5f6d85", "#f4f4f6", "#34d399", "#f59e0b", "#f87171", "#111319",
		"#172033", "#131824", "#111827", "#5f6d85", "#7dd3fc", "#cbd5e1", "#f59e0b", "#22d3ee",
		"#7dd3fc", "#38bdf8", "#f2f4f8", "#e2e8f0", "#475569", "#221b11",
		"#f2f4f8", "#fca5a5", "#fcd34d", "#e0f2fe", "#fef3c7", "#e0f2fe", "#d9dde5",
		"#10261e", "#2b141a",
	}
	lightPalette = paletteSpec{
		true, "#0891b2", "#ecece8", "#5b6270", "#8a93a3", "#111319", "#059669", "#d97706", "#dc2626", "#ffffff",
		"#e6ebf1", "#f0f3f7", "#f8fafc", "#8a93a3", "#0369a1", "#334155", "#b45309", "#0e7490",
		"#0284c7", "#0284c7", "#111319", "#111319", "#94a3b8", "#fef7e6",
		"#0f172a", "#dc2626", "#d97706", "#0891b2", "#d97706", "#0284c7", "#111319",
		"#e6f7ef", "#fce8ea",
	}
	cachedDarkTheme  = buildTheme(darkPalette, nil)
	cachedLightTheme = buildTheme(lightPalette, nil)
)

func buildTheme(p paletteSpec, r *lipgloss.Renderer) Theme {
	newStyle := lipgloss.NewStyle
	if r != nil {
		newStyle = r.NewStyle
	}
	fg := func(c lipgloss.Color) lipgloss.Style { return newStyle().Foreground(c) }
	fgB := func(c lipgloss.Color) lipgloss.Style { return newStyle().Foreground(c).Bold(true) }
	bgFg := func(bg, c lipgloss.Color) lipgloss.Style { return newStyle().Background(bg).Foreground(c) }

	div, acc, warn, errSt, okSt, hov := fg(p.faint), fg(p.accent), fg(p.warning), fg(p.danger), fg(p.success), fg(p.hoverCol)
	mountedFg, railMid := pick(p.light, p.luminous, p.accent), pick(p.light, p.accent, p.luminous)
	return Theme{
		Light: p.light, Accent: p.accent, AccentSoft: p.accentSoft, Muted: p.muted, Faint: p.faint,
		Text: p.text, Success: p.success, Warning: p.warning, Command: p.danger, Danger: p.danger,
		Purple: p.accent, Surface: p.surface, UserBandBg: p.userBandBg, ToolBg: p.toolBg,
		PeekBg: p.peekBg, hoverCol: p.hoverCol, luminous: p.luminous,
		TabActive: fgB(p.accent).Padding(0, 1), TabInactive: fg(p.muted).Padding(0, 1), Divider: div,
		UserBar:  newStyle().BorderLeft(true).BorderStyle(lipgloss.ThickBorder()).BorderForeground(p.accent).PaddingLeft(1),
		UserBand: bgFg(p.userBandBg, p.text).Padding(1, 2), UserLabel: fgB(p.accent), AsstLabel: fgB(p.text),
		ThinkingText: fg(p.muted).Italic(true), MemoryLine: okSt,
		MemoryBlock: newStyle().BorderLeft(true).BorderStyle(lipgloss.NormalBorder()).BorderForeground(p.success).Background(p.toolBg).Padding(0, 1),
		ToolBar:     newStyle().BorderLeft(true).BorderStyle(lipgloss.NormalBorder()).BorderForeground(p.faint).PaddingLeft(1),
		ToolBlock:   newStyle().BorderLeft(true).BorderStyle(lipgloss.NormalBorder()).BorderForeground(p.faint).Background(p.toolBg).Padding(0, 1),
		ToolHeader:  fgB(p.muted), CodeText: fg(p.codeFg), MetaText: fg(p.muted), FooterStyle: fg(p.muted).Padding(0, 1),
		JumpPill: bgFg(p.userBandBg, p.accent).Bold(true).Padding(0, 2), ScopePill: fgB(p.text), ScopePillMounted: fgB(mountedFg),
		KeyCap: fgB(p.keyCapFg), AmberPill: fgB(p.amberFg), CyanPill: fgB(p.cyanFg),
		BadgeOK: fgB(p.success), BadgeWarn: fgB(p.warning), BadgeCmd: fgB(p.danger), BadgeErr: fgB(p.danger), BadgeInfo: fgB(p.accent), BadgeSub: fgB(p.accent),
		OverlayFrame: newStyle().Border(lipgloss.NormalBorder()).BorderForeground(p.modalBorder).Background(p.modalBg).Padding(1, 2),
		SelectedRow:  fgB(p.text), DiffAdd: okSt, DiffDel: errSt, DiffHunk: acc,
		DiffAddTint:        bgFg(p.diffAddBg, p.success),
		DiffDelTint:        bgFg(p.diffDelBg, p.danger),
		DiffGutter:         fg(p.muted).Faint(true),
		DiffFileHeader:     fgB(p.codeFg),
		ForgeBand:          bgFg(p.userBandBg, p.text),
		ForgeBandTitle:     bgFg(p.userBandBg, p.text).Bold(true),
		ForgeBandMeta:      bgFg(p.userBandBg, p.muted),
		ForgeBandKeyCap:    bgFg(p.userBandBg, p.keyCapFg).Bold(true),
		ForgeBandHover:     bgFg(p.userBandBg, p.hoverCol).Bold(true),
		ForgeBandHoverUL:   bgFg(p.userBandBg, p.hoverCol).Bold(true).Underline(true),
		ForgeBandTabActive: bgFg(p.userBandBg, p.accent).Bold(true).Underline(true),
		ForgeBandTabIdle:   bgFg(p.userBandBg, p.muted),
		ForgeBandBadgeInfo: bgFg(p.userBandBg, p.accent).Bold(true),
		ForgeBandBadgeWarn: bgFg(p.userBandBg, p.warning).Bold(true),
		ForgeBandBadgeOK:   bgFg(p.userBandBg, p.success).Bold(true),
		ForgeBandBadgeErr:  bgFg(p.userBandBg, p.danger).Bold(true),
		ForgeBandBadgeIce:  bgFg(p.userBandBg, p.hoverCol).Bold(true),
		ForgeBandDiffAdd:   bgFg(p.userBandBg, p.success),
		ForgeBandDiffDel:   bgFg(p.userBandBg, p.danger),
		ForgeBandRule:      bgFg(p.userBandBg, p.faint),
		TextStyle:          fg(p.text), WarnStyle: warn, LuminousStyle: fg(p.luminous), LuminousBold: fgB(p.luminous),
		HoverStyle: hov, HoverBold: fgB(p.hoverCol), HoverUnderline: fgB(p.hoverCol).Underline(true),
		ActiveTabStyle: fgB(p.activeTabFg).Underline(true).Reverse(reducedColor()), EscBold: fgB(p.escFg), DimBackdrop: fg(p.dimBackdrop),
		UserBandText: bgFg(p.userBandBg, p.text), UserBandMeta: bgFg(p.userBandBg, p.muted),
		UserBandFork: bgFg(p.userBandBg, p.warning).Bold(true), UserBandChip: bgFg(p.userBandBg, p.accent),
		ToolBgTextBold: bgFg(p.toolBg, p.text).Bold(true), ToolBgMuted: bgFg(p.toolBg, p.muted),
		ToolBgCode: bgFg(p.toolBg, p.codeFg), ToolBgErr: bgFg(p.toolBg, p.danger).Bold(true),
		ToolBgAccent: bgFg(p.toolBg, p.accent).Bold(true), ToolBgOK: bgFg(p.toolBg, p.success).Bold(true),
		ToolBgCard: newStyle().Background(p.toolBg).Padding(0, 1),
		PeekText:   bgFg(p.peekBg, p.text), PeekPrefix: bgFg(p.peekBg, p.warning).Bold(true),
		PeekCard: bgFg(p.peekBg, p.text).Padding(0, 2), PeakBold: fgB(p.peakFg),
		ShoulderCyan: hov, ShoulderDanger: fg(p.shoulderRed), ShoulderWarn: fg(p.shoulderWarn),
		CodeBlockLine: bgFg(p.toolBg, p.cbF).Padding(0, 1), CodeBlockLang: bgFg(p.toolBg, p.muted).Padding(0, 1),
		SubtlePill: bgFg(p.accentSoft, p.text).Padding(0, 1), FaintItalic: fg(p.muted).Faint(true).Italic(true), ModalDimText: fg(p.muted).Faint(true),
		HoverRail: hov.Render("▏"), UserEdgeAccent: acc.Render("▌"), UserEdgeWarn: warn.Render("▌"),
		CodeRail: acc.Render("▎"), DividerDash2: div.Render("──"),
		RailPeak: fgB(p.railPeak).Render("▎"), RailMid: fg(railMid).Render("▎"),
		RailDoneOK: okSt.Render("▎"), RailDoneErr: errSt.Render("▎"), RailDim: div.Render("▎"),
		MicroDim: div.Render("┄"), MicroBeamCyan: acc.Render("┄"), MicroBeamWarn: warn.Render("┄"),
		MicroPeakCyanStr: fgB(p.microPeakCyan).Render("━"), MicroPeakWarnStr: fgB(p.microPeakWarn).Render("━"),
		ForgeEdgeForgingA: acc.Render("▌"), ForgeEdgeForgingB: fgB(p.luminous).Render("▌"),
		ForgeEdgeWarn: warn.Render("▌"), ForgeEdgeOK: okSt.Render("▌"),
		ForgeEdgeFrozen: hov.Render("▌"), ForgeEdgeErr: errSt.Render("▌"),
		PrimaryChip: bgFg(p.accent, p.surface).Bold(true).Reverse(ColorProfile() == termenv.Ascii),
		RowBand:     bgFg(p.userBandBg, p.text), RowBandBold: bgFg(p.userBandBg, p.text).Bold(true).Reverse(ColorProfile() == termenv.Ascii),
		RowBandMeta: bgFg(p.userBandBg, p.muted), RowBandAccent: bgFg(p.userBandBg, p.accent).Bold(true),
		RowBandWarn: bgFg(p.userBandBg, p.warning), OverlayFull: bgFg(p.modalBg, p.text),
		DiffFileBand: bgFg(p.userBandBg, p.codeFg).Bold(true),
	}
}

func NewTheme(light bool) Theme { return pick(light, cachedLightTheme, cachedDarkTheme) }

func ThemeByName(name string) Theme {
	return NewTheme(strings.EqualFold(strings.TrimSpace(name), "light"))
}

// ThemeByNameWithRenderer builds a Theme bound to a specific lipgloss.Renderer (e.g. per-SSH session).
func ThemeByNameWithRenderer(name string, r *lipgloss.Renderer) Theme {
	if r == nil {
		return ThemeByName(name)
	}
	if strings.EqualFold(strings.TrimSpace(name), "light") {
		return buildTheme(lightPalette, r)
	}
	return buildTheme(darkPalette, r)
}
func LightTheme() Theme                    { return cachedLightTheme }
func DefaultTheme() Theme                  { return cachedDarkTheme }
func (t Theme) HoverColor() lipgloss.Color { return t.hoverCol }

func ptr[T any](v T) *T { return &v }

func editorialGlamourStyle(light bool) ansi.StyleConfig {
	cfg := styles.DarkStyleConfig
	textCol, subHeadCol, codeCol, linkCol, tableTextCol := "#f4f4f6", "#d9dde5", "#7dd3fc", "#22d3ee", "#e2e8f0"
	if light {
		cfg = styles.LightStyleConfig
		textCol, subHeadCol, codeCol, linkCol, tableTextCol = "#111319", "#333945", "#0369a1", "#0891b2", "#1e293b"
	}
	cfg.Document.Margin, cfg.Document.Color, cfg.Document.BackgroundColor = ptr(uint(0)), ptr(textCol), nil
	cfg.Heading.Color, cfg.Heading.Bold = ptr(textCol), ptr(true)
	cfg.H1.Prefix, cfg.H1.Suffix, cfg.H1.BackgroundColor, cfg.H1.Color = "", "", nil, ptr(textCol)
	cfg.H2.Prefix, cfg.H2.Color = "", ptr(textCol)
	cfg.H3.Prefix, cfg.H3.Color = "", ptr(subHeadCol)
	cfg.Code.Prefix, cfg.Code.Suffix, cfg.Code.Color, cfg.Code.BackgroundColor = "", "", ptr(codeCol), nil
	cfg.CodeBlock.Margin, cfg.CodeBlock.Color, cfg.CodeBlock.BackgroundColor = ptr(uint(1)), ptr(subHeadCol), nil
	if cfg.CodeBlock.Chroma != nil {
		cp := *cfg.CodeBlock.Chroma
		cp.Background.BackgroundColor, cp.Text.Color = nil, ptr(textCol)
		cfg.CodeBlock.Chroma = &cp
	}
	cfg.Link.Color, cfg.LinkText.Color, cfg.Strong.Color = ptr(linkCol), ptr(linkCol), ptr(textCol)
	cfg.BlockQuote.IndentToken = ptr("│ ")
	cfg.Table.Color, cfg.Table.BackgroundColor = ptr(tableTextCol), nil
	cfg.Table.CenterSeparator, cfg.Table.ColumnSeparator, cfg.Table.RowSeparator = ptr("┼"), ptr("│"), ptr("─")
	return cfg
}

type glamourPoolKey struct {
	width int
	light bool
}

var (
	glamourPoolMu sync.Mutex
	glamourPools  = make(map[glamourPoolKey]*sync.Pool)
)

func getGlamourPool(width int, light bool) *sync.Pool {
	key := glamourPoolKey{width, light}
	glamourPoolMu.Lock()
	defer glamourPoolMu.Unlock()
	if p, ok := glamourPools[key]; ok {
		return p
	}
	if len(glamourPools) >= 32 {
		clear(glamourPools)
	}
	styleCfg := editorialGlamourStyle(light)
	p := &sync.Pool{New: func() any {
		if r, err := glamour.NewTermRenderer(glamour.WithStyles(styleCfg), glamour.WithWordWrap(width), glamour.WithColorProfile(ColorProfile())); err == nil {
			return r
		}
		return nil
	}}
	glamourPools[key] = p
	return p
}

func RenderMarkdown(md string, width int) string { return RenderMarkdownWithTheme(md, width, false) }

// mdSegment is one rendered piece of a reply: prose, or a fenced code block with its raw code.
type mdSegment struct {
	Rendered, Code string
	IsCode         bool
}

func RenderMarkdownWithTheme(md string, width int, light bool) string {
	segs := renderMarkdownSegments(md, width, light)
	parts := make([]string, len(segs))
	for i, sg := range segs {
		parts[i] = sg.Rendered
	}
	return strings.Join(parts, "\n\n")
}

// renderMarkdownSegments renders markdown and keeps fenced code blocks apart, so a block
// can be copied as clean text without its rail or padding.
func renderMarkdownSegments(md string, width int, light bool) []mdSegment {
	md = strings.TrimSpace(md)
	if md == "" {
		return nil
	}
	width = max(24, width)
	if !strings.Contains(md, "```") {
		return []mdSegment{{Rendered: renderGlamourProse(md, width, light)}}
	}
	var segs []mdSegment
	var proseBuf, codeBuf []string
	inFence, fenceLang := false, ""
	flushProse := func() {
		if chunk := strings.TrimSpace(strings.Join(proseBuf, "\n")); chunk != "" {
			segs = append(segs, mdSegment{Rendered: renderGlamourProse(chunk, width, light)})
		}
		proseBuf = nil
	}
	flushCode := func() {
		th, w := NewTheme(light), max(16, width-1)
		codeLineStyle := th.CodeBlockLine.Width(w)
		code := strings.TrimRight(strings.Join(codeBuf, "\n"), "\n")
		var out []string
		if fenceLang != "" {
			out = append(out, th.CodeRail+th.CodeBlockLang.Width(w).Render(fenceLang))
		}
		for cl := range strings.SplitSeq(code, "\n") {
			out = append(out, th.CodeRail+codeLineStyle.Render(cl))
		}
		segs, codeBuf, fenceLang = append(segs, mdSegment{Rendered: strings.Join(out, "\n"), Code: code, IsCode: true}), nil, ""
	}
	for line := range strings.SplitSeq(strings.ReplaceAll(md, "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "```") {
			if !inFence {
				flushProse()
				inFence, fenceLang = true, strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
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
	return segs
}

var mdListItemRe = regexp.MustCompile(`^(\s*)([-*+]|\d+[.)])\s+(.*)$`)

// renderGlamourProse renders prose. List items are laid out here so that wrapped lines
// hang under the item text instead of under the bullet.
func renderGlamourProse(md string, width int, light bool) string {
	lines := strings.Split(md, "\n")
	if !slices.ContainsFunc(lines, func(l string) bool { return mdListItemRe.MatchString(l) }) {
		return renderGlamourBlock(md, width, light)
	}
	var out, buf []string
	flush := func() {
		if chunk := strings.TrimSpace(strings.Join(buf, "\n")); chunk != "" {
			out = append(out, renderGlamourBlock(chunk, width, light))
		}
		buf = nil
	}
	for i := 0; i < len(lines); i++ {
		m := mdListItemRe.FindStringSubmatch(lines[i])
		if m == nil {
			buf = append(buf, lines[i])
			continue
		}
		flush()
		var items []string
		for i < len(lines) {
			m = mdListItemRe.FindStringSubmatch(lines[i])
			if m == nil {
				if strings.TrimSpace(lines[i]) == "" {
					if i+1 < len(lines) && mdListItemRe.MatchString(lines[i+1]) {
						i++
						continue
					}
					break
				}
				if len(items) == 0 || !strings.HasPrefix(lines[i], " ") {
					break
				}
				items[len(items)-1] += " " + strings.TrimSpace(lines[i])
				i++
				continue
			}
			indent := (len(strings.ReplaceAll(m[1], "\t", "  ")) / 2) * 2
			marker := "• "
			if m[2] != "-" && m[2] != "*" && m[2] != "+" {
				marker = strings.TrimRight(m[2], ".)") + ". "
			}
			pad := strings.Repeat(" ", indent)
			body := strings.Split(renderGlamourBlock(m[3], max(16, width-indent-len([]rune(marker))), light), "\n")
			for bi, bl := range body {
				body[bi] = pad + pick(bi == 0, marker, strings.Repeat(" ", len([]rune(marker)))) + strings.TrimRight(bl, " ")
			}
			items = append(items, strings.Join(body, "\n"))
			i++
		}
		i--
		out = append(out, strings.Join(items, "\n"))
	}
	flush()
	return strings.Join(out, "\n\n")
}

func renderGlamourBlock(md string, width int, light bool) string {
	if strings.Contains(md, "|") && strings.Contains(md, "`") {
		lines := strings.Split(md, "\n")
		for i, line := range lines {
			if t := strings.TrimSpace(line); strings.HasPrefix(t, "|") && strings.HasSuffix(t, "|") && strings.Count(t, "|") >= 3 {
				lines[i] = strings.ReplaceAll(line, "`", "")
			}
		}
		md = strings.Join(lines, "\n")
	}
	pool := getGlamourPool(width, light)
	r, ok := pool.Get().(*glamour.TermRenderer)
	if !ok || r == nil {
		return md
	}
	defer pool.Put(r)
	if out, err := r.Render(md); err == nil {
		return strings.Trim(out, "\n")
	}
	return md
}

func (t Theme) renderGauge(fillPct, usedPct float64, cells int) string {
	filled := min(cells, int((max(0.0, min(100.0, fillPct))/100.0)*float64(cells)+0.5))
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

func (t Theme) RenderSegmentedGauge(usedPct float64, cells int) string {
	u := max(0.0, min(100.0, usedPct))
	return t.renderGauge(u, u, max(4, cells))
}

func (t Theme) RenderQuotaBar(remPct float64, width int) string {
	r := max(0.0, min(100.0, remPct))
	return t.renderGauge(r, 100-r, pick(width < 4, 8, width))
}

func FormatCountdown(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	d := time.Until(*t)
	if d <= time.Minute {
		return "soon"
	}
	mins := int(d.Minutes())
	if days := mins / 1440; days > 0 {
		return fmt.Sprintf("%dd%dh", days, (mins%1440)/60)
	}
	if hours := mins / 60; hours > 0 {
		return fmt.Sprintf("%dh%dm", hours, mins%60)
	}
	return fmt.Sprintf("%dm", mins)
}

func (t Theme) fgStyleForColor(col lipgloss.Color) lipgloss.Style {
	switch col {
	case t.Warning:
		return t.WarnStyle
	case t.Command, t.Danger:
		return t.DiffDel
	case t.Accent:
		return t.DiffHunk
	case t.Success:
		return t.DiffAdd
	case t.luminous:
		return t.LuminousStyle
	default:
		return lipgloss.NewStyle().Foreground(col)
	}
}

func (t Theme) boldStyleForColor(col lipgloss.Color) lipgloss.Style {
	switch col {
	case "", t.Accent, t.luminous:
		return t.LuminousBold
	case t.Warning:
		return t.BadgeWarn
	case t.Command, t.Danger:
		return t.BadgeErr
	case t.Success:
		return t.BadgeOK
	default:
		return lipgloss.NewStyle().Foreground(col).Bold(true)
	}
}

func (t Theme) Rule(width int) string { return t.Divider.Render(strings.Repeat("─", max(4, width))) }
func (t Theme) RuleColored(width int, col lipgloss.Color) string {
	return t.fgStyleForColor(col).Render(strings.Repeat("─", max(4, width)))
}

func (t Theme) RenderContextMeter(pct float64) string {
	const cells = 6
	pct = max(0.0, min(100.0, pct))
	filled := min(cells, int((pct/100.0)*float64(cells)+0.5))
	fillStyle := pick(pct >= 88, t.BadgeErr, pick(pct >= 70, t.BadgeWarn, t.LuminousStyle))
	return pick(filled > 0, fillStyle.Render(strings.Repeat("▪", filled)), "") +
		pick(filled < cells, t.Divider.Render(strings.Repeat("▫", cells-filled)), "")
}

var oculusArcFrames = []string{"◜", "◠", "◝", "◞", "◡", "◟"}

func OculusArcSpinner(frame int) string { return oculusArcFrames[max(0, frame)%len(oculusArcFrames)] }
func ChevronPulse(frame int) string     { return pick((max(0, frame)/4)%2 == 0, "›", "»") }

func (t Theme) RenderUploadingToken(index int, filename string, frame int) string {
	return t.LuminousStyle.Render(fmt.Sprintf("[#%d ", max(1, index))) +
		t.LuminousBold.Render(ChevronPulse(frame)) +
		t.LuminousStyle.Render(" "+defaultIfEmpty(filename, "file")+"]")
}

func FormatCompactElapsed(d time.Duration) string {
	d = max(0, d)
	if secs := d.Seconds(); secs < 10 {
		return fmt.Sprintf("%.1fs", secs)
	}
	if totalSecs := int(d.Seconds()); totalSecs < 60 {
		return fmt.Sprintf("%ds", totalSecs)
	} else {
		return fmt.Sprintf("%dm %02ds", totalSecs/60, totalSecs%60)
	}
}

func (t Theme) RenderSpecularSweep(label string, frame int, accentCol lipgloss.Color) string {
	runes := []rune(label)
	if len(runes) == 0 {
		return ""
	}
	pos := (frame % (len(runes) + 6)) - 1
	shoulderStyle := pick(accentCol == t.Command || accentCol == t.Danger, t.ShoulderDanger, pick(accentCol == t.Warning, t.ShoulderWarn, t.ShoulderCyan))
	var b strings.Builder
	for i, r := range runes {
		d := i - pos
		switch max(d, -d) {
		case 0:
			b.WriteString(t.PeakBold.Render(string(r)))
		case 1:
			b.WriteString(shoulderStyle.Render(string(r)))
		default:
			b.WriteString(t.MetaText.Render(string(r)))
		}
	}
	return b.String()
}

func (t Theme) renderShimmerSpan(spanW, frame int, pulseColor lipgloss.Color) string {
	if spanW <= 0 {
		return ""
	}
	const pulseW = 10
	pos := (frame % (spanW + pulseW)) - pulseW
	pStart, pEnd := max(0, pos), min(spanW, pos+pulseW)
	if spanW < 4 || pEnd <= pStart {
		return t.Divider.Render(strings.Repeat("─", spanW))
	}
	shoulderStyle, coreStyle := pick(pulseColor == t.Command, t.WarnStyle, t.MetaText), t.boldStyleForColor(pulseColor)
	var b strings.Builder
	if pStart > 0 {
		b.WriteString(t.Divider.Render(strings.Repeat("─", pStart)))
	}
	if pulseLen := pEnd - pStart; pulseLen <= 2 {
		b.WriteString(coreStyle.Render(strings.Repeat("━", pulseLen)))
	} else {
		leftS := max(1, min(2, pulseLen/4))
		rightS, coreLen := leftS, pulseLen-2*leftS
		if coreLen < 1 {
			coreLen, leftS, rightS = 1, 0, pulseLen-1
		}
		if leftS > 0 {
			b.WriteString(shoulderStyle.Render(strings.Repeat("─", leftS)))
		}
		b.WriteString(coreStyle.Render(strings.Repeat("━", coreLen)))
		if rightS > 0 {
			b.WriteString(shoulderStyle.Render(strings.Repeat("─", rightS)))
		}
	}
	if rightLen := spanW - pEnd; rightLen > 0 {
		b.WriteString(t.Divider.Render(strings.Repeat("─", rightLen)))
	}
	return b.String()
}

func (t Theme) OculusStatusRule(width, frame int, phase, elapsed string, accentCol lipgloss.Color, showEsc bool) string {
	if width <= 0 {
		return ""
	}
	if width < 14 {
		return t.Divider.Render(strings.Repeat("─", width))
	}
	luminousCol := accentCol
	if accentCol == t.Accent || accentCol == "" {
		luminousCol = t.luminous
	}
	phase, elapsed = defaultIfEmpty(phase, "Thinking"), strings.TrimSpace(elapsed)
	var parts []string
	if withElapsed := elapsed != ""; withElapsed {
		parts = append(parts, t.MetaText.Render(elapsed))
	}
	if showEsc && width >= 64 {
		parts = append(parts, t.EscBold.Render("Esc"))
	}
	buildRight := func(n int) (string, int) {
		if n <= 0 {
			return t.DividerDash2, 2
		}
		joined := " " + strings.Join(parts[:n], "  ") + " " + t.DividerDash2
		return joined, lipgloss.Width(joined)
	}
	rightStr, rightW := buildRight(len(parts))
	for n := len(parts) - 1; n >= 0 && width-8-rightW < 4; n-- {
		rightStr, rightW = buildRight(n)
	}
	maxPhaseW := width - 8 - rightW
	if maxPhaseW < 1 {
		return t.renderShimmerSpan(width, frame, luminousCol)
	}
	if r := []rune(phase); lipgloss.Width(phase) > maxPhaseW && len(r) > maxPhaseW {
		phase = string(r[:maxPhaseW])
	}
	leftStr := t.DividerDash2 + " " + t.boldStyleForColor(luminousCol).Render(OculusArcSpinner(frame)) + " " + t.RenderSpecularSweep(phase, frame, accentCol) + " "
	return leftStr + t.renderShimmerSpan(max(0, width-lipgloss.Width(leftStr)-rightW), frame, luminousCol) + rightStr
}

func (t Theme) RenderMicroBeam(frame int, col lipgloss.Color, animated bool) string {
	if !animated {
		return t.MicroDim + t.boldStyleForColor(col).Render("━━") + t.MicroDim
	}
	pos, peak, trail := (max(0, frame)/2)%4, t.MicroPeakCyanStr, t.MicroBeamCyan
	if col == t.Warning {
		peak, trail = t.MicroPeakWarnStr, t.MicroBeamWarn
	} else if col != t.Accent {
		peak, trail = t.boldStyleForColor(col).Render("━"), t.fgStyleForColor(col).Render("┄")
	}
	var b strings.Builder
	for i := 0; i < 4; i++ {
		switch i {
		case pos:
			b.WriteString(peak)
		case (pos + 3) % 4:
			b.WriteString(trail)
		default:
			b.WriteString(t.MicroDim)
		}
	}
	return b.String()
}

func (t Theme) RenderVerticalRailGlyph(lineIdx, totalLines, frame int, running, isErr bool) string {
	if !running {
		return pick(isErr, t.RailDoneErr, t.RailDoneOK)
	}
	d := lineIdx - (frame % (max(1, totalLines) + 2))
	switch max(d, -d) {
	case 0:
		return t.RailPeak
	case 1:
		return t.RailMid
	default:
		return t.RailDim
	}
}

func (t Theme) ShimmerRule(width, frame int, pulseColor lipgloss.Color) string {
	return t.renderShimmerSpan(max(4, width), frame, pulseColor)
}

const (
	BrandGlyph    = "Φ"
	BrandWordmark = "P A N T H E O N"
	ansiReset     = "\x1b[0m"
)

type rgbColor struct{ r, g, b float64 }

type emblemPalette struct {
	basaltDeep, basaltMid, basaltLight, stoneEdge         rgbColor
	oculusHalo, oculusDeep, oculusMid, oculusBright, core rgbColor
	amberHalo, amberDeep, amberMid, amberBright           rgbColor
}

var (
	darkEmblemPalette = emblemPalette{
		basaltDeep: rgbColor{40, 52, 70}, basaltMid: rgbColor{74, 92, 118}, basaltLight: rgbColor{132, 152, 180}, stoneEdge: rgbColor{196, 210, 228},
		oculusHalo: rgbColor{12, 74, 110}, oculusDeep: rgbColor{2, 132, 199}, oculusMid: rgbColor{56, 189, 248}, oculusBright: rgbColor{186, 230, 253}, core: rgbColor{240, 249, 255},
		amberHalo: rgbColor{120, 53, 15}, amberDeep: rgbColor{217, 119, 6}, amberMid: rgbColor{245, 158, 11}, amberBright: rgbColor{254, 243, 199},
	}
	lightEmblemPalette = emblemPalette{
		basaltDeep: rgbColor{148, 163, 184}, basaltMid: rgbColor{100, 116, 139}, basaltLight: rgbColor{51, 65, 85}, stoneEdge: rgbColor{15, 23, 42},
		oculusHalo: rgbColor{125, 211, 252}, oculusDeep: rgbColor{14, 165, 233}, oculusMid: rgbColor{2, 132, 199}, oculusBright: rgbColor{3, 105, 161}, core: rgbColor{12, 74, 110},
		amberHalo: rgbColor{252, 211, 77}, amberDeep: rgbColor{245, 158, 11}, amberMid: rgbColor{217, 119, 6}, amberBright: rgbColor{180, 83, 9},
	}
	sovereignBasilicaArt = []string{
		"                     ·   ░   ·                     ",
		"                       ░▒▓▒░                       ",
		"                      ░▒▓█▓▒░                      ",
		"                ▄▄▄▄▄▄░▒▓█▓▒░▄▄▄▄▄▄                ",
		"            ▄▀▀▓▓▒░░░░░▒▓▓▓▒░░░░░▒▓▓▀▀▄            ",
		"          ▄▀▓▓▒░░░░   ▄▀▀▀▀▀▄   ░░░░▒▓▓▀▄          ",
		"         █▓▓▒░░░   ▄▀▀   ░   ▀▀▄   ░░░▒▓▓█         ",
		"        █▓▒░░   ▄▀▀      ▒      ▀▀▄   ░░▒▓█        ",
		"       ▀▀▀▀▀▀▀▀█████████████████████▀▀▀▀▀▀▀▀       ",
		"         ▐▌   ▐▌   ▐▌  ░▒▓▒░  ▐▌   ▐▌   ▐▌         ",
		"         ▐▌   ▐▌   ▐▌  ░▒█▒░  ▐▌   ▐▌   ▐▌         ",
		"         ▐▌   ▐▌   ▐▌  ░▒▓▒░  ▐▌   ▐▌   ▐▌         ",
		"      ▄▄▄███████████████████████████████▄▄▄        ",
		"     ▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀       ",
	}
	compactBasilicaArt = []string{
		"                 · ░▒▓▒░ ·                 ",
		"            ▄▄▄▄▄▄░▒▓█▓▒░▄▄▄▄▄▄            ",
		"         ▄▀▀▓▒░░░░▄▀▀▀▀▀▄░░░░▒▓▀▀▄         ",
		"       ▄▀▓▒░░  ▄▀▀  ░▒░  ▀▀▄  ░░▒▓▀▄       ",
		"      ▀▀▀▀▀▀███████████████████▀▀▀▀▀▀      ",
		"        ▐▌  ▐▌  ▐▌ ░▒█▒░ ▐▌  ▐▌  ▐▌        ",
		"        ▐▌  ▐▌  ▐▌ ░▒▓▒░ ▐▌  ▐▌  ▐▌        ",
		"     ▄▄▄███████████████████████████▄▄▄     ",
		"    ▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀    ",
	}
)

func emblemPaletteFor(light bool) emblemPalette {
	return pick(light, lightEmblemPalette, darkEmblemPalette)
}
func clamp01(v float64) float64 { return max(0.0, min(1.0, v)) }

func ansiFG(c rgbColor) string {
	clamp := func(v float64) int { return max(0, min(255, int(math.Round(v)))) }
	return profileFG(clamp(c.r), clamp(c.g), clamp(c.b))
}

func lerpRGB(c1, c2 rgbColor, t float64) rgbColor {
	u := clamp01(t)
	return rgbColor{c1.r + (c2.r-c1.r)*u, c1.g + (c2.g-c1.g)*u, c1.b + (c2.b-c1.b)*u}
}

func (p emblemPalette) beamColor(intensity float64, amber bool) rgbColor {
	type stop struct {
		at  float64
		col rgbColor
	}
	stops := []stop{{0, p.oculusHalo}, {0.30, p.oculusDeep}, {0.65, p.oculusMid}, {0.88, p.oculusBright}, {1, p.core}}
	if amber {
		stops = []stop{{0, p.amberHalo}, {0.35, p.amberDeep}, {0.72, p.amberMid}, {1, p.amberBright}}
	}
	t := clamp01(intensity)
	for i := 1; i < len(stops); i++ {
		if t < stops[i].at || i == len(stops)-1 {
			return lerpRGB(stops[i-1].col, stops[i].col, (t-stops[i-1].at)/(stops[i].at-stops[i-1].at))
		}
	}
	return stops[len(stops)-1].col
}

func isBeamGlyph(r rune) bool { return r == '░' || r == '▒' || r == '▓' || r == '█' }

func shadeWeight(r rune, wLight, wMid, wDark, wFull, wDot float64) float64 {
	if w, ok := map[rune]float64{'░': wLight, '▒': wMid, '▓': wDark, '█': wFull, '·': wDot}[r]; ok {
		return w
	}
	return 0.50
}

func RenderSovereignBasilica(light bool, t float64, boost, amber bool) []string {
	return renderBasilica(false, light, t, boost, amber)
}

func RenderCompactBasilica(light bool, t float64, boost, amber bool) []string {
	return renderBasilica(true, light, t, boost, amber)
}

// RenderCompactEmblem renders the compact 9-line Monolithic Temple Basilica emblem.
func RenderCompactEmblem(light bool, t float64, boost, amber bool) []string {
	return RenderCompactBasilica(light, t, boost, amber)
}

func renderBasilica(compact, light bool, t float64, boost, amber bool) []string {
	pal := emblemPaletteFor(light)
	art, cx, maxW, plinthRow := pick(compact, compactBasilicaArt, sovereignBasilicaArt), pick(compact, 21.0, 25.0), pick(compact, 43.0, 51.0), pick(compact, 7, 12)
	speed, baseBoost, plinthSpeed := pick(boost, 3.2, 1.5), pick(boost, 0.22, 0.0), pick(boost, 18.0, 8.5)
	plinthPos, accentMid := math.Mod(t*plinthSpeed, maxW+18.0)-9.0, pick(amber, pal.amberMid, pal.oculusMid)
	out := make([]string, 0, len(art))
	for y, line := range art {
		var b strings.Builder
		for x, ch := range []rune(line) {
			if ch == ' ' {
				b.WriteByte(' ')
				continue
			}
			fx, fy := float64(x), float64(y)
			distX := math.Abs(fx - cx)
			isMote := !compact && y == 0 && ch == '·'
			isBeam := ((!compact && y <= 4 && distX <= 4) || (compact && y <= 1 && distX <= 5)) && (isBeamGlyph(ch) || ch == '·')
			isGlow := (!compact && ((y == 6 || y == 7) && distX <= 2 && (ch == '░' || ch == '▒') || y >= 9 && y <= 11 && distX <= 4 && isBeamGlyph(ch))) ||
				(compact && y >= 3 && y <= 6 && distX <= 3 && isBeamGlyph(ch))
			var col rgbColor
			switch {
			case isMote:
				tw := 0.35 + 0.65*(0.5+0.5*math.Sin(t*2.7+fx*0.9))
				if tw <= 0.35 {
					b.WriteByte(' ')
					continue
				}
				col = pal.beamColor(tw*0.85+baseBoost, false)
			case isBeam:
				waveFreq, speedMul, wL, wM, wD, wDot := 0.85, 1.4, 0.35, 0.60, 0.82, 0.50
				if compact {
					waveFreq, speedMul, wL, wM, wD, wDot = 0.9, 1.5, 0.40, 0.66, 0.86, 0.60
				}
				wave := 0.5 + 0.5*math.Sin(fy*waveFreq+t*speed*speedMul)
				col = pal.beamColor(min(1.0, shadeWeight(ch, wL, wM, wD, 1.0, wDot)*(0.65+0.35*wave)+baseBoost), false)
			case isGlow:
				pulse, wL, baseW, pulseW := 0.5+0.5*math.Sin(t*speed-fy*0.7), 0.40, 0.70, 0.30
				if compact {
					wL, baseW, pulseW = 0.42, 0.72, 0.28
				}
				col = pal.beamColor(min(1.0, shadeWeight(ch, wL, 0.68, 0.85, 1.0, 0.50)*(baseW+pulseW*pulse)+baseBoost), amber)
			case y >= plinthRow:
				glow := max(0.0, 1.0-math.Abs(fx-plinthPos)/7.5)
				col = lerpRGB(pick(y == plinthRow, pal.basaltLight, pal.basaltMid), accentMid, glow*(pick(compact, 0.60, 0.55)+pick(boost, 0.30, 0.0)))
			case !compact && y >= 9 && y <= 11 && (ch == '▐' || ch == '▌'):
				col = lerpRGB(pal.basaltLight, accentMid, pick(distX <= 7, 0.38, 0.08)*(0.75+0.25*math.Sin(t*speed))+baseBoost*0.3)
			case !compact && y == 8:
				col = pick(distX <= 10, pal.stoneEdge, pal.basaltMid)
			case compact:
				col = lerpRGB(lerpRGB(pal.basaltDeep, pick(y == 4, pal.stoneEdge, pal.basaltLight), max(0.0, 1.0-distX/18.0)), pal.oculusMid, max(0.0, 1.0-distX/13.0)*0.35)
			default:
				rim := max(0.0, 1.0-distX/14.0) * max(0.0, 1.0-max(0.0, fy-3.0)/6.0)
				col = lerpRGB(lerpRGB(pal.basaltDeep, pal.basaltLight, max(0.0, 1.0-distX/19.0)), pal.oculusMid, rim*(0.45+baseBoost*0.5))
			}
			b.WriteString(ansiFG(col))
			b.WriteRune(ch)
		}
		b.WriteString(ansiReset)
		out = append(out, b.String())
	}
	return out
}

func centerLineSpaces(s string, width int) string {
	if w := lipgloss.Width(s); w < width {
		return strings.Repeat(" ", (width-w)/2) + s
	}
	return s
}

func basilicaWordmark(pal emblemPalette, phiIntensity float64, amber bool) string {
	return ansiFG(pal.beamColor(phiIntensity, amber)) + BrandGlyph + ansiReset + "  " + ansiFG(pal.stoneEdge) + BrandWordmark + ansiReset
}

func padCenteredContent(content []string, height int) string {
	if topPad := (height - len(content)) / 2; topPad > 0 {
		content = append(make([]string, topPad, topPad+len(content)), content...)
	}
	return strings.Join(content, "\n")
}

func appendBasilicaHero(content []string, light bool, width, height, fullMinH, compactMinH int, t float64, boost, amber bool, revealTop int) []string {
	var raw []string
	switch {
	case height >= fullMinH && width >= 54:
		raw = RenderSovereignBasilica(light, t, boost, amber)
	case height >= compactMinH && width >= 44:
		raw = RenderCompactBasilica(light, t, boost, amber)
		revealTop = min(revealTop, 1)
	default:
		return content
	}
	for i, ln := range raw {
		content = append(content, pick(i < revealTop, "", centerLineSpaces(ln, width)))
	}
	return append(content, "")
}

// RenderEmptyCanvasEmblemWithForge renders the empty Stream canvas as a quiet block at the
// top left, the way pi opens: the brand line and the key hints. The block is not
// padded, so Stream extras above it stay in view. height is kept for callers.
// Live Forge state takes one line when something runs or waits.
func RenderEmptyCanvasEmblemWithForge(theme Theme, width, height, frame int, project string, boost bool, kb config.KeyMap, forgingTitle string, forgeReadyCount int) string {
	width = max(20, width)
	forging := strings.TrimSpace(forgingTitle)
	t, amber, pal := float64(frame)*0.1, forging == "" && forgeReadyCount > 0, emblemPaletteFor(theme.Light)
	glyph := ansiFG(pal.beamColor(0.78+0.22*math.Sin(t*pick(boost || forging != "", 3.0, 1.4)), amber)) + BrandGlyph + ansiReset
	inner := max(10, width-2)
	// The header row already names the scope, so the canvas keeps only the brand.
	brand := glyph + " " + theme.LuminousBold.Render("pantheon")
	hints := []string{"/ commands", "? peek", "! shell", "@ file", compactKeyCap(kb.First("palette")) + " picker", compactKeyCap(kb.First("help")) + " keys"}
	hintText := strings.Join(hints, " · ")
	for n := len(hints) - 1; lipgloss.Width(hintText) > inner && n > 2; n-- {
		hintText = strings.Join(append(append([]string{}, hints[:n-1]...), hints[len(hints)-1]), " · ")
	}
	content := []string{"", " " + brand, " " + theme.MetaText.Render(clipText(hintText, inner))}
	switch {
	case forging != "":
		content = append(content, "", " "+theme.BadgeInfo.Render("» Running: "+clipText(forging, max(14, inner-12))))
	case forgeReadyCount > 0:
		content = append(content, "", " "+theme.BadgeWarn.Render(pluralize(forgeReadyCount, "change waits", "changes wait")+" in Forge"))
	}
	return strings.Join(content, "\n")
}

// RenderBootSplashScreen renders the Sovereign Basilica boot arrival with a rising Oculus sky shaft.
func RenderBootSplashScreen(theme Theme, width, height, frame int, progress float64, statusLine string) string {
	width, height, progress = max(20, width), max(6, height), clamp01(progress)
	t, pal := float64(frame)*0.12, emblemPaletteFor(theme.Light)
	revealTop := pick(progress >= 0.30 && !(height >= 20 && width >= 54), 0, int(math.Round((1.0-progress)*4.0)))
	content := appendBasilicaHero(nil, theme.Light, width, height, 20, 14, t, progress > 0.35, false, revealTop)
	content = append(content, centerLineSpaces(basilicaWordmark(pal, 0.55+0.45*progress, false), width))
	if s := strings.TrimSpace(statusLine); s != "" {
		content = append(content, "", centerLineSpaces(theme.MetaText.Render(clipText(s, max(16, width-4))), width))
	}
	return padCenteredContent(content, height)
}

// RenderSanctuaryScreenWithForge renders the idle screen. The status line stays visible
// whenever something runs or needs the user, so idle never hides work.
func RenderSanctuaryScreenWithForge(theme Theme, width, height, frame int, statusLine string, forgingTitle string, forgeReadyCount int) string {
	width, height = max(20, width), max(8, height)
	status := strings.TrimSpace(statusLine)
	busy := strings.TrimSpace(forgingTitle) != "" || strings.HasPrefix(status, "»") || strings.HasPrefix(status, "›")
	amber := !busy && (forgeReadyCount > 0 || status != "")
	t, pal := float64(frame)*0.1, emblemPaletteFor(theme.Light)
	content := appendBasilicaHero(nil, theme.Light, width, height, 22, 15, t, busy, amber, 0)
	content = append(content, centerLineSpaces(basilicaWordmark(pal, 0.78+0.22*math.Sin(t*pick(busy, 3.0, 1.4)), amber), width))
	if status != "" {
		content = append(content, "", centerLineSpaces(pick(busy, theme.BadgeInfo, theme.BadgeWarn).Render(clipText(status, max(20, width-6))), width))
	} else if forgeReadyCount > 0 {
		content = append(content, "", centerLineSpaces(theme.BadgeWarn.Render(pluralize(forgeReadyCount, "change waits", "changes wait")+" in Forge"), width))
	}
	topPad := max(0, (max(len(content), height-2)-len(content))/2)
	out := padLinesTo(append(make([]string, topPad, max(height, topPad+len(content)+2)), content...), height-2, "")
	return strings.Join(append(out, centerLineSpaces(theme.MetaText.Render("Any key returns"), width)), "\n")
}
