package protocol

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

const forgePreviewTTL = 15 * time.Minute

var previewFallbackMIME = map[string]string{
	".html": "text/html; charset=utf-8",
	".htm":  "text/html; charset=utf-8",
	".js":   "application/javascript; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".svg":  "image/svg+xml",
	".json": "application/json; charset=utf-8",
}

// handlePreviewRun serves sandboxed static previews for both Forge Changes (/preview/<change-id>/...)
// and worker runs (/preview/<run-id>/...) with zero external ingress lock-in.
func (s *Server) handlePreviewRun(w http.ResponseWriter, r *http.Request) {
	targetID := forgeRequestReference(r, "runID")
	cleanFile := path.Clean(firstNonEmptyStr(strings.TrimPrefix(r.PathValue("path"), "/"), "index.html"))
	if targetID == "" || cleanFile == "." || strings.HasPrefix(cleanFile, "..") || strings.HasPrefix(cleanFile, "/") {
		writeDomainError(w, http.StatusBadRequest, fmt.Errorf("invalid preview path"))
		return
	}

	var files map[string]string
	runID, display := targetID, targetID

	if ch, err := s.Brain.Store.GetForgeChange(r.Context(), targetID); err == nil && ch != nil {
		display = ch.QualifiedDisplayID()
		if ch.Status == brain.ForgeStatusLanded || ch.Status == brain.ForgeStatusAbandoned {
			writeDomainError(w, http.StatusGone, fmt.Errorf("preview expired after change %s was %s", display, ch.Status))
			return
		}
		if !ch.UpdatedAt.IsZero() && time.Since(ch.UpdatedAt) > forgePreviewTTL {
			writeDomainError(w, http.StatusGone, fmt.Errorf("preview expired for change %s", display))
			return
		}
		if len(ch.Files) > 0 {
			files = ch.Files
		} else if ch.RunID != "" {
			runID = ch.RunID
		}
	}

	if len(files) == 0 {
		run, err := s.Brain.Store.GetRun(r.Context(), runID)
		if err != nil || run == nil || run.Verdict == nil || run.Verdict.ArtifactID == "" {
			writeDomainError(w, http.StatusNotFound, fmt.Errorf("preview artifact not found for %s", display))
			return
		}
		_, raw, err := s.Brain.Store.ReadArtifact(r.Context(), run.Verdict.ArtifactID, 0, 0)
		var bundle struct {
			Files map[string]string `json:"files"`
		}
		if err != nil || json.Unmarshal(raw, &bundle) != nil || len(bundle.Files) == 0 {
			writeDomainError(w, http.StatusNotFound, fmt.Errorf("%s has no previewable bundle files", display))
			return
		}
		files = bundle.Files
	}

	content, ok := files[cleanFile]
	if !ok {
		for k, v := range files {
			clean := path.Clean(strings.TrimPrefix(strings.TrimSpace(k), "/"))
			if clean == cleanFile || clean == "public/"+cleanFile || clean == "dist/"+cleanFile || clean == "web/"+cleanFile {
				content, ok = v, true
				break
			}
		}
	}
	if !ok {
		writeDomainError(w, http.StatusNotFound, fmt.Errorf("file %s not found in %s preview", cleanFile, display))
		return
	}

	ext := strings.ToLower(filepath.Ext(cleanFile))
	h := w.Header()
	h.Set("Content-Type", firstNonEmptyStr(mime.TypeByExtension(ext), previewFallbackMIME[ext], "text/plain; charset=utf-8"))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox allow-scripts allow-forms; default-src 'self' 'unsafe-inline' data: blob:;")
	h.Set("Cache-Control", "private, max-age=60")
	_, _ = w.Write([]byte(content))
}
