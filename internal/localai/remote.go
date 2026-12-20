package localai

import (
	"bytes"
	"context"
	"os/exec"
	"strings"
	"time"
)

type remoteProvider struct {
	status ProviderStatus
	client RemoteClient
}

func newRemoteProvider(st ProviderStatus, client RemoteClient) Provider {
	return &remoteProvider{
		status: st,
		client: client,
	}
}

func (r *remoteProvider) Name() string           { return "remote" }
func (r *remoteProvider) Status() ProviderStatus { return r.status }

func (r *remoteProvider) Prewarm(context.Context, PrewarmRequest) {}

func (r *remoteProvider) remoteText(ctx context.Context, timeout time.Duration, fn func(context.Context) (string, error), sanitize func(string) string) (string, error) {
	if r.client == nil {
		return "", nil
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	raw, err := fn(ctx)
	if err != nil {
		return "", err
	}
	return sanitize(raw), nil
}

func (r *remoteProvider) StreamComplete(ctx context.Context, req CompleteRequest, onDelta func(delta string)) (string, error) {
	suffix, err := r.remoteText(ctx, 0,
		func(c context.Context) (string, error) { return r.client.SuggestText(c, req) },
		func(s string) string { return SanitizeGhostSuffix(req.Prefix, s) },
	)
	if err != nil || suffix == "" {
		return "", err
	}
	if onDelta != nil {
		onDelta(suffix)
	}
	return suffix, nil
}

func (r *remoteProvider) SummarizeTitle(ctx context.Context, req TabTitleRequest) (string, error) {
	return r.remoteText(ctx, 2000*time.Millisecond,
		func(c context.Context) (string, error) { return r.client.SummarizeTitleRemote(c, req) },
		SanitizeTabTitle,
	)
}

// ocrBounded runs fn in a goroutine and returns ctx.Err() when the context is done first.
func ocrBounded(ctx context.Context, fn func() (string, error)) (string, error) {
	type ocrResult struct {
		text string
		err  error
	}
	done := make(chan ocrResult, 1)
	go func() {
		text, err := fn()
		done <- ocrResult{text: text, err: err}
	}()
	select {
	case res := <-done:
		return res.text, res.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (r *remoteProvider) OCRImage(ctx context.Context, imagePath string) (string, error) {
	// If compiled with native Vision.framework (e.g. darwin/arm64 on macOS 15 with provider=remote), use it directly.
	if r.status.VisionAvailable {
		ocrCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		text, err := ocrBounded(ocrCtx, func() (string, error) { return ocrImageAppleNative(imagePath) })
		cancel()
		if err == nil && strings.TrimSpace(text) != "" {
			return text, nil
		}
	}
	// On Linux / non-Apple platforms, optionally use tesseract if installed on PATH (short timeout, silent skip otherwise).
	bin, err := exec.LookPath("tesseract")
	if err != nil {
		return "", nil
	}
	ocrCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ocrCtx, bin, imagePath, "stdout", "--psm", "6")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", nil
	}
	return strings.TrimSpace(out.String()), nil
}
