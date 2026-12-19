package tui

import (
	"bytes"
	"container/list"
	"encoding/base64"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/janpuc/pantheon/internal/brain"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	// KittyClearAllSeq deletes all placed Kitty Graphics images cleanly.
	KittyClearAllSeq = "\x1b_Ga=d,d=A,q=2\x1b\\"

	kittyImgCacheMax     = 24
	kittyMaxDecodedBytes = 8_000_000 // Stay under Rex's 10 MB per-block silent eviction.
	kittyMaxCols         = 48
	kittyMaxRows         = 14
	kittyNarrowMaxRows   = 7 // 5 to 7 row thumbnails at 60 columns.
	kittyChunkSize       = 4096
	kittyCellPxW         = 12
	kittyCellPxH         = 24
)

// KittyDeleteImageSeq deletes one placed Kitty Graphics image and frees its terminal memory.
func KittyDeleteImageSeq(id uint32) string {
	if id == 0 {
		return ""
	}
	return fmt.Sprintf("\x1b_Ga=d,d=I,i=%d,q=2\x1b\\", id)
}

// SupportsKittyGraphics reports whether inline Kitty Graphics Protocol rendering is enabled and supported.
func SupportsKittyGraphics(isTTY, inlineEnabled, isSSH bool, getenv func(string) string) bool {
	if !isTTY || !inlineEnabled || isSSH {
		return false
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	term := strings.ToLower(strings.TrimSpace(getenv("TERM")))
	if term == "dumb" {
		return false
	}
	if getenv("KITTY_WINDOW_ID") != "" || getenv("GHOSTTY_RESOURCES_DIR") != "" || getenv("WEZTERM_EXECUTABLE") != "" || getenv("WEZTERM_PANE") != "" || getenv("REX_SESSION") != "" {
		return true
	}
	tp := strings.ToLower(strings.TrimSpace(getenv("TERM_PROGRAM")))
	for _, known := range []string{"ghostty", "kitty", "wezterm", "rex"} {
		if strings.Contains(tp, known) || strings.Contains(term, known) {
			return true
		}
	}
	return false
}

// IsImageArtifact reports whether an artifact represents a decodable inline image.
func IsImageArtifact(a brain.Artifact) bool {
	for _, mt := range []string{a.MimeType, a.ContentType} {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(mt)), "image/") {
			return true
		}
	}
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(a.Filename)))
	return slices.Contains([]string{".png", ".jpg", ".jpeg", ".gif", ".webp"}, ext)
}

// FormatInlineImageCaption formats a clean caption "filename  WxH" with zero middle dots.
func FormatInlineImageCaption(filename string, origW, origH int) string {
	name := defaultIfEmpty(filename, "image")
	if origW > 0 && origH > 0 {
		return fmt.Sprintf("%s  %dx%d", name, origW, origH)
	}
	return name
}

func kittyImageIDForArtifact(artifactID string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.TrimSpace(artifactID)))
	if v := h.Sum32() & 0x00ffffff; v != 0 {
		return v
	}
	return 1
}

type kittyImgCacheKey struct {
	artifactID       string
	maxCols, maxRows int
}

type kittyImgEntry struct {
	imgID        uint32
	seq          string
	cols         int
	rows         int
	origW        int
	origH        int
	decodedBytes int
	filename     string
}

type kittyCacheNode struct {
	key kittyImgCacheKey
	val kittyImgEntry
}

// kittyImgCache is a bounded LRU cache of pre-encoded Kitty Graphics thumbnails,
// enforcing both an entry cap and a decoded RGBA byte budget (4 bytes per pixel).
type kittyImgCache struct {
	mu        sync.Mutex
	cap       int
	maxBytes  int
	usedBytes int
	order     *list.List
	entries   map[kittyImgCacheKey]*list.Element
}

func newKittyImgCache(capacity int) *kittyImgCache {
	return newKittyImgCacheWithBudget(capacity, kittyMaxDecodedBytes)
}

func newKittyImgCacheWithBudget(capacity, maxBytes int) *kittyImgCache {
	if capacity <= 0 {
		capacity = kittyImgCacheMax
	}
	if maxBytes <= 0 {
		maxBytes = kittyMaxDecodedBytes
	}
	return &kittyImgCache{
		cap:      capacity,
		maxBytes: maxBytes,
		order:    list.New(),
		entries:  make(map[kittyImgCacheKey]*list.Element, capacity),
	}
}

func (c *kittyImgCache) Get(key kittyImgCacheKey) (kittyImgEntry, bool) {
	if c == nil {
		return kittyImgEntry{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		return kittyImgEntry{}, false
	}
	c.order.MoveToFront(el)
	return el.Value.(kittyCacheNode).val, true
}

// Put inserts or replaces an entry and returns any evicted image IDs so the caller can
// free their terminal placements.
func (c *kittyImgCache) Put(key kittyImgCacheKey, val kittyImgEntry) []uint32 {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.order == nil {
		c.order = list.New()
	}
	if c.entries == nil {
		c.entries = make(map[kittyImgCacheKey]*list.Element, c.cap)
	}
	if c.maxBytes <= 0 {
		c.maxBytes = kittyMaxDecodedBytes
	}
	if el, ok := c.entries[key]; ok {
		old := el.Value.(kittyCacheNode).val
		c.usedBytes = max(0, c.usedBytes-max(0, old.decodedBytes))
		el.Value = kittyCacheNode{key: key, val: val}
		c.usedBytes += max(0, val.decodedBytes)
		c.order.MoveToFront(el)
	} else {
		el := c.order.PushFront(kittyCacheNode{key: key, val: val})
		c.entries[key] = el
		c.usedBytes += max(0, val.decodedBytes)
	}
	var evicted []uint32
	for c.order.Len() > 1 && (c.order.Len() > c.cap || c.usedBytes > c.maxBytes) {
		tail := c.order.Back()
		if tail == nil {
			break
		}
		node := tail.Value.(kittyCacheNode)
		delete(c.entries, node.key)
		c.order.Remove(tail)
		c.usedBytes = max(0, c.usedBytes-max(0, node.val.decodedBytes))
		if node.val.imgID != 0 {
			evicted = append(evicted, node.val.imgID)
		}
	}
	return evicted
}

func (c *kittyImgCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *kittyImgCache) UsedBytes() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.usedBytes
}

func (c *kittyImgCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
	c.usedBytes = 0
	if c.order != nil {
		c.order.Init()
	}
}

// RenderKittyThumbnail decodes PNG/JPEG/GIF/WebP bytes, scales proportionally to a crisp thumbnail
// (clamped to maxCols<=48, maxRows<=14), re-encodes as PNG, and emits chunked Kitty Graphics APC G.
func RenderKittyThumbnail(imgData []byte, imgID uint32, maxCols, maxRows int) (seq string, cols, rows, origW, origH int, err error) {
	if len(imgData) == 0 {
		return "", 0, 0, 0, 0, errors.New("empty image payload")
	}
	src, _, err := image.Decode(bytes.NewReader(imgData))
	if err != nil {
		return "", 0, 0, 0, 0, fmt.Errorf("decode image: %w", err)
	}
	bounds := src.Bounds()
	origW, origH = bounds.Dx(), bounds.Dy()
	if origW <= 0 || origH <= 0 {
		return "", 0, 0, 0, 0, errors.New("invalid image dimensions")
	}

	if maxCols <= 0 || maxCols > kittyMaxCols {
		maxCols = kittyMaxCols
	}
	if maxRows <= 0 || maxRows > kittyMaxRows {
		maxRows = kittyMaxRows
	}

	// Calculate proportional terminal cell dimensions (assuming ~1:2 cell width:height aspect ratio).
	aspect := float64(origW) / float64(origH)
	wAtMaxRows := aspect * float64(maxRows) * float64(kittyCellPxH) / float64(kittyCellPxW)
	if wAtMaxRows <= float64(maxCols) {
		rows = maxRows
		cols = max(1, min(maxCols, int(math.Round(wAtMaxRows))))
	} else {
		cols = maxCols
		hAtMaxCols := float64(maxCols) * float64(kittyCellPxW) / (aspect * float64(kittyCellPxH))
		rows = max(1, min(maxRows, int(math.Round(hAtMaxCols))))
	}

	// Downscale proportionally via CatmullRom to fit within (cols*cellPxW, rows*cellPxH).
	dstW, dstH := kittyThumbDimensions(origW, origH, cols, rows)

	var outImg image.Image = src
	if dstW != origW || dstH != origH {
		dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, bounds, xdraw.Over, nil)
		outImg = dst
	}

	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, outImg); err != nil {
		return "", 0, 0, 0, 0, fmt.Errorf("encode png thumbnail: %w", err)
	}
	if imgID == 0 {
		imgID = 1
	}

	encoded := base64.StdEncoding.EncodeToString(pngBuf.Bytes())
	seq = formatKittyChunks(encoded, imgID, cols, rows)
	return seq, cols, rows, origW, origH, nil
}

func formatKittyChunks(b64 string, imgID uint32, cols, rows int) string {
	if len(b64) <= kittyChunkSize {
		return fmt.Sprintf("\x1b_Ga=T,U=1,f=100,t=d,i=%d,c=%d,r=%d,q=2;%s\x1b\\", imgID, cols, rows, b64)
	}
	var b strings.Builder
	b.Grow(len(b64) + (len(b64)/kittyChunkSize+2)*48)
	for off, idx := 0, 0; off < len(b64); off, idx = off+kittyChunkSize, idx+1 {
		end := min(len(b64), off+kittyChunkSize)
		chunk := b64[off:end]
		more := pick(end < len(b64), 1, 0)
		if idx == 0 {
			fmt.Fprintf(&b, "\x1b_Ga=T,U=1,f=100,t=d,i=%d,c=%d,r=%d,q=2,m=%d;%s\x1b\\", imgID, cols, rows, more, chunk)
		} else {
			fmt.Fprintf(&b, "\x1b_Gm=%d,q=2;%s\x1b\\", more, chunk)
		}
	}
	return b.String()
}

const kittyPlaceholder = '\U0010EEEE'

// Kitty indexes rows and columns by position in this combining mark table.
var kittyDiacritics = []rune("\u0305\u030d\u030e\u0310\u0312\u033d\u033e\u033f\u0346\u034a\u034b\u034c\u0350\u0351\u0352\u0357\u035b\u0363\u0364\u0365\u0366\u0367\u0368\u0369\u036a\u036b\u036c\u036d\u036e\u036f\u0483\u0484\u0485\u0486\u0487\u0592\u0593\u0594\u0595\u0597\u0598\u0599\u059c\u059d\u059e\u059f\u05a0\u05a1")

func RenderInlineImageBlock(theme Theme, entry kittyImgEntry) string {
	var b strings.Builder
	if entry.imgID != 0 {
		for row := range min(entry.rows, len(kittyDiacritics)) {
			// Rex needs a default background. The foreground encodes the image ID.
			fmt.Fprintf(&b, "\x1b[49;38;2;%d;%d;%dm", entry.imgID>>16&255, entry.imgID>>8&255, entry.imgID&255)
			for col := range min(entry.cols, len(kittyDiacritics)) {
				b.WriteRune(kittyPlaceholder)
				b.WriteRune(kittyDiacritics[row])
				b.WriteRune(kittyDiacritics[col])
			}
			b.WriteString("\x1b[39m\n")
		}
	}
	b.WriteString(theme.MetaText.Render(FormatInlineImageCaption(entry.filename, entry.origW, entry.origH)))
	return b.String()
}

func previewImage(id string) brain.Artifact {
	return brain.Artifact{ID: strings.TrimPrefix(strings.TrimSpace(id), "artifact://"), Filename: "preview.png", MimeType: "image/png"}
}

func kittyThumbDimensions(origW, origH, cols, rows int) (int, int) {
	if origW <= 0 || origH <= 0 || cols <= 0 || rows <= 0 {
		return 0, 0
	}
	targetMaxW, targetMaxH := cols*kittyCellPxW, rows*kittyCellPxH
	scale := min(1.0, min(float64(targetMaxW)/float64(origW), float64(targetMaxH)/float64(origH)))
	return max(1, int(math.Round(float64(origW)*scale))), max(1, int(math.Round(float64(origH)*scale)))
}

// kittyDecodedBytes returns the RGBA decoded byte size of a thumbnail (4 bytes per pixel).
func kittyDecodedBytes(origW, origH, cols, rows int) int {
	dstW, dstH := kittyThumbDimensions(origW, origH, cols, rows)
	return dstW * dstH * 4
}

func inlineImageMaxCols(availWidth int) int {
	return max(12, min(kittyMaxCols, availWidth-6))
}

func inlineImageMaxRows(availWidth int) int {
	return pick(availWidth <= 70, kittyNarrowMaxRows, kittyMaxRows)
}

func inlineImageKey(id string, width int) kittyImgCacheKey {
	return kittyImgCacheKey{id, inlineImageMaxCols(width), inlineImageMaxRows(width)}
}

func renderAttachmentImages(theme Theme, arts []brain.Artifact, availWidth int, enabled bool, cache *kittyImgCache) string {
	if !enabled || cache == nil || len(arts) == 0 {
		return ""
	}
	var blocks []string
	for _, a := range arts {
		if a.ID == "" || !IsImageArtifact(a) {
			continue
		}
		if ent, ok := cache.Get(inlineImageKey(a.ID, availWidth)); ok {
			blocks = append(blocks, RenderInlineImageBlock(theme, ent))
		}
	}
	return strings.Join(blocks, "\n")
}
