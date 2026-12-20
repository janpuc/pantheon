package engine

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	ErrCodeSubRunnerUnreachable = "sub_runner_unreachable"
	ErrCodeRateLimited          = "rate_limited"
	ErrCodeUpstreamUnavailable  = "upstream_unavailable"
	ErrCodeTimeout              = "timeout"
	ErrCodeOutputLimit          = "output_limit"
	ErrCodeAuthExpired          = "auth_expired"
	ErrCodeInvalidRequest       = "invalid_request"
	ErrCodeCancelled            = "cancelled"
	ErrCodeProviderError        = "provider_error"
	ErrCodeWorkError            = "work_error"
	ErrCodeCleanupFailed        = "cleanup_failed"

	maxRetryAfterWait = 10 * time.Second

	// postErrorUsageDrain bounds how long a stream is read after an error frame.
	postErrorUsageDrain = 3 * time.Second
)

var (
	defaultSubRunnerBackoffs = []time.Duration{1 * time.Second, 2500 * time.Millisecond, 5 * time.Second}
	defaultAPIBackoffs       = []time.Duration{1 * time.Second, 2500 * time.Millisecond}
	embeddedHTTPStatusRe     = regexp.MustCompile(`(?i)\b(?:status|http)\s+(\d{3})\b`)
	modelUnavailableRe       = regexp.MustCompile(`\bmodel(?:\s+(?:"[^"]+"|'[^']+'))?\s+(?:(?:is|was)\s+)?(?:not found|unavailable|not available)\b`)
)

// EngineError wraps provider and transport failures with a clean human summary,
// stable machine code, preserved technical detail, and retryability signal.
type EngineError struct {
	Code       string        `json:"code"`
	Summary    string        `json:"summary"`
	Detail     string        `json:"detail,omitempty"`
	Retryable  bool          `json:"retryable"`
	StatusCode int           `json:"status_code,omitempty"`
	Refusal    string        `json:"refusal,omitempty"`
	RetryAfter time.Duration `json:"-"`
	Cause      error         `json:"-"`
}

func (e *EngineError) Error() string {
	if e == nil {
		return ""
	}
	return firstNonEmpty(strings.TrimSpace(e.Summary), strings.TrimSpace(e.Detail), "Model request failed")
}

func (e *EngineError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func ClassifyError(err error, statusCode int) *EngineError {
	return classifyErrorInternal(err, statusCode, 0, false)
}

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
		if cp.RefusedModel() {
			cp.Retryable = false
			cp.RetryAfter = 0
		} else if retryAfter > 0 && cp.RetryAfter == 0 {
			cp.RetryAfter = minDuration(retryAfter, maxRetryAfterWait)
		}
		return &cp
	}

	raw := strings.TrimSpace(err.Error())
	lower := strings.ToLower(raw)
	if !isSubRunner && containsAny(lower, "subscription runner", "pantheon-sub-runner", "sub-runner") {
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
	mk := func(code, summary string, retryable bool) *EngineError {
		ee := &EngineError{Code: code, Summary: summary, Detail: raw, Retryable: retryable, StatusCode: statusCode, Cause: err}
		if retryable {
			ee.RetryAfter = retryAfter
		}
		return ee
	}

	var netErr net.Error
	isTransientTransport := containsAny(lower,
		"connection refused", "connection reset", "broken pipe", "unexpected eof",
		"no such host", "dial tcp", "server misbehaving", "stream closed without final result",
		"eof", "network is unreachable", "temporary failure in name resolution",
	)

	switch {
	case errors.Is(err, context.Canceled):
		return mk(ErrCodeCancelled, "Request cancelled", false)
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden ||
		statusCode == 0 && containsAny(lower, "login expired", "not logged in", "not authenticated", "unauthenticated", "unauthorized", "invalid api key", "invalid_api_key", "authentication failed", "re-authenticate", "oauth token expired", "token expired", "credential expired"):
		return mk(ErrCodeAuthExpired, "Subscription login expired (run pantheon doctor)", false)
	case (statusCode == 0 || statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity) &&
		(containsAny(lower, "malformed", "invalid arguments", "invalid field type", "invalid_arguments", "invalid_tool_arguments", "tool_use_failed", "failed_generation") ||
			strings.Contains(lower, "arguments") && containsAny(lower, "invalid", "not valid json", "must be a json object")):
		return mk(ErrCodeWorkError, "Model request or tool arguments were invalid", false)
	case (statusCode == 0 || statusCode == http.StatusBadRequest || statusCode == http.StatusUnprocessableEntity) && explicitModelRefusal(lower):
		return mk(ErrCodeProviderError, "Model provider refused the request", false)
	case statusCode == 0 && strings.Contains(lower, "invalid_request_error"):
		return mk(ErrCodeWorkError, "Model request was invalid", false)
	case slices.Contains([]int{http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusNotFound, http.StatusMethodNotAllowed}, statusCode):
		return mk(ErrCodeInvalidRequest, "Request rejected by model provider", false)
	case statusCode == http.StatusTooManyRequests ||
		statusCode == 0 && containsAny(lower, "rate limit", "rate_limit", "too many requests", "resource_exhausted", "quota exceeded", "quota exhausted", "insufficient_quota"):
		return mk(ErrCodeRateLimited, "Model rate-limited by provider", true)
	case statusCode == http.StatusRequestTimeout || statusCode == http.StatusConflict || statusCode == http.StatusTooEarly:
		return mk(ErrCodeUpstreamUnavailable, "Model provider temporarily unavailable", true)
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) ||
		containsAny(lower, "context deadline exceeded", "client.timeout", "i/o timeout", "idle timeout", "timed out", "tls handshake timeout"):
		return mk(ErrCodeTimeout, "Model timed out before responding", true)
	case isSubRunner && (isTransientTransport || slices.Contains([]int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}, statusCode)):
		return mk(ErrCodeSubRunnerUnreachable, "Subscription runner temporarily unreachable", true)
	case (statusCode >= 500 && statusCode <= 599) ||
		isTransientTransport || containsAny(lower, "overloaded", "bad gateway", "service unavailable"):
		return mk(ErrCodeUpstreamUnavailable, "Model provider temporarily unavailable", true)
	default:
		return mk(ErrCodeProviderError, "Model request failed", false)
	}
}

// RefusedModel reports whether a provider rejected this model without a retryable status.
func (e *EngineError) RefusedModel() bool {
	if e.Code == ErrCodeWorkError || e.Code == ErrCodeCleanupFailed {
		return false
	}
	if e.Refusal != "" {
		return true
	}
	switch e.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	case 0, http.StatusBadRequest, http.StatusUnprocessableEntity:
		return explicitModelRefusal(strings.ToLower(e.Detail))
	default:
		return false
	}
}

func explicitModelRefusal(detail string) bool {
	return containsAny(detail, "missingsessionid", "missing_session_id", "missing x-opencode-session", "model_not_found", "model_unavailable", "model refused", "invalid_parameter_error", "range of max_tokens") ||
		modelUnavailableRe.MatchString(detail)
}

// ProviderFailure reports whether the workflow may fail over to another model.
func (e *EngineError) ProviderFailure() bool {
	if e == nil {
		return false
	}
	switch e.Code {
	case ErrCodeCancelled, ErrCodeOutputLimit, ErrCodeWorkError, ErrCodeCleanupFailed:
		return false
	case ErrCodeSubRunnerUnreachable, ErrCodeRateLimited, ErrCodeUpstreamUnavailable, ErrCodeTimeout, ErrCodeAuthExpired, ErrCodeProviderError:
		return true
	default:
		return e.RefusedModel()
	}
}

// ModelFinishRefusal reports explicit provider refusals from a successful transport.
func ModelFinishRefusal(finishReason string) error {
	if refusal := modelRefusal(finishReason); refusal != nil {
		return refusal
	}
	return nil
}

func modelRefusal(code string) *EngineError {
	switch code {
	case "content_filter", "data_inspection_failed", "content_policy_violation":
		return &EngineError{Code: ErrCodeProviderError, Summary: "Content filter rejected request", Detail: code, Refusal: "content_filter"}
	case "refusal", "model_refusal":
		return &EngineError{Code: ErrCodeProviderError, Summary: "Model refused the request", Detail: "model_refusal", Refusal: "model_refusal"}
	default:
		return nil
	}
}

// WithModelOutcome keeps raw provider diagnostics out of the human summary.
func (e *EngineError) WithModelOutcome(model, outcome string) *EngineError {
	cp := *e
	if e.Code == ErrCodeCancelled || model == "" {
		return &cp
	}
	provider, display, found := strings.Cut(model, "/")
	if !found {
		provider, display = "model gateway", model
	} else if provider == "sub" {
		provider, display, _ = strings.Cut(display, "/")
	}
	if provider == "opencode-go" {
		provider = "OpenCode Go"
	}
	if display == "" {
		display = model
	}
	reason := "provider error"
	switch {
	case e.Refusal == "content_filter":
		reason = "content filter rejected the request"
	case e.Refusal == "model_refusal":
		reason = "model refusal"
	case containsAny(strings.ToLower(e.Detail), "missingsessionid", "missing_session_id", "missing x-opencode-session"):
		reason = "missing session header"
	case e.Code == ErrCodeAuthExpired:
		reason = "authorization refused"
	case e.Code == ErrCodeInvalidRequest:
		reason = "invalid request"
	case e.Code == ErrCodeRateLimited:
		reason = "provider rate limit"
	case e.Code == ErrCodeTimeout:
		reason = "response timed out"
	case e.Code == ErrCodeOutputLimit:
		reason = "ran out of output budget while thinking"
	case e.Code == ErrCodeSubRunnerUnreachable:
		reason = "model runner unavailable"
	case e.Code == ErrCodeUpstreamUnavailable:
		reason = "provider unavailable"
	}
	action := "could not complete the request"
	if e.RefusedModel() || e.Code == ErrCodeAuthExpired || e.Code == ErrCodeInvalidRequest {
		action = "refused the request"
	}
	cp.Summary = fmt.Sprintf("%s via %s %s (%s), so %s.", display, provider, action, reason, outcome)
	return &cp
}

// ParseRetryAfter parses an HTTP Retry-After header (seconds or HTTP-date) and caps it at 10s.
func ParseRetryAfter(val string) time.Duration {
	s := strings.TrimSpace(val)
	if s == "" {
		return 0
	}
	if secs, err := strconv.Atoi(s); err == nil && secs > 0 {
		return minDuration(time.Duration(secs)*time.Second, maxRetryAfterWait)
	}
	if t, err := http.ParseTime(s); err == nil {
		if d := time.Until(t); d > 0 {
			return minDuration(d, maxRetryAfterWait)
		}
	}
	return 0
}

func JitteredDelay(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	return time.Duration(float64(base) * (0.8 + rand.Float64()*0.4))
}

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

func FormatRetryStatus(target string, attempt, maxAttempts int) string {
	return fmt.Sprintf("Reconnecting to %s (%d/%d)", target, attempt, maxAttempts)
}

// retryLoop executes fn with exponential backoff, +/-20% jitter, Retry-After support,
// and status notifications. fn returns (result, classifiedErr, stopRetrying).
func retryLoop[T any](ctx context.Context, target string, backoffs []time.Duration, onStatus func(phase, msg string), fn func() (T, *EngineError, bool)) (T, error) {
	maxAttempts := 1 + len(backoffs)
	var zero T
	for attempt := 0; attempt < maxAttempts; attempt++ {
		val, ee, stop := fn()
		if ee == nil {
			return val, nil
		}
		if stop || ee.RefusedModel() || !ee.Retryable || ctx.Err() != nil || attempt >= maxAttempts-1 {
			return zero, ee
		}
		wait := max(JitteredDelay(backoffs[attempt]), minDuration(ee.RetryAfter, maxRetryAfterWait))
		longWait := wait > 2*time.Second
		quotaWait := ee.Code == ErrCodeRateLimited && longWait
		if onStatus != nil {
			if quotaWait {
				onStatus("quota_wait", "Waiting to retry after a provider rate limit")
			} else {
				phase := "retrying"
				if longWait {
					phase = "retry_wait"
				}
				onStatus(phase, FormatRetryStatus(target, attempt+2, maxAttempts))
			}
		}
		if sleepErr := SleepContext(ctx, wait); sleepErr != nil {
			return zero, ClassifyError(sleepErr, 0)
		}
		if onStatus != nil && longWait {
			phase := "retry_ready"
			if quotaWait {
				phase = "quota_ready"
			}
			onStatus(phase, "Retrying the model request")
		}
	}
	return zero, ClassifyError(fmt.Errorf("%s unavailable", target), http.StatusServiceUnavailable)
}
