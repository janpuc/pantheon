package localai

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestOCRBoundedReturnsOnTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	text, err := ocrBounded(ctx, func() (string, error) {
		<-release
		return "late", nil
	})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("helper waited %s for a slow OCR call", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want deadline exceeded, got %v", err)
	}
	if text != "" {
		t.Fatalf("want empty text on timeout, got %q", text)
	}
}

func TestOCRBoundedReturnsResultWhenFast(t *testing.T) {
	text, err := ocrBounded(context.Background(), func() (string, error) { return "hello", nil })
	if err != nil || text != "hello" {
		t.Fatalf("want hello with no error, got %q %v", text, err)
	}
}
