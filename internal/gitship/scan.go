package gitship

import "github.com/janpuc/pantheon/internal/redact"

// SecretFinding represents one potential secret detected in a file before PR creation.
type SecretFinding = redact.FileFinding

// ScanFiles inspects a map of relative file paths to contents for leaked credentials or private keys.
func ScanFiles(files map[string]string) []SecretFinding {
	return redact.ScanFiles(files)
}

// FormatFindings returns a concise, redacted summary of detected secrets.
func FormatFindings(findings []SecretFinding) string {
	return redact.FormatFileFindings(findings)
}
