package protocol

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/janpuc/pantheon/internal/engine"
	"github.com/janpuc/pantheon/internal/gitship"
)

func TestClassifyAndWriteDomainError(t *testing.T) {
	t.Run("sql ErrNoRows maps to 404 without leaking SQL", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writeDomainError(rec, http.StatusInternalServerError, sql.ErrNoRows)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404, got %d", rec.Code)
		}
		var payload DomainErrorPayload
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if payload.Code != "not_found" || strings.Contains(strings.ToLower(payload.Error), "sql:") {
			t.Fatalf("unexpected payload: %+v", payload)
		}
		if payload.Retryable {
			t.Fatalf("expected non-retryable 404, got %+v", payload)
		}
	})

	t.Run("raw pq database error maps to 503 without leaking pq prefix", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writeDomainError(rec, http.StatusInternalServerError, errors.New("pq: remaining connection slots are reserved for superuser"))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503, got %d", rec.Code)
		}
		var payload DomainErrorPayload
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if payload.Code != "database_unavailable" || !payload.Retryable {
			t.Fatalf("unexpected payload: %+v", payload)
		}
		if strings.Contains(strings.ToLower(payload.Error), "pq:") {
			t.Fatalf("primary error leaked SQL internals: %q", payload.Error)
		}
	})

	t.Run("raw ClusterIP dial tcp maps to clean upstream error", func(t *testing.T) {
		rec := httptest.NewRecorder()
		rawErr := errors.New(`call subscription runner: Post "http://pantheon-sub-runner:9090/v1/turn": dial tcp 10.43.88.84:9090: connect: connection refused`)
		writeDomainError(rec, http.StatusBadGateway, rawErr)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("expected 502, got %d", rec.Code)
		}
		var payload DomainErrorPayload
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if payload.Code != engine.ErrCodeSubRunnerUnreachable || !payload.Retryable {
			t.Fatalf("expected sub_runner_unreachable retryable, got %+v", payload)
		}
		if strings.Contains(payload.Error, "10.43.88.84") || strings.Contains(payload.Error, "dial tcp") {
			t.Fatalf("primary error leaked internal transport details: %q", payload.Error)
		}
	})

	t.Run("ForgeError preserves structured status and message", func(t *testing.T) {
		rec := httptest.NewRecorder()
		fe := &gitship.ForgeError{
			StatusCode: http.StatusConflict,
			Code:       "branch_exists",
			Summary:    "Branch already exists on remote repository",
			Detail:     "HTTP 409: Reference already exists",
			Retryable:  false,
		}
		writeDomainError(rec, http.StatusInternalServerError, fe)
		if rec.Code != http.StatusConflict {
			t.Fatalf("expected 409, got %d", rec.Code)
		}
		var payload DomainErrorPayload
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if payload.Code != "branch_exists" || payload.Error != fe.Summary || payload.Retryable {
			t.Fatalf("unexpected ForgeError payload: %+v", payload)
		}
	})
}
