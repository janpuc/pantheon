package brain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// --- Projects ---

const projectCols = `id, name, stage, repo_url, default_branch, manifest_json, resume_json, wake_condition, last_touched_at, created_at, updated_at, delivery, delivery_exclude_paths_json, live_check_json, live_url`

func scanProject(r rowScanner) (Project, error) {
	var p Project
	var stage, manifestJSON, resumeJSON, excludeJSON, liveCheckJSON string
	if err := r.Scan(&p.ID, &p.Name, &stage, &p.RepoURL, &p.DefaultBranch, &manifestJSON, &resumeJSON, &p.WakeCondition, &p.LastTouchedAt, &p.CreatedAt, &p.UpdatedAt, &p.Delivery, &excludeJSON, &liveCheckJSON, &p.LiveURL); err != nil {
		return p, err
	}
	setProjectStage(&p, ProjectStage(stage))
	p.Resume = unmarshalPtr[ProjectResume](resumeJSON)
	p.LiveCheck = unmarshalPtr[LiveCheck](liveCheckJSON)
	unmarshalInto(excludeJSON, &p.DeliveryExcludePaths)
	if p.DeliveryExcludePaths == nil {
		p.DeliveryExcludePaths = []string{}
	}
	unmarshalInto(manifestJSON, &p.Manifest)
	return p, nil
}

func normalizeProject(p *Project, now time.Time) error {
	setDefault(&p.CreatedAt, now)
	setDefault(&p.UpdatedAt, now)
	setDefault(&p.LastTouchedAt, now)
	if p.Stage != "" && !ValidStage(p.Stage) {
		return fmt.Errorf("invalid Space stage: %q", p.Stage)
	}
	setProjectStage(p, p.Stage)
	setDefault(&p.DefaultBranch, "main")
	if p.Delivery != "" && !p.Delivery.Valid() {
		return fmt.Errorf("delivery must be auto, manual, land, publish, deploy, or review")
	}
	if p.LiveCheck != nil {
		kind := strings.ToLower(strings.TrimSpace(p.LiveCheck.Kind))
		p.LiveCheck.Kind = kind
		if kind != "" || strings.TrimSpace(p.LiveCheck.Target) != "" {
			if !p.LiveCheck.Valid() {
				return fmt.Errorf("live_check kind must be http, flux, ci, release, or command with a target")
			}
		}
		if p.LiveCheck.TimeoutSec <= 0 {
			p.LiveCheck.TimeoutSec = 60
		}
	}
	cleaned := make([]string, 0, len(p.DeliveryExcludePaths))
	for _, pattern := range p.DeliveryExcludePaths {
		if trimmed := strings.TrimSpace(pattern); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	p.DeliveryExcludePaths = cleaned
	if p.Manifest.AllowedMCPRoutes != nil {
		p.Manifest.AllowedMCPRoutes = CleanMCPRoutes(p.Manifest.AllowedMCPRoutes)
	}
	if p.Manifest.AllowedForkTargets != nil {
		p.Manifest.AllowedForkTargets = CleanMCPRoutes(p.Manifest.AllowedForkTargets)
	}
	return nil
}

func upsertProjectTx(ctx context.Context, tx *sql.Tx, s *Store, p *Project) error {
	liveCheckJSON := ""
	if p.LiveCheck != nil {
		liveCheckJSON = marshalJSON(p.LiveCheck)
	}
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO projects (`+projectCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, COALESCE(NULLIF(?, ''), 'auto'), ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, stage=excluded.stage, repo_url=excluded.repo_url, live_url=excluded.live_url,
		default_branch=excluded.default_branch, manifest_json=excluded.manifest_json,
		delivery=COALESCE(NULLIF(?, ''), projects.delivery),
		delivery_exclude_paths_json=CASE WHEN excluded.delivery_exclude_paths_json != '[]' THEN excluded.delivery_exclude_paths_json ELSE projects.delivery_exclude_paths_json END,
		live_check_json=CASE WHEN excluded.live_check_json != '' THEN excluded.live_check_json ELSE projects.live_check_json END,
		resume_json=CASE WHEN excluded.resume_json != '' THEN excluded.resume_json ELSE projects.resume_json END,
		wake_condition=excluded.wake_condition, last_touched_at=excluded.last_touched_at, updated_at=excluded.updated_at`),
		p.ID, p.Name, string(p.Stage), p.RepoURL, p.DefaultBranch, marshalJSON(p.Manifest), marshalJSON(p.Resume), p.WakeCondition, p.LastTouchedAt, p.CreatedAt, p.UpdatedAt, p.Delivery, marshalStringSlice(p.DeliveryExcludePaths), liveCheckJSON, p.LiveURL, p.Delivery)
	return err
}

func (s *Store) UpsertProject(ctx context.Context, p *Project) error {
	now := time.Now().UTC()
	if err := normalizeProject(p, now); err != nil {
		return err
	}
	if err := s.writeTx(ctx, func(tx *sql.Tx) error { return upsertProjectTx(ctx, tx, s, p) }); err != nil {
		return err
	}
	s.notify(ctx, PulseProjectUpdated, p.ID, p.ID)
	return nil
}

// CreateProject inserts a new Space only when its ID does not already exist.
// It never overwrites an existing Space manifest or MCP route ACL.
func (s *Store) CreateProject(ctx context.Context, p *Project) error {
	if p == nil {
		return fmt.Errorf("project is required")
	}
	if strings.TrimSpace(p.ID) == "" {
		return fmt.Errorf("project id is required")
	}
	now := time.Now().UTC()
	if err := normalizeProject(p, now); err != nil {
		return err
	}
	delivery := p.Delivery
	if strings.TrimSpace(string(delivery)) == "" {
		delivery = "auto"
	}
	liveCheckJSON := ""
	if p.LiveCheck != nil {
		liveCheckJSON = marshalJSON(p.LiveCheck)
	}
	res, err := s.exec(ctx, `INSERT INTO projects (`+projectCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
		p.ID, p.Name, string(p.Stage), p.RepoURL, p.DefaultBranch, marshalJSON(p.Manifest), marshalJSON(p.Resume), p.WakeCondition,
		p.LastTouchedAt, p.CreatedAt, p.UpdatedAt, delivery, marshalStringSlice(p.DeliveryExcludePaths), liveCheckJSON, p.LiveURL)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("Space %s already exists: %w", p.ID, ErrStateChanged)
	}
	s.notify(ctx, PulseProjectUpdated, p.ID, p.ID)
	return nil
}

// UpsertProjectWithOrderedEvents writes a Space and its ordered events in one transaction.
func (s *Store) UpsertProjectWithOrderedEvents(ctx context.Context, p *Project, events []OrderedEventInput) ([]OrderedEvent, error) {
	return s.upsertProjectWithEvents(ctx, p, events, nil)
}

// SaveLiveApp commits the stage and the Stream card together. Only the transition from
// no URL to a live URL produces a card, so deploy retries and redeploys do not add noise.
func (s *Store) SaveLiveApp(ctx context.Context, p *Project, event OrderedEventInput, origin *RunOrigin) error {
	var cards []runCardEntry
	if p.LiveURL != "" {
		cards = runCardEntries(origin, NewID(), RunCard{SpaceID: p.ID, State: "live", URL: p.LiveURL, Text: p.Name + " is live"})
	}
	_, err := s.upsertProjectWithEvents(ctx, p, []OrderedEventInput{event}, cards)
	return err
}

func (s *Store) upsertProjectWithEvents(ctx context.Context, p *Project, events []OrderedEventInput, cards []runCardEntry) ([]OrderedEvent, error) {
	now := time.Now().UTC()
	if err := normalizeProject(p, now); err != nil {
		return nil, err
	}
	var appended []OrderedEvent
	var inserted []runCardEntry
	if err := s.writeTx(ctx, func(tx *sql.Tx) error {
		if len(cards) != 0 {
			res, err := tx.ExecContext(ctx, s.rebind(`UPDATE projects SET live_url = ? WHERE id = ? AND live_url = ''`), p.LiveURL, p.ID)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n > 0 {
				for _, card := range cards {
					added, err := card.insert(ctx, func(ctx context.Context, query string, args ...any) (sql.Result, error) {
						return tx.ExecContext(ctx, s.rebind(query), args...)
					})
					if err != nil {
						return err
					}
					if added {
						inserted = append(inserted, card)
					}
				}
			}
		}
		if err := upsertProjectTx(ctx, tx, s, p); err != nil {
			return err
		}
		for _, in := range events {
			if strings.TrimSpace(in.SpaceID) == "" {
				in.SpaceID = p.ID
			}
			if len(in.Data) == 0 {
				switch in.Kind {
				case EventSpaceCreated:
					in.Data, _ = json.Marshal(p)
				case EventSpaceStage:
					in.Data, _ = json.Marshal(map[string]any{
						"space_id": p.ID, "stage": p.Stage, "stage_label": p.StageLabel, "project": p,
					})
				}
			}
			ev, err := s.appendOrderedEventTx(ctx, tx, in)
			if err != nil {
				return err
			}
			appended = append(appended, ev)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for _, ev := range appended {
		s.emitOrderedPulse(ev)
	}
	for _, card := range inserted {
		s.notify(ctx, PulseStreamEvent, card.project, card.id)
	}
	s.notify(ctx, PulseProjectUpdated, p.ID, p.ID)
	return appended, nil
}

func (s *Store) SetProjectDelivery(ctx context.Context, id string, delivery DeliveryMode) (*Project, error) {
	if !delivery.Valid() {
		return nil, fmt.Errorf("delivery must be auto, manual, land, publish, deploy, or review")
	}
	res, err := s.exec(ctx, `UPDATE projects SET delivery=?, updated_at=? WHERE id=?`, delivery, time.Now().UTC(), id)
	if err := affectedStatus(res, err); errors.Is(err, ErrStateChanged) {
		return nil, sql.ErrNoRows
	} else if err != nil {
		return nil, err
	}
	s.notify(ctx, PulseProjectUpdated, id, id)
	return s.GetProject(ctx, id)
}

// UpdateProjectDeliveryPolicy updates the delivery mode, path exclusions, and live check together.
func (s *Store) UpdateProjectDeliveryPolicy(ctx context.Context, id string, delivery DeliveryMode, excludePaths []string, liveCheck *LiveCheck) (*Project, error) {
	p, err := s.GetProject(ctx, id)
	if err != nil {
		return nil, err
	}
	if delivery != "" {
		p.Delivery = delivery
	}
	p.DeliveryExcludePaths = append([]string(nil), excludePaths...)
	p.LiveCheck = liveCheck
	if err := s.UpsertProject(ctx, p); err != nil {
		return nil, err
	}
	return s.GetProject(ctx, id)
}

func (s *Store) GetProject(ctx context.Context, id string) (*Project, error) {
	return scanOne(s.queryRow(ctx, `SELECT `+projectCols+` FROM projects WHERE id = ?`, id), scanProject)
}

func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	return queryAll(ctx, s, `SELECT `+projectCols+` FROM projects ORDER BY last_touched_at DESC`, scanProject)
}

func (s *Store) TouchProject(ctx context.Context, id string) error {
	now := time.Now().UTC()
	return s.execErr(ctx, `UPDATE projects SET last_touched_at = ?, updated_at = ? WHERE id = ?`, now, now, id)
}

func (s *Store) UpdateProjectStage(ctx context.Context, id string, stage ProjectStage, wakeCondition string) error {
	if !ValidStage(stage) {
		return fmt.Errorf("invalid Space stage: %q", stage)
	}
	stage = normalizeProjectStage(stage)
	now := time.Now().UTC()
	if err := s.execErr(ctx, `UPDATE projects SET stage = ?, live_url = CASE WHEN ? = 'live' THEN live_url ELSE '' END, wake_condition = ?, last_touched_at = ?, updated_at = ? WHERE id = ?`, string(stage), string(stage), wakeCondition, now, now, id); err != nil {
		return err
	}
	s.notify(ctx, PulseProjectUpdated, id, id)
	return nil
}

func (s *Store) UpdateProjectResume(ctx context.Context, projectID string, resume ProjectResume) error {
	if strings.TrimSpace(projectID) == "" {
		return nil
	}
	setDefault(&resume.UpdatedAt, time.Now().UTC())
	if err := s.execErr(ctx, `UPDATE projects SET resume_json = ?, updated_at = ? WHERE id = ?`, marshalJSON(resume), resume.UpdatedAt, projectID); err != nil {
		return err
	}
	s.notify(ctx, PulseProjectUpdated, projectID, projectID)
	return nil
}

// --- Tasks & Task Edges ---

const taskCols = `id, project_id, title, brief, kind, status, priority, claimed_by_run_id, card_json, created_at, updated_at`

func scanTask(r rowScanner) (Task, error) {
	var t Task
	var kind, status, cardJSON string
	if err := r.Scan(&t.ID, &t.ProjectID, &t.Title, &t.Brief, &kind, &status, &t.Priority, &t.ClaimedByRunID, &cardJSON, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return t, err
	}
	t.Kind, t.Status, t.Card = TaskKind(kind), TaskStatus(status), unmarshalPtr[InboxCard](cardJSON)
	return t, nil
}

func (s *Store) CreateTask(ctx context.Context, t *Task) error {
	now := time.Now().UTC()
	setDefault(&t.ID, NewID())
	setDefault(&t.Kind, TaskKindWork)
	setDefault(&t.Status, TaskStatusReady)
	setDefault(&t.Priority, 50)
	t.CreatedAt, t.UpdatedAt = now, now
	if err := s.execErr(ctx, `INSERT INTO tasks (`+taskCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.ProjectID, t.Title, t.Brief, string(t.Kind), string(t.Status), t.Priority, t.ClaimedByRunID, marshalJSON(t.Card), t.CreatedAt, t.UpdatedAt); err != nil {
		return err
	}
	for _, dep := range t.DependsOn {
		if err := s.execErr(ctx, `INSERT INTO task_edges (task_id, depends_on_task_id) VALUES (?, ?) ON CONFLICT DO NOTHING`, t.ID, dep); err != nil {
			return err
		}
	}
	if isInboxTask(t) {
		s.notify(ctx, PulseInboxUpdated, t.ProjectID, t.ID)
	}
	return nil
}

func (s *Store) UpdateTask(ctx context.Context, t *Task) error {
	t.UpdatedAt = time.Now().UTC()
	if err := s.execErr(ctx, `UPDATE tasks SET title=?, brief=?, kind=?, status=?, priority=?, claimed_by_run_id=?, card_json=?, updated_at=? WHERE id=?`,
		t.Title, t.Brief, string(t.Kind), string(t.Status), t.Priority, t.ClaimedByRunID, marshalJSON(t.Card), t.UpdatedAt, t.ID); err != nil {
		return err
	}
	if isInboxTask(t) {
		s.notify(ctx, PulseInboxUpdated, t.ProjectID, t.ID)
	}
	return nil
}

func (s *Store) GetTask(ctx context.Context, id string) (*Task, error) {
	t, err := scanOne(s.queryRow(ctx, `SELECT `+taskCols+` FROM tasks WHERE id = ?`, id), scanTask)
	if err == nil {
		t.DependsOn, _ = queryAll(ctx, s, `SELECT depends_on_task_id FROM task_edges WHERE task_id = ?`, scanString, t.ID)
	}
	return t, err
}

func (s *Store) ListTasks(ctx context.Context, projectID string, status TaskStatus) ([]Task, error) {
	out, err := queryFiltered(ctx, s, `SELECT `+taskCols+` FROM tasks`, `ORDER BY priority ASC, created_at DESC`, 0, scanTask,
		filterCond{"project_id = ?", projectID, projectID != ""}, filterCond{"status = ?", string(status), status != ""})
	for i := range out {
		out[i].DependsOn, _ = queryAll(ctx, s, `SELECT depends_on_task_id FROM task_edges WHERE task_id = ?`, scanString, out[i].ID)
	}
	return out, err
}

func (s *Store) ListReadyTasks(ctx context.Context, projectID string) ([]Task, error) {
	const base = `SELECT t.id, t.project_id, t.title, t.brief, t.kind, t.status, t.priority, t.claimed_by_run_id, t.card_json, t.created_at, t.updated_at FROM tasks t WHERE t.status = 'ready' AND NOT EXISTS (SELECT 1 FROM task_edges e JOIN tasks d ON d.id = e.depends_on_task_id WHERE e.task_id = t.id AND d.status <> 'done')`
	return queryFiltered(ctx, s, base, `ORDER BY t.priority ASC, t.created_at ASC`, 0, scanTask, filterCond{"t.project_id = ?", projectID, projectID != ""})
}

func (s *Store) ListInboxTasks(ctx context.Context, includeResolved bool) ([]Task, error) {
	return queryFiltered(ctx, s, `SELECT `+taskCols+` FROM tasks WHERE card_json <> ''`, `ORDER BY priority ASC, created_at DESC`, 0, scanTask, filterCond{"status = 'waiting_human'", nil, !includeResolved})
}

// --- Multi-Repo, Project Split & Project Deletion ---

func repoNameFromURL(u string) string {
	parts := strings.Split(strings.TrimSuffix(strings.TrimRight(u, "/"), ".git"), "/")
	return parts[len(parts)-1]
}

// UpdateProjectMCPRoutes sets the Space MCP route allowlist and records that it is configured.
func (s *Store) UpdateProjectMCPRoutes(ctx context.Context, projectID string, routes []string) (*Project, error) {
	p, err := s.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	p.Manifest.AllowedMCPRoutes = CleanMCPRoutes(routes)
	p.Manifest.MCPRoutesConfigured = true
	if err := s.UpsertProject(ctx, p); err != nil {
		return nil, err
	}
	return s.GetProject(ctx, projectID)
}

func (s *Store) UpdateProjectRepos(ctx context.Context, projectID string, repos []ProjectRepo) (*Project, error) {
	p, err := s.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	clean := make([]ProjectRepo, 0, len(repos))
	for _, r := range repos {
		if u := strings.TrimSpace(r.URL); u != "" {
			clean = append(clean, ProjectRepo{
				Name: defaultStr(strings.TrimSpace(r.Name), repoNameFromURL(u)), URL: u,
				DefaultBranch: defaultStr(strings.TrimSpace(r.DefaultBranch), "main"), Role: defaultStr(strings.TrimSpace(r.Role), "service"),
			})
		}
	}
	p.Manifest.Repos = clean
	if p.RepoURL == "" && len(clean) > 0 {
		p.RepoURL = clean[0].URL
		setDefault(&p.DefaultBranch, clean[0].DefaultBranch)
	}
	if err := s.UpsertProject(ctx, p); err != nil {
		return nil, err
	}
	return s.GetProject(ctx, projectID)
}

func (s *Store) SplitProject(ctx context.Context, sourceID string, req SplitProjectRequest) (*SplitProjectResult, error) {
	src, err := s.GetProject(ctx, sourceID)
	if err != nil {
		return nil, fmt.Errorf("source project %s not found: %w", sourceID, err)
	}
	newID, newName := strings.TrimSpace(req.NewProjectID), strings.TrimSpace(req.NewName)
	if newID == "" || newName == "" || newID == sourceID {
		return nil, fmt.Errorf("valid distinct new_project_id and new_name are required")
	}
	moveSet := make(map[string]bool, len(req.RepoURLs))
	for _, u := range req.RepoURLs {
		if t := strings.TrimSpace(u); t != "" {
			moveSet[t] = true
		}
	}
	var keptRepos, movedRepos []ProjectRepo
	for _, r := range src.Manifest.Repos {
		if moveSet[r.URL] || moveSet[r.Name] {
			movedRepos = append(movedRepos, r)
		} else {
			keptRepos = append(keptRepos, r)
		}
	}
	for u := range moveSet {
		if !slices.ContainsFunc(movedRepos, func(r ProjectRepo) bool { return r.URL == u || r.Name == u }) && (strings.Contains(u, "://") || strings.Contains(u, "/")) {
			movedRepos = append(movedRepos, ProjectRepo{Name: repoNameFromURL(u), URL: u, DefaultBranch: "main", Role: "primary"})
		}
	}

	now, newRepoURL, newBranch := time.Now().UTC(), "", "main"
	if len(movedRepos) > 0 {
		newRepoURL, newBranch = movedRepos[0].URL, defaultStr(movedRepos[0].DefaultBranch, "main")
	}
	src.Manifest.Repos = keptRepos
	if len(keptRepos) > 0 && moveSet[src.RepoURL] {
		src.RepoURL = keptRepos[0].URL
	}
	newManifest := src.Manifest
	newManifest.Repos = movedRepos

	var movedTasks, movedClaims int
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		srcResume := marshalJSON(ProjectResume{CurrentState: fmt.Sprintf("Split %s into dedicated project %s.", newName, newID), NextSuggestedAction: "Continue work on remaining tasks or open /in " + newID + ".", UpdatedAt: now})
		newResume := marshalJSON(ProjectResume{CurrentState: fmt.Sprintf("Split from project %s (%d repo(s), %d task(s), %d claim(s)).", sourceID, len(movedRepos), len(req.TaskIDs), len(req.ClaimIDs)), NextSuggestedAction: "Mount /in " + newID + " in Stream or trigger a focused build.", UpdatedAt: now})
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO projects (`+projectCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, 'auto', '[]', '', '')`), newID, newName, string(src.Stage), newRepoURL, newBranch, marshalJSON(newManifest), newResume, now, now, now); err != nil {
			return fmt.Errorf("create split project %s: %w", newID, err)
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE projects SET repo_url=?, manifest_json=?, resume_json=?, updated_at=?, last_touched_at=? WHERE id=?`), src.RepoURL, marshalJSON(src.Manifest), srcResume, now, now, sourceID); err != nil {
			return fmt.Errorf("update source project %s: %w", sourceID, err)
		}
		move := func(ids []string, q, dst string, old ...any) (int, error) {
			n := 0
			for _, id := range ids {
				if id = strings.TrimSpace(id); id == "" {
					continue
				}
				res, err := tx.ExecContext(ctx, s.rebind(q), append([]any{dst, now, id}, old...)...)
				if err != nil {
					return 0, err
				}
				if c, _ := res.RowsAffected(); c > 0 {
					n++
				}
			}
			return n, nil
		}
		if movedTasks, err = move(req.TaskIDs, `UPDATE tasks SET project_id=?, updated_at=? WHERE id=? AND project_id=?`, newID, sourceID); err != nil {
			return err
		}
		canonical, legacy := claimScopePair(scopeForProject(sourceID))
		movedClaims, err = move(req.ClaimIDs, `UPDATE claims SET scope=?, updated_at=? WHERE id=? AND scope IN (?, ?)`, scopeForProject(newID), canonical, legacy)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.notify(ctx, PulseProjectUpdated, newID, newID)
	updatedSrc, _ := s.GetProject(ctx, sourceID)
	createdNew, _ := s.GetProject(ctx, newID)
	return &SplitProjectResult{SourceProject: updatedSrc, NewProject: createdNew, MovedRepos: len(movedRepos), MovedTasks: movedTasks, MovedClaims: movedClaims}, nil
}

func (s *Store) DeleteProject(ctx context.Context, id string) error {
	if id = strings.TrimSpace(id); id == "" {
		return fmt.Errorf("project id is required")
	}
	scope, legacy := claimScopePair(scopeForProject(id))
	var artifactPaths []string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		rows, qerr := tx.QueryContext(ctx, s.rebind(`SELECT storage_path FROM artifacts WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?)`), id)
		artifactPaths, _ = scanAll(rows, qerr, scanString)
		for _, q := range []string{
			`DELETE FROM run_steps WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?) OR project_id = ?`,
			`DELETE FROM run_steers WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?)`,
			`DELETE FROM artifacts WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?)`,
			`DELETE FROM events WHERE project_id = ?`,
			`DELETE FROM runs WHERE project_id = ?`,
			`DELETE FROM task_edges WHERE task_id IN (SELECT id FROM tasks WHERE project_id = ?) OR depends_on_task_id IN (SELECT id FROM tasks WHERE project_id = ?)`,
			`DELETE FROM tasks WHERE project_id = ?`,
			`DELETE FROM forge_checkpoints WHERE change_id IN (SELECT id FROM forge_changes WHERE space_id = ?)`,
			`DELETE FROM forge_xray_events WHERE change_id IN (SELECT id FROM forge_changes WHERE space_id = ?)`,
			`DELETE FROM forge_changes WHERE space_id = ?`,
			`DELETE FROM space_symbols WHERE space_id = ?`,
			`DELETE FROM trace_spans WHERE space_id = ?`,
		} {
			args := []any{id}
			if strings.Count(q, "?") == 2 {
				args = []any{id, id}
			}
			if _, err := tx.ExecContext(ctx, s.rebind(q), args...); err != nil {
				return fmt.Errorf("delete project children: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM claims WHERE scope IN (?, ?)`), scope, legacy); err != nil {
			return fmt.Errorf("delete project claims: %w", err)
		}
		for _, q := range []string{
			`DELETE FROM model_policies WHERE scope = ?`,
			`DELETE FROM compiled_contexts WHERE scope = ? OR scope = 'global'`,
		} {
			if _, err := tx.ExecContext(ctx, s.rebind(q), scope); err != nil {
				return fmt.Errorf("delete project children: %w", err)
			}
		}
		res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM projects WHERE id = ?`), id)
		if err != nil {
			return fmt.Errorf("delete project %s: %w", id, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, p := range artifactPaths {
		if p != "" {
			_ = os.Remove(p)
		}
	}
	s.notify(ctx, PulseProjectUpdated, id, id)
	return nil
}
