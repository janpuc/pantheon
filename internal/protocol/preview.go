package protocol

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strings"
)

// handlePreviewRun serves static web files directly from a run's verified bundle artifact
// at GET /preview/{runID}/ and GET /preview/{runID}/{filepath...}, protected by strict sandbox CSP.
func (s *Server) handlePreviewRun(w http.ResponseWriter, r *http.Request) {
	runID := strings.TrimSpace(r.PathValue("runID"))
	if runID == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("runID is required"))
		return
	}
	reqFile := strings.TrimPrefix(r.PathValue("path"), "/")
	if reqFile == "" {
		reqFile = "index.html"
	}
	cleanFile := path.Clean(reqFile)
	if cleanFile == "." || strings.HasPrefix(cleanFile, "..") || strings.HasPrefix(cleanFile, "/") {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("invalid preview path"))
		return
	}

	run, err := s.Brain.Store.GetRun(r.Context(), runID)
	if err != nil || run == nil || run.Verdict == nil || run.Verdict.ArtifactID == "" {
		writeErr(w, http.StatusNotFound, fmt.Errorf("preview artifact not found for run %s", runID))
		return
	}
	_, raw, err := s.Brain.Store.ReadArtifact(r.Context(), run.Verdict.ArtifactID, 0, 0)
	if err != nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("read run bundle: %w", err))
		return
	}
	var bundle struct {
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(raw, &bundle); err != nil || len(bundle.Files) == 0 {
		writeErr(w, http.StatusNotFound, fmt.Errorf("run %s has no previewable bundle files", runID))
		return
	}

	content, ok := lookupPreviewFile(bundle.Files, cleanFile)
	if !ok {
		writeErr(w, http.StatusNotFound, fmt.Errorf("file %s not found in run %s preview", cleanFile, runID))
		return
	}

	ctype := mime.TypeByExtension(filepath.Ext(cleanFile))
	if ctype == "" {
		if strings.HasSuffix(strings.ToLower(cleanFile), ".html") {
			ctype = "text/html; charset=utf-8"
		} else if strings.HasSuffix(strings.ToLower(cleanFile), ".js") {
			ctype = "application/javascript; charset=utf-8"
		} else if strings.HasSuffix(strings.ToLower(cleanFile), ".css") {
			ctype = "text/css; charset=utf-8"
		} else if strings.HasSuffix(strings.ToLower(cleanFile), ".svg") {
			ctype = "image/svg+xml"
		} else {
			ctype = "text/plain; charset=utf-8"
		}
	}

	// Sandboxed preview headers: allow scripts inside isolated origin, forbid parent frame/cookie access.
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox allow-scripts allow-forms; default-src 'self' 'unsafe-inline' data: blob:;")
	w.Header().Set("Cache-Control", "private, max-age=60")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(content))
}

func lookupPreviewFile(files map[string]string, target string) (string, bool) {
	if v, ok := files[target]; ok {
		return v, true
	}
	for k, v := range files {
		clean := path.Clean(strings.TrimPrefix(strings.TrimSpace(k), "/"))
		if clean == target || clean == "public/"+target || clean == "dist/"+target || clean == "web/"+target {
			return v, true
		}
	}
	return "", false
}
