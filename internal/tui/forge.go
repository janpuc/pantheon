package tui

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/forge"
)

type forgeInspectorTab int

const (
	forgeTabAuto forgeInspectorTab = iota
	forgeTabDiff
	forgeTabSteps
	forgeTabXRay
)

type forgeActionDoneMsg struct {
	action, changeID, selectID, note string
	symbolsIndexed                   int
	checkpoint                       *brain.ForgeCheckpoint
	err                              error
}

type forgeCheckpointsMsg struct {
	changeID    string
	checkpoints []brain.ForgeCheckpoint
	err         error
}

type forgeTraceMsg struct {
	runID string
	spans []brain.TraceSpan
	err   error
}

type forgeExportDoneMsg struct {
	dir       string
	count     int
	patchName string
	err       error
}

type spaceCreatedMsg struct {
	project brain.Project
	err     error
}

func (m Model) forgeCounts() (forging, attention int) {
	for _, ch := range m.forgeChanges {
		switch ch.Status {
		case brain.ForgeStatusForging:
			forging++
		case brain.ForgeStatusGate, brain.ForgeStatusReady:
			attention++
		}
	}
	return forging, attention
}

func (m Model) hasForgingChanges() bool {
	forging, _ := m.forgeCounts()
	return forging > 0
}

func (m Model) forgeSanctuaryState() (forgingTitle string, readyCount int) {
	for _, ch := range m.forgeChanges {
		switch ch.Status {
		case brain.ForgeStatusForging:
			if forgingTitle == "" {
				forgingTitle = forgeDisplayTitle(ch)
			}
		case brain.ForgeStatusGate, brain.ForgeStatusReady:
			readyCount++
		}
	}
	return forgingTitle, readyCount
}

// ellipsisRune is the ellipsis glyph, which the Forge can not show.
const ellipsisRune = '\u2026'

var forgeDisplayReplacer = strings.NewReplacer(
	string(rune(0x2014)), " - ",
	string(rune(0x2013)), " - ",
	"·", " ",
	string(ellipsisRune), "",
	strings.Repeat(".", 3), "",
)

func sanitizeForgeDisplayText(s string) string {
	clean := forgeDisplayReplacer.Replace(strings.TrimSpace(s))
	return strings.Join(strings.Fields(clean), " ")
}

func forgeDisplayTitle(ch brain.ForgeChange) string {
	fallback := defaultIfEmpty(strings.TrimSpace(ch.SpaceID), "Change")
	return sanitizeForgeDisplayText(forge.SanitizeChangeTitle(ch.Title, fallback))
}

func clampPlainText(s string, maxWidth int) string {
	clean := sanitizeForgeDisplayText(s)
	if maxWidth <= 0 {
		return ""
	}
	if ansi.StringWidth(clean) <= maxWidth {
		return clean
	}
	return strings.TrimSpace(ansi.Truncate(clean, maxWidth, ""))
}

// clampPaneLine strictly clamps a single rendered terminal line (including ANSI styles,
// wide CJK runes, and emojis) to display width <= width so horizontal joins never overflow.
func clampPaneLine(line string, width int) string {
	if width <= 0 {
		return ""
	}
	// Preserve Kitty Graphics APC thumbnail sequences untouched.
	if strings.Contains(line, "\x1b_G") {
		return line
	}
	s := strings.ReplaceAll(line, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", "  ")
	if ansi.StringWidth(s) <= width {
		return s
	}
	return ansi.Truncate(s, width, "")
}

// joinForgePanes strictly clamps every left and right line to its exact column width
// before joining horizontally with divider, guaranteeing zero overflow across panes.
func joinForgePanes(leftLines, rightLines []string, leftW, rightW int, divider string) string {
	n := max(len(leftLines), len(rightLines))
	if n == 0 {
		return ""
	}
	rows := make([]string, 0, n)
	for i := 0; i < n; i++ {
		rawL := ""
		if i < len(leftLines) {
			rawL = leftLines[i]
		}
		rawR := ""
		if i < len(rightLines) {
			rawR = rightLines[i]
		}
		l := clampPaneLine(rawL, leftW)
		lw := ansi.StringWidth(l)
		if strings.Contains(l, "\x1b") && !strings.HasSuffix(l, ansiReset) {
			l += ansiReset
		}
		if lw < leftW {
			l += strings.Repeat(" ", leftW-lw)
		}
		r := clampPaneLine(rawR, rightW)
		if strings.Contains(r, "\x1b") && !strings.Contains(r, "\x1b_G") && !strings.HasSuffix(r, ansiReset) {
			r += ansiReset
		}
		rows = append(rows, l+divider+r)
	}
	return strings.Join(rows, "\n")
}

func forgeDiffStats(theme Theme, ch brain.ForgeChange) (plain, styled string) {
	if ch.Additions == 0 && ch.Deletions == 0 {
		return "", ""
	}
	addStr := fmt.Sprintf("+%d", ch.Additions)
	delStr := fmt.Sprintf("-%d", ch.Deletions)
	return addStr + " " + delStr, theme.DiffAdd.Render(addStr) + " " + theme.DiffDel.Render(delStr)
}

func formatForgeAge(ch brain.ForgeChange, now time.Time) string {
	ts := ch.UpdatedAt
	if ts.IsZero() {
		ts = ch.CreatedAt
	}
	if ts.IsZero() {
		return ""
	}
	d := max(0, now.Sub(ts))
	switch {
	case d < time.Second:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

func forgeFileCount(ch brain.ForgeChange) int {
	if len(ch.Files) > 0 {
		return len(ch.Files)
	}
	seen := make(map[string]bool)
	for _, src := range []string{ch.DiffText, ch.DiffAST} {
		for _, ln := range strings.Split(src, "\n") {
			if rest, ok := strings.CutPrefix(ln, "+++ b/"); ok {
				if p := strings.TrimSpace(rest); p != "" {
					seen[p] = true
				}
			} else if rest, ok := strings.CutPrefix(ln, "diff --git "); ok {
				if fields := strings.Fields(rest); len(fields) >= 2 {
					seen[strings.TrimPrefix(fields[1], "b/")] = true
				}
			}
		}
		if len(seen) > 0 {
			return len(seen)
		}
	}
	return 0
}

func latestForgeCheckpoint(cps []brain.ForgeCheckpoint) *brain.ForgeCheckpoint {
	if len(cps) == 0 {
		return nil
	}
	best := cps[0]
	for _, cp := range cps[1:] {
		if cp.CreatedAt.After(best.CreatedAt) || (cp.CreatedAt.Equal(best.CreatedAt) && cp.StepNum > best.StepNum) {
			best = cp
		}
	}
	return &best
}

func (m Model) latestForgeCheckpointFor(changeID string) *brain.ForgeCheckpoint {
	if len(m.forgeCheckpoints) == 0 {
		return nil
	}
	return latestForgeCheckpoint(m.forgeCheckpoints[strings.TrimSpace(changeID)])
}

func (m *Model) recordForgeCheckpoint(changeID string, cp brain.ForgeCheckpoint) {
	id := strings.TrimSpace(changeID)
	if id == "" {
		return
	}
	if m.forgeCheckpoints == nil {
		m.forgeCheckpoints = make(map[string][]brain.ForgeCheckpoint)
	}
	existing := m.forgeCheckpoints[id]
	if idx := slices.IndexFunc(existing, func(cur brain.ForgeCheckpoint) bool { return cur.ID != "" && cur.ID == cp.ID }); idx >= 0 {
		existing[idx] = cp
		m.forgeCheckpoints[id] = existing
		return
	}
	m.forgeCheckpoints[id] = append([]brain.ForgeCheckpoint{cp}, existing...)
}

func (m Model) currentForgeStepNum(ch brain.ForgeChange) int {
	if cp := m.latestForgeCheckpointFor(ch.ID); cp != nil && cp.StepNum > 0 {
		return cp.StepNum
	}
	if ch.RunID != "" && m.forgeRunStepsID == ch.RunID && len(m.forgeRunSteps) > 0 {
		maxSeq := 0
		for _, st := range m.forgeRunSteps {
			if st.Seq > maxSeq {
				maxSeq = st.Seq
			}
		}
		if maxSeq > 0 {
			return maxSeq
		}
		return len(m.forgeRunSteps)
	}
	return 0
}

func parseForgeForkInput(raw string) (model, note string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", ""
	}
	if left, right, ok := strings.Cut(s, "|"); ok {
		return strings.TrimSpace(left), strings.TrimSpace(right)
	}
	return s, ""
}

func renderForgeCheckpointSummary(theme Theme, cp brain.ForgeCheckpoint) string {
	kind := defaultIfEmpty(strings.TrimSpace(cp.Kind), "workspace")
	parts := []string{"checkpoint " + kind}
	if h := strings.TrimSpace(cp.Blake3Hash); h != "" {
		if len(h) > 8 {
			h = h[:8]
		}
		parts = append(parts, "blake3:"+h)
	}
	if cp.StepNum > 0 {
		parts = append(parts, fmt.Sprintf("step %d", cp.StepNum))
	}
	return theme.ForgeBandBadgeIce.Render(strings.Join(parts, "  "))
}

func resolveForgePreviewURL(baseURL, previewURL string) string {
	p := strings.TrimSpace(previewURL)
	if p == "" {
		return ""
	}
	if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return p
	}
	if b := strings.TrimRight(strings.TrimSpace(baseURL), "/"); b != "" {
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		return b + p
	}
	return p
}

var hunkHeaderRe = regexp.MustCompile(`^@@\s*-(\d+)(?:,\d+)?\s+\+(\d+)(?:,\d+)?\s*@@`)

// renderRichForgeDiff renders diffs with per-file headers, dim line-number gutter,
// emerald added lines, crimson removed lines, and cyan hunk headers.
func renderRichForgeDiff(theme Theme, diffText string, width int) []string {
	rawLines := strings.Split(strings.TrimRight(strings.ReplaceAll(diffText, "\r\n", "\n"), "\n"), "\n")
	if len(rawLines) == 0 || (len(rawLines) == 1 && strings.TrimSpace(rawLines[0]) == "") {
		return nil
	}

	type diffFileBlock struct {
		name  string
		adds  int
		dels  int
		lines []string
	}
	var blocks []diffFileBlock
	cur := diffFileBlock{}
	flush := func() {
		if cur.name != "" || len(cur.lines) > 0 {
			blocks = append(blocks, cur)
			cur = diffFileBlock{}
		}
	}

	for _, ln := range rawLines {
		switch {
		case strings.HasPrefix(ln, "diff --git "):
			flush()
			fields := strings.Fields(ln)
			if len(fields) >= 4 {
				cur.name = strings.TrimPrefix(fields[3], "b/")
			} else if len(fields) >= 3 {
				cur.name = strings.TrimPrefix(fields[2], "a/")
			}
		case strings.HasPrefix(ln, "--- "):
			if cur.name == "" && len(cur.lines) > 0 {
				flush()
			}
		case strings.HasPrefix(ln, "+++ "):
			p := strings.TrimSpace(strings.TrimPrefix(ln, "+++ "))
			p = strings.TrimPrefix(p, "b/")
			if p != "" && p != "/dev/null" {
				cur.name = p
			}
		case strings.HasPrefix(ln, "index ") || strings.HasPrefix(ln, "new file mode") || strings.HasPrefix(ln, "deleted file mode"):
			continue
		default:
			if strings.HasPrefix(ln, "+") && !strings.HasPrefix(ln, "+++") {
				cur.adds++
			} else if strings.HasPrefix(ln, "-") && !strings.HasPrefix(ln, "---") {
				cur.dels++
			}
			cur.lines = append(cur.lines, ln)
		}
	}
	flush()

	var out []string
	for bi, blk := range blocks {
		if bi > 0 {
			out = append(out, "")
		}
		if blk.name != "" {
			stats := theme.DiffAdd.Render(fmt.Sprintf("+%d", blk.adds)) + " " + theme.DiffDel.Render(fmt.Sprintf("-%d", blk.dels))
			hdr := theme.Divider.Render("──") + " " + theme.DiffFileHeader.Render(blk.name) + "  " + stats + " " + theme.Divider.Render("──")
			out = append(out, clampPaneLine(hdr, width))
		}
		oldNum, newNum := 1, 1
		hasLineNums := blk.name != ""
		for _, ln := range blk.lines {
			if m := hunkHeaderRe.FindStringSubmatch(ln); len(m) == 3 {
				if v, err := strconv.Atoi(m[1]); err == nil {
					oldNum = v
				}
				if v, err := strconv.Atoi(m[2]); err == nil {
					newNum = v
				}
				hasLineNums = true
				out = append(out, clampPaneLine(theme.DiffGutter.Render("     │ ")+theme.DiffHunk.Render(ln), width))
				continue
			}
			if strings.HasPrefix(ln, "@@") {
				out = append(out, clampPaneLine(theme.DiffHunk.Render(ln), width))
				continue
			}
			switch {
			case strings.HasPrefix(ln, "+"):
				gutter := pick(hasLineNums, fmt.Sprintf("%4d │ ", newNum), "     │ ")
				newNum++
				codeW := max(8, width-ansi.StringWidth(gutter))
				codeText := clampPaneLine(ln, codeW)
				out = append(out, clampPaneLine(theme.DiffGutter.Render(gutter)+theme.DiffAddTint.Render(codeText), width))
			case strings.HasPrefix(ln, "-"):
				gutter := pick(hasLineNums, fmt.Sprintf("%4d │ ", oldNum), "     │ ")
				oldNum++
				codeW := max(8, width-ansi.StringWidth(gutter))
				codeText := clampPaneLine(ln, codeW)
				out = append(out, clampPaneLine(theme.DiffGutter.Render(gutter)+theme.DiffDelTint.Render(codeText), width))
			default:
				gutter := pick(hasLineNums, fmt.Sprintf("%4d │ ", newNum), "     │ ")
				oldNum++
				newNum++
				out = append(out, clampPaneLine(theme.DiffGutter.Render(gutter)+theme.TextStyle.Render(ln), width))
			}
		}
	}
	return out
}

func forgeExportScopeLabel(ch brain.ForgeChange) string {
	if len(ch.Files) > 0 {
		return fmt.Sprintf("%s (preserving folders)", pluralize(len(ch.Files), "file", "files"))
	}
	return "change.patch"
}

func defaultForgeExportDir(spaceID string) string {
	slug := defaultIfEmpty(sanitizeSpaceSlug(spaceID), "space")
	return "~/Downloads/pantheon/" + slug + "/"
}

func forgeCloneCommand(baseURL, spaceID string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "http://localhost:8080"
	}
	slug := defaultIfEmpty(sanitizeSpaceSlug(spaceID), "space")
	return fmt.Sprintf("git clone %s/git/%s.git", base, slug)
}

func expandHomePath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", fmt.Errorf("destination directory is required")
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		if trimmed == "~" {
			return home, nil
		}
		return filepath.Join(home, trimmed[2:]), nil
	}
	return trimmed, nil
}

// safeExportPath resolves relPath inside destDir while strictly blocking path traversal and absolute paths.
func safeExportPath(destDir, relPath string) (string, error) {
	if strings.ContainsRune(relPath, 0) {
		return "", fmt.Errorf("invalid path containing NUL byte")
	}
	norm := strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/")
	if norm == "" {
		return "", fmt.Errorf("empty export file path")
	}
	if strings.HasPrefix(norm, "/") || filepath.IsAbs(norm) || (len(norm) >= 2 && norm[1] == ':') {
		return "", fmt.Errorf("absolute path blocked: %s", relPath)
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", fmt.Errorf("path traversal blocked: %s", relPath)
		}
	}
	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absDest, filepath.FromSlash(norm))
	rel, err := filepath.Rel(absDest, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path traversal blocked: %s", relPath)
	}
	return target, nil
}

func exportForgeChangeToDir(destInput string, ch brain.ForgeChange) (written int, resolvedDir, patchName string, err error) {
	resolved, err := expandHomePath(destInput)
	if err != nil {
		return 0, "", "", err
	}
	resolved = filepath.Clean(resolved)
	if len(ch.Files) > 0 {
		keys := slices.Sorted(maps.Keys(ch.Files))
		targets := make([]string, len(keys))
		for i, rel := range keys {
			target, perr := safeExportPath(resolved, rel)
			if perr != nil {
				return 0, resolved, "", perr
			}
			targets[i] = target
		}
		if err := os.MkdirAll(resolved, 0o755); err != nil {
			return 0, resolved, "", err
		}
		for i, rel := range keys {
			target := targets[i]
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return i, resolved, "", err
			}
			if err := os.WriteFile(target, []byte(ch.Files[rel]), 0o644); err != nil {
				return i, resolved, "", err
			}
		}
		return len(keys), resolved, "", nil
	}
	if diff := defaultIfEmpty(ch.DiffText, ch.DiffAST); diff != "" {
		if err := os.MkdirAll(resolved, 0o755); err != nil {
			return 0, resolved, "", err
		}
		target := filepath.Join(resolved, "change.patch")
		if err := os.WriteFile(target, []byte(diff), 0o644); err != nil {
			return 0, resolved, "", err
		}
		return 1, resolved, "change.patch", nil
	}
	return 0, resolved, "", fmt.Errorf("no files or patch available to export")
}

func (m Model) cmdFetchForgeTrace(runID string) tea.Cmd {
	id := strings.TrimSpace(runID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		spans, err := client.GetRunTrace(ctx, id)
		return forgeTraceMsg{runID: id, spans: spans, err: err}
	})
}

func (m Model) cmdLandForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		res, err := client.LandForgeChange(ctx, id)
		note := "✓ Landed to main"
		syms := 0
		if err == nil && res != nil && res.SymbolsIndexed > 0 {
			syms = res.SymbolsIndexed
			note = fmt.Sprintf("✓ Landed to main (%d symbols indexed)", res.SymbolsIndexed)
		}
		return forgeActionDoneMsg{action: "land", changeID: id, note: note, symbolsIndexed: syms, err: err}
	})
}

func (m Model) cmdUndoForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		_, err := client.UndoForgeChange(ctx, id)
		return forgeActionDoneMsg{action: "undo", changeID: id, note: "✓ Undid landed change", err: err}
	})
}

func (m Model) cmdAbandonForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(20*time.Second, func(ctx context.Context) tea.Msg {
		_, err := client.AbandonForgeChange(ctx, id)
		return forgeActionDoneMsg{action: "abandon", changeID: id, note: "✓ Change abandoned", err: err}
	})
}

func (m Model) cmdResolveForgeChange(id, notes string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(20*time.Second, func(ctx context.Context) tea.Msg {
		_, err := client.ResolveForgeChange(ctx, id, notes)
		return forgeActionDoneMsg{action: "resolve", changeID: id, note: "✓ Change resolved", err: err}
	})
}

func (m Model) cmdFreezeForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		res, err := client.FreezeForgeChange(ctx, id)
		note := "⏸ Frozen (0 MB RAM)"
		var cp *brain.ForgeCheckpoint
		if err == nil && res != nil && res.Checkpoint != nil {
			cp = res.Checkpoint
			kind := defaultIfEmpty(strings.TrimSpace(cp.Kind), "workspace")
			note = fmt.Sprintf("⏸ Frozen (%s checkpoint, 0 MB RAM)", kind)
		}
		return forgeActionDoneMsg{action: "freeze", changeID: id, note: note, checkpoint: cp, err: err}
	})
}

func (m Model) cmdResumeForgeChange(id string) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		res, err := client.ResumeForgeChange(ctx, id)
		var cp *brain.ForgeCheckpoint
		if err == nil && res != nil && res.Checkpoint != nil {
			cp = res.Checkpoint
		}
		return forgeActionDoneMsg{action: "resume", changeID: id, note: "✓ Resumed change", checkpoint: cp, err: err}
	})
}

func (m Model) cmdFetchForgeCheckpoints(changeID string) tea.Cmd {
	id := strings.TrimSpace(changeID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		cps, err := client.ListForgeCheckpoints(ctx, id)
		return forgeCheckpointsMsg{changeID: id, checkpoints: cps, err: err}
	})
}

func (m Model) cmdForkForgeChange(id string, req ForgeForkRequest) tea.Cmd {
	client := m.client
	return withTimeoutCmd(30*time.Second, func(ctx context.Context) tea.Msg {
		forked, err := client.ForkForgeChange(ctx, id, req)
		selectID := ""
		note := fmt.Sprintf("✓ Forked at step %d", req.StepNum)
		if err == nil && forked != nil {
			selectID = strings.TrimSpace(forked.ID)
			if label := forgeDisplayTitle(*forked); label != "" {
				note = "✓ Forked " + label
			}
		}
		return forgeActionDoneMsg{action: "fork", changeID: id, selectID: selectID, note: note, err: err}
	})
}

func (m Model) cmdForgeSteerRun(runID, note string, immediate bool) tea.Cmd {
	client := m.client
	if client == nil {
		return nil
	}
	okNote := pick(immediate, "✓ Steering interrupt sent", "✓ Steering note queued")
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		err := client.SteerRunImmediate(ctx, runID, note, immediate)
		return forgeActionDoneMsg{action: "steer", changeID: runID, note: okNote, err: err}
	})
}

func (m Model) cmdForgeCancelRun(runID string) tea.Cmd {
	client := m.client
	if client == nil {
		return nil
	}
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		err := client.post(ctx, "/api/v1/runs/"+url.PathEscape(runID)+"/cancel", map[string]any{"reason": "cancelled from Forge"})
		return forgeActionDoneMsg{action: "cancel", changeID: runID, note: "✓ Forging run cancelled", err: err}
	})
}

func (m Model) cmdCreateSpace(spaceID string) tea.Cmd {
	id := strings.TrimSpace(spaceID)
	if m.client == nil || id == "" {
		return nil
	}
	client := m.client
	return withTimeoutCmd(15*time.Second, func(ctx context.Context) tea.Msg {
		p, err := client.CreateProject(ctx, brain.Project{
			ID:            id,
			Name:          id,
			Stage:         brain.StageBuilding,
			DefaultBranch: "main",
		})
		if err != nil {
			return spaceCreatedMsg{err: err}
		}
		if p == nil {
			return spaceCreatedMsg{project: brain.Project{ID: id, Name: id, Stage: brain.StageBuilding, DefaultBranch: "main"}}
		}
		return spaceCreatedMsg{project: *p}
	})
}

func sanitizeSpaceSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.':
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == ' ':
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	return strings.Trim(b.String(), "-.")
}
