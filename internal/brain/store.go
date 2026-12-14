package brain

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// Driver identifies the underlying SQL engine.
type Driver string

const (
	DriverSQLite   Driver = "sqlite"
	DriverPostgres Driver = "postgres"
)

// Store manages durable Pantheon state on SQLite or PostgreSQL.
type Store struct {
	db          *sql.DB
	driver      Driver
	artifactDir string
	hasPgVector bool
}

// OpenStore initializes the dual-driver store and applies embedded migrations.
func OpenStore(ctx context.Context, driver Driver, dsn string, artifactDir string) (*Store, error) {
	if artifactDir == "" {
		artifactDir = filepath.Join(os.TempDir(), "pantheon-artifacts")
	}
	if err := os.MkdirAll(artifactDir, 0o750); err != nil {
		return nil, fmt.Errorf("create artifact dir: %w", err)
	}
	// Ensure artifact files remain group-readable (0640) so backup movers using supplementalGroups can snapshot them.
	if entries, err := os.ReadDir(artifactDir); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				_ = os.Chmod(filepath.Join(artifactDir, ent.Name()), 0o640)
			}
		}
	}

	var (
		db  *sql.DB
		err error
	)
	switch driver {
	case DriverSQLite:
		if dsn == "" {
			dsn = "file:pantheon.db?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
		} else if !strings.Contains(dsn, "?") && !strings.HasPrefix(dsn, ":memory:") {
			if dir := filepath.Dir(dsn); dir != "" && dir != "." {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return nil, fmt.Errorf("create sqlite dir: %w", err)
				}
			}
			dsn = fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)", dsn)
		}
		db, err = sql.Open("sqlite", dsn)
		if err != nil {
			return nil, fmt.Errorf("open sqlite: %w", err)
		}
		db.SetMaxOpenConns(1)
	case DriverPostgres:
		if dsn == "" {
			return nil, fmt.Errorf("postgres dsn is required")
		}
		db, err = sql.Open("pgx", dsn)
		if err != nil {
			return nil, fmt.Errorf("open postgres: %w", err)
		}
		db.SetMaxOpenConns(10)
		db.SetMaxIdleConns(5)
	default:
		return nil, fmt.Errorf("unsupported database driver: %q", driver)
	}

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping %s: %w", driver, err)
	}

	s := &Store{
		db:          db,
		driver:      driver,
		artifactDir: artifactDir,
	}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate %s: %w", driver, err)
	}
	return s, nil
}

// Close closes the underlying database pool.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Driver returns the active database driver.
func (s *Store) Driver() Driver { return s.driver }

// Ping verifies database connectivity.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// rebind converts ? placeholders to $1, $2... on Postgres.
func (s *Store) rebind(query string) string {
	if s.driver != DriverPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	idx := 1
	for i := 0; i < len(query); i++ {
		if query[i] == '?' {
			b.WriteString(fmt.Sprintf("$%d", idx))
			idx++
		} else {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

func (s *Store) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, s.rebind(query), args...)
}

func (s *Store) queryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, s.rebind(query), args...)
}

func (s *Store) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, s.rebind(query), args...)
}

func (s *Store) migrate(ctx context.Context) error {
	if s.driver == DriverPostgres {
		if _, err := s.db.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector`); err == nil {
			s.hasPgVector = true
		}
	}

	stmts := []string{
		`CREATE TABLE IF NOT EXISTS projects (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			stage TEXT NOT NULL DEFAULT 'spark',
			repo_url TEXT NOT NULL DEFAULT '',
			default_branch TEXT NOT NULL DEFAULT 'main',
			manifest_json TEXT NOT NULL DEFAULT '{}',
			wake_condition TEXT NOT NULL DEFAULT '',
			last_touched_at TIMESTAMP NOT NULL,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS tasks (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
			title TEXT NOT NULL,
			brief TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL DEFAULT 'work',
			status TEXT NOT NULL DEFAULT 'ready',
			priority INTEGER NOT NULL DEFAULT 50,
			claimed_by_run_id TEXT NOT NULL DEFAULT '',
			restate_awakeable_id TEXT NOT NULL DEFAULT '',
			card_json TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_project_status ON tasks(project_id, status)`,
		`CREATE TABLE IF NOT EXISTS task_edges (
			task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
			depends_on_task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
			PRIMARY KEY (task_id, depends_on_task_id)
		)`,
		`CREATE TABLE IF NOT EXISTS events (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			parent_event_id TEXT NOT NULL DEFAULT '',
			project_id TEXT NOT NULL DEFAULT '',
			run_id TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL,
			payload_json TEXT NOT NULL,
			compiled BOOLEAN NOT NULL DEFAULT FALSE,
			created_at TIMESTAMP NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_events_session_created ON events(session_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_events_project_compiled ON events(project_id, compiled)`,
		`CREATE TABLE IF NOT EXISTS claims (
			id TEXT PRIMARY KEY,
			scope TEXT NOT NULL,
			layer TEXT NOT NULL,
			statement TEXT NOT NULL,
			provenance_json TEXT NOT NULL DEFAULT '{}',
			status TEXT NOT NULL DEFAULT 'active',
			superseded_by TEXT NOT NULL DEFAULT '',
			confidence DOUBLE PRECISION NOT NULL DEFAULT 0.8,
			verify_cmd TEXT NOT NULL DEFAULT '',
			expires_at TIMESTAMP NULL,
			embedding BYTEA NULL,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_claims_scope_status ON claims(scope, status)`,
		`CREATE TABLE IF NOT EXISTS compiled_contexts (
			scope TEXT PRIMARY KEY,
			version INTEGER NOT NULL DEFAULT 1,
			packet_markdown TEXT NOT NULL,
			token_count INTEGER NOT NULL DEFAULT 0,
			last_event_id TEXT NOT NULL DEFAULT '',
			compiled_at TIMESTAMP NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS runs (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL DEFAULT '',
			project_id TEXT NOT NULL,
			restate_invocation_id TEXT NOT NULL DEFAULT '',
			engine TEXT NOT NULL DEFAULT 'api',
			tank_id TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			worker_driver TEXT NOT NULL DEFAULT 'k8s-job',
			status TEXT NOT NULL DEFAULT 'queued',
			steps INTEGER NOT NULL DEFAULT 0,
			input_tokens INTEGER NOT NULL DEFAULT 0,
			cached_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
			budget_json TEXT NOT NULL DEFAULT '{}',
			verdict_json TEXT NOT NULL DEFAULT '',
			started_at TIMESTAMP NOT NULL,
			finished_at TIMESTAMP NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_runs_project_started ON runs(project_id, started_at)`,
		`CREATE TABLE IF NOT EXISTS artifacts (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL DEFAULT '',
			run_id TEXT NOT NULL DEFAULT '',
			filename TEXT NOT NULL DEFAULT '',
			mime_type TEXT NOT NULL DEFAULT 'text/plain',
			size_bytes BIGINT NOT NULL DEFAULT 0,
			sha256 TEXT NOT NULL DEFAULT '',
			storage_path TEXT NOT NULL,
			created_at TIMESTAMP NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS recipes (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL UNIQUE,
			scope TEXT NOT NULL DEFAULT 'global',
			description TEXT NOT NULL DEFAULT '',
			typescript_sig TEXT NOT NULL DEFAULT '',
			code_js TEXT NOT NULL,
			success_count INTEGER NOT NULL DEFAULT 0,
			approved BOOLEAN NOT NULL DEFAULT FALSE,
			created_at TIMESTAMP NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS tanks (
			id TEXT PRIMARY KEY,
			logical_model TEXT NOT NULL,
			engine_adapter TEXT NOT NULL,
			endpoint TEXT NOT NULL DEFAULT '',
			provider_secret_ref TEXT NOT NULL DEFAULT '',
			cost_tier TEXT NOT NULL DEFAULT 'metered',
			window_type TEXT NOT NULL DEFAULT 'unlimited',
			remaining_pct DOUBLE PRECISION NOT NULL DEFAULT 100.0,
			reset_at TIMESTAMP NULL,
			priority INTEGER NOT NULL DEFAULT 100,
			enabled BOOLEAN NOT NULL DEFAULT TRUE
		)`,
		`CREATE TABLE IF NOT EXISTS evaluations (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL DEFAULT '',
			project_id TEXT NOT NULL,
			category TEXT NOT NULL DEFAULT 'general',
			champion_run_id TEXT NOT NULL,
			challenger_run_id TEXT NOT NULL,
			champion_sensors_ok BOOLEAN NOT NULL DEFAULT FALSE,
			challenger_sensors_ok BOOLEAN NOT NULL DEFAULT FALSE,
			human_winner TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMP NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS tank_usage (
			logical_model TEXT PRIMARY KEY,
			requests BIGINT NOT NULL DEFAULT 0,
			input_tokens BIGINT NOT NULL DEFAULT 0,
			cached_tokens BIGINT NOT NULL DEFAULT 0,
			output_tokens BIGINT NOT NULL DEFAULT 0,
			cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
			updated_at TIMESTAMP NOT NULL
		)`,
	}

	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec migration: %w\nSQL: %s", err, stmt)
		}
	}

	s.ensureArtifactColumns(ctx)
	if err := s.ensureV09Schema(ctx); err != nil {
		return err
	}
	if err := s.ensureV10Schema(ctx); err != nil {
		return err
	}

	if s.driver == DriverPostgres {
		_, _ = s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_claims_fts ON claims USING GIN (to_tsvector('english', statement))`)
		_, _ = s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_recipes_fts ON recipes USING GIN (to_tsvector('english', name || ' ' || description))`)
	}
	return nil
}

// --- Projects ---

func (s *Store) UpsertProject(ctx context.Context, p *Project) error {
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = now
	}
	if p.LastTouchedAt.IsZero() {
		p.LastTouchedAt = now
	}
	if p.Stage == "" {
		p.Stage = StageSpark
	}
	if p.DefaultBranch == "" {
		p.DefaultBranch = "main"
	}
	manifestBytes, err := json.Marshal(p.Manifest)
	if err != nil {
		return err
	}
	resumeJSON := ""
	if p.Resume != nil {
		if b, rerr := json.Marshal(p.Resume); rerr == nil {
			resumeJSON = string(b)
		}
	}
	_, err = s.exec(ctx, `
		INSERT INTO projects (id, name, stage, repo_url, default_branch, manifest_json, resume_json, wake_condition, last_touched_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			stage = excluded.stage,
			repo_url = excluded.repo_url,
			default_branch = excluded.default_branch,
			manifest_json = excluded.manifest_json,
			resume_json = CASE WHEN excluded.resume_json != '' THEN excluded.resume_json ELSE projects.resume_json END,
			wake_condition = excluded.wake_condition,
			last_touched_at = excluded.last_touched_at,
			updated_at = excluded.updated_at
	`, p.ID, p.Name, string(p.Stage), p.RepoURL, p.DefaultBranch, string(manifestBytes), resumeJSON, p.WakeCondition, p.LastTouchedAt, p.CreatedAt, p.UpdatedAt)
	return err
}

func (s *Store) GetProject(ctx context.Context, id string) (*Project, error) {
	row := s.queryRow(ctx, `
		SELECT id, name, stage, repo_url, default_branch, manifest_json, resume_json, wake_condition, last_touched_at, created_at, updated_at
		FROM projects WHERE id = ?`, id)
	var p Project
	var stage, manifestJSON, resumeJSON string
	if err := row.Scan(&p.ID, &p.Name, &stage, &p.RepoURL, &p.DefaultBranch, &manifestJSON, &resumeJSON, &p.WakeCondition, &p.LastTouchedAt, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return nil, err
	}
	p.Stage = ProjectStage(stage)
	if manifestJSON != "" {
		_ = json.Unmarshal([]byte(manifestJSON), &p.Manifest)
	}
	if resumeJSON != "" {
		var r ProjectResume
		if err := json.Unmarshal([]byte(resumeJSON), &r); err == nil {
			p.Resume = &r
		}
	}
	return &p, nil
}

func (s *Store) ListProjects(ctx context.Context) ([]Project, error) {
	rows, err := s.query(ctx, `
		SELECT id, name, stage, repo_url, default_branch, manifest_json, resume_json, wake_condition, last_touched_at, created_at, updated_at
		FROM projects ORDER BY last_touched_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Project
	for rows.Next() {
		var p Project
		var stage, manifestJSON, resumeJSON string
		if err := rows.Scan(&p.ID, &p.Name, &stage, &p.RepoURL, &p.DefaultBranch, &manifestJSON, &resumeJSON, &p.WakeCondition, &p.LastTouchedAt, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.Stage = ProjectStage(stage)
		if manifestJSON != "" {
			_ = json.Unmarshal([]byte(manifestJSON), &p.Manifest)
		}
		if resumeJSON != "" {
			var r ProjectResume
			if err := json.Unmarshal([]byte(resumeJSON), &r); err == nil {
				p.Resume = &r
			}
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) TouchProject(ctx context.Context, id string) error {
	now := time.Now().UTC()
	_, err := s.exec(ctx, `UPDATE projects SET last_touched_at = ?, updated_at = ? WHERE id = ?`, now, now, id)
	return err
}

func (s *Store) UpdateProjectStage(ctx context.Context, id string, stage ProjectStage, wakeCondition string) error {
	if !ValidStage(stage) {
		return fmt.Errorf("invalid project stage: %q", stage)
	}
	now := time.Now().UTC()
	_, err := s.exec(ctx, `UPDATE projects SET stage = ?, wake_condition = ?, last_touched_at = ?, updated_at = ? WHERE id = ?`,
		string(stage), wakeCondition, now, now, id)
	return err
}

// --- Tasks & Task Edges ---

func (s *Store) CreateTask(ctx context.Context, t *Task) error {
	now := time.Now().UTC()
	if t.ID == "" {
		t.ID = NewID()
	}
	if t.Kind == "" {
		t.Kind = TaskKindWork
	}
	if t.Status == "" {
		t.Status = TaskStatusReady
	}
	if t.Priority == 0 {
		t.Priority = 50
	}
	t.CreatedAt = now
	t.UpdatedAt = now
	cardJSON := ""
	if t.Card != nil {
		b, err := json.Marshal(t.Card)
		if err != nil {
			return err
		}
		cardJSON = string(b)
	}
	_, err := s.exec(ctx, `
		INSERT INTO tasks (id, project_id, title, brief, kind, status, priority, claimed_by_run_id, restate_awakeable_id, card_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, t.ID, t.ProjectID, t.Title, t.Brief, string(t.Kind), string(t.Status), t.Priority, t.ClaimedByRunID, t.RestateAwakeableID, cardJSON, t.CreatedAt, t.UpdatedAt)
	if err != nil {
		return err
	}
	for _, dep := range t.DependsOn {
		if _, err := s.exec(ctx, `INSERT INTO task_edges (task_id, depends_on_task_id) VALUES (?, ?) ON CONFLICT DO NOTHING`, t.ID, dep); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) UpdateTask(ctx context.Context, t *Task) error {
	t.UpdatedAt = time.Now().UTC()
	cardJSON := ""
	if t.Card != nil {
		b, err := json.Marshal(t.Card)
		if err != nil {
			return err
		}
		cardJSON = string(b)
	}
	_, err := s.exec(ctx, `
		UPDATE tasks SET title = ?, brief = ?, kind = ?, status = ?, priority = ?, claimed_by_run_id = ?, restate_awakeable_id = ?, card_json = ?, updated_at = ?
		WHERE id = ?
	`, t.Title, t.Brief, string(t.Kind), string(t.Status), t.Priority, t.ClaimedByRunID, t.RestateAwakeableID, cardJSON, t.UpdatedAt, t.ID)
	return err
}

func (s *Store) GetTask(ctx context.Context, id string) (*Task, error) {
	row := s.queryRow(ctx, `
		SELECT id, project_id, title, brief, kind, status, priority, claimed_by_run_id, restate_awakeable_id, card_json, created_at, updated_at
		FROM tasks WHERE id = ?`, id)
	t, err := scanTask(row)
	if err != nil {
		return nil, err
	}
	deps, err := s.getTaskDeps(ctx, t.ID)
	if err == nil {
		t.DependsOn = deps
	}
	return t, nil
}

func (s *Store) ListTasks(ctx context.Context, projectID string, status TaskStatus) ([]Task, error) {
	q := `SELECT id, project_id, title, brief, kind, status, priority, claimed_by_run_id, restate_awakeable_id, card_json, created_at, updated_at FROM tasks WHERE 1=1`
	var args []any
	if projectID != "" {
		q += ` AND project_id = ?`
		args = append(args, projectID)
	}
	if status != "" {
		q += ` AND status = ?`
		args = append(args, string(status))
	}
	q += ` ORDER BY priority ASC, created_at DESC`
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if deps, err := s.getTaskDeps(ctx, out[i].ID); err == nil {
			out[i].DependsOn = deps
		}
	}
	return out, nil
}

// ListReadyTasks returns tasks whose status is ready and whose dependencies are all done.
func (s *Store) ListReadyTasks(ctx context.Context, projectID string) ([]Task, error) {
	q := `
		SELECT t.id, t.project_id, t.title, t.brief, t.kind, t.status, t.priority, t.claimed_by_run_id, t.restate_awakeable_id, t.card_json, t.created_at, t.updated_at
		FROM tasks t
		WHERE t.status = 'ready'
		  AND NOT EXISTS (
			SELECT 1 FROM task_edges e
			JOIN tasks d ON d.id = e.depends_on_task_id
			WHERE e.task_id = t.id AND d.status <> 'done'
		  )`
	var args []any
	if projectID != "" {
		q += ` AND t.project_id = ?`
		args = append(args, projectID)
	}
	q += ` ORDER BY t.priority ASC, t.created_at ASC`
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// ListInboxTasks returns all human-facing Inbox cards (waiting_human or cards with options).
func (s *Store) ListInboxTasks(ctx context.Context, includeResolved bool) ([]Task, error) {
	q := `SELECT id, project_id, title, brief, kind, status, priority, claimed_by_run_id, restate_awakeable_id, card_json, created_at, updated_at FROM tasks WHERE card_json <> ''`
	if !includeResolved {
		q += ` AND status = 'waiting_human'`
	}
	q += ` ORDER BY priority ASC, created_at DESC`
	rows, err := s.query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

func (s *Store) getTaskDeps(ctx context.Context, taskID string) ([]string, error) {
	rows, err := s.query(ctx, `SELECT depends_on_task_id FROM task_edges WHERE task_id = ?`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var deps []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		deps = append(deps, d)
	}
	return deps, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTask(r rowScanner) (*Task, error) {
	var t Task
	var kind, status, cardJSON string
	if err := r.Scan(&t.ID, &t.ProjectID, &t.Title, &t.Brief, &kind, &status, &t.Priority, &t.ClaimedByRunID, &t.RestateAwakeableID, &cardJSON, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return nil, err
	}
	t.Kind = TaskKind(kind)
	t.Status = TaskStatus(status)
	if cardJSON != "" {
		var c InboxCard
		if err := json.Unmarshal([]byte(cardJSON), &c); err == nil {
			t.Card = &c
		}
	}
	return &t, nil
}

// --- Events (Append-Only WAL) ---

func (s *Store) AppendEvent(ctx context.Context, ev *Event) error {
	if ev.ID == "" {
		ev.ID = NewID()
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	if len(ev.Payload) == 0 {
		ev.Payload = json.RawMessage(`{}`)
	}
	_, err := s.exec(ctx, `
		INSERT INTO events (id, session_id, parent_event_id, project_id, run_id, kind, payload_json, compiled, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, ev.ID, ev.SessionID, ev.ParentEventID, ev.ProjectID, ev.RunID, string(ev.Kind), string(ev.Payload), ev.Compiled, ev.CreatedAt)
	return err
}

func (s *Store) ListEvents(ctx context.Context, sessionID, projectID string, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 50
	}
	q := `SELECT id, session_id, parent_event_id, project_id, run_id, kind, payload_json, compiled, created_at FROM events WHERE 1=1`
	var args []any
	if sessionID != "" {
		q += ` AND session_id = ?`
		args = append(args, sessionID)
	}
	if projectID != "" {
		q += ` AND project_id = ?`
		args = append(args, projectID)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var ev Event
		var kind, payload string
		if err := rows.Scan(&ev.ID, &ev.SessionID, &ev.ParentEventID, &ev.ProjectID, &ev.RunID, &kind, &payload, &ev.Compiled, &ev.CreatedAt); err != nil {
			return nil, err
		}
		ev.Kind = EventKind(kind)
		ev.Payload = json.RawMessage(payload)
		out = append(out, ev)
	}
	// Reverse to chronological order.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

func (s *Store) ListUncompiledEvents(ctx context.Context, projectID string, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT id, session_id, parent_event_id, project_id, run_id, kind, payload_json, compiled, created_at FROM events WHERE compiled = FALSE`
	var args []any
	if projectID != "" {
		q += ` AND project_id = ?`
		args = append(args, projectID)
	}
	q += ` ORDER BY created_at ASC LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var ev Event
		var kind, payload string
		if err := rows.Scan(&ev.ID, &ev.SessionID, &ev.ParentEventID, &ev.ProjectID, &ev.RunID, &kind, &payload, &ev.Compiled, &ev.CreatedAt); err != nil {
			return nil, err
		}
		ev.Kind = EventKind(kind)
		ev.Payload = json.RawMessage(payload)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) MarkEventsCompiled(ctx context.Context, ids []string) error {
	for _, id := range ids {
		if _, err := s.exec(ctx, `UPDATE events SET compiled = TRUE WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

// --- Claims ---

func encodeVector(v []float32) []byte {
	if len(v) == 0 {
		return nil
	}
	b := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(f))
	}
	return b
}

func decodeVector(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		fa, fb := float64(a[i]), float64(b[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

func (s *Store) CreateClaim(ctx context.Context, c *Claim) error {
	now := time.Now().UTC()
	if c.ID == "" {
		c.ID = NewID()
	}
	if c.Scope == "" {
		c.Scope = "global"
	}
	if c.Layer == "" {
		c.Layer = LayerWorldFact
	}
	if c.Status == "" {
		c.Status = ClaimActive
	}
	if c.Confidence <= 0 {
		c.Confidence = 0.8
	}
	if len(c.Statement) > 500 {
		c.Statement = c.Statement[:500]
	}
	c.CreatedAt = now
	c.UpdatedAt = now
	prov, err := json.Marshal(c.Provenance)
	if err != nil {
		return err
	}
	_, err = s.exec(ctx, `
		INSERT INTO claims (id, scope, layer, statement, provenance_json, status, superseded_by, confidence, verify_cmd, expires_at, embedding, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, c.ID, c.Scope, string(c.Layer), c.Statement, string(prov), string(c.Status), c.SupersededBy, c.Confidence, c.VerifyCmd, c.ExpiresAt, encodeVector(c.Embedding), c.CreatedAt, c.UpdatedAt)
	return err
}

func (s *Store) ListClaims(ctx context.Context, scope string, activeOnly bool) ([]Claim, error) {
	q := `SELECT id, scope, layer, statement, provenance_json, status, superseded_by, confidence, verify_cmd, expires_at, embedding, created_at, updated_at FROM claims WHERE 1=1`
	var args []any
	if scope != "" {
		q += ` AND scope = ?`
		args = append(args, scope)
	}
	if activeOnly {
		q += ` AND status = 'active'`
	}
	q += ` ORDER BY confidence DESC, updated_at DESC`
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Claim
	for rows.Next() {
		var c Claim
		var layer, prov, status string
		var emb []byte
		if err := rows.Scan(&c.ID, &c.Scope, &layer, &c.Statement, &prov, &status, &c.SupersededBy, &c.Confidence, &c.VerifyCmd, &c.ExpiresAt, &emb, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		c.Layer = ClaimLayer(layer)
		c.Status = ClaimStatus(status)
		_ = json.Unmarshal([]byte(prov), &c.Provenance)
		c.Embedding = decodeVector(emb)
		out = append(out, c)
	}
	return out, rows.Err()
}

// SearchClaims scores active claims by lexical overlap and cosine vector similarity.
func (s *Store) SearchClaims(ctx context.Context, scope, query string, queryVec []float32, limit int) ([]Claim, error) {
	if limit <= 0 {
		limit = 10
	}
	claims, err := s.ListClaims(ctx, scope, true)
	if err != nil {
		return nil, err
	}
	tokens := tokenize(query)
	for i := range claims {
		lex := lexicalOverlap(tokens, claims[i].Statement)
		vec := cosineSimilarity(queryVec, claims[i].Embedding)
		claims[i].Score = 0.5*lex + 0.5*vec + 0.1*claims[i].Confidence
	}
	sort.Slice(claims, func(i, j int) bool { return claims[i].Score > claims[j].Score })
	if len(claims) > limit {
		claims = claims[:limit]
	}
	return claims, nil
}

func tokenize(s string) []string {
	fields := strings.Fields(strings.ToLower(s))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		f = strings.Trim(f, ".,:;!?()[]{}\"'`")
		if len(f) >= 2 {
			out = append(out, f)
		}
	}
	return out
}

func lexicalOverlap(tokens []string, text string) float64 {
	if len(tokens) == 0 {
		return 0
	}
	lower := strings.ToLower(text)
	hits := 0
	for _, tok := range tokens {
		if strings.Contains(lower, tok) {
			hits++
		}
	}
	return float64(hits) / float64(len(tokens))
}

// --- Compiled Contexts ---

func (s *Store) UpsertCompiledContext(ctx context.Context, cc *CompiledContext) error {
	if cc.CompiledAt.IsZero() {
		cc.CompiledAt = time.Now().UTC()
	}
	_, err := s.exec(ctx, `
		INSERT INTO compiled_contexts (scope, version, packet_markdown, token_count, last_event_id, compiled_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope) DO UPDATE SET
			version = excluded.version,
			packet_markdown = excluded.packet_markdown,
			token_count = excluded.token_count,
			last_event_id = excluded.last_event_id,
			compiled_at = excluded.compiled_at
	`, cc.Scope, cc.Version, cc.PacketMarkdown, cc.TokenCount, cc.LastEventID, cc.CompiledAt)
	return err
}

func (s *Store) GetCompiledContext(ctx context.Context, scope string) (*CompiledContext, error) {
	row := s.queryRow(ctx, `
		SELECT scope, version, packet_markdown, token_count, last_event_id, compiled_at
		FROM compiled_contexts WHERE scope = ?`, scope)
	var cc CompiledContext
	if err := row.Scan(&cc.Scope, &cc.Version, &cc.PacketMarkdown, &cc.TokenCount, &cc.LastEventID, &cc.CompiledAt); err != nil {
		return nil, err
	}
	return &cc, nil
}

// --- Runs ---

func (s *Store) UpsertRun(ctx context.Context, r *Run) error {
	if r.ID == "" {
		r.ID = NewID()
	}
	if r.StartedAt.IsZero() {
		r.StartedAt = time.Now().UTC()
	}
	budgetJSON, _ := json.Marshal(r.Budget)
	verdictJSON := ""
	if r.Verdict != nil {
		b, _ := json.Marshal(r.Verdict)
		verdictJSON = string(b)
	}
	_, err := s.exec(ctx, `
		INSERT INTO runs (id, task_id, project_id, restate_invocation_id, engine, tank_id, role, model, route_reason, worker_driver, status, steps, input_tokens, cached_tokens, output_tokens, cost_usd, budget_json, verdict_json, started_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			restate_invocation_id = excluded.restate_invocation_id,
			role = CASE WHEN excluded.role != '' THEN excluded.role ELSE runs.role END,
			model = CASE WHEN excluded.model != '' THEN excluded.model ELSE runs.model END,
			route_reason = CASE WHEN excluded.route_reason != '' THEN excluded.route_reason ELSE runs.route_reason END,
			status = excluded.status,
			steps = excluded.steps,
			input_tokens = excluded.input_tokens,
			cached_tokens = excluded.cached_tokens,
			output_tokens = excluded.output_tokens,
			cost_usd = excluded.cost_usd,
			verdict_json = excluded.verdict_json,
			finished_at = excluded.finished_at
	`, r.ID, r.TaskID, r.ProjectID, r.RestateInvocationID, r.Engine, r.TankID, r.Role, r.Model, r.RouteReason, r.WorkerDriver, r.Status, r.Steps, r.InputTokens, r.CachedTokens, r.OutputTokens, r.CostUSD, string(budgetJSON), verdictJSON, r.StartedAt, r.FinishedAt)
	return err
}

func (s *Store) GetRun(ctx context.Context, id string) (*Run, error) {
	row := s.queryRow(ctx, `
		SELECT id, task_id, project_id, restate_invocation_id, engine, tank_id, role, model, route_reason, worker_driver, status, steps, input_tokens, cached_tokens, output_tokens, cost_usd, budget_json, verdict_json, started_at, finished_at
		FROM runs WHERE id = ?`, id)
	return scanRun(row)
}

func (s *Store) ListRuns(ctx context.Context, projectID string, limit int) ([]Run, error) {
	if limit <= 0 {
		limit = 30
	}
	q := `SELECT id, task_id, project_id, restate_invocation_id, engine, tank_id, role, model, route_reason, worker_driver, status, steps, input_tokens, cached_tokens, output_tokens, cost_usd, budget_json, verdict_json, started_at, finished_at FROM runs WHERE 1=1`
	var args []any
	if projectID != "" {
		q += ` AND project_id = ?`
		args = append(args, projectID)
	}
	q += ` ORDER BY started_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func scanRun(r rowScanner) (*Run, error) {
	var run Run
	var budgetJSON, verdictJSON string
	if err := r.Scan(&run.ID, &run.TaskID, &run.ProjectID, &run.RestateInvocationID, &run.Engine, &run.TankID, &run.Role, &run.Model, &run.RouteReason, &run.WorkerDriver, &run.Status, &run.Steps, &run.InputTokens, &run.CachedTokens, &run.OutputTokens, &run.CostUSD, &budgetJSON, &verdictJSON, &run.StartedAt, &run.FinishedAt); err != nil {
		return nil, err
	}
	if budgetJSON != "" {
		_ = json.Unmarshal([]byte(budgetJSON), &run.Budget)
	}
	if verdictJSON != "" {
		var v RunVerdict
		if err := json.Unmarshal([]byte(verdictJSON), &v); err == nil {
			run.Verdict = &v
		}
	}
	return &run, nil
}

// --- Artifacts ---

func (s *Store) ensureArtifactColumns(ctx context.Context) {
	// Idempotent migration for existing databases created prior to v0.8.0.
	_, _ = s.db.ExecContext(ctx, `ALTER TABLE artifacts ADD COLUMN project_id TEXT NOT NULL DEFAULT ''`)
	_, _ = s.db.ExecContext(ctx, `ALTER TABLE artifacts ADD COLUMN filename TEXT NOT NULL DEFAULT ''`)
}

func decorateArtifact(a *Artifact) {
	if a == nil {
		return
	}
	if a.ContentType == "" {
		a.ContentType = a.MimeType
	}
	rawID := strings.TrimPrefix(a.ID, "artifact://")
	if rawID != "" {
		a.DownloadURL = "/api/v1/artifacts/" + rawID + "/download"
	}
	if a.Filename == "" && rawID != "" {
		a.Filename = defaultFilenameForMime(rawID, a.MimeType)
	}
}

func defaultFilenameForMime(rawID, mimeType string) string {
	ext := ".bin"
	switch {
	case strings.Contains(mimeType, "json"):
		ext = ".json"
	case strings.Contains(mimeType, "markdown"):
		ext = ".md"
	case strings.Contains(mimeType, "csv"):
		ext = ".csv"
	case strings.Contains(mimeType, "html"):
		ext = ".html"
	case strings.Contains(mimeType, "png"):
		ext = ".png"
	case strings.Contains(mimeType, "jpeg"), strings.Contains(mimeType, "jpg"):
		ext = ".jpg"
	case strings.Contains(mimeType, "webp"):
		ext = ".webp"
	case strings.Contains(mimeType, "pdf"):
		ext = ".pdf"
	case strings.HasPrefix(mimeType, "text/"):
		ext = ".txt"
	}
	return "artifact-" + rawID + ext
}

func sanitizeArtifactFilename(name string) string {
	name = strings.TrimSpace(name)
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	if name == "." || name == "/" || name == ".." || name == "" {
		return ""
	}
	return strings.Map(func(r rune) rune {
		if r < 32 || r == '"' || r == '\r' || r == '\n' {
			return '_'
		}
		return r
	}, name)
}

func (s *Store) SaveArtifact(ctx context.Context, runID, mimeType string, data []byte) (*Artifact, error) {
	return s.SaveFileArtifact(ctx, "", runID, "", mimeType, data)
}

func (s *Store) SaveFileArtifact(ctx context.Context, projectID, runID, filename, mimeType string, data []byte) (*Artifact, error) {
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	rawID := NewID()
	uri := "artifact://" + rawID
	cleanName := sanitizeArtifactFilename(filename)
	if cleanName == "" {
		cleanName = defaultFilenameForMime(rawID, mimeType)
	}
	path := filepath.Join(s.artifactDir, rawID)
	if err := os.WriteFile(path, data, 0o640); err != nil {
		return nil, fmt.Errorf("write artifact file: %w", err)
	}
	a := &Artifact{
		ID:          uri,
		ProjectID:   strings.TrimSpace(projectID),
		RunID:       strings.TrimSpace(runID),
		Filename:    cleanName,
		MimeType:    mimeType,
		ContentType: mimeType,
		SizeBytes:   int64(len(data)),
		SHA256:      sha256Hex(data),
		DownloadURL: "/api/v1/artifacts/" + rawID + "/download",
		StoragePath: path,
		CreatedAt:   time.Now().UTC(),
	}
	_, err := s.exec(ctx, `
		INSERT INTO artifacts (id, project_id, run_id, filename, mime_type, size_bytes, sha256, storage_path, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, a.ID, a.ProjectID, a.RunID, a.Filename, a.MimeType, a.SizeBytes, a.SHA256, a.StoragePath, a.CreatedAt)
	if err != nil {
		return nil, err
	}
	return a, nil
}

func (s *Store) GetArtifactMeta(ctx context.Context, id string) (*Artifact, error) {
	if !strings.HasPrefix(id, "artifact://") {
		id = "artifact://" + id
	}
	row := s.queryRow(ctx, `SELECT id, project_id, run_id, filename, mime_type, size_bytes, sha256, storage_path, created_at FROM artifacts WHERE id = ?`, id)
	var a Artifact
	if err := row.Scan(&a.ID, &a.ProjectID, &a.RunID, &a.Filename, &a.MimeType, &a.SizeBytes, &a.SHA256, &a.StoragePath, &a.CreatedAt); err != nil {
		return nil, err
	}
	decorateArtifact(&a)
	return &a, nil
}

func (s *Store) ListArtifacts(ctx context.Context, projectID string, limit int) ([]Artifact, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT id, project_id, run_id, filename, mime_type, size_bytes, sha256, storage_path, created_at FROM artifacts`
	var args []any
	if strings.TrimSpace(projectID) != "" {
		q += ` WHERE project_id = ?`
		args = append(args, strings.TrimSpace(projectID))
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Artifact
	for rows.Next() {
		var a Artifact
		if err := rows.Scan(&a.ID, &a.ProjectID, &a.RunID, &a.Filename, &a.MimeType, &a.SizeBytes, &a.SHA256, &a.StoragePath, &a.CreatedAt); err != nil {
			return nil, err
		}
		decorateArtifact(&a)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) ReadArtifact(ctx context.Context, id string, offset, limit int) (*Artifact, []byte, error) {
	a, err := s.GetArtifactMeta(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(a.StoragePath)
	if err != nil {
		return nil, nil, err
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(data) {
		return a, []byte{}, nil
	}
	end := len(data)
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	return a, data[offset:end], nil
}

// --- Recipes ---

func (s *Store) UpsertRecipe(ctx context.Context, r *Recipe) error {
	now := time.Now().UTC()
	if r.ID == "" {
		r.ID = NewID()
	}
	if r.Scope == "" {
		r.Scope = "global"
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	r.UpdatedAt = now
	_, err := s.exec(ctx, `
		INSERT INTO recipes (id, name, scope, description, typescript_sig, code_js, success_count, approved, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
			scope = excluded.scope,
			description = excluded.description,
			typescript_sig = excluded.typescript_sig,
			code_js = excluded.code_js,
			success_count = excluded.success_count,
			approved = excluded.approved,
			updated_at = excluded.updated_at
	`, r.ID, r.Name, r.Scope, r.Description, r.TypeScriptSig, r.CodeJS, r.SuccessCount, r.Approved, r.CreatedAt, r.UpdatedAt)
	return err
}

func (s *Store) ListRecipes(ctx context.Context, approvedOnly bool) ([]Recipe, error) {
	q := `SELECT id, name, scope, description, typescript_sig, code_js, success_count, approved, created_at, updated_at FROM recipes`
	if approvedOnly {
		q += ` WHERE approved = TRUE`
	}
	q += ` ORDER BY success_count DESC, name ASC`
	rows, err := s.query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Recipe
	for rows.Next() {
		var r Recipe
		if err := rows.Scan(&r.ID, &r.Name, &r.Scope, &r.Description, &r.TypeScriptSig, &r.CodeJS, &r.SuccessCount, &r.Approved, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- Tanks ---

func (s *Store) UpsertTank(ctx context.Context, t *Tank) error {
	if t.ID == "" {
		t.ID = NewID()
	}
	_, err := s.exec(ctx, `
		INSERT INTO tanks (id, logical_model, engine_adapter, endpoint, provider_secret_ref, cost_tier, window_type, remaining_pct, reset_at, priority, enabled)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			logical_model = excluded.logical_model,
			engine_adapter = excluded.engine_adapter,
			endpoint = excluded.endpoint,
			provider_secret_ref = excluded.provider_secret_ref,
			cost_tier = excluded.cost_tier,
			window_type = excluded.window_type,
			remaining_pct = excluded.remaining_pct,
			reset_at = excluded.reset_at,
			priority = excluded.priority,
			enabled = excluded.enabled
	`, t.ID, t.LogicalModel, t.EngineAdapter, t.Endpoint, t.ProviderSecretRef, t.CostTier, t.WindowType, t.RemainingPct, t.ResetAt, t.Priority, t.Enabled)
	return err
}

func (s *Store) ListTanks(ctx context.Context) ([]Tank, error) {
	rows, err := s.query(ctx, `
		SELECT id, logical_model, engine_adapter, endpoint, provider_secret_ref, cost_tier, window_type, remaining_pct, reset_at, priority, enabled
		FROM tanks ORDER BY priority ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Tank
	for rows.Next() {
		var t Tank
		if err := rows.Scan(&t.ID, &t.LogicalModel, &t.EngineAdapter, &t.Endpoint, &t.ProviderSecretRef, &t.CostTier, &t.WindowType, &t.RemainingPct, &t.ResetAt, &t.Priority, &t.Enabled); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) UpdateClaimStatus(ctx context.Context, id string, status ClaimStatus) error {
	now := time.Now().UTC()
	_, err := s.exec(ctx, `UPDATE claims SET status = ?, updated_at = ? WHERE id = ?`, string(status), now, id)
	return err
}

// UpdateClaimEmbedding replaces the persisted vector embedding for an existing claim.
func (s *Store) UpdateClaimEmbedding(ctx context.Context, id string, vec []float32) error {
	now := time.Now().UTC()
	_, err := s.exec(ctx, `UPDATE claims SET embedding = ?, updated_at = ? WHERE id = ?`, encodeVector(vec), now, id)
	return err
}

// TankUsage tracks persisted token and USD spend per logical model.
type TankUsage struct {
	LogicalModel string    `json:"logical_model"`
	Requests     int64     `json:"requests"`
	InputTokens  int64     `json:"input_tokens"`
	CachedTokens int64     `json:"cached_tokens"`
	OutputTokens int64     `json:"output_tokens"`
	CostUSD      float64   `json:"cost_usd"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// RecordTankUsage persists incremental token and cost accounting per logical model.
func (s *Store) RecordTankUsage(ctx context.Context, model string, inputTok, cachedTok, outputTok int, costUSD float64) error {
	if strings.TrimSpace(model) == "" {
		return nil
	}
	now := time.Now().UTC()
	_, err := s.exec(ctx, `
		INSERT INTO tank_usage (logical_model, requests, input_tokens, cached_tokens, output_tokens, cost_usd, updated_at)
		VALUES (?, 1, ?, ?, ?, ?, ?)
		ON CONFLICT(logical_model) DO UPDATE SET
			requests = tank_usage.requests + 1,
			input_tokens = tank_usage.input_tokens + excluded.input_tokens,
			cached_tokens = tank_usage.cached_tokens + excluded.cached_tokens,
			output_tokens = tank_usage.output_tokens + excluded.output_tokens,
			cost_usd = tank_usage.cost_usd + excluded.cost_usd,
			updated_at = excluded.updated_at
	`, model, inputTok, cachedTok, outputTok, costUSD, now)
	return err
}

// ListTankUsage returns persisted token and cost stats for all models.
func (s *Store) ListTankUsage(ctx context.Context) ([]TankUsage, error) {
	rows, err := s.query(ctx, `SELECT logical_model, requests, input_tokens, cached_tokens, output_tokens, cost_usd, updated_at FROM tank_usage ORDER BY requests DESC, logical_model ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TankUsage
	for rows.Next() {
		var u TankUsage
		if err := rows.Scan(&u.LogicalModel, &u.Requests, &u.InputTokens, &u.CachedTokens, &u.OutputTokens, &u.CostUSD, &u.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) CreateEvaluation(ctx context.Context, e *Evaluation) error {
	if e.ID == "" {
		e.ID = NewID()
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	_, err := s.exec(ctx, `
		INSERT INTO evaluations (id, task_id, project_id, category, champion_run_id, challenger_run_id, champion_sensors_ok, challenger_sensors_ok, human_winner, notes, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, e.ID, e.TaskID, e.ProjectID, e.Category, e.ChampionRunID, e.ChallengerRunID, e.ChampionSensorsOK, e.ChallengerSensorsOK, e.HumanWinner, e.Notes, e.CreatedAt)
	return err
}

func (s *Store) ListEvaluations(ctx context.Context, projectID string) ([]Evaluation, error) {
	q := `SELECT id, task_id, project_id, category, champion_run_id, challenger_run_id, champion_sensors_ok, challenger_sensors_ok, human_winner, notes, created_at FROM evaluations`
	var args []any
	if projectID != "" {
		q += ` WHERE project_id = ?`
		args = append(args, projectID)
	}
	q += ` ORDER BY created_at DESC`
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Evaluation
	for rows.Next() {
		var e Evaluation
		if err := rows.Scan(&e.ID, &e.TaskID, &e.ProjectID, &e.Category, &e.ChampionRunID, &e.ChallengerRunID, &e.ChampionSensorsOK, &e.ChallengerSensorsOK, &e.HumanWinner, &e.Notes, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CancelRun marks an active run as cancelled with a verdict reason.
func (s *Store) CancelRun(ctx context.Context, id, reason string) (*Run, error) {
	run, err := s.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run.Status != "running" && run.Status != "queued" {
		return run, nil
	}
	if strings.TrimSpace(reason) == "" {
		reason = "cancelled by operator"
	}
	now := time.Now().UTC()
	run.Status = "cancelled"
	run.FinishedAt = &now
	if run.Verdict == nil {
		run.Verdict = &RunVerdict{Success: false, Summary: reason, Error: reason}
	}
	if err := s.UpsertRun(ctx, run); err != nil {
		return nil, err
	}
	return run, nil
}

// ReconcileStaleRuns marks runs stuck in running or queued longer than maxAge as timed_out.
func (s *Store) ReconcileStaleRuns(ctx context.Context, maxAge time.Duration) (int64, error) {
	if maxAge <= 0 {
		maxAge = 20 * time.Minute
	}
	cutoff := time.Now().UTC().Add(-maxAge)
	now := time.Now().UTC()
	verdictJSON, _ := json.Marshal(&RunVerdict{
		Success: false,
		Summary: "run timed out during stale run reconciliation",
		Error:   "stale run exceeded maximum wall time",
	})
	res, err := s.exec(ctx, `
		UPDATE runs
		SET status = 'timed_out', finished_at = ?, verdict_json = CASE WHEN verdict_json = '' THEN ? ELSE verdict_json END
		WHERE status IN ('running', 'queued') AND started_at < ?
	`, now, string(verdictJSON), cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteProject removes a project and all associated tasks, runs, events, artifacts, evaluations,
// compiled context packets, and project-scoped claims inside a single transaction.
func (s *Store) DeleteProject(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("project id is required")
	}
	scope := "project:" + id
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete project tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var artifactPaths []string
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT storage_path FROM artifacts WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?)`), id)
	if err == nil {
		for rows.Next() {
			var p string
			if scanErr := rows.Scan(&p); scanErr == nil && p != "" {
				artifactPaths = append(artifactPaths, p)
			}
		}
		_ = rows.Close()
	}

	stmts := []struct {
		q    string
		args []any
	}{
		{`DELETE FROM run_steps WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?) OR project_id = ?`, []any{id, id}},
		{`DELETE FROM run_steers WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?)`, []any{id}},
		{`DELETE FROM model_policies WHERE scope = ?`, []any{scope}},
		{`DELETE FROM artifacts WHERE run_id IN (SELECT id FROM runs WHERE project_id = ?)`, []any{id}},
		{`DELETE FROM evaluations WHERE project_id = ?`, []any{id}},
		{`DELETE FROM events WHERE project_id = ?`, []any{id}},
		{`DELETE FROM runs WHERE project_id = ?`, []any{id}},
		{`DELETE FROM task_edges WHERE task_id IN (SELECT id FROM tasks WHERE project_id = ?) OR depends_on_task_id IN (SELECT id FROM tasks WHERE project_id = ?)`, []any{id, id}},
		{`DELETE FROM tasks WHERE project_id = ?`, []any{id}},
		{`DELETE FROM claims WHERE scope = ?`, []any{scope}},
		{`DELETE FROM compiled_contexts WHERE scope = ? OR scope = 'global'`, []any{scope}},
	}
	for _, st := range stmts {
		if _, err := tx.ExecContext(ctx, s.rebind(st.q), st.args...); err != nil {
			return fmt.Errorf("delete project children: %w", err)
		}
	}

	res, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM projects WHERE id = ?`), id)
	if err != nil {
		return fmt.Errorf("delete project %s: %w", id, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete project tx: %w", err)
	}
	for _, p := range artifactPaths {
		_ = os.Remove(p)
	}
	return nil
}
