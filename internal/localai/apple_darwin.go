//go:build darwin && arm64 && cgo

package localai

/*
#cgo CFLAGS: -I${SRCDIR}/apple
#cgo LDFLAGS: -L${SRCDIR}/apple -lpantheon_apple_ai -L/usr/lib/swift -Wl,-rpath,/usr/lib/swift -framework AppKit -framework Vision -framework ImageIO -framework Foundation -framework CoreGraphics -lobjc
#include <stdlib.h>
#include "apple_bridge.h"

extern void pantheonAppleChunkTrampoline(void *user_ctx, char *delta, int is_final);

static int pantheon_apple_stream_complete_go(
    uint64_t token_id,
    const char *req_json,
    void *user_ctx,
    char *err_buf,
    int err_cap
) {
    return pantheon_apple_stream_complete(
        token_id,
        req_json,
        (pantheon_apple_chunk_cb)pantheonAppleChunkTrampoline,
        user_ctx,
        err_buf,
        err_cap
    );
}
*/
import "C"

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime/cgo"
	"strings"
	"sync/atomic"
	"unsafe"
)

var nextAppleTokenID atomic.Uint64

type appleStreamCallback struct {
	prefix   string
	onDelta  func(delta string)
	final    strings.Builder
	rejected bool
}

//export pantheonAppleChunkTrampoline
func pantheonAppleChunkTrampoline(userCtx unsafe.Pointer, delta *C.char, isFinal C.int) {
	if userCtx == nil || delta == nil {
		return
	}
	h := cgo.Handle(uintptr(userCtx))
	cb, ok := h.Value().(*appleStreamCallback)
	if !ok || cb == nil || cb.rejected {
		return
	}
	txt := C.GoString(delta)
	if isFinal != 0 {
		cb.final.Reset()
		if txt != "" {
			if isMidWordUppercaseGlue(cb.prefix, txt) {
				cb.rejected = true
				return
			}
			cb.final.WriteString(txt)
		}
		return
	}
	if txt != "" {
		if cb.final.Len() == 0 && isMidWordUppercaseGlue(cb.prefix, txt) {
			cb.rejected = true
			return
		}
		cb.final.WriteString(txt)
		if cb.onDelta != nil {
			cb.onDelta(txt)
		}
	}
}

func probeApplePlatform() (nativeCompiled bool, appleOK bool, appleReason string, visionOK bool) {
	var buf [256]C.char
	ok := C.pantheon_apple_availability(&buf[0], C.int(len(buf)))
	vis := C.pantheon_apple_vision_available()
	return true, ok != 0, strings.TrimSpace(C.GoString(&buf[0])), vis != 0
}

func ocrImageAppleNative(imagePath string) (string, error) {
	cPath := C.CString(imagePath)
	defer C.free(unsafe.Pointer(cPath))
	buf := make([]C.char, 16*1024)
	rc := C.pantheon_apple_ocr_image(cPath, &buf[0], C.int(len(buf)))
	if rc != 0 {
		return "", fmt.Errorf("apple vision ocr failed")
	}
	return strings.TrimSpace(C.GoString(&buf[0])), nil
}

func performAppleHaptic(pattern int) bool {
	if pattern < 0 || pattern > 2 {
		return false
	}
	return C.pantheon_apple_haptic(C.int(pattern)) != 0
}

func hapticsNativeSupported() bool {
	return true
}

type appleProvider struct {
	status       ProviderStatus
	remote       Provider
	demoted      atomic.Bool
	demoteReason atomic.Value // string
}

func newAppleProvider(st ProviderStatus, remote RemoteClient) Provider {
	var rem Provider
	if remote != nil {
		rem = newRemoteProvider(st, remote)
	}
	return &appleProvider{
		status: st,
		remote: rem,
	}
}

func (a *appleProvider) Name() string {
	if a.demoted.Load() && a.remote != nil {
		return "remote"
	}
	return "apple"
}

func (a *appleProvider) Status() ProviderStatus {
	st := a.status
	if a.demoted.Load() {
		st.AppleAvailable = false
		if a.remote != nil {
			st.Active = "remote"
		}
		if reason, ok := a.demoteReason.Load().(string); ok && reason != "" {
			st.AppleReason = reason
			st.FallbackReason = reason
		}
	}
	return st
}

// checkAndDemoteIfUnavailable re-probes Apple FoundationModels after a non-cancelled runtime failure.
// If the ANE platform is currently unavailable (e.g. model asset evicted or thermal/system throttle),
// it trips the atomic circuit breaker so subsequent keystrokes route straight to remote without repeated CGO misses.
func (a *appleProvider) checkAndDemoteIfUnavailable() {
	_, appleOK, reason, _ := probePlatform()
	if !appleOK {
		if reason != "" {
			a.demoteReason.Store(reason)
		}
		a.demoted.Store(true)
	}
}

func (a *appleProvider) Prewarm(ctx context.Context, req PrewarmRequest) {
	if a.demoted.Load() {
		if a.remote != nil {
			a.remote.Prewarm(ctx, req)
		}
		return
	}
	b, err := json.Marshal(req)
	if err != nil {
		return
	}
	cJSON := C.CString(string(b))
	defer C.free(unsafe.Pointer(cJSON))
	C.pantheon_apple_prewarm(cJSON)
}

func (a *appleProvider) StreamComplete(ctx context.Context, req CompleteRequest, onDelta func(delta string)) (string, error) {
	if a.demoted.Load() {
		if a.remote != nil {
			return a.remote.StreamComplete(ctx, req, onDelta)
		}
		return "", fmt.Errorf("apple neural engine temporarily unavailable")
	}
	b, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	tokenID := nextAppleTokenID.Add(1)
	cbState := &appleStreamCallback{
		prefix:  req.Prefix,
		onDelta: onDelta,
	}
	handle := cgo.NewHandle(cbState)
	defer handle.Delete()

	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			C.pantheon_apple_cancel(C.uint64_t(tokenID))
		case <-stopWatch:
		}
	}()

	cJSON := C.CString(string(b))
	defer C.free(unsafe.Pointer(cJSON))
	var errBuf [256]C.char
	rc := C.pantheon_apple_stream_complete_go(
		C.uint64_t(tokenID),
		cJSON,
		unsafe.Pointer(uintptr(handle)),
		&errBuf[0],
		C.int(len(errBuf)),
	)
	close(stopWatch)

	if rc != 0 {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		a.checkAndDemoteIfUnavailable()
		if a.remote != nil {
			return a.remote.StreamComplete(ctx, req, onDelta)
		}
		return "", fmt.Errorf("apple complete: %s", strings.TrimSpace(C.GoString(&errBuf[0])))
	}
	if cbState.rejected {
		return "", nil
	}
	return SanitizeGhostSuffix(req.Prefix, cbState.final.String()), nil
}

func (a *appleProvider) NextStep(ctx context.Context, req NextStepRequest) (string, error) {
	if !a.demoted.Load() {
		b, err := json.Marshal(req)
		if err != nil {
			return "", err
		}
		cJSON := C.CString(string(b))
		defer C.free(unsafe.Pointer(cJSON))
		var outBuf [1024]C.char
		if C.pantheon_apple_next_step(cJSON, &outBuf[0], C.int(len(outBuf))) == 0 {
			var res struct {
				Chip string `json:"chip"`
			}
			if json.Unmarshal([]byte(C.GoString(&outBuf[0])), &res) == nil {
				if clean := SanitizeNextStep(res.Chip); clean != "" {
					return clean, nil
				}
			}
		} else if ctx.Err() == nil {
			a.checkAndDemoteIfUnavailable()
		}
	}
	if a.remote != nil {
		return a.remote.NextStep(ctx, req)
	}
	return "", nil
}

func (a *appleProvider) ClassifyCommand(ctx context.Context, req ClassifyCommandRequest) (CommandRisk, error) {
	fast, auth := ClassifyCommandFast(req.Command)
	if auth {
		return fast, nil
	}
	if !a.demoted.Load() {
		b, err := json.Marshal(req)
		if err == nil {
			cJSON := C.CString(string(b))
			defer C.free(unsafe.Pointer(cJSON))
			var outBuf [1024]C.char
			if C.pantheon_apple_classify_cmd(cJSON, &outBuf[0], C.int(len(outBuf))) == 0 {
				var res struct {
					Risk  string `json:"risk"`
					Gloss string `json:"gloss"`
				}
				if json.Unmarshal([]byte(C.GoString(&outBuf[0])), &res) == nil {
					gloss := SanitizeCommandGloss(res.Gloss)
					if gloss != "" {
						risk := NormalizeRiskLevel(res.Risk)
						if fast.Risk == RiskDestructive {
							risk = RiskDestructive
						}
						return CommandRisk{Risk: risk, Gloss: gloss}, nil
					}
				}
			} else if ctx.Err() == nil {
				a.checkAndDemoteIfUnavailable()
			}
		}
	}
	if a.remote != nil {
		return a.remote.ClassifyCommand(ctx, req)
	}
	return fast, nil
}

func (a *appleProvider) TriageOutput(ctx context.Context, req TriageOutputRequest) (string, error) {
	if !a.demoted.Load() {
		b, err := json.Marshal(req)
		if err == nil {
			cJSON := C.CString(string(b))
			defer C.free(unsafe.Pointer(cJSON))
			var outBuf [1024]C.char
			if C.pantheon_apple_triage_output(cJSON, &outBuf[0], C.int(len(outBuf))) == 0 {
				var res struct {
					Summary string `json:"summary"`
				}
				if json.Unmarshal([]byte(C.GoString(&outBuf[0])), &res) == nil {
					if clean := SanitizeTriageSummary(res.Summary); clean != "" {
						return clean, nil
					}
				}
			} else if ctx.Err() == nil {
				a.checkAndDemoteIfUnavailable()
			}
		}
	}
	if a.remote != nil {
		return a.remote.TriageOutput(ctx, req)
	}
	return DeterministicTriageOutput(req.Output), nil
}

func (a *appleProvider) SummarizeTitle(ctx context.Context, req TabTitleRequest) (string, error) {
	if !a.demoted.Load() {
		b, err := json.Marshal(req)
		if err == nil {
			cJSON := C.CString(string(b))
			defer C.free(unsafe.Pointer(cJSON))
			var outBuf [1024]C.char
			if C.pantheon_apple_tab_title(cJSON, &outBuf[0], C.int(len(outBuf))) == 0 {
				var res struct {
					Title string `json:"title"`
				}
				if json.Unmarshal([]byte(C.GoString(&outBuf[0])), &res) == nil {
					if clean := SanitizeTabTitle(res.Title); clean != "" {
						return clean, nil
					}
				}
			} else if ctx.Err() == nil {
				a.checkAndDemoteIfUnavailable()
			}
		}
	}
	if a.remote != nil {
		return a.remote.SummarizeTitle(ctx, req)
	}
	return "", nil
}

func (a *appleProvider) OCRImage(_ context.Context, imagePath string) (string, error) {
	return ocrImageAppleNative(imagePath)
}
