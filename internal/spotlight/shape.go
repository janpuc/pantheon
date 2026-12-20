package spotlight

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

const (
	seenRunMin         = 4
	seenWitnessChars   = 18
	seenMinSavedChars  = 80
	valveChars         = 3600
	valveLines         = 50
	searchValveChars   = 2400
	searchValveLines   = 40
	windowBudgetChars  = 2800
	searchBudgetChars  = 1800
	minSavedTokens     = 100
	readMinSavedTokens = 200
	maxLineChars       = 400
	keepLineChars      = 280
	reaskHiddenLines   = 3
	maxSpillEntries    = 64
	contextRadius      = 2
)

// SpillEntry stores the raw text of a shaped non-file tool output so the agent can read
// any folded line range on demand without re-running the command.
type SpillEntry struct {
	ID     string
	Tool   string
	Source string
	Lines  []string
}

// ShapeState tracks what one agent run has already seen, what cuts hid, and spilled outputs.
type ShapeState struct {
	mu           sync.Mutex
	seenLines    map[string]struct{}
	seenPairs    map[string]struct{}
	hiddenLines  map[string]struct{}
	foldedRanges map[string][][2]int
	spills       map[string]*SpillEntry
	spillOrder   []string
	nextSpill    int
	totalSaved   int
	shapedCalls  int
}

func NewShapeState() *ShapeState {
	return &ShapeState{
		seenLines:    make(map[string]struct{}),
		seenPairs:    make(map[string]struct{}),
		hiddenLines:  make(map[string]struct{}),
		foldedRanges: make(map[string][][2]int),
		spills:       make(map[string]*SpillEntry),
	}
}

// Spill saves raw lines under a stable per-run ID such as "out-1".
func (s *ShapeState) Spill(tool, source string, lines []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextSpill++
	id := fmt.Sprintf("out-%d", s.nextSpill)
	cp := make([]string, len(lines))
	copy(cp, lines)
	s.spills[id] = &SpillEntry{ID: id, Tool: tool, Source: source, Lines: cp}
	s.spillOrder = append(s.spillOrder, id)
	if len(s.spillOrder) > maxSpillEntries {
		evict := s.spillOrder[0]
		s.spillOrder = s.spillOrder[1:]
		delete(s.spills, evict)
	}
	return id
}

// ReadSpill returns a numbered slice of a spilled output (1-based offsetLine).
func (s *ShapeState) ReadSpill(id string, offsetLine, limitLines int) (string, error) {
	s.mu.Lock()
	entry, ok := s.spills[strings.TrimSpace(id)]
	s.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("unknown output id %q", id)
	}
	total := len(entry.Lines)
	if offsetLine <= 0 {
		offsetLine = 1
	}
	if limitLines <= 0 {
		limitLines = 200
	}
	if limitLines > 1000 {
		limitLines = 1000
	}
	start := min(offsetLine-1, total)
	end := min(total, start+limitLines)
	var b strings.Builder
	fmt.Fprintf(&b, "Output %s (%s, total lines: %d, showing %d-%d):\n", entry.ID, entry.Tool, total, start+1, end)
	for i := start; i < end; i++ {
		fmt.Fprintf(&b, "%5d | %s\n", i+1, entry.Lines[i])
	}
	return b.String(), nil
}

// Stats returns cumulative token savings and shaped call count for this run.
func (s *ShapeState) Stats() (savedTokens, calls int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.totalSaved, s.shapedCalls
}

// ShapeInput describes one tool result arriving at the agent loop.
type ShapeInput struct {
	Tool        string
	Source      string
	Path        string
	BoundedRead bool
	FirstLine   int
	Text        string
	State       State
}

// ShapeResult is the immutable model-facing text and accounting for one shaped tool result.
type ShapeResult struct {
	Text          string
	Shaped        bool
	PlainTokens   int
	ShapedTokens  int
	SavedTokens   int
	FoldedLines   int
	SeenCollapsed int
	SpillID       string
	Backend       string
	LatencyMs     int64
}

// EstimateTokens gives a fast, deterministic token estimate (~4 chars/token).
func EstimateTokens(s string) int {
	if len(s) == 0 {
		return 0
	}
	return (len(s) + 3) / 4
}

// Shape scores and folds a long tool output against the agent's task and intent.
// Shaping runs once when a tool result arrives so the text entering history stays immutable
// and never invalidates the provider prompt cache. Any failure keeps the plain text intact.
func Shape(ctx context.Context, scorer Scorer, state *ShapeState, in ShapeInput) ShapeResult {
	plainTokens := EstimateTokens(in.Text)
	passthrough := ShapeResult{Text: in.Text, PlainTokens: plainTokens, ShapedTokens: plainTokens}
	if strings.TrimSpace(in.Text) == "" {
		return passthrough
	}
	if state == nil {
		state = NewShapeState()
	}

	// Instruction docs and explicit small bounded reads pass whole so the agent can always
	// zoom into a folded range without fighting the shaper.
	if isInstructionDoc(in.Path) {
		state.recordShown(strings.Split(in.Text, "\n"))
		return passthrough
	}
	rawLines := strings.Split(in.Text, "\n")
	if in.Tool == "read_file" && in.BoundedRead && len(rawLines) <= 140 {
		state.recordShown(rawLines)
		return passthrough
	}

	// Re-ask / recovery detection: if the output overlaps lines or ranges we folded earlier,
	// return it whole.
	if in.Tool == "read_file" && in.Path != "" && in.FirstLine > 0 {
		endLine := in.FirstLine + len(rawLines) - 1
		if state.overlapsFolded(in.Path, in.FirstLine, endLine) {
			state.recordShown(rawLines)
			return passthrough
		}
	}
	if state.isReask(rawLines) {
		state.recordShown(rawLines)
		return passthrough
	}

	// Step 1: cap runaway single lines (minified JS, huge base64 blobs).
	lines := make([]string, len(rawLines))
	for i, line := range rawLines {
		if len(line) > maxLineChars {
			lines[i] = line[:keepLineChars] + fmt.Sprintf(" ... [line trimmed, %d chars]", len(line))
		} else {
			lines[i] = line
		}
	}

	// Step 2: collapse runs of already-seen lines across turns. Source line numbers travel
	// with the text so fold markers always name original lines, not post-collapse offsets.
	firstLine := in.FirstLine
	if firstLine <= 0 {
		firstLine = 1
	}
	seenCollapsed := 0
	lineNos := sourceLineNumbers(firstLine, len(lines))
	collapsed, collapsedNos, seenCount := collapseSeen(lines, lineNos, state)
	if seenCount > 0 {
		seenCollapsed = seenCount
		lines, lineNos = collapsed, collapsedNos
	}

	joined := strings.Join(lines, "\n")
	searchTool := in.Tool == "search" || in.Tool == "list_files"
	triggerChars, triggerLines, budgetChars := valveChars, valveLines, windowBudgetChars
	if searchTool {
		triggerChars, triggerLines, budgetChars = searchValveChars, searchValveLines, searchBudgetChars
	}

	// Short results stop after already-seen collapse.
	if len(joined) <= triggerChars && len(lines) <= triggerLines {
		if seenCollapsed > 0 {
			shapedTokens := EstimateTokens(joined)
			if plainTokens-shapedTokens >= minSavedTokens {
				state.recordShown(rawLines)
				state.recordSavings(plainTokens - shapedTokens)
				return ShapeResult{
					Text:          joined,
					Shaped:        true,
					PlainTokens:   plainTokens,
					ShapedTokens:  shapedTokens,
					SavedTokens:   plainTokens - shapedTokens,
					SeenCollapsed: seenCollapsed,
					Backend:       "seen",
				}
			}
		}
		state.recordShown(rawLines)
		return passthrough
	}

	// Step 3: score every line with Spotlight and select hot windows within budget.
	if scorer == nil {
		scorer = LexicalScorer{}
	}
	scoreRes, err := scorer.Score(ctx, ScoreRequest{
		State:  in.State,
		Source: in.Source,
		Query:  in.State.Intent,
		Items:  lines,
	})
	if err != nil || scoreRes == nil || len(scoreRes.Scores) != len(lines) {
		scoreRes, _ = LexicalScorer{}.Score(ctx, ScoreRequest{
			State:  in.State,
			Source: in.Source,
			Query:  in.State.Intent,
			Items:  lines,
		})
	}

	keep := selectHotLines(lines, scoreRes.Scores, budgetChars)
	spillID := ""
	if in.Tool != "read_file" {
		spillID = state.Spill(in.Tool, in.Source, rawLines)
	}

	outText, foldedLines, hidden, foldedSpans := renderFolded(lines, keep, lineNos, in.Tool, in.Path, spillID)
	shapedTokens := EstimateTokens(outText)
	minSave := minSavedTokens
	if in.Tool == "read_file" {
		minSave = readMinSavedTokens
	}
	if foldedLines == 0 || plainTokens-shapedTokens < minSave {
		state.recordShown(rawLines)
		return passthrough
	}

	state.recordShown(keepLines(lines, keep))
	state.recordHidden(hidden, in.Path, foldedSpans)
	state.recordSavings(plainTokens - shapedTokens)
	return ShapeResult{
		Text:          outText,
		Shaped:        true,
		PlainTokens:   plainTokens,
		ShapedTokens:  shapedTokens,
		SavedTokens:   plainTokens - shapedTokens,
		FoldedLines:   foldedLines,
		SeenCollapsed: seenCollapsed,
		SpillID:       spillID,
		Backend:       scoreRes.Backend,
		LatencyMs:     scoreRes.LatencyMs,
	}
}

func selectHotLines(lines []string, scores []float64, budgetChars int) []bool {
	n := len(lines)
	keep := make([]bool, n)
	used := 0
	mark := func(i int) {
		if i < 0 || i >= n || keep[i] {
			return
		}
		keep[i] = true
		used += len(lines[i]) + 1
	}

	// Keep head and tail framing lines (e.g. "Total lines:", "Exit code:", final summary).
	for i := 0; i < min(3, n); i++ {
		mark(i)
	}
	for i := max(0, n-3); i < n; i++ {
		mark(i)
	}

	// Keep high-signal error and failure lines unconditionally up to half the budget.
	for i, line := range lines {
		if used >= budgetChars/2 {
			break
		}
		if structuralBoost(line) >= 2.0 {
			for j := max(0, i-1); j <= min(n-1, i+1); j++ {
				mark(j)
			}
		}
	}

	// Rank remaining lines by Spotlight score and add peaks with +-contextRadius neighbors.
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		switch {
		case scores[a] > scores[b]:
			return -1
		case scores[a] < scores[b]:
			return 1
		default:
			return a - b
		}
	})
	for _, idx := range order {
		if used >= budgetChars {
			break
		}
		if scores[idx] <= 0 && used >= budgetChars/2 {
			break
		}
		for j := max(0, idx-contextRadius); j <= min(n-1, idx+contextRadius); j++ {
			mark(j)
			if used >= budgetChars {
				break
			}
		}
	}

	// Close tiny 1-2 line gaps because a fold marker costs more than two lines.
	for i := 0; i < n; {
		if keep[i] {
			i++
			continue
		}
		j := i
		for j < n && !keep[j] {
			j++
		}
		if j-i <= 2 {
			for k := i; k < j; k++ {
				keep[k] = true
			}
		}
		i = j
	}
	return keep
}

// sourceLineNumbers returns the 1-based original line number of every raw line in an output.
func sourceLineNumbers(firstLine, n int) []int {
	if firstLine <= 0 {
		firstLine = 1
	}
	nos := make([]int, n)
	for i := range nos {
		nos[i] = firstLine + i
	}
	return nos
}

// lineNo returns the original line number of index i, clamping out-of-range indexes.
func lineNo(lineNos []int, i int) int {
	if i < 0 {
		i = 0
	}
	if i >= len(lineNos) {
		if len(lineNos) == 0 {
			return 1
		}
		i = len(lineNos) - 1
	}
	return lineNos[i]
}

func renderFolded(lines []string, keep []bool, lineNos []int, tool, path, spillID string) (text string, foldedCount int, hidden []string, spans [][2]int) {
	var out []string
	n := len(lines)
	for i := 0; i < n; {
		if keep[i] {
			out = append(out, lines[i])
			i++
			continue
		}
		j := i
		for j < n && !keep[j] {
			hidden = append(hidden, lines[j])
			j++
		}
		cnt := j - i
		foldedCount += cnt
		startNo := lineNo(lineNos, i)
		endNo := lineNo(lineNos, j-1)
		spans = append(spans, [2]int{startNo, endNo})
		switch {
		case tool == "read_file" && path != "":
			out = append(out, fmt.Sprintf("[spotlight: %d lines folded, lines %d-%d, read_file(%q, offset_line=%d, limit_lines=%d)]", cnt, startNo, endNo, path, startNo, cnt))
		case spillID != "":
			out = append(out, fmt.Sprintf("[spotlight: %d lines folded, lines %d-%d, read_output(id=%q, offset_line=%d, limit_lines=%d)]", cnt, startNo, endNo, spillID, startNo, cnt))
		default:
			out = append(out, fmt.Sprintf("[spotlight: %d lines folded, lines %d-%d]", cnt, startNo, endNo))
		}
		i = j
	}
	return strings.Join(out, "\n"), foldedCount, hidden, spans
}

func collapseSeen(lines []string, lineNos []int, state *ShapeState) ([]string, []int, int) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if len(state.seenLines) == 0 {
		return lines, lineNos, 0
	}
	n := len(lines)
	norms := make([]string, n)
	for i, l := range lines {
		norms[i] = normLine(l)
	}
	var out []string
	var outNos []int
	collapsed := 0
	for i := 0; i < n; {
		if !lineWasSeen(norms, i, state) {
			out = append(out, lines[i])
			outNos = append(outNos, lineNo(lineNos, i))
			i++
			continue
		}
		j := i + 1
		chars := len(lines[i])
		for j < n && pairWasSeen(norms[j-1], norms[j], state) {
			chars += len(lines[j]) + 1
			j++
		}
		if j-i >= seenRunMin && chars >= seenMinSavedChars {
			// The marker names the original start line so the folded range stays recoverable.
			first, last := lineNo(lineNos, i), lineNo(lineNos, j-1)
			out = append(out, fmt.Sprintf("[spotlight: %d lines already shown earlier, lines %d-%d]", j-i, first, last))
			marker := last + 1
			if marker < first {
				marker = first
			}
			outNos = append(outNos, marker)
			collapsed += j - i
			i = j
			continue
		}
		out = append(out, lines[i])
		outNos = append(outNos, lineNo(lineNos, i))
		i++
	}
	return out, outNos, collapsed
}

func lineWasSeen(norms []string, i int, state *ShapeState) bool {
	if len(norms[i]) < seenWitnessChars {
		return false
	}
	_, ok := state.seenLines[norms[i]]
	return ok
}

func pairWasSeen(a, b string, state *ShapeState) bool {
	_, ok := state.seenPairs[a+"\x00"+b]
	return ok
}

func (s *ShapeState) recordShown(lines []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var prev string
	hasPrev := false
	for _, l := range lines {
		nl := normLine(l)
		if len(nl) >= seenWitnessChars {
			s.seenLines[nl] = struct{}{}
		}
		if hasPrev {
			s.seenPairs[prev+"\x00"+nl] = struct{}{}
		}
		prev, hasPrev = nl, true
	}
}

func (s *ShapeState) recordHidden(lines []string, path string, spans [][2]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range lines {
		if nl := normLine(l); len(nl) >= seenWitnessChars {
			s.hiddenLines[nl] = struct{}{}
		}
	}
	if path != "" && len(spans) > 0 {
		s.foldedRanges[path] = append(s.foldedRanges[path], spans...)
	}
}

func (s *ShapeState) recordSavings(tokens int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.totalSaved += tokens
	s.shapedCalls++
}

func (s *ShapeState) overlapsFolded(path string, startLine, endLine int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sp := range s.foldedRanges[path] {
		if startLine <= sp[1] && endLine >= sp[0] {
			return true
		}
	}
	return false
}

func (s *ShapeState) isReask(lines []string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.hiddenLines) == 0 {
		return false
	}
	hits := 0
	for _, l := range lines {
		nl := normLine(l)
		if len(nl) < seenWitnessChars {
			continue
		}
		if _, ok := s.hiddenLines[nl]; ok {
			hits++
			if hits >= reaskHiddenLines {
				return true
			}
		}
	}
	return false
}

func keepLines(lines []string, keep []bool) []string {
	out := make([]string, 0, len(lines))
	for i, k := range keep {
		if k {
			out = append(out, lines[i])
		}
	}
	return out
}

func normLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func isInstructionDoc(p string) bool {
	if p == "" {
		return false
	}
	switch strings.ToUpper(filepath.Base(p)) {
	case "AGENTS.MD", "CLAUDE.MD", "GEMINI.MD", "SKILL.MD", "CONTRIBUTING.MD":
		return true
	}
	return false
}
