package protocol

import (
	"encoding/json"
	"net/http"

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
