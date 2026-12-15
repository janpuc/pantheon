package tui

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
)

func makeTestPNG(t *testing.T, w, h int, noisy bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	var seed uint32 = 0x12345678
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if noisy {
				seed ^= seed << 13
				seed ^= seed >> 17
				seed ^= seed << 5
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8(seed),
					G: uint8(seed >> 8),
					B: uint8(seed >> 16),
					A: 255,
				})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 256), G: uint8(y % 256), B: 180, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestSupportsKittyGraphicsGating(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	for _, vars := range []map[string]string{
		{"TERM_PROGRAM": "ghostty"},
		{"GHOSTTY_RESOURCES_DIR": "/usr/share/ghostty"},
		{"KITTY_WINDOW_ID": "3"},
		{"TERM_PROGRAM": "WezTerm"},
		{"TERM": "xterm-kitty"},
	} {
		if !SupportsKittyGraphics(true, true, false, env(vars)) {
			t.Fatalf("expected SupportsKittyGraphics=true for %v", vars)
		}
	}
	// Disabled when inline_images=false, SSH, non-TTY, TERM=dumb, or unsupported terminal.
	if SupportsKittyGraphics(true, false, false, env(map[string]string{"TERM_PROGRAM": "ghostty"})) {
		t.Fatal("expected inline_images=false to disable Kitty Graphics")
	}
	if SupportsKittyGraphics(true, true, true, env(map[string]string{"TERM_PROGRAM": "ghostty"})) {
		t.Fatal("expected SSH mode to disable Kitty Graphics")
	}
	if SupportsKittyGraphics(false, true, false, env(map[string]string{"KITTY_WINDOW_ID": "1"})) {
		t.Fatal("expected non-TTY to disable Kitty Graphics")
	}
	if SupportsKittyGraphics(true, true, false, env(map[string]string{"TERM": "dumb", "KITTY_WINDOW_ID": "1"})) {
		t.Fatal("expected TERM=dumb to disable Kitty Graphics")
	}
	if SupportsKittyGraphics(true, true, false, env(map[string]string{"TERM": "xterm-256color"})) {
		t.Fatal("expected plain xterm to disable Kitty Graphics")
	}
}

func TestRenderKittyThumbnailDownscaleAndChunking(t *testing.T) {
	// High-entropy 640x480 PNG produces a thumbnail > 4096 base64 bytes, exercising multi-chunk m=1..m=0.
	rawPNG := makeTestPNG(t, 640, 480, true)
	seq, cols, rows, origW, origH, err := RenderKittyThumbnail(rawPNG, 77, 80, 30)
	if err != nil {
		t.Fatalf("RenderKittyThumbnail failed: %v", err)
	}
	if origW != 640 || origH != 480 {
		t.Fatalf("expected orig 640x480, got %dx%d", origW, origH)
	}
	if cols <= 0 || cols > 48 || rows <= 0 || rows > 14 {
		t.Fatalf("expected cols<=48 and rows<=14, got %dx%d", cols, rows)
	}

	// Verify exact APC G chunk framing (4096-byte payload chunks with m=1..m=0).
	parts := strings.Split(strings.TrimSuffix(seq, "\x1b\\"), "\x1b\\")
	if len(parts) < 2 {
		t.Fatalf("expected multi-chunk Kitty Graphics sequence, got %d chunk(s)", len(parts))
	}
	wantFirstPrefix := fmt.Sprintf("\x1b_Ga=T,f=100,t=d,i=77,c=%d,r=%d,q=2,m=1;", cols, rows)
	if !strings.HasPrefix(parts[0], wantFirstPrefix) {
		t.Fatalf("first chunk prefix mismatch: got %q, want prefix %q", parts[0][:min(len(parts[0]), 64)], wantFirstPrefix)
	}

	var reassembled strings.Builder
	for i, part := range parts {
		header, b64Chunk, ok := strings.Cut(part, ";")
		if !ok {
			t.Fatalf("chunk %d missing ';' separator", i)
		}
		if len(b64Chunk) > 4096 {
			t.Fatalf("chunk %d exceeds 4096 bytes: %d", i, len(b64Chunk))
		}
		if i > 0 {
			wantMore := pick(i == len(parts)-1, 0, 1)
			wantHdr := fmt.Sprintf("\x1b_Gm=%d,q=2", wantMore)
			if header != wantHdr {
				t.Fatalf("chunk %d header mismatch: got %q, want %q", i, header, wantHdr)
			}
		}
		reassembled.WriteString(b64Chunk)
	}

	decodedBytes, err := base64.StdEncoding.DecodeString(reassembled.String())
	if err != nil {
		t.Fatalf("reassembled base64 decode failed: %v", err)
	}
	thumbImg, err := png.Decode(bytes.NewReader(decodedBytes))
	if err != nil {
		t.Fatalf("reassembled PNG decode failed: %v", err)
	}
	if thumbImg.Bounds().Dx() >= 640 || thumbImg.Bounds().Dy() >= 480 {
		t.Fatalf("expected downscaled thumbnail smaller than 640x480, got %dx%d", thumbImg.Bounds().Dx(), thumbImg.Bounds().Dy())
	}
}

func TestKittyImgCacheBoundedLRU(t *testing.T) {
	c := newKittyImgCache(24)
	for i := 0; i < 24; i++ {
		c.Put(kittyImgCacheKey{artifactID: fmt.Sprintf("art-%02d", i), maxCols: 40}, kittyImgEntry{filename: fmt.Sprintf("f-%02d.png", i)})
	}
	if c.Len() != 24 {
		t.Fatalf("expected cache len 24, got %d", c.Len())
	}
	// Touch art-00 so art-01 becomes the LRU victim.
	if _, ok := c.Get(kittyImgCacheKey{artifactID: "art-00", maxCols: 40}); !ok {
		t.Fatal("expected art-00 in cache")
	}
	c.Put(kittyImgCacheKey{artifactID: "art-24", maxCols: 40}, kittyImgEntry{filename: "f-24.png"})
	if c.Len() != 24 {
		t.Fatalf("expected LRU cache to stay bounded at 24, got %d", c.Len())
	}
	if _, ok := c.Get(kittyImgCacheKey{artifactID: "art-01", maxCols: 40}); ok {
		t.Fatal("expected art-01 to be evicted as LRU")
	}
	if _, ok := c.Get(kittyImgCacheKey{artifactID: "art-00", maxCols: 40}); !ok {
		t.Fatal("expected recently touched art-00 to remain cached")
	}
}

func TestKittyCaptionClearAllAndAsyncModelRender(t *testing.T) {
	// Clean caption must have ZERO forbidden middle dots.
	cap := FormatInlineImageCaption("screenshot.png", 1280, 720)
	if cap != "screenshot.png  1280x720" || strings.Contains(cap, "·") {
		t.Fatalf("unexpected inline image caption: %q", cap)
	}
	if KittyClearAllSeq != "\x1b_Ga=d,d=A,q=2\x1b\\" {
		t.Fatalf("unexpected KittyClearAllSeq: %q", KittyClearAllSeq)
	}

	pngBytes := makeTestPNG(t, 120, 80, false)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/artifacts/img-1/download" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	var clearBuf bytes.Buffer
	m := NewModel(NewClient(srv.URL, ""), "")
	m.width, m.height, m.ready = 100, 32, true
	m.inlineImagesEnabled = true
	m.inbox.InlineImagesEnabled = true
	m.statusReporter = NewStatusReporter(&clearBuf, true)

	art := brain.Artifact{ID: "img-1", Filename: "diagram.png", MimeType: "image/png", SizeBytes: int64(len(pngBytes))}
	m.items = []ChatItem{{Role: "user", Text: "Look at this", Attachments: []brain.Artifact{art}}}
	cmd := m.cmdFetchInlineImagesForItems(m.items)
	if cmd == nil {
		t.Fatal("expected cmdFetchInlineImagesForItems to return async fetch command")
	}
	msg := cmd()
	updated, _ := m.Update(msg)
	m = updated.(Model)

	// Rendered Stream document now embeds the Kitty Graphics sequence + clean caption.
	streamDoc := strings.Join(m.streamDocLines, "\n")
	if !strings.Contains(streamDoc, "\x1b_Ga=T,f=100,t=d,i=") {
		t.Fatalf("expected Stream doc to include Kitty Graphics sequence")
	}
	if !strings.Contains(stripOSCAndCSI(streamDoc), "diagram.png  120x80") {
		t.Fatalf("expected Stream doc to include clean caption, got %q", stripOSCAndCSI(streamDoc))
	}
	if strings.Contains(stripOSCAndCSI(streamDoc), "·") {
		t.Fatalf("forbidden middle dot found in inline image Stream output")
	}

	// /clear emits KittyClearAllSeq.
	clearBuf.Reset()
	updated, _ = m.clearStreamCanvas()
	m = updated.(Model)
	if !strings.Contains(clearBuf.String(), KittyClearAllSeq) {
		t.Fatalf("expected /clear to emit KittyClearAllSeq, got %q", clearBuf.String())
	}

	// Tab switch away from Stream emits KittyClearAllSeq.
	clearBuf.Reset()
	updated, _ = m.switchTab(TabProjects, false)
	m = updated.(Model)
	if !strings.Contains(clearBuf.String(), KittyClearAllSeq) {
		t.Fatalf("expected tab switch away from Stream to emit KittyClearAllSeq, got %q", clearBuf.String())
	}
}
