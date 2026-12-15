package tui

import (
	"context"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// PeekTurn holds one ephemeral Q&A turn inside the Side-Peek '?' overlay.
type PeekTurn struct {
	Question  string
	Answer    string
	Model     string
	WorkRole  string
	Streaming bool
}

// PeekState tracks the dedicated Ephemeral Side-Peek '?' overlay above Stream.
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

// RenderPeekOverlay renders the calm, framed Ephemeral Side-Peek '?' overlay over Stream.
func RenderPeekOverlay(theme Theme, st *PeekState, spinnerView, project string, width, height int, frameOpt ...int) string {
	frame := 0
	if len(frameOpt) > 0 {
		frame = frameOpt[0]
	}
	_ = spinnerView
	boxW := minInt(maxInt(32, width-2), minInt(maxInt(54, width-8), 96))
	innerW := maxInt(24, boxW-4)
	maxBodyH := maxInt(6, height-12)

	scope := "global"
	if strings.TrimSpace(project) != "" {
		scope = "/in " + project
	}
	headerLeft := theme.BadgeWarn.Render("? Side-Peek") + " " + theme.MetaText.Render(scope)
	headerRight := theme.MetaText.Render("ephemeral, not saved to stream")
	pad := maxInt(1, innerW-lipgloss.Width(headerLeft)-lipgloss.Width(headerRight))
	header := headerLeft + strings.Repeat(" ", pad) + headerRight

	var bodyBlocks []string
	if len(st.Turns) == 0 {
		bodyBlocks = append(bodyBlocks,
			"",
			theme.MetaText.Render("Ask a quick side question without polluting your main Stream."),
			theme.MetaText.Render("Press Esc anytime to dismiss with zero trace, or promote/save when ready."),
		)
	} else {
		for _, t := range st.Turns {
			qLine := theme.UserLabel.Render("?") + " " + lipgloss.NewStyle().Foreground(theme.Text).Render(t.Question)
			var aBody string
			if t.Streaming {
				if strings.TrimSpace(t.Answer) != "" {
					aBody = t.Answer + theme.BadgeInfo.Render(ghostCaretGlyph)
				}
			} else {
				aBody = RenderMarkdown(t.Answer, maxInt(24, minInt(innerW-2, 88)))
			}
			if aBody != "" {
				bodyBlocks = append(bodyBlocks, qLine+"\n"+aBody)
			} else {
				bodyBlocks = append(bodyBlocks, qLine)
			}
		}
	}

	rawBody := strings.Join(bodyBlocks, "\n\n")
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
		allLines = allLines[st.Scroll : st.Scroll+maxBodyH]
	} else {
		st.Scroll = 0
	}
	bodyRendered := strings.Join(allLines, "\n")

	promptPrefix := lipgloss.NewStyle().Foreground(theme.Warning).Bold(true).Render("? ")
	caret := renderColoredCaret(theme.Warning)
	var inputLine string
	if st.Input == "" {
		placeholder := "Ask a quick question"
		if len(st.Turns) > 0 {
			placeholder = "Ask a follow-up"
		}
		inputLine = promptPrefix + caret + theme.MetaText.Render(placeholder)
	} else {
		inputLine = promptPrefix + lipgloss.NewStyle().Foreground(theme.Text).Render(st.Input) + caret
	}

	actions := "Enter ask   Esc dismiss"
	if st.HasCompletedTurn() {
		actions = "Enter follow-up   p promote to stream   s save to brain   Esc dismiss"
	} else if st.Streaming {
		actions = "Esc cancel"
	}

	topRule := theme.Rule(innerW)
	inputRule := theme.Rule(innerW)
	if st.Streaming {
		topRule = theme.ShimmerRule(innerW, frame, theme.Warning)
		elapsed := ""
		if !st.StartedAt.IsZero() {
			elapsed = FormatCompactElapsed(time.Since(st.StartedAt))
		}
		inputRule = theme.OculusStatusRule(innerW, frame, "Quick answer", elapsed, theme.Warning, true)
	}

	content := strings.Join([]string{
		header,
		topRule,
		bodyRendered,
		inputRule,
		inputLine,
		theme.MetaText.Render(actions),
	}, "\n")

	box := theme.OverlayFrame.Width(boxW).Render(content)
	return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, box)
}
