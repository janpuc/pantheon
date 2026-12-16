package protocol

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/janpuc/pantheon/internal/fabric"
)

const maxBlobUploadBytes = 256 << 20 // 256 MiB per content-addressed blob

func (s *Server) blobs() *fabric.BlobStore {
	s.blobsOnce.Do(func() {
		if s.Blobs == nil {
			dir := strings.TrimSpace(os.Getenv("PANTHEON_BLOBS_DIR"))
			if dir == "" {
				dir = filepath.Join(os.TempDir(), "pantheon-blobs")
			}
			bs, err := fabric.NewBlobStore(dir, fabric.IrohConfig{
				Endpoint: strings.TrimSpace(os.Getenv("PANTHEON_IROH_ENDPOINT")),
				NodeID:   strings.TrimSpace(os.Getenv("PANTHEON_IROH_NODE_ID")),
			})
			if err == nil {
				s.Blobs = bs
			}
		}
	})
	return s.Blobs
}

func (s *Server) handlePutBlob() http.HandlerFunc {
	return ep(http.StatusCreated, func(r *http.Request) (any, error) {
		defer r.Body.Close()
		meta, err := s.blobs().Put(r.Context(), r.Body, maxBlobUploadBytes)
		if err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		return meta, nil
	})
}

func (s *Server) handleHeadBlob(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PathValue("hash"))
	if !fabric.ValidHash(hash) {
		writeDomainError(w, http.StatusBadRequest, fmt.Errorf("invalid blake3 hash"))
		return
	}
	sz, ok := s.blobs().Has(hash)
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("ETag", `"`+hash+`"`)
	w.Header().Set("X-Blake3", hash)
	w.Header().Set("Content-Length", strconv.FormatInt(sz, 10))
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleGetBlob(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.PathValue("hash"))
	if !fabric.ValidHash(hash) {
		writeDomainError(w, http.StatusBadRequest, fmt.Errorf("invalid blake3 hash"))
		return
	}
	f, info, err := s.blobs().Open(hash)
	if err != nil {
		if os.IsNotExist(err) {
			writeDomainError(w, http.StatusNotFound, fmt.Errorf("blob %s not found", hash))
			return
		}
		writeDomainError(w, http.StatusInternalServerError, err)
		return
	}
	defer f.Close()
	etag := `"` + hash + `"`
	h := w.Header()
	h.Set("ETag", etag)
	h.Set("X-Blake3", hash)
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	if strings.TrimSpace(r.Header.Get("If-None-Match")) == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	http.ServeContent(w, r, hash, info.ModTime(), f)
}
