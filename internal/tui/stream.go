package tui

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
)

// ChatItem represents one message, tool-trace turn, or inline A/B comparison in Stream.
type ChatItem struct {
	ID           string
	Role         string // user | assistant | system | error | compare
	WorkRole     string // chat | deep | code | fast | review
	Text         string
	Model        string
	RouteReason  string
	QuotaWarning string
	Engine       string
	ProjectID    string
	Fork         bool
	InputTokens  int
	CachedTokens int
	OutputTokens int
	CostUSD      float64
	TTFTMs       int64
	DurationMs   int64
	TokensPerSec float64
	ToolTraces   []engine.ToolTrace
	Attachments  []brain.Artifact
	Compare      *CompareResult
	Streaming    bool
}

// SlashCommand describes one inline autocomplete entry in the composer.
type SlashCommand struct {
	Cmd  string
	Hint string
}

var slashCommands = []SlashCommand{
	{Cmd: "/model", Hint: "<model-id> switch foreground voice"},
	{Cmd: "/in", Hint: "<project> mount project context"},
	{Cmd: "/out", Hint: "return to global stream"},
	{Cmd: "/inbox", Hint: "switch to Inbox triage view"},
	{Cmd: "/projects", Hint: "switch to Projects and Brain view"},
	{Cmd: "/run", Hint: "<project> <brief> dispatch durable worker run"},
	{Cmd: "/steer", Hint: "[run-id] <msg> steer an active run live"},
	{Cmd: "/steps", Hint: "[run-id] inspect vertical Step Rail"},
	{Cmd: "/deep", Hint: "<prompt> run explicit deep-role reasoning"},
	{Cmd: "/policy", Hint: "inspect 5-role model policy"},
	{Cmd: "/scoreboard", Hint: "show personal model scoreboard"},
	{Cmd: "/compare", Hint: "<model-a> <model-b> <prompt> side-by-side A/B"},
	{Cmd: "/spark", Hint: "<idea> capture a new Spark"},
	{Cmd: "/attach", Hint: "<local-path> upload and attach a file"},
	{Cmd: "/download", Hint: "<artifact-id> [dest] download artifact to cwd"},
	{Cmd: "/usage", Hint: "open multi-window subscription quotas overlay"},
	{Cmd: "/brain", Hint: "<query> hybrid recall from Brain"},
	{Cmd: "/quit", Hint: "exit Pantheon TUI"},
}

var rlmCallRe = regexp.MustCompile(`llm\.(query|map)\s*\(`)

// MatchingSlashCommands returns slash commands matching the current composer prefix.
func MatchingSlashCommands(input string) []SlashCommand {
	s := strings.TrimSpace(input)
	if !strings.HasPrefix(s, "/") || strings.Contains(s, "\n") {
		return nil
	}
	first := strings.Fields(s)[0]
	var out []SlashCommand
	for _, sc := range slashCommands {
		if strings.HasPrefix(sc.Cmd, strings.ToLower(first)) {
			out = append(out, sc)
		}
	}
	return out
}

// RenderStreamDocument renders the calm, document-like vertical flow of the Stream view.
func RenderStreamDocument(theme Theme, items []ChatItem, width int, toolsExpanded bool, spinnerView string, liveStats string, project string, baseURL string) string {
	docW := maxInt(30, width-2)
	if len(items) == 0 {
		scope := "Unified Pantheon Stream"
		if project != "" {
			scope = "Mounted /in " + project
		}
		return strings.Join([]string{
			"",
			theme.AsstLabel.Render(scope),
			theme.MetaText.Render("Pi-inspired document flow connected live to pantheond."),
			"",
			theme.MetaText.Render("  Enter send · Shift+Enter newline · ? side-fork · Ctrl+O tools · Ctrl+K picker"),
			theme.MetaText.Render("  Alt+1 Stream · Alt+2 Inbox · Alt+3 Projects · /usage quotas · Esc cancel stream"),
		}, "\n")
	}

	var blocks []string
	for _, it := range items {
		switch it.Role {
		case "user":
			label := "you"
			if it.Fork {
				label = "? side-fork"
			}
			head := theme.UserLabel.Render(label)
			if it.ProjectID != "" {
				head += " " + theme.MetaText.Render("/in "+it.ProjectID)
			}
			bodyText := it.Text
			if len(it.Attachments) > 0 {
				var chips []string
				for _, a := range it.Attachments {
					chips = append(chips, theme.BadgeInfo.Render(RenderArtifactChip(baseURL, a)))
				}
				if bodyText != "" {
					bodyText = strings.Join(chips, "\n") + "\n" + bodyText
				} else {
					bodyText = strings.Join(chips, "\n")
				}
			}
			body := theme.UserBar.Width(docW - 2).Render(bodyText)
			blocks = append(blocks, head+"\n"+body)

		case "assistant":
			head := theme.AsstLabel.Render("pantheon")
			if it.Model != "" || it.WorkRole != "" {
				wRole := it.WorkRole
				if wRole == "" {
					wRole = "chat"
				}
				badge := fmt.Sprintf("%s · %s", wRole, shortName(it.Model))
				if it.RouteReason != "" {
					badge += fmt.Sprintf(" (%s)", it.RouteReason)
				}
				head += " " + theme.MetaText.Render(badge)
			}
			if it.QuotaWarning != "" {
				head += " " + theme.BadgeWarn.Render(it.QuotaWarning)
			}
			if it.Streaming {
				head += " " + theme.BadgeInfo.Render(spinnerView+" "+liveStats)
			}

			var parts []string
			parts = append(parts, head)

			if len(it.ToolTraces) > 0 {
				parts = append(parts, renderToolTraces(theme, it.ToolTraces, docW-4, toolsExpanded))
			}

			if strings.TrimSpace(it.Text) != "" {
				if it.Streaming {
					parts = append(parts, LinkifyArtifacts(it.Text, baseURL)+"▍")
				} else {
					parts = append(parts, LinkifyArtifacts(RenderMarkdown(it.Text, docW-2), baseURL))
				}
			} else if it.Streaming {
				parts = append(parts, theme.MetaText.Render(spinnerView+" waiting for first token..."))
			}

			if !it.Streaming {
				if meta := formatTurnMeta(it); meta != "" {
					parts = append(parts, theme.MetaText.Render(meta))
				}
			}
			blocks = append(blocks, strings.Join(parts, "\n"))

		case "compare":
			if it.Compare != nil {
				blocks = append(blocks, renderCompareBlock(theme, it.Compare, docW))
			}

		case "error":
			blocks = append(blocks, theme.BadgeErr.Render("error")+"\n"+theme.ToolBar.Render(it.Text))

		default:
			blocks = append(blocks, theme.MetaText.Render("· "+it.Text))
		}
	}
	return strings.Join(blocks, "\n\n"+theme.Rule(minInt(docW, 90))+"\n\n")
}

func renderToolTraces(theme Theme, traces []engine.ToolTrace, width int, expanded bool) string {
	rlmCalls := 0
	var totalMs int64
	for _, tr := range traces {
		totalMs += tr.DurationMs
		code := extractTraceSnippet(tr)
		rlmCalls += len(rlmCallRe.FindAllString(code, -1))
	}
	summary := fmt.Sprintf("Code Mode · %d call", len(traces))
	if len(traces) != 1 {
		summary += "s"
	}
	if rlmCalls > 0 {
		summary += fmt.Sprintf(" · RLM x%d", rlmCalls)
	}
	if totalMs > 0 {
		summary += fmt.Sprintf(" · %dms", totalMs)
	}
	toggleHint := "Ctrl+O expand"
	if expanded {
		toggleHint = "Ctrl+O collapse"
	}

	var lines []string
	lines = append(lines, theme.ToolHeader.Render(summary)+"  "+theme.MetaText.Render("("+toggleHint+")"))
	if !expanded {
		for _, tr := range traces {
			dur := ""
			if tr.DurationMs > 0 {
				dur = fmt.Sprintf(" (%dms)", tr.DurationMs)
			}
			snippet := singleLine(extractTraceSnippet(tr), maxInt(20, width-len(tr.Name)-12))
			lines = append(lines, theme.MetaText.Render("  "+tr.Name+dur+": ")+theme.CodeText.Render(snippet))
		}
	} else {
		for i, tr := range traces {
			dur := ""
			if tr.DurationMs > 0 {
				dur = fmt.Sprintf(" · %dms", tr.DurationMs)
			}
			lines = append(lines, theme.AsstLabel.Render(fmt.Sprintf("  [%d] %s%s", i+1, tr.Name, dur)))
			if code := extractTraceSnippet(tr); code != "" {
				for _, cl := range strings.Split(truncateStr(code, 500), "\n") {
					lines = append(lines, "    "+theme.CodeText.Render(cl))
				}
			}
			if out := strings.TrimSpace(tr.Output); out != "" {
				lines = append(lines, theme.MetaText.Render("    -> "+singleLine(out, maxInt(24, width-8))))
			}
		}
	}
	return theme.ToolBar.Width(width).Render(strings.Join(lines, "\n"))
}

func renderCompareBlock(theme Theme, cmp *CompareResult, width int) string {
	header := theme.BadgeInfo.Render("A/B Compare") + "  " + theme.MetaText.Render(truncateStr(cmp.Prompt, width-16))
	if width >= 92 {
		colW := (width - 4) / 2
		left := renderCompareColumn(theme, "A", cmp.A, colW)
		right := renderCompareColumn(theme, "B", cmp.B, colW)
		return header + "\n" + lipgloss.JoinHorizontal(lipgloss.Top, left, "  ", right)
	}
	return strings.Join([]string{
		header,
		renderCompareColumn(theme, "A", cmp.A, width-2),
		renderCompareColumn(theme, "B", cmp.B, width-2),
	}, "\n")
}

func renderCompareColumn(theme Theme, tag string, side CompareSide, width int) string {
	meta := fmt.Sprintf("[%s] %s · %dms · %d tok", tag, side.Model, side.DurationMs, side.Tokens)
	if side.CostUSD > 0 {
		meta += fmt.Sprintf(" · $%.4f", side.CostUSD)
	}
	body := side.Text
	if side.Error != "" {
		body = theme.BadgeErr.Render("error: " + side.Error)
	} else {
		body = RenderMarkdown(body, maxInt(20, width-4))
	}
	return theme.ToolBar.Width(width).Render(theme.AsstLabel.Render(meta) + "\n" + body)
}

func extractTraceSnippet(tr engine.ToolTrace) string {
	if len(tr.Arguments) == 0 {
		return ""
	}
	var obj struct {
		Code  string `json:"code"`
		Query string `json:"query"`
	}
	if err := json.Unmarshal(tr.Arguments, &obj); err == nil {
		if obj.Code != "" {
			return strings.TrimSpace(obj.Code)
		}
		if obj.Query != "" {
			return strings.TrimSpace(obj.Query)
		}
	}
	return strings.TrimSpace(string(tr.Arguments))
}

func formatTurnMeta(it ChatItem) string {
	var parts []string
	if it.TokensPerSec > 0 {
		parts = append(parts, fmt.Sprintf("%.1f tok/s", it.TokensPerSec))
	}
	if it.TTFTMs > 0 {
		parts = append(parts, fmt.Sprintf("%.2fs TTFT", float64(it.TTFTMs)/1000.0))
	}
	if it.DurationMs > 0 {
		parts = append(parts, fmt.Sprintf("%.2fs", float64(it.DurationMs)/1000.0))
	}
	tot := it.InputTokens + it.OutputTokens
	if tot > 0 {
		s := fmt.Sprintf("%d tok", tot)
		if it.CachedTokens > 0 {
			s += fmt.Sprintf(" (%d cached)", it.CachedTokens)
		}
		parts = append(parts, s)
	}
	if it.CostUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.4f", it.CostUSD))
	}
	return strings.Join(parts, " · ")
}

// FormatLiveSpeed computes the ticking live speed indicator during an active stream.
func FormatLiveSpeed(start time.Time, ttftMs int64, tokSec float64, approxTok int) string {
	elapsed := time.Since(start).Seconds()
	var parts []string
	if tokSec > 0 {
		parts = append(parts, fmt.Sprintf("%.1f tok/s", tokSec))
	} else if approxTok > 0 && elapsed > 0.1 {
		parts = append(parts, fmt.Sprintf("%.1f tok/s", float64(approxTok)/elapsed))
	}
	if ttftMs > 0 {
		parts = append(parts, fmt.Sprintf("%.2fs TTFT", float64(ttftMs)/1000.0))
	}
	parts = append(parts, fmt.Sprintf("%.1fs", elapsed))
	return strings.Join(parts, " · ")
}

func singleLine(s string, maxLen int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " "))
	return truncateStr(s, maxLen)
}
