package tui

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/janpuc/pantheon/internal/brain"
)

// FormatOSC8Link wraps label in a native terminal OSC 8 hyperlink so Cmd+Click downloads directly.
func FormatOSC8Link(targetURL, label string) string {
	targetURL = strings.TrimSpace(targetURL)
	if targetURL == "" {
		return label
	}
	return fmt.Sprintf("\x1b]8;;%s\x1b\\%s\x1b]8;;\x1b\\", targetURL, label)
}

// ArtifactDownloadURL builds the absolute download URL for an artifact://<ulid> or /api/v1/artifacts/<ulid>/download path.
func ArtifactDownloadURL(baseURL, idOrPath string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	s := strings.TrimSpace(idOrPath)
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	if strings.HasPrefix(s, "/api/v1/artifacts/") {
		if !strings.HasSuffix(s, "/download") {
			s = strings.TrimRight(s, "/") + "/download"
		}
		return base + s
	}
	rawID := strings.TrimPrefix(s, "artifact://")
	rawID = strings.Trim(rawID, "/")
	if rawID == "" {
		return ""
	}
	return base + "/api/v1/artifacts/" + rawID + "/download"
}

// RenderArtifactChip formats an attachment or downloadable output as a clickable OSC 8 chip.
func RenderArtifactChip(baseURL string, a brain.Artifact) string {
	label := fmt.Sprintf("%s (%s)", a.Filename, FormatBytes(a.SizeBytes))
	dlURL := ArtifactDownloadURL(baseURL, a.DownloadURL)
	if dlURL == "" {
		dlURL = ArtifactDownloadURL(baseURL, a.ID)
	}
	return FormatOSC8Link(dlURL, label)
}

var artifactRefRe = regexp.MustCompile(`(artifact://[A-Za-z0-9_-]{8,}|/api/v1/artifacts/[A-Za-z0-9_-]{8,}/download)`)

// LinkifyArtifacts wraps artifact://ID and /api/v1/artifacts/ID/download tokens in OSC 8 download hyperlinks.
func LinkifyArtifacts(text, baseURL string) string {
	if strings.TrimSpace(baseURL) == "" || text == "" {
		return text
	}
	return artifactRefRe.ReplaceAllStringFunc(text, func(match string) string {
		dlURL := ArtifactDownloadURL(baseURL, match)
		if dlURL == "" {
			return match
		}
		return FormatOSC8Link(dlURL, match)
	})
}

// ExtractDroppedFilePaths parses bracketed paste payloads from terminal drag-and-drop (including shell-escaped
// spaces, single/double quotes, file:// URIs, and multi-file drops) and returns all existing regular files.
func ExtractDroppedFilePaths(pasted string) []string {
	s := strings.TrimSpace(pasted)
	if s == "" {
		return nil
	}
	tokens := splitShellPaths(s)
	if len(tokens) == 0 {
		return nil
	}
	homeDir, _ := os.UserHomeDir()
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
		if strings.HasPrefix(p, "~/") && homeDir != "" {
			p = filepath.Join(homeDir, p[2:])
		}
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			// If ANY token is not an existing file, treat the paste as normal text unless we only had whitespace/newlines.
			return nil
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = p
		}
		if !seen[abs] {
			seen[abs] = true
			files = append(files, abs)
		}
	}
	return files
}

// splitShellPaths tokenizes shell-escaped paths (e.g. /Users/jan/My\ File.png '/tmp/a b.pdf' "/tmp/c.txt").
func splitShellPaths(s string) []string {
	var tokens []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false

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

// FormatBytes renders a compact human-readable byte size.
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

// LinkHit describes one clickable hyperlink, local file path, or artifact chip in a rendered view.
type LinkHit struct {
	Line     int
	StartCol int
	EndCol   int
	Kind     string // "artifact" | "file" | "url"
	Target   string // artifact ID, absolute file path, or http(s) URL
	Label    string
}

var (
	osc8LinkRe     = regexp.MustCompile(`\x1b\]8;;([^\x07\x1b]+)(?:\x07|\x1b\\)(.*?)\x1b\]8;;(?:\x07|\x1b\\)`)
	httpURLRe      = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `)\]]+`)
	localPathCandRe = regexp.MustCompile(`(?:^|[\s(` + "`" + `"'\[])((?:~\/|\/|\.\/)?[A-Za-z0-9._-]+(?:\/[A-Za-z0-9._-]+)*\.[A-Za-z0-9]{1,10})(?:$|[\s),.:;'"` + "`" + `\]])`)
	artifactPathIDRe = regexp.MustCompile(`/api/v1/artifacts/([A-Za-z0-9_-]{8,})/download`)
)

// resolveExistingLocalFile resolves cand against pinnedDir (or absolute / ~ path) and returns the
// absolute path only if the file currently exists on disk as a regular file.
func resolveExistingLocalFile(cand, pinnedDir string) (string, bool) {
	c := strings.TrimSpace(cand)
	if c == "" || strings.HasPrefix(c, "http://") || strings.HasPrefix(c, "https://") || strings.HasPrefix(c, "artifact://") {
		return "", false
	}
	if strings.HasPrefix(c, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			c = filepath.Join(home, c[2:])
		}
	} else if !filepath.IsAbs(c) {
		if strings.TrimSpace(pinnedDir) == "" {
			return "", false
		}
		c = filepath.Join(pinnedDir, c)
	}
	info, err := os.Stat(c)
	if err != nil || info.IsDir() {
		return "", false
	}
	abs, err := filepath.Abs(c)
	if err != nil {
		abs = c
	}
	return abs, true
}

// LinkifyStreamContent wraps artifact:// links, HTTP(S) URLs, and existing local workspace files
// in native OSC 8 hyperlinks so Cmd+Click works natively in Ghostty/iTerm2 and single-click works in TUI.
func LinkifyStreamContent(text, baseURL, pinnedDir string) string {
	if text == "" {
		return ""
	}
	out := LinkifyArtifacts(text, baseURL)
	if !strings.Contains(out, "\x1b]8;;") {
		out = linkifyPlainURLsAndFiles(out, pinnedDir)
		return out
	}
	// Preserve existing OSC 8 segments untouched; linkify only gaps between them.
	locs := osc8LinkRe.FindAllStringIndex(out, -1)
	if len(locs) == 0 {
		return linkifyPlainURLsAndFiles(out, pinnedDir)
	}
	var b strings.Builder
	pos := 0
	for _, loc := range locs {
		if loc[0] > pos {
			b.WriteString(linkifyPlainURLsAndFiles(out[pos:loc[0]], pinnedDir))
		}
		b.WriteString(out[loc[0]:loc[1]])
		pos = loc[1]
	}
	if pos < len(out) {
		b.WriteString(linkifyPlainURLsAndFiles(out[pos:], pinnedDir))
	}
	return b.String()
}

func linkifyPlainURLsAndFiles(seg, pinnedDir string) string {
	if seg == "" {
		return ""
	}
	// 1. Wrap plain http(s) URLs.
	seg = httpURLRe.ReplaceAllStringFunc(seg, func(match string) string {
		trimmed := strings.TrimRight(match, ".,;:!?")
		trail := match[len(trimmed):]
		if trimmed == "" {
			return match
		}
		return FormatOSC8Link(trimmed, trimmed) + trail
	})
	if strings.TrimSpace(pinnedDir) == "" && !strings.Contains(seg, "/") {
		return seg
	}
	// 2. Wrap existing local file paths (avoiding already-linkified OSC 8 spans).
	locs := osc8LinkRe.FindAllStringIndex(seg, -1)
	if len(locs) == 0 {
		return linkifyLocalFilesOnly(seg, pinnedDir)
	}
	var b strings.Builder
	pos := 0
	for _, loc := range locs {
		if loc[0] > pos {
			b.WriteString(linkifyLocalFilesOnly(seg[pos:loc[0]], pinnedDir))
		}
		b.WriteString(seg[loc[0]:loc[1]])
		pos = loc[1]
	}
	if pos < len(seg) {
		b.WriteString(linkifyLocalFilesOnly(seg[pos:], pinnedDir))
	}
	return b.String()
}

func linkifyLocalFilesOnly(seg, pinnedDir string) string {
	if seg == "" {
		return ""
	}
	locs := localPathCandRe.FindAllStringSubmatchIndex(seg, -1)
	if len(locs) == 0 {
		return seg
	}
	var b strings.Builder
	pos := 0
	for _, loc := range locs {
		cStart, cEnd := loc[2], loc[3]
		if cStart < pos {
			continue
		}
		cand := seg[cStart:cEnd]
		abs, ok := resolveExistingLocalFile(cand, pinnedDir)
		if !ok {
			continue
		}
		b.WriteString(seg[pos:cStart])
		fileURL := (&url.URL{Scheme: "file", Path: abs}).String()
		b.WriteString(FormatOSC8Link(fileURL, cand))
		pos = cEnd
	}
	if pos < len(seg) {
		b.WriteString(seg[pos:])
	}
	return b.String()
}

// ExtractRenderedLinks scans a rendered multi-line document for OSC 8 links and returns exact
// visual (Line, StartCol, EndCol) hitboxes for hover highlighting and single-click open/download.
func ExtractRenderedLinks(renderedDoc, baseURL, pinnedDir string) []LinkHit {
	if renderedDoc == "" {
		return nil
	}
	lines := strings.Split(renderedDoc, "\n")
	var hits []LinkHit
	for lineIdx, line := range lines {
		if !strings.Contains(line, "\x1b]8;;") {
			continue
		}
		locs := osc8LinkRe.FindAllStringSubmatchIndex(line, -1)
		for _, loc := range locs {
			target := line[loc[2]:loc[3]]
			rawLabel := line[loc[4]:loc[5]]
			plainLabel := strings.TrimSpace(ansi.Strip(rawLabel))
			if plainLabel == "" {
				continue
			}
			startCol := ansi.StringWidth(line[:loc[0]])
			labelW := ansi.StringWidth(rawLabel)
			if labelW <= 0 {
				continue
			}
			kind, resolved := classifyLinkTarget(target, baseURL, pinnedDir)
			if kind == "" {
				continue
			}
			hits = append(hits, LinkHit{
				Line:     lineIdx,
				StartCol: startCol,
				EndCol:   startCol + labelW,
				Kind:     kind,
				Target:   resolved,
				Label:    plainLabel,
			})
		}
	}
	return hits
}

func classifyLinkTarget(target, baseURL, pinnedDir string) (kind string, resolved string) {
	t := strings.TrimSpace(target)
	if t == "" {
		return "", ""
	}
	if strings.HasPrefix(t, "artifact://") {
		return "artifact", strings.TrimPrefix(t, "artifact://")
	}
	if m := artifactPathIDRe.FindStringSubmatch(t); len(m) == 2 {
		if baseURL == "" || strings.HasPrefix(t, strings.TrimRight(baseURL, "/")) || strings.HasPrefix(t, "/api/v1/artifacts/") {
			return "artifact", m[1]
		}
	}
	if strings.HasPrefix(t, "file://") {
		if u, err := url.Parse(t); err == nil && u.Path != "" {
			return "file", u.Path
		}
	}
	if strings.HasPrefix(t, "http://") || strings.HasPrefix(t, "https://") {
		return "url", t
	}
	if abs, ok := resolveExistingLocalFile(t, pinnedDir); ok {
		return "file", abs
	}
	return "", ""
}

// sanitizeDownloadFilename strips path separators and control chars from a downloaded artifact filename.
func sanitizeDownloadFilename(filename string) string {
	clean := filepath.Base(strings.TrimSpace(strings.ReplaceAll(filename, `\`, "/")))
	if clean == "" || clean == "." || clean == ".." || clean == "/" {
		clean = "pantheon-artifact"
	}
	clean = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':' {
			return '_'
		}
		return r
	}, clean)
	return clean
}

func uniqueDestInDir(dir, filename string) string {
	clean := sanitizeDownloadFilename(filename)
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

// UniqueDownloadDest chooses a sanitized, non-clobbering destination path in ~/Downloads
// (falling back to os.TempDir() if ~/Downloads is unavailable).
func UniqueDownloadDest(filename string) string {
	dir := os.TempDir()
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dl := filepath.Join(home, "Downloads")
		if err := os.MkdirAll(dl, 0o755); err == nil {
			dir = dl
		}
	}
	return uniqueDestInDir(dir, filename)
}

// UniqueCwdDownloadDest chooses a sanitized, non-clobbering destination path directly in os.Getwd()
// (falling back to UniqueDownloadDest if cwd cannot be resolved).
func UniqueCwdDownloadDest(filename string) string {
	wd, err := os.Getwd()
	if err != nil || strings.TrimSpace(wd) == "" {
		return UniqueDownloadDest(filename)
	}
	return uniqueDestInDir(wd, filename)
}

// openLocalTargetFn is a package hook allowing tests to intercept OS file/URL launches.
var openLocalTargetFn = openLocalTarget

func openLocalTarget(target string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		return exec.CommandContext(ctx, "open", target).Start()
	default:
		if p, err := exec.LookPath("xdg-open"); err == nil {
			return exec.CommandContext(ctx, p, target).Start()
		}
		return fmt.Errorf("no opener available for %s", target)
	}
}

