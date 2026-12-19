package tui

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
)

// ChatItem represents one message, tool-trace turn, local command, or inline A/B comparison in Stream.
type ChatItem struct {
	ID, Role, WorkRole, Text, Thinking, Command, Cwd, TriageSummary string
	Model, RouteReason, QuotaWarning, Engine, ProjectID, Effort     string
	ErrCode, ErrDetail                                              string
	ThinkDurationMs, TTFTMs, DurationMs                             int64
	ExitCode, InputTokens, CachedTokens, OutputTokens               int
	ThinkTokens                                                     int
	CostUSD, TokensPerSec                                           float64
	Truncated, Fork, Streaming, ErrRetryable, Cancelled             bool
	CancelledAfter                                                  time.Duration
	Survived, Advice                                                string
	CreatedAt                                                       time.Time
	StartedAt                                                       time.Time
	RecalledClaims                                                  []string
	ToolTraces                                                      []engine.ToolTrace
	ToolStarts                                                      []time.Time
	LocalWrites                                                     []LocalWriteSummary
	Attachments                                                     []brain.Artifact
	Compare                                                         *CompareResult
	Dispatches                                                      []DispatchRef
	RunCard                                                         *RunCardView
}

// LineRange identifies a vertical line range [Start, End) in the rendered Stream viewport document.
type LineRange struct {
	Start, End, ItemIdx, ToolIdx int
	Kind, Ref                    string
}

// SlashCommand is one row of the grouped slash menu.
type SlashCommand struct {
	Cmd, Hint, Group, Arg, Key string
	Match                      []int
}

type streamCacheEntry struct {
	block     string
	lineCount int
	relZones  []LineRange
	isUser    bool
}

type streamItemCache struct {
	mu      sync.Mutex
	entries map[uint64]streamCacheEntry
}

func newStreamItemCache() *streamItemCache {
	return &streamItemCache{entries: make(map[uint64]streamCacheEntry, 64)}
}

func (c *streamItemCache) get(k uint64) (streamCacheEntry, bool) {
	c.mu.Lock()
	e, ok := c.entries[k]
	c.mu.Unlock()
	return e, ok
}

func (c *streamItemCache) put(k uint64, e streamCacheEntry) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[uint64]streamCacheEntry, 64)
	} else if len(c.entries) >= 512 {
		clear(c.entries)
	}
	c.entries[k] = e
	c.mu.Unlock()
}

func hashStrs(h hash.Hash64, vals ...string) {
	var lb [4]byte
	for _, s := range vals {
		binary.LittleEndian.PutUint32(lb[:], uint32(len(s)))
		_, _ = h.Write(lb[:])
		if s != "" {
			_, _ = h.Write([]byte(s))
		}
	}
}

func hashNums(h hash.Hash64, vals ...int64) {
	var b [8]byte
	for _, v := range vals {
		binary.LittleEndian.PutUint64(b[:], uint64(v))
		_, _ = h.Write(b[:])
	}
}

func b2i(b bool) int64 { return pick(b, int64(1), int64(0)) }

var (
	rlmCallRe    = regexp.MustCompile(`llm\.(query|map)\s*\(`)
	localReadRe  = regexp.MustCompile(`local\.readFile\(\s*["']([^"']+)["']`)
	localListRe  = regexp.MustCompile(`local\.listDir\(\s*["']([^"']*)["']`)
	localWriteRe = regexp.MustCompile(`local\.writeFile\(\s*["']([^"']+)["']`)
	localExecRe  = regexp.MustCompile(`local\.exec\(\s*["']([^"']+)["']`)
)

func lookupBoolOverride(m map[int]bool, idx int, def bool) bool {
	if v, ok := m[idx]; ok {
		return v
	}
	return def
}

func hoverOrNormal(theme Theme, hovered bool, hoverPlain, normal string) string {
	return "  " + pick(hovered, theme.HoverBold.Render(hoverPlain), normal)
}

func matchesToolName(name, snake, spaced string) bool {
	return name == snake || name == spaced || strings.HasSuffix(name, "__"+snake) || strings.HasSuffix(name, ": "+snake) || strings.HasSuffix(name, "/"+snake)
}

func humanizeToolLabel(tr engine.ToolTrace, done bool) string {
	stripped := stripMCPToolLabelPrefix(tr.Name)
	name, code := strings.ToLower(stripped), extractTraceSnippet(tr)
	for _, r := range []struct {
		needle, act, fin string
		re               *regexp.Regexp
		fallback         string
		trunc            int
	}{
		{"local.batchWrite", "Writing local files", "Wrote local files", nil, "", 0},
		{"local.batchRead", "Reading local files", "Read local files", nil, "", 0},
		{"local.readFile", "Reading local", "Read local", localReadRe, "file", 0},
		{"local.listDir", "Listing local", "Listed local", localListRe, "workspace", 0},
		{"local.writeFile", "Updating local", "Updated local", localWriteRe, "file", 0},
		{"local.exec", "Running local:", "Ran local:", localExecRe, "command", 44},
		{"webFetch", "Fetching web page", "Fetched web page", nil, "", 0},
		{"web.fetch", "Fetching web page", "Fetched web page", nil, "", 0},
		{"webSearch", "Searching the web", "Searched the web", nil, "", 0},
		{"web.search", "Searching the web", "Searched the web", nil, "", 0},
		{"mcp.", "Checking cluster via Code Mode", "Checked cluster via Code Mode", nil, "", 0},
		{"llm.map", "Running parallel sub-queries", "Completed parallel sub-queries", nil, "", 0},
		{"llm.query", "Running sub-query", "Completed sub-query", nil, "", 0},
	} {
		if strings.Contains(code, r.needle) {
			verb := pick(done, r.fin, r.act)
			if r.re == nil {
				return verb
			}
			if m := r.re.FindStringSubmatch(code); len(m) > 1 && m[1] != "" {
				return verb + " " + pick(r.trunc > 0, clipText(m[1], r.trunc), m[1])
			}
			return verb + " " + r.fallback
		}
	}
	if matchesToolName(name, "discover_apis", "discover apis") {
		return pick(done, "Discovered available tools", "Discovering tools")
	}
	if stripped != "" && !matchesToolName(name, "execute_code", "execute code") {
		clean := stripped
		if idx := strings.LastIndex(clean, "__"); idx >= 0 && idx+2 < len(clean) {
			clean = clean[idx+2:]
		}
		if clean = strings.TrimSpace(strings.ReplaceAll(clean, "_", " ")); clean != "" {
			return clean
		}
	}
	return pick(done, "Completed Code Mode script", "Running Code Mode script")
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
	width = max(12, width)
	var out []string
	for rl := range strings.SplitSeq(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", ""), "\n") {
		if strings.TrimSpace(rl) == "" {
			out = append(out, "")
			continue
		}
		cur := ""
		for _, w := range strings.Fields(rl) {
			for wRunes := []rune(w); len(wRunes) > width; w = string(wRunes) {
				if cur != "" {
					out, cur = append(out, cur), ""
				}
				out, wRunes = append(out, string(wRunes[:width])), wRunes[width:]
			}
			if cur == "" {
				cur = w
			} else if lipgloss.Width(cur)+1+lipgloss.Width(w) <= width {
				cur += " " + w
			} else {
				out, cur = append(out, cur), w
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

func renderLocalCmdBlock(theme Theme, it ChatItem, spinnerView string, width int, expanded, hoveredHeader, hoveredExpand bool) (string, int) {
	head := theme.BadgeCmd.Render("! ") + pick(hoveredHeader, theme.HoverBold, theme.AsstLabel).Render(defaultIfEmpty(it.Command, it.Text))
	if it.Streaming {
		elapsed := pick(!it.StartedAt.IsZero(), fmt.Sprintf("  %.1fs", time.Since(it.StartedAt).Seconds()), "")
		return head + "\n" + theme.MetaText.Render("  "+spinnerView+" running locally"+elapsed), -1
	}
	statusBadge := pick(it.ExitCode == 0, theme.BadgeOK.Render("exit 0"), theme.BadgeErr.Render(fmt.Sprintf("exit %d", it.ExitCode)))
	triage := pick(it.ExitCode != 0 && strings.TrimSpace(it.TriageSummary) != "", "  "+theme.BadgeWarn.Render(clipText(strings.TrimSpace(it.TriageSummary), max(20, width/2))), "")
	headerLine := head + "  " + statusBadge + theme.MetaText.Render(formatDurTag(it.DurationMs)) + triage
	var outLines []string
	if trimmed := strings.TrimRight(it.Text, "\n"); trimmed != "" {
		outLines = strings.Split(trimmed, "\n")
	}
	if !expanded && len(outLines) > 6 {
		renderedBody := theme.ToolBar.Width(max(20, width)).Render(strings.Join(outLines[:4], "\n") + "\n" + pick(hoveredExpand, theme.HoverBold, theme.MetaText).Render(fmt.Sprintf("▸ %d more lines", len(outLines)-4)))
		return headerLine + "\n" + renderedBody, 1 + strings.Count(renderedBody, "\n")
	}
	if len(outLines) == 0 {
		return headerLine + theme.MetaText.Render("  (no output)"), -1
	}
	body := strings.Join(outLines, "\n") + pick(it.Truncated, "\n"+theme.MetaText.Render("(output truncated at 32 KiB)"), "")
	return headerLine + "\n" + theme.ToolBar.Width(max(20, width)).Render(body), -1
}

// renderToolTraceCards renders the unfolded tool trace of a finished turn. Each call is one
// line: state glyph, tool name, what it was given and how long it took. The result follows on
// one ↳ line, the failure reason for a failed call. Code Mode calls keep a short code preview.
func renderToolTraceCards(theme Theme, traces []engine.ToolTrace, width int) string {
	var lines []string
	for _, tr := range traces {
		lines = append(lines, renderToolCallLines(theme, tr, width)...)
	}
	return strings.Join(lines, "\n")
}

// renderToolCallLines renders one call as its head line and result line. On a narrow row the
// target gives way first, so the outcome and duration survive.
func renderToolCallLines(theme Theme, tr engine.ToolTrace, width int) []string {
	innerW := max(20, width-2)
	running := strings.TrimSpace(tr.Output) == "" && tr.DurationMs == 0
	glyph := pick(tr.IsError, theme.BadgeErr.Render("✕"), pick(running, theme.BadgeInfo.Render("◜"), theme.BadgeOK.Render("✓")))
	name := cleanToolDisplayName(tr.Name)
	snippet := extractTraceSnippet(tr)
	codeLines := []string(nil)
	target := ""
	if strings.Contains(snippet, "\n") || matchesToolName(strings.ToLower(name), "execute_code", "execute code") {
		codeLines = strings.Split(snippet, "\n")
	} else {
		target = toolTargetText(snippet)
	}
	dur := pick(tr.DurationMs > 0, formatHumanDuration(tr.DurationMs), "")
	targetW := max(0, innerW-2-ansi.StringWidth(name)-2-ansi.StringWidth(dur)-2)
	head := " " + glyph + " " + theme.TextStyle.Render(name)
	if target != "" && targetW >= 6 {
		head += "  " + theme.MetaText.Render(clipText(target, targetW))
	}
	out := []string{rowWithRight(head, theme.MetaText.Render(dur), innerW)}
	for i, cl := range codeLines {
		if i == 6 {
			out = append(out, "     "+theme.MetaText.Render(fmt.Sprintf("+%d more lines", len(codeLines)-6)))
			break
		}
		out = append(out, "     "+theme.ToolBgCode.Render(clipText(strings.ReplaceAll(cl, "\t", "  "), max(16, innerW-6))))
	}
	result := formatCleanToolOutput(tr.Output)
	if tr.IsError {
		result = toolFailureReason(result)
	}
	if result != "" && result != "done" {
		st := pick(tr.IsError, theme.BadgeErr, theme.MetaText)
		out = append(out, "   "+theme.MetaText.Render("↳ ")+st.Render(singleLine(result, max(16, innerW-6))))
	}
	return out
}

// toolTargetText shows what a call was given. A single key=value argument shows as its value.
func toolTargetText(snippet string) string {
	s := strings.TrimSpace(snippet)
	if k, v, ok := strings.Cut(s, "="); ok && !strings.Contains(v, "  ") && !strings.ContainsAny(k, " /") {
		return v
	}
	return singleLine(s, 200)
}

var failureLineRe = regexp.MustCompile(`(?i)(\.\w+:\d+:|error|panic|denied|not found|no such|exit status|refused|timeout)`)

// toolFailureReason picks the line of a failed call that says why it failed, falling back to the
// last line with text.
func toolFailureReason(out string) string {
	var last string
	for _, ln := range strings.Split(out, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || ln == "FAIL" || strings.HasPrefix(ln, "--- FAIL") || strings.HasPrefix(ln, "FAIL\t") {
			continue
		}
		if failureLineRe.MatchString(ln) {
			return ln
		}
		last = ln
	}
	return last
}

func renderCompareColumn(theme Theme, tag string, side CompareSide, width int) string {
	meta := fmt.Sprintf("[%s] %s  %dms  %d tok", tag, side.Model, side.DurationMs, side.Tokens) + pick(side.CostUSD > 0, fmt.Sprintf("  $%.4f", side.CostUSD), "")
	body := pick(side.Error != "", theme.BadgeErr.Render("error: "+side.Error), RenderMarkdown(side.Text, max(20, width-4)))
	return theme.ToolBar.Width(width).Render(theme.AsstLabel.Render(meta) + "\n" + body)
}

func isInternalHousekeepingTool(name string) bool {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(cleanToolDisplayName(name))), "run "), "call "))
	return slices.Contains([]string{"update_steps", "update steps", "task_boundary", "task boundary", "notify_user", "notify user"}, s)
}

func filterVisibleToolTraces(traces []engine.ToolTrace) []engine.ToolTrace {
	return slices.DeleteFunc(slices.Clone(traces), func(tr engine.ToolTrace) bool { return isInternalHousekeepingTool(tr.Name) })
}

func renderLocalWritesSummary(theme Theme, writes []LocalWriteSummary, width int, expanded, hovered bool) string {
	if len(writes) == 0 {
		return ""
	}
	var ordered []LocalWriteSummary
	idxByPath, totalAdded, totalRemoved := make(map[string]int, len(writes)), 0, 0
	for _, w := range writes {
		totalAdded, totalRemoved = totalAdded+w.Added, totalRemoved+w.Removed
		if i, ok := idxByPath[w.Path]; ok {
			ordered[i].Added, ordered[i].Removed = ordered[i].Added+w.Added, ordered[i].Removed+w.Removed
			continue
		}
		idxByPath[w.Path] = len(ordered)
		ordered = append(ordered, w)
	}
	summary := pick(len(ordered) == 1, fmt.Sprintf("Wrote %s (+%d -%d)", ordered[0].Path, totalAdded, totalRemoved), fmt.Sprintf("Wrote %d files (+%d -%d)", len(ordered), totalAdded, totalRemoved))
	trunc := clipText(summary, max(20, width-8))
	header := hoverOrNormal(theme, hovered, "✓ "+trunc, theme.BadgeOK.Render("✓")+" "+theme.MetaText.Render(trunc))
	if !expanded || len(ordered) <= 1 {
		return header
	}
	lines, rail := []string{header}, theme.BadgeOK.Render("▎")
	for _, a := range ordered {
		lines = append(lines, "  "+rail+" "+theme.MetaText.Render(clipText(fmt.Sprintf("%s (+%d -%d)", a.Path, a.Added, a.Removed), max(20, width-10))))
	}
	return strings.Join(lines, "\n")
}

func stripMCPToolLabelPrefix(name string) string {
	s := strings.TrimSpace(name)
	for strings.HasPrefix(strings.ToLower(s), "mcp tool:") || strings.HasPrefix(strings.ToLower(s), "mcp tool ") {
		s = strings.TrimSpace(s[9:])
	}
	return s
}

func cleanToolDisplayName(name string) string {
	s := stripMCPToolLabelPrefix(name)
	for _, pref := range []string{"mcp__pantheon-codemode__", "mcp__pantheon_codemode__", "pantheon-codemode__", "mcp__pantheon__", "mcp__"} {
		if trimmed, ok := strings.CutPrefix(s, pref); ok {
			s = trimmed
			break
		}
	}
	return defaultIfEmpty(s, "tool")
}

func extractTraceSnippet(tr engine.ToolTrace) string {
	raw := strings.TrimSpace(string(tr.Arguments))
	if raw == "" || raw == "null" || raw == "{}" || raw == "[]" {
		return ""
	}
	var inner map[string]any
	if json.Unmarshal(tr.Arguments, &inner) != nil || len(inner) == 0 {
		return unescapeCodeSnippet(raw)
	}
	for _, wrapKey := range []string{"Arguments", "arguments", "args", "input"} {
		if sub, ok := inner[wrapKey]; ok {
			if m, ok := sub.(map[string]any); ok {
				inner = m
			} else if s, ok := sub.(string); ok {
				var parsed map[string]any
				if json.Unmarshal([]byte(s), &parsed) == nil && len(parsed) > 0 {
					inner = parsed
				}
			}
			break
		}
	}
	if code, ok := inner["code"].(string); ok && strings.TrimSpace(code) != "" {
		return unescapeCodeSnippet(code)
	}
	for _, k := range []string{"query", "command"} {
		if v, ok := inner[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	var parts []string
	for k, v := range inner {
		if slices.Contains([]string{"servername", "server_name", "toolname", "tool_name"}, strings.ToLower(k)) {
			continue
		}
		if valStr := strings.TrimSpace(fmt.Sprint(v)); valStr != "" && valStr != "<nil>" {
			parts = append(parts, fmt.Sprintf("%s=%s", k, clipText(singleLine(valStr, 80), 80)))
		}
	}
	return strings.Join(parts, "  ")
}

func unescapeCodeSnippet(code string) string {
	s := strings.TrimSpace(code)
	if !strings.Contains(s, "\n") && strings.Contains(s, `\n`) {
		s = strings.NewReplacer(`\r\n`, "\n", `\n`, "\n", `\t`, "  ").Replace(s)
	}
	return strings.TrimSpace(s)
}

func formatCleanToolOutput(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "null" || s == "{}" {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal([]byte(s), &obj) != nil {
		return s
	}
	if arr, ok := obj["content"].([]any); ok && len(arr) > 0 {
		var texts []string
		for _, elem := range arr {
			if m, ok := elem.(map[string]any); ok {
				if txt, ok := m["text"].(string); ok {
					texts = appendNonEmpty(texts, strings.TrimSpace(txt))
				}
			}
		}
		if len(texts) > 0 {
			return formatCleanToolOutput(strings.Join(texts, " "))
		}
	}
	for _, k := range []string{"error", "output", "result", "stdout", "summary", "text", "message"} {
		if v := obj[k]; v != nil {
			if vs, ok := v.(string); ok {
				if vs = strings.TrimSpace(vs); vs != "" {
					return vs
				}
			} else if b, merr := json.Marshal(v); merr == nil && string(b) != "null" && string(b) != `""` {
				return string(b)
			}
		}
	}
	return s
}

const (
	maxSaneTokPerSec = 500.0
	minGenSeconds    = 0.05
)

// SanitizeTokPerSec rejects invalid, non-positive, or absurdly high (>500 t/s) throughput values.
func SanitizeTokPerSec(rate float64) float64 {
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate <= 0 || rate > maxSaneTokPerSec {
		return 0
	}
	return rate
}

// ComputeOutputTokPerSec calculates output tokens/sec strictly from output_tokens / generation_seconds
// with bounds (output_tokens > 0, genSec >= 0.05, rate <= 500), ignoring cached and input tokens.
func ComputeOutputTokPerSec(outputTokens int, durationMs, ttftMs int64) float64 {
	if outputTokens <= 0 || durationMs <= 0 {
		return 0
	}
	genMs := durationMs
	if ttftMs > 0 && durationMs > ttftMs {
		genMs = durationMs - ttftMs
	}
	genSec := float64(genMs) / 1000.0
	if genSec < minGenSeconds {
		return 0
	}
	return SanitizeTokPerSec(float64(outputTokens) / genSec)
}

// ComputeTurnTokPerSec derives a safe output token rate for a completed turn, preferring
// output_tokens / generation_seconds over raw reported rates that may include cached/input tokens.
func ComputeTurnTokPerSec(outputTokens, inputTokens, cachedTokens int, durationMs, ttftMs int64, reported float64) float64 {
	if outputTokens <= 0 {
		if inputTokens > 0 || cachedTokens > 0 || durationMs > 0 {
			return 0
		}
		return SanitizeTokPerSec(reported)
	}
	if durationMs > 0 {
		return ComputeOutputTokPerSec(outputTokens, durationMs, ttftMs)
	}
	return SanitizeTokPerSec(reported)
}

func FormatLiveSpeed(start time.Time, ttftMs int64, tokSec float64, approxTok int) string {
	elapsed := time.Since(start).Seconds()
	genSec := elapsed
	if ttftMs > 0 {
		if ttftSec := float64(ttftMs) / 1000.0; elapsed > ttftSec {
			genSec = elapsed - ttftSec
		}
	}
	rateVal := SanitizeTokPerSec(tokSec)
	if rateVal == 0 && approxTok > 0 && genSec >= minGenSeconds {
		rateVal = SanitizeTokPerSec(float64(approxTok) / genSec)
	}
	rate := pick(rateVal > 0, fmt.Sprintf("%.1f t/s", rateVal), "")
	return strings.Join(appendNonEmpty(nil, rate, pick(ttftMs > 0, fmt.Sprintf("%.2fs TTFT", float64(ttftMs)/1000.0), ""), fmt.Sprintf("%.1fs", elapsed)), "  ")
}

func singleLine(s string, maxLen int) string {
	return clipText(strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ")), maxLen)
}
