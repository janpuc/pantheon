package tui

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image/png"
	"strings"
	"testing"
)

func TestSupportsKittyGraphicsGating(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	for _, vars := range []map[string]string{
		{"TERM_PROGRAM": "ghostty"},
		{"GHOSTTY_RESOURCES_DIR": "/usr/share/ghostty"},
		{"KITTY_WINDOW_ID": "3"},
		{"TERM_PROGRAM": "WezTerm"},
		{"TERM_PROGRAM": "rex"},
		{"REX_SESSION": "pantheon"},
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
	wantFirstPrefix := fmt.Sprintf("\x1b_Ga=T,U=1,f=100,t=d,i=77,c=%d,r=%d,q=2,m=1;", cols, rows)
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

func TestKittyImgCacheByteBudgetAndNarrowRows(t *testing.T) {
	c := newKittyImgCacheWithBudget(24, 2_000_000)
	if ev := c.Put(kittyImgCacheKey{artifactID: "a1", maxCols: 48}, kittyImgEntry{imgID: 101, decodedBytes: 900_000}); len(ev) != 0 {
		t.Fatalf("unexpected eviction on first insert: %v", ev)
	}
	if ev := c.Put(kittyImgCacheKey{artifactID: "a2", maxCols: 48}, kittyImgEntry{imgID: 102, decodedBytes: 900_000}); len(ev) != 0 {
		t.Fatalf("unexpected eviction under budget: %v", ev)
	}
	ev := c.Put(kittyImgCacheKey{artifactID: "a3", maxCols: 48}, kittyImgEntry{imgID: 103, decodedBytes: 900_000})
	if len(ev) != 1 || ev[0] != 101 {
		t.Fatalf("expected LRU image 101 evicted to stay under budget, got %v", ev)
	}
	if c.UsedBytes() > 2_000_000 {
		t.Fatalf("used bytes %d exceeded budget 2000000", c.UsedBytes())
	}
	if got := KittyDeleteImageSeq(101); got != "\x1b_Ga=d,d=I,i=101,q=2\x1b\\" {
		t.Fatalf("delete seq = %q", got)
	}
	if blk := RenderInlineImageBlock(DefaultTheme(), kittyImgEntry{imgID: 1, cols: 4, rows: 5, filename: "p.png", origW: 100, origH: 50}); strings.Count(blk, "\n") < 5 {
		t.Fatalf("expected multi-row image to reserve 5 lines, got %q", blk)
	}
	if rows := inlineImageMaxRows(60); rows > 7 {
		t.Fatalf("narrow 60-col pane must cap thumbnail to <=7 rows, got %d", rows)
	}
	if rows := inlineImageMaxRows(90); rows != kittyMaxRows {
		t.Fatalf("90-col pane max rows = %d, want %d", rows, kittyMaxRows)
	}
}
