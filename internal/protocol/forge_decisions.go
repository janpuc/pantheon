package protocol

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
	"github.com/janpuc/pantheon/internal/workflow"
)

func forgeActionError(err error) error {
	if errors.Is(err, brain.ErrStateChanged) {
		return wrapErr(http.StatusConflict, err)
	}
	return wrapErr(http.StatusBadRequest, err)
}

func (s *Server) handleDecideForgeChange() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, in struct {
		Choice string `json:"choice"`
		Brief  string `json:"brief"`
	}) (any, error) {
		if in.Choice != "approve" && in.Choice != "retry" && in.Choice != "decline" {
			return nil, errStatus(http.StatusBadRequest, "Choose approve, retry or decline.")
		}
		ctx, id := r.Context(), forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.GetForgeChange(ctx, id)
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		if ch.Status != brain.ForgeStatusGate {
			return nil, errStatus(http.StatusConflict, "This change is not waiting for a decision.")
		}
		var run *brain.Run
		if in.Choice != "decline" {
			var input workflow.RunInput
			choice, saved, err := s.Brain.Store.GetForgeGateRetry(ctx, ch.ID)
			if errors.Is(err, sql.ErrNoRows) {
				var model string
				if ch.Gate != nil && len(ch.Gate.Options) != 0 {
					for _, opt := range ch.Gate.Options {
						if opt.Key == in.Choice {
							model = opt.Model
						}
					}
					if model == "" {
						return nil, errStatus(http.StatusConflict, "No model is configured for this decision.")
					}
				}
				role := router.RoleCode
				if in.Choice == "approve" {
					role = router.RoleDeep
				}
				input, err = s.retryForgeInput(ctx, ch, in.Brief, model, role)
				if err != nil {
					return nil, err
				}
				input.RunID = brain.NewID()
				payload, err := json.Marshal(input)
				if err != nil {
					return nil, err
				}
				saved, err = s.Brain.Store.ReserveForgeGateRetry(ctx, ch.ID, in.Choice, string(payload))
				if err != nil {
					return nil, forgeActionError(err)
				}
			} else if err != nil {
				return nil, err
			} else if choice != in.Choice {
				return nil, errStatus(http.StatusConflict, "A different decision is already pending.")
			}
			if err := json.Unmarshal([]byte(saved), &input); err != nil {
				return nil, err
			}
			if s.Workflows == nil || s.Workflows.Router == nil {
				return nil, errStatus(http.StatusServiceUnavailable, "The worker is not available.")
			}
			run, err = s.Workflows.StartRun(ctx, input)
			if err != nil {
				return nil, err
			}
			if run.Status == "queued" || run.Status == "cancelled" || run.Status == "timed_out" {
				return nil, errStatus(http.StatusConflict, "The replacement run did not start.")
			}
		}
		prior := *ch
		now := time.Now().UTC()
		ch.Status, ch.StatusReason = brain.ForgeStatusDeclined, "You declined the decision without landing any code."
		if in.Choice == "approve" {
			ch.Status, ch.StatusReason = brain.ForgeStatusFailed, "You approved a new run on the Frontier model."
		} else if in.Choice == "retry" {
			ch.Status, ch.StatusReason = brain.ForgeStatusFailed, "You requested a new run on the Workhorse chain."
		}
		ch.StatusActor, ch.StatusChangedAt = "user", &now
		if err := s.Brain.Store.SealForgeGate(ctx, ch, in.Choice); err != nil {
			return nil, forgeActionError(err)
		}
		ch.Gate = nil
		if err := s.Brain.Store.RecordForgeDecisionWait(ctx, &prior, now); err != nil {
			s.Logger.Warn("could not save Forge decision wait", "change_id", ch.ID, "err", err)
		}
		s.Broker.Publish("FORGE_UPDATED", map[string]any{"change_id": ch.ID, "space_id": ch.SpaceID, "status": ch.Status})
		s.Broker.Publish("INBOX_UPDATED", map[string]any{"space_id": ch.SpaceID, "resolved": true})
		out := map[string]any{"change": ch}
		if run != nil {
			out["run"] = run
		}
		return out, nil
	})
}

func (s *Server) retryForgeInput(ctx context.Context, ch *brain.ForgeChange, suppliedBrief, model string, role router.Role) (workflow.RunInput, error) {
	if s.Workflows == nil || s.Workflows.Router == nil {
		return workflow.RunInput{}, errStatus(http.StatusServiceUnavailable, "The worker is not available.")
	}
	brief := ch.Brief
	var budget brain.RunBudget
	if run, err := s.Brain.Store.GetRun(ctx, ch.RunID); err == nil {
		brief = firstNonEmptyStr(brief, run.Brief)
		budget = run.Budget
	} else if !errors.Is(err, sql.ErrNoRows) {
		return workflow.RunInput{}, err
	}
	if strings.TrimSpace(brief) == "" {
		brief = strings.TrimSpace(suppliedBrief)
		if brief == "" {
			return workflow.RunInput{}, errStatus(http.StatusConflict, "The original brief was not saved. Supply the brief with this request.")
		}
	}
	if model != "" {
		cfg, found := s.Workflows.Router.ModelConfigFor(model)
		if !found || !cfg.IsEnabled() {
			return workflow.RunInput{}, errStatus(http.StatusConflict, "This model is no longer available for a build.")
		}
		if s.Workflows.Router.IsFrontier(model) {
			role = router.RoleDeep
		}
	}
	return workflow.RunInput{ProjectID: ch.SpaceID, Brief: brief, Title: ch.Title, Model: model, Role: string(role), RetryOf: ch.ID, Budget: budget}, nil
}

func (s *Server) handleRetryForgeChange() http.HandlerFunc {
	return ep(http.StatusAccepted, func(r *http.Request) (any, error) {
		ctx, id := r.Context(), forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.GetForgeChange(ctx, id)
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		if ch.Status != brain.ForgeStatusFailed && ch.Status != brain.ForgeStatusAbandoned && ch.Status != brain.ForgeStatusDeclined {
			return nil, errStatus(http.StatusConflict, "Only failed, abandoned or declined changes can be retried here.")
		}
		var request struct {
			Model string `json:"model"`
			Brief string `json:"brief"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil && !errors.Is(err, io.EOF) {
			return nil, errStatus(http.StatusBadRequest, "The retry request is not valid JSON.")
		}
		in, err := s.retryForgeInput(ctx, ch, request.Brief, strings.TrimSpace(request.Model), router.RoleCode)
		if err != nil {
			return nil, err
		}
		run, err := s.Workflows.StartRun(ctx, in)
		if err != nil {
			return nil, err
		}
		retry, err := s.Brain.Store.GetForgeChangeByRun(ctx, run.ID)
		return map[string]any{"change": retry, "run": run}, err
	})
}

func (s *Server) handleRestoreForgeChange() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		ctx, id := r.Context(), forgeRequestReference(r, "id")
		ch, err := s.Brain.Store.RestoreForgeChange(ctx, id)
		if errors.Is(err, brain.ErrStateChanged) {
			return nil, errStatus(http.StatusConflict, "This change cannot be restored. Retry the build instead.")
		}
		if err != nil {
			return nil, wrapNotFound(err, "forge change", id, http.StatusInternalServerError)
		}
		s.Broker.Publish("FORGE_UPDATED", map[string]any{"change_id": ch.ID, "space_id": ch.SpaceID, "status": ch.Status, "action": "restore"})
		if ch.Gate != nil {
			s.Broker.Publish("INBOX_UPDATED", map[string]any{"space_id": ch.SpaceID, "task_id": ch.Gate.TaskID})
		}
		return map[string]any{"change": ch}, nil
	})
}
