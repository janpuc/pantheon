package protocol

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/router"
)

func (s *Server) handleGetPolicy(w http.ResponseWriter, r *http.Request) {
	projectID := strings.TrimSpace(r.URL.Query().Get("project_id"))
	pols, err := s.Router.EffectivePolicies(r.Context(), projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	scope := "global"
	if projectID != "" {
		scope = "project:" + projectID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"scope":    scope,
		"policies": pols,
	})
}

func (s *Server) handleSavePolicy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scope        string   `json:"scope"`
		ProjectID    string   `json:"project_id"`
		Role         string   `json:"role"`
		PrimaryModel string   `json:"primary_model"`
		Fallbacks    []string `json:"fallbacks"`
		Enabled      bool     `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	scope := strings.TrimSpace(req.Scope)
	if scope == "" && strings.TrimSpace(req.ProjectID) != "" {
		scope = "project:" + strings.TrimSpace(req.ProjectID)
	}
	if scope == "" {
		scope = "global"
	}
	saved, err := s.Router.SavePolicy(r.Context(), scope, router.Role(req.Role), req.PrimaryModel, req.Fallbacks, req.Enabled)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "policy", "scope": scope, "role": saved.Role, "primary_model": saved.PrimaryModel})
	writeJSON(w, http.StatusOK, map[string]any{"policy": saved})
}

func (s *Server) handleDeletePolicy(w http.ResponseWriter, r *http.Request) {
	scope := strings.TrimSpace(r.URL.Query().Get("scope"))
	if scope == "" {
		if pid := strings.TrimSpace(r.URL.Query().Get("project_id")); pid != "" {
			scope = "project:" + pid
		}
	}
	role := strings.TrimSpace(r.URL.Query().Get("role"))
	if scope == "" || role == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("scope and role query parameters are required"))
		return
	}
	if err := s.Brain.Store.DeleteModelPolicy(r.Context(), scope, role); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "policy", "scope": scope, "role": role, "deleted": true})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "scope": scope, "role": role})
}

func (s *Server) handleGetScoreboard(w http.ResponseWriter, r *http.Request) {
	rows, err := s.Brain.Store.ListScoreboard(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if rows == nil {
		rows = []brain.ScoreboardRow{}
	}
	var totalActual, totalList, totalSaved float64
	for _, row := range rows {
		totalActual += row.ActualSpendUSD
		totalList += row.ListValueUSD
		totalSaved += row.SavingsUSD
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rows": rows,
		"totals": map[string]any{
			"actual_spend_usd": totalActual,
			"list_value_usd":   totalList,
			"savings_usd":      totalSaved,
		},
	})
}

func (s *Server) handleCompareVote(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Role  string `json:"role"`
		Model string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Model) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("model is required"))
		return
	}
	if err := s.Brain.Store.RecordCompareWin(r.Context(), req.Role, req.Model); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "scoreboard", "compare_win_model": req.Model})
	writeJSON(w, http.StatusOK, map[string]any{"recorded": true, "role": req.Role, "model": req.Model})
}

func (s *Server) handleGetRunSteps(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	if _, err := s.Brain.Store.GetRun(r.Context(), runID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("run %q not found", runID))
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	steps, err := s.Brain.Store.ListRunSteps(r.Context(), runID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	steers, _ := s.Brain.Store.ListRunSteers(r.Context(), runID)
	if steps == nil {
		steps = []brain.RunStep{}
	}
	if steers == nil {
		steers = []brain.RunSteer{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"run_id": runID,
		"steps":  steps,
		"steers": steers,
	})
}

func (s *Server) handleSteerRun(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("id")
	var req struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Message) == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("message is required"))
		return
	}
	st, err := s.Workflows.SteerRun(r.Context(), runID, req.Message)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("run %q not found", runID))
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"steer": st})
}

func (s *Server) handleAuditInbox(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("id")
	report, task, err := s.Workflows.AuditInboxCard(r.Context(), taskID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("inbox card %q not found", taskID))
			return
		}
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"audit": report,
		"task":  task,
	})
}

// buildFallbackProjectResume synthesizes a clean 3-bullet "Where we left off" header when none is stored yet.
func (s *Server) buildFallbackProjectResume(ctx context.Context, proj *brain.Project, runs []brain.Run, tasks []brain.Task) *brain.ProjectResume {
	if proj == nil {
		return nil
	}
	if proj.Resume != nil && strings.TrimSpace(proj.Resume.CurrentState) != "" {
		return proj.Resume
	}
	curState := fmt.Sprintf("Stage %s (branch %s).", proj.Stage, proj.DefaultBranch)
	lastVerified := ""
	nextAction := "Start a focused build run or mount /in " + proj.ID + " in Stream."
	for _, r := range runs {
		if r.Status == "running" || r.Status == "queued" {
			curState = fmt.Sprintf("Active %s run in progress (%s).", r.Role, r.Model)
			nextAction = "Inspect the live Step Rail or send mid-run steering."
			break
		}
		if r.Verdict != nil && r.Verdict.Success {
			curState = fmt.Sprintf("Latest run passed (%d/%d sensors).", len(r.Verdict.Sensors), len(r.Verdict.Sensors))
			lastVerified = r.Verdict.ArtifactID
			break
		}
	}
	for _, t := range tasks {
		if t.Status == brain.TaskStatusWaitingHuman {
			nextAction = fmt.Sprintf("Decide open Inbox card: %s", t.Title)
			break
		}
	}
	return &brain.ProjectResume{
		CurrentState:         curState,
		LastVerifiedArtifact: lastVerified,
		NextSuggestedAction:  nextAction,
		UpdatedAt:            proj.UpdatedAt,
	}
}

func (s *Server) activeRunStepMap(ctx context.Context, runs []brain.Run) map[string]brain.RunStep {
	out := make(map[string]brain.RunStep)
	for _, run := range runs {
		if run.Status != "running" && run.Status != "queued" {
			continue
		}
		steps, err := s.Brain.Store.ListRunSteps(ctx, run.ID)
		if err == nil && len(steps) > 0 {
			latest := steps[len(steps)-1]
			if latest.Status == "running" && latest.ElapsedMs == 0 {
				latest.ElapsedMs = time.Since(latest.StartedAt).Milliseconds()
			}
			out[run.ID] = latest
		}
	}
	return out
}
