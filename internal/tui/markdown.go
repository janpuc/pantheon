package tui

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var (
	mdInlineRe   = regexp.MustCompile("(`[^`]+`|\\*\\*[^*]+\\*\\*|__[^_]+__|\\*[^*\\s][^*]*\\*|_[^_\\s][^_]*_|\\[[^\\]]+\\]\\([^)]+\\))")
	mdHeadingRe  = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	mdHRRe       = regexp.MustCompile(`^([-*_])\s*([-*_]\s*){2,}$`)
	mdTableSepRe = regexp.MustCompile(`^\|?(\s*:?-{2,}:?\s*\|)+\s*:?-{2,}:?\s*\|?$`)
)

// renderMarkdownBlock renders non-fenced, non-list Markdown prose using Lip Gloss
// without pulling in glamour, chroma, or HTML sanitizers.
func renderMarkdownBlock(md string, width int, light bool) string {
	th := NewTheme(light)
	width = max(16, width)
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")

	var blocks []string
	var para []string
	flushPara := func() {
		if len(para) == 0 {
			return
		}
		joined := strings.TrimSpace(strings.Join(para, " "))
		para = nil
		if joined == "" {
			return
		}
		styled := renderInlineMarkdown(joined, th)
		blocks = append(blocks, ansi.Wordwrap(styled, width, ""))
	}

	for i := 0; i < len(lines); i++ {
		raw := lines[i]
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			flushPara()
			continue
		}
		if mdHRRe.MatchString(trimmed) {
			flushPara()
			blocks = append(blocks, th.Divider.Render(strings.Repeat("─", min(width, 40))))
			continue
		}
		if m := mdHeadingRe.FindStringSubmatch(trimmed); m != nil {
			flushPara()
			level := len(m[1])
			headText := renderInlineMarkdown(strings.TrimSpace(m[2]), th)
			st := th.AsstLabel
			if level >= 3 {
				st = th.TextStyle.Bold(true)
			}
			blocks = append(blocks, ansi.Wordwrap(st.Render(headText), width, ""))
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			flushPara()
			var quote []string
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
				q := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), ">"))
				quote = append(quote, q)
				i++
			}
			i--
			qText := ansi.Wordwrap(renderInlineMarkdown(strings.Join(quote, " "), th), max(12, width-2), "")
			qLines := strings.Split(qText, "\n")
			rail := th.Divider.Render("│ ")
			for qi, ql := range qLines {
				qLines[qi] = rail + th.MetaText.Render(ql)
			}
			blocks = append(blocks, strings.Join(qLines, "\n"))
			continue
		}
		// Markdown pipe table (header row + separator row + body rows).
		if strings.Contains(trimmed, "|") && i+1 < len(lines) && mdTableSepRe.MatchString(strings.TrimSpace(lines[i+1])) {
			flushPara()
			var tableLines []string
			tableLines = append(tableLines, trimmed)
			i += 2
			for i < len(lines) {
				t := strings.TrimSpace(lines[i])
				if t == "" || !strings.Contains(t, "|") {
					break
				}
				tableLines = append(tableLines, t)
				i++
			}
			i--
			blocks = append(blocks, renderMarkdownTable(tableLines, width, th))
			continue
		}
		para = append(para, trimmed)
	}
	flushPara()
	return strings.Trim(strings.Join(blocks, "\n\n"), "\n")
}

func renderInlineMarkdown(s string, th Theme) string {
	boldSt := th.TextStyle.Bold(true)
	italicSt := th.TextStyle.Italic(true)
	linkSt := lipgloss.NewStyle().Foreground(th.Accent).Underline(true)

	var out strings.Builder
	last := 0
	for _, loc := range mdInlineRe.FindAllStringIndex(s, -1) {
		if loc[0] > last {
			out.WriteString(s[last:loc[0]])
		}
		tok := s[loc[0]:loc[1]]
		switch {
		case strings.HasPrefix(tok, "`") && strings.HasSuffix(tok, "`"):
			out.WriteString(th.CodeText.Render(tok[1 : len(tok)-1]))
		case (strings.HasPrefix(tok, "**") && strings.HasSuffix(tok, "**")) ||
			(strings.HasPrefix(tok, "__") && strings.HasSuffix(tok, "__")):
			out.WriteString(boldSt.Render(tok[2 : len(tok)-2]))
		case (strings.HasPrefix(tok, "*") && strings.HasSuffix(tok, "*")) ||
			(strings.HasPrefix(tok, "_") && strings.HasSuffix(tok, "_")):
			out.WriteString(italicSt.Render(tok[1 : len(tok)-1]))
		case strings.HasPrefix(tok, "["):
			if mid := strings.Index(tok, "]("); mid > 0 && strings.HasSuffix(tok, ")") {
				label := tok[1:mid]
				href := tok[mid+2 : len(tok)-1]
				if href == "" || href == label {
					out.WriteString(linkSt.Render(label))
				} else {
					out.WriteString(linkSt.Render(label) + th.MetaText.Render(" ("+href+")"))
				}
			} else {
				out.WriteString(tok)
			}
		default:
			out.WriteString(tok)
		}
		last = loc[1]
	}
	if last < len(s) {
		out.WriteString(s[last:])
	}
	return out.String()
}

func splitTableRow(row string) []string {
	row = strings.TrimSpace(row)
	row = strings.TrimPrefix(row, "|")
	row = strings.TrimSuffix(row, "|")
	parts := strings.Split(row, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(strings.ReplaceAll(parts[i], "`", ""))
	}
	return parts
}

func renderMarkdownTable(rawRows []string, maxWidth int, th Theme) string {
	rows := make([][]string, len(rawRows))
	cols := 0
	for i, r := range rawRows {
		rows[i] = splitTableRow(r)
		if len(rows[i]) > cols {
			cols = len(rows[i])
		}
	}
	if cols == 0 {
		return strings.Join(rawRows, "\n")
	}
	widths := make([]int, cols)
	for _, r := range rows {
		for c := 0; c < len(r); c++ {
			if w := ansi.StringWidth(r[c]); w > widths[c] {
				widths[c] = w
			}
		}
	}
	// Shrink wide columns proportionally if table exceeds viewport width.
	sepOverhead := (cols-1)*3 + 2
	total := sepOverhead
	for _, w := range widths {
		total += w
	}
	if total > maxWidth && cols > 0 {
		budget := max(cols*4, maxWidth-sepOverhead)
		perCol := max(4, budget/cols)
		for c := range widths {
			if widths[c] > perCol {
				widths[c] = perCol
			}
		}
	}

	var out []string
	sepCol := th.Divider.Render(" │ ")
	for ri, r := range rows {
		cells := make([]string, cols)
		for c := 0; c < cols; c++ {
			cell := ""
			if c < len(r) {
				cell = r[c]
			}
			if ansi.StringWidth(cell) > widths[c] {
				cell = ansi.Truncate(cell, widths[c], "")
			}
			pad := max(0, widths[c]-ansi.StringWidth(cell))
			if ri == 0 {
				cells[c] = th.AsstLabel.Render(cell) + strings.Repeat(" ", pad)
			} else {
				cells[c] = th.TextStyle.Render(cell) + strings.Repeat(" ", pad)
			}
		}
		out = append(out, " "+strings.Join(cells, sepCol))
		if ri == 0 {
			ruleParts := make([]string, cols)
			for c := range widths {
				ruleParts[c] = strings.Repeat("─", widths[c])
			}
			out = append(out, " "+th.Divider.Render(strings.Join(ruleParts, "─┼─")))
		}
	}
	return strings.Join(out, "\n")
}
