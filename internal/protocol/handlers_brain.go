package protocol

import (
	"net/http"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
)

func (s *Server) handleRetainClaim() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, c brain.Claim) (any, error) {
		if strings.TrimSpace(c.Statement) == "" {
			return nil, errStatus(http.StatusBadRequest, "statement is required")
		}
		c.Author = firstNonEmptyStr(c.Author, "api client")
		err := s.Brain.Retain(r.Context(), &c)
		return map[string]any{"claim": c, "embedded": len(c.Embedding) > 0, "embedding_dims": len(c.Embedding)}, err
	})
}

func (s *Server) handleRecallClaims() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Scope string `json:"scope"`
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}) (any, error) {
		claims, err := s.Brain.Recall(r.Context(), req.Scope, req.Query, req.Limit)
		return map[string]any{"claims": nonNil(claims)}, err
	})
}

func (s *Server) handleUpdateClaimStatus() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Status brain.ClaimStatus `json:"status"`
	}) (any, error) {
		if req.Status == "" {
			return nil, errStatus(http.StatusBadRequest, "status is required")
		}
		id := r.PathValue("id")
		return map[string]any{"id": id, "status": req.Status}, s.Brain.Store.UpdateClaimStatus(r.Context(), id, req.Status)
	})
}

func (s *Server) handleReflectBrain() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		return s.Workflows.CompileProjectContext(r.Context(), decodeOptionalJSON[struct {
			ProjectID string `json:"project_id"`
		}](r).ProjectID)
	})
}

func (s *Server) handleReindexBrain() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		res, err := s.Brain.Reindex(r.Context(), decodeOptionalJSON[struct{ Scope string }](r).Scope)
		return res, wrapErr(http.StatusBadRequest, err)
	})
}

func (s *Server) handleBrainCompact() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		return s.Brain.AutoCompact(r.Context(), decodeOptionalJSON[struct{ Threshold int }](r).Threshold)
	})
}
