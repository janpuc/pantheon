package tui

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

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
	label := fmt.Sprintf("📎 %s (%s) [%s]", a.Filename, FormatBytes(a.SizeBytes), a.ID)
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
		return FormatOSC8Link(dlURL, "📎 "+match)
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
