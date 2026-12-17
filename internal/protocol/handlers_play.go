package protocol

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/workflow"
)

func (s *Server) handleStartSketch() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, req workflow.SketchInput) (any, error) {
		if s.Workflows == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "workflow manager is not configured")
		}
		return s.Workflows.StartSketch(r.Context(), req)
	})
}

func (s *Server) handleListSketches() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if s.Workflows == nil {
			return map[string]any{"sketches": []workflow.Sketch{}, "count": 0}, nil
		}
		sketches, err := s.Workflows.ListSketches(r.Context())
		return map[string]any{"sketches": nonNil(sketches), "count": len(sketches)}, err
	})
}

func (s *Server) handleIterateSketch() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Message string `json:"message"`
	}) (any, error) {
		if s.Workflows == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "workflow manager is not configured")
		}
		id := strings.TrimSpace(r.PathValue("id"))
		if strings.TrimSpace(req.Message) == "" {
			return nil, errStatus(http.StatusBadRequest, "message is required")
		}
		return s.Workflows.IterateSketch(r.Context(), id, req.Message)
	})
}

func (s *Server) handlePromoteSketch() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req workflow.PromoteSketchInput) (any, error) {
		if s.Workflows == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "workflow manager is not configured")
		}
		return s.Workflows.PromoteSketch(r.Context(), strings.TrimSpace(r.PathValue("id")), req)
	})
}

func (s *Server) handleDiscardSketch() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if s.Workflows == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "workflow manager is not configured")
		}
		return s.Workflows.DiscardSketch(r.Context(), strings.TrimSpace(r.PathValue("id")))
	})
}

func (s *Server) handleStartArena() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, req workflow.ArenaInput) (any, error) {
		if s.Workflows == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "workflow manager is not configured")
		}
		arena, err := s.Workflows.StartArena(r.Context(), req)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, wrapErr(http.StatusNotFound, err)
		}
		return arena, wrapErr(http.StatusBadRequest, err)
	})
}

func (s *Server) handleGetArena() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if s.Workflows == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "workflow manager is not configured")
		}
		id := strings.TrimSpace(r.PathValue("id"))
		arena, err := s.Workflows.GetArena(r.Context(), id)
		return arena, wrapNotFound(err, "arena", id, http.StatusInternalServerError)
	})
}

func (s *Server) handlePickArena() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req workflow.ArenaPickInput) (any, error) {
		if s.Workflows == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "workflow manager is not configured")
		}
		arena, err := s.Workflows.PickArena(r.Context(), strings.TrimSpace(r.PathValue("id")), req)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, wrapErr(http.StatusNotFound, err)
		}
		return arena, wrapErr(http.StatusBadRequest, err)
	})
}

func (s *Server) handleGrantGuardOverride() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		SpaceID   string `json:"space_id"`
		AgentID   string `json:"agent_id"`
		BlockedID string `json:"blocked_id"`
		Command   string `json:"command"`
		Rule      string `json:"rule"`
		Reason    string `json:"reason"`
	}) (any, error) {
		spaceID, agentID := strings.TrimSpace(req.SpaceID), strings.TrimSpace(req.AgentID)
		blockedID, cmd, rule, reason := strings.TrimSpace(req.BlockedID), strings.TrimSpace(req.Command), strings.TrimSpace(req.Rule), strings.TrimSpace(req.Reason)
		if blockedID != "" && (cmd == "" || agentID == "" || spaceID == "") {
			if item, err := s.Brain.Store.GetBlockedItem(r.Context(), blockedID); err == nil && item != nil {
				spaceID = firstNonEmptyStr(spaceID, item.SpaceID)
				agentID = firstNonEmptyStr(agentID, item.AgentID)
				cmd = firstNonEmptyStr(cmd, item.Command)
				rule = firstNonEmptyStr(rule, item.Rule)
			} else if err != nil {
				return nil, wrapNotFound(err, "blocked item", blockedID, http.StatusInternalServerError)
			}
		}
		if reason == "" {
			return nil, errStatus(http.StatusBadRequest, "reason is required")
		}
		if err := s.Brain.Store.GrantGuardOverride(r.Context(), spaceID, agentID, blockedID, cmd, rule, reason); err != nil {
			if errors.Is(err, brain.ErrBlockedAlreadyClosed) {
				return nil, errStatus(http.StatusConflict, "blocked item %s is already closed", blockedID)
			}
			if errors.Is(err, sql.ErrNoRows) {
				return nil, errStatus(http.StatusNotFound, "blocked item %q not found", blockedID)
			}
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		hash := router.CommandHash(cmd)
		override := brain.GuardOverride{
			AgentID: agentID, CommandHash: hash, SpaceID: spaceID, BlockedID: blockedID,
			Command: cmd, Rule: rule, Reason: reason,
		}
		return map[string]any{
			"granted": true, "override": override, "command_hash": hash,
			"agent_id": agentID, "space_id": spaceID, "blocked_id": blockedID, "reason": reason,
		}, nil
	})
}
