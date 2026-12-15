package localai

import (
	"bytes"
	"context"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// SecretFinding represents one high-confidence secret match found in a file or screenshot OCR text.
type SecretFinding struct {
	Kind string `json:"kind"`
}

// AttachmentScanResult summarizes pre-upload OCR and secret-guard scanning for one file.
type AttachmentScanResult struct {
	Path     string          `json:"path"`
	IsImage  bool            `json:"is_image"`
	OCRText  string          `json:"ocr_text,omitempty"`
	Findings []SecretFinding `json:"findings,omitempty"`
}

var (
	secretPatterns = []struct {
		kind string
		re   *regexp.Regexp
	}{
		{"AWS access key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
		{"GitHub token", regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b|\bgithub_pat_[A-Za-z0-9_]{22,}\b`)},
		{"Anthropic API key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20,}\b`)},
		{"OpenAI API key", regexp.MustCompile(`\bsk-(?:proj-)?[A-Za-z0-9_-]{24,}\b`)},
		{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
		{"Slack token", regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z-]{16,}\b`)},
		{"Private key", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)},
		{"JWT token", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)},
		{"Bearer token", regexp.MustCompile(`(?i)\bAuthorization\s*:\s*Bearer\s+[A-Za-z0-9._~+/=-]{20,}`)},
	}

	assignSecretRe = regexp.MustCompile(`(?i)(?:^|[\s,;({])(?:[a-z0-9_]*_)?(?:password|passwd|pwd|secret|api_key|apikey|token)\s*[:=]\s*["']?([^\s"';,]{12,128})["']?`)
)

// ScanSecrets inspects text for high-confidence credentials and private keys.
func ScanSecrets(text string) []SecretFinding {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []SecretFinding
	add := func(kind string) {
		if !seen[kind] {
			seen[kind] = true
			out = append(out, SecretFinding{Kind: kind})
		}
	}

	for _, pat := range secretPatterns {
		if pat.re.MatchString(text) {
			add(pat.kind)
		}
	}

	for _, m := range assignSecretRe.FindAllStringSubmatch(text, 8) {
		if len(m) < 2 {
			continue
		}
		val := strings.TrimSpace(m[1])
		if isLikelyPlaceholder(val) {
			continue
		}
		if shannonEntropy(val) >= 3.2 {
			add("credential value")
			break
		}
	}
	return out
}

func isLikelyPlaceholder(v string) bool {
	lv := strings.ToLower(strings.TrimSpace(v))
	if strings.HasPrefix(lv, "$") || strings.HasPrefix(lv, "<") || strings.HasPrefix(lv, "{{") {
		return true
	}
	for _, marker := range []string{"example", "changeme", "placeholder", "your_", "your-", "dummy", "redacted", "xxxxxxxx"} {
		if strings.Contains(lv, marker) {
			return true
		}
	}
	return false
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	counts := make(map[rune]float64, len(s))
	total := 0.0
	for _, r := range s {
		counts[r]++
		total++
	}
	ent := 0.0
	for _, c := range counts {
		p := c / total
		ent -= p * math.Log2(p)
	}
	return ent
}

// IsImagePath reports whether path has a common raster screenshot/image extension.
func IsImagePath(path string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".png", ".jpg", ".jpeg", ".webp", ".heic", ".tiff", ".tif", ".bmp", ".gif":
		return true
	default:
		return false
	}
}

// ScanAttachment runs pre-upload secret detection on text/config files and optional OCR + secret detection on screenshots.
func ScanAttachment(ctx context.Context, provider Provider, filePath string, runOCR bool) AttachmentScanResult {
	res := AttachmentScanResult{
		Path:    filePath,
		IsImage: IsImagePath(filePath),
	}
	if res.IsImage {
		if runOCR && provider != nil {
			ocrText, err := provider.OCRImage(ctx, filePath)
			if err == nil && strings.TrimSpace(ocrText) != "" {
				res.Findings = ScanSecrets(ocrText)
				clean := strings.Join(strings.Fields(ocrText), " ")
				if r := []rune(clean); len(r) > 600 {
					clean = string(r[:600])
				}
				res.OCRText = clean
			}
		}
		return res
	}

	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > 512*1024 {
		return res
	}
	raw, err := os.ReadFile(filePath)
	if err != nil || !utf8.Valid(raw) || bytes.ContainsRune(raw, 0) {
		return res
	}
	res.Findings = ScanSecrets(string(raw))
	return res
}
