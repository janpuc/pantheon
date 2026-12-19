package tui

import (
	"fmt"
	"hash"
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/config"
	"github.com/janpuc/pantheon/internal/engine"
)

// StreamRenderOptions carries everything the Stream document needs besides the items.
type StreamRenderOptions struct {
	Width, Height, FocusedIdx                         int
	DefaultExpanded, Compact                          bool
	ExpandedTools, ExpandedThinking, ExpandedMemories map[int]bool
	ExpandedLiveTools                                 map[string]bool
	SpinnerView, LiveStats, Project, Pulse            string
	BaseURL, PinnedDir, HoveredTarget, DefaultModel   string
	Now                                               time.Time
	Keys                                              config.KeyMap
	Cache                                             *streamItemCache
	KittyCache                                        *kittyImgCache
	InlineImagesEnabled                               bool
	ModelName                                         func(string) string
	IsFrontier                                        func(string) bool
	ResolveDispatch                                   func(DispatchRef) DispatchRef
	ResolveRunCard                                    func(card RunCardView, expanded bool, width int) RunCardView
	RunCardExpanded                                   map[string]bool
	// cardRuns lists the runs that have a card, so their dispatch rows are not drawn twice.
	cardRuns map[string]bool
}

// DispatchRef is a build the Mouth sent to the Forge during a turn.
type DispatchRef struct {
	RunID     string `json:"run_id"`
	ChangeID  string `json:"change_id"`
	Number    int64  `json:"number"`
	DisplayID string `json:"display_id"`
	SpaceID   string `json:"space_id"`
	Title     string `json:"title"`
	Model     string `json:"model"`
	Status    string `json:"status"`
	Detail    string `json:"detail"`
}

var (
	dispatchCallRe = regexp.MustCompile(`pantheon\.startRun\(`)
	ulidRe         = regexp.MustCompile(`\b01[0-9A-HJKMNP-TV-Z]{24}\b`)
)

// itemDispatches returns the builds a reply sent to the Forge. The server reports them
// as structured data. Older turns are recognized from their tool traces.
func itemDispatches(it ChatItem) []DispatchRef {
	if len(it.Dispatches) > 0 {
		return it.Dispatches
	}
	var out []DispatchRef
	for _, tr := range it.ToolTraces {
		if !dispatchCallRe.MatchString(extractTraceSnippet(tr)) {
			continue
		}
		ids := ulidRe.FindAllString(tr.Output, -1)
		if len(ids) == 0 {
			out = append(out, DispatchRef{})
			continue
		}
		for _, id := range ids {
			if !slices.ContainsFunc(out, func(d DispatchRef) bool { return d.RunID == id }) {
				out = append(out, DispatchRef{RunID: id})
			}
		}
	}
	return out
}

func itemCacheKey(it ChatItem, docW int, light bool, flags uint32, opts StreamRenderOptions) uint64 {
	h := fnv.New64a()
	hashNums(h, int64(docW), b2i(light), int64(flags), it.ThinkDurationMs, int64(it.ExitCode), it.DurationMs, it.TTFTMs,
		b2i(it.Truncated), b2i(it.Fork), b2i(it.ErrRetryable), b2i(it.Cancelled), int64(it.CancelledAfter), int64(it.OutputTokens),
		int64(it.ThinkTokens), int64(len(it.RecalledClaims)), int64(len(it.ToolTraces)), int64(len(it.LocalWrites)), int64(len(it.Attachments)), it.CreatedAt.Unix())
	hashStrs(h, opts.BaseURL, opts.PinnedDir, opts.DefaultModel, it.Role, it.WorkRole, it.Text, it.Thinking, it.Command,
		it.Cwd, it.TriageSummary, it.Model, it.RouteReason, it.QuotaWarning, it.ProjectID, it.ErrCode, it.ErrDetail, it.Survived, it.Advice)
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
	hashAttachments(h, it, docW, opts)
	if it.Compare != nil {
		hashStrs(h, it.Compare.Prompt, it.Compare.A.Model, it.Compare.A.Text, it.Compare.A.Error, it.Compare.B.Model, it.Compare.B.Text, it.Compare.B.Error)
		hashNums(h, it.Compare.A.DurationMs, int64(it.Compare.A.Tokens), it.Compare.B.DurationMs, int64(it.Compare.B.Tokens))
	}
	return h.Sum64()
}

func hashAttachments(h hash.Hash64, it ChatItem, docW int, opts StreamRenderOptions) {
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
}

// RenderStreamDocument renders the Stream transcript. It returns the document, the
// clickable zones, the first line of each user turn and the first line of every item.
func RenderStreamDocument(theme Theme, items []ChatItem, opts StreamRenderOptions) (string, []LineRange, []int) {
	doc, zones, turns, _ := renderStreamDocument(theme, items, opts)
	return doc, zones, turns
}

func renderStreamDocument(theme Theme, items []ChatItem, opts StreamRenderOptions) (string, []LineRange, []int, []int) {
	docW := max(30, opts.Width)
	if len(items) == 0 {
		return RenderEmptyCanvasEmblemWithForge(theme, docW, 24, 0, opts.Project, false, opts.Keys, "", 0), nil, nil, nil
	}
	for _, it := range items {
		if it.RunCard != nil {
			if opts.cardRuns == nil {
				opts.cardRuns = map[string]bool{}
			}
			opts.cardRuns[it.RunCard.RunID] = true
			for _, f := range it.RunCard.Forks {
				opts.cardRuns[f.ID] = true
			}
		}
	}
	blocks, lineCursor := make([]string, 0, len(items)), 0
	var toolZones []LineRange
	var turnLines []int
	itemStarts := make([]int, len(items))
	prevSpace, seenUser := "", false
	for idx, it := range items {
		itemStarts[idx] = lineCursor + pick(len(blocks) > 0, 1, 0)
		divider := ""
		if it.Role == "user" {
			if seenUser && it.ProjectID != prevSpace {
				label := pick(it.ProjectID != "", "now in "+it.ProjectID, "back in the global Stream")
				divider = " " + theme.Divider.Render("──") + " " + theme.MetaText.Render(label) + " " + theme.Divider.Render("──")
			}
			prevSpace, seenUser = it.ProjectID, true
		}
		itemExp := lookupBoolOverride(opts.ExpandedTools, idx, opts.DefaultExpanded)
		memExp := lookupBoolOverride(opts.ExpandedMemories, idx, opts.DefaultExpanded)
		thinkExp := lookupBoolOverride(opts.ExpandedThinking, idx, opts.DefaultExpanded)
		var hoverMask uint8
		if ht := opts.HoveredTarget; strings.HasPrefix(ht, "stream:") {
			for bit, pfx := range []string{"memories", "thinking", "tools", "tools_expand", "error", "dispatch", "code"} {
				if ht == fmt.Sprintf("stream:%s:%d", pfx, idx) {
					hoverMask |= 1 << bit
					break
				}
			}
		}
		focused := opts.FocusedIdx == idx
		var entry streamCacheEntry
		var ok bool
		var cKey uint64
		cacheable := opts.Cache != nil && !it.Streaming && len(itemDispatches(it)) == 0 && it.RunCard == nil
		if cacheable {
			flags := uint32(hoverMask) | uint32(b2i(itemExp))<<8 | uint32(b2i(memExp))<<9 | uint32(b2i(thinkExp))<<10 | uint32(b2i(focused))<<11 | uint32(b2i(opts.Compact))<<12 | uint32(b2i(opts.showReplyMeta()))<<13
			cKey = itemCacheKey(it, docW, theme.Light, flags, opts)
			entry, ok = opts.Cache.get(cKey)
		}
		if !ok {
			entry = renderSingleChatItem(theme, it, idx, docW, opts, itemExp, memExp, thinkExp, focused, hoverMask)
			if cacheable {
				opts.Cache.put(cKey, entry)
			}
		}
		if entry.lineCount == 0 {
			itemStarts[idx] = lineCursor
			continue
		}
		if len(blocks) > 0 {
			lineCursor++
		}
		if divider != "" {
			blocks = append(blocks, divider)
			lineCursor += 2
		}
		itemStarts[idx] = lineCursor
		if entry.isUser {
			turnLines = append(turnLines, lineCursor)
		}
		for _, rz := range entry.relZones {
			toolZones = append(toolZones, LineRange{lineCursor + rz.Start, lineCursor + rz.End, idx, rz.ToolIdx, rz.Kind, rz.Ref})
		}
		blocks = append(blocks, entry.block)
		lineCursor += entry.lineCount
	}
	return strings.Join(blocks, "\n\n"), toolZones, turnLines, itemStarts
}

func makeCacheEntry(blk string, zones []LineRange, isUser bool) streamCacheEntry {
	return streamCacheEntry{blk, strings.Count(blk, "\n") + 1, zones, isUser}
}

// markFocus draws the block cursor in column 1 of every line of the focused block.
func markFocus(theme Theme, blk string, focused bool) string {
	if !focused {
		return blk
	}
	lines := strings.Split(blk, "\n")
	for i, ln := range lines {
		rest := ln
		if strings.HasPrefix(ln, " ") {
			rest = ln[1:]
		}
		lines[i] = theme.BadgeInfo.Render("┃") + rest
	}
	return strings.Join(lines, "\n")
}

// rowWithRight puts right at the last columns of a row of the given width.
func rowWithRight(left, right string, width int) string {
	lw, rw := ansi.StringWidth(left), ansi.StringWidth(right)
	if rw == 0 || lw+1+rw > width {
		return clampPaneLine(left, width)
	}
	return left + strings.Repeat(" ", width-lw-rw) + right
}

func renderSingleChatItem(theme Theme, it ChatItem, idx, docW int, opts StreamRenderOptions, itemExp, memExp, thinkExp, focused bool, hoverMask uint8) streamCacheEntry {
	contentW := max(20, docW-4)
	switch it.Role {
	case "user":
		blk := renderUserRows(theme, it, docW, opts)
		if imgBlk := renderAttachmentImages(theme, it.Attachments, docW, opts.InlineImagesEnabled, opts.KittyCache); imgBlk != "" {
			blk += "\n" + indentBlock(imgBlk, "   ")
		}
		return makeCacheEntry(markFocus(theme, blk, focused), nil, true)
	case "assistant":
		blk, zones := renderAssistantItem(theme, it, idx, docW, opts, itemExp, memExp, thinkExp, focused, hoverMask)
		if blk == "" {
			return streamCacheEntry{}
		}
		return makeCacheEntry(markFocus(theme, blk, focused), zones, false)
	case "local_cmd":
		rawCmd, expandOffset := renderLocalCmdBlock(theme, it, opts.SpinnerView, contentW, itemExp, hoverMask&(1<<2) != 0, hoverMask&(1<<3) != 0)
		zones := []LineRange{{0, 1, 0, -1, "tools", ""}}
		if expandOffset >= 0 {
			zones = append(zones, LineRange{expandOffset, expandOffset + 1, 0, -1, "tools_expand", ""})
		}
		return makeCacheEntry(markFocus(theme, indentBlock(LinkifyStreamContent(rawCmd, opts.BaseURL, opts.PinnedDir), "   "), focused), zones, false)
	case "compare":
		if it.Compare == nil {
			return streamCacheEntry{}
		}
		hdr := theme.BadgeInfo.Render("Compare") + "  " + theme.MetaText.Render(clipText(it.Compare.Prompt, contentW-12))
		if contentW >= 92 {
			colW := (contentW - 4) / 2
			return makeCacheEntry(markFocus(theme, indentBlock(hdr+"\n"+lipgloss.JoinHorizontal(lipgloss.Top, renderCompareColumn(theme, "A", it.Compare.A, colW), "  ", renderCompareColumn(theme, "B", it.Compare.B, colW)), "   "), focused), nil, false)
		}
		return makeCacheEntry(markFocus(theme, indentBlock(strings.Join([]string{hdr, renderCompareColumn(theme, "A", it.Compare.A, contentW-2), renderCompareColumn(theme, "B", it.Compare.B, contentW-2)}, "\n"), "   "), focused), nil, false)
	case "run_card":
		if it.RunCard == nil {
			return streamCacheEntry{}
		}
		v, expanded := *it.RunCard, opts.RunCardExpanded[it.RunCard.RunID]
		if opts.ResolveRunCard != nil {
			v = opts.ResolveRunCard(v, expanded, docW)
		}
		hovered := strings.HasPrefix(opts.HoveredTarget, "stream:run_card") && strings.HasSuffix(opts.HoveredTarget, fmt.Sprintf(":%d", idx))
		blk, zones := renderRunCard(theme, v, docW, expanded, focused, hovered, opts)
		return makeCacheEntry(blk, zones, false)
	case "error":
		it.Survived = dispatchSurvived(it, opts)
		blk, toggleOffset := renderErrorBlock(theme, it, docW, itemExp, hoverMask&(1<<4) != 0, opts.Keys)
		var zones []LineRange
		if toggleOffset >= 0 {
			zones = []LineRange{{toggleOffset, toggleOffset + 1, 0, -1, "error", ""}}
		}
		return makeCacheEntry(markFocus(theme, blk, focused), zones, false)
	default:
		var lines []string
		for _, wl := range wrapPlainLines(it.Text, contentW) {
			lines = append(lines, "   "+theme.MetaText.Render(wl))
		}
		return makeCacheEntry(strings.Join(lines, "\n"), nil, false)
	}
}

// renderUserRows renders a prompt as one row per line of text with the user rail in
// column 2 and no band padding. The send time sits at the right edge from 100 columns up.
func renderUserRows(theme Theme, it ChatItem, docW int, opts StreamRenderOptions) string {
	rail := pick(it.Fork, theme.UserEdgeWarn, theme.UserEdgeAccent)
	stamp := ""
	if !it.CreatedAt.IsZero() && docW >= 100 {
		stamp = theme.MetaText.Render(it.CreatedAt.Local().Format("15:04")) + " "
	}
	textW := max(12, docW-4-pick(stamp != "", 7, 0))
	var rows []string
	if !strings.Contains(it.Text, "[Attachment #") {
		for _, a := range it.Attachments {
			rows = append(rows, theme.BadgeInfo.Render(RenderArtifactChip(opts.BaseURL, a)))
		}
	}
	prefix := pick(it.Fork, theme.BadgeWarn.Render("? "), "")
	prefixW := pick(it.Fork, 2, 0)
	for i, wl := range wrapPlainLines(strings.TrimSpace(it.Text), max(12, textW-prefixW)) {
		rl := renderUserBandPromptWithAttachmentPills(wl, opts.BaseURL, theme.AsstLabel, theme.BadgeInfo)
		rows = append(rows, pick(i == 0, prefix, strings.Repeat(" ", prefixW))+rl)
	}
	if len(rows) == 0 {
		rows = []string{""}
	}
	for i, r := range rows {
		line := " " + rail + " " + r
		if i == 0 && stamp != "" {
			line = rowWithRight(line, stamp, docW)
		}
		rows[i] = line
	}
	return strings.Join(rows, "\n")
}

// toolVerbObject splits a humanized tool label into a verb for the fixed verb field and its object.
func toolVerbObject(label string) (string, string) {
	verb, object, _ := strings.Cut(strings.TrimSpace(label), " ")
	return verb, strings.TrimSpace(object)
}

// renderActivityRow renders one live activity row: state glyph, a verb in a ten column
// field that changes tense when it finishes, the object, and the duration at the right edge.
func renderActivityRow(theme Theme, glyph, verb, object, right string, width int, hovered bool) string {
	objW := max(8, width-3-2-11-ansi.StringWidth(right)-2)
	left := "   " + glyph + " " + pick(hovered, theme.HoverBold, theme.TextStyle).Render(fmt.Sprintf("%-10s", clipText(verb, 10))) + " " + theme.MetaText.Render(clipText(object, objW))
	return rowWithRight(left, theme.MetaText.Render(right)+" ", width)
}

func activityDur(tr engine.ToolTrace) string { return formatDurationMs(tr.DurationMs) }

func renderAssistantItem(theme Theme, it ChatItem, idx, docW int, opts StreamRenderOptions, itemExp, memExp, thinkExp, focusedItem bool, hoverMask uint8) (string, []LineRange) {
	contentW := max(20, docW-4)
	modelName := func(model string) string {
		if opts.ModelName != nil {
			return opts.ModelName(model)
		}
		return shortName(model)
	}
	var parts []string
	var zones []LineRange
	line := 0
	add := func(s, kind, ref string) {
		if kind != "" {
			zones = append(zones, LineRange{line, line + 1, 0, -1, kind, ref})
		}
		parts = append(parts, s)
		line += strings.Count(s, "\n") + 1
	}
	blank := func() {
		if len(parts) > 0 && parts[len(parts)-1] != "" {
			parts = append(parts, "")
			line++
		}
	}

	wRole := defaultIfEmpty(it.WorkRole, "chat")
	frontier := opts.IsFrontier != nil && it.Model != "" && opts.IsFrontier(it.Model)
	failover := it.RouteReason != "" && !strings.HasPrefix(it.RouteReason, "pinned") && it.RouteReason != "explicit" && it.RouteReason != "project pinned" && it.RouteReason != "policy primary"
	switch {
	case frontier || wRole == "deep":
		tag := "Frontier  " + modelName(it.Model) + pick(wRole == "deep", "  asked with /deep", "")
		add("   "+theme.BadgeWarn.Render(clipText(tag, contentW)), "", "")
	case it.Model != "" && (failover || (opts.DefaultModel != "" && it.Model != opts.DefaultModel && wRole == "chat")):
		tag := modelName(it.Model) + pick(failover, "  "+sanitizeForgeDisplayText(it.RouteReason), "")
		add("   "+theme.MetaText.Render(clipText(tag, contentW)), "", "")
	}
	if it.QuotaWarning != "" {
		add("   "+theme.BadgeWarn.Render(clipText(it.QuotaWarning, contentW)), "", "")
	}

	visible := filterVisibleToolTraces(it.ToolTraces)
	hasThoughtText := strings.TrimSpace(it.Thinking) != ""
	hasThought := hasThoughtText || it.ThinkTokens > 0
	if it.Streaming {
		if n := len(it.RecalledClaims); n > 0 {
			add(renderActivityRow(theme, theme.BadgeOK.Render("✓"), "Recalled", pluralize(n, "memory", "memories")+pick(it.ProjectID != "", " in "+it.ProjectID, ""), "", docW, hoverMask&(1<<0) != 0), "memories", "")
		}
		if hasThought {
			thinkingNow := strings.TrimSpace(it.Text) == "" && (len(visible) == 0 || strings.TrimSpace(visible[len(visible)-1].Output) != "" || visible[len(visible)-1].DurationMs > 0)
			if thinkingNow {
				label := "Thinking"
				if !it.StartedAt.IsZero() {
					label += "  " + formatLiveTimer(opts.Now.Sub(it.StartedAt))
				}
				if it.ThinkTokens > 0 {
					label += fmt.Sprintf("  about %d tok", it.ThinkTokens)
				}
				add("   "+theme.BadgeInfo.Render("▾")+" "+theme.MetaText.Render(label), "thinking", "")
				if hasThoughtText {
					wrapped := wrapPlainLines(strings.TrimSpace(it.Thinking), max(18, contentW-2))
					tail := pick(thinkExp, len(wrapped), pick(opts.Compact, 1, 2))
					for _, wl := range wrapped[max(0, len(wrapped)-tail):] {
						add("     "+theme.ThinkingText.Render(wl), "", "")
					}
				}
			} else {
				add("   "+theme.MetaText.Render("▸ Thought"+pick(it.ThinkDurationMs > 0, "  "+formatThoughtDuration(it.ThinkDurationMs), "")), "thinking", "")
			}
		}
		for ti, tr := range visible {
			done := strings.TrimSpace(tr.Output) != "" || tr.DurationMs > 0
			verb, object := toolVerbObject(humanizeToolLabel(tr, done))
			hov := opts.HoveredTarget == fmt.Sprintf("stream:live_tool:%d:%d", idx, ti)
			var row string
			switch {
			case done && tr.IsError:
				row = renderActivityRow(theme, theme.BadgeErr.Render("✕"), verb, object, activityDur(tr), docW, hov)
			case done:
				row = renderActivityRow(theme, theme.BadgeOK.Render("✓"), verb, object, activityDur(tr), docW, hov)
			default:
				elapsed := ""
				if ti < len(it.ToolStarts) && !it.ToolStarts[ti].IsZero() {
					elapsed = formatLiveTimer(opts.Now.Sub(it.ToolStarts[ti]))
				}
				row = renderActivityRow(theme, theme.BadgeInfo.Render(defaultIfEmpty(opts.Pulse, "»")), verb, object, elapsed, docW, hov)
			}
			zones = append(zones, LineRange{line, line + 1, 0, ti, "live_tool", ""})
			parts = append(parts, row)
			line++
			if rowExp, ok := opts.ExpandedLiveTools[fmt.Sprintf("%d:%d", idx, ti)]; ok && rowExp || (!ok && itemExp) {
				if code := extractTraceSnippet(tr); code != "" {
					codeLines := strings.Split(code, "\n")
					for _, cl := range codeLines[:min(len(codeLines), 4)] {
						add("       "+theme.CodeText.Render(clipText(strings.ReplaceAll(cl, "\t", "  "), max(20, contentW-6))), "", "")
					}
				}
				if out := formatCleanToolOutput(tr.Output); out != "" && out != "done" {
					add("       "+theme.MetaText.Render(clipText(singleLine(out, 400), max(20, contentW-6))), "", "")
				}
			}
		}
	} else if n := len(it.RecalledClaims); n > 0 {
		hov := hoverMask&(1<<0) != 0
		label := "recalled " + pluralize(n, "memory", "memories")
		add("   "+pick(hov, theme.HoverBold, theme.MetaText).Render(pick(memExp, "▾ ", "▸ ")+label), "memories", "")
		if memExp {
			for _, c := range it.RecalledClaims {
				for i, wl := range wrapPlainLines(strings.TrimSpace(c), max(16, contentW-6)) {
					add("     "+theme.MetaText.Render(pick(i == 0, "• ", "  ")+wl), "", "")
				}
			}
		}
	}

	if strings.TrimSpace(it.Text) != "" {
		if it.Streaming {
			blank()
		}
		if it.Streaming {
			body := LinkifyStreamContent(strings.Join(wrapPlainLines(it.Text, contentW), "\n"), opts.BaseURL, opts.PinnedDir) + theme.BadgeInfo.Render(ghostCaretGlyph)
			add(indentBlock(body, "   "), "", "")
		} else {
			for si, sg := range renderMarkdownSegments(it.Text, contentW, theme.Light) {
				if si > 0 {
					blank()
				}
				rendered := indentBlock(LinkifyStreamContent(sg.Rendered, opts.BaseURL, opts.PinnedDir), "   ")
				if !sg.IsCode {
					add(rendered, "", "")
					continue
				}
				if hoverMask&(1<<6) != 0 || focusedItem {
					lines := strings.Split(rendered, "\n")
					hint := theme.KeyCap.Render(pick(focusedItem, displayKey(opts.Keys.First("block_copy")), "click")) + theme.MetaText.Render(" copy ")
					lines[0] = rowWithRight(strings.TrimRight(ansi.Truncate(lines[0], max(8, docW-ansi.StringWidth(hint)-1), ""), " "), hint, docW)
					rendered = strings.Join(lines, "\n")
				}
				add(rendered, "code", sg.Code)
			}
		}
	}
	if imgBlk := renderAttachmentImages(theme, it.Attachments, docW, opts.InlineImagesEnabled, opts.KittyCache); imgBlk != "" {
		add(indentBlock(imgBlk, "   "), "", "")
	}
	if len(it.LocalWrites) > 0 {
		add(indentBlock(renderLocalWritesSummary(theme, it.LocalWrites, contentW, itemExp, hoverMask&(1<<2) != 0), " "), "", "")
	}

	for _, d := range itemDispatches(it) {
		if d.RunID != "" && opts.cardRuns[d.RunID] {
			continue
		}
		if opts.ResolveDispatch != nil {
			d = opts.ResolveDispatch(d)
		}
		add(renderDispatchRow(theme, d, docW, hoverMask&(1<<5) != 0, modelName, opts), "dispatch", defaultIfEmpty(d.ChangeID, d.RunID))
	}

	if it.Cancelled {
		add("   "+theme.BadgeWarn.Render("⊘ interrupted"+pick(it.CancelledAfter > 0, " at "+formatLiveTimer(it.CancelledAfter), ""))+theme.MetaText.Render("   nothing after this point was sent"), "", "")
	}
	if !it.Streaming && opts.showReplyMeta() && (it.Model != "" || it.DurationMs > 0 || len(visible) > 0 || hasThought) {
		metaParts := appendNonEmpty(nil, modelName(it.Model), formatDurationMs(it.DurationMs), pick(it.OutputTokens > 0, fmt.Sprintf("%d tok", it.OutputTokens), ""))
		foldable := len(visible) > 0 || hasThoughtText
		failed := 0
		for _, tr := range visible {
			if tr.IsError {
				failed++
			}
		}
		if len(visible) > 0 {
			metaParts = append(metaParts, pluralize(len(visible), "tool", "tools")+pick(failed > 0, fmt.Sprintf(", %d failed", failed), "")+pick(itemExp, " ▾", " ▸"))
		} else if hasThoughtText {
			metaParts = append(metaParts, "thought"+pick(itemExp, " ▾", " ▸"))
		}
		if len(metaParts) > 0 {
			hov := hoverMask&(1<<2) != 0 && foldable
			add("   "+pick(hov, theme.HoverBold, theme.MetaText.Faint(true)).Render(clipText(strings.Join(metaParts, "  "), contentW)), pick(foldable, "tools", ""), "")
		}
		// A failed call is drawn even while its turn is folded, with the reason on its line.
		if !itemExp && failed > 0 && !opts.Compact {
			shown := 0
			for _, tr := range visible {
				if tr.IsError && shown < 3 {
					add(indentBlock(strings.Join(renderToolCallLines(theme, tr, contentW), "\n"), "  "), "", "")
					shown++
				}
			}
			if failed > shown {
				add("     "+theme.MetaText.Render(fmt.Sprintf("+%d more failed, %s shows them", failed-shown, displayKey(opts.Keys.First("toggle_tools")))), "", "")
			}
		}
		if !opts.Compact && itemExp && foldable {
			if hasThoughtText {
				for _, wl := range wrapPlainLines(strings.TrimSpace(it.Thinking), max(18, contentW-2)) {
					add("     "+theme.ThinkingText.Render(wl), "", "")
				}
			}
			if len(visible) > 0 {
				add(indentBlock(renderToolTraceCards(theme, visible, contentW), "  "), "", "")
			}
		}
	}
	return strings.Join(parts, "\n"), zones
}

func (opts StreamRenderOptions) showReplyMeta() bool { return !opts.Compact || opts.Height >= 14 }

// renderDispatchRow renders work the Mouth started as an object in the transcript until
// its run card arrives, so a failed reply never orphans the work.
func renderDispatchRow(theme Theme, d DispatchRef, docW int, hovered bool, modelName func(string) string, opts StreamRenderOptions) string {
	var glyph, head, tail string
	switch d.Status {
	case "ready":
		glyph, head = theme.BadgeOK.Render("◇"), "Ready"
	case "gate", "conflict":
		glyph, head, tail = theme.AmberPill.Render("◆"), "Needs you", "/changes"
	case "landed":
		glyph, head = theme.BadgeOK.Render("✓"), "Delivered"
	case "abandoned":
		glyph, head = theme.BadgeErr.Render("⊘"), "Abandoned"
	default:
		glyph, head = theme.BadgeInfo.Render("↗"), "Started"
	}
	title := defaultIfEmpty(d.Title, "work")
	mid := strings.Join(appendNonEmpty(nil, dispatchDisplayID(d, opts.Project), title), "  ")
	extra := strings.Join(appendNonEmpty(nil, pick(d.Model != "", modelName(d.Model), ""), d.Detail), "  ")
	titleW := max(10, docW-3-2-len(head)-2-ansi.StringWidth(tail)-3-min(ansi.StringWidth(extra), max(0, docW/4))-2)
	left := "   " + glyph + " " + pick(hovered, theme.HoverBold, theme.AsstLabel).Render(head) + "  " + pick(hovered, theme.HoverBold, theme.TextStyle).Render(clipText(mid, titleW))
	if extra != "" && docW >= 80 {
		left += "  " + theme.MetaText.Render(clipText(extra, max(6, docW/4)))
	}
	return rowWithRight(left, theme.MetaText.Render(tail)+" ", docW)
}

func dispatchDisplayID(d DispatchRef, project string) string {
	id := defaultIfEmpty(d.DisplayID, brain.ForgeDisplayID(d.Number))
	if id != "" && d.SpaceID != "" && project != d.SpaceID {
		return d.SpaceID + " " + id
	}
	return id
}

// dispatchSurvived also renders stored turn errors that predate change numbers.
func dispatchSurvived(it ChatItem, opts StreamRenderOptions) string {
	// Turns stored before the plain wording used the old prefix, so both are recognised.
	const sent, oldSent = "Your build was sent before that and is still running", "Your build was sent before that and is running in the Forge"
	if !(strings.HasPrefix(it.Survived, sent+" as ") || strings.HasPrefix(it.Survived, oldSent+" as ")) || len(it.Dispatches) == 0 {
		return it.Survived
	}
	d := it.Dispatches[0]
	if opts.ResolveDispatch != nil {
		d = opts.ResolveDispatch(d)
	}
	if id := dispatchDisplayID(d, opts.Project); id != "" {
		return sent + " as " + id + "."
	}
	return sent + "."
}

// renderErrorBlock is the three row error: what happened in the user's terms, what
// survived, and what to do. Technical detail stays behind a fold with one constant label.
func renderErrorBlock(theme Theme, it ChatItem, docW int, expanded, hovered bool, kb config.KeyMap) (string, int) {
	contentW := max(20, docW-6)
	var lines []string
	for i, wl := range wrapPlainLines(defaultIfEmpty(it.Text, "The reply was lost"), contentW) {
		lines = append(lines, " "+pick(i == 0, theme.BadgeErr.Render("✕")+" ", "  ")+theme.BadgeErr.Render(wl))
	}
	for _, wl := range wrapPlainLines(strings.TrimSpace(it.Survived), contentW) {
		if wl != "" {
			lines = append(lines, "   "+theme.TextStyle.Render(wl))
		}
	}
	var hints []string
	if it.ErrRetryable {
		hints = append(hints, displayKey(kb.First("retry"))+" retry the reply")
	}
	if strings.TrimSpace(it.Advice) != "" {
		hints = append(hints, strings.TrimSpace(it.Advice))
	}
	detail := strings.TrimSpace(it.ErrDetail)
	hasDetail, toggleOffset := detail != "" && detail != strings.TrimSpace(it.Text), -1
	if hasDetail {
		hints = append(hints, pick(expanded, "▾ ", "▸ ")+displayKey(kb.First("toggle_tools"))+" technical details")
	}
	if len(hints) > 0 {
		if hasDetail {
			toggleOffset = len(lines)
		}
		lines = append(lines, "   "+pick(hovered && hasDetail, theme.HoverBold, theme.MetaText).Render(clipText(strings.Join(hints, "   "), contentW)))
	}
	if hasDetail && expanded {
		for _, dl := range wrapTechnical(detail, contentW-2) {
			lines = append(lines, "     "+theme.MetaText.Render(dl))
		}
	}
	return strings.Join(lines, "\n"), toggleOffset
}

// wrapTechnical wraps URLs and transport errors at slashes, colons and spaces, never inside a word.
func wrapTechnical(s string, width int) []string {
	width = max(12, width)
	var out []string
	for _, para := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") {
		cur := ""
		for _, tok := range splitAfterAny(para, " /:") {
			if ansi.StringWidth(cur)+ansi.StringWidth(tok) > width && cur != "" {
				out, cur = append(out, strings.TrimRight(cur, " ")), ""
			}
			for ansi.StringWidth(tok) > width {
				r := []rune(tok)
				out, tok = append(out, string(r[:width])), string(r[width:])
			}
			cur += tok
		}
		if strings.TrimSpace(cur) != "" {
			out = append(out, strings.TrimRight(cur, " "))
		}
	}
	return out
}

func splitAfterAny(s, seps string) []string {
	var out []string
	start := 0
	for i, r := range s {
		if strings.ContainsRune(seps, r) {
			out = append(out, s[start:i+len(string(r))])
			start = i + len(string(r))
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
