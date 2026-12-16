package protocol

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"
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

var httpStatusErrorCodes = map[int]struct {
	code      string
	retryable bool
}{
	http.StatusBadRequest:          {"invalid_request", false},
	http.StatusUnprocessableEntity: {"invalid_request", false},
	http.StatusUnauthorized:        {"unauthorized", false},
	http.StatusForbidden:           {"forbidden", false},
	http.StatusNotFound:            {"not_found", false},
	http.StatusConflict:            {"conflict", false},
	http.StatusTooManyRequests:     {"rate_limited", true},
}

func hasAnySub(s string, subs ...string) bool {
	return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(s, sub) })
}

func resolveErrStatus(statusCode, preferred, fallback int) int {
	if statusCode > 0 && statusCode != http.StatusInternalServerError {
		return statusCode
	}
	if preferred >= 400 && preferred < 600 {
		return preferred
	}
	return fallback
}

func classifyDomainError(statusCode int, err error) (int, DomainErrorPayload) {
	if err == nil {
		return resolveErrStatus(statusCode, 0, http.StatusInternalServerError), DomainErrorPayload{Error: "Request failed", Code: "internal_error"}
	}
	if fe, ok := errors.AsType[*gitship.ForgeError](err); ok {
		return resolveErrStatus(statusCode, fe.StatusCode, http.StatusBadGateway), DomainErrorPayload{Error: fe.Summary, Code: fe.Code, Detail: fe.Detail, Retryable: fe.Retryable}
	}
	if ee, ok := errors.AsType[*engine.EngineError](err); ok {
		code := statusCode
		if code <= 0 {
			code = http.StatusBadGateway
		} else if code == http.StatusInternalServerError && ee.StatusCode >= 400 && ee.StatusCode < 600 {
			code = ee.StatusCode
		}
		return code, DomainErrorPayload{Error: ee.Summary, Code: ee.Code, Detail: ee.Detail, Retryable: ee.Retryable}
	}
	raw := strings.TrimSpace(err.Error())
	lower := strings.ToLower(raw)
	switch {
	case errors.Is(err, sql.ErrNoRows) || strings.Contains(lower, "sql: no rows"):
		return resolveErrStatus(statusCode, http.StatusNotFound, http.StatusNotFound), DomainErrorPayload{Error: "Resource not found", Code: "not_found", Detail: raw}
	case hasAnySub(lower, "pq:", "pgx:", "sqlstate", "database is locked", "sqlite", "failed to connect to `host="):
		return resolveErrStatus(statusCode, http.StatusServiceUnavailable, http.StatusServiceUnavailable), DomainErrorPayload{Error: "Database temporarily unavailable", Code: "database_unavailable", Detail: raw, Retryable: true}
	case hasAnySub(lower, "dial tcp", "connection refused", "connection reset", "no such host", "subscription runner", "context deadline exceeded", "i/o timeout", "unexpected eof"):
		c := engine.ClassifyError(err, statusCode)
		return resolveErrStatus(statusCode, http.StatusBadGateway, http.StatusBadGateway), DomainErrorPayload{Error: c.Summary, Code: c.Code, Detail: c.Detail, Retryable: c.Retryable}
	}
	if statusCode <= 0 {
		statusCode = http.StatusInternalServerError
	}
	if meta, ok := httpStatusErrorCodes[statusCode]; ok {
		return statusCode, DomainErrorPayload{Error: raw, Code: meta.code, Detail: raw, Retryable: meta.retryable}
	}
	retryable := statusCode == http.StatusBadGateway || statusCode == http.StatusServiceUnavailable || statusCode == http.StatusGatewayTimeout
	return statusCode, DomainErrorPayload{Error: firstNonEmptyStr(raw, "Internal server error"), Code: "internal_error", Detail: raw, Retryable: retryable}
}

func providerTurnError(err error, model string) *engine.EngineError {
	return engine.ClassifyError(err, 0).WithModelOutcome(model, "Pantheon stopped this turn")
}

func writeDomainError(w http.ResponseWriter, statusCode int, err error) {
	code, payload := classifyDomainError(statusCode, err)
	writeJSON(w, code, payload)
}
