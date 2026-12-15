package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// CompositeOverlay stamps modalBox centered over a dimmed, recessed copy of baseView so the
// underlying Stream, Inbox, or Projects workspace stays visibly grounded behind the modal while
// preserving transparent terminal backgrounds outside the modal frame.
func CompositeOverlay(baseView, modalBox string, width, height int, light bool) string {
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 24
	}

	dimColor := lipgloss.Color("#475569")
	if light {
		dimColor = lipgloss.Color("#94a3b8")
	}
	dimStyle := lipgloss.NewStyle().Foreground(dimColor)

	baseRaw := strings.Split(baseView, "\n")
	baseLines := make([]string, height)
	for i := 0; i < height; i++ {
		var plain string
		if i < len(baseRaw) {
			plain = ansi.Strip(baseRaw[i])
		}
		if ansi.StringWidth(plain) > width {
			plain = ansi.Truncate(plain, width, "")
		}
		pad := width - ansi.StringWidth(plain)
		if pad > 0 {
			plain += strings.Repeat(" ", pad)
		}
		baseLines[i] = dimStyle.Render(plain)
	}

	modalRaw := strings.Split(strings.TrimRight(modalBox, "\n"), "\n")
	if len(modalRaw) > height {
		modalRaw = modalRaw[:height]
	}
	modalH := len(modalRaw)
	modalW := 0
	for _, ml := range modalRaw {
		if w := ansi.StringWidth(ml); w > modalW {
			modalW = w
		}
	}
	if modalW > width {
		modalW = width
	}

	startY := maxInt(0, (height-modalH)/2)
	startX := maxInt(0, (width-modalW)/2)

	for i, ml := range modalRaw {
		row := startY + i
		if row < 0 || row >= height {
			continue
		}
		mLine := ml
		if ansi.StringWidth(mLine) > width-startX {
			mLine = ansi.Truncate(mLine, width-startX, "")
		}
		mW := ansi.StringWidth(mLine)
		left := ansi.Cut(baseLines[row], 0, startX)
		right := ""
		if startX+mW < width {
			right = ansi.Cut(baseLines[row], startX+mW, width)
		}
		baseLines[row] = left + mLine + right
	}
	return strings.Join(baseLines, "\n")
}
