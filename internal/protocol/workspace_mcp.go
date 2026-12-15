package protocol

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/workflow"
)

var validBrainClaimLayers = map[brain.ClaimLayer]bool{
	brain.LayerWorldFact:   true,
	brain.LayerExperience:  true,
	brain.LayerPreference:  true,
	brain.LayerDecision:    true,
	brain.LayerConstraint:  true,
	brain.LayerProcedure:   true,
	brain.LayerMentalModel: true,
}

const validBrainClaimLayerList = "world_fact, experience, preference, decision, constraint, procedure, mental_model"

// protocolWorkspaceBackend bridges the external /mcp/workspace MCP server to Server's Brain, Router, and Workflows.
type protocolWorkspaceBackend struct {
	srv *Server
}

func (b *protocolWorkspaceBackend) Status(ctx context.Context) (any, error) {
	s := b.srv
	projects, _ := s.Brain.Store.ListProjects(ctx)
	inbox, _ := s.Brain.Store.ListInboxTasks(ctx, false)
	runs, _ := s.Brain.Store.ListRuns(ctx, "", 10)
	tanks, _ := s.Brain.Store.ListTanks(ctx)
	activeRuns := 0
	for _, r := range runs {
		if r.Status == "running" || r.Status == "queued" {
			activeRuns++
		}
	}
	var mcpServers []string
	if s.CodeMode != nil && s.CodeMode.MCP != nil {
		mcpServers = s.CodeMode.MCP.Servers()
	}
	_, quotas := s.enrichTanksWithQuotas(tanks)
	ns := strings.TrimSpace(s.Namespace)
	if ns == "" {
		ns = "pantheon"
	}
	restateEnabled := false
	if s.Workflows != nil {
		restateEnabled = s.Workflows.RestateEnabled()
	}
	fgModel := ""
	if s.Router != nil {
		fgModel = s.Router.ForegroundModel()
	}
	return map[string]any{
		"version":          s.Version,
		"namespace":        ns,
		"database_driver":  s.Brain.Store.Driver(),
		"restate_enabled":  restateEnabled,
		"foreground_model": fgModel,
		"project_count":    len(projects),
		"inbox_open_count": len(inbox),
		"active_runs":      activeRuns,
		"mcp_servers":      mcpServers,
		"quotas":           quotas,
	}, nil
}

func (b *protocolWorkspaceBackend) ListProjects(ctx context.Context) ([]brain.Project, error) {
	projects, err := b.srv.Brain.Store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	if projects == nil {
		projects = []brain.Project{}
	}
	return projects, nil
}

func (b *protocolWorkspaceBackend) GetProject(ctx context.Context, projectID string) (any, error) {
	s := b.srv
	proj, err := s.Brain.Store.GetProject(ctx, projectID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("project %q not found", projectID)
		}
		return nil, err
	}
	tasks, _ := s.Brain.Store.ListTasks(ctx, projectID, "")
	if tasks == nil {
		tasks = []brain.Task{}
	}
	claims, _ := s.Brain.Store.ListClaims(ctx, "project:"+projectID, true)
	if claims == nil {
		claims = []brain.Claim{}
	}
	runs, _ := s.Brain.Store.ListRuns(ctx, projectID, 15)
	if runs == nil {
		runs = []brain.Run{}
	}
	proj.Resume = s.buildFallbackProjectResume(ctx, proj, runs, tasks)
	return map[string]any{
		"project": proj,
		"tasks":   tasks,
		"claims":  claims,
		"runs":    runs,
	}, nil
}

func (b *protocolWorkspaceBackend) Recall(ctx context.Context, scope, query string, limit int) ([]brain.Claim, error) {
	claims, err := b.srv.Brain.Recall(ctx, scope, query, limit)
	if err != nil {
		return nil, err
	}
	if claims == nil {
		claims = []brain.Claim{}
	}
	return claims, nil
}

func (b *protocolWorkspaceBackend) Retain(ctx context.Context, scope, layer, statement string, confidence float64) (*brain.Claim, error) {
	if scope == "" {
		scope = "global"
	}
	if confidence < 0 || confidence > 1 {
		return nil, fmt.Errorf("confidence must be between 0 and 1 (got %v)", confidence)
	}
	if confidence == 0 {
		confidence = 0.85
	}
	cl := brain.ClaimLayer(strings.TrimSpace(layer))
	if cl == "" {
		cl = brain.LayerWorldFact
	}
	if !validBrainClaimLayers[cl] {
		return nil, fmt.Errorf("invalid layer %q (valid layers: %s)", layer, validBrainClaimLayerList)
	}
	c := &brain.Claim{
		Scope:      scope,
		Layer:      cl,
		Statement:  statement,
		Confidence: confidence,
	}
	if err := b.srv.Brain.Retain(ctx, c); err != nil {
		return nil, err
	}
	return c, nil
}

func (b *protocolWorkspaceBackend) Spark(ctx context.Context, projectID, title, idea string, build bool, repoURL string) (any, error) {
	s := b.srv
	if s.Workflows == nil {
		return nil, fmt.Errorf("workflow manager not configured")
	}
	if build && projectID != "" {
		if _, err := s.Brain.Store.GetProject(ctx, projectID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("project %q not found", projectID)
			}
			return nil, err
		}
		run, err := s.Workflows.StartRun(ctx, workflow.RunInput{
			ProjectID: projectID,
			Title:     title,
			Brief:     idea,
			RepoURL:   repoURL,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"run": run}, nil
	}
	task, err := s.Workflows.SubmitSpark(ctx, workflow.SparkInput{
		ProjectID: projectID,
		Title:     title,
		Idea:      idea,
		AutoBuild: build,
	})
	if err != nil {
		return nil, err
	}
	var run *brain.Run
	if build {
		run, err = s.Workflows.StartRun(ctx, workflow.RunInput{
			ProjectID: task.ProjectID,
			TaskID:    task.ID,
			Title:     "MVP Build: " + task.ProjectID,
			Brief:     idea,
			RepoURL:   repoURL,
		})
		if err != nil {
			return nil, err
		}
	}
	return map[string]any{
		"task": task,
		"run":  run,
	}, nil
}

func (b *protocolWorkspaceBackend) ListInbox(ctx context.Context) ([]brain.Task, error) {
	cards, err := b.srv.Brain.Store.ListInboxTasks(ctx, false)
	if err != nil {
		return nil, err
	}
	if cards == nil {
		cards = []brain.Task{}
	}
	return cards, nil
}

func (b *protocolWorkspaceBackend) InspectInboxCard(ctx context.Context, taskID string) (any, error) {
	s := b.srv
	task, err := s.Brain.Store.GetTask(ctx, taskID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("inbox card %q not found", taskID)
		}
		return nil, err
	}
	out := map[string]any{
		"task": task,
	}
	if task.Card != nil {
		if task.Card.RunID != "" {
			if run, err := s.Brain.Store.GetRun(ctx, task.Card.RunID); err == nil {
				out["run"] = run
			}
			if steps, err := s.Brain.Store.ListRunSteps(ctx, task.Card.RunID); err == nil {
				out["steps"] = steps
			}
		}
		if task.Card.ArtifactID != "" {
			if _, raw, err := s.Brain.Store.ReadArtifact(ctx, task.Card.ArtifactID, 0, 16384); err == nil {
				var bundle map[string]any
				if json.Unmarshal(raw, &bundle) == nil {
					summary := map[string]any{}
					for _, k := range []string{"summary", "diff_stat", "repo_url", "branch", "sensors"} {
						if v, ok := bundle[k]; ok {
							summary[k] = v
						}
					}
					if patch, ok := bundle["diff_patch"].(string); ok && len(patch) > 0 {
						if len(patch) > 4000 {
							patch = patch[:4000] + "\n[truncated]"
						}
						summary["diff_patch"] = patch
					}
					out["artifact_summary"] = summary
				}
			}
		}
	}
	return out, nil
}

func (b *protocolWorkspaceBackend) SteerRun(ctx context.Context, runID, message string) (any, error) {
	if b.srv.Workflows == nil {
		return nil, fmt.Errorf("workflow manager not configured")
	}
	st, err := b.srv.Workflows.SteerRun(ctx, runID, message)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("run %q not found", runID)
		}
		return nil, err
	}
	return map[string]any{"steer": st}, nil
}

func (b *protocolWorkspaceBackend) Ask(ctx context.Context, projectID, question, model string) (any, error) {
	if b.srv.Router == nil || b.srv.Engines == nil {
		return nil, fmt.Errorf("chat engines not configured")
	}
	res, err := b.srv.runMouthTurn(ctx, chatRequest{
		SessionID: "mcp-ask",
		ProjectID: projectID,
		Message:   question,
		Model:     model,
		Fork:      true,
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (b *protocolWorkspaceBackend) ReadArtifact(ctx context.Context, artifactID string) (*brain.Artifact, []byte, error) {
	id := cleanArtifactID(artifactID)
	if id == "" {
		return nil, nil, fmt.Errorf("artifact_id is required")
	}
	art, data, err := b.srv.Brain.Store.ReadArtifact(ctx, id, 0, maxImageArtifactBytes+1)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, fmt.Errorf("artifact %q not found", id)
		}
		return nil, nil, err
	}
	return art, data, nil
}
