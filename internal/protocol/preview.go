package protocol

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

const (
	previewCSP            = "sandbox allow-scripts allow-forms; default-src 'self' 'unsafe-inline' data: blob:;"
	maxPreviewBlobBytes   = 16 << 20
	previewFileCacheValue = "private, max-age=60"
)

var previewFallbackMIME = map[string]string{
	".html": "text/html; charset=utf-8",
	".htm":  "text/html; charset=utf-8",
	".js":   "application/javascript; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".svg":  "image/svg+xml",
	".json": "application/json; charset=utf-8",
}

// handlePreviewRun serves Living Previews and sandboxed static fallbacks for
// Preview IDs, Agent IDs, Forge Changes (/preview/<change-id>/...) and worker
// runs (/preview/<run-id>/...) with zero external ingress lock-in.
func (s *Server) handlePreviewRun(w http.ResponseWriter, r *http.Request) {
	targetID := forgeRequestReference(r, "runID")
	rawPath := strings.TrimPrefix(r.PathValue("path"), "/")
	cleanFile := path.Clean(firstNonEmptyStr(rawPath, "index.html"))
	if targetID == "" || cleanFile == "." || strings.HasPrefix(cleanFile, "..") || strings.HasPrefix(cleanFile, "/") {
		writeDomainError(w, http.StatusBadRequest, fmt.Errorf("invalid preview path"))
		return
	}

	if p, err := s.Brain.Store.GetPreview(r.Context(), targetID); err == nil && p != nil {
		now := time.Now().UTC()
		if !p.IsActive(now) {
			writeDomainError(w, http.StatusGone, fmt.Errorf("preview %s expired", targetID))
			return
		}
		switch strings.ToLower(strings.TrimSpace(p.Kind)) {
		case "dynamic":
			if strings.TrimSpace(p.TargetURL) == "" {
				writeDomainError(w, http.StatusBadGateway, fmt.Errorf("preview %s has no registered target", targetID))
				return
			}
			if err := s.Brain.Store.TouchPreview(r.Context(), p.ID, brain.DefaultPreviewTTL); err != nil && s.Logger != nil {
				s.Logger.Warn("touch preview failed", "preview_id", p.ID, "err", err)
			}
			s.proxyDynamicPreview(w, r, p.TargetURL, rawPath)
			return
		case "static":
			if strings.TrimSpace(p.BlobHash) != "" {
				s.serveBlobPreview(w, r, p, cleanFile)
				return
			}
		}
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeDomainError(w, http.StatusInternalServerError, err)
		return
	}

	var files map[string]string
	runID, display := targetID, targetID

	if ch, err := s.Brain.Store.GetForgeChange(r.Context(), targetID); err == nil && ch != nil {
		display = ch.QualifiedDisplayID()
		if ch.Status == brain.ForgeStatusAbandoned {
			writeDomainError(w, http.StatusGone, fmt.Errorf("preview expired after change %s was %s", display, ch.Status))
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
		if err != nil {
			writeDomainError(w, http.StatusNotFound, fmt.Errorf("preview artifact not found for %s", display))
			return
		}
		bundleFiles, derr := decodePreviewBundle(raw)
		if derr != nil || len(bundleFiles) == 0 {
			writeDomainError(w, http.StatusNotFound, fmt.Errorf("%s has no previewable bundle files", display))
			return
		}
		files = bundleFiles
	}

	content, ok := previewFileContent(files, cleanFile)
	if !ok {
		writeDomainError(w, http.StatusNotFound, fmt.Errorf("file %s not found in %s preview", cleanFile, display))
		return
	}
	writePreviewFile(w, cleanFile, content)
}

func (s *Server) serveBlobPreview(w http.ResponseWriter, r *http.Request, p *brain.Preview, cleanFile string) {
	blobs := s.blobs()
	if blobs == nil {
		writeDomainError(w, http.StatusNotFound, fmt.Errorf("blob store is not configured"))
		return
	}
	f, info, err := blobs.Open(p.BlobHash)
	if err != nil {
		writeDomainError(w, http.StatusNotFound, fmt.Errorf("preview blobs not found for %s", p.ID))
		return
	}
	defer f.Close()
	if info.Size() > maxPreviewBlobBytes {
		writeDomainError(w, http.StatusNotFound, fmt.Errorf("preview blob is too large"))
		return
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxPreviewBlobBytes+1))
	if err != nil || len(raw) > maxPreviewBlobBytes {
		writeDomainError(w, http.StatusNotFound, fmt.Errorf("preview blob could not be read"))
		return
	}
	files, err := decodePreviewBundle(raw)
	if err != nil || len(files) == 0 {
		writeDomainError(w, http.StatusNotFound, fmt.Errorf("%s has no previewable bundle files", p.ID))
		return
	}
	content, ok := previewFileContent(files, cleanFile)
	if !ok {
		writeDomainError(w, http.StatusNotFound, fmt.Errorf("file %s not found in preview %s", cleanFile, p.ID))
		return
	}
	writePreviewFile(w, cleanFile, content)
}

func decodePreviewBundle(raw []byte) (map[string]string, error) {
	var bundle struct {
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(raw, &bundle); err == nil && len(bundle.Files) > 0 {
		return bundle.Files, nil
	}
	var direct map[string]string
	if err := json.Unmarshal(raw, &direct); err == nil && len(direct) > 0 {
		return direct, nil
	}
	return nil, fmt.Errorf("invalid preview bundle")
}

func previewFileContent(files map[string]string, cleanFile string) (string, bool) {
	if content, ok := files[cleanFile]; ok {
		return content, true
	}
	for k, v := range files {
		clean := path.Clean(strings.TrimPrefix(strings.TrimSpace(k), "/"))
		if clean == cleanFile || clean == "public/"+cleanFile || clean == "dist/"+cleanFile || clean == "web/"+cleanFile {
			return v, true
		}
	}
	return "", false
}

func writePreviewFile(w http.ResponseWriter, cleanFile, content string) {
	ext := strings.ToLower(filepath.Ext(cleanFile))
	h := w.Header()
	h.Set("Content-Type", firstNonEmptyStr(mime.TypeByExtension(ext), previewFallbackMIME[ext], "text/plain; charset=utf-8"))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", previewCSP)
	h.Set("Cache-Control", previewFileCacheValue)
	_, _ = w.Write([]byte(content))
}

func (s *Server) proxyDynamicPreview(w http.ResponseWriter, r *http.Request, rawTarget, rawPath string) {
	target, err := validatePreviewTarget(rawTarget)
	if err != nil {
		writeDomainError(w, http.StatusBadGateway, err)
		return
	}
	suffix := path.Clean("/" + strings.TrimPrefix(rawPath, "/"))
	basePath := strings.TrimRight(target.Path, "/")
	outPath := basePath + suffix
	if strings.HasSuffix(suffix, "/") && !strings.HasSuffix(outPath, "/") {
		outPath += "/"
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	director := proxy.Director
	proxy.Director = func(out *http.Request) {
		director(out)
		out.URL.Path = outPath
		out.URL.RawPath = ""
		out.Host = target.Host
		out.Header.Del("Authorization")
		out.Header.Del("Cookie")
	}
	proxy.ErrorHandler = func(rw http.ResponseWriter, _ *http.Request, perr error) {
		if s.Logger != nil {
			s.Logger.Warn("dynamic preview proxy failed", "target_host", target.Host, "err", perr)
		}
		writeDomainError(rw, http.StatusBadGateway, fmt.Errorf("dynamic preview is unavailable"))
	}
	proxy.ServeHTTP(w, r)
}

// validatePreviewTarget ensures the registered target is an HTTP URL on loopback
// or a private pod address, never an arbitrary SSRF destination.
func validatePreviewTarget(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("preview target is empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("preview target is invalid")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return nil, fmt.Errorf("preview target must be an http URL without credentials")
	}
	host := strings.ToLower(u.Hostname())
	if host != "localhost" {
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return nil, fmt.Errorf("preview target host must be localhost or an IP address")
		}
		addr = addr.Unmap()
		if !addr.IsLoopback() && !addr.IsPrivate() {
			return nil, fmt.Errorf("preview target must use a loopback or private address")
		}
		if addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
			return nil, fmt.Errorf("preview target address is not allowed")
		}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n <= 0 || n > 65535 {
			return nil, fmt.Errorf("preview target port is invalid")
		}
	}
	if u.Path == "" {
		u.Path = "/"
	}
	return u, nil
}
