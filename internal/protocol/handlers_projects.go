package protocol

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/codemode"
	"github.com/janpuc/pantheon/internal/workflow"
)

func (s *Server) handleCreateProject() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, p brain.Project) (any, error) {
		if strings.TrimSpace(p.ID) == "" {
			return nil, errStatus(http.StatusBadRequest, "project id is required")
		}
		if p.Delivery != "" && !p.Delivery.Valid() {
			return nil, errStatus(http.StatusBadRequest, "delivery must be manual, land, publish, deploy, auto, or review")
		}
		if p.LiveCheck != nil && !p.LiveCheck.Valid() {
			return nil, errStatus(http.StatusBadRequest, "live_check kind must be http, flux, ci, release, or command with a target")
		}
		p.Name = firstNonEmptyStr(p.Name, p.ID)
		if err := s.Brain.Store.UpsertProject(r.Context(), &p); err != nil {
			return nil, err
		}
		if fm := s.forge(); fm != nil {
			_, _ = fm.EnsureRepo(r.Context(), p.ID)
		}
		s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "project", "project_id": p.ID})
		saved, err := s.Brain.Store.GetProject(r.Context(), p.ID)
		if err != nil {
			return nil, err
		}
		s.applyNextAction(r.Context(), saved)
		return saved, nil
	})
}

func (s *Server) loadProjectDetail(ctx context.Context, id string, full bool) (map[string]any, error) {
	proj, err := s.Brain.Store.GetProject(ctx, id)
	if err != nil {
		return nil, err
	}
	tasks, _ := s.Brain.Store.ListTasks(ctx, id, "")
	claims, _ := s.Brain.Store.ListClaims(ctx, "project:"+id, true)
	runs, _ := s.Brain.Store.ListRuns(ctx, id, 15)
	s.applyNextAction(ctx, proj)
	out := map[string]any{"project": proj, "tasks": nonNil(tasks), "claims": nonNil(claims), "runs": nonNil(runs)}
	if full {
		compiled, _ := s.Brain.Store.GetCompiledContext(ctx, "project:"+id)
		policies, _ := s.Router.EffectivePolicies(ctx, id)
		s.addCostHints(policies, s.quotaSnapshot())
		out["compiled_context"], out["policies"] = compiled, nonNil(policies)
	}
	return out, nil
}

func (s *Server) handleDeleteProject() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		if s.Workflows != nil {
			if err := s.Workflows.RemoveSpaceLive(r.Context(), id); err != nil {
				return nil, wrapNotFound(err, "project", id, http.StatusBadGateway)
			}
		}
		if err := s.Brain.Store.DeleteProject(r.Context(), id); err != nil {
			return nil, wrapNotFound(err, "project", id, http.StatusInternalServerError)
		}
		if fm := s.forge(); fm != nil {
			_ = fm.DeleteRepo(id)
		}
		s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "project", "project_id": id, "deleted": true})
		return map[string]any{"deleted": id}, nil
	})
}

func (s *Server) handleTransitionStage() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req workflow.StageInput) (any, error) {
		id := r.PathValue("id")
		proj, err := s.Workflows.TransitionProjectStage(r.Context(), id, req.Stage, req.WakeCondition)
		if err != nil {
			return nil, wrapNotFound(err, "project", id, http.StatusBadRequest)
		}
		s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "project", "project_id": id, "stage": proj.Stage})
		s.applyNextAction(r.Context(), proj)
		return proj, nil
	})
}

func (s *Server) handleUpdateProjectDelivery() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Delivery             brain.DeliveryMode `json:"delivery"`
		DeliveryExcludePaths []string           `json:"delivery_exclude_paths"`
		LiveCheck            *brain.LiveCheck   `json:"live_check"`
	}) (any, error) {
		id := r.PathValue("id")
		project, err := s.Brain.Store.GetProject(r.Context(), id)
		if err != nil {
			return nil, wrapNotFound(err, "project", id, http.StatusBadRequest)
		}
		if req.Delivery != "" {
			if !req.Delivery.Valid() {
				return nil, errStatus(http.StatusBadRequest, "delivery must be manual, land, publish, deploy, auto, or review")
			}
			project.Delivery = req.Delivery
		}
		if req.DeliveryExcludePaths != nil {
			project.DeliveryExcludePaths = req.DeliveryExcludePaths
		}
		if req.LiveCheck != nil {
			if !req.LiveCheck.Valid() {
				return nil, errStatus(http.StatusBadRequest, "live_check kind must be http, flux, ci, release, or command with a target")
			}
			project.LiveCheck = req.LiveCheck
		}
		if err := s.Brain.Store.UpsertProject(r.Context(), project); err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		project, err = s.Brain.Store.GetProject(r.Context(), id)
		if err != nil {
			return nil, err
		}
		s.applyNextAction(r.Context(), project)
		return map[string]any{"project": project}, nil
	})
}

func (s *Server) handleUpdateProjectRepos() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Repos []brain.ProjectRepo `json:"repos"`
	}) (any, error) {
		proj, err := s.Brain.Store.UpdateProjectRepos(r.Context(), r.PathValue("id"), req.Repos)
		if err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "project", "id": proj.ID, "repos": len(proj.Manifest.Repos)})
		s.applyNextAction(r.Context(), proj)
		return map[string]any{"project": proj}, nil
	})
}

func (s *Server) handleAddProjectRepo() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Name          string `json:"name"`
		URL           string `json:"url"`
		DefaultBranch string `json:"default_branch"`
		Role          string `json:"role"`
	}) (any, error) {
		id := strings.TrimSpace(r.PathValue("id"))
		rawURL := strings.TrimSpace(req.URL)
		if rawURL == "" {
			return nil, errStatus(http.StatusBadRequest, "url is required")
		}
		proj, err := s.Brain.Store.GetProject(r.Context(), id)
		if err != nil {
			return nil, wrapNotFound(err, "project", id, http.StatusNotFound)
		}
		alias := brain.NormalizeRepoAlias(req.Name, rawURL)
		branch := firstNonEmptyStr(strings.TrimSpace(req.DefaultBranch), "main")
		role := firstNonEmptyStr(strings.TrimSpace(req.Role), "service")

		// If migrating a legacy single-repo Space to multi-repo, preserve its original RepoURL as the first entry.
		repos := append([]brain.ProjectRepo(nil), proj.Manifest.Repos...)
		if len(repos) == 0 && strings.TrimSpace(proj.RepoURL) != "" && !strings.EqualFold(strings.TrimSpace(proj.RepoURL), rawURL) {
			repos = append(repos, brain.ProjectRepo{
				Name:          brain.NormalizeRepoAlias("", proj.RepoURL),
				URL:           strings.TrimSpace(proj.RepoURL),
				DefaultBranch: firstNonEmptyStr(strings.TrimSpace(proj.DefaultBranch), "main"),
				Role:          "primary",
			})
		}

		updated := false
		for i := range repos {
			existingAlias := brain.NormalizeRepoAlias(repos[i].Name, repos[i].URL)
			if strings.EqualFold(existingAlias, alias) || strings.EqualFold(strings.TrimSpace(repos[i].URL), rawURL) {
				repos[i] = brain.ProjectRepo{Name: alias, URL: rawURL, DefaultBranch: branch, Role: role}
				updated = true
				break
			}
		}
		if !updated {
			repos = append(repos, brain.ProjectRepo{Name: alias, URL: rawURL, DefaultBranch: branch, Role: role})
		}
		proj.Manifest.Repos = repos
		if err := s.Brain.Store.UpsertProject(r.Context(), proj); err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		if fm := s.forge(); fm != nil {
			_, _ = fm.EnsureSubRepo(r.Context(), id, alias)
			_, _ = fm.SyncSpaceRepo(r.Context(), id, alias)
		}
		saved, err := s.Brain.Store.GetProject(r.Context(), id)
		if err != nil {
			return nil, err
		}
		s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "project", "project_id": saved.ID, "repos": len(saved.Manifest.Repos)})
		s.applyNextAction(r.Context(), saved)
		return map[string]any{"project": saved, "repo": alias}, nil
	})
}

func (s *Server) handleDeleteProjectRepo() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		id := strings.TrimSpace(r.PathValue("id"))
		name := strings.TrimSpace(r.PathValue("name"))
		if name == "" {
			return nil, errStatus(http.StatusBadRequest, "repo name is required")
		}
		proj, err := s.Brain.Store.GetProject(r.Context(), id)
		if err != nil {
			return nil, wrapNotFound(err, "project", id, http.StatusNotFound)
		}
		kept := make([]brain.ProjectRepo, 0, len(proj.Manifest.Repos))
		removedURL := ""
		found := false
		for _, repo := range proj.Manifest.Repos {
			alias := brain.NormalizeRepoAlias(repo.Name, repo.URL)
			if strings.EqualFold(alias, name) || strings.EqualFold(repo.Name, name) {
				found = true
				removedURL = strings.TrimSpace(repo.URL)
				continue
			}
			kept = append(kept, repo)
		}
		if !found && strings.TrimSpace(proj.RepoURL) != "" && strings.EqualFold(brain.NormalizeRepoAlias("", proj.RepoURL), name) {
			found = true
			removedURL = strings.TrimSpace(proj.RepoURL)
		}
		if !found {
			return nil, errStatus(http.StatusNotFound, "repo %q not attached to Space %q", name, id)
		}
		proj.Manifest.Repos = kept
		if removedURL != "" && strings.EqualFold(strings.TrimSpace(proj.RepoURL), removedURL) {
			proj.RepoURL = ""
		}
		if err := s.Brain.Store.UpsertProject(r.Context(), proj); err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		saved, err := s.Brain.Store.GetProject(r.Context(), id)
		if err != nil {
			return nil, err
		}
		s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "project", "project_id": saved.ID, "repos": len(saved.Manifest.Repos)})
		s.applyNextAction(r.Context(), saved)
		return map[string]any{"project": saved, "removed": name}, nil
	})
}

func (s *Server) handleUpdateProjectMCPRoutes() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		AllowedMCPRoutes    *[]string `json:"allowed_mcp_routes"`
		Routes              *[]string `json:"routes"`
		MCPRoutesConfigured *bool     `json:"mcp_routes_configured"`
	}) (any, error) {
		id := r.PathValue("id")
		project, err := s.Brain.Store.GetProject(r.Context(), id)
		if err != nil {
			return nil, wrapNotFound(err, "project", id, http.StatusBadRequest)
		}
		var routes []string
		switch {
		case req.AllowedMCPRoutes != nil:
			routes = *req.AllowedMCPRoutes
		case req.Routes != nil:
			routes = *req.Routes
		case req.MCPRoutesConfigured != nil && !*req.MCPRoutesConfigured:
			project.Manifest.MCPRoutesConfigured = false
			project.Manifest.AllowedMCPRoutes = nil
			if err := s.Brain.Store.UpsertProject(r.Context(), project); err != nil {
				return nil, wrapErr(http.StatusBadRequest, err)
			}
			return s.projectMCPRoutesResponse(r.Context(), id, project)
		default:
			return nil, errStatus(http.StatusBadRequest, "allowed_mcp_routes is required")
		}
		project.Manifest.AllowedMCPRoutes = brain.CleanMCPRoutes(routes)
		project.Manifest.MCPRoutesConfigured = true
		if req.MCPRoutesConfigured != nil {
			project.Manifest.MCPRoutesConfigured = *req.MCPRoutesConfigured
		}
		if err := s.Brain.Store.UpsertProject(r.Context(), project); err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		return s.projectMCPRoutesResponse(r.Context(), id, project)
	})
}

func (s *Server) projectMCPRoutesResponse(ctx context.Context, id string, project *brain.Project) (any, error) {
	saved, err := s.Brain.Store.GetProject(ctx, id)
	if err != nil {
		return nil, err
	}
	if saved == nil {
		saved = project
	}
	s.Broker.Publish("STATE_DELTA", map[string]any{
		"entity": "project", "project_id": saved.ID,
		"allowed_mcp_routes": saved.Manifest.AllowedMCPRoutes, "mcp_routes_configured": saved.Manifest.MCPRoutesConfigured,
	})
	s.applyNextAction(ctx, saved)
	return map[string]any{
		"project": saved, "allowed_mcp_routes": nonNilStrings(saved.Manifest.AllowedMCPRoutes),
		"mcp_routes_configured": saved.Manifest.MCPRoutesConfigured,
	}, nil
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func (s *Server) handlePatchProject() http.HandlerFunc {
	return jsonEP(http.StatusOK, func(r *http.Request, req struct {
		Name                *string            `json:"name"`
		RepoURL             *string            `json:"repo_url"`
		DefaultBranch       *string            `json:"default_branch"`
		Stage               *string            `json:"stage"`
		AllowedMCPRoutes    *[]string          `json:"allowed_mcp_routes"`
		Routes              *[]string          `json:"routes"`
		MCPRoutesConfigured *bool              `json:"mcp_routes_configured"`
		GitIdentity         *brain.GitIdentity `json:"git_identity"`
	}) (any, error) {
		id := r.PathValue("id")
		project, err := s.Brain.Store.GetProject(r.Context(), id)
		if err != nil {
			return nil, wrapNotFound(err, "project", id, http.StatusBadRequest)
		}
		if req.GitIdentity != nil {
			mode := strings.ToLower(strings.TrimSpace(req.GitIdentity.Mode))
			if mode == "default" && strings.TrimSpace(req.GitIdentity.AuthorName) == "" && strings.TrimSpace(req.GitIdentity.AuthorEmail) == "" {
				project.Manifest.GitIdentity = nil
			} else {
				gi := *req.GitIdentity
				gi.Mode = mode
				project.Manifest.GitIdentity = &gi
			}
		}
		if req.Name != nil {
			if name := strings.TrimSpace(*req.Name); name != "" {
				project.Name = name
			}
		}
		if req.RepoURL != nil {
			project.RepoURL = strings.TrimSpace(*req.RepoURL)
		}
		if req.DefaultBranch != nil {
			if branch := strings.TrimSpace(*req.DefaultBranch); branch != "" {
				project.DefaultBranch = branch
			}
		}
		if req.Stage != nil {
			if !brain.ValidStage(brain.ProjectStage(*req.Stage)) {
				return nil, errStatus(http.StatusBadRequest, "stage must be idea, building, live, or parked")
			}
			project.Stage = brain.ProjectStage(*req.Stage)
		}
		routesSet := false
		if req.AllowedMCPRoutes != nil {
			project.Manifest.AllowedMCPRoutes = brain.CleanMCPRoutes(*req.AllowedMCPRoutes)
			routesSet = true
		} else if req.Routes != nil {
			project.Manifest.AllowedMCPRoutes = brain.CleanMCPRoutes(*req.Routes)
			routesSet = true
		}
		if routesSet {
			project.Manifest.MCPRoutesConfigured = true
		}
		if req.MCPRoutesConfigured != nil {
			project.Manifest.MCPRoutesConfigured = *req.MCPRoutesConfigured
			if !*req.MCPRoutesConfigured && !routesSet {
				project.Manifest.AllowedMCPRoutes = nil
			}
		}
		if err := s.Brain.Store.UpsertProject(r.Context(), project); err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		return s.projectMCPRoutesResponse(r.Context(), id, project)
	})
}

func (s *Server) handleSplitProject() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, req brain.SplitProjectRequest) (any, error) {
		sourceID := r.PathValue("id")
		res, err := s.Brain.Store.SplitProject(r.Context(), sourceID, req)
		if err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		s.Broker.Publish("STATE_DELTA", map[string]any{"entity": "project", "split_from": sourceID, "new_id": res.NewProject.ID})
		s.applyNextAction(r.Context(), res.SourceProject)
		s.applyNextAction(r.Context(), res.NewProject)
		return res, nil
	})
}

func (s *Server) listProjectsWithNextAction(ctx context.Context) ([]brain.Project, error) {
	projects, err := s.Brain.Store.ListProjects(ctx)
	for i := range projects {
		s.applyNextAction(ctx, &projects[i])
	}
	return projects, err
}

func (s *Server) applyNextAction(ctx context.Context, proj *brain.Project) {
	if proj == nil {
		return
	}
	s.Brain.Store.ApplyLiveLabel(ctx, proj)
	if proj.Resume == nil {
		proj.Resume = &brain.ProjectResume{CurrentState: "Stage: " + proj.StageLabel, UpdatedAt: proj.UpdatedAt}
	}
	if action, err := s.Brain.Store.NextActionForSpace(ctx, proj.ID); err == nil {
		proj.Resume.NextSuggestedAction = action
	} else {
		proj.Resume.NextSuggestedAction = "See /changes for the latest work in this Space."
	}
}

func (s *Server) submitSparkAndBuild(ctx context.Context, req workflow.SparkInput, repoURL string, strictRunErr bool) (map[string]any, error) {
	task, err := s.Workflows.SubmitSpark(ctx, req)
	if err != nil {
		return nil, err
	}
	var run *brain.Run
	if req.AutoBuild {
		if run, err = s.Workflows.StartRun(ctx, workflow.RunInput{ProjectID: task.ProjectID, TaskID: task.ID, Title: "MVP Build: " + task.ProjectID, Brief: req.Idea, RepoURL: repoURL}); err != nil && strictRunErr {
			return nil, err
		}
	}
	return map[string]any{"task": task, "run": run}, nil
}

func (s *Server) handleCreateSpark() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, req workflow.SparkInput) (any, error) {
		if strings.TrimSpace(req.Idea) == "" {
			return nil, errStatus(http.StatusBadRequest, "idea is required")
		}
		return s.submitSparkAndBuild(r.Context(), req, "", false)
	})
}

func (s *Server) pushSubCount(ctx context.Context) int {
	subs, _ := s.Brain.Store.ListPushSubscriptionRecords(ctx)
	return len(subs)
}

func (s *Server) handleGetVAPIDPublicKey(w http.ResponseWriter, r *http.Request) {
	if s.WebPush == nil || s.WebPush.Keys.PublicKey == "" {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false, "public_key": "", "subscriptions": 0})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "public_key": s.WebPush.Keys.PublicKey, "subject": s.WebPush.Keys.Subject, "subscriptions": s.pushSubCount(r.Context())})
}

func (s *Server) handlePushSubscribe() http.HandlerFunc {
	return jsonEP(http.StatusCreated, func(r *http.Request, req struct {
		Endpoint, P256DH, Auth string
		Keys                   struct{ P256DH, Auth string }
	}) (any, error) {
		rec := &brain.PushSubscriptionRecord{
			Endpoint: strings.TrimSpace(req.Endpoint), P256DH: firstNonEmptyStr(req.Keys.P256DH, req.P256DH),
			Auth: firstNonEmptyStr(req.Keys.Auth, req.Auth), UserAgent: r.UserAgent(),
		}
		if rec.Endpoint == "" {
			return nil, errStatus(http.StatusBadRequest, "endpoint is required")
		}
		if u, err := url.Parse(rec.Endpoint); err != nil || !strings.EqualFold(u.Scheme, "https") || strings.TrimSpace(u.Hostname()) == "" {
			return nil, errStatus(http.StatusBadRequest, "push endpoint must be a valid https:// URL")
		}
		if err := codemode.ValidatePublicURL(r.Context(), rec.Endpoint); err != nil {
			return nil, errStatus(http.StatusBadRequest, "invalid push endpoint: %w", err)
		}
		if rec.P256DH == "" || rec.Auth == "" {
			return nil, errStatus(http.StatusBadRequest, "p256dh and auth keys are required")
		}
		if err := s.Brain.Store.UpsertPushSubscription(r.Context(), rec); err != nil {
			return nil, wrapErr(http.StatusBadRequest, err)
		}
		return map[string]any{"subscribed": true, "id": rec.ID, "subscriptions": s.pushSubCount(r.Context())}, nil
	})
}

func (s *Server) handlePushUnsubscribe() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		endpoint := firstNonEmptyStr(r.URL.Query().Get("endpoint"), decodeOptionalJSON[struct{ Endpoint string }](r).Endpoint)
		if endpoint == "" {
			return nil, errStatus(http.StatusBadRequest, "endpoint is required")
		}
		if err := s.Brain.Store.DeletePushSubscription(r.Context(), endpoint); err != nil {
			return nil, err
		}
		return map[string]any{"unsubscribed": true, "subscriptions": s.pushSubCount(r.Context())}, nil
	})
}

func (s *Server) handlePushTest() http.HandlerFunc {
	return ep(http.StatusOK, func(r *http.Request) (any, error) {
		if s.WebPush == nil {
			return nil, errStatus(http.StatusServiceUnavailable, "web push is not initialized")
		}
		n := s.pushSubCount(r.Context())
		if n == 0 {
			return nil, errStatus(http.StatusBadRequest, "no push subscriptions registered yet")
		}
		err := s.WebPush.Notify(r.Context(), "Pantheon Push Ready", "Native Web Push notifications are active.", s.PublicURL)
		return map[string]any{"sent": true, "subscriptions": n}, wrapErr(http.StatusBadGateway, err)
	})
}

// --- Workspace MCP backend ---

var validBrainClaimLayers = map[brain.ClaimLayer]bool{
	brain.LayerWorldFact: true, brain.LayerExperience: true, brain.LayerPreference: true,
	brain.LayerDecision: true, brain.LayerConstraint: true, brain.LayerProcedure: true, brain.LayerMentalModel: true,
}

type protocolWorkspaceBackend struct{ srv *Server }

func mapNotFound(err error, kind, id string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s %q not found", kind, id)
	}
	return err
}

func (b *protocolWorkspaceBackend) Status(ctx context.Context) (any, error) {
	return b.srv.buildStatusPayload(ctx, false), nil
}

func (b *protocolWorkspaceBackend) ListProjects(ctx context.Context) ([]brain.Project, error) {
	p, err := b.srv.listProjectsWithNextAction(ctx)
	return nonNil(p), err
}

func (b *protocolWorkspaceBackend) GetProject(ctx context.Context, projectID string) (any, error) {
	detail, err := b.srv.loadProjectDetail(ctx, projectID, false)
	return detail, mapNotFound(err, "project", projectID)
}

func (b *protocolWorkspaceBackend) Recall(ctx context.Context, scope, query string, limit int) ([]brain.Claim, error) {
	c, err := b.srv.Brain.Recall(ctx, scope, query, limit)
	return nonNil(c), err
}

func (b *protocolWorkspaceBackend) Retain(ctx context.Context, scope, layer, statement string, confidence float64) (*brain.Claim, error) {
	if confidence < 0 || confidence > 1 {
		return nil, fmt.Errorf("confidence must be between 0 and 1 (got %v)", confidence)
	}
	if confidence == 0 {
		confidence = 0.85
	}
	cl := brain.ClaimLayer(firstNonEmptyStr(layer, string(brain.LayerWorldFact)))
	if !validBrainClaimLayers[cl] {
		return nil, fmt.Errorf("invalid layer %q (valid layers: world_fact, experience, preference, decision, constraint, procedure, mental_model)", layer)
	}
	c := &brain.Claim{Scope: firstNonEmptyStr(scope, "global"), Layer: cl, Statement: statement, Confidence: confidence, Author: "mcp client"}
	return c, b.srv.Brain.Retain(ctx, c)
}

func (b *protocolWorkspaceBackend) Spark(ctx context.Context, projectID, title, idea string, build bool, repoURL string) (any, error) {
	if b.srv.Workflows == nil {
		return nil, fmt.Errorf("workflow manager not configured")
	}
	if build && projectID != "" {
		if _, err := b.srv.Brain.Store.GetProject(ctx, projectID); err != nil {
			return nil, mapNotFound(err, "project", projectID)
		}
		run, err := b.srv.Workflows.StartRun(ctx, workflow.RunInput{ProjectID: projectID, Title: title, Brief: idea, RepoURL: repoURL})
		return map[string]any{"run": run}, err
	}
	return b.srv.submitSparkAndBuild(ctx, workflow.SparkInput{ProjectID: projectID, Title: title, Idea: idea, AutoBuild: build}, repoURL, true)
}

func (b *protocolWorkspaceBackend) ListInbox(ctx context.Context) ([]brain.Task, error) {
	c, err := b.srv.Brain.Store.ListInboxTasks(ctx, false)
	return nonNil(c), err
}

func (b *protocolWorkspaceBackend) InspectInboxCard(ctx context.Context, taskID string) (any, error) {
	task, err := b.srv.Brain.Store.GetTask(ctx, taskID)
	if err != nil {
		return nil, mapNotFound(err, "inbox card", taskID)
	}
	out := map[string]any{"task": task}
	if task.Card == nil {
		return out, nil
	}
	if task.Card.RunID != "" {
		if run, err := b.srv.Brain.Store.GetRun(ctx, task.Card.RunID); err == nil {
			out["run"] = run
		}
		if steps, err := b.srv.Brain.Store.ListRunSteps(ctx, task.Card.RunID); err == nil {
			out["steps"] = steps
		}
	}
	if task.Card.ArtifactID != "" {
		if _, raw, err := b.srv.Brain.Store.ReadArtifact(ctx, task.Card.ArtifactID, 0, 16384); err == nil {
			var bundle map[string]any
			if json.Unmarshal(raw, &bundle) == nil {
				summary := map[string]any{}
				for _, k := range []string{"summary", "diff_stat", "repo_url", "branch", "sensors"} {
					if v, ok := bundle[k]; ok {
						summary[k] = v
					}
				}
				if patch, ok := bundle["diff_patch"].(string); ok && patch != "" {
					if len(patch) > 4000 {
						patch = patch[:4000] + "\n[truncated]"
					}
					summary["diff_patch"] = patch
				}
				out["artifact_summary"] = summary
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
	return map[string]any{"steer": st}, mapNotFound(err, "run", runID)
}

func (b *protocolWorkspaceBackend) Ask(ctx context.Context, projectID, question, model string) (any, error) {
	if b.srv.Router == nil || b.srv.Engines == nil {
		return nil, fmt.Errorf("chat engines not configured")
	}
	return b.srv.runMouthTurnWithObserver(ctx, chatRequest{SessionID: "mcp-ask", ProjectID: projectID, Message: question, Model: model, Fork: true}, nil)
}

func (b *protocolWorkspaceBackend) ReadArtifact(ctx context.Context, artifactID string) (*brain.Artifact, []byte, error) {
	id := cleanArtifactID(artifactID)
	if id == "" {
		return nil, nil, fmt.Errorf("artifact_id is required")
	}
	art, data, err := b.srv.Brain.Store.ReadArtifact(ctx, id, 0, maxImageArtifactBytes+1)
	return art, data, mapNotFound(err, "artifact", id)
}
