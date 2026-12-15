package protocol

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
)

const (
	maxImageArtifactBytes = 10 << 20 // 10 MiB per image
	maxImagesPerTurn      = 8
)

var artifactRefRe = regexp.MustCompile(`artifact://([A-Za-z0-9_-]+)`)

// normalizeSupportedImageMIME normalizes supported visual image MIME types for multimodal model input.
func normalizeSupportedImageMIME(raw string) string {
	base := strings.ToLower(strings.TrimSpace(strings.Split(raw, ";")[0]))
	switch base {
	case "image/png":
		return "image/png"
	case "image/jpeg", "image/jpg":
		return "image/jpeg"
	case "image/webp":
		return "image/webp"
	case "image/gif":
		return "image/gif"
	default:
		return ""
	}
}

func hasSupportedImageExtension(filename string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(filename))) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return true
	default:
		return false
	}
}

func cleanArtifactID(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "artifact://")
	return strings.TrimSpace(s)
}

// collectOrderedArtifactIDs extracts all artifact://<id> references from prompt in exact textual order,
// then appends any additional explicit attachment IDs and local file artifact IDs without duplicates.
func collectOrderedArtifactIDs(prompt string, attachments []string, localFiles []localContextFile) []string {
	var out []string
	seen := make(map[string]bool)
	add := func(raw string) {
		id := cleanArtifactID(raw)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, m := range artifactRefRe.FindAllStringSubmatch(prompt, -1) {
		if len(m) > 1 {
			add(m[1])
		}
	}
	for _, raw := range attachments {
		add(raw)
	}
	for _, lf := range localFiles {
		add(lf.ArtifactID)
	}
	return out
}

// hydrateImageAttachments resolves supported image/* artifacts referenced by a turn in exact positional order,
// enforcing per-image (10 MiB) and per-turn (8 images) caps while logging warnings and skipping invalid items gracefully.
func hydrateImageAttachments(ctx context.Context, store *brain.Store, prompt string, attachments []string, localFiles []localContextFile) []engine.ImageAttachment {
	if store == nil {
		return nil
	}
	ids := collectOrderedArtifactIDs(prompt, attachments, localFiles)
	if len(ids) == 0 {
		return nil
	}

	var images []engine.ImageAttachment
	for _, id := range ids {
		meta, err := store.GetArtifactMeta(ctx, id)
		if err != nil || meta == nil {
			slog.Warn("skipping missing image artifact reference", "artifact_id", id, "err", err)
			continue
		}
		mime := normalizeSupportedImageMIME(meta.ContentType)
		genericMIME := strings.TrimSpace(meta.ContentType) == "" ||
			strings.EqualFold(strings.TrimSpace(strings.Split(meta.ContentType, ";")[0]), "application/octet-stream")
		if mime == "" && !(genericMIME && hasSupportedImageExtension(meta.Filename)) {
			// Non-image artifact (text, json, pdf, svg, etc.) stays text/code-mode only.
			continue
		}
		if len(images) >= maxImagesPerTurn {
			slog.Warn("image attachment limit reached, skipping additional image", "artifact_id", id, "max_images", maxImagesPerTurn)
			continue
		}
		if meta.SizeBytes > maxImageArtifactBytes {
			slog.Warn("skipping oversized image artifact", "artifact_id", id, "size_bytes", meta.SizeBytes, "max_bytes", maxImageArtifactBytes)
			continue
		}
		_, data, rerr := store.ReadArtifact(ctx, id, 0, maxImageArtifactBytes+1)
		if rerr != nil || len(data) == 0 {
			slog.Warn("failed reading image artifact bytes", "artifact_id", id, "err", rerr)
			continue
		}
		if len(data) > maxImageArtifactBytes {
			slog.Warn("skipping oversized image artifact after read", "artifact_id", id, "size_bytes", len(data), "max_bytes", maxImageArtifactBytes)
			continue
		}
		if mime == "" {
			mime = normalizeSupportedImageMIME(http.DetectContentType(data))
			if mime == "" {
				continue
			}
		}
		images = append(images, engine.ImageAttachment{
			Filename:   meta.Filename,
			MimeType:   mime,
			DataBase64: base64.StdEncoding.EncodeToString(data),
			ArtifactID: meta.ID,
		})
	}
	return images
}

func formatImageAttachmentHeader(images []engine.ImageAttachment) string {
	if len(images) == 0 {
		return ""
	}
	var lines []string
	lines = append(lines, "Attached visual images (in exact image block order):")
	for i, img := range images {
		name := strings.TrimSpace(img.Filename)
		if name == "" {
			name = img.ArtifactID
		}
		ref := img.ArtifactID
		if ref != "" && !strings.HasPrefix(ref, "artifact://") {
			ref = "artifact://" + ref
		}
		lines = append(lines, fmt.Sprintf("- Image #%d: %s (%s, %s)", i+1, name, img.MimeType, ref))
	}
	return strings.Join(lines, "\n")
}
