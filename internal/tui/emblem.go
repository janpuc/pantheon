package tui

import (
	"fmt"
	"math"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/config"
)

const (
	// BrandGlyph is Pantheon's canonical 1-cell inline brand mark (Greek Capital Phi, U+03A6).
	BrandGlyph = "Φ"
	// BrandWordmark is Pantheon's spaced monumental wordmark paired beneath the Basilica emblem.
	BrandWordmark = "P A N T H E O N"
)

type rgbColor struct {
	r, g, b float64
}

type emblemPalette struct {
	basaltDeep   rgbColor
	basaltMid    rgbColor
	basaltLight  rgbColor
	stoneEdge    rgbColor
	oculusHalo   rgbColor
	oculusDeep   rgbColor
	oculusMid    rgbColor
	oculusBright rgbColor
	oculusCore   rgbColor
	amberHalo    rgbColor
	amberDeep    rgbColor
	amberMid     rgbColor
	amberBright  rgbColor
}

var (
	darkEmblemPalette = emblemPalette{
		basaltDeep:   rgbColor{40, 52, 70},
		basaltMid:    rgbColor{74, 92, 118},
		basaltLight:  rgbColor{132, 152, 180},
		stoneEdge:    rgbColor{196, 210, 228},
		oculusHalo:   rgbColor{12, 74, 110},
		oculusDeep:   rgbColor{2, 132, 199},
		oculusMid:    rgbColor{56, 189, 248},
		oculusBright: rgbColor{186, 230, 253},
		oculusCore:   rgbColor{240, 249, 255},
		amberHalo:    rgbColor{120, 53, 15},
		amberDeep:    rgbColor{217, 119, 6},
		amberMid:     rgbColor{245, 158, 11},
		amberBright:  rgbColor{254, 243, 199},
	}

	lightEmblemPalette = emblemPalette{
		basaltDeep:   rgbColor{148, 163, 184},
		basaltMid:    rgbColor{100, 116, 139},
		basaltLight:  rgbColor{51, 65, 85},
		stoneEdge:    rgbColor{15, 23, 42},
		oculusHalo:   rgbColor{125, 211, 252},
		oculusDeep:   rgbColor{14, 165, 233},
		oculusMid:    rgbColor{2, 132, 199},
		oculusBright: rgbColor{3, 105, 161},
		oculusCore:   rgbColor{12, 74, 110},
		amberHalo:    rgbColor{252, 211, 77},
		amberDeep:    rgbColor{245, 158, 11},
		amberMid:     rgbColor{217, 119, 6},
		amberBright:  rgbColor{180, 83, 9},
	}
)

// Variant 1 ("The Sovereign Basilica"): 14 lines x 51 columns, cx = 25.
var sovereignBasilicaArt = []string{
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

// Variant 4 ("Compact Monolithic Temple"): 9 lines x 43 columns, cx = 21.
var compactBasilicaArt = []string{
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

const ansiReset = "\x1b[0m"

func ansiFG(c rgbColor) string {
	clamp := func(v float64) int {
		iv := int(math.Round(v))
		if iv < 0 {
			return 0
		}
		if iv > 255 {
			return 255
		}
		return iv
	}
	return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", clamp(c.r), clamp(c.g), clamp(c.b))
}

func lerpF(a, b, t float64) float64 {
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return a + (b-a)*t
}

func lerpRGB(c1, c2 rgbColor, t float64) rgbColor {
	return rgbColor{
		r: lerpF(c1.r, c2.r, t),
		g: lerpF(c1.g, c2.g, t),
		b: lerpF(c1.b, c2.b, t),
	}
}

func (p emblemPalette) beamColor(intensity float64, amber bool) rgbColor {
	t := intensity
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	if amber {
		if t < 0.35 {
			return lerpRGB(p.amberHalo, p.amberDeep, t/0.35)
		}
		if t < 0.72 {
			return lerpRGB(p.amberDeep, p.amberMid, (t-0.35)/0.37)
		}
		return lerpRGB(p.amberMid, p.amberBright, (t-0.72)/0.28)
	}
	if t < 0.30 {
		return lerpRGB(p.oculusHalo, p.oculusDeep, t/0.30)
	}
	if t < 0.65 {
		return lerpRGB(p.oculusDeep, p.oculusMid, (t-0.30)/0.35)
	}
	if t < 0.88 {
		return lerpRGB(p.oculusMid, p.oculusBright, (t-0.65)/0.23)
	}
	return lerpRGB(p.oculusBright, p.oculusCore, (t-0.88)/0.12)
}

func isShadeRune(r rune) bool {
	switch r {
	case '░', '▒', '▓', '█', '·':
		return true
	}
	return false
}

func isBeamGlyph(r rune) bool {
	switch r {
	case '░', '▒', '▓', '█':
		return true
	}
	return false
}

func shadeWeight(r rune, wLight, wMid, wDark, wFull, wDot float64) float64 {
	switch r {
	case '░':
		return wLight
	case '▒':
		return wMid
	case '▓':
		return wDark
	case '█':
		return wFull
	case '·':
		return wDot
	default:
		return 0.50
	}
}

// RenderSovereignBasilica renders the 14-line animated 24-bit TrueColor Sovereign Basilica emblem
// with transparent foreground-only ANSI codes (zero background fills).
func RenderSovereignBasilica(light bool, t float64, boost, amber bool) []string {
	pal := darkEmblemPalette
	if light {
		pal = lightEmblemPalette
	}
	const cx = 25.0
	maxW := 51.0
	speed := 1.5
	baseBoost := 0.0
	if boost {
		speed = 3.2
		baseBoost = 0.22
	}
	plinthSpeed := 8.5
	if boost {
		plinthSpeed = 18.0
	}
	plinthPos := math.Mod(t*plinthSpeed, maxW+18.0) - 9.0
	accentMid := pal.oculusMid
	if amber {
		accentMid = pal.amberMid
	}

	out := make([]string, 0, len(sovereignBasilicaArt))
	for y, line := range sovereignBasilicaArt {
		var b strings.Builder
		runes := []rune(line)
		for x, ch := range runes {
			if ch == ' ' {
				b.WriteByte(' ')
				continue
			}
			fx := float64(x)
			fy := float64(y)
			distX := math.Abs(fx - cx)

			isMote := y == 0 && ch == '·'
			isBeam := y <= 4 && distX <= 4 && isShadeRune(ch)
			isPedimentGlow := (y == 6 || y == 7) && distX <= 2 && (ch == '░' || ch == '▒')
			isSanctuary := y >= 9 && y <= 11 && distX <= 4 && isBeamGlyph(ch)
			isPlinth := y >= 12
			isEntablature := y == 8
			isCol := y >= 9 && y <= 11 && (ch == '▐' || ch == '▌')

			switch {
			case isMote:
				tw := 0.35 + 0.65*(0.5+0.5*math.Sin(t*2.7+fx*0.9))
				col := pal.beamColor(tw*0.85+baseBoost, false)
				if tw > 0.35 {
					b.WriteString(ansiFG(col))
					b.WriteRune('·')
				} else {
					b.WriteByte(' ')
				}
			case isBeam:
				wave := 0.5 + 0.5*math.Sin(fy*0.85+t*speed*1.4)
				cw := shadeWeight(ch, 0.35, 0.60, 0.82, 1.0, 0.50)
				inten := math.Min(1.0, cw*(0.65+0.35*wave)+baseBoost)
				b.WriteString(ansiFG(pal.beamColor(inten, false)))
				b.WriteRune(ch)
			case isPedimentGlow || isSanctuary:
				pulse := 0.5 + 0.5*math.Sin(t*speed-fy*0.7)
				cw := shadeWeight(ch, 0.40, 0.68, 0.85, 1.0, 0.50)
				inten := math.Min(1.0, cw*(0.70+0.30*pulse)+baseBoost)
				b.WriteString(ansiFG(pal.beamColor(inten, amber)))
				b.WriteRune(ch)
			case isPlinth:
				d := math.Abs(fx - plinthPos)
				glow := math.Max(0.0, 1.0-d/7.5)
				base := pal.basaltMid
				if y == 12 {
					base = pal.basaltLight
				}
				strength := 0.55
				if boost {
					strength = 0.85
				}
				b.WriteString(ansiFG(lerpRGB(base, accentMid, glow*strength)))
				b.WriteRune(ch)
			case isCol:
				refl := 0.08
				if distX <= 7 {
					refl = 0.38
				}
				refl *= 0.75 + 0.25*math.Sin(t*speed)
				b.WriteString(ansiFG(lerpRGB(pal.basaltLight, accentMid, refl+baseBoost*0.3)))
				b.WriteRune(ch)
			case isEntablature:
				col := pal.basaltMid
				if distX <= 10 {
					col = pal.stoneEdge
				}
				b.WriteString(ansiFG(col))
				b.WriteRune(ch)
			default:
				yOff := math.Max(0.0, fy-3.0)
				rim := math.Max(0.0, 1.0-distX/14.0) * math.Max(0.0, 1.0-yOff/6.0)
				stone := lerpRGB(pal.basaltDeep, pal.basaltLight, math.Max(0.0, 1.0-distX/19.0))
				b.WriteString(ansiFG(lerpRGB(stone, pal.oculusMid, rim*(0.45+baseBoost*0.5))))
				b.WriteRune(ch)
			}
		}
		b.WriteString(ansiReset)
		out = append(out, b.String())
	}
	return out
}

// RenderCompactBasilica renders the 9-line compact Monolithic Temple fallback for shorter/narrower splits.
func RenderCompactBasilica(light bool, t float64, boost, amber bool) []string {
	pal := darkEmblemPalette
	if light {
		pal = lightEmblemPalette
	}
	const cx = 21.0
	maxW := 43.0
	speed := 1.5
	baseBoost := 0.0
	if boost {
		speed = 3.2
		baseBoost = 0.22
	}
	plinthSpeed := 8.5
	if boost {
		plinthSpeed = 18.0
	}
	plinthPos := math.Mod(t*plinthSpeed, maxW+18.0) - 9.0
	accentMid := pal.oculusMid
	if amber {
		accentMid = pal.amberMid
	}

	out := make([]string, 0, len(compactBasilicaArt))
	for y, line := range compactBasilicaArt {
		var b strings.Builder
		runes := []rune(line)
		for x, ch := range runes {
			if ch == ' ' {
				b.WriteByte(' ')
				continue
			}
			fx := float64(x)
			fy := float64(y)
			distX := math.Abs(fx - cx)

			isBeam := y <= 1 && distX <= 5 && isShadeRune(ch)
			isSanctuary := y >= 3 && y <= 6 && distX <= 3 && isBeamGlyph(ch)
			isPlinth := y >= 7

			switch {
			case isBeam:
				wave := 0.5 + 0.5*math.Sin(fy*0.9+t*speed*1.5)
				cw := shadeWeight(ch, 0.40, 0.66, 0.86, 1.0, 0.60)
				inten := math.Min(1.0, cw*(0.65+0.35*wave)+baseBoost)
				b.WriteString(ansiFG(pal.beamColor(inten, false)))
				b.WriteRune(ch)
			case isSanctuary:
				pulse := 0.5 + 0.5*math.Sin(t*speed-fy*0.7)
				cw := shadeWeight(ch, 0.42, 0.68, 0.85, 1.0, 0.50)
				inten := math.Min(1.0, cw*(0.72+0.28*pulse)+baseBoost)
				b.WriteString(ansiFG(pal.beamColor(inten, amber)))
				b.WriteRune(ch)
			case isPlinth:
				d := math.Abs(fx - plinthPos)
				glow := math.Max(0.0, 1.0-d/7.5)
				base := pal.basaltMid
				if y == 7 {
					base = pal.basaltLight
				}
				strength := 0.60
				if boost {
					strength = 0.90
				}
				b.WriteString(ansiFG(lerpRGB(base, accentMid, glow*strength)))
				b.WriteRune(ch)
			default:
				rim := math.Max(0.0, 1.0-distX/13.0) * 0.35
				hi := pal.basaltLight
				if y == 4 {
					hi = pal.stoneEdge
				}
				stone := lerpRGB(pal.basaltDeep, hi, math.Max(0.0, 1.0-distX/18.0))
				b.WriteString(ansiFG(lerpRGB(stone, pal.oculusMid, rim)))
				b.WriteRune(ch)
			}
		}
		b.WriteString(ansiReset)
		out = append(out, b.String())
	}
	return out
}

func centerLineSpaces(s string, width int) string {
	w := lipgloss.Width(s)
	if w >= width {
		return s
	}
	pad := (width - w) / 2
	return strings.Repeat(" ", pad) + s
}

// RenderEmptyCanvasEmblem renders the responsive animated Pantheon empty-canvas hero:
//   - height >= 20 && width >= 54: 14-line Sovereign Basilica + Φ  P A N T H E O N + hint
//   - height >= 14 && width >= 44: 9-line Compact Monolithic Temple + Φ  P A N T H E O N + hint
//   - smaller split panes: minimal centered Φ  P A N T H E O N + hint
func RenderEmptyCanvasEmblem(theme Theme, width, height, frame int, project string, inboxCount int, boost bool, kb config.KeyMap) string {
	if width < 20 {
		width = 20
	}
	t := float64(frame) * 0.1
	amber := inboxCount > 0
	pal := darkEmblemPalette
	if theme.Light {
		pal = lightEmblemPalette
	}

	phiRate := 1.4
	if boost {
		phiRate = 3.0
	}
	phiCol := pal.beamColor(0.78+0.22*math.Sin(t*phiRate), amber)
	wordmark := ansiFG(phiCol) + BrandGlyph + ansiReset + "  " + ansiFG(pal.stoneEdge) + BrandWordmark + ansiReset
	if proj := strings.TrimSpace(project); proj != "" {
		wordmark += "  " + theme.MetaText.Render("/in "+proj)
	}
	hintText := fmt.Sprintf(
		"? ask   ! run   @ file   %s picker",
		compactKeyCap(kb.Merge().Palette),
	)
	if lipgloss.Width(hintText) > width {
		hintText = truncateStr(hintText, width)
	}
	hint := theme.MetaText.Render(hintText)

	var content []string
	switch {
	case height >= 20 && width >= 54:
		for _, ln := range RenderSovereignBasilica(theme.Light, t, boost, amber) {
			content = append(content, centerLineSpaces(ln, width))
		}
		content = append(content, "", centerLineSpaces(wordmark, width), "", centerLineSpaces(hint, width))
	case height >= 14 && width >= 44:
		for _, ln := range RenderCompactBasilica(theme.Light, t, boost, amber) {
			content = append(content, centerLineSpaces(ln, width))
		}
		content = append(content, "", centerLineSpaces(wordmark, width), "", centerLineSpaces(hint, width))
	default:
		content = append(content, centerLineSpaces(wordmark, width), "", centerLineSpaces(hint, width))
	}

	if height > len(content) {
		topPad := (height - len(content)) / 2
		if topPad > 0 {
			padded := make([]string, 0, topPad+len(content))
			for i := 0; i < topPad; i++ {
				padded = append(padded, "")
			}
			padded = append(padded, content...)
			content = padded
		}
	}
	return strings.Join(content, "\n")
}

// RenderBootSplashScreen renders the Sovereign Basilica boot arrival with a smoothly rising
// Oculus sky shaft and a quiet single-line connection status beneath.
func RenderBootSplashScreen(theme Theme, width, height, frame int, progress float64, statusLine string) string {
	if width < 20 {
		width = 20
	}
	if height < 6 {
		height = 6
	}
	if progress < 0 {
		progress = 0
	}
	if progress > 1 {
		progress = 1
	}
	t := float64(frame) * 0.12
	pal := darkEmblemPalette
	if theme.Light {
		pal = lightEmblemPalette
	}

	phiInten := 0.55 + 0.45*progress
	phiCol := pal.beamColor(phiInten, false)
	wordmark := ansiFG(phiCol) + BrandGlyph + ansiReset + "  " + ansiFG(pal.stoneEdge) + BrandWordmark + ansiReset
	statusRendered := theme.MetaText.Render(truncateStr(strings.TrimSpace(statusLine), maxInt(16, width-4)))

	var art []string
	switch {
	case height >= 20 && width >= 54:
		raw := RenderSovereignBasilica(theme.Light, t, progress > 0.35, false)
		// Progressively reveal the sky shaft rows (0..4) upward from the dome oculus during arrival.
		revealTop := int(math.Round((1.0 - progress) * 4.0))
		for i, ln := range raw {
			if i < revealTop {
				art = append(art, "")
			} else {
				art = append(art, centerLineSpaces(ln, width))
			}
		}
	case height >= 14 && width >= 44:
		raw := RenderCompactBasilica(theme.Light, t, progress > 0.35, false)
		for i, ln := range raw {
			if i == 0 && progress < 0.30 {
				art = append(art, "")
			} else {
				art = append(art, centerLineSpaces(ln, width))
			}
		}
	}

	var content []string
	content = append(content, art...)
	if len(art) > 0 {
		content = append(content, "")
	}
	content = append(content, centerLineSpaces(wordmark, width))
	if strings.TrimSpace(statusLine) != "" {
		content = append(content, "", centerLineSpaces(statusRendered, width))
	}

	if height > len(content) {
		topPad := (height - len(content)) / 2
		padded := make([]string, 0, height)
		for i := 0; i < topPad; i++ {
			padded = append(padded, "")
		}
		padded = append(padded, content...)
		content = padded
	}
	return strings.Join(content, "\n")
}

// RenderSanctuaryScreen renders the full-screen Living Ambient Sanctuary with the animated Sovereign
// Basilica centered on a transparent terminal background:
//   - Calm cyan Oculus sky shaft when idle
//   - Luminous cyan beam + live cluster worker status line when any cluster worker is active
//   - Warm amber sanctuary reflection + Inbox cue when inboxCount > 0
func RenderSanctuaryScreen(theme Theme, width, height, frame int, activeWorkerLine string, inboxCount int) string {
	if width < 20 {
		width = 20
	}
	if height < 8 {
		height = 8
	}
	t := float64(frame) * 0.1
	hasWorker := strings.TrimSpace(activeWorkerLine) != ""
	amber := inboxCount > 0 && !hasWorker
	if inboxCount > 0 && hasWorker {
		// Keep amber sanctuary reflection while boosting Oculus beam for active worker.
		amber = true
	}
	pal := darkEmblemPalette
	if theme.Light {
		pal = lightEmblemPalette
	}

	phiRate := 1.4
	if hasWorker {
		phiRate = 3.0
	}
	phiCol := pal.beamColor(0.78+0.22*math.Sin(t*phiRate), amber && !hasWorker)
	wordmark := ansiFG(phiCol) + BrandGlyph + ansiReset + "  " + ansiFG(pal.stoneEdge) + BrandWordmark + ansiReset

	var content []string
	switch {
	case height >= 22 && width >= 54:
		for _, ln := range RenderSovereignBasilica(theme.Light, t, hasWorker, amber) {
			content = append(content, centerLineSpaces(ln, width))
		}
		content = append(content, "", centerLineSpaces(wordmark, width))
	case height >= 15 && width >= 44:
		for _, ln := range RenderCompactBasilica(theme.Light, t, hasWorker, amber) {
			content = append(content, centerLineSpaces(ln, width))
		}
		content = append(content, "", centerLineSpaces(wordmark, width))
	default:
		content = append(content, centerLineSpaces(wordmark, width))
	}

	if hasWorker {
		workerRendered := theme.BadgeInfo.Render(truncateStr(strings.TrimSpace(activeWorkerLine), maxInt(20, width-6)))
		content = append(content, "", centerLineSpaces(workerRendered, width))
	}
	if inboxCount > 0 {
		noun := "decisions"
		if inboxCount == 1 {
			noun = "decision"
		}
		cue := theme.BadgeWarn.Render(fmt.Sprintf("%d %s in Inbox", inboxCount, noun))
		content = append(content, "", centerLineSpaces(cue, width))
	}

	wakeHint := centerLineSpaces(theme.MetaText.Render("Press any key to return"), width)
	// Reserve 2 rows at bottom for wakeHint with breathing room.
	usableH := maxInt(len(content), height-2)
	topPad := maxInt(0, (usableH-len(content))/2)
	out := make([]string, 0, height)
	for i := 0; i < topPad; i++ {
		out = append(out, "")
	}
	out = append(out, content...)
	for len(out) < height-2 {
		out = append(out, "")
	}
	out = append(out, wakeHint)
	return strings.Join(out, "\n")
}
