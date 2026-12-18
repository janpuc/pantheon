package protocol

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/janpuc/pantheon/internal/brain"
)

func (s *Server) handleRSIMetrics() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		since := time.Time{}
		if raw := strings.TrimSpace(r.URL.Query().Get("since")); raw != "" {
			if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
				since = parsed
			} else if duration, derr := time.ParseDuration(raw); derr == nil {
				since = time.Now().UTC().Add(-duration)
			} else {
				return nil, errStatus(http.StatusBadRequest, "since must be RFC3339 or a Go duration such as 24h")
			}
		}
		return s.Brain.Store.EvaluateFriction(r.Context(), since)
	})
}

func (s *Server) handleMythScout() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if s.Workflows == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "workflow manager is not configured")
		}
		discovery, err := s.Workflows.ScoutMyth(r.Context())
		if err != nil {
			return nil, err
		}
		return map[string]any{"found": discovery != nil, "discovery": discovery, "myth": discovery}, nil
	})
}

func (s *Server) handleEnqueueRemoteJob() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, req struct {
		AgentID    string          `json:"agent_id"`
		SpaceID    string          `json:"space_id"`
		WorkerName string          `json:"worker_name"`
		Repo       string          `json:"repo"`
		CommitRev  string          `json:"commit_rev"`
		ScriptPath string          `json:"script_path"`
		Args       []string        `json:"args"`
		ArgsJSON   json.RawMessage `json:"args_json"`
	}) (any, error) {
		job := &brain.RemoteJob{
			AgentID: req.AgentID, SpaceID: req.SpaceID, WorkerName: req.WorkerName,
			Repo: req.Repo, CommitRev: req.CommitRev, ScriptPath: req.ScriptPath,
			Args: req.Args, ArgsJSON: req.ArgsJSON,
		}
		if err := s.Brain.Store.EnqueueRemoteJob(r.Context(), job); err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		saved, err := s.Brain.Store.GetRemoteJob(r.Context(), job.ID)
		if err != nil {
			return nil, err
		}
		if s.Broker != nil {
			s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "remote_job", "job_id": saved.ID, "status": saved.Status})
		}
		return map[string]any{"job": saved}, nil
	})
}

func (s *Server) handleListRemoteJobs() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		jobs, err := s.Brain.Store.ListRemoteJobs(r.Context(), r.URL.Query().Get("worker_name"), r.URL.Query().Get("status"), parseLimitQuery(r, 100))
		if err != nil {
			return nil, err
		}
		if jobs == nil {
			jobs = []brain.RemoteJob{}
		}
		return map[string]any{"jobs": jobs, "count": len(jobs)}, nil
	})
}

func (s *Server) handleClaimRemoteJob() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		name := strings.TrimSpace(r.PathValue("name"))
		if name == "" {
			return nil, errStatus(http.StatusBadRequest, "worker name is required")
		}
		job, err := s.Brain.Store.ClaimRemoteJob(r.Context(), name)
		if err != nil {
			return nil, err
		}
		if job != nil && s.Broker != nil {
			s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "remote_job", "job_id": job.ID, "status": job.Status})
		}
		return map[string]any{"job": job, "claimed": job != nil}, nil
	})
}

func (s *Server) handleCompleteRemoteJob() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		ExitCode int    `json:"exit_code"`
		Output   string `json:"output"`
	}) (any, error) {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			return nil, errStatus(http.StatusBadRequest, "job id is required")
		}
		if err := s.Brain.Store.CompleteRemoteJob(r.Context(), id, req.ExitCode, req.Output); err != nil {
			return nil, wrapNotFound(err, "remote job", id, http.StatusBadRequest)
		}
		saved, err := s.Brain.Store.GetRemoteJob(r.Context(), id)
		if err != nil {
			return nil, err
		}
		if s.Broker != nil {
			s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "remote_job", "job_id": saved.ID, "status": saved.Status})
		}
		return map[string]any{"completed": true, "job": saved}, nil
	})
}
