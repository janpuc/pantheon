package tui

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode"
)

// LocalContextFile describes one local file attached via @path for a Stream turn.
type LocalContextFile struct {
	Path       string `json:"path"`
	ArtifactID string `json:"artifact_id"`
	SHA256     string `json:"sha256,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
}

// LocalContext captures optional local workspace metadata sent with POST /api/v1/stream/chat.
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

// ResolvedLocalFile holds one resolved on-disk file referenced by an @token in a prompt.
type ResolvedLocalFile struct {
	DisplayPath string
	AbsPath     string
	SHA256      string
	SizeBytes   int64
}

var defaultIgnoredDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"dist":         true,
	"build":        true,
	"vendor":       true,
	".next":        true,
	".cache":       true,
	"target":       true,
	"__pycache__":  true,
	".venv":        true,
}

type gitignoreRule struct {
	pattern string
	dirOnly bool
	anchored bool
	negated bool
}

func loadGitignoreRules(dir string) []gitignoreRule {
	raw, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		return nil
	}
	var rules []gitignoreRule
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := gitignoreRule{}
		if strings.HasPrefix(line, "!") {
			r.negated = true
			line = strings.TrimPrefix(line, "!")
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		if strings.HasPrefix(line, "/") {
			r.anchored = true
			line = strings.TrimPrefix(line, "/")
		}
		if line == "" {
			continue
		}
		r.pattern = line
		rules = append(rules, r)
	}
	return rules
}

func matchesGitignore(relSlash string, isDir bool, rules []gitignoreRule) bool {
	if len(rules) == 0 {
		return false
	}
	base := path.Base(relSlash)
	ignored := false
	for _, r := range rules {
		if r.dirOnly && !isDir {
			continue
		}
		matched := false
		if strings.HasPrefix(r.pattern, "**/") {
			sub := strings.TrimPrefix(r.pattern, "**/")
			if ok, _ := path.Match(sub, base); ok {
				matched = true
			} else if ok, _ := path.Match(sub, relSlash); ok {
				matched = true
			}
		} else if r.anchored || strings.Contains(r.pattern, "/") {
			if ok, _ := path.Match(r.pattern, relSlash); ok {
				matched = true
			} else if isDir && strings.HasPrefix(relSlash, r.pattern+"/") {
				matched = true
			}
		} else {
			if ok, _ := path.Match(r.pattern, base); ok {
				matched = true
			}
		}
		if matched {
			ignored = !r.negated
		}
	}
	return ignored
}

// ScanWorkspaceFiles walks root respecting .gitignore and standard build/cache exclusions,
// returning up to maxEntries relative forward-slash paths (directories end with "/").
func ScanWorkspaceFiles(root string, maxEntries int) []string {
	if strings.TrimSpace(root) == "" {
		return nil
	}
	if maxEntries <= 0 {
		maxEntries = 4000
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil
	}
	st, err := os.Stat(absRoot)
	if err != nil || !st.IsDir() {
		return nil
	}
	rootRules := loadGitignoreRules(absRoot)
	out := make([]string, 0, 256)
	errLimit := fmt.Errorf("limit reached")

	_ = filepath.WalkDir(absRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if p == absRoot {
			return nil
		}
		name := d.Name()
		isDir := d.IsDir()
		if isDir && defaultIgnoredDirs[name] {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(absRoot, p)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if matchesGitignore(relSlash, isDir, rootRules) {
			if isDir {
				return filepath.SkipDir
			}
			return nil
		}
		if isDir {
			out = append(out, relSlash+"/")
		} else {
			out = append(out, relSlash)
		}
		if len(out) >= maxEntries {
			return errLimit
		}
		return nil
	})

	sort.Slice(out, func(i, j int) bool {
		di := strings.Count(strings.TrimSuffix(out[i], "/"), "/")
		dj := strings.Count(strings.TrimSuffix(out[j], "/"), "/")
		if di != dj {
			return di < dj
		}
		return out[i] < out[j]
	})
	return out
}

// IsBeyondPinnedQuery reports whether an @query explicitly traverses outside the pinned root.
func IsBeyondPinnedQuery(query string) bool {
	return strings.HasPrefix(query, "../") || query == ".." ||
		strings.HasPrefix(query, "~/") || query == "~" ||
		strings.HasPrefix(query, "/")
}

// ListBeyondPinnedDir dynamically lists matching entries for explicit @../, @~/, or @/ paths.
func ListBeyondPinnedDir(query, pinnedDir string, limit int) []string {
	if limit <= 0 {
		limit = 24
	}
	if !IsBeyondPinnedQuery(query) {
		return nil
	}

	raw := query
	if raw == "~" {
		raw = "~/"
	} else if raw == ".." {
		raw = "../"
	}

	// Split into directory prefix (preserving user's display prefix) and basename filter.
	slashIdx := strings.LastIndex(raw, "/")
	dirPrefix := ""
	baseFilter := ""
	if slashIdx >= 0 {
		dirPrefix = raw[:slashIdx+1]
		baseFilter = raw[slashIdx+1:]
	} else {
		dirPrefix = raw + "/"
	}

	fsDir := resolveUserPath(dirPrefix, pinnedDir)
	if fsDir == "" {
		return nil
	}
	entries, err := os.ReadDir(fsDir)
	if err != nil {
		return nil
	}

	showHidden := strings.HasPrefix(baseFilter, ".")
	var candidates []string
	for _, ent := range entries {
		name := ent.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if ent.IsDir() && defaultIgnoredDirs[name] && !strings.HasPrefix(strings.ToLower(name), strings.ToLower(baseFilter)) {
			continue
		}
		item := dirPrefix + name
		if ent.IsDir() {
			item += "/"
		}
		candidates = append(candidates, item)
	}
	if baseFilter == "" {
		sort.Strings(candidates)
		if len(candidates) > limit {
			candidates = candidates[:limit]
		}
		return candidates
	}
	return RankWorkspaceMatches(candidates, raw, limit)
}

// RankWorkspaceMatches scores and returns top matching file/directory paths for an @query.
func RankWorkspaceMatches(entries []string, query string, limit int) []string {
	if limit <= 0 {
		limit = 6
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		if len(entries) <= limit {
			out := make([]string, len(entries))
			copy(out, entries)
			return out
		}
		out := make([]string, limit)
		copy(out, entries[:limit])
		return out
	}

	type scored struct {
		path  string
		score int
	}
	var matches []scored
	for _, e := range entries {
		if s := fuzzyPathScore(e, q); s > 0 {
			matches = append(matches, scored{path: e, score: s})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		if len(matches[i].path) != len(matches[j].path) {
			return len(matches[i].path) < len(matches[j].path)
		}
		return matches[i].path < matches[j].path
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m.path
	}
	return out
}

func fuzzyPathScore(candidate, qLower string) int {
	clean := strings.TrimSuffix(candidate, "/")
	low := strings.ToLower(clean)
	base := strings.ToLower(path.Base(clean))

	switch {
	case low == qLower || base == qLower:
		return 1000
	case strings.HasPrefix(low, qLower):
		return 820 - minInt(100, len(low)-len(qLower))
	case strings.HasPrefix(base, qLower):
		return 700 - minInt(100, len(base)-len(qLower))
	case strings.Contains(base, qLower):
		return 560 - minInt(100, strings.Index(base, qLower)*4)
	case strings.Contains(low, qLower):
		return 420 - minInt(100, strings.Index(low, qLower)*2)
	}

	// Ordered fuzzy subsequence match across full path (rune-indexed for full UTF-8 safety).
	qi := 0
	qRunes := []rune(qLower)
	lowRunes := []rune(low)
	score := 180
	prevIdx := -2
	for i, r := range lowRunes {
		if qi < len(qRunes) && r == qRunes[qi] {
			if i == prevIdx+1 {
				score += 12
			}
			if i == 0 || lowRunes[i-1] == '/' || lowRunes[i-1] == '_' || lowRunes[i-1] == '-' || lowRunes[i-1] == '.' {
				score += 18
			}
			prevIdx = i
			qi++
		}
	}
	if qi != len(qRunes) {
		return 0
	}
	score -= minInt(80, len(lowRunes)/2)
	if score < 1 {
		score = 1
	}
	return score
}

// ExtractActiveAtToken finds an active @path (or @"path with spaces) token ending at or containing cursorIdx.
// Only triggers at start of input or when immediately preceded by whitespace (never inside emails).
func ExtractActiveAtToken(text string, cursorIdx int) (start, end int, query string, ok bool) {
	if len(text) == 0 {
		return 0, 0, "", false
	}
	if cursorIdx < 0 {
		cursorIdx = 0
	}
	if cursorIdx > len(text) {
		cursorIdx = len(text)
	}
	// Support active unclosed quoted token @"dir with spaces/file before cursor.
	if qIdx := strings.LastIndex(text[:cursorIdx], `@"`); qIdx >= 0 {
		if (qIdx == 0 || unicode.IsSpace(rune(text[qIdx-1]))) && !strings.Contains(text[qIdx+2:cursorIdx], `"`) {
			endIdx := cursorIdx
			if closeRel := strings.IndexByte(text[cursorIdx:], '"'); closeRel >= 0 {
				endIdx = cursorIdx + closeRel + 1
			}
			return qIdx, endIdx, text[qIdx+2 : cursorIdx], true
		}
	}
	start = cursorIdx
	for start > 0 {
		r := rune(text[start-1])
		if unicode.IsSpace(r) {
			break
		}
		start--
	}
	end = cursorIdx
	for end < len(text) {
		r := rune(text[end])
		if unicode.IsSpace(r) {
			break
		}
		end++
	}
	if start >= end || text[start] != '@' {
		return 0, 0, "", false
	}
	if start > 0 && !unicode.IsSpace(rune(text[start-1])) {
		return 0, 0, "", false
	}
	return start, end, text[start+1 : end], true
}

// ExtractReferencedLocalFiles resolves every valid on-disk @path and @"path with spaces" reference in text.
// Non-existent tokens (such as handles or emails) and directories are skipped cleanly.
func ExtractReferencedLocalFiles(text, pinnedDir string) []ResolvedLocalFile {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var out []ResolvedLocalFile
	seen := make(map[string]bool)

	i := 0
	for i < len(text) {
		for i < len(text) && unicode.IsSpace(rune(text[i])) {
			i++
		}
		if i >= len(text) {
			break
		}
		var rawRef string
		quoted := false
		if text[i] == '@' && i+1 < len(text) && text[i+1] == '"' {
			closeRel := strings.IndexByte(text[i+2:], '"')
			if closeRel >= 0 {
				rawRef = text[i+2 : i+2+closeRel]
				quoted = true
				i = i + 2 + closeRel + 1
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
			tok := text[start:i]
			if !strings.HasPrefix(tok, "@") || len(tok) < 2 {
				continue
			}
			rawRef = tok[1:]
		}
		if rawRef == "" {
			continue
		}
		absPath, displayPath, ok := resolveExistingFileRef(rawRef, pinnedDir)
		if !ok && !quoted {
			// Retry trimming common sentence-ending punctuation like ",.;:)?!"
			trimmed := strings.TrimRight(rawRef, ",.;:)?!\"'`")
			if trimmed == "" || trimmed == rawRef {
				continue
			}
			absPath, displayPath, ok = resolveExistingFileRef(trimmed, pinnedDir)
			if !ok {
				continue
			}
		}
		if !ok || seen[absPath] {
			continue
		}
		sum, size, err := fileSHA256AndSize(absPath)
		if err != nil {
			continue
		}
		seen[absPath] = true
		out = append(out, ResolvedLocalFile{
			DisplayPath: displayPath,
			AbsPath:     absPath,
			SHA256:      sum,
			SizeBytes:   size,
		})
	}
	return out
}

func resolveExistingFileRef(ref, pinnedDir string) (absPath, displayPath string, ok bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasSuffix(ref, "/") {
		return "", "", false
	}
	// Require pinnedDir unless ref is an explicit ~, /, or ../ path.
	if pinnedDir == "" && !IsBeyondPinnedQuery(ref) {
		return "", "", false
	}
	candidate := resolveUserPath(ref, pinnedDir)
	if candidate == "" {
		return "", "", false
	}
	st, err := os.Stat(candidate)
	if err != nil || st.IsDir() {
		return "", "", false
	}
	abs, err := filepath.Abs(candidate)
	if err != nil {
		return "", "", false
	}
	return abs, filepath.ToSlash(ref), true
}

func resolveUserPath(raw, baseDir string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		if p == "~" {
			return home
		}
		return filepath.Join(home, p[2:])
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	if strings.TrimSpace(baseDir) != "" {
		return filepath.Clean(filepath.Join(baseDir, p))
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return filepath.Clean(filepath.Join(cwd, p))
}

// ExpandAndValidateDir resolves raw (supporting ~, relative, or absolute paths) and verifies it is a directory.
func ExpandAndValidateDir(raw, baseDir string) (string, error) {
	resolved := resolveUserPath(raw, baseDir)
	if resolved == "" {
		return "", fmt.Errorf("empty directory path")
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", abs)
	}
	return abs, nil
}

// ShortenLocalPath formats an absolute local path cleanly with ~ prefix for the TUI footer.
func ShortenLocalPath(absPath string) string {
	p := strings.TrimSpace(absPath)
	if p == "" {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+string(filepath.Separator)) {
			p = "~" + p[len(home):]
		}
	}
	p = filepath.ToSlash(p)
	if len(p) <= 34 {
		return p
	}
	parts := strings.Split(p, "/")
	if len(parts) >= 4 {
		return parts[0] + "/.../" + parts[len(parts)-2] + "/" + parts[len(parts)-1]
	}
	return truncateStr(p, 34)
}

// DetectLocalGitBranch reads .git/HEAD walking upward from dir (0ms, no subprocess).
func DetectLocalGitBranch(dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	cur, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	for {
		headPath := filepath.Join(cur, ".git", "HEAD")
		if b, err := os.ReadFile(headPath); err == nil {
			line := strings.TrimSpace(string(b))
			const refPrefix = "ref: refs/heads/"
			if strings.HasPrefix(line, refPrefix) {
				return strings.TrimPrefix(line, refPrefix)
			}
			if len(line) >= 7 {
				return line[:7]
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

// BuildLocalContext constructs the local_context envelope for POST /api/v1/stream/chat.
func BuildLocalContext(pinnedDir string, files []LocalContextFile) *LocalContext {
	return BuildLocalContextWithBridge("", false, pinnedDir, files)
}

// BuildLocalContextWithBridge constructs the local_context envelope with optional active WS bridge info.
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
		SessionID:       strings.TrimSpace(sessionID),
		PinnedDir:       pinnedDir,
		OS:              runtime.GOOS,
		Arch:            runtime.GOARCH,
		Shell:           shellShort,
		ShellBin:        shellBin,
		GitBranch:       DetectLocalGitBranch(pinnedDir),
		BridgeConnected: bridgeConnected,
		Files:           files,
	}
}

func fileSHA256AndSize(absPath string) (string, int64, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
