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
	RecalledClaims  []string
	Command         string
	Cwd             string
	ExitCode        int
	Truncated       bool
	TriageSummary   string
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
	LocalWrites  []LocalWriteSummary
	Attachments  []brain.Artifact
	Compare      *CompareResult
	Streaming    bool
	StartedAt    time.Time
	ErrCode      string
	ErrDetail    string
	ErrRetryable bool
}

// LineRange identifies a vertical line range [Start, End) in the rendered Stream viewport document
// and the owning ChatItem index, optional live tool index, and block kind so clicks toggle only that specific block.
type LineRange struct {
	Start   int
	End     int
	ItemIdx int
	ToolIdx int    // >= 0 for individual live streaming tool rows ("live_tool"); -1 otherwise
	Kind    string // "tools" | "live_tool" | "tools_expand" | "thinking" | "memories" | "error"
}

// SlashCommand describes one inline autocomplete entry in the composer.
type SlashCommand struct {
	Cmd  string
	Hint string
}

var slashCommands = []SlashCommand{
	{Cmd: "/model", Hint: "<model-id> switch foreground voice"},
	{Cmd: "/in", Hint: "<project> mount remote project context"},
	{Cmd: "/out", Hint: "return to global stream"},
	{Cmd: "/local", Hint: "[path|off] toggle ephemeral local session access"},
	{Cmd: "/workers", Hint: "inspect live and recent cluster worker jobs"},
	{Cmd: "/sanctuary", Hint: "enter living Ambient Sanctuary view"},
	{Cmd: "/clear", Hint: "clear visible stream canvas (keeps history)"},
	{Cmd: "/history", Hint: "reload persisted stream history"},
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
	{Cmd: "/intelligence", Hint: "[provider|feature] inspect or configure local intelligence"},
	{Cmd: "/haptics", Hint: "[on|off|reset|<key> <val>] inspect or tune Force Touch haptics"},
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
	return RenderStreamDocumentWithPlatinumState(theme, items, width, defaultExpanded, expandedByItem, expandedThinking, nil, spinnerView, liveStats, project, baseURL, kbOpt...)
}

// RenderStreamDocumentWithPlatinumState renders the Platinum editorial Stream document with independent per-item
// expansion overrides for tools, thinking prose, and recalled Brain memories.
func RenderStreamDocumentWithPlatinumState(theme Theme, items []ChatItem, width int, defaultExpanded bool, expandedByItem map[int]bool, expandedThinking map[int]bool, expandedMemories map[int]bool, spinnerView string, liveStats string, project string, baseURL string, kbOpt ...config.KeyMap) (string, []LineRange) {
	doc, zones, _ := RenderStreamDocumentWithHover(theme, items, width, defaultExpanded, expandedByItem, expandedThinking, expandedMemories, spinnerView, liveStats, project, baseURL, "", kbOpt...)
	return doc, zones
}

// RenderStreamDocumentWithHover renders the Platinum editorial Stream document with paired visible hover
// highlighting strictly on 1-line clickable toggle headers, returning the document, 1-line header hit zones,
// and user prompt turn-band start lines for scroll-boundary haptics.
func RenderStreamDocumentWithHover(theme Theme, items []ChatItem, width int, defaultExpanded bool, expandedByItem map[int]bool, expandedThinking map[int]bool, expandedMemories map[int]bool, spinnerView string, liveStats string, project string, baseURL string, hoveredTarget string, kbOpt ...config.KeyMap) (string, []LineRange, []int) {
	return RenderStreamDocumentWithLinks(theme, items, width, defaultExpanded, expandedByItem, expandedThinking, expandedMemories, spinnerView, liveStats, project, baseURL, "", hoveredTarget, kbOpt...)
}

// RenderStreamDocumentWithLinks renders the Stream document with OSC 8 hyperlinks for artifacts,
// HTTP(S) URLs, and existing local workspace files inside pinnedDir, plus paired hover highlights.
func RenderStreamDocumentWithLinks(theme Theme, items []ChatItem, width int, defaultExpanded bool, expandedByItem map[int]bool, expandedThinking map[int]bool, expandedMemories map[int]bool, spinnerView string, liveStats string, project string, baseURL string, pinnedDir string, hoveredTarget string, kbOpt ...config.KeyMap) (string, []LineRange, []int) {
	return RenderStreamDocumentWithLiveTools(theme, items, width, defaultExpanded, expandedByItem, nil, expandedThinking, expandedMemories, spinnerView, liveStats, project, baseURL, pinnedDir, hoveredTarget, kbOpt...)
}

// RenderStreamDocumentWithLiveTools renders the Stream document with per-row live streaming tool expansion,
// individual live tool hit zones, OSC 8 hyperlinks, and paired hover highlights.
func RenderStreamDocumentWithLiveTools(theme Theme, items []ChatItem, width int, defaultExpanded bool, expandedByItem map[int]bool, expandedLiveTools map[string]bool, expandedThinking map[int]bool, expandedMemories map[int]bool, spinnerView string, liveStats string, project string, baseURL string, pinnedDir string, hoveredTarget string, kbOpt ...config.KeyMap) (string, []LineRange, []int) {
	kb := config.DefaultKeyMap()
	if len(kbOpt) > 0 {
		kb = kbOpt[0].Merge()
	}
	docW := maxInt(30, width-2)
	if len(items) == 0 {
		return RenderEmptyCanvasEmblem(theme, docW, 24, 0, project, 0, false, kb), nil, nil
	}

	var blocks []string
	var toolZones []LineRange
	var turnLines []int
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
			turnLines = append(turnLines, lineCursor)
			blk := renderUserBand(theme, it, docW, baseURL)
			blocks = append(blocks, blk)
			lineCursor += strings.Count(blk, "\n") + 1

		case "assistant":
			wRole := it.WorkRole
			if wRole == "" {
				wRole = "chat"
			}
			isNonDefaultRole := wRole != "chat"
			isFailover := it.RouteReason != "" && !strings.HasPrefix(it.RouteReason, "pinned") && it.RouteReason != "explicit" && it.RouteReason != "project pinned"
			modelChanged := prevAsstModel != "" && it.Model != "" && it.Model != prevAsstModel
			roleChanged := prevAsstRole != "" && wRole != prevAsstRole
			if it.Model != "" {
				prevAsstModel = it.Model
			}
			prevAsstRole = wRole

			var parts []string
			subLine := lineCursor
			appendPart := func(s string, blankBefore bool, zoneKind string) {
				if blankBefore && len(parts) > 0 {
					parts = append(parts, "")
					subLine++
				}
				lines := strings.Count(s, "\n") + 1
				if zoneKind != "" {
					// Strictly restrict hit-testing to the 1-line clickable header row (never multi-line body text).
					toolZones = append(toolZones, LineRange{Start: subLine, End: subLine + 1, ItemIdx: idx, ToolIdx: -1, Kind: zoneKind})
				}
				parts = append(parts, s)
				subLine += lines
			}

			// Whisper-quiet 2-col metadata line ONLY on non-default role, failover, model switch, or quota warning.
			var metaBadges []string
			if (it.Model != "" || isNonDefaultRole) && (isNonDefaultRole || isFailover || modelChanged || roleChanged) {
				badge := fmt.Sprintf("%s / %s", wRole, shortName(it.Model))
				if isFailover {
					badge += fmt.Sprintf(" (%s)", it.RouteReason)
				}
				metaBadges = append(metaBadges, theme.MetaText.Render(badge))
			}
			if it.QuotaWarning != "" {
				metaBadges = append(metaBadges, theme.BadgeWarn.Render(it.QuotaWarning))
			}
			if len(metaBadges) > 0 {
				appendPart("  "+strings.Join(metaBadges, "  "), false, "")
			}

			itemExpanded := defaultExpanded
			if expandedByItem != nil {
				if v, ok := expandedByItem[idx]; ok {
					itemExpanded = v
				}
			}
			memExpanded := defaultExpanded
			if expandedMemories != nil {
				if v, ok := expandedMemories[idx]; ok {
					memExpanded = v
				}
			}

			// Quiet clickable "✓ N memories" line directly above thinking/tools/response.
			if len(it.RecalledClaims) > 0 {
				memHovered := hoveredTarget == fmt.Sprintf("stream:memories:%d", idx)
				mb := renderRecalledMemoriesBlock(theme, it.RecalledClaims, maxInt(20, docW-4), memExpanded, memHovered)
				appendPart(mb, false, "memories")
			}

			// Inline muted italic Thinking stream / quiet collapsible Thought block.
			// When a turn is active with zero thinking/tools/text arrived yet, render NOTHING synthetic in the transcript
			// (the live status lives cleanly in the embedded Oculus hairline notch above the composer).
			inThinkingPhase := it.Streaming && strings.TrimSpace(it.Thinking) != "" && strings.TrimSpace(it.Text) == "" && len(it.ToolTraces) == 0
			contentW := maxInt(20, docW-4)
			thinkHovered := hoveredTarget == fmt.Sprintf("stream:thinking:%d", idx)
			if inThinkingPhase {
				thinkExpanded := defaultExpanded
				if expandedThinking != nil {
					if v, ok := expandedThinking[idx]; ok {
						thinkExpanded = v
					}
				}
				elapsed := ""
				if !it.StartedAt.IsZero() {
					elapsed = fmt.Sprintf("  %.1fs", time.Since(it.StartedAt).Seconds())
				} else if strings.TrimSpace(liveStats) != "" {
					elapsed = "  " + strings.TrimSpace(liveStats)
				}
				tb := renderThinkingBlock(theme, it.Thinking, true, elapsed, 0, spinnerView, contentW, thinkExpanded, thinkHovered)
				appendPart(tb, false, "thinking")
			} else if strings.TrimSpace(it.Thinking) != "" {
				concise := len(wrapPlainLines(strings.TrimSpace(it.Thinking), contentW)) <= 6
				thinkExpanded := defaultExpanded || concise
				if expandedThinking != nil {
					if v, ok := expandedThinking[idx]; ok {
						thinkExpanded = v
					}
				}
				tb := renderThinkingBlock(theme, it.Thinking, false, "", it.ThinkDurationMs, spinnerView, contentW, thinkExpanded, thinkHovered)
				zoneKind := "thinking"
				if concise && thinkExpanded {
					// Concise inline thought renders directly as plain italic prose with no toggle header.
					zoneKind = ""
				}
				appendPart(tb, false, zoneKind)
			}

			visibleTraces := filterVisibleToolTraces(it.ToolTraces)
			if len(visibleTraces) > 0 {
				if it.Streaming {
					tb, rowOffsets := renderLiveToolStepTree(theme, visibleTraces, it.ToolStarts, spinnerView, contentW, itemExpanded, idx, expandedLiveTools, hoveredTarget)
					blankBefore := len(parts) > 0 && !it.Streaming && strings.TrimSpace(it.Thinking) != ""
					if blankBefore {
						parts = append(parts, "")
						subLine++
					}
					for ti, off := range rowOffsets {
						toolZones = append(toolZones, LineRange{
							Start:   subLine + off,
							End:     subLine + off + 1,
							ItemIdx: idx,
							ToolIdx: ti,
							Kind:    "live_tool",
						})
					}
					parts = append(parts, tb)
					subLine += strings.Count(tb, "\n") + 1
				} else {
					toolsHovered := hoveredTarget == fmt.Sprintf("stream:tools:%d", idx)
					tb := renderToolTracesWithHover(theme, visibleTraces, contentW, itemExpanded, toolsHovered, kb)
					appendPart(tb, len(parts) > 0 && strings.TrimSpace(it.Thinking) != "", "tools")
				}
			}
			if len(it.LocalWrites) > 0 {
				writesHovered := hoveredTarget == fmt.Sprintf("stream:tools:%d", idx)
				wb := renderLocalWritesSummary(theme, it.LocalWrites, contentW, itemExpanded, writesHovered)
				zoneKind := ""
				if len(visibleTraces) == 0 {
					zoneKind = "tools"
				}
				appendPart(wb, false, zoneKind)
			}

			if strings.TrimSpace(it.Text) != "" {
				var prose string
				if it.Streaming {
					wrapped := strings.Join(wrapPlainLines(it.Text, maxInt(24, docW-4)), "\n")
					prose = indentBlock(LinkifyStreamContent(wrapped, baseURL, pinnedDir)+theme.BadgeInfo.Render(ghostCaretGlyph), "  ")
				} else {
					md := RenderMarkdownWithTheme(it.Text, maxInt(24, docW-4), theme.Light)
					prose = indentBlock(LinkifyStreamContent(md, baseURL, pinnedDir), "  ")
				}
				appendPart(prose, len(parts) > 0, "")
			}

			if len(parts) == 0 {
				if idx > 0 {
					lineCursor -= sepLines
				}
				continue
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
			cmdHovered := hoveredTarget == fmt.Sprintf("stream:tools:%d", idx)
			expandHovered := hoveredTarget == fmt.Sprintf("stream:tools_expand:%d", idx)
			rawCmd, expandOffset := renderLocalCmdBlock(theme, it, spinnerView, maxInt(20, docW-4), itemExpanded, cmdHovered, expandHovered, kb)
			blk := indentBlock(LinkifyStreamContent(rawCmd, baseURL, pinnedDir), "  ")
			tbLines := strings.Count(blk, "\n") + 1
			toolZones = append(toolZones, LineRange{Start: lineCursor, End: lineCursor + 1, ItemIdx: idx, ToolIdx: -1, Kind: "tools"})
			if expandOffset >= 0 {
				toolZones = append(toolZones, LineRange{Start: lineCursor + expandOffset, End: lineCursor + expandOffset + 1, ItemIdx: idx, ToolIdx: -1, Kind: "tools_expand"})
			}
			blocks = append(blocks, blk)
			lineCursor += tbLines

		case "compare":
			if it.Compare != nil {
				blk := indentBlock(renderCompareBlock(theme, it.Compare, maxInt(24, docW-4)), "  ")
				blocks = append(blocks, blk)
				lineCursor += strings.Count(blk, "\n") + 1
			}

		case "error":
			errExpanded := defaultExpanded
			if expandedByItem != nil {
				if v, ok := expandedByItem[idx]; ok {
					errExpanded = v
				}
			}
			errHovered := hoveredTarget == fmt.Sprintf("stream:error:%d", idx)
			blk, toggleOffset := renderErrorCallout(theme, it, maxInt(24, docW-4), errExpanded, errHovered, kb)
			errLines := strings.Count(blk, "\n") + 1
			if toggleOffset >= 0 {
				toolZones = append(toolZones, LineRange{Start: lineCursor + toggleOffset, End: lineCursor + toggleOffset + 1, ItemIdx: idx, ToolIdx: -1, Kind: "error"})
			}
			blocks = append(blocks, blk)
			lineCursor += errLines

		default:
			blk := theme.MetaText.Render("  " + it.Text)
			blocks = append(blocks, blk)
			lineCursor += strings.Count(blk, "\n") + 1
		}
	}
	return strings.Join(blocks, sep), toolZones, turnLines
}

var geometricSpinnerFrames = []string{"◐", "◓", "◑", "◒"}

// renderErrorCallout renders a clean crimson-railed error line with human summary, optional
// Alt+R retry hint, and collapsed technical detail expandable via click or Ctrl+O.
func renderErrorCallout(theme Theme, it ChatItem, width int, expanded bool, hovered bool, kb config.KeyMap) (string, int) {
	rail := theme.BadgeErr.Render("▎")
	summary := strings.TrimSpace(it.Text)
	if summary == "" {
		summary = "Model request failed"
	}
	summaryStyle := lipgloss.NewStyle().Foreground(theme.Danger).Bold(true)
	var lines []string
	wrappedSummary := wrapPlainLines(summary, maxInt(20, width-4))
	for _, ln := range wrappedSummary {
		lines = append(lines, "  "+rail+" "+summaryStyle.Render(ln))
	}

	var hints []string
	if it.ErrRetryable {
		hints = append(hints, "Alt+R retry")
	}
	detail := strings.TrimSpace(it.ErrDetail)
	hasDetail := detail != "" && detail != summary
	toggleOffset := -1
	if hasDetail {
		toolsKey := displayKey(kb.Merge().ToggleOut)
		if toolsKey == "" {
			toolsKey = "Ctrl+O"
		}
		if expanded {
			hints = append(hints, "▾ details ("+toolsKey+" to hide)")
		} else {
			hints = append(hints, "▸ details (click or "+toolsKey+")")
		}
	}
	if len(hints) > 0 {
		if hasDetail {
			toggleOffset = len(lines)
		}
		hintStyle := theme.MetaText
		if hasDetail && hovered {
			hintStyle = lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true)
		}
		lines = append(lines, "  "+rail+" "+hintStyle.Render(strings.Join(hints, "   ")))
	}
	if hasDetail && expanded {
		for _, dl := range wrapPlainLines(detail, maxInt(20, width-6)) {
			lines = append(lines, "  "+rail+"   "+theme.MetaText.Render(dl))
		}
	}
	return strings.Join(lines, "\n"), toggleOffset
}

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
	strippedName := stripMCPToolLabelPrefix(tr.Name)
	name := strings.ToLower(strippedName)
	code := extractTraceSnippet(tr)
	switch {
	case strings.Contains(code, "local.batchWrite"):
		if done {
			return "Wrote local files"
		}
		return "Writing local files"
	case strings.Contains(code, "local.batchRead"):
		if done {
			return "Read local files"
		}
		return "Reading local files"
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
	case name == "discover_apis" || name == "discover apis" || strings.HasSuffix(name, "__discover_apis") || strings.HasSuffix(name, ": discover_apis") || strings.HasSuffix(name, "/discover_apis"):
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
		rawName := strippedName
		lowerName := strings.ToLower(rawName)
		isGenericCodeMode := rawName == "" ||
			lowerName == "execute_code" ||
			lowerName == "execute code" ||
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

func indentBlock(s, prefix string) string {
	if s == "" || prefix == "" {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = prefix + l
		}
	}
	return strings.Join(lines, "\n")
}

func wrapPlainLines(s string, width int) []string {
	if width < 12 {
		width = 12
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "")
	rawLines := strings.Split(s, "\n")
	var out []string
	for _, rl := range rawLines {
		if strings.TrimSpace(rl) == "" {
			out = append(out, "")
			continue
		}
		words := strings.Fields(rl)
		cur := ""
		for _, w := range words {
			wRunes := []rune(w)
			for len(wRunes) > width {
				if cur != "" {
					out = append(out, cur)
					cur = ""
				}
				out = append(out, string(wRunes[:width]))
				wRunes = wRunes[width:]
			}
			w = string(wRunes)
			if cur == "" {
				cur = w
			} else if lipgloss.Width(cur)+1+lipgloss.Width(w) <= width {
				cur += " " + w
			} else {
				out = append(out, cur)
				cur = w
			}
		}
		if cur != "" {
			out = append(out, cur)
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

func renderUserBand(theme Theme, it ChatItem, docW int, baseURL string) string {
	bandW := maxInt(16, docW-1)
	innerW := maxInt(12, bandW-4) // UserBand has Padding(1, 2)
	textStyle := lipgloss.NewStyle().Background(theme.UserBandBg).Foreground(theme.Text)
	metaStyle := lipgloss.NewStyle().Background(theme.UserBandBg).Foreground(theme.Muted)
	forkStyle := lipgloss.NewStyle().Background(theme.UserBandBg).Foreground(theme.Warning).Bold(true)
	chipStyle := lipgloss.NewStyle().Background(theme.UserBandBg).Foreground(theme.Accent)

	var bodyParts []string
	// Render detached attachment chips ONLY for attachments not already embedded inline in promptText.
	inlineEmbedded := strings.Contains(it.Text, "[Attachment #")
	if len(it.Attachments) > 0 && !inlineEmbedded {
		for _, a := range it.Attachments {
			bodyParts = append(bodyParts, chipStyle.Render(RenderArtifactChip(baseURL, a)))
		}
	}

	promptText := strings.TrimSpace(it.Text)
	projTag := ""
	if it.ProjectID != "" {
		projTag = "/in " + it.ProjectID
	}

	prefixStr := ""
	prefixW := 0
	if it.Fork {
		prefixStr = forkStyle.Render("? ")
		prefixW = 2
	}

	if promptText != "" {
		renderedSingleLine := renderUserBandPromptWithAttachmentPills(promptText, baseURL, textStyle, chipStyle)
		singleW := lipgloss.Width(renderedSingleLine)
		if projTag != "" && !strings.Contains(promptText, "\n") && prefixW+singleW+2+lipgloss.Width(projTag) <= innerW {
			gap := maxInt(2, innerW-prefixW-singleW-lipgloss.Width(projTag))
			bodyParts = append(bodyParts, prefixStr+renderedSingleLine+textStyle.Render(strings.Repeat(" ", gap))+metaStyle.Render(projTag))
			projTag = ""
		} else {
			if projTag != "" {
				pad := maxInt(0, innerW-lipgloss.Width(projTag))
				bodyParts = append(bodyParts, textStyle.Render(strings.Repeat(" ", pad))+metaStyle.Render(projTag))
				projTag = ""
			}
			if inlineEmbedded && !strings.Contains(promptText, "\n") {
				if prefixStr != "" {
					bodyParts = append(bodyParts, prefixStr+renderedSingleLine)
				} else {
					bodyParts = append(bodyParts, renderedSingleLine)
				}
			} else {
				wrapped := wrapPlainLines(promptText, maxInt(12, innerW-prefixW))
				for i, wl := range wrapped {
					renderedLine := renderUserBandPromptWithAttachmentPills(wl, baseURL, textStyle, chipStyle)
					if i == 0 && prefixStr != "" {
						bodyParts = append(bodyParts, prefixStr+renderedLine)
					} else if prefixW > 0 {
						bodyParts = append(bodyParts, textStyle.Render(strings.Repeat(" ", prefixW))+renderedLine)
					} else {
						bodyParts = append(bodyParts, renderedLine)
					}
				}
			}
		}
	} else if projTag != "" {
		pad := maxInt(0, innerW-lipgloss.Width(projTag))
		bodyParts = append(bodyParts, textStyle.Render(strings.Repeat(" ", pad))+metaStyle.Render(projTag))
	}

	edgeCol := theme.Accent
	if it.Fork {
		edgeCol = theme.Warning
	}
	edge := lipgloss.NewStyle().Foreground(edgeCol).Render("▌")
	rendered := theme.UserBand.Width(bandW).Render(strings.Join(bodyParts, "\n"))
	lines := strings.Split(rendered, "\n")
	for i, l := range lines {
		lines[i] = edge + l
	}
	return strings.Join(lines, "\n")
}

func renderRecalledMemoriesBlock(theme Theme, claims []string, width int, expanded bool, hovered bool) string {
	label := fmt.Sprintf("%d memories", len(claims))
	if len(claims) == 1 {
		label = "1 memory"
	}
	hoverStyle := lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true)
	if !expanded {
		if hovered {
			return "  " + hoverStyle.Render("✓ "+label)
		}
		return "  " + theme.MemoryLine.Render("✓") + " " + theme.MetaText.Render(label)
	}
	header := "  " + theme.MemoryLine.Render("▾") + " " + theme.MetaText.Render(label)
	if hovered {
		header = "  " + hoverStyle.Render("▾ "+label)
	}
	var bodyLines []string
	wrapW := maxInt(16, width-6)
	for _, c := range claims {
		wl := wrapPlainLines(strings.TrimSpace(c), wrapW)
		for i, line := range wl {
			if i == 0 {
				bodyLines = append(bodyLines, theme.MetaText.Render("• "+line))
			} else {
				bodyLines = append(bodyLines, theme.MetaText.Render("  "+line))
			}
		}
	}
	return header + "\n" + indentBlock(theme.MemoryBlock.Width(maxInt(20, width)).Render(strings.Join(bodyLines, "\n")), "  ")
}

func renderThinkingBlock(theme Theme, thinking string, live bool, elapsed string, thinkDurMs int64, spinnerView string, width int, expanded bool, hovered bool) string {
	trimmed := strings.TrimSpace(thinking)
	if trimmed == "" {
		return ""
	}
	hoverStyle := lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true)
	wrapW := maxInt(18, width-2) // reserve 2 cols for "┆ " hair-rail
	rail := "  " + theme.Divider.Render("┆") + " "
	if live {
		wrapped := wrapPlainLines(trimmed, wrapW)
		visible := wrapped
		headerSuffix := ""
		if !expanded && len(wrapped) > 6 {
			visible = wrapped[len(wrapped)-6:]
			headerSuffix = fmt.Sprintf("  %d lines", len(wrapped))
		}
		hdrText := "Thinking" + elapsed + headerSuffix
		hdrLine := "  " + theme.BadgeInfo.Render(spinnerView) + " " + theme.MetaText.Render(hdrText)
		if hovered {
			hdrLine = "  " + hoverStyle.Render(spinnerView+" "+hdrText)
		}
		lines := []string{hdrLine}
		for _, wl := range visible {
			if wl == "" {
				lines = append(lines, "  "+theme.Divider.Render("┆"))
			} else {
				lines = append(lines, rail+theme.ThinkingText.Render(wl))
			}
		}
		return strings.Join(lines, "\n")
	}

	wrapped := wrapPlainLines(trimmed, wrapW)
	var metaParts []string
	if thinkDurMs > 0 {
		metaParts = append(metaParts, formatHumanDuration(thinkDurMs))
	}
	lineWord := "lines"
	if len(wrapped) == 1 {
		lineWord = "line"
	}
	metaParts = append(metaParts, fmt.Sprintf("%d %s", len(wrapped), lineWord))
	summaryText := "Thought  " + strings.Join(metaParts, "  ")
	if expanded {
		lines := make([]string, 0, len(wrapped)+1)
		if len(wrapped) > 6 {
			hdr := "  " + theme.MetaText.Render("▾ "+summaryText)
			if hovered {
				hdr = "  " + hoverStyle.Render("▾ "+summaryText)
			}
			lines = append(lines, hdr)
		}
		for _, wl := range wrapped {
			if wl == "" {
				lines = append(lines, "  "+theme.Divider.Render("┆"))
			} else {
				lines = append(lines, rail+theme.ThinkingText.Render(wl))
			}
		}
		return strings.Join(lines, "\n")
	}
	if hovered {
		return "  " + hoverStyle.Render("▸ "+summaryText)
	}
	return "  " + theme.MetaText.Render("▸ "+summaryText)
}

func renderLiveToolStepTree(theme Theme, traces []engine.ToolTrace, starts []time.Time, spinnerView string, width int, defaultExpanded bool, itemIdx int, expandedLiveTools map[string]bool, hoveredTarget string) (string, []int) {
	var lines []string
	rowOffsets := make([]int, 0, len(traces))
	hoverStyle := lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true)
	// Extract frame index from Oculus arc spinner so active tool rails glide in sync with the 10Hz tick.
	railFrame := 0
	for fi, g := range oculusArcFrames {
		if spinnerView == g {
			railFrame = fi
			break
		}
	}
	for i, tr := range traces {
		rowOffsets = append(rowOffsets, len(lines))
		done := strings.TrimSpace(tr.Output) != "" || tr.DurationMs > 0
		lbl := humanizeToolLabel(tr, done)
		rowHovered := hoveredTarget == fmt.Sprintf("stream:live_tool:%d:%d", itemIdx, i) || (i == 0 && hoveredTarget == fmt.Sprintf("stream:tools:%d", itemIdx))
		rowExpanded := defaultExpanded
		if expandedLiveTools != nil {
			if v, ok := expandedLiveTools[fmt.Sprintf("%d:%d", itemIdx, i)]; ok {
				rowExpanded = v
			}
		}
		if done {
			dur := ""
			if tr.DurationMs > 0 {
				dur = "  " + formatHumanDuration(tr.DurationMs)
			}
			markPlain := "✓"
			mark := theme.BadgeOK.Render("✓")
			if tr.IsError {
				markPlain = "✗"
				mark = theme.BadgeErr.Render("✗")
			}
			if rowHovered {
				lines = append(lines, "  "+hoverStyle.Render(markPlain+" "+truncateStr(lbl, maxInt(20, width-16))+dur))
			} else {
				lines = append(lines, "  "+mark+" "+theme.MetaText.Render(truncateStr(lbl, maxInt(20, width-16))+dur))
			}
		} else {
			elapsed := ""
			if i < len(starts) && !starts[i].IsZero() {
				elapsed = fmt.Sprintf("  %.1fs", time.Since(starts[i]).Seconds())
			}
			if rowHovered {
				lines = append(lines, "  "+hoverStyle.Render(spinnerView+" "+truncateStr(lbl, maxInt(20, width-16))+elapsed))
			} else {
				lines = append(lines, "  "+theme.BadgeInfo.Render(spinnerView)+" "+lipgloss.NewStyle().Foreground(theme.Text).Render(truncateStr(lbl, maxInt(20, width-16)))+theme.MetaText.Render(elapsed))
			}
		}
		if rowExpanded {
			var subLines []string
			if code := extractTraceSnippet(tr); code != "" {
				codeLines := strings.Split(truncateStr(code, 280), "\n")
				if len(codeLines) > 4 {
					codeLines = codeLines[:4]
				}
				for _, cl := range codeLines {
					subLines = append(subLines, theme.CodeText.Render(truncateStr(cl, maxInt(20, width-8))))
				}
			}
			if out := formatCleanToolOutput(tr.Output); out != "" && out != "done" {
				subLines = append(subLines, theme.MetaText.Render("↳ "+singleLine(out, maxInt(20, width-10))))
			}
			for li, sl := range subLines {
				rail := theme.RenderVerticalRailGlyph(li, len(subLines), railFrame, !done, tr.IsError)
				lines = append(lines, "  "+rail+" "+sl)
			}
		}
	}
	return strings.Join(lines, "\n"), rowOffsets
}

func renderLocalCmdBlock(theme Theme, it ChatItem, spinnerView string, width int, expanded bool, hoveredHeader bool, hoveredExpand bool, kb config.KeyMap) (string, int) {
	_ = kb
	cmdText := strings.TrimSpace(it.Command)
	if cmdText == "" {
		cmdText = strings.TrimSpace(it.Text)
	}
	cmdStyle := lipgloss.NewStyle().Foreground(theme.Text).Bold(true)
	if hoveredHeader {
		cmdStyle = lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true)
	}
	head := theme.BadgeCmd.Render("! ") + cmdStyle.Render(cmdText)
	if it.Streaming {
		elapsed := ""
		if !it.StartedAt.IsZero() {
			elapsed = fmt.Sprintf("  %.1fs", time.Since(it.StartedAt).Seconds())
		}
		return head + "\n" + theme.MetaText.Render("  "+spinnerView+" running locally"+elapsed), -1
	}

	statusBadge := theme.BadgeOK.Render("exit 0")
	if it.ExitCode != 0 {
		statusBadge = theme.BadgeErr.Render(fmt.Sprintf("exit %d", it.ExitCode))
	}
	dur := ""
	if it.DurationMs > 0 {
		dur = "  " + formatHumanDuration(it.DurationMs)
	}
	triage := ""
	if it.ExitCode != 0 && strings.TrimSpace(it.TriageSummary) != "" {
		triage = "  " + theme.BadgeWarn.Render(truncateStr(strings.TrimSpace(it.TriageSummary), maxInt(20, width/2)))
	}
	headerLine := head + "  " + statusBadge + theme.MetaText.Render(dur) + triage
	outLines := []string{}
	if trimmed := strings.TrimRight(it.Text, "\n"); trimmed != "" {
		outLines = strings.Split(trimmed, "\n")
	}
	if !expanded && len(outLines) > 6 {
		previewLines := outLines[:4]
		moreCount := len(outLines) - len(previewLines)
		moreText := fmt.Sprintf("▸ %d more lines", moreCount)
		moreStyle := theme.MetaText
		if hoveredExpand {
			moreStyle = lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true)
		}
		body := strings.Join(previewLines, "\n") + "\n" + moreStyle.Render(moreText)
		renderedBody := theme.ToolBar.Width(maxInt(20, width)).Render(body)
		// headerLine is line 0; expand row is the last line of renderedBody.
		expandOffset := 1 + strings.Count(renderedBody, "\n")
		return headerLine + "\n" + renderedBody, expandOffset
	}
	if len(outLines) == 0 {
		return headerLine + theme.MetaText.Render("  (no output)"), -1
	}
	body := strings.Join(outLines, "\n")
	if it.Truncated {
		body += "\n" + theme.MetaText.Render("(output truncated at 32 KiB)")
	}
	return headerLine + "\n" +
		theme.ToolBar.Width(maxInt(20, width)).Render(body), -1
}

func renderToolTraces(theme Theme, traces []engine.ToolTrace, width int, expanded bool, kb config.KeyMap) string {
	return renderToolTracesWithHover(theme, traces, width, expanded, false, kb)
}

func renderToolTracesWithHover(theme Theme, traces []engine.ToolTrace, width int, expanded bool, hovered bool, kb config.KeyMap) string {
	_ = kb
	rlmCalls := 0
	var totalMs int64
	for _, tr := range traces {
		totalMs += tr.DurationMs
		code := extractTraceSnippet(tr)
		rlmCalls += len(rlmCallRe.FindAllString(code, -1))
	}
	summary := fmt.Sprintf("%d tool", len(traces))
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
	hoverStyle := lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true)
	if !expanded {
		if hovered {
			return "  " + hoverStyle.Render("▸ "+summary)
		}
		return "  " + theme.MetaText.Render("▸ "+summary)
	}

	var blocks []string
	if hovered {
		blocks = append(blocks, "  "+hoverStyle.Render("▾ "+summary))
	} else {
		blocks = append(blocks, "  "+theme.ToolHeader.Render("▾ "+summary))
	}
	surfaceBg := lipgloss.Color("#131824")
	if theme.Light {
		surfaceBg = lipgloss.Color("#f0f3f7")
	}
	innerW := maxInt(20, width-3)
	for _, tr := range traces {
		running := strings.TrimSpace(tr.Output) == "" && tr.DurationMs == 0
		dur := ""
		if tr.DurationMs > 0 {
			dur = fmt.Sprintf("  %s", formatHumanDuration(tr.DurationMs))
		}
		var statusGlyph string
		switch {
		case tr.IsError:
			statusGlyph = lipgloss.NewStyle().Background(surfaceBg).Foreground(theme.Danger).Bold(true).Render("✕")
		case running:
			statusGlyph = lipgloss.NewStyle().Background(surfaceBg).Foreground(theme.Accent).Bold(true).Render("◜")
		default:
			statusGlyph = lipgloss.NewStyle().Background(surfaceBg).Foreground(theme.Success).Bold(true).Render("✓")
		}
		cleanName := cleanToolDisplayName(tr.Name)
		var itemLines []string
		itemLines = append(itemLines,
			statusGlyph+
				lipgloss.NewStyle().Background(surfaceBg).Foreground(theme.Text).Bold(true).Render(" "+cleanName)+
				lipgloss.NewStyle().Background(surfaceBg).Foreground(theme.Muted).Render(dur),
		)
		if code := extractTraceSnippet(tr); code != "" {
			codeBgStyle := lipgloss.NewStyle().Background(surfaceBg).Foreground(theme.CodeText.GetForeground())
			maxLines := 10
			codeLines := strings.Split(code, "\n")
			for li, cl := range codeLines {
				if li >= maxLines {
					itemLines = append(itemLines, lipgloss.NewStyle().Background(surfaceBg).Foreground(theme.Muted).Render(fmt.Sprintf("  +%d more lines", len(codeLines)-maxLines)))
					break
				}
				itemLines = append(itemLines, codeBgStyle.Render("  "+truncateStr(strings.ReplaceAll(cl, "\t", "  "), maxInt(16, innerW-4))))
			}
		}
		if out := formatCleanToolOutput(tr.Output); out != "" {
			outBgStyle := lipgloss.NewStyle().Background(surfaceBg).Foreground(theme.Muted)
			itemLines = append(itemLines, outBgStyle.Render("  ↳ "+singleLine(out, maxInt(16, innerW-6))))
		}
		card := lipgloss.NewStyle().
			Background(surfaceBg).
			Width(innerW).
			Padding(0, 1).
			Render(strings.Join(itemLines, "\n"))
		cardLines := strings.Split(card, "\n")
		for li, cl := range cardLines {
			rail := theme.RenderVerticalRailGlyph(li, len(cardLines), 0, running, tr.IsError)
			cardLines[li] = "  " + rail + cl
		}
		blocks = append(blocks, strings.Join(cardLines, "\n"))
	}
	return strings.Join(blocks, "\n")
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

func isInternalHousekeepingTool(name string) bool {
	s := strings.ToLower(strings.TrimSpace(cleanToolDisplayName(name)))
	for _, pfx := range []string{"run ", "call "} {
		s = strings.TrimPrefix(s, pfx)
	}
	s = strings.TrimSpace(s)
	switch s {
	case "update_steps", "update steps", "task_boundary", "task boundary", "notify_user", "notify user":
		return true
	default:
		return false
	}
}

func filterVisibleToolTraces(traces []engine.ToolTrace) []engine.ToolTrace {
	if len(traces) == 0 {
		return nil
	}
	out := make([]engine.ToolTrace, 0, len(traces))
	for _, tr := range traces {
		if isInternalHousekeepingTool(tr.Name) {
			continue
		}
		out = append(out, tr)
	}
	return out
}

func renderLocalWritesSummary(theme Theme, writes []LocalWriteSummary, width int, expanded bool, hovered bool) string {
	if len(writes) == 0 {
		return ""
	}
	// Aggregate repeated writes to the same path while preserving first-seen order.
	type agg struct {
		path    string
		added   int
		removed int
	}
	var ordered []agg
	idxByPath := make(map[string]int, len(writes))
	totalAdded := 0
	totalRemoved := 0
	for _, w := range writes {
		totalAdded += w.Added
		totalRemoved += w.Removed
		if i, ok := idxByPath[w.Path]; ok {
			ordered[i].added += w.Added
			ordered[i].removed += w.Removed
			continue
		}
		idxByPath[w.Path] = len(ordered)
		ordered = append(ordered, agg{path: w.Path, added: w.Added, removed: w.Removed})
	}
	var summary string
	if len(ordered) == 1 {
		summary = fmt.Sprintf("Wrote %s (+%d -%d)", ordered[0].path, totalAdded, totalRemoved)
	} else {
		summary = fmt.Sprintf("Wrote %d files (+%d -%d)", len(ordered), totalAdded, totalRemoved)
	}
	hoverStyle := lipgloss.NewStyle().Foreground(theme.HoverColor()).Bold(true)
	header := "  " + theme.BadgeOK.Render("✓") + " " + theme.MetaText.Render(truncateStr(summary, maxInt(20, width-8)))
	if hovered {
		header = "  " + hoverStyle.Render("✓ "+truncateStr(summary, maxInt(20, width-8)))
	}
	if !expanded || len(ordered) <= 1 {
		return header
	}
	var lines []string
	lines = append(lines, header)
	rail := theme.BadgeOK.Render("▎")
	for _, a := range ordered {
		entry := fmt.Sprintf("%s (+%d -%d)", a.path, a.added, a.removed)
		lines = append(lines, "  "+rail+" "+theme.MetaText.Render(truncateStr(entry, maxInt(20, width-10))))
	}
	return strings.Join(lines, "\n")
}

func stripMCPToolLabelPrefix(name string) string {
	s := strings.TrimSpace(name)
	for {
		lower := strings.ToLower(s)
		switch {
		case strings.HasPrefix(lower, "mcp tool:"):
			s = strings.TrimSpace(s[len("mcp tool:"):])
		case strings.HasPrefix(lower, "mcp tool "):
			s = strings.TrimSpace(s[len("mcp tool "):])
		default:
			return s
		}
	}
}

func cleanToolDisplayName(name string) string {
	s := stripMCPToolLabelPrefix(name)
	for _, pref := range []string{"mcp__pantheon-codemode__", "mcp__pantheon_codemode__", "pantheon-codemode__", "mcp__pantheon__", "mcp__"} {
		if strings.HasPrefix(s, pref) {
			s = strings.TrimPrefix(s, pref)
			break
		}
	}
	if s == "" {
		return "tool"
	}
	return s
}

func extractTraceSnippet(tr engine.ToolTrace) string {
	raw := strings.TrimSpace(string(tr.Arguments))
	if raw == "" || raw == "null" || raw == "{}" || raw == "[]" {
		return ""
	}
	// Unwrap both direct arguments and ACP/MCP envelope wrappers:
	// {"Arguments": {"code": "..."}, "ServerName": "pantheon-codemode", "ToolName": "execute_code"}
	var generic map[string]any
	if err := json.Unmarshal(tr.Arguments, &generic); err == nil && len(generic) > 0 {
		inner := generic
		for _, wrapKey := range []string{"Arguments", "arguments", "args", "input"} {
			if sub, ok := generic[wrapKey]; ok {
				switch v := sub.(type) {
				case map[string]any:
					inner = v
				case string:
					var parsed map[string]any
					if json.Unmarshal([]byte(v), &parsed) == nil && len(parsed) > 0 {
						inner = parsed
					}
				}
				break
			}
		}
		if code, ok := inner["code"].(string); ok && strings.TrimSpace(code) != "" {
			return unescapeCodeSnippet(code)
		}
		if q, ok := inner["query"].(string); ok && strings.TrimSpace(q) != "" {
			return strings.TrimSpace(q)
		}
		if cmd, ok := inner["command"].(string); ok && strings.TrimSpace(cmd) != "" {
			return strings.TrimSpace(cmd)
		}
		// Render concise key=value pairs without raw outer wrapper noise.
		var parts []string
		for k, v := range inner {
			kl := strings.ToLower(k)
			if kl == "servername" || kl == "server_name" || kl == "toolname" || kl == "tool_name" {
				continue
			}
			valStr := strings.TrimSpace(fmt.Sprint(v))
			if valStr == "" || valStr == "<nil>" {
				continue
			}
			parts = append(parts, fmt.Sprintf("%s=%s", k, truncateStr(singleLine(valStr, 80), 80)))
		}
		if len(parts) > 0 {
			return strings.Join(parts, "  ")
		}
		return ""
	}
	return unescapeCodeSnippet(raw)
}

func unescapeCodeSnippet(code string) string {
	s := strings.TrimSpace(code)
	if !strings.Contains(s, "\n") && strings.Contains(s, `\n`) {
		s = strings.ReplaceAll(s, `\r\n`, "\n")
		s = strings.ReplaceAll(s, `\n`, "\n")
		s = strings.ReplaceAll(s, `\t`, "  ")
	}
	return strings.TrimSpace(s)
}

func formatCleanToolOutput(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "null" || s == "{}" {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(s), &obj); err == nil {
		// MCP content envelope: {"content":[{"type":"text","text":"..."}]}
		if arr, ok := obj["content"].([]any); ok && len(arr) > 0 {
			var texts []string
			for _, elem := range arr {
				if m, ok := elem.(map[string]any); ok {
					if txt, ok := m["text"].(string); ok && strings.TrimSpace(txt) != "" {
						texts = append(texts, strings.TrimSpace(txt))
					}
				}
			}
			if len(texts) > 0 {
				return formatCleanToolOutput(strings.Join(texts, " "))
			}
		}
		for _, k := range []string{"error", "output", "result", "stdout", "summary", "text", "message"} {
			if v, ok := obj[k]; ok && v != nil {
				switch vt := v.(type) {
				case string:
					if strings.TrimSpace(vt) != "" {
						return strings.TrimSpace(vt)
					}
				default:
					if b, merr := json.Marshal(vt); merr == nil && string(b) != "null" && string(b) != `""` {
						return string(b)
					}
				}
			}
		}
	}
	return s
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
		parts = append(parts, fmt.Sprintf("%.1f t/s", tokSec))
	} else if approxTok > 0 && elapsed > 0.1 {
		parts = append(parts, fmt.Sprintf("%.1f t/s", float64(approxTok)/elapsed))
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
