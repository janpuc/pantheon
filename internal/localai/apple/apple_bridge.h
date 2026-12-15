#ifndef PANTHEON_APPLE_BRIDGE_H
#define PANTHEON_APPLE_BRIDGE_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef void (*pantheon_apple_chunk_cb)(void *user_ctx, const char *delta, int is_final);

// Returns 1 if Apple FoundationModels is available on this machine, 0 otherwise (reason written to reason_buf).
int pantheon_apple_availability(char *reason_buf, int reason_cap);

// Returns 1 if Apple Vision OCR is available on this machine (macOS 15+).
int pantheon_apple_vision_available(void);

// Prewarms the on-device ANE KV cache asynchronously with recent context.
void pantheon_apple_prewarm(const char *context_json);

// Streams a completion for req_json, invoking cb for each incremental text delta.
// Can be cancelled immediately from another thread via pantheon_apple_cancel(token_id).
// Returns 0 on success, non-zero on error/cancellation (error text written to err_buf).
int pantheon_apple_stream_complete(
    uint64_t token_id,
    const char *req_json,
    pantheon_apple_chunk_cb cb,
    void *user_ctx,
    char *err_buf,
    int err_cap
);

// Cancels an in-flight streaming generation task identified by token_id.
void pantheon_apple_cancel(uint64_t token_id);

// Generates structured JSON outputs via @Generable constrained decoding.
// Return 0 on success (JSON written to out_buf), non-zero on failure.
int pantheon_apple_next_step(const char *req_json, char *out_buf, int out_cap);
int pantheon_apple_classify_cmd(const char *req_json, char *out_buf, int out_cap);
int pantheon_apple_triage_output(const char *req_json, char *out_buf, int out_cap);
int pantheon_apple_tab_title(const char *req_json, char *out_buf, int out_cap);

// Runs native Vision.framework VNRecognizeTextRequest OCR on image_path.
// Returns 0 on success (recognized UTF-8 text written to out_buf), non-zero on failure.
int pantheon_apple_ocr_image(const char *image_path, char *out_buf, int out_cap);

// Triggers a native macOS Force Touch trackpad haptic pulse via NSHapticFeedbackManager.
// pattern: 0 = alignment (light), 1 = levelChange (medium), 2 = generic (strong).
// Returns 1 if dispatched, 0 if disabled or unavailable.
int pantheon_apple_haptic(int pattern);

#ifdef __cplusplus
}
#endif

#endif // PANTHEON_APPLE_BRIDGE_H
