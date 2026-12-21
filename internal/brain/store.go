package brain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

type Driver string

const (
	DriverSQLite   Driver = "sqlite"
	DriverPostgres Driver = "postgres"
)

type Store struct {
	db          *sql.DB
	driver      Driver
	artifactDir string
	hasPgVector bool
	searchCaps  SearchCapabilities
	writeMu     sync.Mutex
	notifyMu    sync.RWMutex
	notifier    func(PulseEvent)
}

type rowScanner interface{ Scan(dest ...any) error }
type filterCond struct {
	expr string
	val  any
	ok   bool
}

func scanAll[T any](rows *sql.Rows, err error, scan func(rowScanner) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanOne[T any](row *sql.Row, scan func(rowScanner) (T, error)) (*T, error) {
	v, err := scan(row)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func queryAll[T any](ctx context.Context, s *Store, q string, scan func(rowScanner) (T, error), args ...any) ([]T, error) {
	rows, err := s.query(ctx, q, args...)
	return scanAll(rows, err, scan)
}

func queryFiltered[T any](ctx context.Context, s *Store, base, suffix string, limit int, scan func(rowScanner) (T, error), conds ...filterCond) ([]T, error) {
	q, hasWhere := base, strings.Contains(strings.ToUpper(base), " WHERE ")
	var args []any
	for _, c := range conds {
		if !c.ok {
			continue
		}
		kw := " WHERE "
		if hasWhere {
			kw = " AND "
		}
		q, hasWhere = q+kw+c.expr, true
		if strings.ContainsRune(c.expr, '?') {
			args = append(args, c.val)
		}
	}
	if suffix != "" {
		q += " " + suffix
	}
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	return queryAll(ctx, s, q, scan, args...)
}

func scanString(r rowScanner) (string, error) {
	var s string
	return s, r.Scan(&s)
}

func setDefault[T comparable](dst *T, def T) {
	var zero T
	if *dst == zero {
		*dst = def
	}
}

func defaultStr(val, def string) string {
	if val != "" {
		return val
	}
	return def
}

func marshalJSON(v any) string {
	if v == nil {
		return ""
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func marshalStringSlice(s []string) string {
	if s == nil {
		s = []string{}
	}
	b, _ := json.Marshal(s)
	return string(b)
}

func unmarshalInto(raw string, dst any) {
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), dst)
	}
}

func unmarshalPtr[T any](raw string) *T {
	if raw == "" {
		return nil
	}
	var v T
	if json.Unmarshal([]byte(raw), &v) != nil {
		return nil
	}
	return &v
}

// OpenStore initializes the dual-driver store and applies embedded migrations.
// dsnRewrite lets tests run the same suites on another database. See package testdb.
var dsnRewrite func(driver, dsn string) (string, string)

// SetTestDSNRewrite installs the rewrite. Only tests call it.
func SetTestDSNRewrite(fn func(driver, dsn string) (string, string)) { dsnRewrite = fn }

func OpenStore(ctx context.Context, driver Driver, dsn, artifactDir string) (*Store, error) {
	if dsnRewrite != nil {
		d, newDSN := dsnRewrite(string(driver), dsn)
		driver, dsn = Driver(d), newDSN
	}
	artifactDir = defaultStr(artifactDir, filepath.Join(os.TempDir(), "pantheon-artifacts"))
	if err := os.MkdirAll(artifactDir, 0o750); err != nil {
		return nil, fmt.Errorf("create artifact dir: %w", err)
	}
	if entries, err := os.ReadDir(artifactDir); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				_ = os.Chmod(filepath.Join(artifactDir, ent.Name()), 0o640)
			}
		}
	}
	var db *sql.DB
	var err error
	switch driver {
	case DriverSQLite:
		const pragmas = "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
		if dsn == "" {
			dsn = "file:pantheon.db?" + pragmas
		} else if !strings.Contains(dsn, "?") && !strings.HasPrefix(dsn, ":memory:") {
			if dir := filepath.Dir(dsn); dir != "" && dir != "." {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return nil, fmt.Errorf("create sqlite dir: %w", err)
				}
			}
			dsn = "file:" + dsn + "?" + pragmas
		}
		if db, err = sql.Open("sqlite", dsn); err != nil {
			return nil, fmt.Errorf("open sqlite: %w", err)
		}
		db.SetMaxOpenConns(1)
	case DriverPostgres:
		if dsn == "" {
			return nil, fmt.Errorf("postgres dsn is required")
		}
		if db, err = sql.Open("pgx", dsn); err != nil {
			return nil, fmt.Errorf("open postgres: %w", err)
		}
		db.SetMaxOpenConns(25)
		db.SetMaxIdleConns(10)
		db.SetConnMaxLifetime(30 * time.Minute)
	default:
		return nil, fmt.Errorf("unsupported database driver: %q", driver)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping %s: %w", driver, err)
	}
	s := &Store{db: db, driver: driver, artifactDir: artifactDir}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate %s: %w", driver, err)
	}
	return s, nil
}

func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}
func (s *Store) Driver() Driver                 { return s.driver }
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s *Store) rebind(query string) string {
	if s.driver != DriverPostgres || !strings.ContainsRune(query, '?') {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	for i, idx := 0, 1; i < len(query); i++ {
		if query[i] == '?' {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(idx))
			idx++
		} else {
			b.WriteByte(query[i])
		}
	}
	return b.String()
}

func (s *Store) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, s.rebind(q), args...)
}
func (s *Store) execErr(ctx context.Context, q string, args ...any) error {
	_, err := s.exec(ctx, q, args...)
	return err
}
func (s *Store) queryRow(ctx context.Context, q string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, s.rebind(q), args...)
}
func (s *Store) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, s.rebind(q), args...)
}

func (s *Store) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) migrate(ctx context.Context) error {
	if s.driver == DriverPostgres {
		if _, err := s.db.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector`); err == nil {
			s.hasPgVector = true
		}
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS projects (id TEXT PRIMARY KEY, name TEXT NOT NULL, stage TEXT NOT NULL DEFAULT 'spark', repo_url TEXT NOT NULL DEFAULT '', default_branch TEXT NOT NULL DEFAULT 'main', manifest_json TEXT NOT NULL DEFAULT '{}', resume_json TEXT NOT NULL DEFAULT '', wake_condition TEXT NOT NULL DEFAULT '', last_touched_at TIMESTAMP NOT NULL, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE, title TEXT NOT NULL, brief TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'work', status TEXT NOT NULL DEFAULT 'ready', priority INTEGER NOT NULL DEFAULT 50, claimed_by_run_id TEXT NOT NULL DEFAULT '', card_json TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_tasks_project_status ON tasks(project_id, status)`,
		`CREATE TABLE IF NOT EXISTS task_edges (task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, depends_on_task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, PRIMARY KEY (task_id, depends_on_task_id))`,
		`CREATE TABLE IF NOT EXISTS events (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, parent_event_id TEXT NOT NULL DEFAULT '', project_id TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, payload_json TEXT NOT NULL, compiled BOOLEAN NOT NULL DEFAULT FALSE, created_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS event_seq_counter (id INTEGER PRIMARY KEY, value BIGINT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_events_session_created ON events(session_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_events_project_compiled ON events(project_id, compiled)`,
		`CREATE INDEX IF NOT EXISTS idx_events_project_created ON events(project_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS agents (id TEXT PRIMARY KEY, space_id TEXT NOT NULL DEFAULT '', parent_id TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, purpose TEXT NOT NULL DEFAULT '', intent TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'running', wait_reason TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', budget_json TEXT NOT NULL DEFAULT '{}', reserved_json TEXT NOT NULL DEFAULT '{}', spent_json TEXT NOT NULL DEFAULT '{}', lease_owner TEXT NOT NULL DEFAULT '', lease_epoch BIGINT NOT NULL DEFAULT 0, lease_until TIMESTAMP NULL, checkpoint TEXT NOT NULL DEFAULT '', result_id TEXT NOT NULL DEFAULT '', started_at TIMESTAMP NOT NULL, finished_at TIMESTAMP NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_agents_space ON agents(space_id)`,
		`CREATE TABLE IF NOT EXISTS tool_calls (agent_id TEXT NOT NULL, seq BIGINT NOT NULL, lease_epoch BIGINT NOT NULL, tool TEXT NOT NULL, args_json TEXT NOT NULL DEFAULT '{}', effect TEXT NOT NULL DEFAULT 'read', status TEXT NOT NULL DEFAULT 'intent', result_json TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL, PRIMARY KEY (agent_id, seq))`,
		`CREATE INDEX IF NOT EXISTS idx_tool_calls_agent_status ON tool_calls(agent_id, status)`,
		`CREATE TABLE IF NOT EXISTS previews (id TEXT PRIMARY KEY, agent_id TEXT NOT NULL DEFAULT '', space_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'static', url TEXT NOT NULL DEFAULT '', artifact_id TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'ready', expires_at TIMESTAMP NULL, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL, blob_hash TEXT NOT NULL DEFAULT '', target_url TEXT NOT NULL DEFAULT '', sandbox_json TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS idx_previews_space ON previews(space_id)`,
		`CREATE TABLE IF NOT EXISTS blocked_items (id TEXT PRIMARY KEY, space_id TEXT NOT NULL DEFAULT '', agent_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'question', title TEXT NOT NULL, body TEXT NOT NULL DEFAULT '', resume TEXT NOT NULL DEFAULT '', opened_at TIMESTAMP NOT NULL, closed_at TIMESTAMP NULL, answer_json TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS idx_blocked_items_space_open ON blocked_items(space_id, closed_at)`,
		`CREATE TABLE IF NOT EXISTS guard_overrides (agent_id TEXT NOT NULL, command_hash TEXT NOT NULL, space_id TEXT NOT NULL DEFAULT '', blocked_id TEXT NOT NULL DEFAULT '', command TEXT NOT NULL DEFAULT '', rule TEXT NOT NULL DEFAULT '', reason TEXT NOT NULL DEFAULT '', consumed BOOLEAN NOT NULL DEFAULT FALSE, created_at TIMESTAMP NOT NULL, consumed_at TIMESTAMP NULL, PRIMARY KEY (agent_id, command_hash))`,
		`CREATE TABLE IF NOT EXISTS checked_rules (id TEXT PRIMARY KEY, space_id TEXT NOT NULL DEFAULT '', title TEXT NOT NULL, kind TEXT NOT NULL DEFAULT '', spec_json TEXT NOT NULL DEFAULT '{}', enabled BOOLEAN NOT NULL DEFAULT TRUE, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS watchers (id TEXT PRIMARY KEY, space_id TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, config_json TEXT NOT NULL DEFAULT '{}', every_sec INTEGER NOT NULL DEFAULT 0, next_at TIMESTAMP NULL, cooldown_sec INTEGER NOT NULL DEFAULT 0, max_attempts INTEGER NOT NULL DEFAULT 2, enabled BOOLEAN NOT NULL DEFAULT TRUE)`,
		`CREATE TABLE IF NOT EXISTS remote_jobs (id TEXT PRIMARY KEY, agent_id TEXT NOT NULL DEFAULT '', space_id TEXT NOT NULL DEFAULT '', worker_name TEXT NOT NULL DEFAULT 'hermes', repo TEXT NOT NULL DEFAULT '', commit_rev TEXT NOT NULL DEFAULT '', script_path TEXT NOT NULL DEFAULT '', args_json TEXT NOT NULL DEFAULT '[]', status TEXT NOT NULL DEFAULT 'queued', output TEXT NOT NULL DEFAULT '', exit_code INTEGER NOT NULL DEFAULT 0, claim_token TEXT NOT NULL DEFAULT '', lease_until TIMESTAMP NULL, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_remote_jobs_worker_status ON remote_jobs(worker_name, status, created_at ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_remote_jobs_agent ON remote_jobs(agent_id)`,
		`CREATE TABLE IF NOT EXISTS incidents (fingerprint TEXT PRIMARY KEY, space_id TEXT NOT NULL DEFAULT '', watcher_id TEXT NOT NULL DEFAULT '', first_at TIMESTAMP NOT NULL, last_at TIMESTAMP NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, agent_id TEXT NOT NULL DEFAULT '', state TEXT NOT NULL DEFAULT 'open', finding TEXT NOT NULL DEFAULT '', coalesced INTEGER NOT NULL DEFAULT 0, blocked_id TEXT NOT NULL DEFAULT '', last_attempt_at TIMESTAMP NULL)`,
		`CREATE TABLE IF NOT EXISTS claims (id TEXT PRIMARY KEY, scope TEXT NOT NULL, layer TEXT NOT NULL, statement TEXT NOT NULL, provenance_json TEXT NOT NULL DEFAULT '{}', status TEXT NOT NULL DEFAULT 'active', superseded_by TEXT NOT NULL DEFAULT '', confidence DOUBLE PRECISION NOT NULL DEFAULT 0.8, verify_cmd TEXT NOT NULL DEFAULT '', expires_at TIMESTAMP NULL, embedding BYTEA NULL, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_claims_scope_status ON claims(scope, status)`,
		`CREATE TABLE IF NOT EXISTS compiled_contexts (scope TEXT PRIMARY KEY, version INTEGER NOT NULL DEFAULT 1, packet_markdown TEXT NOT NULL, token_count INTEGER NOT NULL DEFAULT 0, last_event_id TEXT NOT NULL DEFAULT '', compiled_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS runs (id TEXT PRIMARY KEY, task_id TEXT NOT NULL DEFAULT '', project_id TEXT NOT NULL, engine TEXT NOT NULL DEFAULT 'api', tank_id TEXT NOT NULL DEFAULT '', role TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', route_reason TEXT NOT NULL DEFAULT '', worker_driver TEXT NOT NULL DEFAULT 'k8s-job', status TEXT NOT NULL DEFAULT 'queued', steps INTEGER NOT NULL DEFAULT 0, input_tokens INTEGER NOT NULL DEFAULT 0, cached_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0, cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0, budget_json TEXT NOT NULL DEFAULT '{}', verdict_json TEXT NOT NULL DEFAULT '', started_at TIMESTAMP NOT NULL, finished_at TIMESTAMP NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_runs_project_started ON runs(project_id, started_at DESC)`,
		`CREATE TABLE IF NOT EXISTS artifacts (id TEXT PRIMARY KEY, project_id TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '', filename TEXT NOT NULL DEFAULT '', mime_type TEXT NOT NULL DEFAULT 'text/plain', size_bytes BIGINT NOT NULL DEFAULT 0, sha256 TEXT NOT NULL DEFAULT '', storage_path TEXT NOT NULL, created_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS tanks (id TEXT PRIMARY KEY, logical_model TEXT NOT NULL, engine_adapter TEXT NOT NULL, endpoint TEXT NOT NULL DEFAULT '', provider_secret_ref TEXT NOT NULL DEFAULT '', cost_tier TEXT NOT NULL DEFAULT 'metered', window_type TEXT NOT NULL DEFAULT 'unlimited', remaining_pct DOUBLE PRECISION NOT NULL DEFAULT 100.0, reset_at TIMESTAMP NULL, priority INTEGER NOT NULL DEFAULT 100, enabled BOOLEAN NOT NULL DEFAULT TRUE)`,
		`CREATE TABLE IF NOT EXISTS tank_usage (logical_model TEXT PRIMARY KEY, requests BIGINT NOT NULL DEFAULT 0, input_tokens BIGINT NOT NULL DEFAULT 0, cached_tokens BIGINT NOT NULL DEFAULT 0, output_tokens BIGINT NOT NULL DEFAULT 0, cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0, updated_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS model_policies (scope TEXT NOT NULL, role TEXT NOT NULL, primary_model TEXT NOT NULL DEFAULT '', fallbacks_json TEXT NOT NULL DEFAULT '[]', enabled BOOLEAN NOT NULL DEFAULT TRUE, updated_at TIMESTAMP NOT NULL, PRIMARY KEY (scope, role))`,
		`CREATE TABLE IF NOT EXISTS scoreboard_stats (role TEXT NOT NULL, model TEXT NOT NULL, runs BIGINT NOT NULL DEFAULT 0, passes BIGINT NOT NULL DEFAULT 0, total_steps BIGINT NOT NULL DEFAULT 0, speed_samples BIGINT NOT NULL DEFAULT 0, sum_tok_per_sec DOUBLE PRECISION NOT NULL DEFAULT 0, sum_ttft_ms DOUBLE PRECISION NOT NULL DEFAULT 0, compare_wins BIGINT NOT NULL DEFAULT 0, actual_spend_usd DOUBLE PRECISION NOT NULL DEFAULT 0, list_value_usd DOUBLE PRECISION NOT NULL DEFAULT 0, updated_at TIMESTAMP NOT NULL, PRIMARY KEY (role, model))`,
		`CREATE TABLE IF NOT EXISTS run_steps (id TEXT PRIMARY KEY, run_id TEXT NOT NULL, project_id TEXT NOT NULL DEFAULT '', seq INTEGER NOT NULL DEFAULT 0, step_name TEXT NOT NULL, phase TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'running', role TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', route_reason TEXT NOT NULL DEFAULT '', summary TEXT NOT NULL DEFAULT '', files_json TEXT NOT NULL DEFAULT '[]', stdout_tail TEXT NOT NULL DEFAULT '', stderr_tail TEXT NOT NULL DEFAULT '', tokens_per_sec DOUBLE PRECISION NOT NULL DEFAULT 0, elapsed_ms BIGINT NOT NULL DEFAULT 0, started_at TIMESTAMP NOT NULL, finished_at TIMESTAMP NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_run_steps_run_seq ON run_steps(run_id, seq)`,
		`CREATE TABLE IF NOT EXISTS run_steers (id TEXT PRIMARY KEY, run_id TEXT NOT NULL, message TEXT NOT NULL, created_at TIMESTAMP NOT NULL, applied_at TIMESTAMP NULL, applied_step TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS idx_run_steers_run_created ON run_steers(run_id, created_at)`,
		`CREATE TABLE IF NOT EXISTS pantheon_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS push_subscriptions (id TEXT PRIMARY KEY, endpoint TEXT NOT NULL UNIQUE, p256dh TEXT NOT NULL, auth TEXT NOT NULL, user_agent TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS forge_changes (id TEXT PRIMARY KEY, space_id TEXT NOT NULL, change_id TEXT NOT NULL DEFAULT '', commit_id TEXT NOT NULL DEFAULT '', parent_ids_json TEXT NOT NULL DEFAULT '[]', run_id TEXT NOT NULL DEFAULT '', title TEXT NOT NULL, summary TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'forging', has_conflict BOOLEAN NOT NULL DEFAULT FALSE, behavior_changed BOOLEAN NOT NULL DEFAULT TRUE, diff_ast TEXT NOT NULL DEFAULT '', diff_text TEXT NOT NULL DEFAULT '', additions INTEGER NOT NULL DEFAULT 0, deletions INTEGER NOT NULL DEFAULT 0, preview_url TEXT NOT NULL DEFAULT '', screenshot_artifact_id TEXT NOT NULL DEFAULT '', pre_land_op_id TEXT NOT NULL DEFAULT '', post_land_op_id TEXT NOT NULL DEFAULT '', files_json TEXT NOT NULL DEFAULT '{}', file_count INTEGER NOT NULL DEFAULT 0, created_at TIMESTAMP NOT NULL, updated_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_forge_changes_space_updated ON forge_changes(space_id, updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_forge_changes_run ON forge_changes(run_id)`,
		`CREATE TABLE IF NOT EXISTS space_symbols (id TEXT PRIMARY KEY, space_id TEXT NOT NULL, file_path TEXT NOT NULL, symbol_name TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'symbol', signature TEXT NOT NULL DEFAULT '', line INTEGER NOT NULL DEFAULT 0, callers_json TEXT NOT NULL DEFAULT '[]', updated_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_space_symbols_space_name ON space_symbols(space_id, symbol_name)`,
		`CREATE TABLE IF NOT EXISTS forge_xray_events (id TEXT PRIMARY KEY, change_id TEXT NOT NULL, run_id TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT 'worker', kind TEXT NOT NULL DEFAULT 'exec', bin_name TEXT NOT NULL DEFAULT '', target TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_forge_xray_change_created ON forge_xray_events(change_id, created_at ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_forge_xray_run_created ON forge_xray_events(run_id, created_at ASC)`,
		`CREATE TABLE IF NOT EXISTS forge_checkpoints (id TEXT PRIMARY KEY, change_id TEXT NOT NULL, run_id TEXT NOT NULL DEFAULT '', step_num INTEGER NOT NULL DEFAULT 0, kind TEXT NOT NULL DEFAULT 'workspace', blake3_hash TEXT NOT NULL DEFAULT '', commit_id TEXT NOT NULL DEFAULT '', state_json TEXT NOT NULL DEFAULT '{}', size_bytes BIGINT NOT NULL DEFAULT 0, created_at TIMESTAMP NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_forge_checkpoints_change_created ON forge_checkpoints(change_id, created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS passkey_credentials (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, credential_id TEXT NOT NULL UNIQUE, public_key_cose BYTEA NOT NULL, sign_count BIGINT NOT NULL DEFAULT 0, name TEXT NOT NULL DEFAULT '', prf_supported BOOLEAN NOT NULL DEFAULT FALSE, created_at TIMESTAMP NOT NULL, last_used_at TIMESTAMP NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_passkey_user ON passkey_credentials(user_id)`,
		`CREATE TABLE IF NOT EXISTS run_dispatches (run_id TEXT PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE, input_json TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS run_journal (run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE, seq INTEGER NOT NULL, name TEXT NOT NULL, output_b64 TEXT NOT NULL, created_at TIMESTAMP NOT NULL, PRIMARY KEY (run_id, seq))`,
		`CREATE TABLE IF NOT EXISTS run_cancellation_cleanup (run_id TEXT PRIMARY KEY REFERENCES runs(id) ON DELETE CASCADE, attempted_at TIMESTAMP NULL, completed_at TIMESTAMP NULL)`,
		`CREATE TABLE IF NOT EXISTS forge_delivery_events (change_id TEXT NOT NULL REFERENCES forge_changes(id) ON DELETE CASCADE, kind TEXT NOT NULL, commit_id TEXT NOT NULL DEFAULT '', mirrored BOOLEAN NOT NULL DEFAULT FALSE, related_run_id TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT '', created_at TIMESTAMP NOT NULL, PRIMARY KEY(change_id, kind))`,
		`CREATE TABLE IF NOT EXISTS forge_gate_retries (change_id TEXT PRIMARY KEY REFERENCES forge_changes(id) ON DELETE CASCADE, choice TEXT NOT NULL, input_json TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS trace_spans (id TEXT PRIMARY KEY, trace_id TEXT NOT NULL, span_id TEXT NOT NULL, parent_span_id TEXT NOT NULL DEFAULT '', run_id TEXT NOT NULL DEFAULT '', space_id TEXT NOT NULL DEFAULT '', op TEXT NOT NULL, service TEXT NOT NULL DEFAULT 'pantheond', status TEXT NOT NULL DEFAULT 'ok', started_at TIMESTAMP NOT NULL, duration_ms BIGINT NOT NULL DEFAULT 0, attrs_json TEXT NOT NULL DEFAULT '{}')`,
		`CREATE INDEX IF NOT EXISTS idx_trace_spans_trace ON trace_spans(trace_id, started_at ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_trace_spans_run ON trace_spans(run_id, started_at ASC)`,
		`CREATE INDEX IF NOT EXISTS idx_trace_spans_started ON trace_spans(started_at DESC)`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec migration: %w\nSQL: %s", err, stmt)
		}
	}
	for _, alter := range []string{
		`ALTER TABLE claims ADD COLUMN author TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE claims ADD COLUMN model TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE claims ADD COLUMN about_json TEXT NOT NULL DEFAULT '[]'`,
		`ALTER TABLE artifacts ADD COLUMN project_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE artifacts ADD COLUMN filename TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE projects ADD COLUMN resume_json TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN role TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN route_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE run_steps ADD COLUMN thinking TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE run_steps ADD COLUMN output_tokens INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE run_steps ADD COLUMN attempt INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE run_steps ADD COLUMN detail TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE run_steps ADD COLUMN wait_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE run_steps ADD COLUMN wait_ms BIGINT NOT NULL DEFAULT 0`,
		`ALTER TABLE runs ADD COLUMN brief TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN trace_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN mode TEXT NOT NULL DEFAULT 'bundle'`,
		`ALTER TABLE runs ADD COLUMN status_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN status_actor TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE runs ADD COLUMN status_changed_at TIMESTAMP NULL`,
		`ALTER TABLE forge_changes ADD COLUMN brief TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN short_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN retry_of TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN prev_status TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN status_reason TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN status_actor TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN status_changed_at TIMESTAMP NULL`,
		`ALTER TABLE forge_changes ADD COLUMN gate_json TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE forge_changes ADD COLUMN deleted_files_json TEXT NOT NULL DEFAULT '[]'`,
		`ALTER TABLE forge_changes ADD COLUMN repo_ops_json TEXT NOT NULL DEFAULT '{}'`,
		`ALTER TABLE events ADD COLUMN seq BIGINT`,
		`ALTER TABLE events ADD COLUMN agent_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE events ADD COLUMN data TEXT NOT NULL DEFAULT '{}'`,
	} {
		_, _ = s.db.ExecContext(ctx, alter)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO event_seq_counter (id, value) VALUES (1, (SELECT COALESCE(MAX(seq), 0) FROM events)) ON CONFLICT(id) DO UPDATE SET value = CASE WHEN excluded.value > event_seq_counter.value THEN excluded.value ELSE event_seq_counter.value END`); err != nil {
		return fmt.Errorf("init event seq counter: %w", err)
	}
	for _, stmt := range []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_events_seq ON events(seq) WHERE seq IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_events_project_seq ON events(project_id, seq)`,
		`CREATE INDEX IF NOT EXISTS idx_events_agent_seq ON events(agent_id, seq)`,
	} {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec v2 event index: %w\nSQL: %s", err, stmt)
		}
	}
	if s.driver == DriverPostgres {
		_, _ = s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_claims_fts ON claims USING GIN (to_tsvector('english', statement))`)
	}
	if err := s.execErr(ctx, `UPDATE claims SET scope = 'project:' || scope
		WHERE scope NOT IN ('', 'global') AND scope NOT LIKE '%:%'`); err != nil {
		return fmt.Errorf("normalize Brain claim scopes: %w", err)
	}
	if err := s.execErr(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS idx_forge_short_id ON forge_changes(short_id) WHERE short_id <> ''`); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "forge_changes", "file_count", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	for column, definition := range map[string]string{
		"blob_hash":    "TEXT NOT NULL DEFAULT ''",
		"target_url":   "TEXT NOT NULL DEFAULT ''",
		"sandbox_json": "TEXT NOT NULL DEFAULT ''",
	} {
		if err := s.addColumn(ctx, "previews", column, definition); err != nil {
			return err
		}
	}
	if err := s.addColumn(ctx, "projects", "delivery", "TEXT NOT NULL DEFAULT 'auto'"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "projects", "delivery_exclude_paths_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "projects", "live_check_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "projects", "live_url", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	for column, definition := range map[string]string{
		"command":        "TEXT NOT NULL DEFAULT ''",
		"rule":           "TEXT NOT NULL DEFAULT ''",
		"options_json":   "TEXT NOT NULL DEFAULT '[]'",
		"default_answer": "TEXT NOT NULL DEFAULT ''",
	} {
		if err := s.addColumn(ctx, "blocked_items", column, definition); err != nil {
			return err
		}
	}
	if err := s.addColumn(ctx, "runs", "origin_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "tool_calls", "call_key", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "run_dispatches", "completed_at", "TIMESTAMP NULL"); err != nil {
		return err
	}
	if err := s.addColumn(ctx, "run_dispatches", "awaiting_land", "BOOLEAN NOT NULL DEFAULT FALSE"); err != nil {
		return err
	}
	for column, definition := range map[string]string{
		"claim_token": "TEXT NOT NULL DEFAULT ''",
		"lease_until": "TIMESTAMP NULL",
	} {
		if err := s.addColumn(ctx, "remote_jobs", column, definition); err != nil {
			return err
		}
	}
	for column, definition := range map[string]string{
		"finding":         "TEXT NOT NULL DEFAULT ''",
		"coalesced":       "INTEGER NOT NULL DEFAULT 0",
		"blocked_id":      "TEXT NOT NULL DEFAULT ''",
		"last_attempt_at": "TIMESTAMP NULL",
	} {
		if err := s.addColumn(ctx, "incidents", column, definition); err != nil {
			return err
		}
	}
	if err := s.migrateForgeNumbers(ctx); err != nil {
		return err
	}
	if err := s.BackfillForgeShortIDs(ctx); err != nil {
		return err
	}
	if err := s.BackfillForgeFileCounts(ctx); err != nil {
		return err
	}
	s.DetectSearchCapabilities(ctx)
	return nil
}
