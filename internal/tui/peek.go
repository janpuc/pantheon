package tui

import (
	"context"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// PeekTurn holds one ephemeral Q&A turn inside the Side-Peek '?' bottom sheet.
type PeekTurn struct {
	Question  string
	Answer    string
	Model     string
	WorkRole  string
	Streaming bool
}

// PeekState tracks the dedicated Ephemeral Side-Peek '?' docked bottom sheet.
type PeekState struct {
	Open      bool
	Turns     []PeekTurn
	Input     string
	Scroll    int
	Streaming bool
	StartedAt time.Time
	Cancel    context.CancelFunc
}

// HasCompletedTurn reports whether at least one answered turn exists to promote or save.
func (p *PeekState) HasCompletedTurn() bool {
	for _, t := range p.Turns {
		if strings.TrimSpace(t.Answer) != "" && !t.Streaming {
			return true
		}
	}
	return false
}

// LatestAnswer returns the most recent non-empty answer in the Side-Peek.
func (p *PeekState) LatestAnswer() (question, answer string) {
	for i := len(p.Turns) - 1; i >= 0; i-- {
		if strings.TrimSpace(p.Turns[i].Answer) != "" {
			return p.Turns[i].Question, p.Turns[i].Answer
		}
	}
	return "", ""
}

// Reset cancels any active peek stream and clears all ephemeral turns with zero trace.
func (p *PeekState) Reset() {
	if p.Cancel != nil {
		p.Cancel()
		p.Cancel = nil
	}
	p.Open = false
	p.Turns = nil
	p.Input = ""
	p.Scroll = 0
	p.Streaming = false
	p.StartedAt = time.Time{}
}

// renderAmberQuestionBand renders a compact warm amber ▌ question band matching Stream's editorial grammar.
func renderAmberQuestionBand(theme Theme, question string, width int) string {
	bandW := maxInt(16, width-2)
	bg := lipgloss.Color("#221b11")
	if theme.Light {
		bg = lipgloss.Color("#fef7e6")
	}
	qStyle := lipgloss.NewStyle().Background(bg).Foreground(theme.Text)
	prefixStyle := lipgloss.NewStyle().Background(bg).Foreground(theme.Warning).Bold(true)
	innerW := maxInt(12, bandW-4)
	wrapped := wrapPlainLines(strings.TrimSpace(question), maxInt(10, innerW-2))
	var rows []string
	for i, wl := range wrapped {
		if i == 0 {
			rows = append(rows, prefixStyle.Render("? ")+qStyle.Render(wl))
		} else {
			rows = append(rows, qStyle.Render("  "+wl))
		}
	}
	card := lipgloss.NewStyle().Background(bg).Width(bandW).Padding(0, 2).Render(strings.Join(rows, "\n"))
	edge := lipgloss.NewStyle().Foreground(theme.Warning).Render("▌")
	lines := strings.Split(card, "\n")
	for i, l := range lines {
		lines[i] = edge + l
	}
	return strings.Join(lines, "\n")
}

// renderPeekTopRule renders ONE single amber hairline header notch for the docked Side-Peek sheet.
func renderPeekTopRule(theme Theme, st *PeekState, project string, width, frame int) string {
	ruleW := maxInt(20, width-1)
	if st.Streaming {
		elapsed := ""
		if !st.StartedAt.IsZero() {
			elapsed = FormatCompactElapsed(time.Since(st.StartedAt))
		}
		return theme.OculusStatusRule(ruleW, frame, "Side-Peek", elapsed, theme.Warning, true)
	}

	amberRule := lipgloss.NewStyle().Foreground(theme.Warning)
	leftParts := []string{theme.BadgeWarn.Render("? Side-Peek")}
	if p := strings.TrimSpace(project); p != "" {
		leftParts = append(leftParts, theme.MetaText.Render(p))
	}
	left := amberRule.Render("──") + " " + strings.Join(leftParts, "  ") + " "

	var rightParts []string
	if st.HasCompletedTurn() {
		rightParts = append(rightParts,
			theme.KeyCap.Render("p")+" "+theme.MetaText.Render("promote"),
			theme.KeyCap.Render("s")+" "+theme.MetaText.Render("save"),
		)
	}
	rightParts = append(rightParts, theme.KeyCap.Render("Esc"))
	right := " " + strings.Join(rightParts, "  ") + " " + amberRule.Render("──")

	midW := ruleW - lipgloss.Width(left) - lipgloss.Width(right)
	if midW < 1 {
		right = " " + theme.KeyCap.Render("Esc") + " " + amberRule.Render("──")
		midW = maxInt(0, ruleW-lipgloss.Width(left)-lipgloss.Width(right))
	}
	return left + amberRule.Render(strings.Repeat("─", midW)) + right
}

// RenderPeekDockedSheet renders the full-width amber-railed docked bottom sheet (~38% height)
// so the main Stream remains visible above with zero pitch-black void and zero duplicate chrome.
func RenderPeekDockedSheet(theme Theme, st *PeekState, project string, width, sheetH, frame int) string {
	if width <= 0 {
		width = 80
	}
	if sheetH < 6 {
		sheetH = 6
	}
	topRule := renderPeekTopRule(theme, st, project, width, frame)
	// Fixed chrome: topRule (1) + inputLine (1) = 2 lines; remaining sheetH-2 for Q&A body.
	maxBodyH := maxInt(2, sheetH-2)
	innerW := maxInt(24, width-2)

	var bodyBlocks []string
	if len(st.Turns) > 0 {
		for _, t := range st.Turns {
			qBand := renderAmberQuestionBand(theme, t.Question, innerW)
			var aBody string
			if t.Streaming {
				if strings.TrimSpace(t.Answer) != "" {
					aBody = indentBlock(strings.TrimRight(t.Answer, "\n")+renderColoredCaret(theme.Warning), "  ")
				}
			} else if strings.TrimSpace(t.Answer) != "" {
				aBody = indentBlock(RenderMarkdown(t.Answer, maxInt(24, innerW-4)), "  ")
			}
			if aBody != "" {
				bodyBlocks = append(bodyBlocks, qBand+"\n"+aBody)
			} else {
				bodyBlocks = append(bodyBlocks, qBand)
			}
		}
	}

	rawBody := strings.Join(bodyBlocks, "\n\n")
	var visibleLines []string
	if strings.TrimSpace(rawBody) != "" {
		allLines := strings.Split(rawBody, "\n")
		if len(allLines) > maxBodyH {
			maxScroll := len(allLines) - maxBodyH
			if st.Streaming {
				st.Scroll = maxScroll
			}
			if st.Scroll < 0 {
				st.Scroll = 0
			}
			if st.Scroll > maxScroll {
				st.Scroll = maxScroll
			}
			visibleLines = allLines[st.Scroll : st.Scroll+maxBodyH]
		} else {
			st.Scroll = 0
			visibleLines = allLines
		}
	}
	for len(visibleLines) < maxBodyH {
		visibleLines = append(visibleLines, "")
	}
	bodyRendered := strings.Join(visibleLines, "\n")

	promptPrefix := lipgloss.NewStyle().Foreground(theme.Warning).Bold(true).Render("? ")
	var inputLine string
	if st.Input == "" {
		placeholder := "Ask"
		if len(st.Turns) > 0 {
			placeholder = "Follow-up"
		}
		phRunes := []rune(placeholder)
		if len(phRunes) > 0 {
			inputLine = promptPrefix + renderUnderlinedGhostRune(phRunes[0], theme.Warning) + theme.MetaText.Render(string(phRunes[1:]))
		} else {
			inputLine = promptPrefix + renderColoredCaret(theme.Warning)
		}
	} else {
		inputLine = promptPrefix + lipgloss.NewStyle().Foreground(theme.Text).Render(st.Input) + renderColoredCaret(theme.Warning)
	}

	sheet := strings.Join([]string{topRule, bodyRendered, inputLine}, "\n")
	return lipgloss.NewStyle().Width(width).Height(sheetH).MaxHeight(sheetH).Render(sheet)
}

// RenderPeekOverlay preserves backwards-compatible call sites by rendering the clean docked sheet.
func RenderPeekOverlay(theme Theme, st *PeekState, spinnerView, project string, width, height int, frameOpt ...int) string {
	_ = spinnerView
	frame := 0
	if len(frameOpt) > 0 {
		frame = frameOpt[0]
	}
	sheetH := maxInt(8, minInt(height, (height*38)/100))
	return RenderPeekDockedSheet(theme, st, project, width, sheetH, frame)
}
