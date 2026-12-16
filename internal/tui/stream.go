package tui

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash"
	"hash/fnv"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/engine"
)

// ChatItem represents one message, tool-trace turn, local command, or inline A/B comparison in Stream.
type ChatItem struct {
	ID, Role, WorkRole, Text, Thinking, Command, Cwd, TriageSummary string
	Model, RouteReason, QuotaWarning, Engine, ProjectID             string
	ErrCode, ErrDetail                                              string
	ThinkDurationMs, TTFTMs, DurationMs                             int64
	ExitCode, InputTokens, CachedTokens, OutputTokens               int
	CostUSD, TokensPerSec                                           float64
	Truncated, Fork, Streaming, ErrRetryable                        bool
	StartedAt                                                       time.Time
	RecalledClaims                                                  []string
	ToolTraces                                                      []engine.ToolTrace
	ToolStarts                                                      []time.Time
	LocalWrites                                                     []LocalWriteSummary
	Attachments                                                     []brain.Artifact
	Compare                                                         *CompareResult
}

// LineRange identifies a vertical line range [Start, End) in the rendered Stream viewport document.
type LineRange struct {
	Start, End, ItemIdx, ToolIdx int
	Kind                         string
}

type SlashCommand struct{ Cmd, Hint string }

type StreamRenderOptions struct {
	Width                                             int
	DefaultExpanded                                   bool
	ExpandedTools, ExpandedThinking, ExpandedMemories map[int]bool
	ExpandedLiveTools                                 map[string]bool
	SpinnerView, LiveStats, Project                   string
	BaseURL, PinnedDir, HoveredTarget                 string
	Keys                                              config.KeyMap
	Cache                                             *streamItemCache
	KittyCache                                        *kittyImgCache
	InlineImagesEnabled                               bool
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

func itemCacheKey(it ChatItem, docW int, light bool, baseURL, pinnedDir, toggleOutKey string, flags uint16, opts StreamRenderOptions) uint64 {
	h := fnv.New64a()
	hashNums(h, int64(docW), b2i(light), int64(flags), it.ThinkDurationMs, int64(it.ExitCode), it.DurationMs,
		b2i(it.Truncated), b2i(it.Fork), b2i(it.ErrRetryable),
		int64(len(it.RecalledClaims)), int64(len(it.ToolTraces)), int64(len(it.LocalWrites)), int64(len(it.Attachments)))
	hashStrs(h, baseURL, pinnedDir, toggleOutKey, it.Role, it.WorkRole, it.Text, it.Thinking, it.Command,
		it.Cwd, it.TriageSummary, it.Model, it.RouteReason, it.QuotaWarning, it.ProjectID, it.ErrCode, it.ErrDetail)
	hashStrs(h, it.RecalledClaims...)
	for _, tr := range it.ToolTraces {
		hashStrs(h, tr.Name, tr.Output)
		_, _ = h.Write(tr.Arguments)
		hashNums(h, tr.DurationMs, b2i(tr.IsError))
	}
	for _, w := range it.LocalWrites {
		hashStrs(h, w.Path)
		hashNums(h, int64(w.Added), int64(w.Removed))
	}
	imgCols := 0
	if opts.InlineImagesEnabled && opts.KittyCache != nil && len(it.Attachments) > 0 {
		imgCols = inlineImageMaxCols(docW)
	}
	for _, a := range it.Attachments {
		hashStrs(h, a.ID, a.Filename, a.DownloadURL)
		hashNums(h, a.SizeBytes)
		if imgCols > 0 && IsImageArtifact(a) {
			if ent, ok := opts.KittyCache.Get(kittyImgCacheKey{artifactID: a.ID, maxCols: imgCols}); ok {
				hashNums(h, 1, int64(ent.cols), int64(ent.rows), int64(ent.origW), int64(ent.origH))
			}
		}
	}
	if it.Compare != nil {
		hashStrs(h, it.Compare.Prompt, it.Compare.A.Model, it.Compare.A.Text, it.Compare.A.Error, it.Compare.B.Model, it.Compare.B.Text, it.Compare.B.Error)
		hashNums(h, it.Compare.A.DurationMs, int64(it.Compare.A.Tokens), it.Compare.B.DurationMs, int64(it.Compare.B.Tokens))
	}
	return h.Sum64()
}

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

// RenderStreamDocument renders the canonical Stream document with per-item caching for completed turns.
func RenderStreamDocument(theme Theme, items []ChatItem, opts StreamRenderOptions) (string, []LineRange, []int) {
	kb, docW := opts.Keys.Merge(), max(30, opts.Width-2)
	if len(items) == 0 {
		return RenderEmptyCanvasEmblem(theme, docW, 24, 0, opts.Project, 0, false, kb), nil, nil
	}
	blocks, lineCursor, prevAsstModel, prevAsstRole := make([]string, 0, len(items)), 0, "", ""
	var toolZones []LineRange
	var turnLines []int

	for idx, it := range items {
		if idx > 0 {
			lineCursor++
		}
		var modelChanged, roleChanged bool
		if it.Role == "assistant" {
			wRole := defaultIfEmpty(it.WorkRole, "chat")
			modelChanged = prevAsstModel != "" && it.Model != "" && it.Model != prevAsstModel
			roleChanged = prevAsstRole != "" && wRole != prevAsstRole
			if it.Model != "" {
				prevAsstModel = it.Model
			}
			prevAsstRole = wRole
		}
		itemExp := lookupBoolOverride(opts.ExpandedTools, idx, opts.DefaultExpanded)
		memExp := lookupBoolOverride(opts.ExpandedMemories, idx, opts.DefaultExpanded)
		thinkExpOverride, hasThinkOverride := opts.ExpandedThinking[idx]

		var hoverMask uint8
		if ht := opts.HoveredTarget; strings.HasPrefix(ht, "stream:") {
			for bit, pfx := range []string{"memories", "thinking", "tools", "tools_expand", "error"} {
				if ht == fmt.Sprintf("stream:%s:%d", pfx, idx) {
					hoverMask |= 1 << bit
					break
				}
			}
		}

		var entry streamCacheEntry
		var ok bool
		var cKey uint64
		cacheable := opts.Cache != nil && !it.Streaming
		if cacheable {
			flags := uint16(hoverMask) | uint16(b2i(modelChanged))<<5 | uint16(b2i(roleChanged))<<6 |
				uint16(b2i(itemExp))<<7 | uint16(b2i(memExp))<<8 | uint16(b2i(hasThinkOverride))<<9
			if (hasThinkOverride && thinkExpOverride) || (!hasThinkOverride && opts.DefaultExpanded) {
				flags |= 1 << 10
			}
			cKey = itemCacheKey(it, docW, theme.Light, opts.BaseURL, opts.PinnedDir, kb.ToggleOut, flags, opts)
			entry, ok = opts.Cache.get(cKey)
		}
		if !ok {
			entry = renderSingleChatItem(theme, it, idx, docW, opts, kb, modelChanged, roleChanged, itemExp, memExp, hasThinkOverride, thinkExpOverride, hoverMask)
			if cacheable {
				opts.Cache.put(cKey, entry)
			}
		}
		if entry.lineCount == 0 {
			if idx > 0 {
				lineCursor--
			}
			continue
		}
		if entry.isUser {
			turnLines = append(turnLines, lineCursor)
		}
		for _, rz := range entry.relZones {
			toolZones = append(toolZones, LineRange{lineCursor + rz.Start, lineCursor + rz.End, idx, rz.ToolIdx, rz.Kind})
		}
		blocks = append(blocks, entry.block)
		lineCursor += entry.lineCount
	}
	return strings.Join(blocks, "\n\n"), toolZones, turnLines
}

func makeCacheEntry(blk string, zones []LineRange, isUser bool) streamCacheEntry {
	return streamCacheEntry{blk, strings.Count(blk, "\n") + 1, zones, isUser}
}

func renderSingleChatItem(
	theme Theme, it ChatItem, idx, docW int, opts StreamRenderOptions, kb config.KeyMap,
	modelChanged, roleChanged, itemExp, memExp, hasThinkOverride, thinkExpOverride bool, hoverMask uint8,
) streamCacheEntry {
	switch it.Role {
	case "user":
		blk := renderUserBand(theme, it, docW, opts.BaseURL)
		if imgBlk := renderAttachmentImages(theme, it.Attachments, docW, opts.InlineImagesEnabled, opts.KittyCache); imgBlk != "" {
			blk += "\n" + indentBlock(imgBlk, "  ")
		}
		return makeCacheEntry(blk, nil, true)
	case "assistant":
		wRole := defaultIfEmpty(it.WorkRole, "chat")
		isFailover := it.RouteReason != "" && !strings.HasPrefix(it.RouteReason, "pinned") && it.RouteReason != "explicit" && it.RouteReason != "project pinned"
		var parts []string
		var relZones []LineRange
		subLine := 0
		appendPart := func(s string, blankBefore bool, zoneKind string) {
			if blankBefore && len(parts) > 0 {
				parts, subLine = append(parts, ""), subLine+1
			}
			if zoneKind != "" {
				relZones = append(relZones, LineRange{subLine, subLine + 1, 0, -1, zoneKind})
			}
			parts = append(parts, s)
			subLine += strings.Count(s, "\n") + 1
		}
		var metaBadges []string
		if (it.Model != "" || wRole != "chat") && (wRole != "chat" || isFailover || modelChanged || roleChanged) {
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
		contentW := max(20, docW-4)
		if len(it.RecalledClaims) > 0 {
			appendPart(renderRecalledMemoriesBlock(theme, it.RecalledClaims, contentW, memExp, hoverMask&(1<<0) != 0), false, "memories")
		}
		if strings.TrimSpace(it.Thinking) != "" {
			inThinking := it.Streaming && strings.TrimSpace(it.Text) == "" && len(it.ToolTraces) == 0
			concise := !inThinking && len(wrapPlainLines(strings.TrimSpace(it.Thinking), contentW)) <= 6
			thinkExp := pick(hasThinkOverride, thinkExpOverride, opts.DefaultExpanded || concise)
			elapsed := ""
			if inThinking {
				if !it.StartedAt.IsZero() {
					elapsed = fmt.Sprintf("  %.1fs", time.Since(it.StartedAt).Seconds())
				} else if s := strings.TrimSpace(opts.LiveStats); s != "" {
					elapsed = "  " + s
				}
			}
			appendPart(renderThinkingBlock(theme, it.Thinking, inThinking, elapsed, it.ThinkDurationMs, opts.SpinnerView, contentW, thinkExp, hoverMask&(1<<1) != 0), false, pick(concise && thinkExp, "", "thinking"))
		}
		visibleTraces := filterVisibleToolTraces(it.ToolTraces)
		if len(visibleTraces) > 0 {
			if it.Streaming {
				tb, rowOffsets := renderLiveToolStepTree(theme, visibleTraces, it.ToolStarts, opts.SpinnerView, contentW, itemExp, idx, opts.ExpandedLiveTools, opts.HoveredTarget)
				for ti, off := range rowOffsets {
					relZones = append(relZones, LineRange{subLine + off, subLine + off + 1, 0, ti, "live_tool"})
				}
				parts, subLine = append(parts, tb), subLine+strings.Count(tb, "\n")+1
			} else {
				appendPart(renderToolTracesWithHover(theme, visibleTraces, contentW, itemExp, hoverMask&(1<<2) != 0, kb), len(parts) > 0 && strings.TrimSpace(it.Thinking) != "", "tools")
			}
		}
		if len(it.LocalWrites) > 0 {
			appendPart(renderLocalWritesSummary(theme, it.LocalWrites, contentW, itemExp, hoverMask&(1<<2) != 0), false, pick(len(visibleTraces) == 0, "tools", ""))
		}
		if strings.TrimSpace(it.Text) != "" {
			var body string
			if it.Streaming {
				body = LinkifyStreamContent(strings.Join(wrapPlainLines(it.Text, max(24, docW-4)), "\n"), opts.BaseURL, opts.PinnedDir) + theme.BadgeInfo.Render(ghostCaretGlyph)
			} else {
				body = LinkifyStreamContent(RenderMarkdownWithTheme(it.Text, max(24, docW-4), theme.Light), opts.BaseURL, opts.PinnedDir)
			}
			appendPart(indentBlock(body, "  "), len(parts) > 0, "")
		}
		if imgBlk := renderAttachmentImages(theme, it.Attachments, docW, opts.InlineImagesEnabled, opts.KittyCache); imgBlk != "" {
			appendPart(indentBlock(imgBlk, "  "), len(parts) > 0, "")
		}
		if len(parts) == 0 {
			return streamCacheEntry{}
		}
		return makeCacheEntry(strings.Join(parts, "\n"), relZones, false)
	case "local_cmd":
		rawCmd, expandOffset := renderLocalCmdBlock(theme, it, opts.SpinnerView, max(20, docW-4), itemExp, hoverMask&(1<<2) != 0, hoverMask&(1<<3) != 0)
		zones := []LineRange{{0, 1, 0, -1, "tools"}}
		if expandOffset >= 0 {
			zones = append(zones, LineRange{expandOffset, expandOffset + 1, 0, -1, "tools_expand"})
		}
		return makeCacheEntry(indentBlock(LinkifyStreamContent(rawCmd, opts.BaseURL, opts.PinnedDir), "  "), zones, false)
	case "compare":
		if it.Compare == nil {
			return streamCacheEntry{}
		}
		cw := max(24, docW-4)
		hdr := theme.BadgeInfo.Render("A/B Compare") + "  " + theme.MetaText.Render(truncateStr(it.Compare.Prompt, cw-16))
		if cw >= 92 {
			colW := (cw - 4) / 2
			return makeCacheEntry(indentBlock(hdr+"\n"+lipgloss.JoinHorizontal(lipgloss.Top, renderCompareColumn(theme, "A", it.Compare.A, colW), "  ", renderCompareColumn(theme, "B", it.Compare.B, colW)), "  "), nil, false)
		}
		return makeCacheEntry(indentBlock(strings.Join([]string{hdr, renderCompareColumn(theme, "A", it.Compare.A, cw-2), renderCompareColumn(theme, "B", it.Compare.B, cw-2)}, "\n"), "  "), nil, false)
	case "error":
		blk, toggleOffset := renderErrorCallout(theme, it, max(24, docW-4), itemExp, hoverMask&(1<<4) != 0, kb)
		return makeCacheEntry(blk, pick(toggleOffset >= 0, []LineRange{{toggleOffset, toggleOffset + 1, 0, -1, "error"}}, nil), false)
	default:
		return makeCacheEntry(theme.MetaText.Render("  "+it.Text), nil, false)
	}
}

func renderErrorCallout(theme Theme, it ChatItem, width int, expanded, hovered bool, kb config.KeyMap) (string, int) {
	rail, summary := theme.BadgeErr.Render("▎"), defaultIfEmpty(it.Text, "Model request failed")
	var lines, hints []string
	for _, ln := range wrapPlainLines(summary, max(20, width-4)) {
		lines = append(lines, "  "+rail+" "+theme.BadgeErr.Render(ln))
	}
	if it.ErrRetryable {
		hints = append(hints, "Alt+R retry")
	}
	detail := strings.TrimSpace(it.ErrDetail)
	hasDetail, toggleOffset := detail != "" && detail != summary, -1
	if hasDetail {
		hints = append(hints, pick(expanded, "▾ details ("+defaultIfEmpty(displayKey(kb.Merge().ToggleOut), "Ctrl+O")+" to hide)", "▸ details (click or "+defaultIfEmpty(displayKey(kb.Merge().ToggleOut), "Ctrl+O")+")"))
	}
	if len(hints) > 0 {
		st := theme.MetaText
		if hasDetail {
			toggleOffset, st = len(lines), pick(hovered, theme.HoverBold, theme.MetaText)
		}
		lines = append(lines, "  "+rail+" "+st.Render(strings.Join(hints, "   ")))
	}
	if hasDetail && expanded {
		for _, dl := range wrapPlainLines(detail, max(20, width-6)) {
			lines = append(lines, "  "+rail+"   "+theme.MetaText.Render(dl))
		}
	}
	return strings.Join(lines, "\n"), toggleOffset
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
				return verb + " " + pick(r.trunc > 0, truncateStr(m[1], r.trunc), m[1])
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

func renderUserBand(theme Theme, it ChatItem, docW int, baseURL string) string {
	bandW, innerW := max(16, docW-1), max(12, max(16, docW-1)-4)
	var bodyParts []string
	inlineEmbedded := strings.Contains(it.Text, "[Attachment #")
	if !inlineEmbedded {
		for _, a := range it.Attachments {
			bodyParts = append(bodyParts, theme.UserBandChip.Render(RenderArtifactChip(baseURL, a)))
		}
	}
	promptText, projTag := strings.TrimSpace(it.Text), pick(it.ProjectID != "", "/in "+it.ProjectID, "")
	prefixStr, prefixW := pick(it.Fork, theme.UserBandFork.Render("? "), ""), pick(it.Fork, 2, 0)
	rightProj := func() string {
		return theme.UserBandText.Render(strings.Repeat(" ", max(0, innerW-lipgloss.Width(projTag)))) + theme.UserBandMeta.Render(projTag)
	}
	if promptText != "" {
		renderedSingle := renderUserBandPromptWithAttachmentPills(promptText, baseURL, theme.UserBandText, theme.UserBandChip)
		if projTag != "" && !strings.Contains(promptText, "\n") && prefixW+lipgloss.Width(renderedSingle)+2+lipgloss.Width(projTag) <= innerW {
			gap := max(2, innerW-prefixW-lipgloss.Width(renderedSingle)-lipgloss.Width(projTag))
			bodyParts = append(bodyParts, prefixStr+renderedSingle+theme.UserBandText.Render(strings.Repeat(" ", gap))+theme.UserBandMeta.Render(projTag))
		} else {
			if projTag != "" {
				bodyParts = append(bodyParts, rightProj())
			}
			if inlineEmbedded && !strings.Contains(promptText, "\n") {
				bodyParts = append(bodyParts, prefixStr+renderedSingle)
			} else {
				contPad := pick(prefixW > 0, theme.UserBandText.Render(strings.Repeat(" ", prefixW)), "")
				for i, wl := range wrapPlainLines(promptText, max(12, innerW-prefixW)) {
					rl := renderUserBandPromptWithAttachmentPills(wl, baseURL, theme.UserBandText, theme.UserBandChip)
					bodyParts = append(bodyParts, pick(i == 0 && prefixStr != "", prefixStr, contPad)+rl)
				}
			}
		}
	} else if projTag != "" {
		bodyParts = append(bodyParts, rightProj())
	}
	return prefixLines(theme.UserBand.Width(bandW).Render(strings.Join(bodyParts, "\n")), pick(it.Fork, theme.UserEdgeWarn, theme.UserEdgeAccent))
}

func renderRecalledMemoriesBlock(theme Theme, claims []string, width int, expanded, hovered bool) string {
	label := pluralize(len(claims), "memory", "memories")
	if !expanded {
		return hoverOrNormal(theme, hovered, "✓ "+label, theme.MemoryLine.Render("✓")+" "+theme.MetaText.Render(label))
	}
	header := hoverOrNormal(theme, hovered, "▾ "+label, theme.MemoryLine.Render("▾")+" "+theme.MetaText.Render(label))
	var bodyLines []string
	for _, c := range claims {
		for i, line := range wrapPlainLines(strings.TrimSpace(c), max(16, width-6)) {
			bodyLines = append(bodyLines, theme.MetaText.Render(pick(i == 0, "• ", "  ")+line))
		}
	}
	return header + "\n" + indentBlock(theme.MemoryBlock.Width(max(20, width)).Render(strings.Join(bodyLines, "\n")), "  ")
}

func renderThinkingBlock(theme Theme, thinking string, live bool, elapsed string, thinkDurMs int64, spinnerView string, width int, expanded, hovered bool) string {
	trimmed := strings.TrimSpace(thinking)
	if trimmed == "" {
		return ""
	}
	rail := "  " + theme.Divider.Render("┆") + " "
	appendWrapped := func(lines, src []string) []string {
		for _, wl := range src {
			lines = append(lines, pick(wl == "", "  "+theme.Divider.Render("┆"), rail+theme.ThinkingText.Render(wl)))
		}
		return lines
	}
	wrapped := wrapPlainLines(trimmed, max(18, width-2))
	if live {
		visible, suffix := wrapped, ""
		if !expanded && len(wrapped) > 6 {
			visible, suffix = wrapped[len(wrapped)-6:], fmt.Sprintf("  %d lines", len(wrapped))
		}
		hdrText := "Thinking" + elapsed + suffix
		return strings.Join(appendWrapped([]string{hoverOrNormal(theme, hovered, spinnerView+" "+hdrText, theme.BadgeInfo.Render(spinnerView)+" "+theme.MetaText.Render(hdrText))}, visible), "\n")
	}
	summaryText := "Thought  " + strings.Join(appendNonEmpty(nil, pick(thinkDurMs > 0, formatHumanDuration(thinkDurMs), ""), pluralize(len(wrapped), "line", "lines")), "  ")
	if expanded {
		var lines []string
		if len(wrapped) > 6 {
			lines = append(lines, hoverOrNormal(theme, hovered, "▾ "+summaryText, theme.MetaText.Render("▾ "+summaryText)))
		}
		return strings.Join(appendWrapped(lines, wrapped), "\n")
	}
	return hoverOrNormal(theme, hovered, "▸ "+summaryText, theme.MetaText.Render("▸ "+summaryText))
}

func renderLiveToolStepTree(theme Theme, traces []engine.ToolTrace, starts []time.Time, spinnerView string, width int, defaultExpanded bool, itemIdx int, expandedLiveTools map[string]bool, hoveredTarget string) (string, []int) {
	var lines []string
	rowOffsets, railFrame := make([]int, 0, len(traces)), max(0, slices.Index(oculusArcFrames, spinnerView))
	for i, tr := range traces {
		rowOffsets = append(rowOffsets, len(lines))
		done := strings.TrimSpace(tr.Output) != "" || tr.DurationMs > 0
		lbl := truncateStr(humanizeToolLabel(tr, done), max(20, width-16))
		rowHovered := hoveredTarget == fmt.Sprintf("stream:live_tool:%d:%d", itemIdx, i) || (i == 0 && hoveredTarget == fmt.Sprintf("stream:tools:%d", itemIdx))
		rowExpanded := defaultExpanded
		if v, ok := expandedLiveTools[fmt.Sprintf("%d:%d", itemIdx, i)]; ok {
			rowExpanded = v
		}
		if done {
			dur := formatDurTag(tr.DurationMs)
			markPlain, mark := pick(tr.IsError, "✗", "✓"), pick(tr.IsError, theme.BadgeErr.Render("✗"), theme.BadgeOK.Render("✓"))
			lines = append(lines, hoverOrNormal(theme, rowHovered, markPlain+" "+lbl+dur, mark+" "+theme.MetaText.Render(lbl+dur)))
		} else {
			elapsed := ""
			if i < len(starts) && !starts[i].IsZero() {
				elapsed = fmt.Sprintf("  %.1fs", time.Since(starts[i]).Seconds())
			}
			lines = append(lines, hoverOrNormal(theme, rowHovered, spinnerView+" "+lbl+elapsed, theme.BadgeInfo.Render(spinnerView)+" "+theme.TextStyle.Render(lbl)+theme.MetaText.Render(elapsed)))
		}
		if rowExpanded {
			var subLines []string
			if code := extractTraceSnippet(tr); code != "" {
				codeLines := strings.Split(truncateStr(code, 280), "\n")
				for _, cl := range codeLines[:min(len(codeLines), 4)] {
					subLines = append(subLines, theme.CodeText.Render(truncateStr(cl, max(20, width-8))))
				}
			}
			if out := formatCleanToolOutput(tr.Output); out != "" && out != "done" {
				subLines = append(subLines, theme.MetaText.Render("↳ "+singleLine(out, max(20, width-10))))
			}
			for li, sl := range subLines {
				lines = append(lines, "  "+theme.RenderVerticalRailGlyph(li, len(subLines), railFrame, !done, tr.IsError)+" "+sl)
			}
		}
	}
	return strings.Join(lines, "\n"), rowOffsets
}

func renderLocalCmdBlock(theme Theme, it ChatItem, spinnerView string, width int, expanded, hoveredHeader, hoveredExpand bool) (string, int) {
	head := theme.BadgeCmd.Render("! ") + pick(hoveredHeader, theme.HoverBold, theme.AsstLabel).Render(defaultIfEmpty(it.Command, it.Text))
	if it.Streaming {
		elapsed := pick(!it.StartedAt.IsZero(), fmt.Sprintf("  %.1fs", time.Since(it.StartedAt).Seconds()), "")
		return head + "\n" + theme.MetaText.Render("  "+spinnerView+" running locally"+elapsed), -1
	}
	statusBadge := pick(it.ExitCode == 0, theme.BadgeOK.Render("exit 0"), theme.BadgeErr.Render(fmt.Sprintf("exit %d", it.ExitCode)))
	triage := pick(it.ExitCode != 0 && strings.TrimSpace(it.TriageSummary) != "", "  "+theme.BadgeWarn.Render(truncateStr(strings.TrimSpace(it.TriageSummary), max(20, width/2))), "")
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

func renderToolTracesWithHover(theme Theme, traces []engine.ToolTrace, width int, expanded, hovered bool, _ config.KeyMap) string {
	rlmCalls := 0
	var totalMs int64
	for _, tr := range traces {
		totalMs += tr.DurationMs
		rlmCalls += len(rlmCallRe.FindAllString(extractTraceSnippet(tr), -1))
	}
	summary := pluralize(len(traces), "tool", "tools") + pick(rlmCalls > 0, ", "+pluralize(rlmCalls, "sub-query", "sub-queries"), "") + formatDurTag(totalMs)
	if !expanded {
		return hoverOrNormal(theme, hovered, "▸ "+summary, theme.MetaText.Render("▸ "+summary))
	}
	blocks, innerW := []string{hoverOrNormal(theme, hovered, "▾ "+summary, theme.ToolHeader.Render("▾ "+summary))}, max(20, width-3)
	cardStyle := theme.ToolBgCard.Width(innerW)
	for _, tr := range traces {
		running := strings.TrimSpace(tr.Output) == "" && tr.DurationMs == 0
		glyph := pick(tr.IsError, theme.ToolBgErr.Render("✕"), pick(running, theme.ToolBgAccent.Render("◜"), theme.ToolBgOK.Render("✓")))
		itemLines := []string{glyph + theme.ToolBgTextBold.Render(" "+cleanToolDisplayName(tr.Name)) + theme.ToolBgMuted.Render(formatDurTag(tr.DurationMs))}
		if code := extractTraceSnippet(tr); code != "" {
			codeLines := strings.Split(code, "\n")
			for _, cl := range codeLines[:min(len(codeLines), 10)] {
				itemLines = append(itemLines, theme.ToolBgCode.Render("  "+truncateStr(strings.ReplaceAll(cl, "\t", "  "), max(16, innerW-4))))
			}
			if len(codeLines) > 10 {
				itemLines = append(itemLines, theme.ToolBgMuted.Render(fmt.Sprintf("  +%d more lines", len(codeLines)-10)))
			}
		}
		if out := formatCleanToolOutput(tr.Output); out != "" {
			itemLines = append(itemLines, theme.ToolBgMuted.Render("  ↳ "+singleLine(out, max(16, innerW-6))))
		}
		cardLines := strings.Split(cardStyle.Render(strings.Join(itemLines, "\n")), "\n")
		for li, cl := range cardLines {
			cardLines[li] = "  " + theme.RenderVerticalRailGlyph(li, len(cardLines), 0, running, tr.IsError) + cl
		}
		blocks = append(blocks, strings.Join(cardLines, "\n"))
	}
	return strings.Join(blocks, "\n")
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
	trunc := truncateStr(summary, max(20, width-8))
	header := hoverOrNormal(theme, hovered, "✓ "+trunc, theme.BadgeOK.Render("✓")+" "+theme.MetaText.Render(trunc))
	if !expanded || len(ordered) <= 1 {
		return header
	}
	lines, rail := []string{header}, theme.BadgeOK.Render("▎")
	for _, a := range ordered {
		lines = append(lines, "  "+rail+" "+theme.MetaText.Render(truncateStr(fmt.Sprintf("%s (+%d -%d)", a.Path, a.Added, a.Removed), max(20, width-10))))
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
			parts = append(parts, fmt.Sprintf("%s=%s", k, truncateStr(singleLine(valStr, 80), 80)))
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
	return truncateStr(strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ")), maxLen)
}
