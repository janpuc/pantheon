package agenttools

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
)

var untrustedMarkerPattern = regexp.MustCompile(`(?i)<<\s*(?:END_)?UNTRUSTED_OUTPUT\b[^>]*>>`)

var untrustedOutputTools = map[string]bool{
	"query_metrics": true,
	"query_logs":    true,
	"pantheon_api":  true,
	"code":          true,
}

// NewUntrustedNonce returns a random per-run nonce for the untrusted output boundary.
func NewUntrustedNonce() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return brain.NewID()
	}
	return hex.EncodeToString(buf)
}

// FrameUntrustedOutput strips any marker shaped text from content and wraps it in the untrusted output boundary.
func FrameUntrustedOutput(nonce, content string) string {
	clean := stripUntrustedMarkers(content)
	return fmt.Sprintf("<<UNTRUSTED_OUTPUT nonce=%s>>\n%s\n<<END_UNTRUSTED_OUTPUT nonce=%s>>", nonce, clean, nonce)
}

func returnsUntrustedOutput(name string) bool {
	return untrustedOutputTools[name]
}

// stripUntrustedMarkers removes marker shaped text until none is left. A single pass is
// not enough: deleting one match can join the fragments around it into a new marker.
// The angle brackets of each match are replaced as well, so the output cannot shrink
// into a marker either.
func stripUntrustedMarkers(content string) string {
	for range 64 {
		next := untrustedMarkerPattern.ReplaceAllString(content, "[marker removed]")
		if next == content {
			return content
		}
		content = next
	}
	return strings.ReplaceAll(strings.ReplaceAll(content, "<<", "< <"), ">>", "> >")
}
