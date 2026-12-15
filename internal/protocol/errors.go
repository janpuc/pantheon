package protocol

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/gitship"
)

// DomainErrorPayload is the canonical structured error envelope returned across all REST handlers and SSE streams.
type DomainErrorPayload struct {
	Error     string `json:"error"`
	Code      string `json:"code"`
	Detail    string `json:"detail,omitempty"`
	Retryable bool   `json:"retryable"`
}

func classifyDomainError(statusCode int, err error) (int, DomainErrorPayload) {
	if err == nil {
		if statusCode <= 0 {
			statusCode = http.StatusInternalServerError
		}
		return statusCode, DomainErrorPayload{
			Error: "Request failed",
			Code:  "internal_error",
		}
	}

	// 1. Forge / GitShip structured errors (401/403/404/409/422/429).
	var fe *gitship.ForgeError
	if errors.As(err, &fe) {
		httpStatus := statusCode
		if httpStatus <= 0 || httpStatus == http.StatusInternalServerError {
			if fe.StatusCode >= 400 && fe.StatusCode < 600 {
				httpStatus = fe.StatusCode
			} else {
				httpStatus = http.StatusBadGateway
			}
		}
		return httpStatus, DomainErrorPayload{
			Error:     fe.Summary,
			Code:      fe.Code,
			Detail:    fe.Detail,
			Retryable: fe.Retryable,
		}
	}

	// 2. Engine structured errors (sub_runner_unreachable, rate_limited, upstream_unavailable, timeout, auth_expired).
	var ee *engine.EngineError
	if errors.As(err, &ee) {
		httpStatus := statusCode
		if httpStatus <= 0 {
			httpStatus = http.StatusBadGateway
		}
		if ee.StatusCode >= 400 && ee.StatusCode < 600 && httpStatus == http.StatusInternalServerError {
			httpStatus = ee.StatusCode
		}
		return httpStatus, DomainErrorPayload{
			Error:     ee.Summary,
			Code:      ee.Code,
			Detail:    ee.Detail,
			Retryable: ee.Retryable,
		}
	}

	raw := strings.TrimSpace(err.Error())
	lower := strings.ToLower(raw)

	// 3. Database / SQL errors (never leak pq:/pgx:/sql:/sqlite internals as primary message).
	if errors.Is(err, sql.ErrNoRows) || strings.Contains(lower, "sql: no rows") {
		if statusCode <= 0 || statusCode == http.StatusInternalServerError {
			statusCode = http.StatusNotFound
		}
		return statusCode, DomainErrorPayload{
			Error:     "Resource not found",
			Code:      "not_found",
			Detail:    raw,
			Retryable: false,
		}
	}
	if strings.Contains(lower, "pq:") || strings.Contains(lower, "pgx:") ||
		strings.Contains(lower, "sqlstate") || strings.Contains(lower, "database is locked") ||
		strings.Contains(lower, "sqlite") || strings.Contains(lower, "failed to connect to `host=") {
		if statusCode <= 0 || statusCode == http.StatusInternalServerError {
			statusCode = http.StatusServiceUnavailable
		}
		return statusCode, DomainErrorPayload{
			Error:     "Database temporarily unavailable",
			Code:      "database_unavailable",
			Detail:    raw,
			Retryable: true,
		}
	}

	// 4. Transport / ClusterIP / upstream provider errors.
	if strings.Contains(lower, "dial tcp") || strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "connection reset") || strings.Contains(lower, "no such host") ||
		strings.Contains(lower, "subscription runner") || strings.Contains(lower, "context deadline exceeded") ||
		strings.Contains(lower, "i/o timeout") || strings.Contains(lower, "unexpected eof") {
		classified := engine.ClassifyError(err, statusCode)
		httpStatus := statusCode
		if httpStatus <= 0 || httpStatus == http.StatusInternalServerError {
			httpStatus = http.StatusBadGateway
		}
		return httpStatus, DomainErrorPayload{
			Error:     classified.Summary,
			Code:      classified.Code,
			Detail:    classified.Detail,
			Retryable: classified.Retryable,
		}
	}

	// 5. Explicit HTTP client status codes (400, 401, 403, 404, 409, 422, 429).
	if statusCode <= 0 {
		statusCode = http.StatusInternalServerError
	}
	switch statusCode {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return statusCode, DomainErrorPayload{
			Error:     raw,
			Code:      "invalid_request",
			Detail:    raw,
			Retryable: false,
		}
	case http.StatusUnauthorized:
		return statusCode, DomainErrorPayload{
			Error:     raw,
			Code:      "unauthorized",
			Detail:    raw,
			Retryable: false,
		}
	case http.StatusForbidden:
		return statusCode, DomainErrorPayload{
			Error:     raw,
			Code:      "forbidden",
			Detail:    raw,
			Retryable: false,
		}
	case http.StatusNotFound:
		return statusCode, DomainErrorPayload{
			Error:     raw,
			Code:      "not_found",
			Detail:    raw,
			Retryable: false,
		}
	case http.StatusConflict:
		return statusCode, DomainErrorPayload{
			Error:     raw,
			Code:      "conflict",
			Detail:    raw,
			Retryable: false,
		}
	case http.StatusTooManyRequests:
		return statusCode, DomainErrorPayload{
			Error:     raw,
			Code:      "rate_limited",
			Detail:    raw,
			Retryable: true,
		}
	}

	// 6. Fallback 5xx: sanitize any internal error string that looks like raw Go/network plumbing.
	retryable := statusCode == http.StatusBadGateway || statusCode == http.StatusServiceUnavailable || statusCode == http.StatusGatewayTimeout
	summary := raw
	if summary == "" {
		summary = "Internal server error"
	}
	return statusCode, DomainErrorPayload{
		Error:     summary,
		Code:      "internal_error",
		Detail:    raw,
		Retryable: retryable,
	}
}

func writeDomainError(w http.ResponseWriter, statusCode int, err error) {
	code, payload := classifyDomainError(statusCode, err)
	writeJSON(w, code, payload)
}
