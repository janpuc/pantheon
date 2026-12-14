package protocol

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/usage"
	"github.com/janpuc/pantheon/internal/workflow"
)

func (s *Server) handleWakeCheck(w http.ResponseWriter, r *http.Request) {
	var wc = s.CodeMode.Web
	woken, err := s.Workflows.EvaluateWakeConditions(r.Context(), wc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if woken == nil {
		woken = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"woken_projects": woken,
		"count":          len(woken),
	})
}

func (s *Server) handleGetHarvestPolicy(w http.ResponseWriter, r *http.Request) {
	pol := s.Workflows.GetHarvestPolicy(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"policy": pol})
}

func (s *Server) handleSaveHarvestPolicy(w http.ResponseWriter, r *http.Request) {
	var req workflow.HarvestPolicy
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	saved, err := s.Workflows.SaveHarvestPolicy(r.Context(), req)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"policy": saved})
}

func (s *Server) handleRunHarvest(w http.ResponseWriter, r *http.Request) {
	var quotas []usage.PlanQuota
	if s.Usage != nil {
		for _, q := range s.Usage.Snapshot() {
			quotas = append(quotas, q)
		}
	}
	force := r.URL.Query().Get("force") == "true"
	actions, err := s.Workflows.RunSpareQuotaHarvest(r.Context(), quotas, force)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if actions == nil {
		actions = []workflow.HarvestAction{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": actions})
}

func (s *Server) handleStartRace(w http.ResponseWriter, r *http.Request) {
	var req workflow.RaceInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	outcome, err := s.Workflows.RunBestOf2Race(r.Context(), req)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, outcome)
}

func (s *Server) handleUndoLastTurn(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID string `json:"session_id"`
		ProjectID string `json:"project_id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	removed, err := s.Brain.Store.DeleteLastStreamTurn(r.Context(), req.SessionID, req.ProjectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"undone":  removed > 0,
		"removed": removed,
	})
}

func (s *Server) handlePromotePeek(w http.ResponseWriter, r *http.Request) {
	type peekTurnReq struct {
		Question string `json:"question"`
		Answer   string `json:"answer"`
		Model    string `json:"model,omitempty"`
		Role     string `json:"role,omitempty"`
	}
	var req struct {
		SessionID string        `json:"session_id"`
		ProjectID string        `json:"project_id"`
		Question  string        `json:"question"`
		Answer    string        `json:"answer"`
		Model     string        `json:"model"`
		Role      string        `json:"role"`
		Turns     []peekTurnReq `json:"turns"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		sessionID = "default"
	}
	projectID := strings.TrimSpace(req.ProjectID)

	turns := req.Turns
	if len(turns) == 0 && (strings.TrimSpace(req.Question) != "" || strings.TrimSpace(req.Answer) != "") {
		turns = []peekTurnReq{{
			Question: req.Question,
			Answer:   req.Answer,
			Model:    req.Model,
			Role:     req.Role,
		}}
	}
	if len(turns) == 0 {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("at least one turn is required"))
		return
	}

	promoted := 0
	for _, t := range turns {
		q := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t.Question), "? "))
		a := strings.TrimSpace(t.Answer)
		if q != "" {
			uPayload, _ := json.Marshal(map[string]any{"text": q})
			if err := s.Brain.Store.AppendEvent(r.Context(), &brain.Event{
				SessionID: sessionID,
				ProjectID: projectID,
				Kind:      brain.EventUserMsg,
				Payload:   uPayload,
			}); err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			promoted++
		}
		if a != "" {
			aPayload, _ := json.Marshal(map[string]any{
				"text":  a,
				"model": strings.TrimSpace(t.Model),
				"role":  strings.TrimSpace(t.Role),
			})
			if err := s.Brain.Store.AppendEvent(r.Context(), &brain.Event{
				SessionID: sessionID,
				ProjectID: projectID,
				Kind:      brain.EventAssistantMsg,
				Payload:   aPayload,
			}); err != nil {
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			promoted++
		}
	}
	if s.Broker != nil {
		s.Broker.Publish("stream.promoted", map[string]any{
			"session_id": sessionID,
			"project_id": projectID,
			"promoted":   promoted,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"promoted": promoted,
	})
}
