package localai

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/janpuc/pantheon/internal/redact"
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

// ScanSecrets inspects text for high-confidence credentials and private keys.
func ScanSecrets(text string) []SecretFinding {
	labels := redact.ScanLabels(text)
	if len(labels) == 0 {
		return nil
	}
	out := make([]SecretFinding, len(labels))
	for i, lbl := range labels {
		out[i] = SecretFinding{Kind: lbl}
	}
	return out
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
