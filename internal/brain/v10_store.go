package brain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// PushSubscriptionRecord persists one browser/iOS PWA Web Push endpoint in SQLite or PostgreSQL.
type PushSubscriptionRecord struct {
	ID        string    `json:"id"`
	Endpoint  string    `json:"endpoint"`
	P256DH    string    `json:"p256dh"`
	Auth      string    `json:"auth"`
	UserAgent string    `json:"user_agent,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// SplitProjectRequest describes a transactional project split into a new child project.
type SplitProjectRequest struct {
	NewProjectID string   `json:"new_project_id"`
	NewName      string   `json:"new_name"`
	RepoURLs     []string `json:"repo_urls,omitempty"`
	TaskIDs      []string `json:"task_ids,omitempty"`
	ClaimIDs     []string `json:"claim_ids,omitempty"`
}

// SplitProjectResult summarizes what moved during a project split.
type SplitProjectResult struct {
	SourceProject *Project `json:"source_project"`
	NewProject    *Project `json:"new_project"`
	MovedRepos    int      `json:"moved_repos"`
	MovedTasks    int      `json:"moved_tasks"`
	MovedClaims   int      `json:"moved_claims"`
}

func (s *Store) ensureV10Schema(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS pantheon_meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS push_subscriptions (
			id TEXT PRIMARY KEY,
			endpoint TEXT NOT NULL UNIQUE,
			p256dh TEXT NOT NULL,
			auth TEXT NOT NULL,
			user_agent TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMP NOT NULL
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec v10 migration: %w\nSQL: %s", err, stmt)
		}
	}
	return nil
}

// --- Key-Value Metadata (VAPID keys, superpower settings) ---

func (s *Store) GetMeta(ctx context.Context, key string) (string, error) {
	var val string
	err := s.queryRow(ctx, `SELECT value FROM pantheon_meta WHERE key = ?`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return val, err
}

func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	now := time.Now().UTC()
	_, err := s.exec(ctx, `
		INSERT INTO pantheon_meta (key, value, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			value = excluded.value,
			updated_at = excluded.updated_at
	`, key, value, now)
	return err
}

// --- Web Push Subscriptions ---

func (s *Store) UpsertPushSubscription(ctx context.Context, sub *PushSubscriptionRecord) error {
	if sub == nil || strings.TrimSpace(sub.Endpoint) == "" || strings.TrimSpace(sub.P256DH) == "" || strings.TrimSpace(sub.Auth) == "" {
		return fmt.Errorf("endpoint, p256dh, and auth are required")
	}
	if sub.ID == "" {
		sub.ID = NewID()
	}
	if sub.CreatedAt.IsZero() {
		sub.CreatedAt = time.Now().UTC()
	}
	_, err := s.exec(ctx, `
		INSERT INTO push_subscriptions (id, endpoint, p256dh, auth, user_agent, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(endpoint) DO UPDATE SET
			p256dh = excluded.p256dh,
			auth = excluded.auth,
			user_agent = excluded.user_agent
	`, sub.ID, strings.TrimSpace(sub.Endpoint), strings.TrimSpace(sub.P256DH), strings.TrimSpace(sub.Auth), strings.TrimSpace(sub.UserAgent), sub.CreatedAt)
	return err
}

func (s *Store) ListPushSubscriptionRecords(ctx context.Context) ([]PushSubscriptionRecord, error) {
	rows, err := s.query(ctx, `SELECT id, endpoint, p256dh, auth, user_agent, created_at FROM push_subscriptions ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushSubscriptionRecord
	for rows.Next() {
		var r PushSubscriptionRecord
		if err := rows.Scan(&r.ID, &r.Endpoint, &r.P256DH, &r.Auth, &r.UserAgent, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) DeletePushSubscription(ctx context.Context, endpoint string) error {
	_, err := s.exec(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ?`, strings.TrimSpace(endpoint))
	return err
}

// --- Multi-Repo & Transactional Project Split ---

func (s *Store) UpdateProjectRepos(ctx context.Context, projectID string, repos []ProjectRepo) (*Project, error) {
	p, err := s.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	clean := make([]ProjectRepo, 0, len(repos))
	for _, r := range repos {
		u := strings.TrimSpace(r.URL)
		if u == "" {
			continue
		}
		name := strings.TrimSpace(r.Name)
		if name == "" {
			parts := strings.Split(strings.TrimSuffix(strings.TrimRight(u, "/"), ".git"), "/")
			name = parts[len(parts)-1]
		}
		branch := strings.TrimSpace(r.DefaultBranch)
		if branch == "" {
			branch = "main"
		}
		role := strings.TrimSpace(r.Role)
		if role == "" {
			role = "service"
		}
		clean = append(clean, ProjectRepo{
			Name:          name,
			URL:           u,
			DefaultBranch: branch,
			Role:          role,
		})
	}
	p.Manifest.Repos = clean
	if p.RepoURL == "" && len(clean) > 0 {
		p.RepoURL = clean[0].URL
		if p.DefaultBranch == "" {
			p.DefaultBranch = clean[0].DefaultBranch
		}
	}
	if err := s.UpsertProject(ctx, p); err != nil {
		return nil, err
	}
	return s.GetProject(ctx, projectID)
}

// SplitProject transactionally creates a new project and moves selected repos, tasks, and claims from sourceID.
func (s *Store) SplitProject(ctx context.Context, sourceID string, req SplitProjectRequest) (*SplitProjectResult, error) {
	src, err := s.GetProject(ctx, sourceID)
	if err != nil {
		return nil, fmt.Errorf("source project %s not found: %w", sourceID, err)
	}
	newID := strings.TrimSpace(req.NewProjectID)
	newName := strings.TrimSpace(req.NewName)
	if newID == "" || newName == "" {
		return nil, fmt.Errorf("new_project_id and new_name are required")
	}
	if newID == sourceID {
		return nil, fmt.Errorf("new_project_id must differ from source project")
	}

	moveRepoSet := make(map[string]bool, len(req.RepoURLs))
	for _, u := range req.RepoURLs {
		if t := strings.TrimSpace(u); t != "" {
			moveRepoSet[t] = true
		}
	}
	var keptRepos, movedRepos []ProjectRepo
	for _, r := range src.Manifest.Repos {
		if moveRepoSet[r.URL] || moveRepoSet[r.Name] {
			movedRepos = append(movedRepos, r)
		} else {
			keptRepos = append(keptRepos, r)
		}
	}
	// Allow splitting by passing a brand new repo URL even if not yet listed in Manifest.Repos.
	for u := range moveRepoSet {
		found := false
		for _, r := range movedRepos {
			if r.URL == u || r.Name == u {
				found = true
				break
			}
		}
		if !found && (strings.Contains(u, "://") || strings.Contains(u, "/")) {
			parts := strings.Split(strings.TrimSuffix(strings.TrimRight(u, "/"), ".git"), "/")
			movedRepos = append(movedRepos, ProjectRepo{
				Name:          parts[len(parts)-1],
				URL:           u,
				DefaultBranch: "main",
				Role:          "primary",
			})
		}
	}

	now := time.Now().UTC()
	newRepoURL := ""
	newBranch := "main"
	if len(movedRepos) > 0 {
		newRepoURL = movedRepos[0].URL
		if movedRepos[0].DefaultBranch != "" {
			newBranch = movedRepos[0].DefaultBranch
		}
	}

	src.Manifest.Repos = keptRepos
	if len(keptRepos) > 0 && moveRepoSet[src.RepoURL] {
		src.RepoURL = keptRepos[0].URL
	}
	srcManifestBytes, _ := json.Marshal(src.Manifest)
	newManifest := ProjectManifest{
		Repos:         movedRepos,
		Sensors:       src.Manifest.Sensors,
		AllowedMCP:    src.Manifest.AllowedMCP,
		DefaultEngine: src.Manifest.DefaultEngine,
		DefaultModel:  src.Manifest.DefaultModel,
		WorkerImage:   src.Manifest.WorkerImage,
	}
	newManifestBytes, _ := json.Marshal(newManifest)

	srcResumeBytes, _ := json.Marshal(ProjectResume{
		CurrentState:        fmt.Sprintf("Split %s into dedicated project %s.", newName, newID),
		NextSuggestedAction: "Continue work on remaining tasks or open /in " + newID + ".",
		UpdatedAt:           now,
	})
	newResumeBytes, _ := json.Marshal(ProjectResume{
		CurrentState:        fmt.Sprintf("Split from project %s (%d repo(s), %d task(s), %d claim(s)).", sourceID, len(movedRepos), len(req.TaskIDs), len(req.ClaimIDs)),
		NextSuggestedAction: "Mount /in " + newID + " in Stream or trigger a focused build.",
		UpdatedAt:           now,
	})

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, s.rebind(`
		INSERT INTO projects (id, name, stage, repo_url, default_branch, manifest_json, wake_condition, last_touched_at, created_at, updated_at, resume_json)
		VALUES (?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?)
	`), newID, newName, string(src.Stage), newRepoURL, newBranch, string(newManifestBytes), now, now, now, string(newResumeBytes)); err != nil {
		return nil, fmt.Errorf("create split project %s: %w", newID, err)
	}

	if _, err := tx.ExecContext(ctx, s.rebind(`
		UPDATE projects SET repo_url = ?, manifest_json = ?, resume_json = ?, updated_at = ?, last_touched_at = ? WHERE id = ?
	`), src.RepoURL, string(srcManifestBytes), string(srcResumeBytes), now, now, sourceID); err != nil {
		return nil, fmt.Errorf("update source project %s: %w", sourceID, err)
	}

	movedTasks := 0
	for _, tid := range req.TaskIDs {
		tid = strings.TrimSpace(tid)
		if tid == "" {
			continue
		}
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE tasks SET project_id = ?, updated_at = ? WHERE id = ? AND project_id = ?`), newID, now, tid, sourceID)
		if err != nil {
			return nil, fmt.Errorf("move task %s: %w", tid, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			movedTasks++
		}
	}

	movedClaims := 0
	for _, cid := range req.ClaimIDs {
		cid = strings.TrimSpace(cid)
		if cid == "" {
			continue
		}
		res, err := tx.ExecContext(ctx, s.rebind(`UPDATE claims SET scope = ?, updated_at = ? WHERE id = ? AND scope = ?`), "project:"+newID, now, cid, "project:"+sourceID)
		if err != nil {
			return nil, fmt.Errorf("move claim %s: %w", cid, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			movedClaims++
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}

	updatedSrc, _ := s.GetProject(ctx, sourceID)
	createdNew, _ := s.GetProject(ctx, newID)
	return &SplitProjectResult{
		SourceProject: updatedSrc,
		NewProject:    createdNew,
		MovedRepos:    len(movedRepos),
		MovedTasks:    movedTasks,
		MovedClaims:   movedClaims,
	}, nil
}

// ListScopesWithUncompiledEvents returns project IDs ("" for global) whose uncompiled WAL event count >= threshold.
func (s *Store) ListScopesWithUncompiledEvents(ctx context.Context, threshold int) ([]string, error) {
	if threshold <= 0 {
		threshold = 24
	}
	rows, err := s.query(ctx, `
		SELECT project_id, COUNT(*) as cnt
		FROM events
		WHERE compiled = FALSE
		GROUP BY project_id
		HAVING COUNT(*) >= ?
		ORDER BY cnt DESC
	`, threshold)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var scopes []string
	for rows.Next() {
		var pid string
		var cnt int
		if err := rows.Scan(&pid, &cnt); err != nil {
			return nil, err
		}
		scopes = append(scopes, pid)
	}
	return scopes, rows.Err()
}

// DeleteLastStreamTurn removes the latest user+assistant exchange in a Stream session/project scope for clean Undo/Retry.
func (s *Store) DeleteLastStreamTurn(ctx context.Context, sessionID, projectID string) (int, error) {
	if strings.TrimSpace(sessionID) == "" {
		sessionID = "default"
	}
	rows, err := s.query(ctx, `
		SELECT id, kind FROM events
		WHERE session_id = ? AND project_id = ? AND kind IN (?, ?)
		ORDER BY created_at DESC, id DESC LIMIT 2
	`, sessionID, projectID, string(EventUserMsg), string(EventAssistantMsg))
	if err != nil {
		return 0, err
	}
	type pair struct {
		id   string
		kind EventKind
	}
	var recent []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.id, &p.kind); err != nil {
			_ = rows.Close()
			return 0, err
		}
		recent = append(recent, p)
	}
	_ = rows.Close()
	if len(recent) == 0 {
		return 0, nil
	}
	var toDelete []string
	if recent[0].kind == EventAssistantMsg {
		toDelete = append(toDelete, recent[0].id)
		if len(recent) > 1 && recent[1].kind == EventUserMsg {
			toDelete = append(toDelete, recent[1].id)
		}
	} else {
		toDelete = append(toDelete, recent[0].id)
	}
	removed := 0
	for _, id := range toDelete {
		if _, err := s.exec(ctx, `DELETE FROM events WHERE id = ?`, id); err == nil {
			removed++
		}
	}
	return removed, nil
}
