package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	ErrCodeSubRunnerUnreachable = "sub_runner_unreachable"
	ErrCodeRateLimited          = "rate_limited"
	ErrCodeUpstreamUnavailable  = "upstream_unavailable"
	ErrCodeTimeout              = "timeout"
	ErrCodeAuthExpired          = "auth_expired"
	ErrCodeInvalidRequest       = "invalid_request"
	ErrCodeCancelled            = "cancelled"
	ErrCodeProviderError        = "provider_error"

	maxRetryAfterWait = 10 * time.Second
)

var (
	defaultSubRunnerBackoffs = []time.Duration{
		1 * time.Second,
		2500 * time.Millisecond,
		5 * time.Second,
	}
	defaultAPIBackoffs = []time.Duration{
		1 * time.Second,
		2500 * time.Millisecond,
	}
	embeddedHTTPStatusRe = regexp.MustCompile(`(?i)\b(?:status|http)\s+(\d{3})\b`)
)

// EngineError wraps provider and transport failures with a clean human summary,
// stable machine code, preserved technical detail, and retryability signal.
type EngineError struct {
	Code       string        `json:"code"`
	Summary    string        `json:"summary"`
	Detail     string        `json:"detail,omitempty"`
	Retryable  bool          `json:"retryable"`
	StatusCode int           `json:"status_code,omitempty"`
	RetryAfter time.Duration `json:"-"`
	Cause      error         `json:"-"`
}

func (e *EngineError) Error() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Summary) != "" {
		return e.Summary
	}
	if strings.TrimSpace(e.Detail) != "" {
		return e.Detail
	}
	return "Model request failed"
}

func (e *EngineError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ClassifyError converts raw transport, HTTP, or provider errors into a structured EngineError.
func ClassifyError(err error, statusCode int) *EngineError {
	return classifyErrorInternal(err, statusCode, 0, false)
}

// ClassifySubRunnerError converts subscription runner failures into a structured EngineError,
// favoring sub_runner_unreachable for transient transport or 502/503/504 rollout errors.
func ClassifySubRunnerError(err error, statusCode int, retryAfter time.Duration) *EngineError {
	return classifyErrorInternal(err, statusCode, retryAfter, true)
}

func classifyErrorInternal(err error, statusCode int, retryAfter time.Duration, isSubRunner bool) *EngineError {
	if err == nil {
		return nil
	}
	var existing *EngineError
	if errors.As(err, &existing) {
		cp := *existing
		if statusCode > 0 && cp.StatusCode == 0 {
			cp.StatusCode = statusCode
		}
		if retryAfter > 0 && cp.RetryAfter == 0 {
			cp.RetryAfter = minDuration(retryAfter, maxRetryAfterWait)
		}
		return &cp
	}

	raw := strings.TrimSpace(err.Error())
	lower := strings.ToLower(raw)
	if !isSubRunner && (strings.Contains(lower, "subscription runner") || strings.Contains(lower, "pantheon-sub-runner") || strings.Contains(lower, "sub-runner")) {
		isSubRunner = true
	}

	if statusCode <= 0 {
		if m := embeddedHTTPStatusRe.FindStringSubmatch(raw); len(m) == 2 {
			if parsed, perr := strconv.Atoi(m[1]); perr == nil && parsed >= 100 && parsed <= 599 {
				statusCode = parsed
			}
		}
	}
	retryAfter = minDuration(retryAfter, maxRetryAfterWait)

	// Never retry explicit user or parent cancellation.
	if errors.Is(err, context.Canceled) {
		return &EngineError{
			Code:       ErrCodeCancelled,
			Summary:    "Request cancelled",
			Detail:     raw,
			Retryable:  false,
			StatusCode: statusCode,
			Cause:      err,
		}
	}

	// Auth / subscription login expiry (non-retryable).
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden ||
		containsAny(lower,
			"login expired", "not logged in", "not authenticated", "unauthenticated",
			"unauthorized", "invalid api key", "invalid_api_key", "authentication failed",
			"re-authenticate", "oauth token expired", "token expired", "credential expired",
		) {
		return &EngineError{
			Code:       ErrCodeAuthExpired,
			Summary:    "Subscription login expired (run pantheon doctor)",
			Detail:     raw,
			Retryable:  false,
			StatusCode: statusCode,
			Cause:      err,
		}
	}

	// Rate limit / quota throttling (retryable, honors Retry-After).
	if statusCode == http.StatusTooManyRequests ||
		containsAny(lower, "rate limit", "rate_limit", "too many requests", "resource_exhausted", "quota exceeded") {
		return &EngineError{
			Code:       ErrCodeRateLimited,
			Summary:    "Model rate-limited by provider",
			Detail:     raw,
			Retryable:  true,
			StatusCode: statusCode,
			RetryAfter: retryAfter,
			Cause:      err,
		}
	}

	// Client / bad request errors (non-retryable).
	if statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity ||
		statusCode == http.StatusNotFound || statusCode == http.StatusMethodNotAllowed {
		return &EngineError{
			Code:       ErrCodeInvalidRequest,
			Summary:    "Request rejected by model provider",
			Detail:     raw,
			Retryable:  false,
			StatusCode: statusCode,
			Cause:      err,
		}
	}

	// Timeouts (retryable).
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) ||
		containsAny(lower, "context deadline exceeded", "client.timeout", "i/o timeout", "idle timeout", "timed out", "tls handshake timeout") {
		return &EngineError{
			Code:       ErrCodeTimeout,
			Summary:    "Model timed out before responding",
			Detail:     raw,
			Retryable:  true,
			StatusCode: statusCode,
			RetryAfter: retryAfter,
			Cause:      err,
		}
	}

	// Transient transport / dial / EOF errors.
	isTransientTransport := containsAny(lower,
		"connection refused", "connection reset", "broken pipe", "unexpected eof",
		"no such host", "dial tcp", "server misbehaving", "stream closed without final result",
		"eof", "network is unreachable", "temporary failure in name resolution",
	)

	// Subscription runner unreachable during pod rollout or transient 502/503/504.
	if isSubRunner && (isTransientTransport || statusCode == http.StatusBadGateway || statusCode == http.StatusServiceUnavailable || statusCode == http.StatusGatewayTimeout) {
		return &EngineError{
			Code:       ErrCodeSubRunnerUnreachable,
			Summary:    "Subscription runner temporarily unreachable",
			Detail:     raw,
			Retryable:  true,
			StatusCode: statusCode,
			RetryAfter: retryAfter,
			Cause:      err,
		}
	}

	// Upstream provider 5xx / 529 overloaded / transient transport errors.
	if statusCode == http.StatusInternalServerError || statusCode == http.StatusBadGateway ||
		statusCode == http.StatusServiceUnavailable || statusCode == http.StatusGatewayTimeout ||
		statusCode == 529 || isTransientTransport || containsAny(lower, "overloaded", "bad gateway", "service unavailable") {
		return &EngineError{
			Code:       ErrCodeUpstreamUnavailable,
			Summary:    "Model provider temporarily unavailable",
			Detail:     raw,
			Retryable:  true,
			StatusCode: statusCode,
			RetryAfter: retryAfter,
			Cause:      err,
		}
	}

	return &EngineError{
		Code:       ErrCodeProviderError,
		Summary:    "Model request failed",
		Detail:     raw,
		Retryable:  false,
		StatusCode: statusCode,
		Cause:      err,
	}
}

// ParseRetryAfter parses an HTTP Retry-After header (seconds or HTTP-date) and caps it at 10s.
func ParseRetryAfter(val string) time.Duration {
	s := strings.TrimSpace(val)
	if s == "" {
		return 0
	}
	if secs, err := strconv.Atoi(s); err == nil {
		if secs <= 0 {
			return 0
		}
		return minDuration(time.Duration(secs)*time.Second, maxRetryAfterWait)
	}
	if t, err := http.ParseTime(s); err == nil {
		d := time.Until(t)
		if d <= 0 {
			return 0
		}
		return minDuration(d, maxRetryAfterWait)
	}
	return 0
}

// JitteredDelay applies +/-20% jitter to base so concurrent retries do not thundering-herd.
func JitteredDelay(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	factor := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(base) * factor)
}

// SleepContext waits for d or returns ctx.Err() if cancelled earlier.
func SleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func minDuration(a, b time.Duration) time.Duration {
	if a <= 0 {
		return 0
	}
	if b > 0 && a > b {
		return b
	}
	return a
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

// IsRetryableError reports whether err is classified as transient and safe to retry or fail over.
func IsRetryableError(err error) bool {
	if err == nil {
		return false
	}
	return ClassifyError(err, 0).Retryable
}

// FormatRetryStatus returns a short human progress label for retry attempts.
func FormatRetryStatus(target string, attempt, maxAttempts int) string {
	return fmt.Sprintf("Reconnecting to %s (%d/%d)", target, attempt, maxAttempts)
}
