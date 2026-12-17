package fabric

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zeebo/blake3"
)

func TestValidHash(t *testing.T) {
	emptySum := blake3.Sum256(nil)
	emptyHex := hex.EncodeToString(emptySum[:])
	if !ValidHash(emptyHex) {
		t.Fatalf("expected valid hash for empty blake3 digest %q", emptyHex)
	}

	invalid := []string{
		"",
		strings.ToUpper(emptyHex),
		emptyHex[:63],
		emptyHex + "0",
		"../" + emptyHex[:61],
		strings.Repeat("g", 64),
		strings.Repeat("a", 32) + "/" + strings.Repeat("b", 31),
		strings.Repeat("a", 63) + " ",
	}
	for _, h := range invalid {
		if ValidHash(h) {
			t.Errorf("expected ValidHash(%q) = false", h)
		}
	}
}

func TestBlobStorePutDedupRangeAndSecurity(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "blobs")
	bs, err := NewBlobStore(dir, IrohConfig{NodeID: "node-abc123"})
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}

	// Empty 0-byte blob must hash cleanly to the canonical BLAKE3 empty vector.
	emptyMeta, err := bs.Put(ctx, bytes.NewReader(nil), 1024)
	if err != nil {
		t.Fatalf("Put empty: %v", err)
	}
	const wantEmptyHash = "af1349b9f5f9a1a6a0404dea36dcc9499bcb25c9adc112b7cc9a93cae41f3262"
	if emptyMeta.Hash != wantEmptyHash || emptyMeta.SizeBytes != 0 || emptyMeta.Deduplicated {
		t.Fatalf("unexpected empty blob meta: %+v", emptyMeta)
	}
	if emptyMeta.IrohTicket != "blob:"+wantEmptyHash+"@node-abc123" {
		t.Fatalf("unexpected iroh ticket: %q", emptyMeta.IrohTicket)
	}

	// Normal payload upload and deduplication.
	payload := []byte("zero-drop fabric content-addressed payload 0123456789")
	m1, err := bs.Put(ctx, bytes.NewReader(payload), 1024)
	if err != nil {
		t.Fatalf("Put payload 1: %v", err)
	}
	if m1.Deduplicated || m1.SizeBytes != int64(len(payload)) || !ValidHash(m1.Hash) {
		t.Fatalf("unexpected meta 1: %+v", m1)
	}

	m2, err := bs.Put(ctx, bytes.NewReader(payload), 1024)
	if err != nil {
		t.Fatalf("Put payload 2: %v", err)
	}
	if !m2.Deduplicated || m2.Hash != m1.Hash || m2.SizeBytes != m1.SizeBytes {
		t.Fatalf("expected deduplicated meta 2, got: %+v", m2)
	}

	// Size limit enforcement.
	if _, err := bs.Put(ctx, bytes.NewReader(payload), 10); !errors.Is(err, ErrBlobTooLarge) {
		t.Fatalf("expected ErrBlobTooLarge, got: %v", err)
	}

	// Has & Open + Range serving via http.ServeContent.
	sz, ok := bs.Has(m1.Hash)
	if !ok || sz != int64(len(payload)) {
		t.Fatalf("Has(%s) = (%d, %v), want (%d, true)", m1.Hash, sz, ok, len(payload))
	}
	if _, ok := bs.Has("../etc/passwd"); ok {
		t.Fatal("Has must reject path traversal")
	}
	if _, _, err := bs.Open("../etc/passwd"); !errors.Is(err, ErrInvalidHash) {
		t.Fatalf("Open traversal err = %v, want ErrInvalidHash", err)
	}

	f, info, err := bs.Open(m1.Hash)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer f.Close()

	req := httptest.NewRequest(http.MethodGet, "/blobs/"+m1.Hash, nil)
	req.Header.Set("Range", "bytes=0-8")
	rec := httptest.NewRecorder()
	rec.Header().Set("ETag", `"`+m1.Hash+`"`)
	rec.Header().Set("X-Blake3", m1.Hash)
	http.ServeContent(rec, req, m1.Hash, info.ModTime(), f)

	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", rec.Code)
	}
	if got := rec.Body.String(); got != "zero-drop" {
		t.Fatalf("range body = %q, want %q", got, "zero-drop")
	}
	if rec.Header().Get("X-Blake3") != m1.Hash {
		t.Fatalf("missing X-Blake3 header")
	}
}

func TestBlobStoreConcurrentPutRace(t *testing.T) {
	ctx := context.Background()
	bs, err := NewBlobStore(filepath.Join(t.TempDir(), "blobs"), IrohConfig{})
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}
	payload := bytes.Repeat([]byte("concurrent-blake3-check-"), 128)
	wantSum := blake3.Sum256(payload)
	wantHash := hex.EncodeToString(wantSum[:])

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			meta, err := bs.Put(ctx, bytes.NewReader(payload), 0)
			if err != nil {
				errs <- err
				return
			}
			if meta.Hash != wantHash {
				errs <- errors.New("hash mismatch")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Put error: %v", err)
	}
}

func TestProbeIrohAndTicketEndpoint(t *testing.T) {
	ctx := context.Background()

	// Disabled when empty.
	bsDisabled, err := NewBlobStore(t.TempDir(), IrohConfig{})
	if err != nil {
		t.Fatalf("NewBlobStore: %v", err)
	}
	if st := bsDisabled.ProbeIroh(ctx); st.Enabled || st.Reachable {
		t.Fatalf("expected disabled Iroh status, got %+v", st)
	}

	// Reachable HTTP Iroh mock sidecar with ticket endpoint.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/ticket/") {
			hash := strings.TrimPrefix(r.URL.Path, "/ticket/")
			_, _ = io.WriteString(w, `{"ticket":"iroh-blob:`+hash+`@mock-sidecar"}`)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	bsHTTP, err := NewBlobStore(t.TempDir(), IrohConfig{Endpoint: srv.URL, NodeID: "fallback-node"})
	if err != nil {
		t.Fatalf("NewBlobStore HTTP: %v", err)
	}
	st := bsHTTP.ProbeIroh(ctx)
	if !st.Enabled || !st.Reachable || st.Endpoint != srv.URL {
		t.Fatalf("expected reachable HTTP Iroh status, got %+v", st)
	}
	meta, err := bsHTTP.Put(ctx, strings.NewReader("iroh-ticket-test"), 0)
	if err != nil {
		t.Fatalf("Put with Iroh endpoint: %v", err)
	}
	if meta.IrohTicket != "iroh-blob:"+meta.Hash+"@mock-sidecar" {
		t.Fatalf("unexpected fetched Iroh ticket: %q", meta.IrohTicket)
	}

	// Reachable raw TCP Iroh listener.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	bsTCP, err := NewBlobStore(t.TempDir(), IrohConfig{Endpoint: ln.Addr().String(), NodeID: "tcp-node"})
	if err != nil {
		t.Fatalf("NewBlobStore TCP: %v", err)
	}
	tcpStatus := bsTCP.ProbeIroh(ctx)
	if !tcpStatus.Enabled || !tcpStatus.Reachable {
		t.Fatalf("expected reachable TCP Iroh status, got %+v", tcpStatus)
	}
}
