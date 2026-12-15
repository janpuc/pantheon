package protocol

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/auth"
	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/router"
)

type captureImageEngine struct {
	lastReq engine.TurnRequest
}

func (c *captureImageEngine) Name() string { return "api" }
func (c *captureImageEngine) RunTurn(_ context.Context, req engine.TurnRequest, onEvent func(engine.StreamEvent)) (*engine.TurnResult, error) {
	c.lastReq = req
	if onEvent != nil {
		onEvent(engine.StreamEvent{Type: "text_delta", Text: "seen"})
	}
	return &engine.TurnResult{Engine: "api", Model: req.Model, Text: "seen", Steps: 1}, nil
}

func encodeSolidPNG(t *testing.T, col color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, col)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestHydrateImageAttachmentsOrderingCapsAndStreamPeek(t *testing.T) {
	ctx := context.Background()
	store, err := brain.OpenStore(ctx, brain.DriverSQLite, ":memory:", t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	redPNG := encodeSolidPNG(t, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	bluePNG := encodeSolidPNG(t, color.RGBA{R: 0, G: 0, B: 255, A: 255})

	artRed, err := store.SaveFileArtifact(ctx, "", "", "red.png", "image/png", redPNG)
	if err != nil {
		t.Fatalf("save red: %v", err)
	}
	artBlue, err := store.SaveFileArtifact(ctx, "", "", "blue.png", "image/png", bluePNG)
	if err != nil {
		t.Fatalf("save blue: %v", err)
	}
	artTxt, err := store.SaveFileArtifact(ctx, "", "", "notes.txt", "text/plain", []byte("hello"))
	if err != nil {
		t.Fatalf("save txt: %v", err)
	}
	artSVG, err := store.SaveFileArtifact(ctx, "", "", "icon.svg", "image/svg+xml", []byte("<svg></svg>"))
	if err != nil {
		t.Fatalf("save svg: %v", err)
	}
	// Oversized image (>10 MiB) must be skipped gracefully without failing the turn.
	oversized := make([]byte, maxImageArtifactBytes+64)
	copy(oversized, redPNG)
	artBig, err := store.SaveFileArtifact(ctx, "", "", "huge.png", "image/png", oversized)
	if err != nil {
		t.Fatalf("save huge: %v", err)
	}

	// 1. Positional ordering (#1 = blue, #2 = red), non-images & missing & oversized skipped gracefully.
	prompt := fmt.Sprintf("First [Attachment #1: blue.png (%s)] then (%s) (%s) (artifact://missing123) (%s) and second [Attachment #2: red.png (%s)]",
		artBlue.ID, artTxt.ID, artSVG.ID, artBig.ID, artRed.ID)
	imgs := hydrateImageAttachments(ctx, store, prompt, []string{artRed.ID, artBlue.ID}, nil)
	if len(imgs) != 2 {
		t.Fatalf("expected 2 hydrated images, got %d (%+v)", len(imgs), imgs)
	}
	if imgs[0].Filename != "blue.png" || imgs[1].Filename != "red.png" {
		t.Fatalf("expected exact positional order [blue.png, red.png], got [%s, %s]", imgs[0].Filename, imgs[1].Filename)
	}
	if imgs[0].DataBase64 != base64.StdEncoding.EncodeToString(bluePNG) {
		t.Fatalf("image #1 base64 mismatch")
	}
	if imgs[1].DataBase64 != base64.StdEncoding.EncodeToString(redPNG) {
		t.Fatalf("image #2 base64 mismatch")
	}

	// 2. Cap at 8 images per turn.
	var manyIDs []string
	for i := 0; i < 10; i++ {
		a, serr := store.SaveFileArtifact(ctx, "", "", fmt.Sprintf("img-%d.png", i), "image/png", redPNG)
		if serr != nil {
			t.Fatalf("save img %d: %v", i, serr)
		}
		manyIDs = append(manyIDs, a.ID)
	}
	capped := hydrateImageAttachments(ctx, store, "Inspect all", manyIDs, nil)
	if len(capped) != maxImagesPerTurn {
		t.Fatalf("expected cap at %d images, got %d", maxImagesPerTurn, len(capped))
	}

	// 3. End-to-end Stream chat AND Side-Peek (? / fork: true) both hydrate images onto TurnRequest.Images.
	capEng := &captureImageEngine{}
	au, _ := auth.New(ctx, auth.Config{Mode: "none"})
	srv := &Server{
		Brain:   brain.NewEngine(store, "", ""),
		Router:  router.New(store, "test/vision"),
		Engines: engine.NewRegistry(capEng),
		Auth:    au,
		Broker:  NewBroker(),
	}
	h := srv.Handler()

	// Stream turn
	streamBody, _ := json.Marshal(map[string]any{
		"message":     fmt.Sprintf("Compare %s and %s", artRed.ID, artBlue.ID),
		"attachments": []string{artRed.ID, artBlue.ID},
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/stream/chat", bytes.NewReader(streamBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("stream chat status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(capEng.lastReq.Images) != 2 || capEng.lastReq.Images[0].Filename != "red.png" || capEng.lastReq.Images[1].Filename != "blue.png" {
		t.Fatalf("stream turn did not hydrate images in order: %+v", capEng.lastReq.Images)
	}
	if !strings.Contains(capEng.lastReq.UserPrompt, "Image #1: red.png") || !strings.Contains(capEng.lastReq.UserPrompt, "Image #2: blue.png") {
		t.Fatalf("expected prompt to associate image block order, got:\n%s", capEng.lastReq.UserPrompt)
	}

	// Side-Peek (? / fork: true) turn
	peekBody, _ := json.Marshal(map[string]any{
		"message": fmt.Sprintf("? What color is %s", artBlue.ID),
		"fork":    true,
	})
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/v1/stream/chat", bytes.NewReader(peekBody)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("side-peek chat status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if len(capEng.lastReq.Images) != 1 || capEng.lastReq.Images[0].Filename != "blue.png" {
		t.Fatalf("side-peek turn did not hydrate image: %+v", capEng.lastReq.Images)
	}
}
