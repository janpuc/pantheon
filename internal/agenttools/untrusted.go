package agenttools

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"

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
	clean := untrustedMarkerPattern.ReplaceAllString(content, "")
	return fmt.Sprintf("<<UNTRUSTED_OUTPUT nonce=%s>>\n%s\n<<END_UNTRUSTED_OUTPUT nonce=%s>>", nonce, clean, nonce)
}

func returnsUntrustedOutput(name string) bool {
	return untrustedOutputTools[name]
}
