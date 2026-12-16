package tui

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
)

func FormatOSC8Link(targetURL, label string) string {
	t := strings.TrimSpace(targetURL)
	return pick(t == "", label, fmt.Sprintf("\x1b]8;;%s\x1b\\%s\x1b]8;;\x1b\\", t, label))
}

func ArtifactDownloadURL(baseURL, idOrPath string) string {
	base, s := strings.TrimRight(strings.TrimSpace(baseURL), "/"), strings.TrimSpace(idOrPath)
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	if strings.HasPrefix(s, "/api/v1/artifacts/") {
		if !strings.HasSuffix(s, "/download") {
			s = strings.TrimRight(s, "/") + "/download"
		}
		return base + s
	}
	if rawID := strings.Trim(strings.TrimPrefix(s, "artifact://"), "/"); rawID != "" {
		return base + "/api/v1/artifacts/" + rawID + "/download"
	}
	return ""
}

func RenderArtifactChip(baseURL string, a brain.Artifact) string {
	dlURL := defaultIfEmpty(ArtifactDownloadURL(baseURL, a.DownloadURL), ArtifactDownloadURL(baseURL, a.ID))
	return FormatOSC8Link(dlURL, fmt.Sprintf("%s (%s)", a.Filename, FormatBytes(a.SizeBytes)))
}

var (
	artifactRefRe    = regexp.MustCompile(`(artifact://[A-Za-z0-9_-]{8,}|/api/v1/artifacts/[A-Za-z0-9_-]{8,}/download)`)
	osc8LinkRe       = regexp.MustCompile(`\x1b\]8;;([^\x07\x1b]+)(?:\x07|\x1b\\)(.*?)\x1b\]8;;(?:\x07|\x1b\\)`)
	httpURLRe        = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `)\]]+`)
	localPathCandRe  = regexp.MustCompile(`(?:^|[\s(` + "`" + `"'\[])((?:~\/|\/|\.\/)?[A-Za-z0-9._-]+(?:\/[A-Za-z0-9._-]+)*\.[A-Za-z0-9]{1,10})(?:$|[\s),.:;'"` + "`" + `\]])`)
	artifactPathIDRe = regexp.MustCompile(`/api/v1/artifacts/([A-Za-z0-9_-]{8,})/download`)
)

func LinkifyArtifacts(text, baseURL string) string {
	if strings.TrimSpace(baseURL) == "" || text == "" {
		return text
	}
	return artifactRefRe.ReplaceAllStringFunc(text, func(match string) string {
		if dlURL := ArtifactDownloadURL(baseURL, match); dlURL != "" {
			return FormatOSC8Link(dlURL, match)
		}
		return match
	})
}

func ExtractDroppedFilePaths(pasted string) []string {
	tokens := splitShellPaths(strings.TrimSpace(pasted))
	if len(tokens) == 0 {
		return nil
	}
	var files []string
	seen := make(map[string]bool)
	for _, tok := range tokens {
		p := strings.TrimSpace(tok)
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "file://") {
			if u, err := url.Parse(p); err == nil && u.Path != "" {
				p = u.Path
			}
		}
		abs, ok := resolveExistingFile(p, "", true)
		if !ok {
			return nil
		}
		if !seen[abs] {
			seen[abs], files = true, append(files, abs)
		}
	}
	return files
}

func splitShellPaths(s string) []string {
	var tokens []string
	var cur strings.Builder
	var inSingle, inDouble, escaped bool
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\' && !inSingle:
			escaped = true
		case r == '\'' && !inDouble:
			inSingle = !inSingle
		case r == '"' && !inSingle:
			inDouble = !inDouble
		case (r == ' ' || r == '\t' || r == '\n' || r == '\r') && !inSingle && !inDouble:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return tokens
}

func FormatBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

type LinkHit struct {
	Line, StartCol, EndCol int
	Kind, Target, Label    string
}

func resolveExistingFile(cand, pinnedDir string, allowCwdFallback bool) (string, bool) {
	c := strings.TrimSpace(cand)
	if c == "" || strings.HasSuffix(c, "/") || strings.HasPrefix(c, "http://") || strings.HasPrefix(c, "https://") || strings.HasPrefix(c, "artifact://") {
		return "", false
	}
	if !allowCwdFallback && strings.TrimSpace(pinnedDir) == "" && !IsBeyondPinnedQuery(c) && !filepath.IsAbs(c) {
		return "", false
	}
	resolved := resolveUserPath(c, pinnedDir)
	if info, err := os.Stat(resolved); resolved == "" || err != nil || info.IsDir() {
		return "", false
	}
	if abs, err := filepath.Abs(resolved); err == nil {
		return abs, true
	}
	return resolved, true
}

func mapOutsideOSC8(s string, fn func(string) string) string {
	if s == "" || !strings.Contains(s, "\x1b]8;;") {
		return fn(s)
	}
	locs := osc8LinkRe.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return fn(s)
	}
	var b strings.Builder
	pos := 0
	for _, loc := range locs {
		if loc[0] > pos {
			b.WriteString(fn(s[pos:loc[0]]))
		}
		b.WriteString(s[loc[0]:loc[1]])
		pos = loc[1]
	}
	if pos < len(s) {
		b.WriteString(fn(s[pos:]))
	}
	return b.String()
}

func LinkifyStreamContent(text, baseURL, pinnedDir string) string {
	if text == "" {
		return ""
	}
	out := mapOutsideOSC8(LinkifyArtifacts(text, baseURL), func(seg string) string {
		return httpURLRe.ReplaceAllStringFunc(seg, func(match string) string {
			if trimmed := strings.TrimRight(match, ".,;:!?"); trimmed != "" {
				return FormatOSC8Link(trimmed, trimmed) + match[len(trimmed):]
			}
			return match
		})
	})
	if strings.TrimSpace(pinnedDir) == "" && !strings.Contains(out, "/") {
		return out
	}
	return mapOutsideOSC8(out, func(seg string) string {
		locs := localPathCandRe.FindAllStringSubmatchIndex(seg, -1)
		if len(locs) == 0 {
			return seg
		}
		var b strings.Builder
		pos := 0
		for _, loc := range locs {
			if loc[2] < pos {
				continue
			}
			cand := seg[loc[2]:loc[3]]
			if abs, ok := resolveExistingFile(cand, pinnedDir, false); ok {
				b.WriteString(seg[pos:loc[2]])
				b.WriteString(FormatOSC8Link((&url.URL{Scheme: "file", Path: abs}).String(), cand))
				pos = loc[3]
			}
		}
		b.WriteString(seg[pos:])
		return b.String()
	})
}

func ExtractRenderedLinks(renderedDoc, baseURL, pinnedDir string) []LinkHit {
	if renderedDoc == "" {
		return nil
	}
	var hits []LinkHit
	for lineIdx, line := range strings.Split(renderedDoc, "\n") {
		if !strings.Contains(line, "\x1b]8;;") {
			continue
		}
		for _, loc := range osc8LinkRe.FindAllStringSubmatchIndex(line, -1) {
			rawLabel := line[loc[4]:loc[5]]
			if plainLabel, labelW := strings.TrimSpace(ansi.Strip(rawLabel)), ansi.StringWidth(rawLabel); plainLabel != "" && labelW > 0 {
				if kind, resolved := classifyLinkTarget(line[loc[2]:loc[3]], baseURL, pinnedDir); kind != "" {
					startCol := ansi.StringWidth(line[:loc[0]])
					hits = append(hits, LinkHit{lineIdx, startCol, startCol + labelW, kind, resolved, plainLabel})
				}
			}
		}
	}
	return hits
}

func classifyLinkTarget(target, baseURL, pinnedDir string) (kind, resolved string) {
	t := strings.TrimSpace(target)
	switch {
	case t == "":
		return "", ""
	case strings.HasPrefix(t, "artifact://"):
		return "artifact", strings.TrimPrefix(t, "artifact://")
	case strings.HasPrefix(t, "file://"):
		if u, err := url.Parse(t); err == nil && u.Path != "" {
			return "file", u.Path
		}
	case strings.HasPrefix(t, "http://") || strings.HasPrefix(t, "https://"):
		if m := artifactPathIDRe.FindStringSubmatch(t); len(m) == 2 && (baseURL == "" || strings.HasPrefix(t, strings.TrimRight(baseURL, "/"))) {
			return "artifact", m[1]
		}
		return "url", t
	case strings.HasPrefix(t, "/api/v1/artifacts/"):
		if m := artifactPathIDRe.FindStringSubmatch(t); len(m) == 2 {
			return "artifact", m[1]
		}
	}
	if abs, ok := resolveExistingFile(t, pinnedDir, false); ok {
		return "file", abs
	}
	return "", ""
}

func uniqueDestInDir(dir, filename string) string {
	clean := filepath.Base(strings.TrimSpace(strings.ReplaceAll(filename, `\`, "/")))
	if clean == "" || clean == "." || clean == ".." || clean == "/" {
		clean = "pantheon-artifact"
	}
	clean = strings.Map(func(r rune) rune { return pick(r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':', '_', r) }, clean)
	cand := filepath.Join(dir, clean)
	if _, err := os.Stat(cand); os.IsNotExist(err) {
		return cand
	}
	ext := filepath.Ext(clean)
	stem := strings.TrimSuffix(clean, ext)
	for i := 2; i < 1000; i++ {
		next := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, i, ext))
		if _, err := os.Stat(next); os.IsNotExist(err) {
			return next
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, time.Now().Unix(), ext))
}

func UniqueDownloadDest(filename string) string {
	dir := os.TempDir()
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if dl := filepath.Join(home, "Downloads"); os.MkdirAll(dl, 0o755) == nil {
			dir = dl
		}
	}
	return uniqueDestInDir(dir, filename)
}

func UniqueCwdDownloadDest(filename string) string {
	if wd, err := os.Getwd(); err == nil && strings.TrimSpace(wd) != "" {
		return uniqueDestInDir(wd, filename)
	}
	return UniqueDownloadDest(filename)
}

var openLocalTargetFn = func(target string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if runtime.GOOS == "darwin" {
		return exec.CommandContext(ctx, "open", target).Start()
	}
	if p, err := exec.LookPath("xdg-open"); err == nil {
		return exec.CommandContext(ctx, p, target).Start()
	}
	return fmt.Errorf("no opener available for %s", target)
}

// ComposerAttachment represents one inline atomic file attachment token inside the Stream composer.
type ComposerAttachment struct {
	ID        int
	LocalPath string
	Filename  string
	SizeBytes int64
	Artifact  *brain.Artifact
	Uploading bool
}

func (a ComposerAttachment) Token() string {
	name := defaultIfEmpty(a.Filename, defaultIfEmpty(filepath.Base(a.LocalPath), "file"))
	return fmt.Sprintf("[#%d %s]", a.ID, name)
}

var (
	inlineAttachTokenRe    = regexp.MustCompile(`\[#(\d+)\s+([^\]]+)\]`)
	expandedInlineAttachRe = regexp.MustCompile(`\[Attachment #\d+:\s*([^\(\]]+?)(?:\s*\((artifact://[A-Za-z0-9_-]{8,})\))?\]`)
)

func indexAttachmentsByID(atts []ComposerAttachment) map[int]ComposerAttachment {
	m := make(map[int]ComposerAttachment, len(atts))
	for _, a := range atts {
		m[a.ID] = a
	}
	return m
}

func renderInlineTokenSpans(line, sentinel string, re *regexp.Regexp, baseStyle lipgloss.Style, renderMatch func([]int) (string, bool)) string {
	if !strings.Contains(line, sentinel) {
		return baseStyle.Render(line)
	}
	locs := re.FindAllStringSubmatchIndex(line, -1)
	if len(locs) == 0 {
		return baseStyle.Render(line)
	}
	var b strings.Builder
	pos := 0
	for _, loc := range locs {
		repl, ok := renderMatch(loc)
		if !ok {
			continue
		}
		if loc[0] > pos {
			b.WriteString(baseStyle.Render(line[pos:loc[0]]))
		}
		b.WriteString(repl)
		pos = loc[1]
	}
	if pos < len(line) {
		b.WriteString(baseStyle.Render(line[pos:]))
	}
	return b.String()
}

func styleComposerLineWithAttachments(line string, baseStyle lipgloss.Style, theme Theme, atts []ComposerAttachment, armedID, frame int) string {
	if len(atts) == 0 {
		return baseStyle.Render(line)
	}
	byID := indexAttachmentsByID(atts)
	return renderInlineTokenSpans(line, "[#", inlineAttachTokenRe, baseStyle, func(loc []int) (string, bool) {
		id, err := strconv.Atoi(line[loc[2]:loc[3]])
		att, ok := byID[id]
		if err != nil || !ok {
			return "", false
		}
		switch {
		case att.ID == armedID:
			return theme.BadgeErr.Render(fmt.Sprintf("[#%d %s ×]", att.ID, att.Filename)), true
		case att.Uploading:
			return theme.RenderUploadingToken(att.ID, att.Filename, frame), true
		default:
			return theme.LuminousBold.Render(att.Token()), true
		}
	})
}

func trailingInlineAttachmentAtEnd(val string, atts []ComposerAttachment) (ComposerAttachment, int, bool) {
	trimmed := strings.TrimRight(val, " ")
	if val == "" || len(atts) == 0 || len(val)-len(trimmed) > 1 {
		return ComposerAttachment{}, -1, false
	}
	for _, a := range atts {
		if tok := a.Token(); strings.HasSuffix(trimmed, tok) {
			return a, len(trimmed) - len(tok), true
		}
	}
	return ComposerAttachment{}, -1, false
}

func removeInlineToken(val, tok string) string {
	idx := strings.Index(val, tok)
	if tok == "" || idx < 0 {
		return val
	}
	before, after := val[:idx], val[idx+len(tok):]
	switch {
	case strings.HasSuffix(before, " ") && strings.HasPrefix(after, " "), before == "" && strings.HasPrefix(after, " "):
		after = after[1:]
	case after == "" && strings.HasSuffix(before, " "):
		before = before[:len(before)-1]
	}
	return before + after
}

func expandInlineComposerAttachments(rawText string, atts []ComposerAttachment, pending []brain.Artifact) (llmPrompt, displayPrompt string, attached []brain.Artifact) {
	byID, seen := indexAttachmentsByID(atts), make(map[string]bool)
	addArt := func(a brain.Artifact) {
		if a.ID != "" && seen[a.ID] {
			return
		}
		if a.ID != "" {
			seen[a.ID] = true
		}
		attached = append(attached, a)
	}
	llmPrompt = inlineAttachTokenRe.ReplaceAllStringFunc(rawText, func(match string) string {
		if sub := inlineAttachTokenRe.FindStringSubmatch(match); len(sub) >= 3 {
			if id, err := strconv.Atoi(sub[1]); err == nil {
				if att, ok := byID[id]; ok {
					if att.Artifact != nil {
						addArt(*att.Artifact)
						if ref := att.Artifact.ID; ref != "" {
							return fmt.Sprintf("[Attachment #%d: %s (%s)]", att.ID, att.Filename, pick(strings.HasPrefix(ref, "artifact://"), ref, "artifact://"+ref))
						}
					}
					return fmt.Sprintf("[Attachment #%d: %s]", att.ID, att.Filename)
				}
			}
		}
		return match
	})
	for _, p := range pending {
		addArt(p)
	}
	return strings.TrimSpace(llmPrompt), strings.TrimSpace(rawText), attached
}

func findInlineTokenRuneBounds(val string, atts []ComposerAttachment) [][2]int {
	if val == "" || len(atts) == 0 || !strings.Contains(val, "[#") {
		return nil
	}
	byID := indexAttachmentsByID(atts)
	var out [][2]int
	for _, loc := range inlineAttachTokenRe.FindAllStringSubmatchIndex(val, -1) {
		if id, err := strconv.Atoi(val[loc[2]:loc[3]]); err == nil {
			if _, ok := byID[id]; ok {
				out = append(out, [2]int{len([]rune(val[:loc[0]])), len([]rune(val[:loc[1]]))})
			}
		}
	}
	return out
}

func renderUserBandPromptWithAttachmentPills(line, baseURL string, textStyle, chipStyle lipgloss.Style) string {
	return renderInlineTokenSpans(line, "[Attachment #", expandedInlineAttachRe, textStyle, func(loc []int) (string, bool) {
		pill := chipStyle.Render(defaultIfEmpty(line[loc[2]:loc[3]], "attachment"))
		if loc[4] >= 0 && loc[5] > loc[4] {
			if dlURL := ArtifactDownloadURL(baseURL, line[loc[4]:loc[5]]); dlURL != "" {
				pill = FormatOSC8Link(dlURL, pill)
			}
		}
		return pill, true
	})
}

type LocalContextFile struct {
	Path       string `json:"path"`
	ArtifactID string `json:"artifact_id"`
	SHA256     string `json:"sha256,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
}

type LocalContext struct {
	SessionID       string             `json:"session_id,omitempty"`
	PinnedDir       string             `json:"pinned_dir,omitempty"`
	OS              string             `json:"os,omitempty"`
	Arch            string             `json:"arch,omitempty"`
	Shell           string             `json:"shell,omitempty"`
	ShellBin        string             `json:"shell_bin,omitempty"`
	GitBranch       string             `json:"git_branch,omitempty"`
	BridgeConnected bool               `json:"bridge_connected,omitempty"`
	Files           []LocalContextFile `json:"files,omitempty"`
}

type ResolvedLocalFile struct {
	DisplayPath, AbsPath, SHA256 string
	SizeBytes                    int64
}

var defaultIgnoredDirs = map[string]bool{
	".git": true, "node_modules": true, "dist": true, "build": true, "vendor": true,
	".next": true, ".cache": true, "target": true, "__pycache__": true, ".venv": true,
}

type gitignoreRule struct {
	pattern                   string
	dirOnly, anchored, negate bool
}

func loadGitignoreRules(dir string) []gitignoreRule {
	raw, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		return nil
	}
	var rules []gitignoreRule
	for line := range strings.SplitSeq(string(raw), "\n") {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var r gitignoreRule
		if line, r.negate = strings.CutPrefix(line, "!"); strings.HasSuffix(line, "/") {
			r.dirOnly, line = true, strings.TrimSuffix(line, "/")
		}
		if line, r.anchored = strings.CutPrefix(line, "/"); line != "" {
			r.pattern = line
			rules = append(rules, r)
		}
	}
	return rules
}

func matchesGitignore(relSlash string, isDir bool, rules []gitignoreRule) bool {
	base, ignored := path.Base(relSlash), false
	for _, r := range rules {
		if r.dirOnly && !isDir {
			continue
		}
		var matched bool
		switch {
		case strings.HasPrefix(r.pattern, "**/"):
			sub := strings.TrimPrefix(r.pattern, "**/")
			ok1, _ := path.Match(sub, base)
			ok2, _ := path.Match(sub, relSlash)
			matched = ok1 || ok2
		case r.anchored || strings.Contains(r.pattern, "/"):
			ok1, _ := path.Match(r.pattern, relSlash)
			matched = ok1 || (isDir && strings.HasPrefix(relSlash, r.pattern+"/"))
		default:
			matched, _ = path.Match(r.pattern, base)
		}
		if matched {
			ignored = !r.negate
		}
	}
	return ignored
}

func ScanWorkspaceFiles(root string, maxEntries int) []string {
	if strings.TrimSpace(root) == "" {
		return nil
	}
	maxEntries = pick(maxEntries > 0, maxEntries, 4000)
	absRoot, err := filepath.Abs(root)
	if st, serr := os.Stat(absRoot); err != nil || serr != nil || !st.IsDir() {
		return nil
	}
	rootRules, out, errLimit := loadGitignoreRules(absRoot), make([]string, 0, 256), fmt.Errorf("limit")
	_ = filepath.WalkDir(absRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return pick(d != nil && d.IsDir(), filepath.SkipDir, nil)
		}
		if p == absRoot {
			return nil
		}
		isDir := d.IsDir()
		if isDir && defaultIgnoredDirs[d.Name()] {
			return filepath.SkipDir
		}
		rel, rerr := filepath.Rel(absRoot, p)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if matchesGitignore(relSlash, isDir, rootRules) {
			return pick(isDir, filepath.SkipDir, nil)
		}
		if out = append(out, relSlash+pick(isDir, "/", "")); len(out) >= maxEntries {
			return errLimit
		}
		return nil
	})
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(cmp.Compare(strings.Count(strings.TrimSuffix(a, "/"), "/"), strings.Count(strings.TrimSuffix(b, "/"), "/")), cmp.Compare(a, b))
	})
	return out
}

func IsBeyondPinnedQuery(query string) bool {
	return query == ".." || query == "~" || strings.HasPrefix(query, "../") || strings.HasPrefix(query, "~/") || strings.HasPrefix(query, "/")
}

func ListBeyondPinnedDir(query, pinnedDir string, limit int) []string {
	limit = pick(limit > 0, limit, 24)
	if !IsBeyondPinnedQuery(query) {
		return nil
	}
	raw := query + pick(query == "~" || query == "..", "/", "")
	dirPrefix, baseFilter := raw+"/", ""
	if idx := strings.LastIndex(raw, "/"); idx >= 0 {
		dirPrefix, baseFilter = raw[:idx+1], raw[idx+1:]
	}
	fsDir := resolveUserPath(dirPrefix, pinnedDir)
	entries, err := os.ReadDir(fsDir)
	if fsDir == "" || err != nil {
		return nil
	}
	showHidden := strings.HasPrefix(baseFilter, ".")
	var candidates []string
	for _, ent := range entries {
		name := ent.Name()
		if (!showHidden && strings.HasPrefix(name, ".")) ||
			(ent.IsDir() && defaultIgnoredDirs[name] && !strings.HasPrefix(strings.ToLower(name), strings.ToLower(baseFilter))) {
			continue
		}
		candidates = append(candidates, dirPrefix+name+pick(ent.IsDir(), "/", ""))
	}
	if baseFilter == "" {
		slices.Sort(candidates)
		return candidates[:min(len(candidates), limit)]
	}
	return RankWorkspaceMatches(candidates, raw, limit)
}

func RankWorkspaceMatches(entries []string, query string, limit int) []string {
	limit, q := pick(limit > 0, limit, 6), strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return slices.Clone(entries[:min(len(entries), limit)])
	}
	type scored struct {
		path  string
		score int
	}
	var matches []scored
	for _, e := range entries {
		if s := fuzzyPathScore(e, q); s > 0 {
			matches = append(matches, scored{e, s})
		}
	}
	slices.SortFunc(matches, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(len(a.path), len(b.path)), cmp.Compare(a.path, b.path))
	})
	out := make([]string, min(len(matches), limit))
	for i := range out {
		out[i] = matches[i].path
	}
	return out
}

func fuzzyPathScore(candidate, qLower string) int {
	clean := strings.TrimSuffix(candidate, "/")
	low, base := strings.ToLower(clean), strings.ToLower(path.Base(clean))
	switch {
	case low == qLower || base == qLower:
		return 1000
	case strings.HasPrefix(low, qLower):
		return 820 - min(100, len(low)-len(qLower))
	case strings.HasPrefix(base, qLower):
		return 700 - min(100, len(base)-len(qLower))
	case strings.Contains(base, qLower):
		return 560 - min(100, strings.Index(base, qLower)*4)
	case strings.Contains(low, qLower):
		return 420 - min(100, strings.Index(low, qLower)*2)
	}
	qi, qRunes, lowRunes, score, prevIdx := 0, []rune(qLower), []rune(low), 180, -2
	for i, r := range lowRunes {
		if qi < len(qRunes) && r == qRunes[qi] {
			if i == prevIdx+1 {
				score += 12
			}
			if i == 0 || strings.ContainsRune("/_-.", lowRunes[i-1]) {
				score += 18
			}
			prevIdx, qi = i, qi+1
		}
	}
	return pick(qi != len(qRunes), 0, max(1, score-min(80, len(lowRunes)/2)))
}

func ExtractActiveAtToken(text string, cursorIdx int) (start, end int, query string, ok bool) {
	if len(text) == 0 {
		return 0, 0, "", false
	}
	cursorIdx = max(0, min(len(text), cursorIdx))
	if qIdx := strings.LastIndex(text[:cursorIdx], `@"`); qIdx >= 0 && (qIdx == 0 || unicode.IsSpace(rune(text[qIdx-1]))) && !strings.Contains(text[qIdx+2:cursorIdx], `"`) {
		endIdx := cursorIdx
		if closeRel := strings.IndexByte(text[cursorIdx:], '"'); closeRel >= 0 {
			endIdx = cursorIdx + closeRel + 1
		}
		return qIdx, endIdx, text[qIdx+2 : cursorIdx], true
	}
	start, end = cursorIdx, cursorIdx
	for start > 0 && !unicode.IsSpace(rune(text[start-1])) {
		start--
	}
	for end < len(text) && !unicode.IsSpace(rune(text[end])) {
		end++
	}
	if start >= end || text[start] != '@' || (start > 0 && !unicode.IsSpace(rune(text[start-1]))) {
		return 0, 0, "", false
	}
	return start, end, text[start+1 : end], true
}

func ExtractReferencedLocalFiles(text, pinnedDir string) []ResolvedLocalFile {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var out []ResolvedLocalFile
	seen := make(map[string]bool)
	for i := 0; i < len(text); {
		for i < len(text) && unicode.IsSpace(rune(text[i])) {
			i++
		}
		if i >= len(text) {
			break
		}
		rawRef, quoted := "", false
		if text[i] == '@' && i+1 < len(text) && text[i+1] == '"' {
			if closeRel := strings.IndexByte(text[i+2:], '"'); closeRel >= 0 {
				rawRef, quoted, i = text[i+2:i+2+closeRel], true, i+2+closeRel+1
				for i < len(text) && !unicode.IsSpace(rune(text[i])) {
					i++
				}
			}
		}
		if !quoted {
			start := i
			for i < len(text) && !unicode.IsSpace(rune(text[i])) {
				i++
			}
			if tok := text[start:i]; strings.HasPrefix(tok, "@") && len(tok) >= 2 {
				rawRef = tok[1:]
			}
		}
		if rawRef == "" {
			continue
		}
		ref := rawRef
		absPath, ok := resolveExistingFile(ref, pinnedDir, false)
		if !ok && !quoted {
			if trimmed := strings.TrimRight(rawRef, ",.;:)?!\"'`"); trimmed != "" && trimmed != rawRef {
				ref = trimmed
				absPath, ok = resolveExistingFile(ref, pinnedDir, false)
			}
		}
		if ok && !seen[absPath] {
			if f, err := os.Open(absPath); err == nil {
				h := sha256.New()
				n, cerr := io.Copy(h, f)
				_ = f.Close()
				if cerr == nil {
					seen[absPath] = true
					out = append(out, ResolvedLocalFile{filepath.ToSlash(strings.TrimSpace(ref)), absPath, hex.EncodeToString(h.Sum(nil)), n})
				}
			}
		}
	}
	return out
}

func resolveUserPath(raw, baseDir string) string {
	p := strings.TrimSpace(raw)
	switch {
	case p == "":
		return ""
	case p == "~" || strings.HasPrefix(p, "~/"):
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return pick(p == "~", home, filepath.Join(home, strings.TrimPrefix(p, "~/")))
		}
	case filepath.IsAbs(p):
		return filepath.Clean(p)
	case strings.TrimSpace(baseDir) != "":
		return filepath.Clean(filepath.Join(baseDir, p))
	default:
		if cwd, err := os.Getwd(); err == nil {
			return filepath.Clean(filepath.Join(cwd, p))
		}
	}
	return ""
}

func ExpandAndValidateDir(raw, baseDir string) (string, error) {
	resolved := resolveUserPath(raw, baseDir)
	if resolved == "" {
		return "", fmt.Errorf("empty directory path")
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(abs); err != nil {
		return "", err
	} else if !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", abs)
	}
	return abs, nil
}

func ShortenLocalPath(absPath string) string {
	p := strings.TrimSpace(absPath)
	if p == "" {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p == home {
			return "~"
		}
		if rest, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
			p = "~/" + rest
		}
	}
	p = filepath.ToSlash(p)
	if len(p) <= 34 {
		return p
	}
	if parts := strings.Split(p, "/"); len(parts) >= 4 {
		return parts[0] + "/" + clipMarker + "/" + parts[len(parts)-2] + "/" + parts[len(parts)-1]
	}
	return clipText(p, 34)
}

func DetectLocalGitBranch(dir string) string {
	cur, err := filepath.Abs(dir)
	if strings.TrimSpace(dir) == "" || err != nil {
		return ""
	}
	for {
		if b, err := os.ReadFile(filepath.Join(cur, ".git", "HEAD")); err == nil {
			line := strings.TrimSpace(string(b))
			if branch, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
				return branch
			}
			if len(line) >= 7 {
				return line[:7]
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

func BuildLocalContextWithBridge(sessionID string, bridgeConnected bool, pinnedDir string, files []LocalContextFile, shellOverrideOpt ...string) *LocalContext {
	if strings.TrimSpace(pinnedDir) == "" && len(files) == 0 && !bridgeConnected {
		return nil
	}
	override := ""
	if len(shellOverrideOpt) > 0 {
		override = shellOverrideOpt[0]
	}
	shellBin, shellShort := ResolveLocalShell(override)
	return &LocalContext{
		SessionID: strings.TrimSpace(sessionID), PinnedDir: pinnedDir, OS: runtime.GOOS, Arch: runtime.GOARCH,
		Shell: shellShort, ShellBin: shellBin, GitBranch: DetectLocalGitBranch(pinnedDir),
		BridgeConnected: bridgeConnected, Files: files,
	}
}
