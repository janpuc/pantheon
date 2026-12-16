// Package fabric implements Pantheon's Zero-Drop Fabric: BLAKE3 content-addressed
// blob storage, Iroh P2P sidecar bridge, HTTP/3 QUIC transport, and optional
// build-tagged embedded Tailscale (tsnet) networking.
package fabric

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zeebo/blake3"
)

const (
	blake3HexLen      = 64
	irohProbeTimeout  = 1500 * time.Millisecond
	irohTicketTimeout = 1000 * time.Millisecond
)

// ErrInvalidHash indicates a malformed or unsafe BLAKE3 hex digest.
var ErrInvalidHash = errors.New("invalid blake3 hash")

// ErrBlobTooLarge indicates an uploaded blob exceeded maxBytes.
var ErrBlobTooLarge = errors.New("blob exceeds maximum allowed size")

// BlobMeta describes an immutable BLAKE3-addressed blob stored on disk.
type BlobMeta struct {
	Hash         string `json:"hash"`
	SizeBytes    int64  `json:"size_bytes"`
	Deduplicated bool   `json:"deduplicated"`
	IrohTicket   string `json:"iroh_ticket,omitempty"`
}

// IrohConfig configures optional Iroh P2P blob sidecar integration.
type IrohConfig struct {
	Endpoint string
	NodeID   string
}

// IrohStatus reports runtime health and latency of the configured Iroh bridge.
type IrohStatus struct {
	Enabled   bool   `json:"enabled"`
	Endpoint  string `json:"endpoint,omitempty"`
	NodeID    string `json:"node_id,omitempty"`
	Reachable bool   `json:"reachable"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
}

// BlobStore persists immutable content-addressed blobs under <Dir>/<64-char-hex-blake3>.
type BlobStore struct {
	Dir  string
	Iroh IrohConfig

	httpClient *http.Client
}

// NewBlobStore initializes a BLAKE3 BlobStore rooted at dir and ensures the directory exists.
func NewBlobStore(dir string, iroh IrohConfig) (*BlobStore, error) {
	cleaned := strings.TrimSpace(dir)
	if cleaned == "" {
		return nil, errors.New("blob store directory is required")
	}
	cleaned = filepath.Clean(cleaned)
	if err := os.MkdirAll(cleaned, 0o750); err != nil {
		return nil, fmt.Errorf("create blob store dir %s: %w", cleaned, err)
	}
	return &BlobStore{
		Dir: cleaned,
		Iroh: IrohConfig{
			Endpoint: strings.TrimSpace(iroh.Endpoint),
			NodeID:   strings.TrimSpace(iroh.NodeID),
		},
		httpClient: &http.Client{Timeout: irohProbeTimeout},
	}, nil
}

// ValidHash reports whether h is a strict 64-character lowercase hexadecimal BLAKE3 digest.
// This rejects path separators, traversal sequences, uppercase hex, and malformed digests.
func ValidHash(h string) bool {
	if len(h) != blake3HexLen {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		isDigit := c >= '0' && c <= '9'
		isLowerHex := c >= 'a' && c <= 'f'
		if !isDigit && !isLowerHex {
			return false
		}
	}
	return true
}

func (s *BlobStore) blobPath(hash string) (string, error) {
	if s == nil || strings.TrimSpace(s.Dir) == "" {
		return "", errors.New("blob store is not configured")
	}
	if !ValidHash(hash) {
		return "", fmt.Errorf("%w: %q", ErrInvalidHash, hash)
	}
	baseDir := filepath.Clean(s.Dir)
	fullPath := filepath.Clean(filepath.Join(baseDir, hash))
	prefix := baseDir + string(filepath.Separator)
	if !strings.HasPrefix(fullPath, prefix) {
		return "", fmt.Errorf("%w: path escapes blob directory", ErrInvalidHash)
	}
	return fullPath, nil
}

func (s *BlobStore) client() *http.Client {
	if s != nil && s.httpClient != nil {
		return s.httpClient
	}
	return &http.Client{Timeout: irohProbeTimeout}
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (cr ctxReader) Read(p []byte) (int, error) {
	if cr.ctx != nil {
		if err := cr.ctx.Err(); err != nil {
			return 0, err
		}
	}
	return cr.r.Read(p)
}

// Put streams r through BLAKE3 into a temporary file inside BlobStore.Dir,
// computes the exact 64-char hex digest, and atomically renames it into place.
// If maxBytes > 0 and the stream exceeds maxBytes, Put aborts and cleans up the temp file.
// If an identical blob already exists, Deduplicated is set to true.
func (s *BlobStore) Put(ctx context.Context, r io.Reader, maxBytes int64) (BlobMeta, error) {
	if s == nil || strings.TrimSpace(s.Dir) == "" {
		return BlobMeta{}, errors.New("blob store is not configured")
	}
	if r == nil {
		return BlobMeta{}, errors.New("blob reader is required")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return BlobMeta{}, err
		}
	}
	baseDir := filepath.Clean(s.Dir)
	if err := os.MkdirAll(baseDir, 0o750); err != nil {
		return BlobMeta{}, fmt.Errorf("create blob store dir: %w", err)
	}

	tmp, err := os.CreateTemp(baseDir, ".blob-*")
	if err != nil {
		return BlobMeta{}, fmt.Errorf("create blob temp file: %w", err)
	}
	tmpPath := tmp.Name()
	keepTmp := false
	defer func() {
		if !keepTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	src := io.Reader(ctxReader{ctx: ctx, r: r})
	if maxBytes > 0 {
		src = io.LimitReader(src, maxBytes+1)
	}

	hasher := blake3.New()
	written, copyErr := io.Copy(io.MultiWriter(tmp, hasher), src)
	if copyErr != nil {
		_ = tmp.Close()
		return BlobMeta{}, fmt.Errorf("stream blob: %w", copyErr)
	}
	if maxBytes > 0 && written > maxBytes {
		_ = tmp.Close()
		return BlobMeta{}, fmt.Errorf("%w (limit %d bytes)", ErrBlobTooLarge, maxBytes)
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			_ = tmp.Close()
			return BlobMeta{}, err
		}
	}
	if err := tmp.Chmod(0o640); err != nil {
		_ = tmp.Close()
		return BlobMeta{}, fmt.Errorf("chmod blob temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return BlobMeta{}, fmt.Errorf("close blob temp file: %w", err)
	}

	hash := hex.EncodeToString(hasher.Sum(nil))
	dst, err := s.blobPath(hash)
	if err != nil {
		return BlobMeta{}, err
	}

	dedup := false
	if info, statErr := os.Stat(dst); statErr == nil && !info.IsDir() {
		dedup = true
	} else {
		if err := os.Rename(tmpPath, dst); err != nil {
			// Handle benign race where another writer committed the exact same content concurrently.
			if info, statErr2 := os.Stat(dst); statErr2 == nil && !info.IsDir() {
				dedup = true
			} else {
				return BlobMeta{}, fmt.Errorf("commit blob %s: %w", hash, err)
			}
		} else {
			keepTmp = true
		}
	}

	meta := BlobMeta{
		Hash:         hash,
		SizeBytes:    written,
		Deduplicated: dedup,
		IrohTicket:   s.resolveIrohTicket(ctx, hash),
	}
	return meta, nil
}

func (s *BlobStore) resolveIrohTicket(ctx context.Context, hash string) string {
	endpoint := strings.TrimSpace(s.Iroh.Endpoint)
	nodeID := strings.TrimSpace(s.Iroh.NodeID)
	if endpoint == "" && nodeID == "" {
		return ""
	}
	if endpoint != "" && (strings.HasPrefix(endpoint, "http://") || strings.HasPrefix(endpoint, "https://")) {
		if ctx == nil {
			ctx = context.Background()
		}
		tctx, cancel := context.WithTimeout(ctx, irohTicketTimeout)
		defer cancel()

		reqURL := strings.TrimRight(endpoint, "/") + "/ticket/" + hash
		req, err := http.NewRequestWithContext(tctx, http.MethodGet, reqURL, nil)
		if err == nil {
			resp, err := s.client().Do(req)
			if err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
					if readErr == nil {
						trimmed := strings.TrimSpace(string(raw))
						if strings.HasPrefix(trimmed, "{") {
							var parsed struct {
								Ticket string `json:"ticket"`
							}
							if json.Unmarshal(raw, &parsed) == nil && strings.TrimSpace(parsed.Ticket) != "" {
								return strings.TrimSpace(parsed.Ticket)
							}
						} else if trimmed != "" {
							return trimmed
						}
					}
				}
			}
		}
	}
	if nodeID != "" {
		return fmt.Sprintf("blob:%s@%s", hash, nodeID)
	}
	return ""
}

// Has reports whether a blob with the given BLAKE3 hash exists in the store along with its byte size.
func (s *BlobStore) Has(hash string) (int64, bool) {
	dst, err := s.blobPath(hash)
	if err != nil {
		return 0, false
	}
	info, err := os.Stat(dst)
	if err != nil || info.IsDir() {
		return 0, false
	}
	return info.Size(), true
}

// Open validates hash and opens the immutable blob file for streaming (e.g. via http.ServeContent).
func (s *BlobStore) Open(hash string) (*os.File, os.FileInfo, error) {
	dst, err := s.blobPath(hash)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(dst)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if info.IsDir() {
		_ = f.Close()
		return nil, nil, os.ErrNotExist
	}
	return f, info, nil
}

// ProbeIroh performs a fast (1.5s) HTTP or TCP reachability probe against the configured Iroh endpoint.
// Returns a clean disabled status when Endpoint is empty.
func (s *BlobStore) ProbeIroh(ctx context.Context) IrohStatus {
	if s == nil {
		return IrohStatus{Enabled: false}
	}
	endpoint := strings.TrimSpace(s.Iroh.Endpoint)
	nodeID := strings.TrimSpace(s.Iroh.NodeID)
	if endpoint == "" {
		return IrohStatus{
			Enabled: false,
			NodeID:  nodeID,
		}
	}

	status := IrohStatus{
		Enabled:  true,
		Endpoint: endpoint,
		NodeID:   nodeID,
	}

	if ctx == nil {
		ctx = context.Background()
	}
	pctx, cancel := context.WithTimeout(ctx, irohProbeTimeout)
	defer cancel()

	start := time.Now()
	if strings.HasPrefix(endpoint, "http://") || strings.HasPrefix(endpoint, "https://") {
		req, err := http.NewRequestWithContext(pctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return status
		}
		resp, err := s.client().Do(req)
		if err != nil {
			return status
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		status.LatencyMs = time.Since(start).Milliseconds()
		status.Reachable = resp.StatusCode < 500
		return status
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(pctx, "tcp", endpoint)
	if err != nil {
		return status
	}
	_ = conn.Close()
	status.LatencyMs = time.Since(start).Milliseconds()
	status.Reachable = true
	return status
}
