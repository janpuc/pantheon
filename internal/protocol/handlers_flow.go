package protocol

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/workflow"
)

func (s *Server) handleSpaceResume() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := strings.TrimSpace(r.PathValue("id"))
		card, err := s.Brain.SynthesizeWhereWeAre(r.Context(), id)
		return card, wrapNotFound(err, "space", id, http.StatusInternalServerError)
	})
}

func (s *Server) handleSpaceMakeLive() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, in workflow.MakeLiveInput) (any, error) {
		if s.Workflows == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "workflow manager is not configured")
		}
		in.SpaceID = strings.TrimSpace(r.PathValue("id"))
		result, err := s.Workflows.MakeSpaceLive(r.Context(), in)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, wrapNotFound(err, "space", in.SpaceID, http.StatusInternalServerError)
		}
		if err != nil && result == nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		if err != nil {
			return map[string]any{"result": result, "error": err.Error()}, errStatus(http.StatusBadGateway, "%v", err)
		}
		return result, nil
	})
}

func (s *Server) handleSpaceUnlive() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if s.Workflows == nil || !s.Workflows.LiveApps.Enabled {
			return nil, errStatus(http.StatusServiceUnavailable, "live apps are disabled")
		}
		id := r.PathValue("id")
		if err := s.Workflows.RemoveSpaceLive(r.Context(), id); err != nil {
			return nil, wrapNotFound(err, "space", id, http.StatusBadGateway)
		}
		return map[string]any{"space_id": id, "removed": true}, nil
	})
}

func (s *Server) handleListRules() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		rules, err := s.Brain.Store.ListCheckedRules(r.Context(), strings.TrimSpace(r.URL.Query().Get("space_id")))
		return map[string]any{"rules": nonNil(rules), "count": len(rules)}, err
	})
}

func (s *Server) handleCreateRule() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, req struct {
		SpaceID string          `json:"space_id"`
		Title   string          `json:"title"`
		Kind    string          `json:"kind"`
		Spec    json.RawMessage `json:"spec"`
	}) (any, error) {
		rule := &brain.CheckedRule{SpaceID: req.SpaceID, Title: req.Title, Kind: req.Kind, Spec: req.Spec}
		if err := s.Brain.Store.CreateCheckedRule(r.Context(), rule); err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		return map[string]any{"rule": rule}, nil
	})
}

func (s *Server) handlePatchRule() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Enabled *bool `json:"enabled"`
	}) (any, error) {
		id := strings.TrimSpace(r.PathValue("id"))
		if req.Enabled == nil {
			return nil, errStatus(http.StatusBadRequest, "enabled is required")
		}
		rule, err := s.Brain.Store.SetCheckedRuleEnabled(r.Context(), id, *req.Enabled)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, wrapNotFound(err, "rule", id, http.StatusInternalServerError)
		}
		return map[string]any{"rule": rule, "enabled": *req.Enabled}, err
	})
}

func (s *Server) handleDeleteRule() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := strings.TrimSpace(r.PathValue("id"))
		err := s.Brain.Store.DeleteCheckedRule(r.Context(), id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, wrapNotFound(err, "rule", id, http.StatusInternalServerError)
		}
		return map[string]any{"deleted": true, "id": id}, err
	})
}

func (s *Server) handleListWatchers() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		watchers, err := s.Brain.Store.ListWatchers(r.Context(), strings.TrimSpace(r.URL.Query().Get("space_id")))
		return map[string]any{"watchers": nonNil(watchers), "count": len(watchers)}, err
	})
}

func (s *Server) handleCreateWatcher() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, req struct {
		ID          string          `json:"id"`
		SpaceID     string          `json:"space_id"`
		Kind        string          `json:"kind"`
		Config      json.RawMessage `json:"config"`
		EverySec    int             `json:"every_sec"`
		NextAt      *time.Time      `json:"next_at"`
		CooldownSec int             `json:"cooldown_sec"`
		MaxAttempts int             `json:"max_attempts"`
		Enabled     *bool           `json:"enabled"`
	}) (any, error) {
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		watcher := &brain.Watcher{
			ID: req.ID, SpaceID: req.SpaceID, Kind: req.Kind, Config: req.Config,
			EverySec: req.EverySec, NextAt: req.NextAt, CooldownSec: req.CooldownSec,
			MaxAttempts: req.MaxAttempts, Enabled: enabled,
		}
		if err := s.Brain.Store.UpsertWatcher(r.Context(), watcher); err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		return map[string]any{"watcher": watcher}, nil
	})
}

func (s *Server) handleDeleteWatcher() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := strings.TrimSpace(r.PathValue("id"))
		return map[string]any{"deleted": true, "id": id}, s.Brain.Store.DeleteWatcher(r.Context(), id)
	})
}

func (s *Server) handleRunWatcher() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if s.Workflows == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "workflow manager is not configured")
		}
		id := strings.TrimSpace(r.PathValue("id"))
		result, err := s.Workflows.RunWatcherByID(r.Context(), id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, wrapNotFound(err, "watcher", id, http.StatusInternalServerError)
		}
		return result, wrapErr(http.StatusBadGateway, err)
	})
}

func (s *Server) handleListIncidents() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		incidents, err := s.Brain.Store.ListIncidents(r.Context(), strings.TrimSpace(r.URL.Query().Get("space_id")))
		return map[string]any{"incidents": nonNil(incidents), "count": len(incidents)}, err
	})
}

func (s *Server) handleStartCook() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, in workflow.CookInput) (any, error) {
		if s.Workflows == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "workflow manager is not configured")
		}
		reveal, err := s.Workflows.StartOvernightCook(r.Context(), in)
		if err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		return reveal, nil
	})
}

func (s *Server) latestMorningReveal(ctx context.Context, spaceID string) (*workflow.MorningReveal, error) {
	if s.Workflows == nil || s.Brain == nil || s.Brain.Store == nil {
		return nil, sql.ErrNoRows
	}
	return s.Workflows.LatestMorningReveal(ctx, strings.TrimSpace(spaceID))
}

func (s *Server) handleLatestReveal() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		reveal, err := s.latestMorningReveal(r.Context(), spaceID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, wrapNotFound(err, "reveal", firstNonEmptyStr(spaceID, "latest"), http.StatusInternalServerError)
		}
		return reveal, err
	})
}
