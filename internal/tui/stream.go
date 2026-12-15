package tui

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/engine"
)

// ChatItem represents one message, tool-trace turn, local command, or inline A/B comparison in Stream.
type ChatItem struct {
	ID           string
	Role         string // user | assistant | system | error | compare | local_cmd
	WorkRole        string // chat | deep | code | fast | review
	Text            string
	Thinking        string
	ThinkDurationMs int64
	Command         string
	Cwd          string
	ExitCode     int
	Truncated    bool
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
	ToolStarts   []time.Time
	Attachments  []brain.Artifact
	Compare      *CompareResult
	Streaming    bool
	StartedAt    time.Time
}

// LineRange identifies a vertical line range [Start, End) in the rendered Stream viewport document
// and the owning ChatItem index and block kind ("tools" | "thinking") so clicks toggle only that specific block.
type LineRange struct {
	Start   int
	End     int
	ItemIdx int
	Kind    string // "tools" | "thinking"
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
	{Cmd: "/pin", Hint: "[path] pin local workspace directory (or /pin save)"},
	{Cmd: "/unpin", Hint: "clear pinned local directory for remote-only chat"},
	{Cmd: "/revert", Hint: "[path] restore previous local file before Pantheon edit"},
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
	{Cmd: "/detach", Hint: "[name|index] remove pending attachments"},
	{Cmd: "/download", Hint: "<artifact-id> [dest] download artifact to cwd"},
	{Cmd: "/usage", Hint: "open multi-window subscription quotas overlay"},
	{Cmd: "/keys", Hint: "open Keyboard Shortcuts overlay"},
	{Cmd: "/bind", Hint: "<action> <key> remap and persist a TUI shortcut live"},
	{Cmd: "/suggest", Hint: "[on|off] toggle inline ghost-text autocomplete"},
	{Cmd: "/copy", Hint: "copy latest reply to clipboard (OSC 52)"},
	{Cmd: "/undo", Hint: "undo last turn back into composer"},
	{Cmd: "/retry", Hint: "undo and resend last turn"},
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
func RenderStreamDocument(theme Theme, items []ChatItem, width int, toolsExpanded bool, spinnerView string, liveStats string, project string, baseURL string, kbOpt ...config.KeyMap) string {
	doc, _ := RenderStreamDocumentWithToolZones(theme, items, width, toolsExpanded, spinnerView, liveStats, project, baseURL, kbOpt...)
	return doc
}

// RenderStreamDocumentWithToolZones renders the Stream document and returns exact [Start, End) line ranges
// for every rendered Code Mode tool block so mouse clicks expand or collapse tools cleanly.
func RenderStreamDocumentWithToolZones(theme Theme, items []ChatItem, width int, toolsExpanded bool, spinnerView string, liveStats string, project string, baseURL string, kbOpt ...config.KeyMap) (string, []LineRange) {
	return RenderStreamDocumentWithItemState(theme, items, width, toolsExpanded, nil, spinnerView, liveStats, project, baseURL, kbOpt...)
}

// RenderStreamDocumentWithItemState renders the Stream document with per-item tool block expansion overrides.
func RenderStreamDocumentWithItemState(theme Theme, items []ChatItem, width int, defaultExpanded bool, expandedByItem map[int]bool, spinnerView string, liveStats string, project string, baseURL string, kbOpt ...config.KeyMap) (string, []LineRange) {
	return RenderStreamDocumentWithFullState(theme, items, width, defaultExpanded, expandedByItem, nil, spinnerView, liveStats, project, baseURL, kbOpt...)
}

// RenderStreamDocumentWithFullState renders the Stream document with independent per-item expansion overrides
// for both Code Mode tool blocks and model Thinking blocks.
func RenderStreamDocumentWithFullState(theme Theme, items []ChatItem, width int, defaultExpanded bool, expandedByItem map[int]bool, expandedThinking map[int]bool, spinnerView string, liveStats string, project string, baseURL string, kbOpt ...config.KeyMap) (string, []LineRange) {
	kb := config.DefaultKeyMap()
	if len(kbOpt) > 0 {
		kb = kbOpt[0].Merge()
	}
	docW := maxInt(30, width-2)
	if len(items) == 0 {
		scope := "Unified Pantheon Stream"
		if project != "" {
			scope = "Mounted /in " + project
		}
		return strings.Join([]string{
			"",
			theme.AsstLabel.Render(scope),
			"",
			theme.MetaText.Render(fmt.Sprintf(
				"  Enter send   Shift+Enter newline   %s quick question   %s actions   %s picker   %s keys",
				displayKey(kb.ForkMode), displayKey(kb.ToggleOut), displayKey(kb.Palette), displayKey(kb.Shortcuts),
			)),
			theme.MetaText.Render(fmt.Sprintf(
				"  %s Stream   %s Inbox   %s Projects   %s quotas   /bind <action> <key>",
				displayKey(kb.ViewStream), displayKey(kb.ViewInbox), displayKey(kb.ViewProjects), displayKey(kb.Usage),
			)),
		}, "\n"), nil
	}

	var blocks []string
	var toolZones []LineRange
	lineCursor := 0
	sep := "\n\n"
	sepLines := maxInt(0, strings.Count(sep, "\n")-1) // 1 blank line between blocks for "\n\n"
	prevAsstModel := ""
	prevAsstRole := ""

	for idx, it := range items {
		if idx > 0 {
			lineCursor += sepLines
		}
		switch it.Role {
		case "user":
			label := "you"
			if it.Fork {
				label = "? quick question"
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
			blk := head + "\n" + body
			blocks = append(blocks, blk)
			lineCursor += strings.Count(blk, "\n") + 1

		case "assistant":
			head := theme.AsstLabel.Render("pantheon")
			wRole := it.WorkRole
			if wRole == "" {
				wRole = "chat"
			}
			isNonDefaultRole := wRole != "chat"
			isFailover := it.RouteReason != "" && !strings.HasPrefix(it.RouteReason, "pinned") && it.RouteReason != "explicit" && it.RouteReason != "project pinned"
			modelChanged := prevAsstModel != "" && it.Model != "" && it.Model != prevAsstModel
			roleChanged := prevAsstRole != "" && wRole != prevAsstRole
			if (it.Model != "" || isNonDefaultRole) && (isNonDefaultRole || isFailover || modelChanged || roleChanged) {
				badge := fmt.Sprintf("%s / %s", wRole, shortName(it.Model))
				if isFailover {
					badge += fmt.Sprintf(" (%s)", it.RouteReason)
				}
				head += " " + theme.MetaText.Render(badge)
			}
			if it.Model != "" {
				prevAsstModel = it.Model
			}
			prevAsstRole = wRole
			if it.QuotaWarning != "" {
				head += " " + theme.BadgeWarn.Render(it.QuotaWarning)
			}
			inThinkingPhase := it.Streaming && strings.TrimSpace(it.Text) == "" && len(it.ToolTraces) == 0
			if it.Streaming && !inThinkingPhase {
				phase := liveStreamPhase(it, liveStats)
				head += " " + theme.BadgeInfo.Render(spinnerView+" "+phase)
			}

			var parts []string
			parts = append(parts, head)
			subLine := lineCursor + strings.Count(head, "\n") + 1

			itemExpanded := defaultExpanded
			if expandedByItem != nil {
				if v, ok := expandedByItem[idx]; ok {
					itemExpanded = v
				}
			}
			thinkExpanded := defaultExpanded
			if expandedThinking != nil {
				if v, ok := expandedThinking[idx]; ok {
					thinkExpanded = v
				}
			}

			if inThinkingPhase {
				elapsed := ""
				if !it.StartedAt.IsZero() {
					elapsed = fmt.Sprintf("  %.1fs", time.Since(it.StartedAt).Seconds())
				} else if strings.TrimSpace(liveStats) != "" {
					elapsed = "  " + strings.TrimSpace(liveStats)
				}
				tb := renderThinkingBlock(theme, it.Thinking, true, elapsed, 0, spinnerView, docW-4, thinkExpanded)
				tbLines := strings.Count(tb, "\n") + 1
				toolZones = append(toolZones, LineRange{Start: subLine, End: subLine + tbLines, ItemIdx: idx, Kind: "thinking"})
				parts = append(parts, tb)
				subLine += tbLines
			} else if strings.TrimSpace(it.Thinking) != "" {
				tb := renderThinkingBlock(theme, it.Thinking, false, "", it.ThinkDurationMs, spinnerView, docW-4, thinkExpanded)
				tbLines := strings.Count(tb, "\n") + 1
				toolZones = append(toolZones, LineRange{Start: subLine, End: subLine + tbLines, ItemIdx: idx, Kind: "thinking"})
				parts = append(parts, tb)
				subLine += tbLines
			}

			if len(it.ToolTraces) > 0 {
				var tb string
				if it.Streaming {
					tb = renderLiveToolStepTree(theme, it.ToolTraces, it.ToolStarts, spinnerView, docW-4, itemExpanded)
				} else {
					tb = renderToolTraces(theme, it.ToolTraces, docW-4, itemExpanded, kb)
				}
				tbLines := strings.Count(tb, "\n") + 1
				toolZones = append(toolZones, LineRange{Start: subLine, End: subLine + tbLines, ItemIdx: idx, Kind: "tools"})
				parts = append(parts, tb)
				subLine += tbLines
			}

			if strings.TrimSpace(it.Text) != "" {
				if it.Streaming {
					parts = append(parts, LinkifyArtifacts(it.Text, baseURL)+theme.BadgeInfo.Render(ghostCaretGlyph))
				} else {
					parts = append(parts, LinkifyArtifacts(RenderMarkdown(it.Text, maxInt(24, docW-4)), baseURL))
				}
			}

			if !it.Streaming {
				if meta := formatTurnMeta(it); meta != "" {
					parts = append(parts, theme.MetaText.Render(meta))
				}
			}
			blk := strings.Join(parts, "\n")
			blocks = append(blocks, blk)
			lineCursor += strings.Count(blk, "\n") + 1

		case "local_cmd":
			itemExpanded := defaultExpanded
			if expandedByItem != nil {
				if v, ok := expandedByItem[idx]; ok {
					itemExpanded = v
				}
			}
			blk := renderLocalCmdBlock(theme, it, spinnerView, docW-2, itemExpanded, kb)
			tbLines := strings.Count(blk, "\n") + 1
			toolZones = append(toolZones, LineRange{Start: lineCursor, End: lineCursor + tbLines, ItemIdx: idx, Kind: "tools"})
			blocks = append(blocks, blk)
			lineCursor += tbLines

		case "compare":
			if it.Compare != nil {
				blk := renderCompareBlock(theme, it.Compare, docW)
				blocks = append(blocks, blk)
				lineCursor += strings.Count(blk, "\n") + 1
			}

		case "error":
			blk := theme.BadgeErr.Render("error") + "\n" + theme.ToolBar.Render(it.Text)
			blocks = append(blocks, blk)
			lineCursor += strings.Count(blk, "\n") + 1

		default:
			blk := theme.MetaText.Render("  " + it.Text)
			blocks = append(blocks, blk)
			lineCursor += strings.Count(blk, "\n") + 1
		}
	}
	return strings.Join(blocks, sep), toolZones
}

var geometricSpinnerFrames = []string{"◐", "◓", "◑", "◒"}

// GeometricSpinner returns the crisp 10Hz geometric spinner glyph for frame.
func GeometricSpinner(frame int) string {
	if frame < 0 {
		frame = 0
	}
	return geometricSpinnerFrames[frame%len(geometricSpinnerFrames)]
}

var (
	localReadRe  = regexp.MustCompile(`local\.readFile\(\s*["']([^"']+)["']`)
	localListRe  = regexp.MustCompile(`local\.listDir\(\s*["']([^"']*)["']`)
	localWriteRe = regexp.MustCompile(`local\.writeFile\(\s*["']([^"']+)["']`)
	localExecRe  = regexp.MustCompile(`local\.exec\(\s*["']([^"']+)["']`)
)

func humanizeToolLabel(tr engine.ToolTrace, done bool) string {
	name := strings.ToLower(strings.TrimSpace(tr.Name))
	code := extractTraceSnippet(tr)
	switch {
	case strings.Contains(code, "local.readFile"):
		verb := "Reading local"
		if done {
			verb = "Read local"
		}
		if m := localReadRe.FindStringSubmatch(code); len(m) > 1 {
			return verb + " " + m[1]
		}
		return verb + " file"
	case strings.Contains(code, "local.listDir"):
		verb := "Listing local"
		if done {
			verb = "Listed local"
		}
		if m := localListRe.FindStringSubmatch(code); len(m) > 1 && m[1] != "" {
			return verb + " " + m[1]
		}
		return verb + " workspace"
	case strings.Contains(code, "local.writeFile"):
		verb := "Updating local"
		if done {
			verb = "Updated local"
		}
		if m := localWriteRe.FindStringSubmatch(code); len(m) > 1 {
			return verb + " " + m[1]
		}
		return verb + " file"
	case strings.Contains(code, "local.exec"):
		verb := "Running local:"
		if done {
			verb = "Ran local:"
		}
		if m := localExecRe.FindStringSubmatch(code); len(m) > 1 {
			return verb + " " + truncateStr(m[1], 44)
		}
		return verb + " command"
	case name == "discover_apis" || strings.HasSuffix(name, "__discover_apis"):
		if done {
			return "Discovered available tools"
		}
		return "Discovering tools"
	case strings.Contains(code, "webFetch") || strings.Contains(code, "web.fetch"):
		if done {
			return "Fetched web page"
		}
		return "Fetching web page"
	case strings.Contains(code, "webSearch") || strings.Contains(code, "web.search"):
		if done {
			return "Searched the web"
		}
		return "Searching the web"
	case strings.Contains(code, "mcp."):
		if done {
			return "Checked cluster via Code Mode"
		}
		return "Checking cluster via Code Mode"
	case strings.Contains(code, "llm.map"):
		if done {
			return "Completed parallel sub-queries"
		}
		return "Running parallel sub-queries"
	case strings.Contains(code, "llm.query"):
		if done {
			return "Completed sub-query"
		}
		return "Running sub-query"
	default:
		rawName := strings.TrimSpace(tr.Name)
		lowerName := strings.ToLower(rawName)
		isGenericCodeMode := rawName == "" ||
			lowerName == "execute_code" ||
			strings.HasSuffix(lowerName, "__execute_code") ||
			strings.HasSuffix(lowerName, ": execute_code") ||
			strings.HasSuffix(lowerName, "/execute_code")
		if !isGenericCodeMode {
			clean := rawName
			if idx := strings.LastIndex(clean, "__"); idx >= 0 && idx+2 < len(clean) {
				clean = clean[idx+2:]
			}
			clean = strings.TrimSpace(strings.ReplaceAll(clean, "_", " "))
			if clean != "" {
				return clean
			}
		}
		if done {
			return "Completed Code Mode script"
		}
		return "Running Code Mode script"
	}
}

func liveStreamPhase(it ChatItem, liveStats string) string {
	if len(it.ToolTraces) > 0 {
		last := it.ToolTraces[len(it.ToolTraces)-1]
		if strings.TrimSpace(last.Output) == "" {
			lbl := humanizeToolLabel(last, false)
			if liveStats != "" {
				return lbl + "  " + liveStats
			}
			return lbl
		}
	}
	if strings.TrimSpace(it.Text) != "" {
		if liveStats != "" {
			return "Streaming  " + liveStats
		}
		return "Streaming"
	}
	if liveStats != "" {
		return "Thinking  " + liveStats
	}
	return "Thinking"
}

func latestThoughtLine(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r", ""), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if trimmed := strings.TrimSpace(lines[i]); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func renderThinkingBlock(theme Theme, thinking string, live bool, elapsed string, thinkDurMs int64, spinnerView string, width int, expanded bool) string {
	trimmed := strings.TrimSpace(thinking)
	if live {
		if trimmed == "" {
			return "  " + theme.BadgeInfo.Render(spinnerView) + " " + theme.MetaText.Render("Thinking"+elapsed)
		}
		if !expanded {
			prefix := "  " + theme.BadgeInfo.Render(spinnerView) + " " + theme.MetaText.Render("Thinking"+elapsed+"  ▸ ")
			avail := width - lipgloss.Width(prefix)
			if avail >= 16 {
				preview := latestThoughtLine(trimmed)
				if preview == "" {
					preview = "click to inspect"
				}
				return prefix + theme.MetaText.Render(truncateStr(preview, avail))
			}
			return "  " + theme.BadgeInfo.Render(spinnerView) + " " + theme.MetaText.Render("Thinking"+elapsed+"  ▸")
		}
		header := theme.BadgeInfo.Render("▾") + " " + theme.ToolHeader.Render("Thinking") + theme.MetaText.Render(elapsed+"  (click to collapse)")
		body := lipgloss.NewStyle().Foreground(theme.Muted).Width(maxInt(16, width-4)).Render(trimmed)
		return theme.ToolBar.Width(maxInt(20, width)).Render(header + "\n" + body)
	}

	durLabel := ""
	if thinkDurMs > 0 {
		durLabel = fmt.Sprintf(" (%s)", formatHumanDuration(thinkDurMs))
	}
	if !expanded {
		return theme.MetaText.Render("  ▸ Thought" + durLabel)
	}
	header := theme.ToolHeader.Render("▾ Thought"+durLabel) + "  " + theme.MetaText.Render("(click to collapse)")
	body := lipgloss.NewStyle().Foreground(theme.Muted).Width(maxInt(16, width-4)).Render(trimmed)
	return theme.ToolBar.Width(maxInt(20, width)).Render(header + "\n" + body)
}

func renderLiveToolStepTree(theme Theme, traces []engine.ToolTrace, starts []time.Time, spinnerView string, width int, expanded bool) string {
	var lines []string
	for i, tr := range traces {
		done := strings.TrimSpace(tr.Output) != "" || tr.DurationMs > 0
		lbl := humanizeToolLabel(tr, done)
		if done {
			dur := ""
			if tr.DurationMs > 0 {
				dur = "  " + formatHumanDuration(tr.DurationMs)
			}
			lines = append(lines, "  "+theme.BadgeOK.Render("✓")+" "+theme.MetaText.Render(truncateStr(lbl, maxInt(20, width-16))+dur))
		} else {
			elapsed := ""
			if i < len(starts) && !starts[i].IsZero() {
				elapsed = fmt.Sprintf("  %.1fs", time.Since(starts[i]).Seconds())
			}
			lines = append(lines, "  "+theme.BadgeInfo.Render(spinnerView)+" "+lipgloss.NewStyle().Foreground(theme.Text).Render(truncateStr(lbl, maxInt(20, width-16)))+theme.MetaText.Render(elapsed))
		}
		if expanded {
			if code := extractTraceSnippet(tr); code != "" {
				codeLines := strings.Split(truncateStr(code, 280), "\n")
				if len(codeLines) > 4 {
					codeLines = codeLines[:4]
				}
				for _, cl := range codeLines {
					lines = append(lines, "    "+theme.CodeText.Render(truncateStr(cl, maxInt(20, width-8))))
				}
			}
			if out := strings.TrimSpace(tr.Output); out != "" && out != "done" {
				lines = append(lines, theme.MetaText.Render("    -> "+singleLine(out, maxInt(20, width-10))))
			}
		}
	}
	return strings.Join(lines, "\n")
}

func renderLocalCmdBlock(theme Theme, it ChatItem, spinnerView string, width int, expanded bool, kb config.KeyMap) string {
	cmdText := strings.TrimSpace(it.Command)
	if cmdText == "" {
		cmdText = strings.TrimSpace(it.Text)
	}
	head := theme.BadgeCmd.Render("! ") + lipgloss.NewStyle().Foreground(theme.Text).Bold(true).Render(cmdText)
	if it.Streaming {
		elapsed := ""
		if !it.StartedAt.IsZero() {
			elapsed = fmt.Sprintf("  %.1fs", time.Since(it.StartedAt).Seconds())
		}
		return head + "\n" + theme.MetaText.Render("  "+spinnerView+" running locally"+elapsed)
	}

	statusBadge := theme.BadgeOK.Render("exit 0")
	if it.ExitCode != 0 {
		statusBadge = theme.BadgeErr.Render(fmt.Sprintf("exit %d", it.ExitCode))
	}
	dur := ""
	if it.DurationMs > 0 {
		dur = "  " + formatHumanDuration(it.DurationMs)
	}
	outLines := []string{}
	if trimmed := strings.TrimRight(it.Text, "\n"); trimmed != "" {
		outLines = strings.Split(trimmed, "\n")
	}
	toggleKey := displayKey(kb.Merge().ToggleOut)
	if !expanded && len(outLines) > 6 {
		preview := strings.Join(outLines[:4], "\n")
		more := fmt.Sprintf("  ▸ %d lines (%s to expand)", len(outLines), toggleKey)
		return head + "  " + statusBadge + theme.MetaText.Render(dur) + "\n" +
			theme.ToolBar.Width(maxInt(20, width)).Render(preview+"\n"+theme.MetaText.Render(more))
	}
	if len(outLines) == 0 {
		return head + "  " + statusBadge + theme.MetaText.Render(dur+"  (no output)")
	}
	body := strings.Join(outLines, "\n")
	if it.Truncated {
		body += "\n" + theme.MetaText.Render("(output truncated at 32 KiB)")
	}
	return head + "  " + statusBadge + theme.MetaText.Render(dur) + "\n" +
		theme.ToolBar.Width(maxInt(20, width)).Render(body)
}

func renderToolTraces(theme Theme, traces []engine.ToolTrace, width int, expanded bool, kb config.KeyMap) string {
	rlmCalls := 0
	var totalMs int64
	for _, tr := range traces {
		totalMs += tr.DurationMs
		code := extractTraceSnippet(tr)
		rlmCalls += len(rlmCallRe.FindAllString(code, -1))
	}
	summary := fmt.Sprintf("%d action", len(traces))
	if len(traces) != 1 {
		summary += "s"
	}
	if rlmCalls > 0 {
		subLabel := "sub-query"
		if rlmCalls != 1 {
			subLabel = "sub-queries"
		}
		summary += fmt.Sprintf(", %d %s", rlmCalls, subLabel)
	}
	if totalMs > 0 {
		summary += fmt.Sprintf("  %s", formatHumanDuration(totalMs))
	}
	toggleKey := displayKey(kb.Merge().ToggleOut)
	if !expanded {
		return theme.MetaText.Render(fmt.Sprintf("  ▸ %s (%s)", summary, toggleKey))
	}

	var lines []string
	lines = append(lines, theme.ToolHeader.Render("▾ "+summary)+"  "+theme.MetaText.Render("("+toggleKey+" or click to collapse)"))
	for i, tr := range traces {
		dur := ""
		if tr.DurationMs > 0 {
			dur = fmt.Sprintf(" (%s)", formatHumanDuration(tr.DurationMs))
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
	meta := fmt.Sprintf("[%s] %s  %dms  %d tok", tag, side.Model, side.DurationMs, side.Tokens)
	if side.CostUSD > 0 {
		meta += fmt.Sprintf("  $%.4f", side.CostUSD)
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
	raw := strings.TrimSpace(string(tr.Arguments))
	if raw == "" || raw == "null" || raw == "{}" || raw == "[]" {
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
	return raw
}

func formatTurnMeta(it ChatItem) string {
	var parts []string
	if it.TokensPerSec > 0 {
		parts = append(parts, fmt.Sprintf("%.0f tok/s", it.TokensPerSec))
	}
	if it.DurationMs > 0 {
		parts = append(parts, fmt.Sprintf("%.1fs", float64(it.DurationMs)/1000.0))
	}
	if it.CostUSD >= 0.0001 {
		parts = append(parts, fmt.Sprintf("$%.4f", it.CostUSD))
	}
	return strings.Join(parts, "  ")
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
	return strings.Join(parts, "  ")
}

func singleLine(s string, maxLen int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " "))
	return truncateStr(s, maxLen)
}
